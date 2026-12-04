package antigravitydb_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/antigravitydb"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

func seedSyntheticSummariesDB(t *testing.T, dbPath string, ddl []string) {
	t.Helper()
	rwConn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("create test sqlite db: %v", err)
	}
	defer func() { _ = rwConn.Close() }()
	for _, stmt := range ddl {
		if err := sqlitex.ExecuteTransient(rwConn, stmt, nil); err != nil {
			t.Fatalf("seed db (%s): %v", stmt, err)
		}
	}
}

func TestOpenConnQueryOnlyAndDenyByDefaultAuthorizer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	seedSyntheticSummariesDB(t, dbPath, []string{
		`CREATE TABLE conversation_summaries (
			conversation_id text PRIMARY KEY,
			title text NOT NULL DEFAULT '',
			preview text NOT NULL DEFAULT '',
			workspace_uris text NOT NULL DEFAULT '[]',
			parent_conversation_id text NOT NULL DEFAULT '',
			agent_name text NOT NULL DEFAULT '',
			last_modified_time text NOT NULL DEFAULT '',
			raw_summary blob
		)`,
		`CREATE VIRTUAL TABLE conversations_fts USING fts5(conversation_id UNINDEXED, title, user_body)`,
		`INSERT INTO conversation_summaries VALUES ('11111111-1111-4111-8111-111111111111', 'SECRET', 'SECRET', '["file:///synthetic/ws"]', '', 'agent', '2026-01-02 03:04:05.000000000+00:00', X'DEAD')`,
		`INSERT INTO conversations_fts VALUES ('11111111-1111-4111-8111-111111111111', 'SECRET-FTS', 'SECRET-BODY')`,
	})

	conn, err := antigravitydb.OpenConn(context.Background(), dbPath, 5*time.Second)
	if err != nil {
		t.Fatalf("OpenConn: %v", err)
	}
	defer func() { _ = conn.Close() }()

	var queryOnly int64
	if err := sqlitex.ExecuteTransient(conn, `PRAGMA query_only`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			queryOnly = stmt.ColumnInt64(0)
			return nil
		},
	}); err != nil {
		t.Fatalf("read PRAGMA query_only: %v", err)
	}
	if queryOnly != 1 {
		t.Fatalf("PRAGMA query_only = %d, want 1", queryOnly)
	}

	for _, deniedSQL := range []string{
		`SELECT title FROM conversation_summaries LIMIT 1`,
		`SELECT preview FROM conversation_summaries LIMIT 1`,
		`SELECT raw_summary FROM conversation_summaries LIMIT 1`,
		`SELECT * FROM conversation_summaries LIMIT 1`,
		`SELECT title FROM conversations_fts LIMIT 1`,
		`INSERT INTO conversation_summaries (conversation_id) VALUES ('22222222-2222-4222-8222-222222222222')`,
		`ATTACH DATABASE ':memory:' AS extra`,
		`PRAGMA table_info(conversations_fts)`,
	} {
		err := sqlitex.ExecuteTransient(conn, deniedSQL, nil)
		if err == nil {
			t.Fatalf("denied SQL %q unexpectedly succeeded", deniedSQL)
		}
		if sqlite.ErrCode(err) != sqlite.ResultAuth && sqlite.ErrCode(err) != sqlite.ResultReadOnly {
			t.Errorf("denied SQL %q failed with %v (code=%v), want SQLITE_AUTH/READONLY", deniedSQL, err, sqlite.ErrCode(err))
		}
	}
}

func TestOpenConnErrorOmitsRawPath(t *testing.T) {
	t.Parallel()
	missingPath := filepath.Join(t.TempDir(), "private-parent-secret", "conversation_summaries.db")
	_, err := antigravitydb.OpenConn(context.Background(), missingPath, 0)
	if err == nil {
		t.Fatal("expected OpenConn error for missing DB")
	}
	if strings.Contains(err.Error(), missingPath) || strings.Contains(err.Error(), "private-parent-secret") {
		t.Fatalf("OpenConn error leaked raw path %q: %v", missingPath, err)
	}
}

func TestOpenReaderLookupAndGracefulDegradation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("full schema lookup and miss", func(t *testing.T) {
		t.Parallel()
		dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")
		seedSyntheticSummariesDB(t, dbPath, []string{
			`CREATE TABLE conversation_summaries (
				conversation_id text PRIMARY KEY,
				workspace_uris text NOT NULL DEFAULT '[]',
				parent_conversation_id text NOT NULL DEFAULT '',
				agent_name text NOT NULL DEFAULT '',
				last_modified_time text NOT NULL DEFAULT ''
			)`,
			`INSERT INTO conversation_summaries VALUES ('11111111-1111-4111-8111-111111111111', '["file:///synthetic/project"]', '00000000-0000-4000-8000-000000000000', 'reviewer', '2026-01-02 03:04:05.000000000+00:00')`,
		})

		reader, err := antigravitydb.OpenReader(ctx, dbPath, time.Second)
		if err != nil {
			t.Fatalf("OpenReader: %v", err)
		}
		defer func() {
			if closeErr := reader.Close(); closeErr != nil {
				t.Errorf("Close: %v", closeErr)
			}
		}()

		row, found, err := reader.Lookup(ctx, "11111111-1111-4111-8111-111111111111")
		if err != nil || !found {
			t.Fatalf("Lookup found=%v err=%v, want true nil", found, err)
		}
		if row.WorkspaceURIsRaw != `["file:///synthetic/project"]` ||
			row.ParentConversationID != "00000000-0000-4000-8000-000000000000" ||
			row.AgentName != "reviewer" ||
			row.LastModifiedTime != "2026-01-02 03:04:05.000000000+00:00" {
			t.Fatalf("unexpected Row: %+v", row)
		}

		_, found, err = reader.Lookup(ctx, "99999999-9999-4999-8999-999999999999")
		if err != nil || found {
			t.Fatalf("Lookup miss found=%v err=%v, want false nil", found, err)
		}
	})

	t.Run("older partial schema", func(t *testing.T) {
		t.Parallel()
		dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")
		seedSyntheticSummariesDB(t, dbPath, []string{
			`CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, workspace_uris text NOT NULL DEFAULT '[]')`,
			`INSERT INTO conversation_summaries VALUES ('22222222-2222-4222-8222-222222222222', '["file:///synthetic/older"]')`,
		})

		reader, err := antigravitydb.OpenReader(ctx, dbPath, 0)
		if err != nil {
			t.Fatalf("OpenReader: %v", err)
		}
		defer func() { _ = reader.Close() }()

		row, found, err := reader.Lookup(ctx, "22222222-2222-4222-8222-222222222222")
		if err != nil || !found {
			t.Fatalf("Lookup found=%v err=%v", found, err)
		}
		if row.WorkspaceURIsRaw != `["file:///synthetic/older"]` || row.AgentName != "" || row.ParentConversationID != "" {
			t.Fatalf("unexpected partial Row: %+v", row)
		}
	})

	t.Run("missing table yields empty lookup", func(t *testing.T) {
		t.Parallel()
		dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")
		seedSyntheticSummariesDB(t, dbPath, []string{`CREATE TABLE unrelated (id text PRIMARY KEY)`})

		reader, err := antigravitydb.OpenReader(ctx, dbPath, 0)
		if err != nil {
			t.Fatalf("OpenReader: %v", err)
		}
		defer func() { _ = reader.Close() }()

		_, found, err := reader.Lookup(ctx, "33333333-3333-4333-8333-333333333333")
		if err != nil || found {
			t.Fatalf("Lookup found=%v err=%v, want false nil", found, err)
		}
	})

	t.Run("nil reader safe", func(t *testing.T) {
		t.Parallel()
		var reader *antigravitydb.Reader
		if _, found, err := reader.Lookup(ctx, "11111111-1111-4111-8111-111111111111"); err != nil || found {
			t.Fatalf("nil Lookup found=%v err=%v, want false nil", found, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("nil Close: %v", err)
		}
	})
}
