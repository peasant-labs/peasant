package push_test

import (
	_ "embed"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/publishable_after_update.yaml
var publishableAfterUpdateYAML []byte

// TestASessionStaysPublishableAfterAnUpdate harvests a session with an older
// build and then with this one, and asks what a push asks before it sends
// anything.
func TestASessionStaysPublishableAfterAnUpdate(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string `yaml:"name"`
			Managed bool   `yaml:"managed"`
			Adapter int    `yaml:"adapter"`
			Indexer int    `yaml:"indexer"`
		} `yaml:"cases"`
		Session ingest.SessionID `yaml:"session"`
		Lines   []string         `yaml:"lines"`
	}
	if err := testutil.DecodeNamedFixtureYAML(publishableAfterUpdateYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			source, output := t.TempDir(), t.TempDir()
			path := filepath.Join(source, "-workspace", fixture.Session.String()+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Join(fixture.Lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(-time.Hour)
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			db, current := storetest.Open(t), maps.Clone(ingest.HarvesterVersionRegistry)
			if c.Managed {
				db, current = ppeOpenStore(t), ingest.GenerationTargets(current)
			}
			older := maps.Clone(current)
			target := older[ingest.HarnessClaudeCode]
			target.AdapterVersion -= c.Adapter
			target.IndexerVersion -= c.Indexer
			older[ingest.HarnessClaudeCode] = target

			for _, versions := range []map[ingest.Harness]ingest.HarvesterVersions{older, current} {
				files := &ingest.OSFileSystem{}
				pipeline, err := ingest.NewPipeline(files, testutil.NoGitResolver(), ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
					Sources: map[ingest.Harness]ingest.SourceConfig{
						ingest.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(source)}},
					},
					OutputDir: ingest.ResolvedPath(output), Parallelism: 1,
				}, ingest.WithArenaSizeBytes(64<<20), ingest.WithStore(db), ingest.WithMetricsStore(db), ingest.WithHarvesterVersions(versions), ingest.WithIndexers(ingest.NewIndexerRegistry(files, ingest.IndexerRegistryOptions{})))
				if err != nil {
					t.Fatal(err)
				}
				if result, err := pipeline.Run(t.Context()); err != nil || result.Summary.Errors != 0 {
					t.Fatalf("harvest: error=%v result=%+v", err, result)
				}
				input, err := db.LoadPublicationInput(t.Context(), fixture.Session)
				if err != nil {
					t.Fatal(err)
				}
				if input.Readiness != ingest.PublicationReady || len(input.Entries) != len(fixture.Lines) {
					t.Fatalf("after a harvest with %+v the session is %s with %d entries, want it ready with %d", versions[ingest.HarnessClaudeCode], input.Readiness, len(input.Entries), len(fixture.Lines))
				}
			}
		})
	}
}
