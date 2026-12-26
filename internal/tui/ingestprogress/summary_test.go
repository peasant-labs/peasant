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

//go:embed testdata/summary.yaml
var summaryYAML []byte

func TestSummaryIsOneBarAndOneSentence(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string        `yaml:"name"`
			After    time.Duration `yaml:"after"`
			Waiting  bool          `yaml:"waiting"`
			Stopping bool          `yaml:"stopping"`
			// FromStart shows the model the stages as they began, too.
			FromStart bool `yaml:"fromStart"`
			Width     int  `yaml:"width"`
			Stages    map[string]struct {
				Done  int  `yaml:"done"`
				Total int  `yaml:"total"`
				Ended bool `yaml:"ended"`
			} `yaml:"stages"`
			Filled int    `yaml:"filled"`
			Want   string `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(summaryYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	stages := map[string]ingest.Stage{}
	for _, stage := range ingest.StageOrder {
		stages[strings.ToLower(stage.String())] = stage
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			snapshot := map[ingest.Stage]ingest.StageProgress{}
			for name, stage := range c.Stages {
				if _, known := stages[name]; !known {
					t.Fatalf("no stage %q", name)
				}
				snapshot[stages[name]] = ingest.StageProgress{Started: true, Ended: stage.Ended, Done: stage.Done, Total: stage.Total}
			}
			start := time.Unix(100, 0)
			observe := ingestprogress.ObserveMsg{At: start.Add(c.After), Snapshot: snapshot, CancelRequested: c.Stopping}
			if c.Waiting {
				observe.Waiting = ingest.RunLockWaitNotice
			}
			model := ingestprogress.New(ingestprogress.Options{Theme: theme.New(theme.ModeDark), StartedAt: start})
			if c.FromStart {
				began := map[ingest.Stage]ingest.StageProgress{}
				for stage, progress := range snapshot {
					began[stage] = ingest.StageProgress{Started: true, Total: progress.Total}
				}
				model, _ = model.Update(ingestprogress.ObserveMsg{At: start, Snapshot: began})
			}
			model, _ = model.Update(observe)
			// The bar is measured at a round width, the sentence at a usual one.
			width, screen := 40, 80
			if c.Width > 0 {
				width, screen = c.Width, c.Width
			}
			bar, _ := model.Summary(width)
			_, sentence := model.Summary(screen)
			if bar, sentence = ansi.Strip(bar), ansi.Strip(sentence); ansi.StringWidth(bar) != width || strings.Count(bar, "█") != c.Filled {
				t.Errorf("the bar %q has %d full cells of %d, want %d of %d", bar, strings.Count(bar, "█"), ansi.StringWidth(bar), c.Filled, width)
			}
			if c.Waiting && strings.HasPrefix(sentence, c.Want) {
				return
			}
			if sentence != c.Want {
				t.Errorf("the sentence is %q, want %q", sentence, c.Want)
			}
		})
	}
}
