package store_test

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/redaction_choices.yaml
var redactionChoicesYAML []byte

//go:embed testdata/redaction_choices.manifest.yaml
var redactionChoicesManifestYAML []byte

func TestRedactionChoices(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name    string `yaml:"name"`
			Asserts string `yaml:"asserts"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(redactionChoicesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(redactionChoicesManifestYAML, "saved choices")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "saved choices"); err != nil {
		t.Fatal(err)
	}
	runs := map[string]func(*testing.T, *choiceStore){
		"each_kind_is_saved_and_read":                runChoicesSavedAndRead,
		"a_choice_to_leave_in_is_withdrawn":          runChoiceWithdrawn,
		"only_leaving_it_in_ends_a_redaction":        runOnlyLeaveInEndsRedaction,
		"an_incomplete_choice_is_refused":            runChoiceRefused,
		"choices_stay_when_the_session_grows":        runChoicesStayWhenSessionGrows,
		"a_changed_message_is_missing":               runChangedMessageMissing,
		"a_message_that_came_later_is_missing_too":   runLaterMessageMissing,
		"a_redacted_message_is_not_in_a_publication": runRedactedMessageNotPublished,
		"a_choice_changes_the_set":                   runChoiceChangesSet,
		"the_reviewed_copy_stays":                    runReviewedCopyStays,
		"a_second_review_replaces_the_first":         runReviewReplaced,
		"new_and_changed_messages":                   runReviewChanges,
		"nothing_is_reviewed":                        runNoReview,
		"suggestions_are_kept_apart":                 runSuggestionsKeptApart,
		"choices_outlive_a_pruned_session":           runChoicesOutlivePrune,
	}
	for _, name := range names {
		run, ok := runs[name]
		if !ok {
			t.Fatalf("no test runs the case %q", name)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := loadProjectionFixture(t)
			s := &choiceStore{projectionStore: openProjectionStore(t), fixture: f}
			s.nested = true
			s.activate(t, f, projectionFirst, 1, 0, choicePerson)
			run(t, s)
		})
	}
}

const choicePerson = "example.person@example.test"

type choiceStore struct {
	*projectionStore
	fixture projectionFixture
}

func (s *choiceStore) text(text string, decision store.Decision, rule string) store.RedactionChoice {
	return store.RedactionChoice{Kind: store.ChoiceText, Decision: decision, Text: s.RedactionKey().Text(text, false), Rule: rule}
}

// message is a choice about the first message.
func (s *choiceStore) message(t *testing.T, decision store.Decision) store.RedactionChoice {
	t.Helper()
	_, entries := s.entries(t)
	return store.RedactionChoice{Kind: store.ChoiceMessage, Decision: decision, Text: s.RedactionKey().Text(*entries[0].ContentPreview, true)}
}

// everyKind returns a choice of each kind, and two about a text.
func (s *choiceStore) everyKind(t *testing.T) []store.RedactionChoice {
	t.Helper()
	return []store.RedactionChoice{
		s.text("the example service", store.DecisionRedact, ""),
		s.text(choicePerson, store.DecisionLeaveIn, "email"),
		s.message(t, store.DecisionRedact),
		{Kind: store.ChoiceImage, Decision: store.DecisionRedact, Image: redactchoice.ImageID{1, 2}},
		{Kind: store.ChoiceAllImages, Decision: store.DecisionLeaveIn},
		{Kind: store.ChoiceInstructions, Decision: store.DecisionLeaveIn},
		{Kind: store.ChoiceMemory, Decision: store.DecisionRedact},
	}
}

func (s *choiceStore) save(t *testing.T, chosen, withdrawn []store.RedactionChoice) {
	t.Helper()
	_, entries := s.entries(t)
	store.NoteSeen(s.RedactionKey(), chosen, entries)
	if err := s.SaveRedactionChoices(t.Context(), []store.SessionChoices{{SessionID: s.id, Chosen: chosen, Withdrawn: withdrawn}}, 5); err != nil {
		t.Fatal(err)
	}
}

// choices returns the saved choices without the places where they were seen.
func (s *choiceStore) choices(t *testing.T) []store.RedactionChoice {
	t.Helper()
	choices, err := s.RedactionChoices(t.Context(), s.id)
	if err != nil {
		t.Fatal(err)
	}
	if len(choices.Elsewhere) != 0 {
		t.Fatalf("a session by itself has choices from elsewhere: %+v", choices.Elsewhere)
	}
	return withoutPlaces(choices.Own)
}

func withoutPlaces(choices []store.RedactionChoice) []store.RedactionChoice {
	out := slices.Clone(choices)
	for i := range out {
		out[i].Seen, out[i].ChosenAtMs = nil, 0
	}
	slices.SortFunc(out, func(a, b store.RedactionChoice) int {
		return strings.Compare(fmt.Sprintf("%+v", a), fmt.Sprintf("%+v", b))
	})
	return out
}

func (s *choiceStore) requireChoices(t *testing.T, want []store.RedactionChoice) {
	t.Helper()
	if got, want := s.choices(t), withoutPlaces(want); !reflect.DeepEqual(got, want) {
		t.Fatalf("the saved choices are\n%+v\nwant\n%+v", got, want)
	}
}

func (s *choiceStore) requireMissing(t *testing.T, want bool) {
	t.Helper()
	_, _, err := push.LoadPublicationInput(t.Context(), s, string(s.id))
	if errors.Is(err, store.ErrRedactionMissing) != want {
		t.Fatalf("the publication input gives %v; want something missing: %t", err, want)
	}
	if reason, err := s.RedactionHold(t.Context(), s.id); err != nil || (reason != nil) != want {
		t.Fatalf("the session waits because of %v, %v; want it to wait: %t", reason, err, want)
	}
}

func (s *choiceStore) sweep(t *testing.T) {
	t.Helper()
	if _, err := s.SweepSession(t.Context(), s.id); err != nil {
		t.Fatal(err)
	}
	s.requireNoForeignKeyDamage(t)
}

func (s *choiceStore) publication(t *testing.T) (ingest.PublicationInputBundle, string) {
	t.Helper()
	input, detail, err := push.LoadPublicationInput(t.Context(), s, string(s.id))
	if err != nil {
		t.Fatal(err)
	}
	return input, jsonText(t, detail)
}

func jsonText(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func runChoicesSavedAndRead(t *testing.T, s *choiceStore) {
	want := s.everyKind(t)
	kinds := map[store.ChoiceKind]bool{}
	for _, choice := range want {
		kinds[choice.Kind] = true
	}
	if len(kinds) != len(store.AllChoiceKinds) {
		t.Fatalf("the case saves %v, and the kinds are %v", kinds, store.AllChoiceKinds)
	}
	s.save(t, want, nil)
	s.requireChoices(t, want)
	// The other answer about each of them takes the place of the first.
	for i := range want {
		if want[i].Rule = ""; want[i].Decision == store.DecisionRedact {
			want[i].Decision = store.DecisionLeaveIn
		} else {
			want[i].Decision = store.DecisionRedact
		}
	}
	s.save(t, want, nil)
	s.requireChoices(t, want)
}

func runChoiceWithdrawn(t *testing.T, s *choiceStore) {
	choices := s.everyKind(t)
	s.save(t, choices, nil)
	for _, choice := range slices.Clone(choices) {
		err := s.SaveRedactionChoices(t.Context(), []store.SessionChoices{{SessionID: s.id, Chosen: nil, Withdrawn: []store.RedactionChoice{choice}}}, 6)
		if (err != nil) != (choice.Decision == store.DecisionRedact) {
			t.Errorf("withdrawing %s %s gives %v", choice.Decision, choice.Kind, err)
		}
	}
	s.requireChoices(t, slices.DeleteFunc(choices, func(c store.RedactionChoice) bool { return c.Decision == store.DecisionLeaveIn }))
}

func runOnlyLeaveInEndsRedaction(t *testing.T, s *choiceStore) {
	redact := s.text("the example service", store.DecisionRedact, "")
	whole := store.RedactionChoice{Kind: store.ChoiceMessage, Decision: store.DecisionRedact, Text: s.RedactionKey().Text("the example service", true)}
	s.save(t, []store.RedactionChoice{redact, whole}, nil)
	s.save(t, []store.RedactionChoice{redact, s.text("the example", store.DecisionLeaveIn, "")}, nil)
	s.requireChoices(t, []store.RedactionChoice{redact, whole, s.text("the example", store.DecisionLeaveIn, "")})
	leave := s.text("the example service", store.DecisionLeaveIn, "email")
	s.save(t, []store.RedactionChoice{leave}, nil)
	s.requireChoices(t, []store.RedactionChoice{leave, s.text("the example", store.DecisionLeaveIn, "")})
}

func runChoiceRefused(t *testing.T, s *choiceStore) {
	complete := s.text("x", store.DecisionRedact, "")
	for _, choice := range []store.RedactionChoice{
		{Kind: store.ChoiceText, Decision: store.DecisionRedact},
		{Kind: store.ChoiceMessage, Decision: store.DecisionRedact, Text: complete.Text},
		{Kind: store.ChoiceText, Decision: store.DecisionRedact, Text: complete.Text, Rule: "email"},
		{Kind: store.ChoiceImage, Decision: store.DecisionRedact},
		{Kind: "other", Decision: store.DecisionRedact},
		{Kind: store.ChoiceMemory, Decision: "other"},
	} {
		if err := s.SaveRedactionChoices(t.Context(), []store.SessionChoices{{SessionID: s.id, Chosen: []store.RedactionChoice{complete, choice}, Withdrawn: nil}}, 5); err == nil {
			t.Errorf("%+v was saved", choice)
		}
		if left := s.choices(t); len(left) != 0 {
			t.Fatalf("a refused save left %+v", left)
		}
	}
}

func runChoicesStayWhenSessionGrows(t *testing.T, s *choiceStore) {
	want := s.everyKind(t)
	s.save(t, want, nil)
	s.activate(t, s.fixture, projectionSecond, 3, 0, choicePerson)
	s.sweep(t)
	s.requireChoices(t, want)
	s.requireMissing(t, false)
}

func runChangedMessageMissing(t *testing.T, s *choiceStore) {
	choices := []store.RedactionChoice{s.message(t, store.DecisionRedact)}
	s.save(t, choices, nil)
	s.shiftedBy = 1
	s.activate(t, s.fixture, projectionSecond, 1, 0, "other.person@example.test")
	s.requireMissing(t, true)
	s.sweep(t)
	s.requireMissing(t, true)
	if err := s.NoteRedactionPlaces(t.Context(), s.id); err != nil {
		t.Fatal(err)
	}
	s.requireMissing(t, true)
	// The person looked, and the redaction stays.
	s.save(t, choices, nil)
	s.requireMissing(t, false)
	s.requireChoices(t, choices)
}

func runLaterMessageMissing(t *testing.T, s *choiceStore) {
	s.save(t, []store.RedactionChoice{s.text(choicePerson, store.DecisionRedact, "")}, nil)
	s.activate(t, s.fixture, projectionSecond, 3, 0, choicePerson)
	if err := s.NoteRedactionPlaces(t.Context(), s.id); err != nil {
		t.Fatal(err)
	}
	s.requireMissing(t, false)
	s.activate(t, s.fixture, "projection-third", 1, 0, choicePerson)
	s.requireMissing(t, true)
}

func runRedactedMessageNotPublished(t *testing.T, s *choiceStore) {
	const words = "why the example service answers slowly"
	before, detail := s.publication(t)
	if !strings.Contains(detail, words) || before.Choices.Digest(store.NoRedactionChoices) != store.NoRedactionChoices {
		t.Fatal("the case needs the message in the publication before the choice")
	}
	s.save(t, []store.RedactionChoice{s.message(t, store.DecisionRedact)}, nil)
	after, detail := s.publication(t)
	if whole := detail + jsonText(t, after.Entries); strings.Contains(whole, words) {
		t.Fatal("the redacted message is still in the input of the publication")
	}
	if !strings.Contains(detail, redactchoice.TextPlaceholder) {
		t.Error("the transcript does not show that a message was redacted")
	}
	if len(after.Entries) != len(before.Entries) {
		t.Errorf("the publication has %d entries, and had %d", len(after.Entries), len(before.Entries))
	}
}

func runChoiceChangesSet(t *testing.T, s *choiceStore) {
	var digests []string
	note := func() {
		input, _ := s.publication(t)
		digests = append(digests, input.Choices.Digest(store.NoRedactionChoices))
	}
	note()
	all := s.everyKind(t)
	for _, choice := range all {
		s.save(t, []store.RedactionChoice{choice}, nil)
		note()
	}
	slices.Sort(digests)
	// Including every image is the only choice that changes nothing.
	if got := len(slices.Compact(digests)); got != len(all) {
		t.Errorf("%d different sets after %d choices", got, len(all))
	}
}

func (s *choiceStore) review(t *testing.T) store.SessionReview {
	t.Helper()
	review, err := s.StartSessionReview(t.Context(), s.id, strings.Repeat("a", 64), 7)
	if err != nil {
		t.Fatal(err)
	}
	return review
}

// reviewed reads the copy under review.
func (s *choiceStore) reviewed(t *testing.T, withChoices bool) *push.ReviewedCopy {
	t.Helper()
	reviewed, err := push.LoadReviewedCopy(t.Context(), s, string(s.id), withChoices)
	if err != nil {
		t.Fatal(err)
	}
	return reviewed
}

// output builds what publishing the copy under review would send, and names it.
func (s *choiceStore) output(t *testing.T) (*push.Publication, string) {
	t.Helper()
	policy := s.fixture.policy(t)
	redactor, err := redact.NewRedactor(policy.Level, policy.CustomPatterns, policy.XDG)
	if err != nil {
		t.Fatal(err)
	}
	reviewed := s.reviewed(t, true)
	publication, err := push.BuildPublication(t.Context(), push.PublicationSource{
		Input: reviewed.Input, Detail: reviewed.Detail, Emit: defaults.PublishSchemaVersion, Redactor: redactor,
	})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := publication.OutputDigest()
	if err != nil {
		t.Fatal(err)
	}
	return publication, digest.String()
}

func (s *choiceStore) saved(t *testing.T, generationID string) bool {
	t.Helper()
	return s.count(t, `SELECT COUNT(*) FROM session_generations WHERE generation_id = ?`, generationID) == 1
}

func runReviewedCopyStays(t *testing.T, s *choiceStore) {
	s.save(t, s.everyKind(t), nil)
	if review := s.review(t); review.GenerationID != projectionFirst || review.AgentState != store.AgentNotAsked || review.OutputDigest != "" {
		t.Fatalf("the review is %+v", review)
	}
	first, want := s.output(t)
	s.activate(t, s.fixture, projectionSecond, 3, 0, choicePerson)
	s.sweep(t)
	second, got := s.output(t)
	if got != want {
		t.Errorf("after the session grew, the reviewed copy gives another result:\n%s\nwant\n%s", second.Transcript, first.Transcript)
	}
	if counted, shown := second.Request.Stats.TurnCount, len(s.reviewed(t, true).Detail.Turns); counted != shown {
		t.Errorf("the reviewed copy counts %d turns and shows %d", counted, shown)
	}
	if raw := s.reviewed(t, false); !raw.Input.Choices.Empty() || !strings.Contains(jsonText(t, raw.Detail), "Please check") {
		t.Error("the reviewed copy as recorded is not whole")
	}
	s.save(t, []store.RedactionChoice{s.text("handler", store.DecisionRedact, "")}, nil)
	if _, other := s.output(t); other == want {
		t.Error("another choice gives the same result")
	}
	if err := s.SetAgentState(t.Context(), s.id, store.AgentReading, string(schema.HarnessCodex)); err != nil {
		t.Fatal(err)
	}
	if review, err := s.SessionReview(t.Context(), s.id); err != nil || review.AgentState != store.AgentReading || review.Agent != string(schema.HarnessCodex) {
		t.Errorf("the agent state is %+v, %v", review, err)
	}
	if err := s.SetReviewOutput(t.Context(), s.id, strings.Repeat("b", 64), store.NoRedactionChoices, want); err != nil {
		t.Fatal(err)
	}
	if review, err := s.SessionReview(t.Context(), s.id); err != nil || review.OutputDigest != want || review.ChoicesDigest != store.NoRedactionChoices || review.PolicyDigest != strings.Repeat("b", 64) {
		t.Errorf("the noted result is %+v, %v", review, err)
	}
	if err := s.DeleteSessionReview(t.Context(), s.id); err != nil {
		t.Fatal(err)
	}
	if pending := s.count(t, `SELECT content_sweep_pending FROM sessions`); pending != 1 {
		t.Error("the session is not flagged for the sweep after its review ended")
	}
	s.sweep(t)
	if s.saved(t, projectionFirst) {
		t.Error("the sweep keeps a copy that nobody reviews")
	}
}

func runReviewChanges(t *testing.T, s *choiceStore) {
	s.review(t)
	want := func(want store.ReviewChanges) {
		t.Helper()
		if got, err := s.ReviewChanges(t.Context(), s.id); err != nil || got != want {
			t.Fatalf("the session differs from the review by %+v, %v; want %+v", got, err, want)
		}
	}
	want(store.ReviewChanges{Active: projectionFirst})
	s.activate(t, s.fixture, projectionSecond, 3, 0, choicePerson)
	want(store.ReviewChanges{NewMessages: 4, Active: projectionSecond})
	s.activate(t, s.fixture, "projection-third", 1, 0, "other.person@example.test")
	want(store.ReviewChanges{Changed: true, Active: "projection-third"})
}

func runReviewReplaced(t *testing.T, s *choiceStore) {
	s.review(t)
	s.activate(t, s.fixture, projectionSecond, 2, 0, choicePerson)
	if review := s.review(t); review.GenerationID != projectionSecond {
		t.Fatalf("the second review is of %s, want the copy that is active", review.GenerationID)
	}
	s.sweep(t)
	if s.saved(t, projectionFirst) {
		t.Error("the sweep keeps the copy of the review that was replaced")
	}
}

func runNoReview(t *testing.T, s *choiceStore) {
	if err := s.DeleteSessionReview(t.Context(), s.id); err != nil {
		t.Errorf("ending a review that does not exist = %v", err)
	}
	_, reviewErr := s.SessionReview(t.Context(), s.id)
	_, readErr := push.LoadReviewedCopy(t.Context(), s, string(s.id), true)
	for name, err := range map[string]error{"review": reviewErr, "read": readErr, "agent": s.SetAgentState(t.Context(), s.id, store.AgentDone, "")} {
		if !errors.Is(err, store.ErrNoReview) {
			t.Errorf("%s without a review = %v, want ErrNoReview", name, err)
		}
	}
	if _, err := s.StartSessionReview(t.Context(), s.id, "", 7); err == nil {
		t.Error("a review with no policy was started")
	}
}

func (s *choiceStore) everySuggestion() []store.RedactionSuggestion {
	return []store.RedactionSuggestion{
		{Kind: store.SuggestText, Text: "the example service", Reason: "the name of a product", Agent: string(schema.HarnessCodex)},
		{Kind: store.SuggestTurn, EntryIndex: 1, Reason: "private talk"},
		{Kind: store.SuggestImage, Image: redactchoice.ImageID{3}, Reason: "shows a calendar"},
	}
}

func runSuggestionsKeptApart(t *testing.T, s *choiceStore) {
	before, detail := s.publication(t)
	want := s.everySuggestion()
	for _, wantAdded := range []int{len(want), 0} {
		added, err := s.AddRedactionSuggestions(t.Context(), []store.SessionSuggestions{{SessionID: s.id, GenerationID: projectionFirst, Suggestions: want}}, 6)
		if err != nil || added != wantAdded {
			t.Fatalf("%d suggestions were added, %v; want %d", added, err, wantAdded)
		}
	}
	got, err := s.RedactionSuggestions(t.Context(), s.id, projectionFirst)
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i].ID = 0
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the suggestions are %+v, want %+v", got, want)
	}
	if after, afterDetail := s.publication(t); !reflect.DeepEqual(after, before) || afterDetail != detail {
		t.Error("a suggestion changed the publication")
	}
}

func runChoicesOutlivePrune(t *testing.T, s *choiceStore) {
	want := s.everyKind(t)
	s.save(t, want, nil)
	if _, err := s.AddRedactionSuggestions(t.Context(), []store.SessionSuggestions{{SessionID: s.id, GenerationID: projectionFirst, Suggestions: s.everySuggestion()}}, 6); err != nil {
		t.Fatal(err)
	}
	s.review(t)
	if _, err := s.PruneSessions(t.Context(), []ingest.SessionID{s.id}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"session_redaction_suggestions", "session_reviews"} {
		if left := s.count(t, `SELECT COUNT(*) FROM `+table); left != 0 {
			t.Errorf("%d rows are left in %s", left, table)
		}
	}
	s.requireNoForeignKeyDamage(t)
	// Of a text that can be guessed no digest stays, only that there was a
	// redaction. The person is asked, and then redacts it again.
	guessable := func(choice store.RedactionChoice) bool { return choice.Text.IsGuessable() }
	short := s.text("the example service", store.DecisionRedact, "")
	if !guessable(short) || !slices.ContainsFunc(want, guessable) || slices.ContainsFunc(want, func(c store.RedactionChoice) bool { return c.Kind == store.ChoiceMessage && guessable(c) }) {
		t.Fatal("the case needs a text that can be guessed and a message that cannot")
	}
	var forgotten []store.RedactionChoice
	kept := slices.DeleteFunc(s.choices(t), func(choice store.RedactionChoice) bool {
		if choice.Text.IsForgotten() {
			forgotten = append(forgotten, choice)
		}
		return choice.Text.IsForgotten()
	})
	want = slices.DeleteFunc(want, guessable)
	if !reflect.DeepEqual(kept, withoutPlaces(want)) || len(forgotten) != 1 {
		t.Fatalf("after a prune there are %d forgotten redactions and\n%+v\nwant 1 and\n%+v", len(forgotten), kept, withoutPlaces(want))
	}
	s.revision = capturePublication(t, s.Store, s.entry)
	s.activate(t, s.fixture, projectionSecond, 1, 0, choicePerson)
	s.requireMissing(t, true)
	s.save(t, []store.RedactionChoice{short}, forgotten)
	// Nothing stands around the message that was redacted whole, so its place was
	// forgotten too. The person keeps it redacted.
	s.requireMissing(t, true)
	s.save(t, want, nil)
	s.requireMissing(t, false)
	if _, detail := s.publication(t); strings.Contains(detail, "the example service") || !strings.Contains(detail, choicePerson) {
		t.Error("the choices do not count when the session is read again")
	}
}
