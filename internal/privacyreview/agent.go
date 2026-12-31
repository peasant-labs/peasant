package privacyreview

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// PasswordMark stands for a possible password in the text an agent gets.
const PasswordMark = "[possible password]"

// Reading is a session as an agent reads it to suggest what to redact. It is
// what would be published now, with every possible password and every image
// replaced by a mark.
type Reading struct {
	Sessions []ReadingSession `json:"sessions"`
}

// ReadingSession is one session or subagent session.
type ReadingSession struct {
	SessionID string         `json:"sessionId"`
	Title     string         `json:"title,omitempty"`
	Turns     []ReadingTurn  `json:"turns"`
	Images    []ReadingImage `json:"images"`
}

// ReadingTurn is one turn. Turn is its number, which a suggestion names.
type ReadingTurn struct {
	Turn  int           `json:"turn"`
	Role  schema.Role   `json:"role"`
	Text  string        `json:"text,omitempty"`
	Tools []ReadingTool `json:"tools,omitempty"`
}

// ReadingTool is one tool call of a turn.
type ReadingTool struct {
	Name   string `json:"name"`
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
}

// ReadingImage is an image that would be published. ID is what a suggestion
// names, and the text holds the same ID where the image is.
type ReadingImage struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Bytes int    `json:"bytes"`
	Turns []int  `json:"turns"`
}

// ForAgent returns the session for the person's agent to read, and notes that
// it is reading. It starts a review when there is none, and a new one when the
// session has changed. It refuses while something the person redacted has
// changed: only they can answer that, and a new review is theirs to start.
func (s *Service) ForAgent(ctx context.Context, id, agent string) (Reading, error) {
	members, err := s.members(ctx, id)
	if err != nil {
		return Reading{}, err
	}
	for _, member := range members {
		lost, err := s.db.HasLostChoices(ctx, member)
		if err != nil {
			return Reading{}, err
		}
		if lost {
			return Reading{}, store.ErrChoiceWithoutEntry
		}
	}
	review, err := s.Open(ctx, id)
	if errors.Is(err, store.ErrNoReview) || err == nil && review.Changed() {
		review, err = s.Start(ctx, id)
	}
	if err != nil {
		return Reading{}, err
	}
	rules, _, err := s.rules()
	if err != nil {
		return Reading{}, err
	}
	// What is a possible password in one session is taken out of all of them,
	// and so is one the person decided about: another session can still hold it.
	var passwords []string
	publications := make([]*push.Publication, len(review.Sessions))
	titles := make([]string, len(review.Sessions))
	for i, state := range review.Sessions {
		if publications[i], _, err = s.build(ctx, state.ID, rules); err != nil {
			return Reading{}, err
		}
		check, err := privacycheck.Read(state.ID, publications[i], s.opts.OwnerEmails)
		if err != nil {
			return Reading{}, err
		}
		titles[i] = check.Title
		for _, item := range state.Items {
			if item.Group.Blocks() {
				passwords = append(passwords, item.texts...)
			}
		}
	}
	mask := newPasswordMask(passwords)
	reading := Reading{Sessions: []ReadingSession{}}
	for i, state := range review.Sessions {
		session, err := readingOf(state, publications[i], titles[i], mask)
		if err != nil {
			return Reading{}, err
		}
		reading.Sessions = append(reading.Sessions, session)
	}
	if err := s.SetAgent(ctx, id, store.AgentReading, agent); err != nil {
		return Reading{}, err
	}
	return reading, nil
}

func readingOf(state SessionState, publication *push.Publication, title string, mask *passwordMask) (ReadingSession, error) {
	var content schema.TranscriptContent
	if err := json.Unmarshal(publication.Transcript, &content); err != nil {
		return ReadingSession{}, err
	}
	if content.SessionDetail == nil {
		return ReadingSession{}, errors.New("the transcript of this session cannot be read by an agent")
	}
	session := ReadingSession{SessionID: state.ID, Title: mask.text(title), Turns: []ReadingTurn{}, Images: []ReadingImage{}}
	for i, turn := range content.SessionDetail.Turns {
		read := ReadingTurn{Turn: i, Role: turn.Role, Text: mask.text(turn.Content)}
		for _, call := range turn.ToolCalls {
			read.Tools = append(read.Tools, ReadingTool{Name: mask.text(call.Name), Input: mask.tool(call.Arguments, call.Arguments, call.Result), Output: mask.tool(call.Result, call.Arguments, call.Result)})
		}
		session.Turns = append(session.Turns, read)
	}
	for _, item := range state.Items {
		if item.Image == nil || item.Group != GroupImages || item.Decision != nil && *item.Decision == store.DecisionRedact {
			continue
		}
		image := ReadingImage{ID: item.Image.ID.String(), Type: item.Image.MediaType, Bytes: item.Image.Bytes, Turns: []int{}}
		for _, place := range item.Places {
			if place.Position != nil {
				image.Turns = append(image.Turns, place.Position.Turn)
			}
		}
		session.Images = append(session.Images, image)
	}
	return session, nil
}

// passwordMask takes possible passwords out of a text. A person may have left
// one in, and the agent still does not get it.
type passwordMask struct{ texts []string }

func newPasswordMask(passwords []string) *passwordMask {
	mask := &passwordMask{texts: slices.Compact(slices.Sorted(slices.Values(passwords)))}
	// The longest first, so a value that holds another one goes whole.
	slices.SortStableFunc(mask.texts, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return mask
}

func (m *passwordMask) text(text string) string {
	return m.tool(text, "", "")
}

// tool masks the input or the output of a tool call. A call that shows a
// password file is masked whole, because its lines are not known one by one.
func (m *passwordMask) tool(text, input, output string) string {
	text = sessionreview.ReplaceImages(text, func(image sessionreview.EncodedImage) (string, bool) {
		return "[image " + redactchoice.ImageID(image.Digest).String() + "]", true
	})
	for _, value := range m.texts {
		text = redactchoice.MaskWith(text, []string{value}, PasswordMark)
	}
	if text == "" {
		return ""
	}
	// What is left is read once more on its own, as the check reads it.
	reviewer := sessionreview.NewReviewer(sessionreview.Options{})
	if input != "" || output != "" {
		names := "tool"
		call := "call"
		entry := func(index int, kind schema.EntryType, in, out string) schema.SessionEntry {
			e := schema.SessionEntry{EntryIndex: index, EntryType: kind, ToolCallID: &call, ToolNamesCSV: &names}
			if in != "" {
				e.ToolInput = &in
			}
			if out != "" {
				e.ToolOutput = &out
			}
			return e
		}
		reviewer.Entries([]schema.SessionEntry{entry(0, schema.EntryTypeToolUse, input, ""), entry(1, schema.EntryTypeToolResult, "", output)})
	} else {
		reviewer.Text(sessionreview.Place{Part: sessionreview.PartTranscript}, "", "", text)
	}
	for _, finding := range reviewer.Findings() {
		if finding.Advisory || !groupOf(privacycheck.DecisionOf(finding)).Blocks() {
			continue
		}
		if len(finding.Texts) == 0 {
			return PasswordMark
		}
		text = redactchoice.MaskWith(text, finding.Texts, PasswordMark)
	}
	return text
}

// AgentSuggestion is a suggestion as an agent hands it in: exactly one of Text,
// Turn and Image, and a reason.
type AgentSuggestion struct {
	SessionID string `json:"sessionId,omitempty"`
	Text      string `json:"text,omitempty"`
	Turn      *int   `json:"turn,omitempty"`
	Image     string `json:"image,omitempty"`
	Reason    string `json:"reason"`
}

// maxReason keeps a reason to a line a person can read beside the item.
const maxReason = 200

// FromAgent saves the suggestions of an agent, notes that it is done, and
// returns how many are new. One wrong suggestion refuses all of them, so the
// agent can correct it and hand them in again.
func (s *Service) FromAgent(ctx context.Context, id, agent string, given []AgentSuggestion) (int, error) {
	review, err := s.Open(ctx, id)
	if err != nil {
		return 0, err
	}
	perSession := make([]store.SessionSuggestions, len(review.Sessions))
	facts := make([]*copyFacts, len(review.Sessions))
	rules, policyDigest, err := s.rules()
	if err != nil {
		return 0, err
	}
	for i, state := range review.Sessions {
		perSession[i] = store.SessionSuggestions{SessionID: state.review.SessionID, GenerationID: state.review.GenerationID}
		if facts[i], err = s.copyFacts(ctx, state.review.SessionID, state.review, rules, policyDigest, state.keep); err != nil {
			return 0, err
		}
	}
	for i, one := range given {
		at := slices.IndexFunc(review.Sessions, func(state SessionState) bool { return state.ID == cmp.Or(one.SessionID, id) })
		if at < 0 {
			return 0, fmt.Errorf("suggestion %d: this session is not part of the review; nothing was saved", i+1)
		}
		suggestion, err := facts[at].suggestionOf(one)
		if err != nil {
			return 0, fmt.Errorf("suggestion %d: %w; nothing was saved", i+1, err)
		}
		suggestion.Agent = agent
		perSession[at].Suggestions = append(perSession[at].Suggestions, suggestion)
	}
	added, err := s.db.AddRedactionSuggestions(ctx, perSession, s.nowMs())
	if err != nil {
		return 0, err
	}
	return added, s.SetAgent(ctx, id, store.AgentDone, agent)
}

// suggestionOf checks a suggestion against the copy it is about.
func (f *copyFacts) suggestionOf(given AgentSuggestion) (store.RedactionSuggestion, error) {
	refuse := func(why string, args ...any) (store.RedactionSuggestion, error) {
		return store.RedactionSuggestion{}, fmt.Errorf(why, args...)
	}
	named := 0
	for _, is := range []bool{given.Text != "", given.Turn != nil, given.Image != ""} {
		if is {
			named++
		}
	}
	if named != 1 {
		return refuse("name exactly one of text, turn and image")
	}
	suggestion := store.RedactionSuggestion{Reason: strings.Join(strings.Fields(given.Reason), " ")}
	if suggestion.Reason == "" || len(suggestion.Reason) > maxReason {
		return refuse("give a reason of at most %d characters", maxReason)
	}
	switch {
	case given.Text != "":
		if strings.TrimSpace(given.Text) == "" {
			return refuse("%w", ErrBlankText)
		}
		if len(f.placesOf(given.Text)) == 0 {
			return refuse("%w; copy the text exactly", ErrTextNotFound)
		}
		suggestion.Kind, suggestion.Text = store.SuggestText, given.Text
	case given.Turn != nil:
		entry, ok := f.entryOfTurn(*given.Turn)
		if !ok {
			return refuse("there is no turn %d", *given.Turn)
		}
		suggestion.Kind, suggestion.EntryIndex = store.SuggestTurn, entry
	default:
		image, err := redactchoice.ParseImageID(given.Image)
		if err != nil {
			return refuse("%w", err)
		}
		if !slices.ContainsFunc(f.items, func(item Item) bool { return item.Image != nil && item.Image.ID == image }) {
			return refuse("this image is not in the session")
		}
		suggestion.Kind, suggestion.Image = store.SuggestImage, image
	}
	return suggestion, nil
}

// entryOfTurn returns the entry a turn starts with. What belongs to it, such as
// its tool calls, is redacted with it.
func (f *copyFacts) entryOfTurn(turn int) (int, bool) {
	first, ok := 0, false
	for index, at := range f.positions {
		if at.Turn == turn && at.ToolCallID == "" && (!ok || index < first) {
			first, ok = index, true
		}
	}
	return first, ok
}
