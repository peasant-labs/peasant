package ingest_test

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/opencode_legacy_stale_index.yaml
var openCodeLegacyStaleIndexYAML []byte

//go:embed testdata/opencode_legacy_stale_index.manifest.yaml
var openCodeLegacyStaleIndexManifestYAML []byte

const openCodeLegacyStaleIndexFixtureName = "opencode legacy stale index"

type legacyStaleMigratePhase string

const (
	legacyStaleMigrateNone legacyStaleMigratePhase = "none"
	legacyStaleMigrateH1   legacyStaleMigratePhase = "h1"
	legacyStaleMigrateH2   legacyStaleMigratePhase = "h2"
	legacyStaleMigrateH3   legacyStaleMigratePhase = "h3"
)

var allLegacyStaleMigratePhases = []legacyStaleMigratePhase{
	legacyStaleMigrateNone, legacyStaleMigrateH1, legacyStaleMigrateH2, legacyStaleMigrateH3,
}

type openCodeLegacyStaleIndexFixture struct {
	Cases []openCodeLegacyStaleIndexCase `yaml:"cases"`
}

type openCodeLegacyStaleIndexCase struct {
	Name                   string                         `yaml:"name"`
	StoreMode              openCodeV2SwitchStore          `yaml:"store_mode"`
	MigrationMode          openCodeV2SwitchMigration      `yaml:"migration_mode"`
	MigrateBefore          legacyStaleMigratePhase        `yaml:"migrate_before"`
	ClockOffsetMs          int64                          `yaml:"clock_offset_ms"`
	SetIndexVersionAfterH1 int                            `yaml:"set_index_version_after_h1"`
	H2                     openCodeLegacyStaleHarvestSpec `yaml:"h2"`
	H3                     openCodeLegacyStaleHarvestSpec `yaml:"h3"`
}

type openCodeLegacyStaleHarvestSpec struct {
	Run              bool   `yaml:"run"`
	StaleBefore      bool   `yaml:"stale_before"`
	TranscriptReads  int    `yaml:"transcript_reads"`
	MetaReads        *int   `yaml:"meta_reads"`
	Parses           int    `yaml:"parses"`
	Indexed          int    `yaml:"indexed"`
	NativeCaptures   int    `yaml:"native_captures"`
	StaleAfter       bool   `yaml:"stale_after"`
	IndexVersion     int    `yaml:"index_version"`
	TranscriptOrigin int    `yaml:"transcript_origin"`
	OutcomeReason    string `yaml:"outcome_reason"`
}

func loadOpenCodeLegacyStaleIndexFixture(t *testing.T) openCodeLegacyStaleIndexFixture {
	t.Helper()
	var fixture openCodeLegacyStaleIndexFixture
	decoder := yaml.NewDecoder(strings.NewReader(string(openCodeLegacyStaleIndexYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode %s fixture: %v", openCodeLegacyStaleIndexFixtureName, err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(openCodeLegacyStaleIndexManifestYAML, openCodeLegacyStaleIndexFixtureName)
	if err != nil {
		t.Fatal(err)
	}
	actual := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		actual = append(actual, c.Name)
		if !slices.Contains(allOpenCodeV2SwitchStores, c.StoreMode) ||
			!slices.Contains(allOpenCodeV2SwitchMigrations, c.MigrationMode) ||
			!slices.Contains(allLegacyStaleMigratePhases, c.MigrateBefore) {
			t.Fatalf("%s fixture case %q names an unknown store %q, migration %q or migrate_before %q",
				openCodeLegacyStaleIndexFixtureName, c.Name, c.StoreMode, c.MigrationMode, c.MigrateBefore)
		}
		if c.H2.MetaReads == nil {
			t.Fatalf("%s fixture case %q missing required h2.meta_reads", openCodeLegacyStaleIndexFixtureName, c.Name)
		}
		if _, err := ingest.NewTranscriptOrigin(c.H2.TranscriptOrigin); err != nil {
			t.Fatalf("%s fixture case %q invalid h2.transcript_origin %d: %v", openCodeLegacyStaleIndexFixtureName, c.Name, c.H2.TranscriptOrigin, err)
		}
		if c.H2.OutcomeReason != "" {
			if _, err := ingest.NewOutcomeReason(c.H2.OutcomeReason); err != nil {
				t.Fatalf("%s fixture case %q invalid h2.outcome_reason %q: %v", openCodeLegacyStaleIndexFixtureName, c.Name, c.H2.OutcomeReason, err)
			}
		}
		if c.H3.Run {
			if c.H3.MetaReads == nil {
				t.Fatalf("%s fixture case %q missing required h3.meta_reads", openCodeLegacyStaleIndexFixtureName, c.Name)
			}
			if _, err := ingest.NewTranscriptOrigin(c.H3.TranscriptOrigin); err != nil {
				t.Fatalf("%s fixture case %q invalid h3.transcript_origin %d: %v", openCodeLegacyStaleIndexFixtureName, c.Name, c.H3.TranscriptOrigin, err)
			}
			if c.H3.OutcomeReason != "" {
				if _, err := ingest.NewOutcomeReason(c.H3.OutcomeReason); err != nil {
					t.Fatalf("%s fixture case %q invalid h3.outcome_reason %q: %v", openCodeLegacyStaleIndexFixtureName, c.Name, c.H3.OutcomeReason, err)
				}
			}
		}
	}
	if err := testutil.ValidateRequiredNames(manifest, actual, openCodeLegacyStaleIndexFixtureName); err != nil {
		t.Fatal(err)
	}
	return fixture
}

type countingOpenCodeAdapter struct {
	*ingest.OpenCodeAdapter
	nativeCaptures atomic.Int64
}

var (
	_ ingest.SourceAdapter                = (*countingOpenCodeAdapter)(nil)
	_ ingest.CursorTranscriptMaterializer = (*countingOpenCodeAdapter)(nil)
)

func (a *countingOpenCodeAdapter) MaterializeTranscript(ctx context.Context, session ingest.DiscoveredSession) (ingest.MaterializedTranscript, error) {
	a.nativeCaptures.Add(1)
	return a.OpenCodeAdapter.MaterializeTranscript(ctx, session)
}

func (a *countingOpenCodeAdapter) MaterializeTranscriptWithCursor(ctx context.Context, session ingest.DiscoveredSession) (ingest.CursorMaterializedTranscript, error) {
	a.nativeCaptures.Add(1)
	return a.OpenCodeAdapter.MaterializeTranscriptWithCursor(ctx, session)
}

type legacyStaleHarvestStore interface {
	ingest.SessionStore
	ingest.MetricsStore
	ingest.ManagedGenerationValidator
}

func runLegacyStaleHarvest(t testing.TB, h *openCodeV2SwitchHarness, s legacyStaleHarvestStore, fs ingest.FileSystem) (*ingest.PipelineResult, int) {
	t.Helper()
	cfg := makePipelineConfig(h.managedDir)
	cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
		ingest.HarnessOpenCode: {Paths: []ingest.ResolvedPath{ingest.ResolvedPath(h.sourceRoot)}, Enabled: true},
	}
	cfg.StalenessThreshold = 0
	if h.managed {
		cfg.Validator = s
	}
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
		ingest.WithStore(s),
		ingest.WithMetricsStore(s),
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

func setNativeV1SessionClockOffset(t testing.TB, dbPath, sessionID string, offsetMs int64) {
	t.Helper()
	if offsetMs == 0 {
		return
	}
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open native opencode sqlite %s: %v", dbPath, err)
	}
	defer func() { _ = conn.Close() }()
	skipSeedFsync(t, conn)
	if err := sqlitex.Execute(conn, `UPDATE session SET time_updated = time_updated + ?1 WHERE id = ?2`, &sqlitex.ExecOptions{
		Args: []any{offsetMs, sessionID},
	}); err != nil {
		t.Fatalf("update native opencode session clock: %v", err)
	}
}

func countManagedTranscriptReads(fs *testutil.CountingFS, managedDir string) int {
	return fs.CountSuffixUnder(testutil.FSOpReadFile, managedDir, openCodeV2SwitchTranscriptSuffix)
}

func countManagedMetadataReads(fs *testutil.CountingFS, managedDir string) int {
	return fs.CountSuffixUnder(testutil.FSOpReadFile, managedDir, "metadata.json")
}

func assertLegacyStaleHarvest(t *testing.T, label string, h *openCodeV2SwitchHarness, fs *testutil.CountingFS, sid ingest.SessionID, spec openCodeLegacyStaleHarvestSpec) {
	t.Helper()
	ctx := context.Background()
	versions := ingest.HarvesterVersionRegistry
	if h.managed {
		versions = ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
	}
	staleBefore, err := h.db.ListStaleIndexSessions(ctx, versions, ingest.AllStoredSessions())
	if err != nil {
		t.Fatalf("%s ListStaleIndexSessions(before): %v", label, err)
	}
	if gotBefore := slices.Contains(staleBefore, sid); gotBefore != spec.StaleBefore {
		t.Fatalf("%s ListStaleIndexSessions(before) contains %s = %v, want %v (ids=%v)", label, sid, gotBefore, spec.StaleBefore, staleBefore)
	}

	fs.ResetCounts()
	res, nativeCaptures := runLegacyStaleHarvest(t, h, h.db, fs)
	transcriptReads := countManagedTranscriptReads(fs, h.managedDir)
	metaReads := countManagedMetadataReads(fs, h.managedDir)
	parses := routeParses(res)
	t.Logf("%s: transcriptReads=%d metaReads=%d nativeCaptures=%d parses=%d indexed=%d updated=%d unchanged=%d",
		label, transcriptReads, metaReads, nativeCaptures, parses, res.Summary.Indexed, res.Summary.Updated, res.Summary.Unchanged)

	if transcriptReads != spec.TranscriptReads {
		t.Fatalf("%s managed transcript reads = %d, want %d", label, transcriptReads, spec.TranscriptReads)
	}
	if spec.MetaReads == nil {
		t.Fatalf("%s missing required meta_reads", label)
	}
	if metaReads != *spec.MetaReads {
		t.Fatalf("%s managed metadata reads = %d, want %d", label, metaReads, *spec.MetaReads)
	}
	if parses != spec.Parses {
		t.Fatalf("%s parses = %d, want %d", label, parses, spec.Parses)
	}
	if res.Summary.Indexed != spec.Indexed {
		t.Fatalf("%s indexed = %d, want %d (summary=%+v)", label, res.Summary.Indexed, spec.Indexed, res.Summary)
	}
	if nativeCaptures != spec.NativeCaptures {
		t.Fatalf("%s native captures = %d, want %d", label, nativeCaptures, spec.NativeCaptures)
	}

	staleAfter, err := h.db.ListStaleIndexSessions(ctx, versions, ingest.AllStoredSessions())
	if err != nil {
		t.Fatalf("%s ListStaleIndexSessions(after): %v", label, err)
	}
	if gotAfter := slices.Contains(staleAfter, sid); gotAfter != spec.StaleAfter {
		t.Fatalf("%s ListStaleIndexSessions(after) contains %s = %v, want %v (ids=%v)", label, sid, gotAfter, spec.StaleAfter, staleAfter)
	}

	state := querySwitchDBState(t, h.db, sid)
	if state.indexVersion != spec.IndexVersion {
		t.Fatalf("%s sessions.index_version = %d, want %d", label, state.indexVersion, spec.IndexVersion)
	}
	if state.transcriptOrigin != spec.TranscriptOrigin {
		t.Fatalf("%s session_content_captures.transcript_origin = %d, want %d", label, state.transcriptOrigin, spec.TranscriptOrigin)
	}
	if spec.OutcomeReason != "" && state.latestOutcome != spec.OutcomeReason {
		t.Fatalf("%s latest refresh outcome = %q, want %q", label, state.latestOutcome, spec.OutcomeReason)
	}
}

func TestOpenCodeLegacyStaleIndex(t *testing.T) {
	fixture := loadOpenCodeLegacyStaleIndexFixture(t)
	for i, tc := range fixture.Cases {
		idx := i
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			managed := tc.StoreMode == openCodeV2StoreManaged
			h := newOpenCodeV2SwitchHarness(t, managed)
			memFS := testutil.NewMemFS()
			if err := memFS.MkdirAll(h.managedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			countingFS := testutil.NewCountingFS(memFS)

			sid := ingest.SessionID(fmt.Sprintf("ses_legacystale%04d", idx))
			seedV1OpenCodeDB(t, h.nativeDBPath, h.repoDir, string(sid), 1)
			setNativeV1SessionClockOffset(t, h.nativeDBPath, string(sid), tc.ClockOffsetMs)
			if tc.MigrateBefore == legacyStaleMigrateH1 {
				migrateSessionToV2(t, h.nativeDBPath, h.repoDir, string(sid), tc.MigrationMode, 1)
			}

			h1Res, h1Captures := runLegacyStaleHarvest(t, h, h.db, countingFS)
			if h1Res.Summary.Indexed != 1 || h1Captures != 1 {
				t.Fatalf("harvest 1 indexed=%d captures=%d, want 1 and 1", h1Res.Summary.Indexed, h1Captures)
			}

			if tc.SetIndexVersionAfterH1 > 0 {
				execSwitchStoreSQL(t, h.db, `UPDATE sessions SET index_version = ?1 WHERE session_id = ?2`, tc.SetIndexVersionAfterH1, string(sid))
			}
			if tc.MigrateBefore == legacyStaleMigrateH2 {
				migrateSessionToV2(t, h.nativeDBPath, h.repoDir, string(sid), tc.MigrationMode, 1)
			}

			assertLegacyStaleHarvest(t, "H2", h, countingFS, sid, tc.H2)

			if tc.H3.Run {
				if tc.MigrateBefore == legacyStaleMigrateH3 {
					migrateSessionToV2(t, h.nativeDBPath, h.repoDir, string(sid), tc.MigrationMode, 1)
				}
				assertLegacyStaleHarvest(t, "H3", h, countingFS, sid, tc.H3)
			}
		})
	}
}
