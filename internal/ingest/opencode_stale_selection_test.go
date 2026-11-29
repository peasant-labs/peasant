package ingest_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	sqlite "github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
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
	t.Logf("second harvest (h1Adapter=%d, seeded=%d): staleAdapterHits=%d staleAdapterTotals=%d metaReads=%d transcriptReads=%d nativeCaptures=%d parses=%d indexed=%d",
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
	t.Logf("third harvest: staleAdapterHits=%d staleAdapterTotals=%d metaReads=%d transcriptReads=%d nativeCaptures=%d parses=%d indexed=%d",
		cs.staleAdapterHits.Load(), cs.staleAdapterTotals.Load(), metaReads3, transcriptReads3, h3Captures, routeParses(h3Res), h3Res.Summary.Indexed)
	if cs.staleAdapterHits.Load() != 0 {
		t.Fatalf("H3 ListStaleAdapterSessions hits = %d, want 0", cs.staleAdapterHits.Load())
	}
	if routeParses(h3Res) != 0 || h3Res.Summary.Indexed != 0 {
		t.Fatalf("H3 parses=%d indexed=%d, want 0 and 0", routeParses(h3Res), h3Res.Summary.Indexed)
	}
}
