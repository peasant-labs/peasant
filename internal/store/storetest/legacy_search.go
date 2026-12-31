package storetest

import (
	"context"
	"testing"

	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// legacySearchIndexScript re-creates the retired session_entries_fts index
// and points the three session_entries triggers at it: the shape migration
// v75 left behind. The trigger text mirrors the retired triggers (store's
// shared migrateSearchTrigger definitions with only the table name
// swapped, which is exactly how they read); this package cannot reference
// those unexported definitions, so the SQL is spelled out here and kept in
// step with them by the transition-window tests that assert both indexes.
const legacySearchIndexScript = `DROP TRIGGER IF EXISTS session_entries_ai;
DROP TRIGGER IF EXISTS session_entries_ad;
DROP TRIGGER IF EXISTS session_entries_au;
CREATE VIRTUAL TABLE session_entries_fts USING fts5(
    content_preview,
    tool_input,
    tool_output,
    session_id UNINDEXED,
    entry_index UNINDEXED,
    content='session_entries',
    content_rowid='rowid',
    tokenize='unicode61 remove_diacritics 2'
);
CREATE TRIGGER session_entries_ai AFTER INSERT ON session_entries BEGIN
    INSERT INTO session_entries_fts(rowid, content_preview, tool_input, tool_output, session_id, entry_index)
    VALUES (new.rowid, new.content_preview, new.tool_input, new.tool_output, new.session_id, new.entry_index);
END;
CREATE TRIGGER session_entries_ad AFTER DELETE ON session_entries BEGIN
    INSERT INTO session_entries_fts(session_entries_fts, rowid, content_preview, tool_input, tool_output, session_id, entry_index)
    VALUES ('delete', old.rowid, old.content_preview, old.tool_input, old.tool_output, old.session_id, old.entry_index);
END;
CREATE TRIGGER session_entries_au AFTER UPDATE ON session_entries BEGIN
    INSERT INTO session_entries_fts(session_entries_fts, rowid, content_preview, tool_input, tool_output, session_id, entry_index)
    VALUES ('delete', old.rowid, old.content_preview, old.tool_input, old.tool_output, old.session_id, old.entry_index);
    INSERT INTO session_entries_fts(rowid, content_preview, tool_input, tool_output, session_id, entry_index)
    VALUES (new.rowid, new.content_preview, new.tool_input, new.tool_output, new.session_id, new.entry_index);
END;`

// SeedLegacySearchIndex reconstructs the pre-consolidation dual-index state
// on a store V76 already consolidated at open: the union entries triggers
// give way to the retired session_entries_fts index and its three sync
// triggers, so transition-window reads and migrateConsolidateSearch have the
// retired side to work with.
// Production can no longer reach this state (Open applies V76 first); only
// tests of the transition window rebuild it.
func SeedLegacySearchIndex(t *testing.T, s *store.Store) {
	t.Helper()
	conn, err := s.Pool().Take(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool().Put(conn)
	if err := sqlitex.ExecuteScript(conn, legacySearchIndexScript, nil); err != nil {
		t.Fatalf("seed the retired search index: %v", err)
	}
}

// undoImportProfileScript undoes what migration v79 adds, so a store
// built from the current schema can be stamped as an earlier version and have
// that migration applied to it again: the index_log timing columns, the stage
// table, the outcome lookup tables, and the reason-id shape of
// ingest_run_outcomes, which returns to its kind and reason text columns.
const undoImportProfileScript = `
ALTER TABLE index_log DROP COLUMN parse_ms;
ALTER TABLE index_log DROP COLUMN write_ms;
ALTER TABLE index_log DROP COLUMN bytes;
DROP TABLE ingest_run_stages;
DROP INDEX idx_ingest_run_outcomes_run;
DROP TABLE ingest_run_outcomes;
DROP TABLE ingest_outcome_reasons;
DROP TABLE ingest_outcome_kinds;
CREATE TABLE ingest_run_outcomes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id INTEGER NOT NULL REFERENCES ingest_log(id) ON DELETE CASCADE,
    session_id TEXT,
    kind TEXT NOT NULL CHECK(kind IN ('worker_error', 'diagnostic')),
    reason_code TEXT NOT NULL CHECK(length(reason_code) > 0),
    created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_ingest_run_outcomes_run ON ingest_run_outcomes(run_id, id);
`

// undoMappingSetScript undoes migration v82: the generation catalog's
// mapping-set column. Both legacy builders start with no generation row.
const undoMappingSetScript = `
ALTER TABLE session_generations DROP COLUMN mapping_set_id;
`

// undoCommitRepositoryScript undoes migration v85: the repository column on
// the session commit projections, so a store built from the current schema
// can be stamped as an earlier version and have that migration applied again.
const undoCommitRepositoryScript = `
ALTER TABLE session_commits DROP COLUMN repository;
ALTER TABLE session_generation_commits DROP COLUMN repository;
`

// undoRedactedProjectionsScript undoes migration v86: the tables of stored
// redactions, choices and reviews.
const undoRedactedProjectionsScript = `
DROP TRIGGER session_entry_bodies_keep_choices;
DROP TABLE session_reviews;
DROP TABLE session_redaction_suggestions;
DROP TABLE session_redaction_choices;
DROP TABLE session_redacted_projections;
DROP TABLE session_redaction_findings;
`

// undoLocalOwnerAndIncompleteSettleScript undoes migrations v83 and v84: the
// local owner tables/columns and the incomplete active generation settle
// columns on sessions. sessions_parent_state_au is dropped first because
// SQLite refuses DROP COLUMN on columns named in an AFTER UPDATE OF trigger.
const undoLocalOwnerAndIncompleteSettleScript = `
DROP TRIGGER IF EXISTS sessions_parent_state_au;
DROP INDEX IF EXISTS idx_sessions_owner_claim;
DROP INDEX IF EXISTS idx_annotations_owner_claim;
DROP TABLE IF EXISTS owner_claims;
DROP TABLE IF EXISTS local_owner;
ALTER TABLE sessions DROP COLUMN owner_claim_id;
ALTER TABLE sessions DROP COLUMN incomplete_artifact_hash;
ALTER TABLE sessions DROP COLUMN incomplete_indexer_version;
ALTER TABLE annotations DROP COLUMN owner_claim_id;
`

// Both legacy builders start with an empty availability ledger. Restore the
// pre-lane shape before stamping a version earlier than the lane migration.
const undoSourceDiagnosticLanesScript = `
DROP TABLE session_source_unavailability;
CREATE TABLE session_source_unavailability (
 session_id TEXT PRIMARY KEY REFERENCES sessions(session_id) ON DELETE CASCADE,
 reason TEXT NOT NULL CHECK (reason IN ('original-source-unavailable-no-usable-saved-copy','original-source-present-record-unusable'))
) STRICT;
`

// BuildCleanV75Store writes a real, clean version-75 store at path: it opens
// the current schema (so every table, view, and trigger is the shipped
// shape), seeds one session entry through the live triggers, then undoes
// exactly what migration v76 changes - it re-creates the retired
// session_entries_fts index with the v75 definition, points the three
// session_entries triggers back at it, rebuilds it from session_entries so
// both search indexes agree, undoes the later migrations, and stamps
// user_version 75. Migration v76 only re-points those triggers and drops that
// index, so the result is the v75 schema with no residue: upgrading it runs
// v76 on the targeted-insert path. Undoing the later migrations drops
// pending_recounts (v77), the import profile tables and columns (v79), the
// source diagnostic lanes (v81) and the mapping-set column (v82), so
// the chain from 75 creates them again instead of colliding.
func BuildCleanV75Store(t *testing.T, path string) {
	t.Helper()
	s, err := store.Open(path, store.WithSkipLocalOwnerBootstrap())
	if err != nil {
		t.Fatalf("open the current schema to build a v75 store: %v", err)
	}
	const sessionID = "cccccccc-3333-4333-8333-cccccccccccc"
	SeedSession(t, s, sessionID)
	SeedSessionEntry(t, s, sessionID, 0)
	if err := s.Close(); err != nil {
		t.Fatalf("close the seeded store: %v", err)
	}
	conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("reopen the seeded store raw: %v", err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the v75 store: %v", err)
		}
	}()
	if err := sqlitex.ExecuteScript(conn, legacySearchIndexScript+undoImportProfileScript+undoSourceDiagnosticLanesScript+undoMappingSetScript+undoCommitRepositoryScript+undoRedactedProjectionsScript+`
INSERT INTO session_entries_fts(session_entries_fts) VALUES('rebuild');
DROP TABLE pending_recounts;
-- The store was built at head. Remove the later local-owner and incomplete-settle
-- artifacts so the file is a coherent V75 database: in particular sessions must
-- not already carry owner_claim_id when V78 rebuilds the table or
-- incomplete_artifact_hash when V84 adds it.
`+undoLocalOwnerAndIncompleteSettleScript+`
PRAGMA user_version = 75;`, nil); err != nil {
		t.Fatalf("restore the v75 search index shape: %v", err)
	}
}

// BuildRecountOwedHeadStore writes a real store at the head schema that
// holds one session and still owes the turn count recount: the marker row
// migration 77 writes ('turn_counts' in pending_recounts, see
// internal/store/schema_v77.go) is present, as if the recount that follows
// that migration never committed. Open refuses it as behind, and its upgrade
// plan is the one recount step.
func BuildRecountOwedHeadStore(t *testing.T, path string) {
	t.Helper()
	s, err := store.Open(path)
	if err != nil {
		t.Fatalf("open the current schema to build a store that owes its recount: %v", err)
	}
	const sessionID = "dddddddd-4444-4444-8444-dddddddddddd"
	SeedSession(t, s, sessionID)
	SeedSessionEntry(t, s, sessionID, 0)
	if err := s.Close(); err != nil {
		t.Fatalf("close the seeded store: %v", err)
	}
	conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("reopen the seeded store raw: %v", err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the store that owes its recount: %v", err)
		}
	}()
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO pending_recounts(name) VALUES('turn_counts')`, nil); err != nil {
		t.Fatalf("mark the turn count recount as owed: %v", err)
	}
}

// BuildQuickV78Store writes a real version-78 store that holds no session:
// the current schema with migrations v79 and v81 through v86 undone, stamped
// 78. Its availability ledger is empty, so its upgrade plan contains
// only quick steps. Every store below 78 plans step 78, which copies the
// session tables and is long, so this is the quick behind store an entry-point
// policy test needs.
func BuildQuickV78Store(t *testing.T, path string) {
	t.Helper()
	s, err := store.Open(path)
	if err != nil {
		t.Fatalf("open the current schema to build a v78 store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close the new store: %v", err)
	}
	conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("reopen the new store raw: %v", err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the v78 store: %v", err)
		}
	}()
	if err := sqlitex.ExecuteScript(conn, undoImportProfileScript+undoSourceDiagnosticLanesScript+undoMappingSetScript+undoCommitRepositoryScript+undoRedactedProjectionsScript+undoLocalOwnerAndIncompleteSettleScript+`
PRAGMA user_version = 78;`, nil); err != nil {
		t.Fatalf("restore the v78 shape: %v", err)
	}
}
