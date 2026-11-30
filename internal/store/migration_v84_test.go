package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

func TestMigrationV84IncompleteSettleColumns(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "artifacts")
	artifacts, err := NewOSGenerationArtifactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	locks, err := NewFileSessionLocker(root)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "v84.db")
	db, err := Open(dbPath, WithIndexFormats(V2IndexFormat()), WithGenerationArtifacts(artifacts, locks))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	sid := "84848484-8484-4848-8484-848484848401"
	projectHash := strings.Repeat("a", 64)
	artifactHash := strings.Repeat("b", 64)
	parsedID, err := schema.NewSessionID(sid)
	if err != nil {
		t.Fatal(err)
	}
	parsedProject, err := schema.NewProjectHash(projectHash)
	if err != nil {
		t.Fatal(err)
	}
	ingested := int64(2500)
	if err := db.InsertSessions(ctx, []ingest.StoreEntry{{
		Metadata: &ingest.UnifiedMetadata{
			SessionID:     parsedID,
			ModelHarness:  ingest.HarnessOpenCode,
			Model:         "synthetic-model",
			HostSlug:      "fixture-host",
			SchemaVersion: ingest.CurrentSchemaVersion,
			Timestamp:     ingest.TimestampInfo{Start: 1000, End: 2000, Ingested: &ingested},
			Project:       ingest.ProjectInfo{Name: "repo", Hash: parsedProject, FilePath: "/tmp/repo"},
			Source:        ingest.SourceInfo{Format: ingest.SourceFormatJSON, FilePath: "/tmp/opencode.db"},
		},
	}}); err != nil {
		t.Fatalf("insert session: %v", err)
	}

	conn, err := db.Pool().Take(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET artifact_hash = ? WHERE session_id = ?`, &sqlitex.ExecOptions{Args: []any{artifactHash, sid}}); err != nil {
		db.Pool().Put(conn)
		t.Fatal(err)
	}
	// CHECK constraints reject malformed hash and non-positive producer revision.
	if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET incomplete_artifact_hash = 'bad' WHERE session_id = ?`, &sqlitex.ExecOptions{Args: []any{sid}}); err == nil {
		db.Pool().Put(conn)
		t.Fatal("expected CHECK failure for malformed incomplete_artifact_hash")
	}
	if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET incomplete_indexer_version = 0 WHERE session_id = ?`, &sqlitex.ExecOptions{Args: []any{sid}}); err == nil {
		db.Pool().Put(conn)
		t.Fatal("expected CHECK failure for non-positive incomplete_indexer_version")
	}
	db.Pool().Put(conn)

	// Activating incomplete_new records settle columns while leaving index_version=0 and indexed_at=NULL.
	gen1, blobs1 := buildIncompleteGeneration(t, parsedID, "gen-v84-incomplete", "prefix", "in", "out")
	adapterVer := 6
	gen1.Generation.Metadata.AdapterVersion = &adapterVer
	if _, err := db.ActivateGeneration(ctx, GenerationActivation{
		Generation:       gen1,
		Blobs:            blobs1,
		IndexerVersion:   22,
		IndexedAtMs:      1000,
		IncompleteSettle: ingest.IncompleteSettleAllowed,
	}); err != nil {
		t.Fatalf("activate incomplete_new: %v", err)
	}
	state1, err := db.ReadIndexState(ctx, ingest.SessionID(sid))
	if err != nil || state1 == nil {
		t.Fatalf("ReadIndexState after incomplete_new: %v", err)
	}
	if state1.IndexerVersion != 0 || state1.IndexedAt != nil {
		t.Fatalf("incomplete_new stamped index_version=%d indexed_at=%v, want 0 and nil", state1.IndexerVersion, state1.IndexedAt)
	}
	if state1.IncompleteArtifactHash == nil || *state1.IncompleteArtifactHash != artifactHash {
		t.Fatalf("IncompleteArtifactHash = %v, want %q", state1.IncompleteArtifactHash, artifactHash)
	}
	if state1.IncompleteIndexerVersion == nil || *state1.IncompleteIndexerVersion != 22 {
		t.Fatalf("IncompleteIndexerVersion = %v, want 22", state1.IncompleteIndexerVersion)
	}

	// Activating complete clears incomplete settle columns.
	gen2, blobs2 := buildIncompleteGeneration(t, parsedID, "gen-v84-complete", "full", "in", "out")
	gen2.Generation.Completeness = indexformat.GenerationCompletenessComplete
	gen2.Generation.Metadata.AdapterVersion = &adapterVer
	subCount := int64(1)
	gen2.Generation.Metadata.Stats.InputSubmissionCount = &subCount
	if _, err := db.ActivateGeneration(ctx, GenerationActivation{
		Generation:     gen2,
		Blobs:          blobs2,
		IndexerVersion: 22,
		IndexedAtMs:    2000,
	}); err != nil {
		t.Fatalf("activate complete: %v", err)
	}
	state2, err := db.ReadIndexState(ctx, ingest.SessionID(sid))
	if err != nil || state2 == nil {
		t.Fatalf("ReadIndexState after complete: %v", err)
	}
	if state2.IncompleteArtifactHash != nil || state2.IncompleteIndexerVersion != nil {
		t.Fatalf("complete generation left incomplete settle columns: hash=%v version=%v", state2.IncompleteArtifactHash, state2.IncompleteIndexerVersion)
	}
}

// TestMigrationV84UpgradeFromV78 proves an older V78 store upgrades cleanly
// through V84, with V84 adding the incomplete settle columns and CHECK
// constraints.
func TestMigrationV84UpgradeFromV78(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "v78.db")
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite, sqlite.OpenCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()

	if err := migrateFrozenSchema(t, conn, 78); err != nil {
		t.Fatalf("seed V78 schema: %v", err)
	}
	preCols := v83Columns(t, conn, "sessions")
	if slices.Contains(preCols, "incomplete_artifact_hash") || slices.Contains(preCols, "incomplete_indexer_version") {
		t.Fatalf("V78 sessions unexpectedly contains V84 columns: %v", preCols)
	}

	if err := migrateFrozenSchema(t, conn, CurrentSchemaVersion()); err != nil {
		t.Fatalf("upgrade V78 store through V84: %v", err)
	}
	if got := v83UserVersion(t, conn); got != CurrentSchemaVersion() {
		t.Fatalf("upgraded user_version = %d, want %d", got, CurrentSchemaVersion())
	}
	postCols := v83Columns(t, conn, "sessions")
	if !slices.Contains(postCols, "incomplete_artifact_hash") || !slices.Contains(postCols, "incomplete_indexer_version") {
		t.Fatalf("upgraded sessions missing V84 columns: %v", postCols)
	}
}
