package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/antigravity_cli_e2e.yaml
var antigravityCLIE2EYAML []byte

//go:embed testdata/antigravity_cli_e2e.manifest.yaml
var antigravityCLIE2EManifestYAML []byte

type antigravityCLIE2EPricing struct {
	ModelID              string  `yaml:"modelId"`
	ProviderKey          string  `yaml:"providerKey"`
	DisplayName          string  `yaml:"displayName"`
	CostInputPerMTok     float64 `yaml:"costInputPerMTok"`
	CostOutputPerMTok    float64 `yaml:"costOutputPerMTok"`
	CostCacheReadPerMTok float64 `yaml:"costCacheReadPerMTok"`
}

type antigravityCLIE2ESessionWant struct {
	ID                        string   `yaml:"id"`
	WantParentSessionID       string   `yaml:"wantParentSessionId"`
	WantTitleGenerated        string   `yaml:"wantTitleGenerated"`
	WantTitleOmits            []string `yaml:"wantTitleOmits"`
	WantCostInputUSD          *float64 `yaml:"wantCostInputUSD"`
	WantCostCacheReadUSD      *float64 `yaml:"wantCostCacheReadUSD"`
	WantCostTotalUSD          *float64 `yaml:"wantCostTotalUSD"`
	WantConversationTurnCount int      `yaml:"wantConversationTurnCount"`
	WantSystemEntries         int      `yaml:"wantSystemEntries"`
}

type antigravityCLIE2ECase struct {
	Name            string                         `yaml:"name"`
	DecoySessionID  string                         `yaml:"decoySessionId"`
	DecoyTranscript string                         `yaml:"decoyTranscript"`
	WorkspaceRel    string                         `yaml:"workspaceRel"`
	Pricing         *antigravityCLIE2EPricing      `yaml:"pricing"`
	DBSetupSQL      []string                       `yaml:"dbSetupSQL"`
	Files           map[string]string              `yaml:"files"`
	WantSessionIDs  []string                       `yaml:"wantSessionIds"`
	Sessions        []antigravityCLIE2ESessionWant `yaml:"sessions"`
}

// TestAntigravityCLIHarvestE2E stays serial (no t.Parallel) because each subcase
// mutates process-wide HOME and XDG_* variables via t.Setenv to verify real
// default-directory decoy isolation end-to-end.
func TestAntigravityCLIHarvestE2E(t *testing.T) {
	var fixture struct {
		Cases []antigravityCLIE2ECase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(antigravityCLIE2EYAML, &fixture); err != nil {
		t.Fatalf("decode antigravity_cli_e2e.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(antigravityCLIE2EManifestYAML, "antigravity cli e2e")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	seen := make(map[string]bool, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		if tc.Name == "" || seen[tc.Name] {
			t.Fatalf("missing or duplicate case name %q", tc.Name)
		}
		seen[tc.Name] = true
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "antigravity cli e2e"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			homeDir := t.TempDir()
			xdgConfig := t.TempDir()
			xdgData := t.TempDir()
			xdgState := t.TempDir()
			t.Setenv("HOME", homeDir)
			t.Setenv(defaults.EnvXDGConfigHome.String(), xdgConfig)
			t.Setenv(defaults.EnvXDGDataHome.String(), xdgData)
			t.Setenv(defaults.EnvXDGStateHome.String(), xdgState)

			workRoot := t.TempDir()
			dataRoot := filepath.Join(workRoot, "data")
			outputDir := filepath.Join(workRoot, "out")
			sourceRoot := filepath.Join(workRoot, "antigravity-cli-source")
			wsDir := filepath.Join(workRoot, tc.WorkspaceRel)
			for _, dir := range []string{dataRoot, outputDir, sourceRoot, wsDir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", dir, err)
				}
			}

			decoyPath := filepath.Join(homeDir, ".gemini", defaults.HarnessAntigravityCLI.String(), "brain", tc.DecoySessionID, ".system_generated", "logs", "transcript_full.jsonl")
			if err := os.MkdirAll(filepath.Dir(decoyPath), 0o755); err != nil {
				t.Fatalf("mkdir decoy: %v", err)
			}
			if err := os.WriteFile(decoyPath, []byte(tc.DecoyTranscript), 0o644); err != nil {
				t.Fatalf("write decoy transcript: %v", err)
			}

			wsURI := filepath.ToSlash(wsDir)
			for relPath, rawContent := range tc.Files {
				rendered := strings.ReplaceAll(rawContent, "{{WORKSPACE_URI}}", wsURI)
				fullPath := filepath.Join(sourceRoot, filepath.FromSlash(relPath))
				if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", relPath, err)
				}
				if err := os.WriteFile(fullPath, []byte(rendered), 0o644); err != nil {
					t.Fatalf("write %s: %v", relPath, err)
				}
			}
			if len(tc.DBSetupSQL) > 0 {
				seedSyntheticAntigravityDB(t, filepath.Join(sourceRoot, "conversation_summaries.db"), tc.DBSetupSQL, wsURI)
			}

			cfgPath := writeAllDisabledHarvestConfig(t, filepath.Join(workRoot, "all-disabled.yaml"), outputDir)
			dbPath := seedClosedStore(t, dataRoot)
			if tc.Pricing != nil {
				seedAntigravityModelPricing(ctx, t, dbPath, outputDir, *tc.Pricing)
			}

			// First run without --harness/--source-path: all-disabled config must not pick up decoy.
			decoyOut, decoyErr := executeHarvestCmd(t, dataRoot, []string{
				"--config=" + cfgPath,
				"--output", outputDir,
				"--json",
			})
			if decoyErr != nil {
				t.Fatalf("baseline harvest with all-disabled config failed: %v\noutput:\n%s", decoyErr, decoyOut)
			}
			verifyStoredSessionsList(ctx, t, dbPath, outputDir, nil, tc.DecoySessionID)

			// Targeted CLI harvest for antigravity-cli using --harness + --source-path.
			out, err := executeHarvestCmd(t, dataRoot, []string{
				"--config=" + cfgPath,
				"--harness", defaults.HarnessAntigravityCLI.String(),
				"--source-path", sourceRoot,
				"--output", outputDir,
				"--include-active",
				"--json",
			})
			if err != nil {
				t.Fatalf("antigravity-cli harvest failed: %v\noutput:\n%s", err, out)
			}
			var jsonPayload map[string]any
			if jErr := json.Unmarshal([]byte(out), &jsonPayload); jErr != nil {
				t.Fatalf("harvest --json output is not valid JSON: %v\noutput:\n%s", jErr, out)
			}

			rowsByID := verifyStoredSessionsList(ctx, t, dbPath, outputDir, tc.WantSessionIDs, tc.DecoySessionID)

			db, openErr := openPreparedStore(t, dbPath, mustGenerationStoreOptions(t, outputDir)...)
			if openErr != nil {
				t.Fatalf("reopen store: %v", openErr)
			}
			dbClosed := false
			defer func() {
				if !dbClosed {
					_ = db.Close()
				}
			}()
			provider := api.NewStoreDataProvider(db, sessionvisibility.Browsing(), outputDir)
			for _, want := range tc.Sessions {
				verifyHarvestedAntigravitySession(ctx, t, db, provider, outputDir, rowsByID[want.ID], want)
			}
			if closeErr := db.Close(); closeErr != nil {
				t.Fatalf("close store before rootless reindex: %v", closeErr)
			}
			dbClosed = true

			// Delete the live provider root and verify `harvest index --force`
			// preserves subagent titles, list titles, and detail titles from
			// managed snapshots alone.
			if err := os.RemoveAll(sourceRoot); err != nil {
				t.Fatalf("remove live sourceRoot: %v", err)
			}
			reindexOut, reindexErr := executeHarvestCmd(t, dataRoot, []string{
				"--config=" + cfgPath,
				"index",
				"--output", outputDir,
				"--force",
				"--json",
			})
			if reindexErr != nil {
				t.Fatalf("rootless snapshot harvest index --force failed: %v\noutput:\n%s", reindexErr, reindexOut)
			}
			jsonStart := strings.IndexByte(reindexOut, '{')
			if jsonStart < 0 {
				t.Fatalf("harvest index --json output missing JSON object:\n%s", reindexOut)
			}
			var reindexJSON map[string]any
			if jErr := json.Unmarshal([]byte(reindexOut[jsonStart:]), &reindexJSON); jErr != nil {
				t.Fatalf("harvest index --json output is not valid JSON: %v\noutput:\n%s", jErr, reindexOut)
			}

			reindexedRows := verifyStoredSessionsList(ctx, t, dbPath, outputDir, tc.WantSessionIDs, tc.DecoySessionID)
			reindexedDB, reopenErr := openPreparedStore(t, dbPath, mustGenerationStoreOptions(t, outputDir)...)
			if reopenErr != nil {
				t.Fatalf("reopen store after rootless reindex: %v", reopenErr)
			}
			defer func() { _ = reindexedDB.Close() }()

			reindexedProvider := api.NewStoreDataProvider(reindexedDB, sessionvisibility.Browsing(), outputDir)
			for _, want := range tc.Sessions {
				verifyHarvestedAntigravitySession(ctx, t, reindexedDB, reindexedProvider, outputDir, reindexedRows[want.ID], want)
			}
		})
	}
}

func writeAllDisabledHarvestConfig(t *testing.T, cfgPath, outputDir string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("version: 1\nsources:\n")
	for _, h := range ingest.HarvestableHarnesses() {
		fmt.Fprintf(&b, "  %s:\n    enabled: false\n", h.String())
	}
	fmt.Fprintf(&b, "output:\n  basePath: %q\n", outputDir)
	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write all-disabled config: %v", err)
	}
	return cfgPath
}

func seedSyntheticAntigravityDB(t *testing.T, dbPath string, stmts []string, wsURI string) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("open synthetic antigravity db: %v", err)
	}
	defer func() { _ = conn.Close() }()
	for _, rawSQL := range stmts {
		sqlStmt := strings.ReplaceAll(rawSQL, "{{WORKSPACE_URI}}", wsURI)
		if err := sqlitex.ExecuteTransient(conn, sqlStmt, nil); err != nil {
			t.Fatalf("exec synthetic antigravity SQL %q: %v", sqlStmt, err)
		}
	}
}

func seedAntigravityModelPricing(ctx context.Context, t *testing.T, dbPath, outputDir string, p antigravityCLIE2EPricing) {
	t.Helper()
	db, err := openPreparedStore(t, dbPath, mustGenerationStoreOptions(t, outputDir)...)
	if err != nil {
		t.Fatalf("open store for pricing seed: %v", err)
	}
	defer func() { _ = db.Close() }()
	inCost := p.CostInputPerMTok
	outCost := p.CostOutputPerMTok
	cacheReadCost := p.CostCacheReadPerMTok
	model := ingest.ModelInfo{
		ModelID:              p.ModelID,
		ProviderKey:          p.ProviderKey,
		DisplayName:          p.DisplayName,
		CostInputPerMTok:     &inCost,
		CostOutputPerMTok:    &outCost,
		CostCacheReadPerMTok: &cacheReadCost,
		LastSynced:           "2026-01-02T00:00:00Z",
	}
	if err := db.SyncModels(ctx, []ingest.ModelInfo{model}); err != nil {
		t.Fatalf("SyncModels(%s): %v", p.ModelID, err)
	}
}

func verifyStoredSessionsList(ctx context.Context, t *testing.T, dbPath, outputDir string, wantIDs []string, forbiddenDecoyID string) map[string]store.SessionRow {
	t.Helper()
	db, err := openPreparedStore(t, dbPath, mustGenerationStoreOptions(t, outputDir)...)
	if err != nil {
		t.Fatalf("open store to verify sessions: %v", err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.ListSessionsFiltered(ctx, store.SessionListFilter{})
	if err != nil {
		t.Fatalf("ListSessionsFiltered: %v", err)
	}
	byID := make(map[string]store.SessionRow, len(rows))
	gotIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		id := row.SessionID
		if id == forbiddenDecoyID {
			t.Fatalf("decoy session %s was harvested from HOME despite --source-path isolation", forbiddenDecoyID)
		}
		gotIDs = append(gotIDs, id)
		byID[id] = row
	}
	slices.Sort(gotIDs)
	wantSorted := slices.Clone(wantIDs)
	slices.Sort(wantSorted)
	if !slices.Equal(gotIDs, wantSorted) {
		t.Fatalf("stored sessions = %v, want %v", gotIDs, wantSorted)
	}
	return byID
}

func verifyHarvestedAntigravitySession(ctx context.Context, t *testing.T, db *store.Store, provider *api.StoreDataProvider, outputDir string, row store.SessionRow, want antigravityCLIE2ESessionWant) {
	t.Helper()
	sid, err := ingest.NewSessionID(want.ID)
	if err != nil {
		t.Fatalf("NewSessionID(%q): %v", want.ID, err)
	}

	if want.WantParentSessionID != "" {
		if row.ParentID == nil || *row.ParentID != want.WantParentSessionID {
			t.Errorf("session %s row.ParentID = %v, want %q", want.ID, row.ParentID, want.WantParentSessionID)
		}
		snapshotSidecar := filepath.Join(outputDir, row.HostSlug, want.WantParentSessionID, "subagents", want.ID, "debug", want.ID+".json")
		if _, statErr := os.Stat(snapshotSidecar); statErr != nil {
			t.Errorf("expected snapshotted subagent sidecar at %s: %v", snapshotSidecar, statErr)
		}
	}

	session, err := provider.SessionByID(ctx, want.ID)
	if err != nil {
		t.Fatalf("provider.SessionByID(%s): %v", want.ID, err)
	}
	if session.Harness != defaults.HarnessAntigravityCLI {
		t.Errorf("session %s harness = %s, want %s", want.ID, session.Harness, defaults.HarnessAntigravityCLI)
	}

	detail := api.SessionToDetail(session)
	if detail.ConversationTurnCount == nil || *detail.ConversationTurnCount != int64(want.WantConversationTurnCount) {
		t.Errorf("session %s detail.ConversationTurnCount = %v, want %d", want.ID, detail.ConversationTurnCount, want.WantConversationTurnCount)
	}

	stats, err := db.ReadCapturedStats(ctx, sid)
	if err != nil {
		t.Fatalf("ReadCapturedStats(%s): %v", want.ID, err)
	}
	if stats.ConversationTurnCount == nil || *stats.ConversationTurnCount != want.WantConversationTurnCount {
		t.Errorf("session %s stats.ConversationTurnCount = %v, want %d", want.ID, stats.ConversationTurnCount, want.WantConversationTurnCount)
	}

	entries, err := db.ListEntries(ctx, sid)
	if err != nil {
		t.Fatalf("ListEntries(%s): %v", want.ID, err)
	}
	systemCount := 0
	for _, entry := range entries {
		if entry.Role == schema.RoleSystem {
			systemCount++
		}
	}
	if systemCount != want.WantSystemEntries {
		t.Errorf("session %s system entry count = %d, want %d", want.ID, systemCount, want.WantSystemEntries)
	}

	metrics, err := db.GetMetrics(ctx, sid)
	if err != nil {
		t.Fatalf("GetMetrics(%s): %v", want.ID, err)
	}
	if metrics == nil {
		t.Fatalf("GetMetrics(%s) returned nil", want.ID)
	}
	if want.WantTitleGenerated != "" {
		if metrics.TitleGenerated == nil || *metrics.TitleGenerated != want.WantTitleGenerated {
			t.Errorf("session %s TitleGenerated = %v, want %q", want.ID, metrics.TitleGenerated, want.WantTitleGenerated)
		}
		if row.Title == nil || *row.Title != want.WantTitleGenerated {
			t.Errorf("session %s row.Title = %v, want %q", want.ID, row.Title, want.WantTitleGenerated)
		}
		readPayload, readErr := provider.DetailReadPayload(ctx, want.ID)
		if readErr != nil {
			t.Fatalf("provider.DetailReadPayload(%s): %v", want.ID, readErr)
		}
		if readPayload.Title != want.WantTitleGenerated {
			t.Errorf("session %s DetailReadPayload.Title = %q, want %q", want.ID, readPayload.Title, want.WantTitleGenerated)
		}
		if metrics.TitleGenerated != nil {
			for _, forbidden := range want.WantTitleOmits {
				if strings.Contains(*metrics.TitleGenerated, forbidden) {
					t.Errorf("session %s TitleGenerated = %q must not contain %q", want.ID, *metrics.TitleGenerated, forbidden)
				}
			}
		}
	}
	assertApproxUSD(t, want.ID, "CostInputUSD", metrics.CostInputUSD, want.WantCostInputUSD)
	assertApproxUSD(t, want.ID, "CostCacheReadUSD", metrics.CostCacheReadUSD, want.WantCostCacheReadUSD)
	assertApproxUSD(t, want.ID, "CostTotalUSD", metrics.CostTotalUSD, want.WantCostTotalUSD)
}

func assertApproxUSD(t *testing.T, sessionID, field string, got, want *float64) {
	t.Helper()
	if want == nil {
		return
	}
	if got == nil {
		t.Fatalf("session %s %s = nil, want %.6f", sessionID, field, *want)
	}
	if math.Abs(*got-*want) > 1e-9 {
		t.Errorf("session %s %s = %.6f, want %.6f", sessionID, field, *got, *want)
	}
}
