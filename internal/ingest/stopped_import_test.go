package ingest_test

import (
	"context"
	_ "embed"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/stopped_import.yaml
var stoppedImportYAML []byte

type stoppedImportDamage string

const (
	stoppedImportIntact stoppedImportDamage = "none"
	stoppedImportLost   stoppedImportDamage = "source-and-saved-copy-lost"
)

type stoppedImportCase struct {
	Name         string              `yaml:"name"`
	Damage       stoppedImportDamage `yaml:"damage"`
	WantWarnings []string            `yaml:"wantWarnings"`
}

// stoppingStore is the real store of an import that is stopped as its first
// sessions are about to be indexed. They are in the store then, without entries.
type stoppingStore struct {
	*store.Store
	stop context.CancelFunc
}

func (s stoppingStore) ActivateStagedGenerationCandidates(ctx context.Context, candidates []ingest.GenerationActivation, staged []ingest.GenerationStaged) []ingest.NativeActivationResult {
	s.stop()
	return s.Store.ActivateStagedGenerationCandidates(ctx, candidates, staged)
}

// tidyingStore is the real store of an import that is stopped while the run
// cleans up, after its last session is in.
type tidyingStore struct {
	*store.Store
	stop context.CancelFunc
}

func (s tidyingStore) CleanupOrphanProjects(ctx context.Context, scope ingest.ProjectScope) error {
	s.stop()
	return s.Store.CleanupOrphanProjects(ctx, scope)
}

func TestImportAfterAStoppedOneReportsOnlyWhatStaysUnreadable(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string            `yaml:"requiredNames"`
		Sessions      []string            `yaml:"sessions"`
		EntryLine     string              `yaml:"entryLine"`
		Cases         []stoppedImportCase `yaml:"cases"`
	}
	if err := yaml.Unmarshal(stoppedImportYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	names := make(map[string]bool, len(fixture.Cases))
	for _, test := range fixture.Cases {
		names[test.Name] = true
	}
	if err := testutil.RequireFixtureNames("stopped_import.yaml", "cases", fixture.RequiredNames, names); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			bench := newImportProfileBench(t, LoadImportProfileFixtures(t))
			bench.entryLine = fixture.EntryLine
			ids := make([]ingest.SessionID, 0, len(fixture.Sessions))
			for _, id := range fixture.Sessions {
				bench.writeSession(id, 4)
				ids = append(ids, ingest.SessionID(id))
			}
			// The options a real import opens its store with.
			output := filepath.Join(bench.root, "stopped-import")
			options, err := store.ManagedGenerationOptions(output)
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(storetest.CopyGoldenDB(t), options...)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			run := func(ctx context.Context, sessions ingest.SessionStore, metricsStore ingest.MetricsStore) *ingest.PipelineResult {
				t.Helper()
				fs := &ingest.OSFileSystem{}
				pipeline, err := newTestPipeline(fs, testutil.DefaultGitResolver(), ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
					Sources:   map[ingest.Harness]ingest.SourceConfig{ingest.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(filepath.Join(bench.root, "source"))}}},
					OutputDir: ingest.ResolvedPath(output),
				},
					ingest.WithStore(sessions), ingest.WithMetricsStore(metricsStore), ingest.WithLogger(db), ingest.WithIndexLogger(db),
					ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
					ingest.WithAnalyzer(metrics.NewEngineWithModels(db, db)), ingest.WithClassifier(metrics.NewClassifierAnnotator(db, db)))
				if err != nil {
					t.Fatal(err)
				}
				result, err := pipeline.Run(ctx)
				if err != nil {
					t.Fatalf("a run that got as far as the index stage ended with an error: %v", err)
				}
				return result
			}
			unindexed := func() []ingest.SessionID {
				t.Helper()
				stored, err := db.AllSessionIDs(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				without, err := db.SessionsWithoutEntries(t.Context(), ids)
				if err != nil {
					t.Fatal(err)
				}
				var found []ingest.SessionID
				for _, id := range ids {
					if without[id] && slices.Contains(stored, id.String()) {
						found = append(found, id)
					}
				}
				return found
			}

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			// A stopped run ends without an error, and counts what the stop cut
			// short as failed.
			stopped := run(ctx, db, stoppingStore{Store: db, stop: stop})
			halfDone := unindexed()
			if ctx.Err() == nil || len(halfDone) == 0 {
				t.Fatalf("the stop left no session half done: stopped=%v", ctx.Err() != nil)
			}
			if !stopped.CutShort {
				t.Error("a run that was stopped before its sessions were indexed says it was complete")
			}
			if stopped.Summary.New != 0 || stopped.Summary.Errors == 0 || stopped.Summary.Indexed != 0 {
				t.Fatalf("a stopped run counts new=%d failed=%d indexed=%d; want the sessions it cut short counted as failed", stopped.Summary.New, stopped.Summary.Errors, stopped.Summary.Indexed)
			}

			var lost []ingest.SessionID
			if test.Damage == stoppedImportLost {
				lost = halfDone[:1]
				saved, err := filepath.Glob(filepath.Join(output, "*", lost[0].String(), "*--transcript.jsonl"))
				if err != nil || len(saved) != 1 {
					t.Fatalf("saved transcripts of %s = %v, %v; want one", lost[0], saved, err)
				}
				for _, path := range append(saved, filepath.Join(bench.root, "source", "-workspace", lost[0].String()+".jsonl")) {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}

			warnings := []string{}
			tidying, stopTidying := context.WithCancel(t.Context())
			defer stopTidying()
			finished := run(tidying, tidyingStore{Store: db, stop: stopTidying}, db)
			if tidying.Err() == nil || finished.CutShort {
				t.Errorf("a run that was stopped while it cleaned up: stopped=%v, cut short=%v; want a complete run", tidying.Err() != nil, finished.CutShort)
			}
			for _, diagnostic := range finished.Diagnostics {
				warnings = append(warnings, diagnostic.ErrorType)
				if len(lost) == 0 || !strings.Contains(diagnostic.Location, lost[0].String()) {
					t.Errorf("a session this run repaired is reported: %+v", diagnostic)
				}
			}
			slices.Sort(warnings)
			if !slices.Equal(warnings, test.WantWarnings) {
				t.Errorf("warnings = %v, want %v", warnings, test.WantWarnings)
			}
			if left := unindexed(); !slices.Equal(left, lost) {
				t.Errorf("sessions still without entries = %v, want %v", left, lost)
			}
		})
	}
}
