package store_test

import (
	"testing"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// TestMigrationV83Applies verifies that migration v83 adds the nullable
// repository column to both commit projections and nothing else. Absent or
// empty means the commit belongs to the session's own git_remote, which is
// every existing row's state, so the migration writes no row and needs no
// backfill.
func TestMigrationV83Applies(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	conn := takeConn(t, s.PoolForTest())
	defer s.PoolForTest().Put(conn)

	for _, table := range []string{"session_commits", "session_generation_commits"} {
		column := queryInt(t, conn, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name='repository' AND type='TEXT' AND "notnull"=0 AND dflt_value IS NULL AND pk=0`, table)
		if column != 1 {
			t.Errorf("%s has no nullable TEXT repository column without a default", table)
		}
	}

	// The column adds no index: a session's commits are read by session_id,
	// which the existing primary key and indexes already serve.
	indexCount := queryInt(t, conn, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name LIKE '%repository%'`)
	if indexCount != 0 {
		t.Errorf("migration v83 created %d repository indexes, want none", indexCount)
	}

	uv := queryInt(t, conn, `PRAGMA user_version`)
	if uv < 83 {
		t.Errorf("user_version: expected >= 83, got %d", uv)
	}

	// An existing-shape row reads back with an empty repository.
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO projects(project_hash, canonical_cwd) VALUES ('v83-project', '/synthetic/v83')`, nil); err != nil {
		t.Fatalf("insert project sentinel: %v", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO host_slugs(opaque_id, host_slug) VALUES ('v83-host', 'v83-host')`, nil); err != nil {
		t.Fatalf("insert host slug sentinel: %v", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO sessions(session_id, model_harness, model_id, opaque_host_id, project_hash, start_ms, end_ms, ingested_ms, source_path, source_format, schema_version)
VALUES ('v83-commits', 'claude-code', 'm', 'v83-host', 'v83-project', 1, 2, 3, '/s.jsonl', 'jsonl', 11)`, nil); err != nil {
		t.Fatalf("insert session sentinel: %v", err)
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_commits(session_id, commit_hash, message) VALUES ('v83-commits', 'v83hash', 'subject')`, nil); err != nil {
		t.Fatalf("insert commit sentinel: %v", err)
	}
	err := sqlitex.ExecuteTransient(conn, `SELECT commit_hash, COALESCE(repository, '') FROM session_commits WHERE session_id = 'v83-commits'`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			if stmt.ColumnText(0) != "v83hash" || stmt.ColumnText(1) != "" {
				t.Errorf("legacy row reads back hash %q repository %q, want v83hash and empty", stmt.ColumnText(0), stmt.ColumnText(1))
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("read commit sentinel: %v", err)
	}
}
