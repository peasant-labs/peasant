package tui_test

import (
	_ "embed"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui"
	"github.com/peasant-labs/peasant/internal/tuitest"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/stored_outcome_screens.yaml
var storedOutcomeFixtureBytes []byte

type storedOutcomeCase struct {
	Name    string                `yaml:"name"`
	Outcome schema.SessionOutcome `yaml:"outcome"`
}

type storedOutcomeFixture struct {
	RequiredNames []string            `yaml:"requiredNames"`
	Cases         []storedOutcomeCase `yaml:"cases"`
	Screens       struct {
		ListColumns    []string `yaml:"listColumns"`
		DetailLabels   []string `yaml:"detailLabels"`
		DashboardCards []string `yaml:"dashboardCards"`
	} `yaml:"screens"`
}

func loadStoredOutcomeFixture(t *testing.T) storedOutcomeFixture {
	t.Helper()
	var fixture storedOutcomeFixture
	if err := testutil.DecodeFixtureYAML(storedOutcomeFixtureBytes, &fixture); err != nil {
		t.Fatalf("decode the stored outcome fixture: %v", err)
	}
	var names []string
	for _, c := range fixture.Cases {
		if !c.Outcome.IsValid() {
			t.Fatalf("case %q stores %q, which is not a session outcome", c.Name, c.Outcome)
		}
		names = append(names, c.Name)
	}
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Fatalf("cases = %v, want exactly %v", names, fixture.RequiredNames)
	}
	return fixture
}

// analyticsScreens draws the dashboard, the session list and the session
// detail of one session through the mounted app, tall enough to hold them whole.
func analyticsScreens(session ingest.Session) map[string]string {
	screens := map[string]string{}
	for name, keys := range map[string][]string{"dashboard": {"1"}, "list": {"2"}, "detail": {"2", "enter"}} {
		var m tea.Model = tui.NewApp([]ingest.Session{session})
		m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 100})
		for _, key := range keys {
			m, _ = m.Update(tuitest.Key(key))
		}
		screens[name] = plain(m.View().Content)
	}
	return screens
}

func TestAnalyticsApp_ShowsNothingOfTheStoredOutcome(t *testing.T) {
	t.Parallel()
	fixture := loadStoredOutcomeFixture(t)
	session := qualitySession()
	want := analyticsScreens(session)

	header := ""
	for _, line := range strings.Split(want["list"], "\n") {
		if strings.Contains(line, "Provider") {
			header = line
			break
		}
	}
	if got := strings.Fields(header); !slices.Equal(got, fixture.Screens.ListColumns) {
		t.Errorf("the session list columns = %v, want %v", got, fixture.Screens.ListColumns)
	}
	_, quality, found := strings.Cut(want["detail"], "Quality Metrics")
	if !found {
		t.Fatalf("the detail has no quality metrics:\n%s", want["detail"])
	}
	quality, _, _ = strings.Cut(quality, "Turns")
	var labels []string
	for _, line := range strings.Split(quality, "\n") {
		if label, _, labelled := strings.Cut(line, ":"); labelled {
			labels = append(labels, strings.TrimSpace(label)+":")
		}
	}
	if !slices.Equal(labels, fixture.Screens.DetailLabels) {
		t.Errorf("the quality metrics lines = %v, want %v", labels, fixture.Screens.DetailLabels)
	}
	rest := want["dashboard"]
	for _, card := range fixture.Screens.DashboardCards {
		_, after, found := strings.Cut(rest, card)
		if !found {
			t.Fatalf("the dashboard misses %q, or shows it out of order:\n%s", card, want["dashboard"])
		}
		rest = after
	}

	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			stored := session
			metrics := *session.Metadata.Quality
			metrics.Outcome = &c.Outcome
			stored.Metadata.Quality = &metrics
			for name, got := range analyticsScreens(stored) {
				if got != want[name] {
					t.Errorf("a stored %q changes the %s:\n%s\nwithout it:\n%s", c.Outcome, name, got, want[name])
				}
				if strings.Contains(got, c.Outcome.String()) {
					t.Errorf("the %s says %q:\n%s", name, c.Outcome, got)
				}
			}
		})
	}
}
