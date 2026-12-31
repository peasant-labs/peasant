package store_test

import (
	_ "embed"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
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
		"each_kind_is_saved_and_read":                    runChoicesSavedAndRead,
		"a_choice_is_taken_back":                         runChoiceTakenBack,
		"an_incomplete_choice_is_refused":                runChoiceRefused,
		"choices_stay_when_the_session_grows":            runChoicesStayWhenSessionGrows,
		"choices_stay_when_the_same_text_is_saved_again": runChoicesStayForSameText,
		"a_changed_message_is_asked_again":               runChangedMessageAskedAgain,
		"a_choice_follows_only_its_text":                 runChoiceFollowsOnlyItsText,
		"a_redacted_message_is_not_in_a_publication":     runRedactedMessageNotPublished,
		"a_choice_changes_the_set":                       runChoiceChangesSet,
		"the_reviewed_copy_stays":                        runReviewedCopyStays,
		"a_second_review_replaces_the_first":             runReviewReplaced,
		"new_and_changed_messages":                       runReviewChanges,
		"nothing_is_reviewed":                            runNoReview,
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
	for i := range choices {
		if choices[i].ID == 0 {
			t.Fatalf("the saved choice %+v has no ID", choices[i])
		}
		choices[i].ID = 0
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
	if !slices.Contains(input.Choices.LeaveIn, redactchoice.LeftIn{Text: choicePerson, Rule: "email"}) {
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
	// The person redacted a finding in another message too.
	s.save(t, projectionFirst, []store.RedactionChoice{{Kind: store.ChoiceFinding, Decision: store.DecisionRedact, EntryIndex: 0, FindingID: "contentPreview:0:3:possible"}}, nil)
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
	lost, err := s.HasLostChoices(t.Context(), s.id)
	if err != nil || !lost {
		t.Errorf("the session has lost a choice: %v, %v", lost, err)
	}
	saved, err := s.RedactionChoices(t.Context(), s.id, projectionSecond)
	if err != nil {
		t.Fatal(err)
	}
	var stayed []store.RedactionChoice
	for _, choice := range saved {
		if choice.Kind != store.ChoiceTurn && choice.Kind != store.ChoiceFinding {
			continue
		}
		if choice.Decision != store.DecisionRedact || choice.EntryIndex != store.NoEntryIndex || choice.WasIndex != 0 {
			t.Errorf("after the sweep there is the choice %+v", choice)
		}
		stayed = append(stayed, choice)
	}
	if len(stayed) != 2 {
		t.Fatalf("%d choices to redact are left, want the message and the finding", len(stayed))
	}
	// Each one is answered by itself.
	s.save(t, projectionSecond, nil, stayed[:1])
	refused()
	s.save(t, projectionSecond, nil, stayed[1:])
	s.publication(t)
	if lost, err := s.HasLostChoices(t.Context(), s.id); err != nil || lost {
		t.Errorf("after the answers the session has lost a choice: %v, %v", lost, err)
	}
}

// runChoiceFollowsOnlyItsText deletes the row a choice is about beside a row
// that differs from it in one column.
func runChoiceFollowsOnlyItsText(t *testing.T, s *choiceStore) {
	s.save(t, projectionFirst, []store.RedactionChoice{{Kind: store.ChoiceTurn, Decision: store.DecisionRedact, EntryIndex: 0}}, nil)
	conn := takeConn(t, s.PoolForTest())
	defer s.PoolForTest().Put(conn)
	var columns []string
	if err := sqlitex.Execute(conn, `SELECT name FROM pragma_table_info('session_entry_bodies') WHERE name NOT IN ('body_id', 'body_digest') ORDER BY cid`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error { columns = append(columns, stmt.ColumnText(0)); return nil },
	}); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if err := sqlitex.Execute(conn, query, &sqlitex.ExecOptions{Args: args}); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`PRAGMA foreign_keys = ON`)
	names := strings.Join(columns, ", ")
	// The text of an entry is these columns. The others can change when a
	// session is read again.
	for _, changed := range []string{"", "entry_type", "role", "content_preview", "tool_input", "tool_output", "extra", "extra_verbatim"} {
		exec(`SAVEPOINT one_column`)
		exec(`PRAGMA defer_foreign_keys = ON`)
		values := names
		if changed != "" {
			values = strings.Replace(names, changed, "'another'", 1)
			if changed == "extra" {
				values = strings.Replace(names, ", extra,", ", 'another',", 1)
			}
		}
		exec(`INSERT INTO session_entry_bodies (body_id, body_digest, ` + names + `)
SELECT (SELECT MAX(body_id) + 1 FROM session_entry_bodies), lower(hex(randomblob(32))), ` + values + ` FROM session_entry_bodies WHERE body_id = (SELECT body_id FROM session_redaction_choices)`)
		exec(`DELETE FROM session_entry_bodies WHERE body_id = (SELECT body_id FROM session_redaction_choices)`)
		if kept := queryInt(t, conn, `SELECT COUNT(*) FROM session_redaction_choices WHERE body_id IS NOT NULL`); (kept == 1) != (changed == "") {
			t.Errorf("with another %q the choice has %d rows it is about", changed, kept)
		}
		if queryInt(t, conn, `SELECT COUNT(*) FROM session_redaction_choices`) != 1 {
			t.Errorf("with another %q the choice is gone", changed)
		}
		exec(`ROLLBACK TO one_column`)
		exec(`RELEASE one_column`)
	}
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
	s.save(t, projectionFirst, s.everyKind(t), nil)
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
	s.save(t, projectionSecond, []store.RedactionChoice{{Kind: store.ChoiceText, Decision: store.DecisionRedact, Text: "handler"}}, nil)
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
	want(store.ReviewChanges{})
	s.activate(t, s.fixture, projectionSecond, 3, 0, choicePerson)
	want(store.ReviewChanges{NewMessages: 4})
	s.activate(t, s.fixture, "projection-third", 1, 0, "other.person@example.test")
	want(store.ReviewChanges{Changed: true})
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

func runDeletedSessionTakesEverything(t *testing.T, s *choiceStore) {
	s.save(t, projectionFirst, s.everyKind(t), nil)
	if _, err := s.AddRedactionSuggestions(t.Context(), []store.SessionSuggestions{{SessionID: s.id, GenerationID: projectionFirst, Suggestions: s.everySuggestion()}}, 6); err != nil {
		t.Fatal(err)
	}
	s.review(t)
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
