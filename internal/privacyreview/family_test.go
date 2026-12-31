package privacyreview_test

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/family_redactions.yaml
var familyRedactionsYAML []byte

//go:embed testdata/family_redactions.manifest.yaml
var familyRedactionsManifestYAML []byte

// familyMember names a session of a case.
type familyMember string

const (
	memberMain     familyMember = "main"
	memberSubagent familyMember = "subagent"
	memberNested   familyMember = "nested"
	memberOther    familyMember = "other"
)

var familySessions = map[familyMember]schema.SessionID{
	memberMain: reviewedSession, memberSubagent: subagentSession,
	memberNested: "7b7b7b7b-0000-4000-8000-000000000003", memberOther: "7b7b7b7b-0000-4000-8000-000000000004",
}

func TestRedactionsOfATranscript(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name          string         `yaml:"name"`
			Main          []message      `yaml:"main"`
			Subagent      []message      `yaml:"subagent"`
			Nested        []message      `yaml:"nested"`
			Other         []message      `yaml:"other"`
			Before        []reviewStep   `yaml:"before"`
			OtherSessions map[string]int `yaml:"otherSessions"`
			Held          []familyMember `yaml:"held"`
			Gone          []familyMember `yaml:"gone"`
			Want          map[familyMember]struct {
				Sent    []string `yaml:"sent"`
				NotSent []string `yaml:"notSent"`
			} `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(familyRedactionsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(familyRedactionsManifestYAML, "redactions of a transcript")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "redactions of a transcript"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, tc.Main)
			hello := []message{{Role: schema.RoleUser, Text: "hello"}}
			or := func(messages []message) []message {
				if len(messages) == 0 {
					return hello
				}
				return messages
			}
			w.addSubagent(t, or(tc.Subagent))
			w.parents[familySessions[memberNested]] = subagentSession
			if !slices.Contains(tc.Gone, memberNested) {
				w.saveAs(t, familySessions[memberNested], or(tc.Nested))
			}
			w.saveAs(t, familySessions[memberOther], or(tc.Other))
			if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
				t.Fatal(err)
			}
			for _, step := range tc.Before {
				w.run(t, step)
			}
			shown := map[string]int{}
			if len(tc.OtherSessions) > 0 {
				for _, session := range w.open(t).Sessions {
					for _, item := range session.Items {
						if _, asked := tc.OtherSessions[item.Text]; asked {
							shown[item.Text] = max(shown[item.Text], item.OtherSessions)
						}
					}
				}
			}
			for text, want := range tc.OtherSessions {
				if got, there := shown[text]; !there || got != want {
					t.Errorf("the review says %q is redacted in %d other sessions, want %d", text, got, want)
				}
			}
			for member, id := range familySessions {
				if slices.Contains(tc.Gone, member) {
					continue
				}
				publisher, session := w.publish(t, publishAutomatic, string(id))
				if slices.Contains(tc.Held, member) {
					if len(publisher.Calls) != 0 || !session.HeldForPerson {
						t.Errorf("%s ends as %s, %v, after %d uploads", member, session.Status, session.Error, len(publisher.Calls))
					}
					continue
				}
				if session.Status != push.PushStatusNew || len(publisher.Calls) != 1 {
					t.Fatalf("%s ends as %s, %v", member, session.Status, session.Error)
				}
				request, err := json.Marshal(publisher.AuthoritativeCalls)
				if err != nil {
					t.Fatal(err)
				}
				whole := string(publisher.Calls[0].TranscriptBody) + string(request)
				for _, text := range tc.Want[member].Sent {
					if !strings.Contains(whole, text) {
						t.Errorf("%s was sent without %q", member, text)
					}
				}
				for _, text := range tc.Want[member].NotSent {
					if strings.Contains(whole, text) {
						t.Errorf("%s was sent with %q", member, text)
					}
				}
			}
		})
	}
}
