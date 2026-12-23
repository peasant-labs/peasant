package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
)

//go:embed testdata/kickstart_stop.yaml
var kickstartStopYAML []byte

type kickstartStopMoment string

const (
	stopWhenStarted   kickstartStopMoment = "started"
	stopWhenFirstDone kickstartStopMoment = "first-done"
)

type kickstartStopCase struct {
	Name        string              `yaml:"name"`
	Stage       ingest.Stage        `yaml:"stage"`
	When        kickstartStopMoment `yaml:"when"`
	WantStopped bool                `yaml:"wantStopped"`
}

// stoppedAt is ctrl+c at a known point: it cancels itself the first time the
// pipeline asks after its stage is there, so no timer decides the case.
type stoppedAt struct {
	context.Context
	cancel   context.CancelFunc
	progress kickstart.ProgressSource
	test     kickstartStopCase
}

func (c stoppedAt) Err() error {
	stage := c.progress.Snapshot()[c.test.Stage]
	if c.test.When == stopWhenStarted && stage.Started || c.test.When == stopWhenFirstDone && stage.Done > 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestKickstartImportSaysWhetherAStopCutItShort(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string            `yaml:"requiredNames"`
		Sessions      int                 `yaml:"sessions"`
		Cases         []kickstartStopCase `yaml:"cases"`
	}
	if err := yaml.Unmarshal(kickstartStopYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, test := range fixture.Cases {
		names = append(names, test.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "kickstart_stop.yaml"); err != nil {
		t.Fatal(err)
	}
	sessions := make([]selectionRunnerSourceSession, fixture.Sessions)
	for index := range sessions {
		sessions[index] = loadSelectionRunnerFixture(t).SourceSessions[0]
		sessions[index].SessionID = fmt.Sprintf("44444444-4444-4444-8444-%012d", index)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			root := t.TempDir()
			sources := filepath.Join(root, "claude-projects")
			writeSelectionRunnerSources(t, sources, sessions)
			cfg := config.BaseConfig()
			cfg.Sources = config.SourcesConfig{ClaudeCode: config.SourceProviderConfig{Enabled: true, Paths: []string{sources}}}
			cfg.Output.BasePath = filepath.Join(root, "transcripts")
			configPath := filepath.Join(root, "config.yaml")
			if err := config.SaveAtomic(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			dbPath := defaults.ResolveDBFilePathWith(root).String()
			if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
				t.Fatal(err)
			}
			storetest.CopyGoldenTo(t, dbPath)
			cmd := &cobra.Command{Use: "kickstart-stop-fixture"}
			cmd.Flags().String("data-dir", root, "")
			// stored counts the sessions the store holds with their entries.
			stored := func() (sessions, withEntries int) {
				t.Helper()
				db, err := store.Open(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				ids, err := db.AllSessionIDs(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				typed := make([]ingest.SessionID, len(ids))
				for index, id := range ids {
					typed[index] = ingest.SessionID(id)
				}
				without, err := db.SessionsWithoutEntries(context.Background(), typed)
				if err != nil {
					t.Fatal(err)
				}
				for _, empty := range without {
					if !empty {
						withEntries++
					}
				}
				return len(ids), withEntries
			}

			run, progress := kickstartLocalIngest(cmd, configPath, selectionRunnerListings(sessions))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result, err := run(stoppedAt{Context: ctx, cancel: cancel, progress: progress, test: test})
			if ctx.Err() == nil {
				t.Fatal("the import was never stopped, so this case proves nothing")
			}
			if !test.WantStopped {
				if err != nil || result == nil || result.New != len(sessions) || result.Errors != 0 {
					t.Fatalf("a finished import = %+v, %v; want %d new sessions and no error", result, err, len(sessions))
				}
				if got, complete := stored(); got != len(sessions) || complete != len(sessions) {
					t.Fatalf("stored sessions = %d, %d with entries; want %d", got, complete, len(sessions))
				}
				return
			}
			// What a cut-short run counted is not what it stored, so no count
			// may reach a caller.
			if !errors.Is(err, context.Canceled) || result != nil {
				t.Fatalf("a stopped import = %+v, %v; want no result and context.Canceled", result, err)
			}
			if got, _ := stored(); got == len(sessions) {
				t.Fatalf("all %d sessions were stored, so nothing was cut short", got)
			}

			rest, _ := kickstartLocalIngest(cmd, configPath, selectionRunnerListings(sessions))
			if result, err := rest(context.Background()); err != nil || result.Errors != 0 {
				t.Fatalf("importing the rest = %+v, %v", result, err)
			}
			if got, complete := stored(); got != len(sessions) || complete != len(sessions) {
				t.Fatalf("stored sessions after importing the rest = %d, %d with entries; want %d", got, complete, len(sessions))
			}
		})
	}
}
