package ingest_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

func queryActiveGenerationID(t *testing.T, db *store.Store, sid string) string {
	t.Helper()
	conn, err := db.Pool().Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool().Put(conn)
	var genID string
	if err := sqlitex.ExecuteTransient(conn, `SELECT COALESCE(active_generation_id, '') FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{sid},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			genID = stmt.ColumnText(0)
			return nil
		},
	}); err != nil {
		t.Fatalf("query active_generation_id: %v", err)
	}
	return genID
}

// TestCodexIncompleteParentRetryPipeline verifies that when a Codex child
// session's parent rollout cannot be read on harvest 1, making the child
// incomplete_new, a subsequent harvest with an unchanged child and a now
// readable parent re-parses the child and completes its capture.
func TestCodexIncompleteParentRetryPipeline(t *testing.T) {
	layout := codexAuthorityLayoutByName(t, loadCodexAuthorityLayoutFixture(t), "parent-child-retention")

	root := t.TempDir()
	codexRoot := filepath.Join(root, "sessions")
	peasantDBDir := filepath.Join(root, "peasant-db")
	managedDir := filepath.Join(root, "managed")
	mustMkdir(t, codexRoot)
	mustMkdir(t, peasantDBDir)
	mustMkdir(t, managedDir)

	childPath := filepath.Join(root, filepath.FromSlash(layout.SessionFile))
	mustMkdir(t, filepath.Dir(childPath))
	if err := os.WriteFile(childPath, []byte(layout.Files[layout.SessionFile]), 0o600); err != nil {
		t.Fatalf("write child rollout: %v", err)
	}

	db := openManagedRefreshPipelineStore(t, filepath.Join(peasantDBDir, "peasant.db"), managedDir)

	runHarvest := func(label string) *ingest.PipelineResult {
		t.Helper()
		fs := &ingest.OSFileSystem{}
		cfg := makePipelineConfig(managedDir)
		cfg.Validator = db
		cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
			ingest.HarnessCodex: {
				Paths:   []ingest.ResolvedPath{ingest.ResolvedPath(codexRoot)},
				Enabled: true,
			},
		}
		cfg.StalenessThreshold = 0
		adapters := map[ingest.Harness]ingest.AdapterFactory{
			ingest.HarnessCodex: func(f ingest.FileSystem, g ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
				return ingest.NewCodexAdapter(f, g, s)
			},
		}
		indexers := ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})
		versions := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
		p, err := newTestPipeline(fs, testutil.DefaultGitResolver(), adapters, cfg,
			ingest.WithStore(db),
			ingest.WithMetricsStore(db),
			ingest.WithSalt(db.InstallationSalt()),
			ingest.WithIndexers(indexers),
			ingest.WithLogger(db),
			ingest.WithIndexLogger(db),
			ingest.WithHarvesterVersions(versions),
		)
		if err != nil {
			t.Fatalf("%s: build pipeline: %v", label, err)
		}
		res, err := p.Run(t.Context())
		if err != nil {
			t.Fatalf("%s: run pipeline: %v", label, err)
		}
		return res
	}

	// Harvest 1: parent rollout is missing/unreadable; child becomes incomplete_new.
	res1 := runHarvest("harvest-1")
	if res1.Summary.New != 1 || res1.Summary.Indexed != 1 {
		t.Fatalf("harvest-1 summary = %+v, want New=1 Indexed=1", res1.Summary)
	}
	assertCaptureState(t, db, layout.SessionID, "incomplete", "preview_only", 0, true)

	indexLogCount1 := queryIndexLogCount(t, db, layout.SessionID)
	activeGen1 := queryActiveGenerationID(t, db, layout.SessionID)
	state1, err := db.ReadIndexState(t.Context(), ingest.SessionID(layout.SessionID))
	if err != nil || state1 == nil {
		t.Fatalf("harvest-1 ReadIndexState: state=%v err=%v", state1, err)
	}
	if state1.IncompleteArtifactHash != nil || state1.IncompleteIndexerVersion != nil {
		t.Fatalf("harvest-1 stamped incomplete settle columns (%v, %v) for missing parent rollout; must stay nil so harvest-2 retries", state1.IncompleteArtifactHash, state1.IncompleteIndexerVersion)
	}

	// Materialize the parent rollout before harvest 2; child rollout is unchanged.
	parentPath := filepath.Join(root, filepath.FromSlash(layout.ReferencedFile))
	mustMkdir(t, filepath.Dir(parentPath))
	if err := os.WriteFile(parentPath, []byte(layout.Files[layout.ReferencedFile]), 0o600); err != nil {
		t.Fatalf("write parent rollout: %v", err)
	}

	// Harvest 2: parent is now readable, child is unchanged.
	res2 := runHarvest("harvest-2")
	indexLogCount2 := queryIndexLogCount(t, db, layout.SessionID)
	activeGen2 := queryActiveGenerationID(t, db, layout.SessionID)

	t.Logf("harvest-1: index_log=%d active_gen=%s", indexLogCount1, activeGen1)
	t.Logf("harvest-2: summary=%+v index_log_delta=%d active_gen=%s", res2.Summary, indexLogCount2-indexLogCount1, activeGen2)

	if indexLogCount2-indexLogCount1 != 1 {
		t.Fatalf("harvest-2 child index_log delta = %d, want 1 (child must re-parse when parent becomes readable)", indexLogCount2-indexLogCount1)
	}
	if activeGen1 == "" || activeGen2 == "" || activeGen1 == activeGen2 {
		t.Fatalf("harvest-2 active_generation_id did not advance: before=%q after=%q", activeGen1, activeGen2)
	}
	targetIndexer := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)[ingest.HarnessCodex].IndexerVersion
	assertCaptureState(t, db, layout.SessionID, "complete", "full", targetIndexer, false)
}

type countingCodexIndexer struct {
	*ingest.CodexIndexer
	parses atomic.Int64
}

var (
	_ ingest.Indexer                    = (*countingCodexIndexer)(nil)
	_ ingest.VersionedTranscriptIndexer = (*countingCodexIndexer)(nil)
	_ ingest.GenerationBuilder          = (*countingCodexIndexer)(nil)
)

func (c *countingCodexIndexer) BuildGeneration(ctx context.Context, in ingest.GenerationBuildInput) (ingest.GenerationCandidate, error) {
	c.parses.Add(1)
	return c.CodexIndexer.BuildGeneration(ctx, in)
}

func (c *countingCodexIndexer) IndexTranscript(ctx context.Context, session ingest.DiscoveredSession) ([]schema.SessionEntry, error) {
	c.parses.Add(1)
	return c.CodexIndexer.IndexTranscript(ctx, session)
}

func (c *countingCodexIndexer) IndexTranscriptBytes(ctx context.Context, session ingest.DiscoveredSession, data []byte) ([]schema.SessionEntry, error) {
	c.parses.Add(1)
	return c.CodexIndexer.IndexTranscriptBytes(ctx, session, data)
}

func (c *countingCodexIndexer) IndexTranscriptResult(ctx context.Context, session ingest.DiscoveredSession) (indexformat.Result, error) {
	c.parses.Add(1)
	return c.CodexIndexer.IndexTranscriptResult(ctx, session)
}

func (c *countingCodexIndexer) IndexTranscriptBytesResult(ctx context.Context, session ingest.DiscoveredSession, data []byte) (indexformat.Result, error) {
	c.parses.Add(1)
	return c.CodexIndexer.IndexTranscriptBytesResult(ctx, session, data)
}

func (c *countingCodexIndexer) IndexTranscriptForCapture(ctx context.Context, session ingest.DiscoveredSession) (ingest.TranscriptCaptureResult, error) {
	c.parses.Add(1)
	return c.CodexIndexer.IndexTranscriptForCapture(ctx, session)
}

func (c *countingCodexIndexer) IndexTranscriptBytesForCapture(ctx context.Context, session ingest.DiscoveredSession, data []byte) (ingest.TranscriptCaptureResult, error) {
	c.parses.Add(1)
	return c.CodexIndexer.IndexTranscriptBytesForCapture(ctx, session, data)
}

// TestCodexOwnFileDerivationSettlesPipeline verifies that when a Codex
// session's own session_meta is malformed (subagent_history_start_ordinal < 0),
// an unchanged second harvest settles without re-parsing or re-indexing.
func TestCodexOwnFileDerivationSettlesPipeline(t *testing.T) {
	tc := codexIncompleteSettleCauseByName(t, "derivation-incomplete")

	root := t.TempDir()
	codexRoot := filepath.Join(root, "sessions")
	peasantDBDir := filepath.Join(root, "peasant-db")
	managedDir := filepath.Join(root, "managed")
	mustMkdir(t, codexRoot)
	mustMkdir(t, peasantDBDir)
	mustMkdir(t, managedDir)

	for relPath, content := range tc.Files {
		fullPath := filepath.Join(root, filepath.FromSlash(relPath))
		mustMkdir(t, filepath.Dir(fullPath))
		if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write rollout %s: %v", relPath, err)
		}
	}

	db := openManagedRefreshPipelineStore(t, filepath.Join(peasantDBDir, "peasant.db"), managedDir)

	runHarvest := func(label string) (*ingest.PipelineResult, int64) {
		t.Helper()
		fs := &ingest.OSFileSystem{}
		cfg := makePipelineConfig(managedDir)
		cfg.Validator = db
		cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
			ingest.HarnessCodex: {
				Paths:   []ingest.ResolvedPath{ingest.ResolvedPath(codexRoot)},
				Enabled: true,
			},
		}
		cfg.StalenessThreshold = 0
		adapters := map[ingest.Harness]ingest.AdapterFactory{
			ingest.HarnessCodex: func(f ingest.FileSystem, g ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
				return ingest.NewCodexAdapter(f, g, s)
			},
		}
		indexers := ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})
		counter := &countingCodexIndexer{CodexIndexer: indexers[ingest.HarnessCodex].(*ingest.CodexIndexer)}
		indexers[ingest.HarnessCodex] = counter
		versions := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
		p, err := newTestPipeline(fs, testutil.DefaultGitResolver(), adapters, cfg,
			ingest.WithStore(db),
			ingest.WithMetricsStore(db),
			ingest.WithSalt(db.InstallationSalt()),
			ingest.WithIndexers(indexers),
			ingest.WithLogger(db),
			ingest.WithIndexLogger(db),
			ingest.WithHarvesterVersions(versions),
		)
		if err != nil {
			t.Fatalf("%s: build pipeline: %v", label, err)
		}
		res, err := p.Run(t.Context())
		if err != nil {
			t.Fatalf("%s: run pipeline: %v", label, err)
		}
		return res, counter.parses.Load()
	}

	res1, parses1 := runHarvest("harvest-1")
	if res1.Summary.New != 1 || res1.Summary.Indexed != 1 {
		t.Fatalf("harvest-1 summary = %+v, want New=1 Indexed=1", res1.Summary)
	}
	assertCaptureState(t, db, tc.SessionID, "incomplete", "preview_only", 0, true)
	indexLog1 := queryIndexLogCount(t, db, tc.SessionID)

	res2, parses2 := runHarvest("harvest-2")
	indexLog2 := queryIndexLogCount(t, db, tc.SessionID)
	indexLogDelta := indexLog2 - indexLog1

	t.Logf("harvest-1: parses=%d index_log=%d", parses1, indexLog1)
	t.Logf("harvest-2: parses=%d index_log_delta=%d summary=%+v", parses2, indexLogDelta, res2.Summary)

	if indexLogDelta != 0 || parses2 != 0 {
		t.Fatalf("harvest-2 re-parsed/re-indexed unchanged own-file incomplete session: parses=%d index_log_delta=%d", parses2, indexLogDelta)
	}
	state2, err := db.ReadIndexState(t.Context(), ingest.SessionID(tc.SessionID))
	if err != nil || state2 == nil {
		t.Fatalf("harvest-2 ReadIndexState: state=%v err=%v", state2, err)
	}
	if state2.IncompleteArtifactHash == nil || state2.IncompleteIndexerVersion == nil {
		t.Fatalf("harvest-2 incomplete settle columns = (%v, %v), want non-nil settled stamp", state2.IncompleteArtifactHash, state2.IncompleteIndexerVersion)
	}
}

// TestCodexCrossFileDerivationRetriesPipeline verifies that when a Codex
// session has a cross-file derivation problem (a referenced parent rollout
// with malformed session_meta), an unchanged second harvest still re-parses
// and re-indexes the child.
func TestCodexCrossFileDerivationRetriesPipeline(t *testing.T) {
	tc := codexIncompleteSettleCauseByName(t, "cross-file-derivation")

	root := t.TempDir()
	codexRoot := filepath.Join(root, "sessions")
	peasantDBDir := filepath.Join(root, "peasant-db")
	managedDir := filepath.Join(root, "managed")
	mustMkdir(t, codexRoot)
	mustMkdir(t, peasantDBDir)
	mustMkdir(t, managedDir)

	for relPath, content := range tc.Files {
		fullPath := filepath.Join(root, filepath.FromSlash(relPath))
		mustMkdir(t, filepath.Dir(fullPath))
		if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write rollout %s: %v", relPath, err)
		}
	}

	db := openManagedRefreshPipelineStore(t, filepath.Join(peasantDBDir, "peasant.db"), managedDir)

	runHarvest := func(label string) (*ingest.PipelineResult, int64) {
		t.Helper()
		fs := &ingest.OSFileSystem{}
		cfg := makePipelineConfig(managedDir)
		cfg.Validator = db
		cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
			ingest.HarnessCodex: {
				Paths:   []ingest.ResolvedPath{ingest.ResolvedPath(codexRoot)},
				Enabled: true,
			},
		}
		cfg.StalenessThreshold = 0
		adapters := map[ingest.Harness]ingest.AdapterFactory{
			ingest.HarnessCodex: func(f ingest.FileSystem, g ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
				return ingest.NewCodexAdapter(f, g, s)
			},
		}
		indexers := ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})
		counter := &countingCodexIndexer{CodexIndexer: indexers[ingest.HarnessCodex].(*ingest.CodexIndexer)}
		indexers[ingest.HarnessCodex] = counter
		versions := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
		p, err := newTestPipeline(fs, testutil.DefaultGitResolver(), adapters, cfg,
			ingest.WithStore(db),
			ingest.WithMetricsStore(db),
			ingest.WithSalt(db.InstallationSalt()),
			ingest.WithIndexers(indexers),
			ingest.WithLogger(db),
			ingest.WithIndexLogger(db),
			ingest.WithHarvesterVersions(versions),
		)
		if err != nil {
			t.Fatalf("%s: build pipeline: %v", label, err)
		}
		res, err := p.Run(t.Context())
		if err != nil {
			t.Fatalf("%s: run pipeline: %v", label, err)
		}
		return res, counter.parses.Load()
	}

	res1, parses1 := runHarvest("harvest-1")
	if res1.Summary.New != 2 || res1.Summary.Indexed != 2 {
		t.Fatalf("harvest-1 summary = %+v, want New=2 Indexed=2", res1.Summary)
	}
	assertCaptureState(t, db, tc.SessionID, "incomplete", "preview_only", 0, true)
	indexLog1 := queryIndexLogCount(t, db, tc.SessionID)

	res2, parses2 := runHarvest("harvest-2")
	indexLog2 := queryIndexLogCount(t, db, tc.SessionID)
	indexLogDelta := indexLog2 - indexLog1

	t.Logf("harvest-1: parses=%d index_log=%d", parses1, indexLog1)
	t.Logf("harvest-2: parses=%d index_log_delta=%d summary=%+v", parses2, indexLogDelta, res2.Summary)

	if indexLogDelta != 1 || parses2 == 0 {
		t.Fatalf("harvest-2 did not retry cross-file derivation incomplete session: parses=%d index_log_delta=%d", parses2, indexLogDelta)
	}
	state2, err := db.ReadIndexState(t.Context(), ingest.SessionID(tc.SessionID))
	if err != nil || state2 == nil {
		t.Fatalf("harvest-2 ReadIndexState: state=%v err=%v", state2, err)
	}
	if state2.IncompleteArtifactHash != nil || state2.IncompleteIndexerVersion != nil {
		t.Fatalf("harvest-2 stamped incomplete settle columns = (%v, %v), want nil so cross-file derivation retries", state2.IncompleteArtifactHash, state2.IncompleteIndexerVersion)
	}
}
