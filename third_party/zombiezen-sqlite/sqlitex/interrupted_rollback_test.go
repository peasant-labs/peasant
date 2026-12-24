// Copyright 2026 Peasant Labs
// SPDX-License-Identifier: ISC

package sqlitex

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/interrupted-rollback.yaml
var interruptedRollbackFixture []byte

type interruptedRollbackCase struct {
	Name      string `yaml:"name"`
	Scope     string `yaml:"scope"`
	Interrupt string `yaml:"interrupt"`
	Rows      int    `yaml:"rows"`
	Deny      bool   `yaml:"deny"`
	Want      string `yaml:"want"`
}

func loadInterruptedRollbackFixtures(t *testing.T) []interruptedRollbackCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string                  `yaml:"required_names"`
		Cases         []interruptedRollbackCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(interruptedRollbackFixture))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("unexpected trailing fixture document: %v", err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	slices.Sort(fixture.RequiredNames)
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Fatalf("fixture cases = %q, want exactly %q", names, fixture.RequiredNames)
	}
	return fixture.Cases
}

const interruptedRollbackSchema = `
CREATE TABLE entry(id INTEGER PRIMARY KEY, body TEXT);
CREATE VIRTUAL TABLE entry_search USING fts5(body, content='entry', content_rowid='id');
CREATE TRIGGER entry_insert AFTER INSERT ON entry BEGIN
  INSERT INTO entry_search(rowid, body) VALUES (new.id, new.body);
END;
INSERT INTO entry(body) VALUES ('committed');
`

const insertEntry = "INSERT INTO entry(body) VALUES (?);"

func insertEntries(t *testing.T, conn *sqlite.Conn, word string, n int) {
	t.Helper()
	for i := range n {
		body := strings.Repeat(fmt.Sprintf("%s number%d ", word, i), 20)
		if err := Execute(conn, insertEntry, &ExecOptions{Args: []any{body}}); err != nil {
			t.Fatal(err)
		}
	}
}

func countMatches(t *testing.T, conn *sqlite.Conn, word string) int {
	t.Helper()
	count := 0
	if err := Execute(conn, "SELECT count(*) FROM entry_search WHERE entry_search MATCH ?;", &ExecOptions{
		Args:       []any{word},
		ResultFunc: func(stmt *sqlite.Stmt) error { count = stmt.ColumnInt(0); return nil },
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

// denyRollback refuses ROLLBACK and ROLLBACK TO, which is how a rollback that
// really fails is produced without damaging a database.
var denyRollback = sqlite.AuthorizeFunc(func(action sqlite.Action) sqlite.AuthResult {
	switch action.Type() {
	case sqlite.OpTransaction, sqlite.OpSavepoint:
		if strings.HasPrefix(action.Operation(), "ROLLBACK") {
			return sqlite.AuthResultDeny
		}
	}
	return sqlite.AuthResultOK
})

// interruptAndEnd interrupts conn as c says and ends the scope with the error
// that leaves. It returns that error and what end panicked with.
func interruptAndEnd(t *testing.T, conn *sqlite.Conn, c interruptedRollbackCase, interrupt func(), end func(*error)) (err error, panicked any) {
	t.Helper()
	switch c.Interrupt {
	case "between-statements":
		interrupt()
		// The connection interrupts SQLite from its own goroutine.
		time.Sleep(10 * time.Millisecond)
		err = Execute(conn, insertEntry, &ExecOptions{Args: []any{"cancelled"}})
	case "during-statement":
		time.AfterFunc(20*time.Millisecond, interrupt)
		err = Execute(conn, `INSERT INTO entry(body)
			WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n)
			SELECT 'cancelled ' || i FROM n;`, nil)
	default:
		t.Fatalf("unknown interrupt %q", c.Interrupt)
	}
	if sqlite.ErrCode(err) != sqlite.ResultInterrupt {
		t.Fatalf("interrupted write error = %v, want an interrupt", err)
	}
	if c.Deny {
		if err := conn.SetAuthorizer(denyRollback); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { panicked = recover() }()
	end(&err)
	return err, nil
}

func TestInterruptedRollback(t *testing.T) {
	for _, c := range loadInterruptedRollbackFixtures(t) {
		t.Run(c.Name, func(t *testing.T) {
			pool, err := NewPool(filepath.Join(t.TempDir(), "entries.db"), PoolOptions{PoolSize: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := pool.Close(); err != nil {
					t.Error(err)
				}
			}()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn, err := pool.Take(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// A failing case stops while it holds the connection; closing the
			// pool waits for it.
			taken := true
			defer func() {
				if taken {
					pool.Put(conn)
				}
			}()
			if err := ExecuteScript(conn, interruptedRollbackSchema, nil); err != nil {
				t.Fatal(err)
			}

			var end, endOuter func(*error)
			switch c.Scope {
			case "transaction":
				if end, err = ImmediateTransaction(conn); err != nil {
					t.Fatal(err)
				}
			case "savepoint":
				if endOuter, err = ImmediateTransaction(conn); err != nil {
					t.Fatal(err)
				}
				insertEntries(t, conn, "outer", 1)
				end = Save(conn)
			default:
				t.Fatalf("unknown scope %q", c.Scope)
			}
			insertEntries(t, conn, "cancelled", c.Rows)

			writeErr, panicked := interruptAndEnd(t, conn, c, cancel, end)

			wantOuter := 0
			switch c.Want {
			case "rolled-back":
				if panicked != nil {
					t.Fatalf("ending the interrupted %s panicked: %v", c.Scope, panicked)
				}
				if sqlite.ErrCode(writeErr) != sqlite.ResultInterrupt {
					t.Errorf("error after the rollback = %v, want the interrupt", writeErr)
				}
				if endOuter != nil {
					// The outer transaction goes on: the index still takes a
					// write and finds only what was not rolled back.
					conn.SetInterrupt(nil)
					insertEntries(t, conn, "outer", 1)
					if outer, cancelled := countMatches(t, conn, "outer"), countMatches(t, conn, "cancelled"); outer != 2 || cancelled != 0 {
						t.Errorf("inside the outer transaction search found %d outer and %d cancelled rows, want 2 and 0", outer, cancelled)
					}
					var outerErr error
					endOuter(&outerErr)
					if outerErr != nil {
						t.Fatalf("commit the outer transaction: %v", outerErr)
					}
					wantOuter = 2
				}
				if !conn.AutocommitEnabled() {
					t.Error("the connection is still inside a transaction")
				}
			case "panic":
				if panicked == nil {
					t.Fatal("a rollback that failed did not panic")
				}
				if message := fmt.Sprint(panicked); !strings.Contains(message, "not authorized") {
					t.Errorf("panic = %q, want the reason the rollback failed", message)
				}
				if conn.AutocommitEnabled() {
					t.Fatal("the refused rollback closed the transaction; the case proves nothing")
				}
			default:
				t.Fatalf("unknown outcome %q", c.Want)
			}

			// Whatever happened, the pool's next connection must be usable and
			// hold only what was committed. After a rollback it is the same
			// connection, and closing the pool reports whether it closes.
			taken = false
			pool.Put(conn)
			next, err := pool.Take(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Put(next)
			if reused := next == conn; reused != (c.Want == "rolled-back") {
				t.Errorf("connection reused = %v after outcome %q", reused, c.Want)
			}
			if !next.AutocommitEnabled() {
				t.Fatal("the pool handed out a connection inside a transaction")
			}
			for word, want := range map[string]int{"committed": 1, "outer": wantOuter, "cancelled": 0} {
				if got := countMatches(t, next, word); got != want {
					t.Errorf("search for %q found %d rows, want %d", word, got, want)
				}
			}
			insertEntries(t, next, "later", 1)
			if got := countMatches(t, next, "later"); got != 1 {
				t.Errorf("search for a row written afterwards found %d rows, want 1", got)
			}
			if err := Execute(next, "INSERT INTO entry_search(entry_search, rank) VALUES ('integrity-check', 1);", nil); err != nil {
				t.Errorf("full-text index check: %v", err)
			}
		})
	}
}

// TestPoolKeepsAnIntendedTransaction proves that only a failed rollback costs a
// connection its place in the pool: a caller may pin a read snapshot across Put
// and Take.
func TestPoolKeepsAnIntendedTransaction(t *testing.T) {
	pool, err := NewPool(filepath.Join(t.TempDir(), "entries.db"), PoolOptions{PoolSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	}()
	conn, err := pool.Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = ExecuteTransient(conn, "BEGIN;", nil)
	pool.Put(conn)
	if err != nil {
		t.Fatal(err)
	}
	next, err := pool.Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Put(next)
	if next != conn || next.AutocommitEnabled() {
		t.Fatalf("same connection = %v, transaction still open = %v; want both", next == conn, !next.AutocommitEnabled())
	}
	if err := ExecuteTransient(next, "ROLLBACK;", nil); err != nil {
		t.Error(err)
	}
}

// TestOrdinaryRollbackLeavesRunningStatementsAlone proves that statements are
// reset only when a rollback is refused with an interrupt. A reader that is part
// way through its rows continues with the next one after an ordinary rollback;
// a reset one would start again.
func TestOrdinaryRollbackLeavesRunningStatementsAlone(t *testing.T) {
	for name, begin := range map[string]func(*sqlite.Conn) (func(*error), error){
		"transaction": ImmediateTransaction,
		"savepoint":   func(conn *sqlite.Conn) (func(*error), error) { return Save(conn), nil },
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := sqlite.OpenConn(filepath.Join(t.TempDir(), "entries.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := conn.Close(); err != nil {
					t.Error(err)
				}
			}()
			if err := ExecuteScript(conn, interruptedRollbackSchema, nil); err != nil {
				t.Fatal(err)
			}
			insertEntries(t, conn, "kept", 2)
			end, err := begin(conn)
			if err != nil {
				t.Fatal(err)
			}
			insertEntries(t, conn, "dropped", 1)
			reader, _, err := conn.PrepareTransient("SELECT id FROM entry ORDER BY id;")
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Finalize()
			if row, err := reader.Step(); err != nil || !row || reader.ColumnInt(0) != 1 {
				t.Fatalf("first row = %v, %v", row, err)
			}

			cause := fmt.Errorf("an ordinary failure")
			end(&cause)
			if !conn.AutocommitEnabled() {
				t.Error("the connection is still inside a transaction")
			}
			if row, err := reader.Step(); err != nil || !row || reader.ColumnInt(0) != 2 {
				t.Errorf("the row after the rollback = %d (%v, %v), want 2", reader.ColumnInt(0), row, err)
			}
			if got := countMatches(t, conn, "dropped"); got != 0 {
				t.Errorf("search found %d rolled-back rows", got)
			}
		})
	}
}
