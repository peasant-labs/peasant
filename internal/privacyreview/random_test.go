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
	"unicode"
	"unicode/utf16"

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
	regexp "github.com/wasilibs/go-re2"
)

// randomPieces are the parts the messages of TestRandomReviews are made of.
// Some are found by a rule, some by the check, and some overlap.
var randomPieces = []string{
	"Rosa Example", "Project Heron", "ask Rosa Example about Project Heron", "I see", "fix the parser",
	"help@example.org", "write to help@example.org", "Bearer FAKEcanaryNOTaTOKEN", "Bearer help@example.orgXYZ123abcDEF",
	"password: hunter2FAKEcanary99", "AWS_SECRET_ACCESS_KEY=/home/rosa/abcDEF1234567890", "https://rosa:hunter2pw@example.org/x",
	"hunter2FAKEcanary99", "/srv/hunter2pw/x", "curl -u admin:clover https://api.example.org", "clover",
	"she said \"Rosa Example\" & <left>", "C:\\new\\Rosa Example", "C:\\rosa", "C:\\temp\\rosa", "/srv/rosa", "Dr. Müller 🌻", "say \"hi\"\nRosa",
	"a private user", "7", "a", "null", "curl -u admin:abc123 https://api.example.org", "abc123", "9f8abc123d0",
}

// rulesMarks are the marks of the rules in a text that is sent.
var rulesMarks = regexp.MustCompile(`<[A-Z_]+>`)

// alike surrounds a piece with the same long words in messages that say different
// things at their start or their end.
func (w *randomWorld) alike(piece string) string {
	start := []string{"demo.json", "court-case-1442.json", "court-case-7.json"}[w.rng.IntN(3)]
	return start + alikeBefore + piece + alikeAfter + []string{"", " today", " at last"}[w.rng.IntN(3)]
}

const (
	alikeBefore = ": the court lists every field of the case in this order, and then "
	alikeAfter  = " stands between two long lists of fields that are always the same"
)

func (w *randomWorld) pruneBoth(t *testing.T) {
	t.Helper()
	w.note("both sessions are pruned and read again")
	if _, err := w.db.PruneSessions(t.Context(), w.ids()); err != nil {
		t.Fatal(err)
	}
	w.fade(w.ids()...)
	w.harvest(t, reviewedSession)
	w.harvest(t, subagentSession)
	w.look(t)
}

// doneInOne redacts a short text, and prunes both sessions. The person then answers
// what is open, and is done in one of them only.
func (w *randomWorld) doneInOne(t *testing.T, id schema.SessionID) {
	t.Helper()
	w.look(t)
	redacts := store.DecisionRedact
	w.decide(t, privacyreview.Answer{SessionID: string(id), Text: []string{"clover", "rosa", "private", "7"}[w.rng.IntN(4)], Decision: &redacts}, id, nil)
	w.pruneBoth(t)
	for range 20 {
		open := false
		for i, one := range w.ids() {
			items := w.open(t).Sessions[i].Items
			if at := slices.IndexFunc(items, func(item privacyreview.Item) bool { return item.Blocks() && item.Kind != privacyreview.KindForgotten }); at >= 0 {
				open = w.decide(t, privacyreview.Answer{SessionID: string(one), Decision: &redacts}, one, &items[at])
				break
			}
		}
		if !open {
			break
		}
	}
	in := w.rng.IntN(2)
	for _, item := range w.open(t).Sessions[in].Items {
		if item.Kind == privacyreview.KindForgotten {
			w.decide(t, privacyreview.Answer{SessionID: string(w.ids()[in]), Done: true}, w.ids()[in], &item)
		}
	}
}

// leaveInAlike redacts a piece apart from where it stands in such a message.
func (w *randomWorld) leaveInAlike(t *testing.T, id schema.SessionID, piece string) {
	t.Helper()
	w.look(t)
	redacts := store.DecisionRedact
	w.decide(t, privacyreview.Answer{SessionID: string(id), Text: piece, Decision: &redacts}, id, nil)
	for _, item := range w.open(t).Sessions[slices.Index(w.ids(), id)].Items {
		answer := privacyreview.Answer{SessionID: string(id), Decision: &redacts}
		for _, spot := range item.Spots {
			if strings.HasSuffix(alikeBefore, spot.Before[max(0, len(spot.Before)-20):]) && spot.Before != "" {
				answer.LeaveInAt = append(answer.LeaveInAt, spot.ID)
			}
		}
		if len(answer.LeaveInAt) > 0 {
			w.decide(t, answer, id, &item)
			return
		}
	}
}

// randomWords are more texts a person redacts: very short ones, and words of the
// published contract.
var randomWords = []string{"a", "e", "7", "47", "private", "user", "text", "visibilityIntent", "entryType", "command", "true", "Müller", "rosa", "temp", "\\"}

// redaction is something a person redacted: a text wherever it is, or the whole
// text of a message. The text is kept with its escapes undone.
type redaction struct {
	text  string
	whole bool
}

// in reports whether the redacted text is in one that is sent.
func (r redaction) in(text string) bool {
	if r.whole && len(r.text) <= 3 {
		return plain(text) == r.text // it counts only where it is all there is
	}
	return says(text, r.text)
}

// forgettable is the length below which a redacted text is not known any more
// after a prune, as nobody must find it by trying.
const forgettable = 20

// remembered is what the test knows about a redaction.
type remembered struct {
	// faded names the sessions in which a short text is not known any more after a
	// prune. They wait until the person says that they are done.
	faded map[schema.SessionID]bool
	// gone names the sessions that may send the text, as the person was done there.
	gone map[schema.SessionID]bool
}

// leftPlace is a single place that the person left in, with the messages that they
// can have meant, as they read then.
type leftPlace struct {
	privacyreview.Spot
	in []string
}

// saidHere reports whether a text that is sent is one of those messages, apart
// from what is redacted in it. A message that only resembles one is another.
func (p leftPlace) saidHere(sent string) bool {
	parts := strings.Split(withoutEscapes.Replace(sent), "\x00")
	return slices.ContainsFunc(p.in, func(message string) bool {
		rest, ok := strings.CutPrefix(withoutEscapes.Replace(message), parts[0])
		for i, part := range parts[1:] {
			if last := i == len(parts)-2; last {
				ok = ok && strings.HasSuffix(rest, part)
				continue
			}
			var found bool
			_, rest, found = strings.Cut(rest, part)
			ok = ok && found
		}
		return ok && (len(parts) > 1 || rest == "")
	})
}

// isIn reports whether a text is at the place, or around it.
func (p leftPlace) isIn(text string) bool {
	before, said := plain(p.Before), plain(p.Text)
	whole := before + said + plain(p.After)
	for from := 0; ; {
		at := strings.Index(whole[from:], text)
		if text == "" || at < 0 {
			return false
		}
		if at += from; at < len(before)+len(said) && len(before) < at+len(text) {
			return true
		}
		from = at + 1
	}
}

// withoutEscapes takes out what is left of an escape, or looks like one, as in a
// path of Windows. A mark next to it changes how it is read. It takes out quotes
// too, as a mark for a number or for true comes in a pair of them.
var withoutEscapes = strings.NewReplacer(`"`, "", `\`, "", "\t", "", "\r", "", "\n", "", "\b", "", "\f", "")

type randomWorld struct {
	*world
	rng *rand.Rand
	// sessions are the messages of the session and of its subagent session, and
	// removed those that were taken out and can return.
	sessions map[schema.SessionID][]message
	removed  map[schema.SessionID][]message
	// redacted is what the person redacted in the transcript and did not leave in
	// since. It is what the test knows, apart from the store.
	redacted map[redaction]*remembered
	members  map[string]bool
	// leftIn are the texts the person left in and did not redact since.
	leftIn map[string]bool
	// leftUnder are those of them that a pattern in the settings redacts otherwise.
	leftUnder map[string]bool
	// places are the single places where the person left in a redacted text.
	places map[schema.SessionID][]leftPlace
	// earlier holds the places of each item as a page showed them some time ago.
	earlier map[string][]privacyreview.Spot
	// chose is set by any redaction since everything was left in. An answer about a
	// message can also be about how the rules left its text.
	chose bool
	// forgotten is set when a prune can have left a redaction of which the store
	// does not know the text, so a session may wait without one that is known.
	forgotten bool
	// noted counts the messages with a file the agent loaded. Each has a word of
	// its own for the file and for what the person wrote below it.
	noted int
	log   []string
}

// TestRandomReviews lets a person answer at random while the sessions change at
// random. After every step, no text they ever redacted and did not leave in
// since is in what would be sent, what the review shows is what a publish does,
// and every session can be reviewed and published. At some steps, and at the end,
// the person ends every redaction, and then nothing is left of any of them.
// PEASANT_RANDOM_REVIEWS sets how many histories are tried, and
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
				redacted: map[redaction]*remembered{}, members: textMembers(t), leftIn: map[string]bool{}, leftUnder: map[string]bool{},
				places: map[schema.SessionID][]leftPlace{}, earlier: map[string][]privacyreview.Spot{},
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
			if w.rng.IntN(2) == 0 {
				// What the sessions record beside their messages holds such texts too.
				w.details = map[schema.SessionID]details{}
				for _, id := range w.ids() {
					w.details[id] = w.randomDetails()
					w.harvest(t, id)
				}
				w.note("the sessions record %+v", w.details)
			}
			w.look(t)
			for range 1 + w.rng.IntN(24) {
				w.step(t)
				w.check(t)
				if t.Failed() {
					return
				}
			}
			w.undoAll(t)
			w.check(t)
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

// word is a text that the person names.
func (w *randomWorld) word() string {
	if w.rng.IntN(3) == 0 {
		return randomWords[w.rng.IntN(len(randomWords))]
	}
	return w.piece()
}

func (w *randomWorld) randomDetails() details {
	name := func() string { return []string{"clover", "rosa", "null", "private", "parser"}[w.rng.IntN(5)] }
	return details{Path: "/srv/" + name(), Project: name(), Title: "ask " + name() + " about it"}
}

func (w *randomWorld) message() message {
	var parts []string
	for range 1 + w.rng.IntN(3) {
		parts = append(parts, w.piece())
	}
	if w.rng.IntN(4) == 0 {
		parts = []string{w.alike(w.piece())}
	}
	m := message{Role: []schema.Role{schema.RoleUser, schema.RoleAssistant}[w.rng.IntN(2)], Text: strings.Join(parts, []string{" ", ", ", "\n", ""}[w.rng.IntN(4)])}
	// The rules refuse a login in a URL there: their match reaches past the quote.
	if note := w.piece(); m.Role == schema.RoleAssistant && w.rng.IntN(3) == 0 && !strings.HasPrefix(note, "https:") {
		m.Extra = `{"model_id":"claude-fake-1","cost":0.47,"note":` + w.quoted(note) + `}`
		if name := w.piece(); w.rng.IntN(2) == 0 && !strings.HasPrefix(name, "https:") {
			m.Extra = strings.TrimSuffix(m.Extra, "}") + `,"answer":{` + w.quoted(name) + `:3}}`
		}
	}
	if w.rng.IntN(3) == 0 {
		m.Role, m.Tool, m.Call = schema.RoleAssistant, "Bash", fmt.Sprintf("call-%d", w.rng.IntN(1<<30))
		m.Input, m.Output = w.document(), w.piece()
		if w.rng.IntN(2) == 0 {
			m.Output = w.document()
		}
	} else if w.rng.IntN(4) == 0 {
		w.noted++
		m.Role, m.Extra = schema.RoleUser, ""
		m.Text = fmt.Sprintf("<system-reminder>\nContents of /srv/tools/CLAUDE.md (project instructions):\n\n%s, file-%d-\n%s\n</system-reminder>\n%s, below-%d-", w.piece(), w.noted, w.piece(), m.Text, w.noted)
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
	_, after, found := strings.Cut(text, "below-")
	number, _, ends := strings.Cut(after, "-")
	if !found || !ends {
		return ""
	}
	return "below-" + number + "-"
}

// document is a JSON document with two pieces, and sometimes one in a string of
// another.
func (w *randomWorld) document() string {
	document := `{"command":` + w.quoted(w.piece()) + `,"n":47,"ok":true,"note":` + w.quoted(w.piece()) + `}`
	for range w.rng.IntN(3) {
		document = `{"body":` + w.quoted(document) + `}`
	}
	return document
}

// quoted writes a text as a JSON string in one of the ways programs do.
func (w *randomWorld) quoted(text string) string {
	raw, _ := json.Marshal(text)
	if careless := `"` + text + `"`; json.Valid([]byte(careless)) && w.rng.IntN(2) == 0 {
		return careless // C:\rosa is written like this by some programs
	}
	switch w.rng.IntN(4) {
	case 0:
		return strings.ReplaceAll(string(raw), "/", `\/`)
	case 1:
		var out strings.Builder
		for _, unit := range utf16.Encode([]rune(text)) {
			fmt.Fprintf(&out, `\u%04x`, unit)
		}
		return `"` + out.String() + `"`
	case 2:
		var out strings.Builder
		for _, char := range string(raw) {
			if char < 0x80 {
				out.WriteRune(char)
				continue
			}
			for _, unit := range utf16.Encode([]rune{char}) {
				fmt.Fprintf(&out, `\u%04X`, unit)
			}
		}
		return out.String()
	}
	return string(raw)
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
	switch kind := w.rng.IntN(30); {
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
		w.fade(subagentSession)
		if w.rng.IntN(2) == 0 {
			w.note("before that, a message comes in the session")
			w.sessions[reviewedSession] = append(slices.Clone(w.sessions[reviewedSession]), w.message())
			w.harvest(t, reviewedSession)
		}
		w.harvest(t, subagentSession)
		w.look(t)
	case kind == 8:
		w.pruneBoth(t)
	case kind == 29:
		w.doneInOne(t, id)
	case kind == 9:
		pattern := w.word()
		if !strings.ContainsFunc(pattern, unicode.IsLetter) {
			pattern = "a" // the review refuses signs only
		}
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
	case kind == 12:
		w.undoAll(t)
	case kind >= 26 && kind < 29:
		// The message becomes one that is alike, as a place must not move there.
		at := slices.IndexFunc(messages, func(m message) bool { return strings.Contains(m.Text, alikeBefore) })
		if at < 0 {
			messages, at = append(messages, message{Role: schema.RoleUser, Text: w.alike(w.piece())}), len(messages)
		} else {
			_, rest, _ := strings.Cut(messages[at].Text, alikeBefore)
			piece, _, _ := strings.Cut(rest, alikeAfter)
			if w.rng.IntN(3) > 0 {
				w.leaveInAlike(t, id, piece)
			}
			one := messages[at]
			if one.Text = w.alike(piece); w.rng.IntN(3) == 0 {
				one.Call = fmt.Sprintf("call-%d", w.rng.IntN(1<<30))
				messages = append(messages, one) // and the first one stays
			} else {
				messages[at] = one
			}
		}
		w.note("%s: a message alike is at %d: %q", id, at, messages[at].Text)
		w.sessions[id] = messages
		w.harvest(t, id)
	case kind == 23:
		files := []string{"include", "leave-out"}[w.rng.IntN(2)]
		w.note("the settings say %s about the files", files)
		if err := os.WriteFile(w.settings, []byte("push:\n  instructionFiles: "+files+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	case kind > 23:
		w.chooseFiles(t, id)
	case kind < 16:
		w.note("the person looks again")
		w.look(t)
	default:
		w.answer(t)
	}
}

// chooseFiles gives an answer about the files, and checks that leaving them out
// counts in every session, and including them only in this one.
func (w *randomWorld) chooseFiles(t *testing.T, id schema.SessionID) {
	t.Helper()
	decision := []store.Decision{store.DecisionRedact, store.DecisionLeaveIn}[w.rng.IntN(2)]
	if _, err := w.service.Decide(t.Context(), reviewedSession, []privacyreview.Answer{{SessionID: string(id), All: store.ChoiceInstructions, Decision: &decision}}); err != nil {
		t.Fatalf("a choice about files is refused: %v", err)
	}
	w.note("%s: the files: %s", id, decision)
	for _, other := range w.ids() {
		kept := w.files(t, other).Now.Instructions == config.LoadedFileInclude
		if kept && decision == store.DecisionRedact || !kept && decision == store.DecisionLeaveIn && other == id {
			t.Errorf("%s keeps the files: %t, after %s for %s", other, kept, decision, id)
		}
		choices, err := w.db.RedactionChoices(t.Context(), other)
		if err != nil {
			t.Fatal(err)
		}
		own := slices.ContainsFunc(choices.Own, func(c store.RedactionChoice) bool {
			return c.Kind == store.ChoiceInstructions && c.Decision == store.DecisionLeaveIn
		})
		if len(choices.Set(w.db.RedactionKey()).Include) > 0 && !own {
			t.Errorf("%s includes the files, and the person said so only for another session", other)
		}
	}
}

// fade notes what a prune of some sessions does to the short texts.
func (w *randomWorld) fade(pruned ...schema.SessionID) {
	for _, id := range pruned {
		delete(w.places, id)
	}
	for one, known := range w.redacted {
		if len(one.text) >= forgettable {
			continue
		}
		for _, id := range w.ids() {
			holds := w.holds(id, one)
			known.faded[id] = known.faded[id] || !holds || slices.Contains(pruned, id)
		}
	}
	w.forgotten = w.forgotten || w.chose
}

// holds reports whether a session says a text, in the copy that is stored now.
func (w *randomWorld) holds(id schema.SessionID, one redaction) bool {
	return slices.ContainsFunc(w.sessions[id], func(m message) bool {
		return slices.ContainsFunc([]string{m.Text, m.Input, m.Output}, one.in)
	})
}

// answer gives a random answer about a random item, a text or a message.
func (w *randomWorld) answer(t *testing.T) {
	t.Helper()
	review := w.open(t)
	if w.rng.IntN(3) == 0 {
		for _, session := range review.Sessions {
			for _, item := range session.Items {
				w.earlier[item.ID] = item.Spots
			}
		}
	}
	state := review.Sessions[w.rng.IntN(len(review.Sessions))]
	id := schema.SessionID(state.ID)
	leave, redacts := store.DecisionLeaveIn, store.DecisionRedact
	answer := privacyreview.Answer{SessionID: state.ID, Decision: []*store.Decision{&redacts, &redacts, &leave, &leave, nil}[w.rng.IntN(5)]}
	switch kind := w.rng.IntN(10); {
	case kind < 6 && len(state.Items) > 0:
		item := state.Items[w.rng.IntN(len(state.Items))]
		if item.Kind == privacyreview.KindForgotten && w.rng.IntN(2) == 0 {
			answer.Done, answer.Decision = true, nil
		}
		if answer.Decision == &redacts && w.rng.IntN(2) == 0 {
			if earlier := w.earlier[item.ID]; len(earlier) > 0 && w.rng.IntN(2) == 0 {
				item.Spots = earlier // the page was not loaded again since
			}
			for _, spot := range item.Spots {
				if w.rng.IntN(3) == 0 {
					answer.LeaveInAt = append(answer.LeaveInAt, spot.ID)
				}
			}
		}
		w.decide(t, answer, id, &item)
	case kind < 8:
		answer.Text = w.word()
		w.decide(t, answer, id, nil)
	default:
		turn := w.rng.IntN(len(w.reviewedTexts(t, id)))
		answer.Turn = &turn
		w.decide(t, answer, id, nil)
	}
}

// decide gives an answer and notes what it means. It reports whether the text it
// names was found.
func (w *randomWorld) decide(t *testing.T, answer privacyreview.Answer, id schema.SessionID, item *privacyreview.Item) bool {
	t.Helper()
	var about []redaction
	if item != nil && item.Group == privacyreview.GroupInstructions {
		w.chooseFiles(t, id)
		return true
	}
	missing := item != nil && item.Kind == privacyreview.KindMissing
	forgotten := item != nil && item.Kind == privacyreview.KindForgotten
	turn := -1
	switch {
	case missing || forgotten:
		answer.ItemID = item.ID
	case item != nil:
		answer.ItemID, about = item.ID, w.redactions(t, id, *item)
	case answer.Turn != nil:
		// The review can be of an earlier copy, so its text is taken from there.
		turn = *answer.Turn
		about = w.reviewedTexts(t, id)[turn]
	default:
		about = []redaction{{text: plain(answer.Text)}}
	}
	_, err := w.service.Decide(t.Context(), reviewedSession, []privacyreview.Answer{answer})
	decided := "taken back"
	if answer.Decision != nil {
		decided = string(*answer.Decision)
	} else if answer.Done {
		decided = "done"
	}
	var stays []privacyreview.Spot
	if item != nil {
		for _, spot := range item.Spots {
			if slices.Contains(answer.LeaveInAt, spot.ID) {
				stays = append(stays, spot)
			}
		}
	}
	w.note("%s: item %.6s, text %q, turn %d, about %+v: %s apart from %d places, %v", id, answer.ItemID, answer.Text, turn, about, decided, len(stays), err)
	switch {
	case forgotten && !answer.Done:
		if !errors.Is(err, privacyreview.ErrForgotten) {
			t.Fatalf("a forgotten redaction is answered with %s: %v", decided, err)
		}
		return false
	case forgotten && (errors.Is(err, privacyreview.ErrNotDone) || errors.Is(err, push.ErrNotAsReviewed)):
		return false
	case errors.Is(err, privacyreview.ErrNoLetter) && !strings.ContainsFunc(answer.Text, unicode.IsLetter):
		return false
	case errors.Is(err, privacyreview.ErrTextNotFound) && answer.Text != "":
		return false
	case errors.Is(err, privacyreview.ErrRedactionStays) && answer.Decision == nil:
		return true
	case errors.Is(err, privacyreview.ErrNoItem) && len(stays) > 0:
		now := w.open(t).Sessions[slices.Index(w.ids(), id)].Items
		for _, one := range now {
			if one.ID == item.ID && !slices.ContainsFunc(stays, func(old privacyreview.Spot) bool {
				return !slices.ContainsFunc(one.Spots, func(spot privacyreview.Spot) bool { return spot.ID == old.ID })
			}) {
				t.Fatal("places that the review has are refused")
			}
		}
		return false
	case err != nil:
		t.Fatalf("an answer is refused: %v", err)
	}
	if forgotten {
		for _, known := range w.redacted {
			known.gone[id] = known.gone[id] || known.faded[id]
		}
	}
	if answer.Decision == nil {
		for _, one := range about {
			// Another answer can have left the same text in under a pattern of the
			// settings. Taking back an answer about the message leaves that one.
			if !one.whole || !w.leftUnder[one.text] {
				delete(w.leftIn, one.text)
				delete(w.leftUnder, one.text)
			}
		}
		return true
	}
	w.chose = w.chose || *answer.Decision == store.DecisionRedact
	if missing {
		for one := range w.redacted {
			if *answer.Decision == store.DecisionLeaveIn && !w.stands(t, one) && !w.known(t, one) {
				delete(w.redacted, one) // it was the one that is missing
				w.forgetPlaces(one)
			}
		}
		return true
	}
	for _, one := range about {
		if *answer.Decision == store.DecisionRedact && !one.whole {
			w.places[id] = slices.DeleteFunc(slices.Clone(w.places[id]), func(spot leftPlace) bool { return spot.isIn(one.text) })
		}
		if *answer.Decision == store.DecisionLeaveIn || len(stays) == 0 {
			w.forgetPlaces(one)
		}
		if !one.whole || *answer.Decision == store.DecisionRedact {
			w.leftUnder[one.text] = *answer.Decision == store.DecisionLeaveIn && w.byPattern(t, one.text)
		}
		w.leftIn[one.text] = *answer.Decision == store.DecisionLeaveIn && (item == nil || item.Rule != redactchoice.InsideWord)
		if *answer.Decision == store.DecisionRedact {
			w.redacted[one] = &remembered{faded: map[schema.SessionID]bool{}, gone: map[schema.SessionID]bool{}}
			continue
		}
		delete(w.redacted, redaction{text: one.text})
		delete(w.redacted, redaction{text: one.text, whole: true})
		if word := below(one.text); one.whole && word != "" {
			// The same message, with the files or without them.
			maps.DeleteFunc(w.redacted, func(r redaction, _ *remembered) bool { return r.whole && below(r.text) == word })
		}
	}
	for _, spot := range stays {
		place := leftPlace{Spot: spot}
		forms := w.withAndWithoutFiles(t, id)
		for _, texts := range forms {
			if slices.ContainsFunc(texts, func(text string) bool {
				return strings.Contains(text, plain(spot.Before)+plain(spot.Text)+plain(spot.After))
			}) {
				place.in = append(place.in, texts...)
			}
		}
		w.places[id] = append(w.places[id], place)
	}
	return true
}

// forgetPlaces forgets the single places of a text in the whole transcript, as the
// person redacted all of them or left the text in.
func (w *randomWorld) forgetPlaces(one redaction) {
	for id, places := range w.places {
		w.places[id] = slices.DeleteFunc(slices.Clone(places), func(spot leftPlace) bool { return !one.whole && plain(spot.Text) == one.text })
	}
}

// withoutPlaces returns a text that is sent without the single places where the
// person left in part, by itself or inside another text. It knows them by the
// words around them.
func (w *randomWorld) withoutPlaces(id schema.SessionID, text, part string) string {
	for _, spot := range w.places[id] {
		if !says(spot.Text, part) || !spot.saidHere(rulesMarks.ReplaceAllString(strings.ReplaceAll(plain(text), "¤", "\x00"), "\x00")) {
			continue
		}
		text = strings.ReplaceAll(plain(text), "¤", "\x00") // one byte, so that no cut splits it
		said, before, after := plain(spot.Text), plain(spot.Before), plain(spot.After)
		for from := 0; ; {
			at := strings.Index(text[from:], said)
			if at < 0 {
				break
			}
			at += from
			from = at + 1
			end := at + len(said)
			left, right := text[max(0, at-6):at], text[end:min(len(text), end+6)]
			before := before[max(0, len(before)-len(left)):]
			if below(text) != "" {
				// What the person wrote starts on a line of its own, after the file or
				// after the line in its place.
				left, before = left[strings.LastIndex(left, "\n")+1:], before[strings.LastIndex(before, "\n")+1:]
			}
			same := func(sent, recorded string) bool { return sent == recorded || strings.ContainsAny(sent, "[]<>\x00") }
			if same(left, before) && same(right, after[:min(len(after), len(right))]) {
				text = text[:at] + "\x00" + text[end:]
			}
		}
	}
	return text
}

// stands reports whether a text is in one of the sessions, in the copy that is
// reviewed or in the last one.
func (w *randomWorld) stands(t *testing.T, one redaction) bool {
	t.Helper()
	for _, id := range w.ids() {
		for _, turn := range w.reviewedTexts(t, id) {
			if slices.ContainsFunc(turn, func(text redaction) bool { return one.in(text.text) }) {
				return true
			}
		}
		if w.holds(id, one) {
			return true
		}
	}
	return false
}

// known reports whether the store still has a redaction of a text.
func (w *randomWorld) known(t *testing.T, one redaction) bool {
	t.Helper()
	name := w.db.RedactionKey().Name(one.text)
	for _, id := range w.ids() {
		choices, err := w.db.RedactionChoices(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(choices.Own, func(c store.RedactionChoice) bool {
			return c.Decision == store.DecisionRedact && c.Text.Name == name && c.Text.Whole == one.whole
		}) {
			return true
		}
	}
	return false
}

// undoAll lets the person leave in everything they redacted, as the review shows
// it now. Nothing of any redaction may be left after that.
func (w *randomWorld) undoAll(t *testing.T) {
	t.Helper()
	w.note("everything is left in")
	if w.open(t).Missing() {
		w.look(t) // a review ends only for the session as it is now
	}
	leave := store.DecisionLeaveIn
	for one := range maps.Clone(w.redacted) {
		if one.whole && below(one.text) != "" {
			// With the files or without them, its text can be another now. When the
			// message is gone there is nothing to leave in, and it is an item again
			// when it returns.
			w.leaveMessageIn(t, below(one.text))
			continue
		}
		if !w.decide(t, privacyreview.Answer{Text: one.text, Decision: &leave}, reviewedSession, nil) &&
			!w.decide(t, privacyreview.Answer{Text: one.text, Decision: &leave, SessionID: subagentSession}, subagentSession, nil) &&
			w.redacted[one] != nil && len(w.redacted[one].faded)+len(w.redacted[one].gone) == 0 {
			t.Errorf("the redaction of %q cannot be ended", one.text)
		}
	}
	// An answer about an item can also be about how the rules left its text, and
	// leaving one thing in can show another one that is redacted.
	tried := map[string]bool{}
	for again := true; again; {
		again = false
		for i, id := range w.ids() {
			for _, item := range w.open(t).Sessions[i].Items {
				if item.Group == privacyreview.GroupInstructions {
					continue
				}
				if item.Kind == privacyreview.KindForgotten {
					continue // it is the last thing to answer
				}
				if item.Blocks() || item.Decision != nil && *item.Decision == store.DecisionRedact && !w.byPattern(t, item.Text) {
					if tried[item.ID] && len(w.config(t).Redaction.CustomPatterns) > 0 {
						continue // a pattern in the settings hides a passage it is in
					}
					if tried[item.ID] {
						t.Fatalf("%s: %s %q (%s) stays redacted after it was left in, places %+v", id, item.Group, item.Text, item.Rule, item.Places)
					}
					w.decide(t, privacyreview.Answer{SessionID: string(id), Decision: &leave}, id, &item)
					again, tried[item.ID] = true, true
					break // the items can be others now
				}
			}
		}
	}
	for _, id := range w.ids() {
		for _, item := range w.open(t).Sessions[slices.Index(w.ids(), id)].Items {
			if item.Kind == privacyreview.KindForgotten {
				w.decide(t, privacyreview.Answer{SessionID: string(id), Done: true}, id, &item)
			}
		}
	}
	clear(w.redacted)
	clear(w.places)
	w.chose, w.forgotten = false, false
	key, review := w.db.RedactionKey(), w.open(t)
	for i, id := range w.ids() {
		if slices.ContainsFunc(review.Sessions[i].Items, func(item privacyreview.Item) bool {
			return item.Kind == privacyreview.KindMissing || item.Kind == privacyreview.KindForgotten
		}) {
			t.Errorf("%s still misses something after everything was left in", id)
		}
		choices, err := w.db.RedactionChoices(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		var texts []string
		for _, turn := range w.reviewedTexts(t, id) {
			for _, text := range turn {
				texts = append(texts, text.text)
			}
		}
		for _, choice := range slices.Concat(choices.Own, choices.Elsewhere) {
			if choice.Text.IsForgotten() {
				// The session waits as soon as it says anything new, until the person
				// answers in it.
				w.forgotten = w.forgotten || len(choice.Seen) > 0
				continue
			}
			// What the rules had left of a text can be gone with the choices.
			if choice.Decision == store.DecisionRedact && (len(choice.Seen) > 0 || key.First(choice.Text, texts) != "") {
				t.Errorf("%s still has a redaction after everything was left in: %+v", id, choice)
			}
		}
	}
}

// leaveMessageIn leaves the message with a word in, as it is shown now.
func (w *randomWorld) leaveMessageIn(t *testing.T, word string) {
	t.Helper()
	leave := store.DecisionLeaveIn
	for _, id := range w.ids() {
		for turn, texts := range w.reviewedTexts(t, id) {
			if slices.ContainsFunc(texts, func(text redaction) bool { return below(text.text) == word }) {
				w.decide(t, privacyreview.Answer{SessionID: string(id), Turn: &turn, Decision: &leave}, id, nil)
			}
		}
	}
}

// byPattern reports whether a pattern in the settings redacts a text, which wins
// over leaving it in.
func (w *randomWorld) byPattern(t *testing.T, text string) bool {
	t.Helper()
	return slices.ContainsFunc(w.rules(t).Detect(text), func(match redact.Match) bool { return redactchoice.OwnPattern(match.Rule) })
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
			if item.Kind != string(store.SuggestTurn) && says(text, item.Text) {
				return []redaction{{text: plain(item.Text)}}
			}
			if slices.ContainsFunc(item.Places, in) {
				messages = append(messages, redaction{text: plain(text), whole: true})
			}
		}
	}
	if len(messages) == 0 {
		return []redaction{{text: plain(item.Text)}} // it is in the title only
	}
	return messages
}

// withAndWithoutFiles returns each text of the reviewed copy as it reads with the
// loaded files and without them, because it is one message.
func (w *randomWorld) withAndWithoutFiles(t *testing.T, id schema.SessionID) (forms [][]string) {
	t.Helper()
	for _, choice := range []config.LoadedFileChoice{config.LoadedFileInclude, config.LoadedFileLeaveOut} {
		files := push.LoadedFilePolicy{Now: push.FileChoices{Instructions: choice, Memory: choice}}
		reviewed, err := push.LoadReviewedCopyWithFiles(t.Context(), w.db, string(id), false, files)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, entry := range reviewed.Input.Entries {
			for _, text := range redactchoice.TextsOf(entry) {
				if n == len(forms) {
					forms = append(forms, nil)
				}
				forms[n] = append(forms[n], plain(text))
				n++
			}
		}
	}
	return forms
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
			turns[turn] = append(turns[turn], redaction{text: plain(text), whole: true})
		}
	}
	return turns
}

// leavesIn reports whether the person left in a text, by itself or in a passage.
func (w *randomWorld) leavesIn(text string) bool {
	for left, still := range w.leftIn {
		if still && says(left, text) {
			return true
		}
	}
	return false
}

// secret returns a password that a rule recognised in one of the sessions, in the
// copy it has now or in the reviewed one, and that is in one of the texts that are
// sent. What the person left in may be sent, by itself or inside a passage.
func (w *randomWorld) secret(t *testing.T, session schema.SessionID, texts []string) string {
	t.Helper()
	var said []string
	for _, id := range w.ids() {
		for _, m := range w.sessions[id] {
			said = append(said, m.Text, m.Input, m.Output)
		}
		reviewed, err := push.LoadReviewedCopy(t.Context(), w.db, string(id), false)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range reviewed.Input.Entries {
			said = append(said, redactchoice.TextsOf(entry)...)
		}
	}
	rules, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range said {
		for _, match := range rules.Detect(one) {
			if match.Category != redact.CategorySecrets || w.leftIn[plain(redactchoice.Matched(match.MatchedText))] {
				continue
			}
			for _, value := range redactchoice.SecretValues(match.Rule, match.MatchedText) {
				if !redactchoice.IsNoWord(value) || w.leavesIn(value) {
					continue
				}
				if at := slices.IndexFunc(texts, func(text string) bool {
					text = w.withoutPlaces(session, text, value)
					return says(text, value) && (len(value) >= 8 || saysAlone(text, value))
				}); at >= 0 {
					return fmt.Sprintf("%q in %q", value, texts[at])
				}
			}
		}
	}
	return ""
}

// saysAlone reports whether a text holds a part with no letter and no digit beside
// it, as it is or after its escapes are undone.
func saysAlone(text, part string) bool {
	joins := func(char rune) bool { return unicode.IsLetter(char) || unicode.IsDigit(char) }
	for {
		for from := 0; ; {
			at := strings.Index(text[from:], part)
			if at < 0 {
				break
			}
			at += from
			before, after := []rune(text[:at]), []rune(text[at+len(part):])
			if (len(before) == 0 || !joins(before[len(before)-1])) && (len(after) == 0 || !joins(after[0])) {
				return true
			}
			from = at + 1
		}
		next := unescaped(text)
		if next == text {
			return false
		}
		text = next
	}
}

// left returns something the person redacted that is in one of the texts that are
// sent of a session.
func (w *randomWorld) left(id schema.SessionID, texts []string) string {
	for redacted, known := range w.redacted {
		if known.gone[id] {
			continue
		}
		for _, text := range texts {
			if word := below(redacted.text); redacted.whole && word != "" && strings.Contains(text, word) {
				return fmt.Sprintf("%q in %q", word, text)
			}
			if redacted.in(w.withoutPlaces(id, text, redacted.text)) {
				return fmt.Sprintf("%q in %q", redacted.text, text)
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

func (w *randomWorld) check(t *testing.T) {
	t.Helper()
	// What automatic publishing sends now.
	for _, id := range w.ids() {
		files := w.files(t, id)
		input, detail, err := push.LoadPublicationInputWithFiles(t.Context(), w.db, string(id), ingest.SessionReadSelection{}, files)
		if errors.Is(err, store.ErrRedactionMissing) {
			// What was redacted in one session is kept for both when one is pruned.
			if len(w.redacted) == 0 && !w.forgotten {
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
		if left := w.left(id, saidIn(t, w.members, publication)); left != "" {
			t.Errorf("automatic publishing of %s sends %s", id, left)
		}
		w.checkFiles(t, files, saidIn(t, w.members, publication))
		if secret := w.secret(t, id, saidIn(t, w.members, publication)); secret != "" {
			t.Errorf("automatic publishing of %s sends the password %s", id, secret)
		}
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
		if left := w.left(schema.SessionID(state.ID), saidIn(t, w.members, result.Sessions[i])); left != "" {
			t.Errorf("publishing the review of %s sends %s", state.ID, left)
		}
		if secret := w.secret(t, schema.SessionID(state.ID), saidIn(t, w.members, result.Sessions[i])); secret != "" {
			t.Errorf("publishing the review of %s sends the password %s", state.ID, secret)
		}
		w.compare(t, state, result.Sessions[i])
		files := w.files(t, schema.SessionID(state.ID))
		w.checkFiles(t, files, saidIn(t, w.members, result.Sessions[i]))
		reviewed, err := push.LoadReviewedCopyWithFiles(t.Context(), w.db, state.ID, true, files)
		if err != nil {
			t.Fatal(err)
		}
		found, err := privacyreview.LookThrough(push.PublicationSource{Input: reviewed.Input, Redactor: w.rules(t)}, result.Sessions[i])
		if err != nil {
			t.Fatal(err)
		}
		undecided += found.Undecided
	}
	// The review can ask about more: a text that the check knows in one message can
	// stand in another one that it does not know.
	if undecided > review.Undecided() {
		t.Errorf("the review asks about %d possible passwords, and a publish about %d", review.Undecided(), undecided)
		for i, state := range review.Sessions {
			for _, item := range state.Items {
				t.Logf("%s: the review has %s %q (%s) in %+v, open: %t", state.ID, item.Group, item.Text, item.Rule, item.Places, item.Decision == nil)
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
		one := push.Publication{Transcript: []byte("null")}
		one.Request.Entries = append(one.Request.Entries, entry)
		sent[entry.EntryIndex] = saidIn(t, w.members, &one)
	}
	rest := *publication
	rest.Request.Entries, rest.Transcript = nil, []byte("null")
	outside := saidIn(t, w.members, &rest)
	for _, item := range state.Items {
		if len(plain(item.Text)) < 4 || len(item.Places) == 0 {
			continue // one letter is in every text
		}
		var texts []string
		if item.Decision == nil && item.Group != privacyreview.GroupRedacted {
			texts = append(texts, outside...)
		} else if item.Decision != nil {
			// What a rule redacts in a message can read differently in the title, and
			// then the rule does not find it there. What the person left in can be
			// hidden in the message only because of what stands beside it.
			if *item.Decision != store.DecisionRedact || !w.leftIn[plain(item.Text)] {
				texts = append(texts, outside...)
			}
		}
		for _, place := range item.Places {
			texts = append(texts, sent[place.EntryIndex]...)
		}
		at := slices.IndexFunc(texts, func(text string) bool {
			return says(withoutMarks.Replace(w.withoutPlaces(schema.SessionID(state.ID), text, item.Text)), item.Text)
		})
		visible := at >= 0
		shown := item.Decision == nil && item.Group != privacyreview.GroupRedacted || item.Decision != nil && *item.Decision == store.DecisionLeaveIn
		if visible && !shown && item.Group == privacyreview.GroupRedacted && item.Decision == nil {
			// A rule redacts it in one place and not in another one. The review asks
			// about the other one by itself, or about the password in it. The person
			// can have left that in.
			values := redactchoice.SecretValues(item.Rule, item.Text)
			shown = slices.ContainsFunc(values, w.leavesIn) || slices.ContainsFunc(state.Items, func(other privacyreview.Item) bool {
				about := says(other.Text, item.Text) || slices.Contains(values, other.Text)
				return other.Group != privacyreview.GroupRedacted && about && (other.Decision == nil || *other.Decision == store.DecisionLeaveIn)
			})
		}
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
