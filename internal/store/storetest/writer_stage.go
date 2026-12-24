package storetest

import (
	"testing"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// harmonizedWriterSeam is the store's unexported writer hook. The tests that
// stop a whole import live beside setup, harvest and the browser's API, where
// the store's own test exports are out of reach.
//
//go:linkname harmonizedWriterSeam github.com/peasant-labs/peasant/internal/store.harmonizedWriterSeam
var harmonizedWriterSeam func(stage string) error

// beforeStageCommit is the store's harmonizedSeamBeforeStageCommit.
const beforeStageCommit = "before-stage-commit"

// interruptSettle is how long a stop is given to reach SQLite: the connection
// interrupts it from its own goroutine once the context is done.
const interruptSettle = 20 * time.Millisecond

// StopMidBatch calls stop once, inside the next transaction that stages indexed
// sessions, once the batch is written and before it commits. The returned function reports
// whether that happened. The hook is process-wide, so a test that uses it
// cannot run in parallel.
func StopMidBatch(t *testing.T, stop func()) (stopped func() bool) {
	t.Helper()
	done := false
	harmonizedWriterSeam = func(stage string) error {
		if stage == beforeStageCommit && !done {
			done = true
			stop()
			time.Sleep(interruptSettle)
		}
		return nil
	}
	t.Cleanup(func() { harmonizedWriterSeam = nil })
	return func() bool { return done }
}

// SearchMatches counts the stored entries the search index finds for word, and
// fails the test when the index does not match the stored entries.
func SearchMatches(t *testing.T, db *store.Store, word string) int {
	t.Helper()
	conn, err := db.Pool().Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool().Put(conn)
	if err := sqlitex.Execute(conn, `INSERT INTO session_search_fts(session_search_fts, rank) VALUES ('integrity-check', 1)`, nil); err != nil {
		t.Fatalf("the search index does not match the stored entries: %v", err)
	}
	count := 0
	if err := sqlitex.Execute(conn, `SELECT count(*) FROM session_search_fts WHERE session_search_fts MATCH ?`, &sqlitex.ExecOptions{
		Args:       []any{word},
		ResultFunc: func(stmt *sqlite.Stmt) error { count = stmt.ColumnInt(0); return nil },
	}); err != nil {
		t.Fatal(err)
	}
	return count
}
