package privacyreview_test

import (
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/agent_readings.yaml
var agentReadingsYAML []byte

//go:embed testdata/agent_readings.manifest.yaml
var agentReadingsManifestYAML []byte

const subagentSession = "7b7b7b7b-0000-4000-8000-000000000002"

func TestAgentReading(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name     string       `yaml:"name"`
			Messages []message    `yaml:"messages"`
			Subagent []message    `yaml:"subagent"`
			Before   []reviewStep `yaml:"before"`
			Want     []string     `yaml:"want"`
			NotWant  []string     `yaml:"notWant"`
			Refused  bool         `yaml:"refused"`
			HandIn   []struct {
				Subagent bool   `yaml:"subagent"`
				Text     string `yaml:"text"`
				Reason   string `yaml:"reason"`
			} `yaml:"handIn"`
			Error string `yaml:"error"`
			Saved int    `yaml:"saved"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(agentReadingsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(agentReadingsManifestYAML, "agent readings")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "agent readings"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, tc.Messages)
			w.saveAs(t, subagentSession, tc.Subagent)
			w.subagents = []string{subagentSession}
			if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
				t.Fatal(err)
			}
			for _, step := range tc.Before {
				w.run(t, step)
			}
			before, err := w.db.SessionReview(t.Context(), reviewedSession)
			if err != nil {
				t.Fatal(err)
			}
			reading, err := w.service.ForAgent(t.Context(), reviewedSession, string(schema.HarnessCodex))
			if tc.Refused {
				after, reviewErr := w.db.SessionReview(t.Context(), reviewedSession)
				if !errors.Is(err, store.ErrChoiceWithoutEntry) || reviewErr != nil || after != before {
					t.Fatalf("the reading ends with %v, and the review went from %+v to %+v, %v", err, before, after, reviewErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(reading)
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range tc.Want {
				if !strings.Contains(string(raw), text) {
					t.Errorf("the agent does not read %q: %s", text, raw)
				}
			}
			for _, text := range tc.NotWant {
				if strings.Contains(string(raw), text) {
					t.Errorf("the agent reads %q: %s", text, raw)
				}
			}
			if len(tc.HandIn) == 0 {
				return
			}
			var given []privacyreview.AgentSuggestion
			for _, one := range tc.HandIn {
				suggestion := privacyreview.AgentSuggestion{Text: one.Text, Reason: one.Reason}
				if one.Subagent {
					suggestion.SessionID = subagentSession
				}
				given = append(given, suggestion)
			}
			saved, err := w.service.FromAgent(t.Context(), reviewedSession, "", given)
			if got := errorText(err); got != tc.Error || saved != tc.Saved {
				t.Errorf("%d suggestions are saved, %q; want %d, %q", saved, got, tc.Saved, tc.Error)
			}
			stored := 0
			for _, state := range w.open(t).Sessions {
				for _, item := range state.Items {
					if item.Group == privacyreview.GroupSuggestions {
						stored++
					}
				}
			}
			if stored != tc.Saved {
				t.Errorf("the review holds %d suggestions, want %d", stored, tc.Saved)
			}
		})
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
