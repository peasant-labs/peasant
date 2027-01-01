package privacyreview_test

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/reviews.yaml
var reviewsYAML []byte

//go:embed testdata/reviews.manifest.yaml
var reviewsManifestYAML []byte

type message struct {
	Role   schema.Role `yaml:"role"`
	Text   string      `yaml:"text"`
	Tool   string      `yaml:"tool"`
	Call   string      `yaml:"call"`
	Input  string      `yaml:"input"`
	Output string      `yaml:"output"`
	// Extra is what the agent program recorded beside the text.
	Extra string `yaml:"extra"`
}

type reviewStep struct {
	Decide *struct {
		Item   privacyreview.Group `yaml:"item"`
		Part   string              `yaml:"part"`
		Text   string              `yaml:"text"`
		Turn   *int                `yaml:"turn"`
		All    store.ChoiceKind    `yaml:"all"`
		Choose string              `yaml:"choose"`
		Always bool                `yaml:"always"`
		// Subagent answers about the subagent session.
		Subagent bool `yaml:"subagent"`
		// Missing answers the item about a redaction that is not where it was.
		Missing bool `yaml:"missing"`
		// Forgotten answers the item about short texts that a prune lost, and Done
		// says there that the person has gone through the review.
		Forgotten bool `yaml:"forgotten"`
		Done      bool `yaml:"done"`
		// LeaveInAt are the places of the item, counted from 0, where the text is
		// left in although it is redacted.
		LeaveInAt []int `yaml:"leaveInAt"`
		// Shown takes the item and its places from the last show step.
		Shown bool `yaml:"shown"`
		// Refused says that the answer is refused and changes nothing.
		Refused bool `yaml:"refused"`
	} `yaml:"decide"`
	Suggest *struct {
		Text   string `yaml:"text"`
		Turn   *int   `yaml:"turn"`
		Reason string `yaml:"reason"`
	} `yaml:"suggest"`
	Grow         []message `yaml:"grow"`
	Change       []message `yaml:"change"`
	Setting      string    `yaml:"setting"`
	DropSettings bool      `yaml:"dropSettings"`
	Files        string    `yaml:"files"`
	Prune        bool      `yaml:"prune"`
	// ChangeSubagent replaces the messages of the subagent session.
	ChangeSubagent []message `yaml:"changeSubagent"`
	PruneSubagent  bool      `yaml:"pruneSubagent"`
	PruneBoth      bool      `yaml:"pruneBoth"`
	Publish        bool      `yaml:"publish"`
	Alone          bool      `yaml:"alone"`
	Look           bool      `yaml:"look"`
	Show           bool      `yaml:"show"`
	Result         bool      `yaml:"result"`
}

const takeBack = "take_back"

type approval string

const (
	approveOK        approval = "ok"
	approveLookAgain approval = "look_again"
	approveUndecided approval = "undecided"
	// approveMissing is a redaction whose text is not where it was.
	approveMissing approval = "missing"
)

type reviewCase struct {
	Name     string    `yaml:"name"`
	Messages []message `yaml:"messages"`
	// Subagent are the messages of a subagent session, which is reviewed with the
	// session unless Alone is set.
	Subagent []message    `yaml:"subagent"`
	Alone    bool         `yaml:"alone"`
	Steps    []reviewStep `yaml:"steps"`
	// FirstApproval publishes with the first approval instead of the last one.
	FirstApproval bool `yaml:"firstApproval"`
	Want          struct {
		Open        map[privacyreview.Group]int `yaml:"open"`
		Sent        []string                    `yaml:"sent"`
		NotSent     []string                    `yaml:"notSent"`
		Approve     approval                    `yaml:"approve"`
		NewMessages int                         `yaml:"newMessages"`
		Always      []string                    `yaml:"always"`
		// States is what the review says about a text: redact, leave_in or open.
		States map[string]string `yaml:"states"`
		// Files is what the review says about each kind of loaded file.
		Files map[privacyreview.Group]struct {
			State  string `yaml:"state"`
			Reason string `yaml:"reason"`
		} `yaml:"files"`
		// Waits names the sessions of which automatic publishing sends nothing
		// before the person looked: main and subagent.
		Waits []string `yaml:"waits"`
		// Places are the entries in which the review asks about a text.
		Places map[string][]int `yaml:"places"`
		// RedactedIn are the entries in which the review shows a text as redacted
		// by a rule, or as left in although one finds it.
		RedactedIn map[string][]int `yaml:"redactedIn"`
		// Spots is what the review says about each place of a text: rule or redacted
		// when readers do not see it there, left_in when the person left in that
		// place, and seen.
		Spots map[string][]string `yaml:"spots"`
		// Likely are the places of a text, counted from 0, where it looks like a
		// password.
		Likely map[string][]int `yaml:"likely"`
		// Around holds the end of the words before each place of a text, and the
		// words after it.
		Around map[string][]string `yaml:"around"`
		// Transcript are texts that the published transcript itself shows.
		Transcript []string `yaml:"transcript"`
		// Everywhere lists the items that the review says are redacted in every
		// transcript.
		Everywhere []string `yaml:"everywhere"`
	} `yaml:"want"`
}

func loadReviewCases(t *testing.T) []reviewCase {
	t.Helper()
	var fixture struct {
		Cases []reviewCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(reviewsYAML, &fixture); err != nil {
		t.Fatalf("decode reviews.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(reviewsManifestYAML, "privacy reviews")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(fixture.Cases))
	for i, c := range fixture.Cases {
		names[i] = c.Name
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "privacy reviews"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

const (
	reviewedSession = "7b7b7b7b-0000-4000-8000-000000000001"
	subagentSession = "7b7b7b7b-0000-4000-8000-000000000002"
)

// details are what a session records beside its messages. What is empty is as
// usual.
type details struct {
	Path    string `yaml:"path"`
	Project string `yaml:"project"`
	Model   string `yaml:"model"`
	Title   string `yaml:"title"`
}

// world is a store with one made-up session, and a settings file.
type world struct {
	db       *store.Store
	settings string
	service  *privacyreview.Service
	messages []message
	copies   int
	// subagents are published with the session.
	subagents []string
	parents   map[schema.SessionID]schema.SessionID
	details   map[schema.SessionID]details
	// shown is the review as a page showed it some steps ago.
	shown privacyreview.Review
}

func newWorld(t *testing.T, messages []message) *world {
	t.Helper()
	w := &world{db: storetest.OpenForCopies(t), settings: filepath.Join(t.TempDir(), "config.yaml"), messages: messages}
	if err := os.WriteFile(w.settings, []byte("# my settings\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	w.service, err = privacyreview.New(w.db, privacyreview.Options{
		Rules: func() (privacyreview.Rules, error) {
			patterns, err := config.CustomPatternsToUserPatterns(w.config(t).Redaction.CustomPatterns)
			return privacyreview.Rules{Policy: store.CurrentRedactionPolicy(redact.Standard, patterns, redact.XDGPaths{}), Files: push.NewLoadedFilePolicy(w.config(t))}, err
		},
		Subagents: func(context.Context, string) ([]string, error) { return w.subagents, nil },
		SaveAlways: func(ctx context.Context, text string) error {
			_, err := config.AddExactText(ctx, w.settings, text, time.Now().Add(time.Second))
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.save(t)
	return w
}

func (w *world) config(t *testing.T) *config.Config {
	t.Helper()
	_, _, cfg, err := config.ReadDocumentFile(t.Context(), w.settings)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// save stores the messages as a harvest does.
func (w *world) save(t *testing.T) {
	t.Helper()
	w.saveAs(t, reviewedSession, w.messages)
}

func (w *world) saveAs(t *testing.T, id schema.SessionID, messages []message) {
	t.Helper()
	meta := ingest.NewUnifiedMetadata()
	if parent := w.parents[id]; parent != "" {
		meta.ParentUUID = &parent
	}
	is := w.details[id]
	meta.SessionID, meta.HostSlug, meta.ModelHarness, meta.Model = id, testutil.TestHostSlug, schema.HarnessClaudeCode, cmp.Or(schema.ModelID(is.Model), testutil.TestModel)
	ingested := int64(1740312400000 + w.copies)
	meta.Timestamp = ingest.TimestampInfo{Start: 1740312000000, End: 1740312360000 + int64(w.copies), Ingested: &ingested}
	meta.Project = ingest.ProjectInfo{Hash: testutil.TestProjectHash, Name: cmp.Or(is.Project, "tools"), FilePath: cmp.Or(is.Path, "/srv/tools")}
	meta.Source = ingest.SourceInfo{FilePath: "session.jsonl", Format: ingest.SourceFormatJSONL}
	var entries []schema.SessionEntry
	text := func(value string) *string {
		if value == "" {
			return nil
		}
		value = testutil.FillImages(value)
		return &value
	}
	for _, m := range messages {
		parent := len(entries)
		entries = append(entries, schema.SessionEntry{EntryType: schema.EntryTypeText, Role: m.Role, ContentPreview: text(m.Text), Extra: text(m.Extra)})
		if m.Tool == "" {
			continue
		}
		entries = append(entries,
			schema.SessionEntry{EntryType: schema.EntryTypeToolUse, Role: schema.RoleAssistant, Depth: 1, ParentIndex: &parent, HasToolUse: true, ToolNamesCSV: text(m.Tool), ToolCallID: text(m.Call), ToolInput: text(m.Input)},
			schema.SessionEntry{EntryType: schema.EntryTypeToolResult, Role: schema.RoleUser, Depth: 1, ParentIndex: &parent, ToolCallID: text(m.Call), ToolOutput: text(m.Output)},
		)
	}
	w.copies++
	storetest.SaveSessionCopy(t, w.db, meta, fmt.Sprintf("copy-%d", w.copies), entries)
	if is.Title != "" {
		if err := w.db.SaveMetrics(t.Context(), &ingest.SessionMetrics{SessionID: id, QualityMetrics: schema.QualityMetrics{TitleGenerated: &is.Title}}); err != nil {
			t.Fatal(err)
		}
	}
}

// addSubagent saves a session that the reviewed one started, and has it reviewed
// with it.
func (w *world) addSubagent(t *testing.T, messages []message) {
	t.Helper()
	w.parents, w.subagents = map[schema.SessionID]schema.SessionID{subagentSession: reviewedSession}, []string{subagentSession}
	w.saveAs(t, subagentSession, messages)
}

func (w *world) open(t *testing.T) privacyreview.Review {
	t.Helper()
	review, err := w.service.Open(t.Context(), reviewedSession)
	if err != nil {
		t.Fatal(err)
	}
	return review
}

func itemOf(t *testing.T, review privacyreview.Review, subagent bool, group privacyreview.Group, part string) privacyreview.Item {
	t.Helper()
	var found []privacyreview.Item
	session := 0
	if subagent {
		session = 1
	}
	for _, item := range review.Sessions[session].Items {
		if item.Group == group && strings.Contains(item.Text, part) {
			found = append(found, item)
		}
	}
	if exact := slices.IndexFunc(found, func(item privacyreview.Item) bool { return item.Text == part }); exact >= 0 {
		return found[exact]
	}
	if len(found) != 1 {
		t.Fatalf("%d items of the group %s hold %q, want 1", len(found), group, part)
	}
	return found[0]
}

func (w *world) run(t *testing.T, step reviewStep) (approval string) {
	t.Helper()
	switch {
	case step.Decide != nil:
		d := step.Decide
		answer := privacyreview.Answer{Text: d.Text, Turn: d.Turn, All: d.All, Always: d.Always}
		if d.Item != "" {
			review := w.open(t)
			if d.Shown {
				review = w.shown
			}
			item := itemOf(t, review, d.Subagent, d.Item, d.Part)
			answer.ItemID = item.ID
			for _, n := range d.LeaveInAt {
				answer.LeaveInAt = append(answer.LeaveInAt, item.Spots[n].ID)
			}
		}
		if d.Subagent {
			answer.SessionID = subagentSession
		}
		if d.Missing || d.Forgotten {
			kind := map[bool]string{true: privacyreview.KindMissing, false: privacyreview.KindForgotten}[d.Missing]
			for _, item := range w.open(t).Sessions[map[bool]int{true: 1}[d.Subagent]].Items {
				if item.Kind == kind {
					answer.ItemID = item.ID
				}
			}
			if answer.ItemID == "" {
				t.Fatalf("there is no item of the kind %s", kind)
			}
		}
		if answer.Done = d.Done; !d.Done && d.Choose != takeBack {
			choice := store.Decision(d.Choose)
			answer.Decision = &choice
		}
		if _, err := w.service.Decide(t.Context(), reviewedSession, []privacyreview.Answer{answer}); (err != nil) != d.Refused {
			t.Fatalf("the answer %+v gives %v", d, err)
		}
	case step.Suggest != nil:
		suggestion := privacyreview.AgentSuggestion{Text: step.Suggest.Text, Turn: step.Suggest.Turn, Reason: step.Suggest.Reason}
		if n, err := w.service.FromAgent(t.Context(), reviewedSession, string(schema.HarnessCodex), []privacyreview.AgentSuggestion{suggestion}); err != nil || n != 1 {
			t.Fatalf("%d suggestions were saved: %v", n, err)
		}
	case step.Grow != nil:
		w.messages = append(slices.Clone(w.messages), step.Grow...)
		w.save(t)
		w.sweep(t)
	case step.Change != nil:
		w.messages = step.Change
		w.save(t)
		w.sweep(t)
	case step.Setting != "":
		if _, err := config.AddExactText(t.Context(), w.settings, step.Setting, time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	case step.Files != "":
		if err := os.WriteFile(w.settings, []byte("push:\n  instructionFiles: "+step.Files+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	case step.DropSettings:
		if err := os.WriteFile(w.settings, []byte("# my settings\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	case step.Prune:
		if pruned, err := w.db.PruneSessions(t.Context(), []ingest.SessionID{reviewedSession}); err != nil || pruned.Deleted != 1 {
			t.Fatalf("pruned %+v: %v", pruned, err)
		}
		w.save(t)
	case step.Publish:
		if _, session := w.publish(t, publishAutomatic, reviewedSession); session.Status != push.PushStatusNew {
			t.Fatalf("the publish ends as %s, %v", session.Status, session.Error)
		}
	case step.ChangeSubagent != nil:
		w.saveAs(t, subagentSession, step.ChangeSubagent)
	case step.PruneSubagent:
		if pruned, err := w.db.PruneSessions(t.Context(), []ingest.SessionID{subagentSession}); err != nil || pruned.Deleted != 1 {
			t.Fatalf("pruned %+v: %v", pruned, err)
		}
	case step.PruneBoth:
		if pruned, err := w.db.PruneSessions(t.Context(), []ingest.SessionID{reviewedSession, subagentSession}); err != nil || pruned.Deleted != 2 {
			t.Fatalf("pruned %+v: %v", pruned, err)
		}
		w.save(t)
	case step.Alone:
		w.subagents = nil
	case step.Show:
		w.shown = w.open(t)
	case step.Look:
		if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
			t.Fatal(err)
		}
	case step.Result:
		result, err := w.service.Result(t.Context(), reviewedSession)
		if err != nil {
			t.Fatal(err)
		}
		return result.Approval
	}
	return ""
}

// requireNoPassword fails when the fake password is in a saved choice or in the
// settings.
func (w *world) requireNoPassword(t *testing.T) {
	t.Helper()
	const password = "FAKEcanaryNOTaTOKEN"
	choices, err := w.db.RedactionChoices(t.Context(), reviewedSession)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := os.ReadFile(w.settings)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%+v", choices)+string(settings), password) {
		t.Error("the text of a possible password was saved")
	}
}

var sessionNames = map[schema.SessionID]string{reviewedSession: "main", subagentSession: "subagent"}

func (w *world) sweep(t *testing.T) {
	t.Helper()
	if _, err := w.db.SweepSession(t.Context(), reviewedSession); err != nil {
		t.Fatal(err)
	}
}

// sends returns everything a publish of the reviewed copy would send.
func (w *world) sends(t *testing.T) string {
	t.Helper()
	result, err := w.service.Result(t.Context(), reviewedSession)
	if err != nil {
		t.Fatal(err)
	}
	var sent strings.Builder
	for _, publication := range result.Sessions {
		request, err := json.Marshal(publication.Request)
		if err != nil {
			t.Fatal(err)
		}
		sent.Write(publication.Transcript)
		sent.Write(request)
	}
	return sent.String()
}

// says reports whether a text holds part as it is, or after its escapes are
// undone any number of times. It is made apart from the code under test.
func says(text, part string) bool {
	for {
		if strings.Contains(text, part) || strings.Contains(text, plain(part)) {
			return true
		}
		next := unescaped(text)
		if next == text {
			return false
		}
		text = next
	}
}

// plain undoes every escape of a text.
func plain(text string) string {
	for next := unescaped(text); next != text; next = unescaped(text) {
		text = next
	}
	return text
}

// unescaped undoes the escapes of a JSON string once.
func unescaped(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) {
			if at := strings.IndexByte(`"\/bfnrt`, text[i+1]); at >= 0 {
				out.WriteByte("\"\\/\b\f\n\r\t"[at])
				i++
				continue
			}
			if text[i+1] == 'u' && i+6 <= len(text) {
				if unit, err := strconv.ParseUint(text[i+2:i+6], 16, 32); err == nil {
					char := rune(unit)
					if i += 5; utf16.IsSurrogate(char) && i+7 <= len(text) && text[i+1:i+3] == `\u` {
						if low, err := strconv.ParseUint(text[i+3:i+7], 16, 32); err == nil {
							char, i = utf16.DecodeRune(char, rune(low)), i+6
						}
					}
					out.WriteRune(char)
					continue
				}
			}
		}
		out.WriteByte(text[i])
	}
	return out.String()
}

func TestReview(t *testing.T) {
	t.Parallel()
	for _, tc := range loadReviewCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, tc.Messages)
			if tc.Subagent != nil {
				w.addSubagent(t, tc.Subagent)
			}
			if tc.Alone {
				w.subagents = nil
			}
			if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
				t.Fatal(err)
			}
			given := ""
			for _, step := range tc.Steps {
				if approval := w.run(t, step); approval != "" && (given == "" || !tc.FirstApproval) {
					given = approval
				}
			}
			review := w.open(t)
			open := map[privacyreview.Group]int{}
			for _, item := range review.Sessions[0].Items {
				if item.Decision == nil && item.Group != privacyreview.GroupRedacted {
					open[item.Group]++
				}
			}
			if !maps.Equal(open, tc.Want.Open) {
				t.Errorf("open items are %v, want %v", open, tc.Want.Open)
			}
			if got := review.NewMessages(); got != tc.Want.NewMessages {
				t.Errorf("%d new messages, want %d", got, tc.Want.NewMessages)
			}
			outputs, err := w.service.Approve(t.Context(), reviewedSession, given)
			got := map[bool]approval{true: approveOK, false: approval(fmt.Sprint(err))}[err == nil && len(outputs) == 1+len(w.subagents) && len(outputs[reviewedSession]) == 64]
			switch {
			case errors.Is(err, push.ErrNotAsReviewed):
				got = approveLookAgain
			case errors.Is(err, privacyreview.ErrUndecided):
				got = approveUndecided
			case errors.Is(err, store.ErrRedactionMissing):
				got = approveMissing
			}
			for group, want := range tc.Want.Files {
				at := slices.IndexFunc(review.Sessions[0].Items, func(item privacyreview.Item) bool { return item.Group == group })
				if at < 0 {
					t.Fatalf("the review has no item about %s files", group)
				}
				state, item := "open", review.Sessions[0].Items[at]
				if item.Decision != nil {
					state = string(*item.Decision)
				}
				if state != want.State || item.Reason != want.Reason {
					t.Errorf("the review says %s (%q) about %s files, want %s (%q)", state, item.Reason, group, want.State, want.Reason)
				}
			}
			for text, want := range tc.Want.States {
				got := "missing"
				for _, item := range review.Sessions[0].Items {
					if !strings.Contains(item.Text, text) {
						continue
					}
					if got = "open"; item.Decision != nil {
						got = string(*item.Decision)
					}
				}
				if got != want {
					t.Errorf("the review says %s about %q, want %s", got, text, want)
				}
			}
			var waits []string
			for _, id := range slices.Sorted(maps.Keys(sessionNames)) {
				if id == subagentSession && tc.Subagent == nil {
					continue
				}
				if _, _, err := push.LoadPublicationInput(t.Context(), w.db, string(id)); errors.Is(err, store.ErrRedactionMissing) {
					waits = append(waits, sessionNames[id])
				}
			}
			if (tc.Want.Approve != approveMissing || tc.Want.Waits != nil) && !slices.Equal(waits, tc.Want.Waits) {
				t.Errorf("the sessions %q wait, want %q", waits, tc.Want.Waits)
			}
			for text, want := range tc.Want.RedactedIn {
				var got []int
				for _, item := range review.Sessions[0].Items {
					if item.Text == text && item.Group == privacyreview.GroupRedacted {
						for _, place := range item.Places {
							got = append(got, place.EntryIndex)
						}
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the review shows %q as redacted in the entries %v, want %v", text, got, want)
				}
			}
			for text, want := range tc.Want.Around {
				for _, item := range review.Sessions[0].Items {
					for i, spot := range item.Spots {
						if around := spot.Before + "|" + spot.After; item.Text == text && (i >= len(want) || !strings.HasSuffix(around, want[i])) {
							t.Errorf("around place %d of %q is %q, want %q", i, text, around, want)
						}
					}
				}
			}
			for text, want := range tc.Want.Spots {
				var got []string
				for _, item := range review.Sessions[0].Items {
					if item.Text != text || got != nil {
						continue
					}
					for _, spot := range item.Spots {
						state := "seen"
						switch {
						case spot.LeftIn && !spot.Redacted:
							state = "left_in"
						case spot.Redacted && spot.ByRule:
							state = "rule"
						case spot.Redacted:
							state = "redacted"
						}
						got = append(got, state)
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the places of %q are %q, want %q", text, got, want)
				}
			}
			for text, want := range tc.Want.Likely {
				var got []int
				for _, item := range review.Sessions[0].Items {
					for i, spot := range item.Spots {
						if item.Text == text && spot.Likely {
							got = append(got, i)
						}
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("%q looks like a password in the places %v, want %v", text, got, want)
				}
			}
			for text, want := range tc.Want.Places {
				var got []int
				for _, item := range review.Sessions[0].Items {
					if item.Text == text && item.Decision == nil && item.Group != privacyreview.GroupRedacted {
						for _, place := range item.Places {
							got = append(got, place.EntryIndex)
						}
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the review asks about %q in the entries %v, want %v", text, got, want)
				}
			}
			w.requireNoPassword(t)
			var everywhere []string
			for _, item := range review.Sessions[0].Items {
				if item.Always {
					everywhere = append(everywhere, item.Text)
				}
			}
			if !slices.Equal(everywhere, tc.Want.Everywhere) {
				t.Errorf("the review says %q are redacted in every transcript, want %q", everywhere, tc.Want.Everywhere)
			}
			if got != tc.Want.Approve {
				t.Errorf("a publish is %s, want %s", got, tc.Want.Approve)
			}
			var always []string
			for _, pattern := range w.config(t).Redaction.CustomPatterns {
				text, ok := pattern.ExactText()
				if !ok {
					t.Errorf("the settings hold a pattern that is no exact text: %+v", pattern)
				}
				always = append(always, text)
			}
			if !slices.Equal(always, tc.Want.Always) {
				t.Errorf("the settings redact %q in every transcript, want %q", always, tc.Want.Always)
			}
			if len(tc.Want.Transcript) > 0 {
				result, err := w.service.Result(t.Context(), reviewedSession)
				if err != nil {
					t.Fatal(err)
				}
				for _, text := range tc.Want.Transcript {
					if !says(string(result.Sessions[0].Transcript), text) {
						t.Errorf("%q is not in the published transcript", text)
					}
				}
			}
			if len(tc.Want.Sent)+len(tc.Want.NotSent) == 0 {
				return
			}
			sent := w.sends(t)
			for _, text := range tc.Want.Sent {
				if !strings.Contains(sent, testutil.FillImages(text)) {
					t.Errorf("%q is not in what would be sent", text)
				}
			}
			for _, text := range tc.Want.NotSent {
				if says(sent, testutil.FillImages(text)) {
					t.Errorf("%q is in what would be sent", text)
				}
			}
		})
	}
}
