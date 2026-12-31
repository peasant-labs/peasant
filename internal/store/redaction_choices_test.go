package store_test

import (
	_ "embed"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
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
		"each_kind_is_saved_and_read":                    runChoicesSavedAndRead,
		"a_choice_is_taken_back":                         runChoiceTakenBack,
		"an_incomplete_choice_is_refused":                runChoiceRefused,
		"choices_stay_when_the_session_grows":            runChoicesStayWhenSessionGrows,
		"choices_stay_when_the_same_text_is_saved_again": runChoicesStayForSameText,
		"a_changed_message_is_asked_again":               runChangedMessageAskedAgain,
		"a_redacted_message_is_not_in_a_publication":     runRedactedMessageNotPublished,
		"a_choice_changes_the_set":                       runChoiceChangesSet,
		"the_reviewed_copy_stays":                        runReviewedCopyStays,
		"only_the_active_copy_is_reviewed":               runOnlyActiveCopyReviewed,
		"suggestions_are_kept_apart":                     runSuggestionsKeptApart,
		"a_deleted_session_takes_everything":             runDeletedSessionTakesEverything,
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

// personIn names the example address in the first field of an entry.
func (s *choiceStore) personIn(t *testing.T, index int) string {
	t.Helper()
	_, entries := s.entries(t)
	at := strings.Index(*entries[index].ContentPreview, choicePerson)
	if at < 0 {
		t.Fatalf("entry %d does not hold the example address", index)
	}
	return findings.Finding{Span: findings.Span{Offset: at, Length: len(choicePerson)}, Rule: "email"}.ID(string(store.FieldContentPreview))
}

func (s *choiceStore) everyKind(t *testing.T) []store.RedactionChoice {
	t.Helper()
	return []store.RedactionChoice{
		{Kind: store.ChoiceText, Decision: store.DecisionRedact, Text: "the example service"},
		{Kind: store.ChoiceFinding, Decision: store.DecisionLeaveIn, EntryIndex: 1, FindingID: s.personIn(t, 1)},
		{Kind: store.ChoiceTurn, Decision: store.DecisionRedact, EntryIndex: 0},
		{Kind: store.ChoiceImage, Decision: store.DecisionRedact, Image: redactchoice.ImageID{1, 2}},
		{Kind: store.ChoiceAllImages, Decision: store.DecisionLeaveIn},
		{Kind: store.ChoiceInstructions, Decision: store.DecisionLeaveIn},
		{Kind: store.ChoiceMemory, Decision: store.DecisionRedact},
	}
}

func (s *choiceStore) save(t *testing.T, generationID string, chosen, takenBack []store.RedactionChoice) {
	t.Helper()
	if err := s.SaveRedactionChoices(t.Context(), s.id, generationID, chosen, takenBack, 5); err != nil {
		t.Fatal(err)
	}
}

func (s *choiceStore) choices(t *testing.T, generationID string) []store.RedactionChoice {
	t.Helper()
	choices, err := s.RedactionChoices(t.Context(), s.id, generationID)
	if err != nil {
		t.Fatal(err)
	}
	return choices
}

func (s *choiceStore) requireChoices(t *testing.T, generationID string, want []store.RedactionChoice) {
	t.Helper()
	if got := s.choices(t, generationID); !reflect.DeepEqual(got, want) {
		t.Fatalf("the saved choices are\n%+v\nwant\n%+v", got, want)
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
	var kinds []store.ChoiceKind
	for _, choice := range want {
		kinds = append(kinds, choice.Kind)
	}
	if !slices.Equal(kinds, store.AllChoiceKinds) {
		t.Fatalf("the case saves %v, and the kinds are %v", kinds, store.AllChoiceKinds)
	}
	s.save(t, projectionFirst, want, nil)
	s.requireChoices(t, projectionFirst, want)
	for i := range want {
		if want[i].Decision = store.DecisionRedact; want[i].Kind == store.ChoiceMemory {
			want[i].Decision = store.DecisionLeaveIn
		}
	}
	s.save(t, projectionFirst, want, nil)
	s.requireChoices(t, projectionFirst, want)
}

func runChoiceTakenBack(t *testing.T, s *choiceStore) {
	want := s.everyKind(t)
	s.save(t, projectionFirst, want, nil)
	for len(want) > 0 {
		s.save(t, projectionFirst, nil, want[:1])
		if want = want[1:]; len(want) > 0 {
			s.requireChoices(t, projectionFirst, want)
		}
	}
	if left := s.choices(t, projectionFirst); len(left) != 0 {
		t.Fatalf("%d choices are left", len(left))
	}
}

func runChoiceRefused(t *testing.T, s *choiceStore) {
	complete := store.RedactionChoice{Kind: store.ChoiceText, Decision: store.DecisionRedact, Text: "x"}
	for _, choice := range []store.RedactionChoice{
		{Kind: store.ChoiceText, Decision: store.DecisionRedact},
		{Kind: store.ChoiceFinding, Decision: store.DecisionLeaveIn},
		{Kind: store.ChoiceFinding, Decision: store.DecisionLeaveIn, FindingID: "contentPreview:0:1:email", EntryIndex: 99},
		{Kind: store.ChoiceTurn, Decision: store.DecisionRedact, EntryIndex: -1},
		{Kind: store.ChoiceImage, Decision: store.DecisionRedact},
		{Kind: "other", Decision: store.DecisionRedact},
		{Kind: store.ChoiceMemory, Decision: "other"},
	} {
		if err := s.SaveRedactionChoices(t.Context(), s.id, projectionFirst, []store.RedactionChoice{complete, choice}, nil, 5); err == nil {
			t.Errorf("%+v was saved", choice)
		}
		if left := s.choices(t, projectionFirst); len(left) != 0 {
			t.Fatalf("a refused save left %+v", left)
		}
	}
}

func runChoicesStayWhenSessionGrows(t *testing.T, s *choiceStore) {
	want := s.everyKind(t)
	s.save(t, projectionFirst, want, nil)
	s.activate(t, s.fixture, projectionSecond, 3, 0, choicePerson)
	s.sweep(t)
	s.requireChoices(t, projectionSecond, want)
	input, _ := s.publication(t)
	if !slices.Contains(input.Choices.LeaveIn, choicePerson) {
		t.Errorf("the address the person left in is lost: %+v", input.Choices)
	}
}

func runChoicesStayForSameText(t *testing.T, s *choiceStore) {
	want := s.everyKind(t)
	s.save(t, projectionFirst, want, nil)
	s.shiftedBy = 1
	s.activate(t, s.fixture, projectionSecond, 1, 0, choicePerson)
	want[1].EntryIndex, want[2].EntryIndex = 2, 1
	s.requireChoices(t, projectionSecond, want)
	s.sweep(t)
	s.requireChoices(t, projectionSecond, want)
}

func runChangedMessageAskedAgain(t *testing.T, s *choiceStore) {
	s.save(t, projectionFirst, s.everyKind(t), nil)
	s.activate(t, s.fixture, projectionSecond, 1, 0, "other.person@example.test")
	refused := func() {
		t.Helper()
		if _, _, err := push.LoadPublicationInput(t.Context(), s, string(s.id)); !errors.Is(err, store.ErrChoiceWithoutEntry) {
			t.Fatalf("the publication of a session whose redacted message changed = %v, want ErrChoiceWithoutEntry", err)
		}
	}
	refused()
	s.sweep(t)
	refused()
	var kinds []store.ChoiceKind
	for _, choice := range s.choices(t, projectionSecond) {
		if kinds = append(kinds, choice.Kind); choice.Kind == store.ChoiceTurn && choice.EntryIndex != store.NoEntryIndex {
			t.Errorf("the redacted message is taken to be entry %d", choice.EntryIndex)
		}
	}
	if slices.Contains(kinds, store.ChoiceFinding) || !slices.Contains(kinds, store.ChoiceTurn) {
		t.Errorf("after the sweep the choices are %v", kinds)
	}
	s.save(t, projectionSecond, nil, []store.RedactionChoice{{Kind: store.ChoiceTurn, Decision: store.DecisionRedact, EntryIndex: store.NoEntryIndex}})
	s.publication(t)
}

func runRedactedMessageNotPublished(t *testing.T, s *choiceStore) {
	const words = "why the example service answers slowly"
	before, detail := s.publication(t)
	if !strings.Contains(detail, words) || before.Choices.Digest(store.NoRedactionChoices) != store.NoRedactionChoices {
		t.Fatal("the case needs the message in the publication before the choice")
	}
	s.save(t, projectionFirst, []store.RedactionChoice{{Kind: store.ChoiceTurn, Decision: store.DecisionRedact, EntryIndex: 0}}, nil)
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
		s.save(t, projectionFirst, []store.RedactionChoice{choice}, nil)
		note()
	}
	slices.Sort(digests)
	// Including every image is the only choice that changes nothing.
	if got := len(slices.Compact(digests)); got != len(all) {
		t.Errorf("%d different sets after %d choices", got, len(all))
	}
}

func (s *choiceStore) review(t *testing.T, generationID string) error {
	t.Helper()
	return s.SaveSessionReview(t.Context(), store.SessionReview{
		SessionID: s.id, GenerationID: generationID, Input: []byte(`{}`), PolicyDigest: strings.Repeat("a", 64), ReviewedAtMs: 7,
	})
}

func (s *choiceStore) saved(t *testing.T, generationID string) bool {
	t.Helper()
	return s.count(t, `SELECT COUNT(*) FROM session_generations WHERE generation_id = ?`, generationID) == 1
}

func runReviewedCopyStays(t *testing.T, s *choiceStore) {
	if err := s.review(t, projectionFirst); err != nil {
		t.Fatal(err)
	}
	s.activate(t, s.fixture, projectionSecond, 3, 0, choicePerson)
	s.sweep(t)
	snapshot, err := s.ReviewedSnapshot(t.Context(), s.id, projectionFirst)
	if err != nil {
		t.Fatalf("the reviewed copy cannot be read after a sweep: %v", err)
	}
	if !snapshot.FullContentVerified || len(snapshot.Main.Entries) != len(s.fixture.Turn) {
		t.Errorf("the reviewed copy has %d entries, want %d in full", len(snapshot.Main.Entries), len(s.fixture.Turn))
	}
	if review, ok, err := s.SessionReview(t.Context(), s.id); err != nil || !ok || review.GenerationID != projectionFirst || review.AgentState != store.AgentNotAsked {
		t.Fatalf("the review is %+v, %t, %v", review, ok, err)
	}
	if err := s.SetAgentState(t.Context(), s.id, store.AgentReading, "codex"); err != nil {
		t.Fatal(err)
	}
	if review, _, err := s.SessionReview(t.Context(), s.id); err != nil || review.AgentState != store.AgentReading || review.Agent != "codex" {
		t.Errorf("the agent state is %+v, %v", review, err)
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
	if err := s.SetAgentState(t.Context(), s.id, store.AgentDone, ""); !errors.Is(err, store.ErrNoReview) {
		t.Errorf("an agent state without a review = %v, want ErrNoReview", err)
	}
}

func runOnlyActiveCopyReviewed(t *testing.T, s *choiceStore) {
	if err := s.DeleteSessionReview(t.Context(), s.id); err != nil {
		t.Fatal(err)
	}
	s.activate(t, s.fixture, projectionSecond, 2, 0, choicePerson)
	if err := s.review(t, projectionFirst); !errors.Is(err, store.ErrGenerationNotActive) {
		t.Fatalf("a review of an older copy = %v, want ErrGenerationNotActive", err)
	}
	if _, ok, err := s.SessionReview(t.Context(), s.id); ok || err != nil {
		t.Fatalf("a refused review was saved: %t, %v", ok, err)
	}
	if err := s.review(t, projectionSecond); err != nil {
		t.Fatal(err)
	}
}

func (s *choiceStore) everySuggestion() []store.RedactionSuggestion {
	return []store.RedactionSuggestion{
		{Kind: store.SuggestText, Text: "the example service", Reason: "the name of a product", Agent: "codex"},
		{Kind: store.SuggestTurn, EntryIndex: 1, Reason: "private talk"},
		{Kind: store.SuggestImage, Image: redactchoice.ImageID{3}, Reason: "shows a calendar"},
	}
}

func runSuggestionsKeptApart(t *testing.T, s *choiceStore) {
	before, detail := s.publication(t)
	want := s.everySuggestion()
	for _, wantAdded := range []int{len(want), 0} {
		added, err := s.AddRedactionSuggestions(t.Context(), s.id, projectionFirst, want, 6)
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

func runDeletedSessionTakesEverything(t *testing.T, s *choiceStore) {
	s.save(t, projectionFirst, s.everyKind(t), nil)
	if _, err := s.AddRedactionSuggestions(t.Context(), s.id, projectionFirst, s.everySuggestion(), 6); err != nil {
		t.Fatal(err)
	}
	if err := s.review(t, projectionFirst); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneSessions(t.Context(), []ingest.SessionID{s.id}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"session_redaction_choices", "session_redaction_suggestions", "session_reviews"} {
		if left := s.count(t, `SELECT COUNT(*) FROM `+table); left != 0 {
			t.Errorf("%d rows are left in %s", left, table)
		}
	}
	s.requireNoForeignKeyDamage(t)
}
