package push

import (
	"context"
	"fmt"
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/peasant-labs/peasant/internal/ingest"
)

// UnreadPartsText says how many parts of the sessions peasant can't read, for
// the review a person reads before publishing and for the push summary.
func UnreadPartsText(parts int) string {
	if parts == 1 {
		return "1 part peasant can't read"
	}
	return fmt.Sprintf("%d parts peasant can't read", parts)
}

// CountUnreadParts reads the sessions the way the upload does and returns how
// many parts a publication of them leaves out.
func CountUnreadParts(ctx context.Context, reader ingest.PublicationInputReader, sessionIDs []string) (int, error) {
	total := 0
	for _, id := range sessionIDs {
		input, _, err := LoadPublicationInput(ctx, reader, id)
		if err != nil {
			return 0, err
		}
		total += input.UnreadParts
	}
	return total, nil
}

// UnreadPartsFunc counts what a publication of the named sessions leaves out.
type UnreadPartsFunc func(sessionIDs []string) (int, error)

// publishReview is what the consent page has to look up about the current
// selection: who can read it, and the parts left out of it.
type publishReview struct {
	readers  AudienceFunc
	audience Audience
	count    UnreadPartsFunc
	added    AddedMessagesFunc
	// run names the lookup in progress, so an answer for a selection the user
	// has since left is dropped.
	run      int
	counting bool
	parts    int
	failed   bool
	// messages is how many the updates among the selection add.
	messages int
}

type publishReviewedMsg struct {
	run         int
	audience    Audience
	audienceErr error
	parts       int
	countErr    error
	messages    int
}

// start looks the selection up off the UI goroutine.
func (u *publishReview) start(sessionIDs []string) tea.Cmd {
	if len(sessionIDs) == 0 {
		return nil
	}
	u.run++
	u.counting, u.audience, u.parts, u.failed, u.messages = true, Audience{}, 0, false, 0
	run, readers, count, added := u.run, u.readers, u.count, u.added
	return func() tea.Msg {
		msg := publishReviewedMsg{run: run}
		if msg.audience, msg.audienceErr = readers(sessionIDs); msg.audienceErr != nil {
			return msg
		}
		published := slices.DeleteFunc(slices.Clone(sessionIDs), func(id string) bool {
			return slices.Contains(msg.audience.Held, id)
		})
		if count != nil {
			msg.parts, msg.countErr = count(published)
		}
		if added != nil {
			msg.messages = added(published)
		}
		return msg
	}
}

// finish takes the answer for the current selection. Its error is one that
// leaves the readers unknown.
func (u *publishReview) finish(msg publishReviewedMsg) error {
	if msg.run != u.run {
		return nil
	}
	u.counting, u.audience, u.parts, u.failed, u.messages = false, msg.audience, msg.parts, msg.countErr != nil, msg.messages
	return msg.audienceErr
}

// line is the consent page's sentence, or "" when nothing is left out.
func (u publishReview) line() string {
	switch {
	case u.counting && u.count == nil:
		return ""
	case u.counting:
		return "counting the parts peasant can't read..."
	case u.failed:
		return "peasant couldn't count the parts it can't read. they are left out of what you publish."
	case u.parts == 0:
		return ""
	}
	return unreadPartsNote(u.parts)
}

// left is line without the part a "left out" heading already says.
func (u publishReview) left() string {
	switch {
	case u.failed:
		return "parts peasant can't read. it couldn't count them."
	case u.counting || u.parts == 0:
		return u.line()
	}
	return UnreadPartsText(u.parts) + "."
}

// unreadPartsNote is the review's sentence about parts that are left out.
func unreadPartsNote(parts int) string {
	if parts == 1 {
		return UnreadPartsText(parts) + " is left out of what you publish."
	}
	return UnreadPartsText(parts) + " are left out of what you publish."
}
