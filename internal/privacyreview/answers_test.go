package privacyreview_test

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

var (
	//go:embed testdata/answers.yaml
	answersYAML []byte
	//go:embed testdata/answers.manifest.yaml
	answersManifestYAML []byte
)

// TestAnswersCountInTheirSession proves that an answer in one session releases
// nothing in another one that the person did not answer there, by hand and by
// automatic publishing. Three sessions of a transcript are pruned at once, or one
// loses a text and the person lets it go there.
func TestAnswersCountInTheirSession(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name string `yaml:"name"`
			Text string `yaml:"text"`
			// Says is the session that says the text in a message, and Holds another
			// one that has it only in Details or beside a message.
			Says    familyMember `yaml:"says"`
			Holds   familyMember `yaml:"holds"`
			Details details      `yaml:"details"`
			Extra   string       `yaml:"extra"`
			// Answered is where the person is done after the prune. With Lost, the text
			// is gone from its message and they leave in what is missing, and Answered
			// is where it comes back.
			Answered familyMember `yaml:"answered"`
			Lost     bool         `yaml:"lost"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(answersYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(answersManifestYAML, "answers in one session")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	members := []familyMember{memberMain, memberSubagent, memberNested}
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			hello := []message{{Role: schema.RoleUser, Text: "hello there"}, {Role: schema.RoleAssistant, Text: "I see"}}
			says := []message{{Role: schema.RoleUser, Text: "ask about " + tc.Text + " again"}, {Role: schema.RoleAssistant, Text: "I see"}}
			messages := map[familyMember][]message{memberMain: hello, memberSubagent: hello, memberNested: hello}
			if tc.Extra != "" {
				messages[tc.Holds] = []message{hello[0], {Role: schema.RoleAssistant, Text: "I see", Extra: tc.Extra}}
			}
			messages[tc.Says] = says
			w := newWorld(t, messages[memberMain])
			w.details = map[schema.SessionID]details{}
			if tc.Holds != "" {
				w.details[familySessions[tc.Holds]] = tc.Details
			}
			w.parents = map[schema.SessionID]schema.SessionID{subagentSession: reviewedSession, familySessions[memberNested]: subagentSession}
			harvest := func() {
				for _, member := range members {
					w.saveAs(t, familySessions[member], messages[member])
				}
				if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
					t.Fatal(err)
				}
			}
			w.subagents = []string{subagentSession, string(familySessions[memberNested])}
			harvest()
			redacts, leaves := store.DecisionRedact, store.DecisionLeaveIn
			decide := func(member familyMember, answer privacyreview.Answer) {
				t.Helper()
				answer.SessionID = string(familySessions[member])
				if _, err := w.service.Decide(t.Context(), reviewedSession, []privacyreview.Answer{answer}); err != nil {
					t.Fatalf("an answer in %s: %v", member, err)
				}
			}
			held := func(member familyMember, kind string) string {
				t.Helper()
				for _, item := range w.open(t).Sessions[slices.Index(members, member)].Items {
					if item.Kind == kind {
						return item.ID
					}
				}
				t.Fatalf("%s has no item of the kind %s", member, kind)
				return ""
			}
			decide(tc.Says, privacyreview.Answer{Text: tc.Text, Decision: &redacts})
			if tc.Lost {
				messages[tc.Says] = hello
				harvest()
				decide(tc.Says, privacyreview.Answer{ItemID: held(tc.Says, privacyreview.KindMissing), Decision: &leaves})
				// It comes back, in a session that the answer was not about.
				messages[tc.Answered] = says
				harvest()
				for _, member := range members {
					w.requireSent(t, member, tc.Text, false)
				}
				return
			}
			if pruned, err := w.db.PruneSessions(t.Context(), []ingest.SessionID{reviewedSession, subagentSession, familySessions[memberNested]}); err != nil || pruned.Deleted != 3 {
				t.Fatalf("pruned %+v: %v", pruned, err)
			}
			harvest()
			for _, member := range members {
				w.requireSent(t, member, tc.Text, true)
			}
			decide(tc.Answered, privacyreview.Answer{ItemID: held(tc.Answered, privacyreview.KindForgotten), Done: true})
			for _, member := range members {
				if member != tc.Answered {
					w.requireSent(t, member, tc.Text, true)
				}
			}
			decide(tc.Says, privacyreview.Answer{Text: tc.Text, Decision: &redacts})
			for _, member := range members {
				if member != tc.Answered {
					decide(member, privacyreview.Answer{ItemID: held(member, privacyreview.KindForgotten), Done: true})
				}
			}
			for _, member := range members {
				w.requireSent(t, member, tc.Text, false)
			}
		})
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "answers in one session"); err != nil {
		t.Fatal(err)
	}
}

// TestASessionWaitsWithoutTheOneBetween proves that a session still waits when the
// one that joins it to the answered session is pruned, and nothing says any more
// that the two belong together.
func TestASessionWaitsWithoutTheOneBetween(t *testing.T) {
	t.Parallel()
	says := []message{{Role: schema.RoleUser, Text: "ask about mill again"}}
	nested := familySessions[memberNested]
	w := newWorld(t, says)
	redacts := store.DecisionRedact
	decide := func(answer privacyreview.Answer) {
		t.Helper()
		if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
			t.Fatal(err)
		}
		if answer.Done {
			items := w.open(t).Sessions[0].Items
			answer.ItemID = items[slices.IndexFunc(items, func(item privacyreview.Item) bool { return item.Kind == privacyreview.KindForgotten })].ID
		}
		if _, err := w.service.Decide(t.Context(), reviewedSession, []privacyreview.Answer{answer}); err != nil {
			t.Fatal(err)
		}
	}
	prune := func(ids ...ingest.SessionID) {
		t.Helper()
		if pruned, err := w.db.PruneSessions(t.Context(), ids); err != nil || pruned.Deleted != len(ids) {
			t.Fatalf("pruned %+v: %v", pruned, err)
		}
	}
	decide(privacyreview.Answer{Text: "mill", Decision: &redacts})
	prune(reviewedSession)
	w.save(t)
	w.parents = map[schema.SessionID]schema.SessionID{subagentSession: reviewedSession, nested: subagentSession}
	w.saveAs(t, subagentSession, says)
	w.saveAs(t, nested, says)
	decide(privacyreview.Answer{Done: true})
	w.requireSent(t, memberNested, "mill", true)
	prune(nested, subagentSession)
	delete(w.parents, nested) // the session it names is not stored
	w.saveAs(t, nested, says)
	w.requireSent(t, memberNested, "mill", true)
}

// requireSent publishes a session by hand and automatically. Both hold it, or both
// send it without the text in its messages.
func (w *world) requireSent(t *testing.T, member familyMember, text string, held bool) {
	t.Helper()
	for _, how := range []publishHow{publishAutomatic, publishByHand} {
		publisher, session := w.publish(t, how, string(familySessions[member]))
		if held {
			if len(publisher.Calls) != 0 || !session.HeldForPerson {
				t.Errorf("%s, %s: it ends as %s after %d uploads, and it has to wait", member, how, session.Status, len(publisher.Calls))
			}
			continue
		}
		if how == publishByHand && session.Status == push.PushStatusSkipped {
			continue // the same was sent automatically just before
		}
		if session.Status != push.PushStatusNew || len(publisher.Calls) != 1 {
			t.Errorf("%s, %s: it ends as %s, %v", member, how, session.Status, session.Error)
			continue
		}
		request, err := json.Marshal(publisher.AuthoritativeCalls)
		if err != nil {
			t.Fatal(err)
		}
		if whole := string(publisher.Calls[0].TranscriptBody) + string(request); strings.Contains(whole, fmt.Sprintf("about %s again", text)) {
			t.Errorf("%s, %s: it was sent with the text", member, how)
		}
	}
}
