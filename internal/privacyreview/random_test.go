package privacyreview_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// randomPieces are the parts the messages of TestRandomReviews are made of.
// Some are found by a rule, some by the check, and some overlap.
var randomPieces = []string{
	"Rosa Example", "Project Heron", "ask Rosa Example about Project Heron", "I see", "fix the parser",
	"help@example.org", "write to help@example.org", "Bearer FAKEcanaryNOTaTOKEN", "Bearer help@example.orgXYZ123abcDEF",
	"password: hunter2FAKEcanary99", "AWS_SECRET_ACCESS_KEY=/home/rosa/abcDEF1234567890", "https://rosa:hunter2pw@example.org/x",
	"she said \"Rosa Example\" & <left>", "C:\\new\\Rosa Example",
}

// redaction is something a person redacted: a text wherever it is, or the whole
// text of a message.
type redaction struct {
	text  string
	whole bool
}

type randomWorld struct {
	*world
	rng *rand.Rand
	// sessions are the messages of the session and of its subagent session, and
	// removed those that were taken out and can return.
	sessions map[schema.SessionID][]message
	removed  map[schema.SessionID][]message
	// redacted is what the person redacted in each session and did not leave in
	// since. It is what the test knows, apart from the store.
	redacted map[schema.SessionID]map[redaction]bool
	// noted counts the messages with a file the agent loaded. Each has a word of
	// its own for the file and for what the person wrote below it.
	noted int
	log   []string
}

// TestRandomReviews lets a person answer at random while the sessions change at
// random. After every step, no text they ever redacted and did not leave in
// since is in what would be sent, and what the review shows is what a publish
// does. PEASANT_RANDOM_REVIEWS sets how many histories are tried, and
// PEASANT_RANDOM_SEED the first one.
func TestRandomReviews(t *testing.T) {
	t.Parallel()
	number := func(name string, otherwise int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return otherwise
	}
	first := number("PEASANT_RANDOM_SEED", 1)
	for seed := first; seed < first+number("PEASANT_RANDOM_REVIEWS", 8); seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			w := &randomWorld{
				rng:      rand.New(rand.NewPCG(uint64(seed), 0)),
				sessions: map[schema.SessionID][]message{}, removed: map[schema.SessionID][]message{},
				redacted: map[schema.SessionID]map[redaction]bool{reviewedSession: {}, subagentSession: {}},
			}
			defer func() {
				if t.Failed() {
					t.Logf("the history:\n%s", strings.Join(w.log, "\n"))
				}
			}()
			for _, id := range w.ids() {
				for range 1 + w.rng.IntN(4) {
					w.sessions[id] = append(w.sessions[id], w.message())
				}
			}
			w.world = newWorld(t, w.sessions[reviewedSession])
			w.addSubagent(t, w.sessions[subagentSession])
			w.look(t)
			for range 16 {
				w.step(t)
				w.check(t)
				if t.Failed() {
					return
				}
			}
		})
	}
}

func (w *randomWorld) ids() []schema.SessionID {
	return []schema.SessionID{reviewedSession, subagentSession}
}

func (w *randomWorld) note(format string, args ...any) {
	w.log = append(w.log, fmt.Sprintf(format, args...))
}

func (w *randomWorld) piece() string { return randomPieces[w.rng.IntN(len(randomPieces))] }

func (w *randomWorld) message() message {
	var parts []string
	for range 1 + w.rng.IntN(3) {
		parts = append(parts, w.piece())
	}
	m := message{Role: []schema.Role{schema.RoleUser, schema.RoleAssistant}[w.rng.IntN(2)], Text: strings.Join(parts, []string{" ", ", ", "\n", ""}[w.rng.IntN(4)])}
	if w.rng.IntN(3) == 0 {
		m.Role, m.Tool, m.Call = schema.RoleAssistant, "Bash", fmt.Sprintf("call-%d", w.rng.IntN(1<<30))
		input, _ := json.Marshal(map[string]string{"command": w.piece(), "note": w.piece()})
		m.Input, m.Output = string(input), w.piece()
	} else if w.rng.IntN(4) == 0 {
		w.noted++
		m.Role, m.Text = schema.RoleUser, fmt.Sprintf("<system-reminder>\nContents of /srv/tools/CLAUDE.md (project instructions):\n\n%s, file-%d-\n%s\n</system-reminder>\n%s, below-%d-", w.piece(), w.noted, w.piece(), m.Text, w.noted)
	}
	return m
}

// files is what the settings and the person say about the loaded files of a
// session.
func (w *randomWorld) files(t *testing.T, id schema.SessionID) push.LoadedFilePolicy {
	t.Helper()
	choices, err := w.db.RedactionChoices(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	keep := push.NewLoadedFilePolicy(w.config(t)).Keep(push.SavedFileChoices(choices.Set(w.db.RedactionKey())))
	return push.LoadedFilePolicy{Now: push.FileChoicesFor(keep)}
}

// below returns the word that only the message of a text has, or "".
func below(text string) string {
	at := strings.Index(text, "below-")
	if at < 0 {
		return ""
	}
	return text[at : at+strings.Index(text[at+len("below-"):], "-")+len("below-")+1]
}

func (w *randomWorld) look(t *testing.T) {
	t.Helper()
	if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
		t.Fatal(err)
	}
}

func (w *randomWorld) harvest(t *testing.T, id schema.SessionID) {
	t.Helper()
	w.saveAs(t, id, w.sessions[id])
}

// step does one random thing.
func (w *randomWorld) step(t *testing.T) {
	t.Helper()
	id := w.ids()[w.rng.IntN(2)]
	messages := slices.Clone(w.sessions[id])
	at := 0
	if len(messages) > 0 {
		at = w.rng.IntN(len(messages))
	}
	switch kind := w.rng.IntN(25); {
	case kind < 2:
		w.note("%s: a message comes", id)
		w.sessions[id] = append(messages, w.message())
		w.harvest(t, id)
	case kind == 2:
		w.note("%s: a message is inserted at %d", id, at)
		w.sessions[id] = slices.Insert(messages, at, w.message())
		w.harvest(t, id)
	case kind == 3 && len(messages) > 1:
		w.note("%s: message %d is removed: %q", id, at, messages[at].Text)
		w.removed[id] = append(w.removed[id], messages[at])
		w.sessions[id] = slices.Delete(messages, at, at+1)
		w.harvest(t, id)
	case kind == 4 && len(w.removed[id]) > 0:
		w.note("%s: a removed message returns at %d", id, at)
		w.sessions[id] = slices.Insert(messages, at, w.removed[id][0])
		w.removed[id] = w.removed[id][1:]
		w.harvest(t, id)
	case kind == 5 && len(messages) > 0:
		from := w.piece()
		messages[at].Text = strings.Replace(messages[at].Text, from, w.piece(), 1) + []string{"", "!", " " + w.piece()}[w.rng.IntN(3)]
		if word := below(messages[at].Text); word != "" {
			// It is another message now.
			w.noted++
			messages[at].Text = strings.Replace(messages[at].Text, word, fmt.Sprintf("below-%d-", w.noted), 1)
		}
		w.note("%s: message %d changes to %q", id, at, messages[at].Text)
		w.sessions[id] = messages
		w.harvest(t, id)
	case kind == 6:
		w.note("%s: is swept", id)
		if _, err := w.db.SweepSession(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	case kind == 7:
		w.note("the subagent session is pruned and read again")
		if _, err := w.db.PruneSessions(t.Context(), []ingest.SessionID{subagentSession}); err != nil {
			t.Fatal(err)
		}
		w.harvest(t, subagentSession)
		w.look(t)
	case kind == 8:
		w.note("both sessions are pruned and read again")
		if _, err := w.db.PruneSessions(t.Context(), w.ids()); err != nil {
			t.Fatal(err)
		}
		w.harvest(t, reviewedSession)
		w.harvest(t, subagentSession)
		w.look(t)
	case kind == 9:
		pattern := w.piece()
		w.note("the settings redact %q", pattern)
		if _, err := config.AddExactText(t.Context(), w.settings, pattern, time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	case kind == 10:
		w.note("the settings redact nothing")
		if err := os.WriteFile(w.settings, []byte("# my settings\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	case kind == 11:
		_, session := w.publish(t, publishAutomatic, string(id))
		w.note("%s: is published automatically: %s, %v", id, session.Status, session.Error)
		if session.Status == push.PushStatusError {
			t.Errorf("an automatic publish fails: %v", session.Error)
		}
	case kind == 22:
		files := []string{"include", "leave-out"}[w.rng.IntN(2)]
		w.note("the settings say %s about the files", files)
		if err := os.WriteFile(w.settings, []byte("push:\n  instructionFiles: "+files+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	case kind > 22:
		decision := []store.Decision{store.DecisionRedact, store.DecisionLeaveIn}[w.rng.IntN(2)]
		_, err := w.service.Decide(t.Context(), reviewedSession, []privacyreview.Answer{{SessionID: string(id), All: store.ChoiceInstructions, Decision: &decision}})
		w.note("%s: the files: %s, %v", id, decision, err)
	case kind < 15:
		w.note("the person looks again")
		w.look(t)
	default:
		w.answer(t)
	}
}

// answer gives a random answer about a random item, a text or a message.
func (w *randomWorld) answer(t *testing.T) {
	t.Helper()
	review := w.open(t)
	state := review.Sessions[w.rng.IntN(len(review.Sessions))]
	id := schema.SessionID(state.ID)
	leave, redacts := store.DecisionLeaveIn, store.DecisionRedact
	answer := privacyreview.Answer{SessionID: state.ID, Decision: []*store.Decision{&redacts, &redacts, &leave, &leave, nil}[w.rng.IntN(5)]}
	var about []redaction
	switch kind := w.rng.IntN(10); {
	case kind < 6 && len(state.Items) > 0:
		item := state.Items[w.rng.IntN(len(state.Items))]
		answer.ItemID = item.ID
		if item.Kind != privacyreview.KindMissing && item.Group != privacyreview.GroupInstructions {
			about = w.redactions(t, id, item)
		}
	case kind < 8:
		answer.Text = w.piece()
		about = []redaction{{text: answer.Text}}
	default:
		// The review can be of an earlier copy, so its text is taken from there.
		texts := w.reviewedTexts(t, id)
		turn := w.rng.IntN(len(texts))
		answer.Turn = &turn
		about = texts[turn]
	}
	_, err := w.service.Decide(t.Context(), reviewedSession, []privacyreview.Answer{answer})
	decided := "taken back"
	if answer.Decision != nil {
		decided = string(*answer.Decision)
	}
	turn := -1
	if answer.Turn != nil {
		turn = *answer.Turn
	}
	w.note("%s: item %.6s, text %q, turn %d, about %+v: %s, %v", id, answer.ItemID, answer.Text, turn, about, decided, err)
	if err != nil || answer.Decision == nil {
		return
	}
	for _, one := range about {
		if *answer.Decision == store.DecisionRedact {
			w.redacted[id][one] = true
			continue
		}
		delete(w.redacted[id], redaction{text: one.text})
		delete(w.redacted[id], redaction{text: one.text, whole: true})
		if word := below(one.text); one.whole && word != "" {
			// The same message, with the files or without them.
			maps.DeleteFunc(w.redacted[id], func(r redaction, _ bool) bool { return r.whole && below(r.text) == word })
		}
	}
}

// redactions says what an answer about an item is about: its text, or the
// messages it is in when none of them holds the text as it is shown.
func (w *randomWorld) redactions(t *testing.T, id schema.SessionID, item privacyreview.Item) []redaction {
	t.Helper()
	reviewed, err := push.LoadReviewedCopyWithFiles(t.Context(), w.db, string(id), false, w.files(t, id))
	if err != nil {
		t.Fatal(err)
	}
	var messages []redaction
	for _, entry := range reviewed.Input.Entries {
		in := func(place privacyreview.Place) bool {
			return place.EntryIndex == entry.EntryIndex || entry.ParentIndex != nil && place.EntryIndex == *entry.ParentIndex
		}
		for _, text := range redactchoice.TextsOf(entry) {
			if item.Kind != string(store.SuggestTurn) && redactchoice.Holds(text, item.Text) {
				return []redaction{{text: item.Text}}
			}
			if slices.ContainsFunc(item.Places, in) {
				messages = append(messages, redaction{text: text, whole: true})
			}
		}
	}
	if len(messages) == 0 {
		return []redaction{{text: item.Text}} // it is in the title only
	}
	return messages
}

// reviewedTexts returns the texts of each turn of the reviewed copy.
func (w *randomWorld) reviewedTexts(t *testing.T, id schema.SessionID) [][]redaction {
	t.Helper()
	reviewed, err := push.LoadReviewedCopyWithFiles(t.Context(), w.db, string(id), false, w.files(t, id))
	if err != nil {
		t.Fatal(err)
	}
	turns := make([][]redaction, len(reviewed.Detail.Turns))
	for _, entry := range reviewed.Input.Entries {
		of := entry.EntryIndex
		if entry.ParentIndex != nil {
			of = *entry.ParentIndex
		}
		for _, text := range redactchoice.TextsOf(entry) {
			turn := reviewed.Positions[of].Turn
			turns[turn] = append(turns[turn], redaction{text: text, whole: true})
		}
	}
	return turns
}

// left returns something the person redacted that is in one of the texts.
func (w *randomWorld) left(texts []string) string {
	for _, id := range w.ids() {
		for redacted := range w.redacted[id] {
			for _, text := range texts {
				if word := below(redacted.text); redacted.whole && word != "" && strings.Contains(text, word) {
					return fmt.Sprintf("%q in %q", word, text)
				}
				for _, form := range redactchoice.WrittenForms(redacted.text) {
					if strings.Contains(text, form) {
						return fmt.Sprintf("%q in %q", redacted.text, text)
					}
				}
			}
		}
	}
	return ""
}

func (w *randomWorld) rules(t *testing.T) redact.Redactor {
	t.Helper()
	patterns, err := config.CustomPatternsToUserPatterns(w.config(t).Redaction.CustomPatterns)
	if err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.NewRedactor(redact.Standard, patterns, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	return redactor
}

func stringsIn(t *testing.T, publication *push.Publication) []string {
	t.Helper()
	request, err := json.Marshal(publication.Request)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	var walk func(value any)
	walk = func(value any) {
		switch v := value.(type) {
		case string:
			texts = append(texts, v)
		case []any:
			for _, one := range v {
				walk(one)
			}
		case map[string]any:
			for _, one := range v {
				walk(one)
			}
		}
	}
	for _, raw := range [][]byte{request, publication.Transcript} {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		walk(value)
	}
	return texts
}

func (w *randomWorld) check(t *testing.T) {
	t.Helper()
	// What automatic publishing sends now.
	for _, id := range w.ids() {
		files := w.files(t, id)
		input, detail, err := push.LoadPublicationInputWithFiles(t.Context(), w.db, string(id), ingest.SessionReadSelection{}, files)
		if errors.Is(err, store.ErrRedactionMissing) {
			// What was redacted in one session is kept for both when one is pruned.
			if len(w.redacted[reviewedSession])+len(w.redacted[subagentSession]) == 0 {
				t.Errorf("%s waits, and nothing is redacted in it", id)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		publication, err := push.BuildPublication(t.Context(), push.PublicationSource{Input: input, Detail: detail, Emit: defaults.PublishSchemaVersion, Redactor: w.rules(t)})
		if err != nil {
			t.Fatalf("an automatic publish of %s: %v", id, err)
		}
		if left := w.left(stringsIn(t, publication)); left != "" {
			t.Errorf("automatic publishing of %s sends %s", id, left)
		}
		w.checkFiles(t, files, stringsIn(t, publication))
	}
	// What the review shows and what its publish sends.
	review := w.open(t)
	if review.Changed() || review.Missing() {
		if _, err := w.service.Approve(t.Context(), reviewedSession, "any"); err == nil {
			t.Error("a review that asks for another look is approved")
		}
		return
	}
	result, err := w.service.Result(t.Context(), reviewedSession)
	if err != nil {
		t.Fatalf("the result of a review: %v", err)
	}
	undecided := 0
	for i, state := range review.Sessions {
		if left := w.left(stringsIn(t, result.Sessions[i])); left != "" {
			t.Errorf("publishing the review of %s sends %s", state.ID, left)
		}
		w.compare(t, state, result.Sessions[i])
		w.checkFiles(t, w.files(t, schema.SessionID(state.ID)), stringsIn(t, result.Sessions[i]))
		reviewed, err := push.LoadReviewedCopyWithFiles(t.Context(), w.db, state.ID, true, w.files(t, schema.SessionID(state.ID)))
		if err != nil {
			t.Fatal(err)
		}
		held, err := privacyreview.UndecidedPasswords(push.PublicationSource{Input: reviewed.Input, Redactor: w.rules(t)}, result.Sessions[i])
		if err != nil {
			t.Fatal(err)
		}
		undecided += held
	}
	// The review can ask about more: a text that the check knows in one message can
	// stand in another one that it does not know.
	if undecided > review.Undecided() {
		t.Errorf("the review asks about %d possible passwords, and a publish about %d", review.Undecided(), undecided)
		for i, state := range review.Sessions {
			for _, item := range state.Items {
				if item.Blocks() {
					t.Logf("%s: the review asks about %q (%s) in %+v", state.ID, item.Text, item.Rule, item.Places)
				}
			}
			found, err := privacycheck.Read(state.ID, result.Sessions[i], nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, finding := range found.Findings {
				t.Logf("%s: the check finds %q (%s) in %+v", state.ID, finding.Texts, finding.Rule, finding.Places)
			}
		}
	}
	if _, err := w.service.Approve(t.Context(), reviewedSession, result.Approval); (err == nil) != (review.Undecided() == 0) {
		t.Errorf("with %d undecided possible passwords the approval gives %v", review.Undecided(), err)
	}
}

// checkFiles fails when a text of a left out file is sent.
func (w *randomWorld) checkFiles(t *testing.T, files push.LoadedFilePolicy, texts []string) {
	t.Helper()
	if files.Now.Instructions == config.LoadedFileInclude {
		return
	}
	if at := slices.IndexFunc(texts, func(text string) bool { return strings.Contains(text, "file-") }); at >= 0 {
		t.Errorf("a left out file is sent, in %q", texts[at])
	}
}

// compare holds the state of each item to the text that is sent.
func (w *randomWorld) compare(t *testing.T, state privacyreview.SessionState, publication *push.Publication) {
	t.Helper()
	sent := map[int][]string{}
	for _, entry := range publication.Request.Entries {
		sent[entry.EntryIndex] = redactchoice.TextsOf(schema.SessionEntry(entry))
	}
	rest := *publication
	rest.Request.Entries, rest.Transcript = nil, []byte("null")
	outside := stringsIn(t, &rest)
	for _, item := range state.Items {
		if len(item.Text) < 4 || len(item.Places) == 0 {
			continue // one letter is in every text
		}
		var texts []string
		if item.Group != privacyreview.GroupRedacted || item.Decision != nil {
			// What a rule redacts in a message can read differently in the title, and
			// then the rule does not find it there.
			texts = append(texts, outside...)
		}
		for _, place := range item.Places {
			texts = append(texts, sent[place.EntryIndex]...)
		}
		at := slices.IndexFunc(texts, func(text string) bool { return redactchoice.Holds(text, item.Text) })
		visible := at >= 0
		shown := item.Decision == nil && item.Group != privacyreview.GroupRedacted || item.Decision != nil && *item.Decision == store.DecisionLeaveIn
		if visible != shown {
			decision := "undecided"
			if item.Decision != nil {
				decision = string(*item.Decision)
			}
			where := ""
			if visible {
				where = texts[at]
			}
			t.Errorf("the review of %s shows %s %q (%s) as %s, and it is sent: %t, in %q", state.ID, item.Group, item.Text, item.Rule, decision, visible, where)
		}
	}
}
