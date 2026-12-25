package ingestprogress_test

import (
	_ "embed"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/ingestprogress"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

//go:embed testdata/stopped.yaml
var stoppedYAML []byte

type stoppedStage struct {
	Started bool `yaml:"started"`
	Ended   bool `yaml:"ended"`
	HasErr  bool `yaml:"hasErr"`
	Done    int  `yaml:"done"`
	Total   int  `yaml:"total"`
}

func (s stoppedStage) snapshot() map[ingest.Stage]ingest.StageProgress {
	return map[ingest.Stage]ingest.StageProgress{
		ingest.StageExtract: {Started: s.Started, Ended: s.Ended, HasErr: s.HasErr, Done: s.Done, Total: s.Total},
	}
}

func TestOnlyAFinishedStageIsTicked(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string       `yaml:"name"`
			Stopped bool         `yaml:"stopped"`
			Before  stoppedStage `yaml:"before"`
			After   stoppedStage `yaml:"after"`
			Want    string       `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(stoppedYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			start := time.Unix(100, 0)
			model := ingestprogress.New(ingestprogress.Options{Theme: theme.New(theme.ModeDark), StartedAt: start})
			model.SetSize(120, -1)
			model, _ = model.Update(ingestprogress.ObserveMsg{At: start, Snapshot: c.Before.snapshot()})
			outcome := ingestprogress.FinalSucceeded
			if c.Stopped {
				outcome = ingestprogress.FinalCanceled
				// The picture drawn between the stop and the end of the run.
				model, _ = model.Update(ingestprogress.ObserveMsg{At: start.Add(time.Second), Snapshot: c.After.snapshot(), CancelRequested: true})
				if view := ansi.Strip(model.View()); !strings.Contains(view, c.Want) {
					t.Errorf("while stopping, want %q in\n%s", c.Want, view)
				}
			}
			model, _ = model.Update(ingestprogress.FinalMsg{At: start.Add(2 * time.Second), Snapshot: c.After.snapshot(), Outcome: outcome})
			if view := ansi.Strip(model.View()); !strings.Contains(view, c.Want) {
				t.Errorf("want %q in\n%s", c.Want, view)
			}
		})
	}
}
