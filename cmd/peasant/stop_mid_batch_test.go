package main

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

const stopMidBatchFixturePath = "testdata/stop_mid_batch.yaml"

//go:embed testdata/stop_mid_batch.yaml
var stopMidBatchYAML []byte

// stoppedFront is the import a case of the fixture stops.
type stoppedFront string

const (
	stoppedFrontSetup   stoppedFront = "setup"
	stoppedFrontHarvest stoppedFront = "harvest"
)

// TestStoppingAnImportMidBatch stops setup's import and the harvest command
// inside a transaction that has already written to the search index. SQLite
// then refuses the first rollback, which used to end the process with a panic.
//
// Serial: the stop is a process-wide store hook, and setup's runner replaces
// slog.Default while it runs.
func TestStoppingAnImportMidBatch(t *testing.T) {
	var fixture struct {
		RequiredNames []string                       `yaml:"requiredNames"`
		Sessions      []selectionRunnerSourceSession `yaml:"sessions"`
		Cases         []struct {
			Name  string       `yaml:"name"`
			Front stoppedFront `yaml:"front"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(stopMidBatchYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, row := range fixture.Cases {
		seen[row.Name] = true
	}
	if err := testutil.RequireFixtureNames(stopMidBatchFixturePath, "stopped import", fixture.RequiredNames, seen); err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		t.Run(row.Name, func(t *testing.T) {
			root := t.TempDir()
			output, source := filepath.Join(root, "output"), filepath.Join(root, "source")
			cfg := config.BaseConfig()
			cfg.Output.BasePath = output
			cfg.Selection.Mode = config.SelectionModeAll
			cfg.Sources = config.SourcesConfig{ClaudeCode: config.SourceProviderConfig{Enabled: true, Paths: []string{source}}}
			configPath := filepath.Join(root, "import.yaml")
			if err := config.SaveAtomic(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			harvest := func() (string, error) {
				t.Helper()
				return executeHarvestCmd(t, root, []string{"--config", configPath})
			}
			matches := func(word string) int {
				t.Helper()
				db, err := openPreparedStore(t, defaults.ResolveDBFilePathWith(root).String(), mustGenerationStoreOptions(t, output)...)
				if err != nil {
					t.Fatalf("open the store: %v", err)
				}
				defer db.Close()
				return storetest.SearchMatches(t, db, word)
			}

			writeSelectionRunnerSources(t, source, fixture.Sessions[:1])
			if text, err := harvest(); err != nil {
				t.Fatalf("first harvest: %v\n%s", err, text)
			}
			if got := matches("orchard"); got != 2 {
				t.Fatalf("search after the first harvest found %d entries, want 2", got)
			}

			writeSelectionRunnerSources(t, source, fixture.Sessions)
			var stopped func() bool
			switch row.Front {
			case stoppedFrontSetup:
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				stopped = storetest.StopMidBatch(t, stop)
				cmd := &cobra.Command{Use: "kickstart"}
				cmd.Flags().String("data-dir", root, "")
				cmd.Flags().String("config-dir", root, "")
				run, _ := kickstartLocalIngest(cmd, configPath, selectionRunnerListings(fixture.Sessions))
				result, err := run(ctx)
				if result != nil || !errors.Is(err, context.Canceled) {
					t.Errorf("stopped setup import = %+v, %v; want no counts and the stop as its error", result, err)
				}
			case stoppedFrontHarvest:
				// The signal ctrl+c sends.
				self, err := os.FindProcess(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				stopped = storetest.StopMidBatch(t, func() {
					if err := self.Signal(os.Interrupt); err != nil {
						t.Error(err)
					}
				})
				if text, err := harvest(); err == nil {
					t.Errorf("a stopped harvest reported no error:\n%s", text)
				}
			default:
				t.Fatalf("unknown front %q", row.Front)
			}
			if !stopped() {
				t.Fatal("the import was never stopped inside a batch")
			}

			if got := matches("orchard"); got != 2 {
				t.Errorf("search after the stop found %d entries of the session stored before it, want 2", got)
			}
			if got := matches("meadow OR river"); got != 0 {
				t.Errorf("search found %d entries of the batch that was stopped, want 0", got)
			}
			if text, err := harvest(); err != nil {
				t.Fatalf("harvest after the stop: %v\n%s", err, text)
			}
			for word, want := range map[string]int{"orchard": 2, "meadow": 2, "river": 2} {
				if got := matches(word); got != want {
					t.Errorf("search for %q after the next harvest found %d entries, want %d", word, got, want)
				}
			}
		})
	}
}
