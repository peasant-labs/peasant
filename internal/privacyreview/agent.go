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
// it is reading. It starts a review when there is none.
func (s *Service) ForAgent(ctx context.Context, id, agent string) (Reading, error) {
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
	reading := Reading{Sessions: []ReadingSession{}}
	for _, state := range review.Sessions {
		publication, _, err := s.build(ctx, state.ID, rules)
		if err != nil {
			return Reading{}, err
		}
		session, err := readingOf(state, publication, s.opts.OwnerEmails)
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

func readingOf(state SessionState, publication *push.Publication, ownerEmails []string) (ReadingSession, error) {
	var content schema.TranscriptContent
	if err := json.Unmarshal(publication.Transcript, &content); err != nil {
		return ReadingSession{}, err
	}
	if content.SessionDetail == nil {
		return ReadingSession{}, errors.New("the transcript of this session cannot be read by an agent")
	}
	check, err := privacycheck.Read(state.ID, publication, ownerEmails)
	if err != nil {
		return ReadingSession{}, err
	}
	mask := newPasswordMask(check)
	session := ReadingSession{SessionID: state.ID, Title: mask.text(check.Title), Turns: []ReadingTurn{}, Images: []ReadingImage{}}
	for i, turn := range content.SessionDetail.Turns {
		read := ReadingTurn{Turn: i, Role: turn.Role, Text: mask.text(turn.Content)}
		for _, call := range turn.ToolCalls {
			read.Tools = append(read.Tools, ReadingTool{Name: call.Name, Input: mask.tool(call.Arguments, call.Arguments, call.Result), Output: mask.tool(call.Result, call.Arguments, call.Result)})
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

func newPasswordMask(check privacycheck.Session) *passwordMask {
	mask := &passwordMask{}
	for _, finding := range check.Findings {
		if !finding.Advisory && groupOf(privacycheck.DecisionOf(finding)).Blocks() {
			mask.texts = append(mask.texts, finding.Texts...)
		}
	}
	// The longest first, so a value that holds another one goes whole.
	slices.SortFunc(mask.texts, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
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
	perSession := map[string][]store.RedactionSuggestion{}
	for i, one := range given {
		refuse := func(why string) (int, error) {
			return 0, fmt.Errorf("suggestion %d: %s; nothing was saved", i+1, why)
		}
		if one.SessionID == "" {
			one.SessionID = id
		}
		at := slices.IndexFunc(review.Sessions, func(state SessionState) bool { return state.ID == one.SessionID })
		if at < 0 {
			return refuse("this session is not part of the review")
		}
		named := 0
		for _, is := range []bool{one.Text != "", one.Turn != nil, one.Image != ""} {
			if is {
				named++
			}
		}
		if named != 1 {
			return refuse("name exactly one of text, turn and image")
		}
		one.Reason = strings.Join(strings.Fields(one.Reason), " ")
		if one.Reason == "" || len(one.Reason) > maxReason {
			return refuse(fmt.Sprintf("give a reason of at most %d characters", maxReason))
		}
		suggestion := store.RedactionSuggestion{Reason: one.Reason}
		switch {
		case one.Text != "":
			suggestion.Kind, suggestion.Text = store.SuggestText, one.Text
		case one.Turn != nil:
			entry, ok, err := s.entryOfTurn(ctx, review.Sessions[at], *one.Turn)
			if err != nil {
				return 0, err
			}
			if !ok {
				return refuse(fmt.Sprintf("there is no turn %d", *one.Turn))
			}
			suggestion.Kind, suggestion.EntryIndex = store.SuggestTurn, entry
		default:
			image, err := redactchoice.ParseImageID(one.Image)
			if err != nil {
				return refuse(err.Error())
			}
			suggestion.Kind, suggestion.Image = store.SuggestImage, image
		}
		perSession[one.SessionID] = append(perSession[one.SessionID], suggestion)
	}
	added := 0
	for _, state := range review.Sessions {
		if len(perSession[state.ID]) == 0 {
			continue
		}
		n, err := s.Suggest(ctx, state.ID, agent, perSession[state.ID])
		if err != nil {
			return 0, err
		}
		added += n
	}
	return added, s.SetAgent(ctx, id, store.AgentDone, agent)
}

func (s *Service) entryOfTurn(ctx context.Context, state SessionState, turn int) (entryIndex int, ok bool, err error) {
	rules, policyDigest, err := s.rules()
	if err != nil {
		return 0, false, err
	}
	facts, err := s.copyFacts(ctx, state.review.SessionID, state.review, rules, policyDigest, state.keep)
	if err != nil {
		return 0, false, err
	}
	entryIndex, ok = facts.entryOfTurn(turn)
	return entryIndex, ok, nil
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
