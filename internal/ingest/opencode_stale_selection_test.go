package ingest_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

type countingSelectionStore struct {
	*store.Store
	targetSession      ingest.SessionID
	staleAdapterHits   atomic.Int64
	staleIndexHits     atomic.Int64
	staleAdapterTotals atomic.Int64
	staleIndexTotals   atomic.Int64
}

func (s *countingSelectionStore) resetCounts() {
	s.staleAdapterHits.Store(0)
	s.staleIndexHits.Store(0)
	s.staleAdapterTotals.Store(0)
	s.staleIndexTotals.Store(0)
}

func (s *countingSelectionStore) ListStaleAdapterSessions(ctx context.Context, targets map[ingest.Harness]ingest.HarvesterVersions, nativeRefreshVersions []int, scope ingest.StoreScope) ([]ingest.SessionID, error) {
	ids, err := s.Store.ListStaleAdapterSessions(ctx, targets, nativeRefreshVersions, scope)
	if err == nil {
		s.staleAdapterTotals.Add(int64(len(ids)))
		if slices.Contains(ids, s.targetSession) {
			s.staleAdapterHits.Add(1)
		}
	}
	return ids, err
}

func (s *countingSelectionStore) ListStaleIndexSessions(ctx context.Context, targets map[ingest.Harness]ingest.HarvesterVersions, scope ingest.StoreScope) ([]ingest.SessionID, error) {
	ids, err := s.Store.ListStaleIndexSessions(ctx, targets, scope)
	if err == nil {
		s.staleIndexTotals.Add(int64(len(ids)))
		if slices.Contains(ids, s.targetSession) {
			s.staleIndexHits.Add(1)
		}
	}
	return ids, err
}

type countingOSFS struct {
	*ingest.OSFileSystem
	managedDir      string
	transcriptReads atomic.Int64
	metaReads       atomic.Int64
}

var _ ingest.FileSystem = (*countingOSFS)(nil)

func (f *countingOSFS) resetCounts() {
	f.transcriptReads.Store(0)
	f.metaReads.Store(0)
}

func (f *countingOSFS) ReadFile(path string) ([]byte, error) {
	if strings.HasPrefix(path, f.managedDir) {
		switch {
		case strings.HasSuffix(path, openCodeV2SwitchTranscriptSuffix):
			f.transcriptReads.Add(1)
		case strings.HasSuffix(path, "metadata.json"):
			f.metaReads.Add(1)
		}
	}
	return f.OSFileSystem.ReadFile(path)
}

func runCountingLegacyHarvest(t testing.TB, h *openCodeV2SwitchHarness, cs *countingSelectionStore, fs ingest.FileSystem) (*ingest.PipelineResult, int) {
	t.Helper()
	cfg := makePipelineConfig(h.managedDir)
	cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
		ingest.HarnessOpenCode: {Paths: []ingest.ResolvedPath{ingest.ResolvedPath(h.sourceRoot)}, Enabled: true},
	}
	cfg.StalenessThreshold = 0
	cfg.Validator = cs.Store
	env := mountedCurrentEnvironment{
		"OPENCODE_DB": h.nativeDBPath,
	}
	osFS := &ingest.OSFileSystem{}
	git := &openCodeOracleGitResolver{
		remote:   openCodeOracleDefaultRemote,
		branch:   openCodeOracleDefaultBranch,
		tracking: openCodeOracleDefaultTracking,
	}
	inner, err := ingest.NewOpenCodeAdapterWithCandidateProbe(
		fs, git, h.db.InstallationSalt(), "latest", env, osFS, ingest.OpenOpenCodeSQLiteSource, ingest.DefaultOpenCodeSQLiteSourceOptions(),
	)
	if err != nil {
		t.Fatalf("NewOpenCodeAdapterWithCandidateProbe: %v", err)
	}
	countingAdapter := &countingOpenCodeAdapter{OpenCodeAdapter: inner}
	adapters := map[ingest.Harness]ingest.AdapterFactory{
		ingest.HarnessOpenCode: func(ingest.FileSystem, ingest.GitResolver, salt.Salt) ingest.SourceAdapter {
			return countingAdapter
		},
	}
	opts := []ingest.PipelineOption{
		ingest.WithStore(cs),
		ingest.WithMetricsStore(cs),
		ingest.WithSalt(h.db.InstallationSalt()),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
		ingest.WithLogger(h.db),
		ingest.WithIndexLogger(h.db),
	}
	p, err := newTestPipeline(fs, git, adapters, cfg, opts...)
	if err != nil {
		t.Fatalf("newTestPipeline: %v", err)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("pipeline run: %v", err)
	}
	if res.Summary.Errors != 0 {
		t.Fatalf("pipeline errors = %d, storeErr = %v", res.Summary.Errors, res.Summary.StoreError)
	}
	return res, int(countingAdapter.nativeCaptures.Load())
}

func runCountingRunningHarvest(t *testing.T, cs *countingSelectionStore, fs *countingOSFS, sourceDir, nativeDBPath, managedDir string) *ingest.PipelineResult {
	t.Helper()
	cfg := makePipelineConfig(managedDir)
	cfg.Validator = cs.Store
	cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
		ingest.HarnessOpenCode: {Paths: []ingest.ResolvedPath{ingest.ResolvedPath(sourceDir)}, Enabled: true},
	}
	cfg.StalenessThreshold = 0

	env := runningOpenCodeEnv{"OPENCODE_DB": nativeDBPath}
	osFS := fs.OSFileSystem
	adapters := map[ingest.Harness]ingest.AdapterFactory{
		ingest.HarnessOpenCode: func(f ingest.FileSystem, g ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
			adapter, err := ingest.NewOpenCodeAdapterWithCandidateProbe(
				f, g, s, "latest", env, osFS, ingest.OpenOpenCodeSQLiteSource, ingest.DefaultOpenCodeSQLiteSourceOptions(),
			)
			if err != nil {
				t.Errorf("NewOpenCodeAdapterWithCandidateProbe: %v", err)
				return nil
			}
			return adapter
		},
	}
	opts := []ingest.PipelineOption{
		ingest.WithStore(cs),
		ingest.WithMetricsStore(cs),
		ingest.WithSalt(cs.InstallationSalt()),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
		ingest.WithLogger(cs.Store),
		ingest.WithIndexLogger(cs.Store),
	}
	p, err := newTestPipeline(fs, testutil.DefaultGitResolver(), adapters, cfg, opts...)
	if err != nil {
		t.Fatalf("build pipeline: %v", err)
	}
	res, err := p.Run(t.Context())
	if err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	if res.Summary.Errors != 0 {
		t.Fatalf("pipeline errors = %d, storeErr = %v", res.Summary.Errors, res.Summary.StoreError)
	}
	return res
}

func TestOpenCodeLegacyStaleAdapterSelection_ManagedStore(t *testing.T) {
	t.Parallel()
	h := newOpenCodeV2SwitchHarness(t, true)
	memFS := testutil.NewMemFS()
	if err := memFS.MkdirAll(h.managedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	countingFS := testutil.NewCountingFS(memFS)
	sid := ingest.SessionID("ses_legacyadapter0001")
	seedV1OpenCodeDB(t, h.nativeDBPath, h.repoDir, string(sid), 1)
	cs := &countingSelectionStore{Store: h.db, targetSession: sid}

	h1Res, h1Captures := runCountingLegacyHarvest(t, h, cs, countingFS)
	if h1Res.Summary.Indexed != 1 || h1Captures != 1 {
		t.Fatalf("harvest 1 indexed=%d captures=%d, want 1 and 1", h1Res.Summary.Indexed, h1Captures)
	}
	var adapterVersion int
	conn, err := h.db.Pool().Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `SELECT COALESCE(adapter_version, 0) FROM sessions WHERE session_id = ?1`, &sqlitex.ExecOptions{
		Args: []any{string(sid)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			adapterVersion = stmt.ColumnInt(0)
			return nil
		},
	}); err != nil {
		h.db.Pool().Put(conn)
		t.Fatal(err)
	}
	h.db.Pool().Put(conn)
	baselineAdapter := ingest.HarvesterVersionRegistry[ingest.HarnessOpenCode].AdapterVersion
	if adapterVersion != baselineAdapter {
		execSwitchStoreSQL(t, h.db, `UPDATE sessions SET adapter_version = ?1 WHERE session_id = ?2`, baselineAdapter, string(sid))
	}

	countingFS.ResetCounts()
	cs.resetCounts()
	h2Res, h2Captures := runCountingLegacyHarvest(t, h, cs, countingFS)
	metaReads := countManagedMetadataReads(countingFS, h.managedDir)
	transcriptReads := countManagedTranscriptReads(countingFS, h.managedDir)
	t.Logf("CHECK1 H2 (h1Adapter=%d, seeded=%d): staleAdapterHits=%d staleAdapterTotals=%d metaReads=%d transcriptReads=%d nativeCaptures=%d parses=%d indexed=%d",
		adapterVersion, baselineAdapter, cs.staleAdapterHits.Load(), cs.staleAdapterTotals.Load(), metaReads, transcriptReads, h2Captures, routeParses(h2Res), h2Res.Summary.Indexed)
	if cs.staleAdapterHits.Load() != 0 {
		t.Fatalf("H2 ListStaleAdapterSessions hits = %d, want 0", cs.staleAdapterHits.Load())
	}
	if routeParses(h2Res) != 0 || h2Res.Summary.Indexed != 0 {
		t.Fatalf("H2 parses=%d indexed=%d, want 0 and 0", routeParses(h2Res), h2Res.Summary.Indexed)
	}

	countingFS.ResetCounts()
	cs.resetCounts()
	h3Res, h3Captures := runCountingLegacyHarvest(t, h, cs, countingFS)
	metaReads3 := countManagedMetadataReads(countingFS, h.managedDir)
	transcriptReads3 := countManagedTranscriptReads(countingFS, h.managedDir)
	t.Logf("CHECK1 H3: staleAdapterHits=%d staleAdapterTotals=%d metaReads=%d transcriptReads=%d nativeCaptures=%d parses=%d indexed=%d",
		cs.staleAdapterHits.Load(), cs.staleAdapterTotals.Load(), metaReads3, transcriptReads3, h3Captures, routeParses(h3Res), h3Res.Summary.Indexed)
	if cs.staleAdapterHits.Load() != 0 {
		t.Fatalf("H3 ListStaleAdapterSessions hits = %d, want 0", cs.staleAdapterHits.Load())
	}
	if routeParses(h3Res) != 0 || h3Res.Summary.Indexed != 0 {
		t.Fatalf("H3 parses=%d indexed=%d, want 0 and 0", routeParses(h3Res), h3Res.Summary.Indexed)
	}
}

func TestOpenCodeRunningSessionStaleIndexSelection_ManagedStore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	sourceDir := filepath.Join(root, "native")
	nativeDBPath := filepath.Join(sourceDir, "opencode.db")
	peasantDBDir := filepath.Join(root, "peasant-db")
	managedDir := filepath.Join(root, "managed")
	mustMkdir(t, repoDir)
	mustMkdir(t, peasantDBDir)
	mustMkdir(t, managedDir)

	nativeID := "ses_runningstale0001"
	seedRunningOpenCodeDB(t, nativeDBPath, repoDir, nativeID, "Running stale check")

	db := openManagedRefreshPipelineStore(t, peasantDBDir, managedDir)
	t.Cleanup(func() { _ = db.Close() })
	peasantDBPath := filepath.Join(peasantDBDir, "peasant.db")

	sid := ingest.SessionID(nativeID)
	cs := &countingSelectionStore{Store: db, targetSession: sid}
	countingFS := &countingOSFS{OSFileSystem: &ingest.OSFileSystem{}, managedDir: managedDir}

	h1Res := runCountingRunningHarvest(t, cs, countingFS, sourceDir, nativeDBPath, managedDir)
	state := readStoredSessionState(t, peasantDBPath, nativeID)
	var artifactHash, indexedInputHash, activeGenID, genCompleteness string
	conn, err := db.Pool().Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `
SELECT COALESCE(s.artifact_hash, ''), COALESCE(s.indexed_input_hash, ''), COALESCE(s.active_generation_id, ''), COALESCE(g.completeness, '')
FROM sessions s
LEFT JOIN session_generations g ON g.session_id = s.session_id AND g.generation_id = s.active_generation_id
WHERE s.session_id = ?1`, &sqlitex.ExecOptions{
		Args: []any{nativeID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			artifactHash = stmt.ColumnText(0)
			indexedInputHash = stmt.ColumnText(1)
			activeGenID = stmt.ColumnText(2)
			genCompleteness = stmt.ColumnText(3)
			return nil
		},
	}); err != nil {
		db.Pool().Put(conn)
		t.Fatal(err)
	}
	db.Pool().Put(conn)
	t.Logf("CHECK2 H1: indexVersion=%d indexFormatVersion=%d captureStatus=%s indexed=%d parses=%d artifactHash=%q indexedInputHash=%q activeGen=%q completeness=%q",
		state.indexVersion, state.indexFormatVersion, state.captureStatus, h1Res.Summary.Indexed, routeParses(h1Res), artifactHash, indexedInputHash, activeGenID, genCompleteness)

	countingFS.resetCounts()
	cs.resetCounts()
	h2Res := runCountingRunningHarvest(t, cs, countingFS, sourceDir, nativeDBPath, managedDir)
	t.Logf("CHECK2 H2: staleIndexHits=%d staleIndexTotals=%d transcriptReads=%d metaReads=%d parses=%d indexed=%d",
		cs.staleIndexHits.Load(), cs.staleIndexTotals.Load(), countingFS.transcriptReads.Load(), countingFS.metaReads.Load(), routeParses(h2Res), h2Res.Summary.Indexed)
	if cs.staleIndexHits.Load() != 0 {
		t.Fatalf("H2 ListStaleIndexSessions hits = %d, want 0", cs.staleIndexHits.Load())
	}
	if countingFS.transcriptReads.Load() != 0 {
		t.Fatalf("H2 managed transcript reads = %d, want 0", countingFS.transcriptReads.Load())
	}
	if routeParses(h2Res) != 0 || h2Res.Summary.Indexed != 0 {
		t.Fatalf("H2 parses=%d indexed=%d, want 0 and 0", routeParses(h2Res), h2Res.Summary.Indexed)
	}

	// A real source change (settling the running session) must still reach the index.
	settleRunningOpenCodeDB(t, nativeDBPath, nativeID)
	countingFS.resetCounts()
	cs.resetCounts()
	h3Res := runCountingRunningHarvest(t, cs, countingFS, sourceDir, nativeDBPath, managedDir)
	state3 := readStoredSessionState(t, peasantDBPath, nativeID)
	if routeParses(h3Res) != 1 || h3Res.Summary.Indexed != 1 {
		t.Fatalf("H3 after settle parses=%d indexed=%d, want 1 and 1", routeParses(h3Res), h3Res.Summary.Indexed)
	}
	wantIndexerVersion := ingest.GenerationRepairTargets[ingest.HarnessOpenCode].IndexerVersion
	if state3.indexVersion != wantIndexerVersion || state3.captureStatus != ingest.ContentCaptureComplete {
		t.Fatalf("H3 state = (index_version=%d, capture=%s), want (%d, %s)",
			state3.indexVersion, state3.captureStatus, wantIndexerVersion, ingest.ContentCaptureComplete)
	}
}
