package store

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

func TestIncompleteSettleRetryRequiredSkipsStamp(t *testing.T) {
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
	db, err := Open(filepath.Join(t.TempDir(), "settle.db"), WithIndexFormats(V2IndexFormat()), WithGenerationArtifacts(artifacts, locks))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	sid := "84848484-8484-4848-8484-848484848499"
	parsedID, err := schema.NewSessionID(sid)
	if err != nil {
		t.Fatal(err)
	}
	parsedProject, err := schema.NewProjectHash(strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	artifactHash := strings.Repeat("c", 64)
	ingested := int64(2500)
	if err := db.InsertSessions(ctx, []ingest.StoreEntry{{
		Metadata: &ingest.UnifiedMetadata{
			SessionID:     parsedID,
			ModelHarness:  ingest.HarnessCodex,
			Model:         "synthetic-model",
			HostSlug:      "fixture-host",
			SchemaVersion: ingest.CurrentSchemaVersion,
			Timestamp:     ingest.TimestampInfo{Start: 1000, End: 2000, Ingested: &ingested},
			Project:       ingest.ProjectInfo{Name: "repo", Hash: parsedProject, FilePath: "/tmp/repo"},
			Source:        ingest.SourceInfo{Format: ingest.SourceFormatJSONL, FilePath: "/tmp/rollout.jsonl"},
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
	db.Pool().Put(conn)

	adapterVer := 4
	gen1, blobs1 := buildIncompleteGeneration(t, parsedID, "gen-settle-allowed", "prefix", "in1", "out1")
	gen1.Generation.Metadata.AdapterVersion = &adapterVer
	if _, err := db.ActivateGeneration(ctx, GenerationActivation{
		Generation:       gen1,
		Blobs:            blobs1,
		IndexerVersion:   24,
		IndexedAtMs:      1000,
		IncompleteSettle: ingest.IncompleteSettleAllowed,
	}); err != nil {
		t.Fatalf("activate allowed: %v", err)
	}
	state1, err := db.ReadIndexState(ctx, ingest.SessionID(sid))
	if err != nil || state1 == nil {
		t.Fatalf("ReadIndexState after allowed: %v", err)
	}
	if state1.IncompleteArtifactHash == nil || state1.IncompleteIndexerVersion == nil {
		t.Fatalf("allowed incomplete_new did not stamp settle columns: (%v, %v)", state1.IncompleteArtifactHash, state1.IncompleteIndexerVersion)
	}

	// RetryRequired skips the stamp and clears any previously stamped values.
	gen2, blobs2 := buildIncompleteGeneration(t, parsedID, "gen-settle-retry", "prefix-retry", "in2", "out2")
	gen2.Generation.Metadata.AdapterVersion = &adapterVer
	batchRes := db.ActivateGenerationBatch(ctx, []GenerationActivation{{
		Generation:       gen2,
		Blobs:            blobs2,
		IndexerVersion:   24,
		IndexedAtMs:      2000,
		IncompleteSettle: ingest.IncompleteSettleRetryRequired,
	}})
	if len(batchRes) != 1 || batchRes[0].Err != nil {
		t.Fatalf("activate retry-required batch = %+v", batchRes)
	}
	state2, err := db.ReadIndexState(ctx, ingest.SessionID(sid))
	if err != nil || state2 == nil {
		t.Fatalf("ReadIndexState after retry-required: %v", err)
	}
	if state2.IncompleteArtifactHash != nil || state2.IncompleteIndexerVersion != nil {
		t.Fatalf("retry-required incomplete_new left settle columns set: (%v, %v)", state2.IncompleteArtifactHash, state2.IncompleteIndexerVersion)
	}
}
