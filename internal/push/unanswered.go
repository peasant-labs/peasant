package push

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/peasant-labs/peasant/internal/village"
)

// ErrVillageUnanswered marks what a run did not send because Village did not
// answer a question the run asks before it sends anything.
var ErrVillageUnanswered = errors.New("village did not answer")

// unansweredError is ErrVillageUnanswered for one session, or for a whole run
// that stopped at its first question. Sentence is the line for a person. Error
// is that line with the status Village answered, for the log and --json.
type unansweredError struct {
	cause error
	// nothingPublished is that the run this belongs to published nothing.
	// Until the run is over it is false, and the line speaks of the session.
	nothingPublished bool
}

func (e *unansweredError) Sentence() string {
	if e.nothingPublished {
		return unansweredLine(e.cause, "nothing was published")
	}
	return unansweredLine(e.cause, "this session was left out")
}

func (e *unansweredError) Error() string {
	if status := refusalStatus(e.cause); status != 0 {
		return fmt.Sprintf("%s (village answered %d)", e.Sentence(), status)
	}
	return e.Sentence()
}

// Excerpt is the start of an answer without an error text, for the log.
func (e *unansweredError) Excerpt() string { return excerptOf(e.cause) }

func excerptOf(err error) string {
	var answer interface{ Excerpt() string }
	if errors.As(err, &answer) {
		return answer.Excerpt()
	}
	return ""
}

func (e *unansweredError) Unwrap() []error {
	wrapped := []error{ErrVillageUnanswered, e.cause}
	if unreached(e.cause) {
		wrapped = append(wrapped, ErrNetwork)
	}
	return wrapped
}

func refusalStatus(err error) int {
	var refusal *village.StatusError
	if errors.As(err, &refusal) {
		return refusal.StatusCode
	}
	return 0
}

func unreached(err error) bool {
	var transport *url.Error
	return errors.As(err, &transport)
}

// unansweredLine says why Village did not answer, what that did, and what to do.
func unansweredLine(cause error, outcome string) string {
	switch {
	case refusalStatus(cause) == http.StatusUnauthorized:
		return "your village login has expired, so " + outcome + ". run `peasant village login`, then try again."
	case unreached(cause):
		return "couldn't reach village, so " + outcome + ". try again."
	default:
		return "couldn't check with village, so " + outcome + ". try again."
	}
}

// stoppedUnanswered is err as a run that stopped at it reports it: the line for
// a person when Village refused or could not be reached, and err otherwise. A
// run the person stopped, or one out of time, keeps its own error.
func stoppedUnanswered(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || (refusalStatus(err) == 0 && !unreached(err)) {
		return err
	}
	return &unansweredError{cause: err, nothingPublished: true}
}

// settleUnanswered tells the sessions Village gave no answer about whether the
// run published anything else, once it is over.
func settleUnanswered(result *PushResult) {
	if result == nil {
		return
	}
	for _, session := range result.Sessions {
		if session.Status == PushStatusNew || session.Status == PushStatusUpdated || session.MayBeOnline {
			return
		}
	}
	for _, session := range result.Sessions {
		var unanswered *unansweredError
		if errors.As(session.Error, &unanswered) {
			unanswered.nothingPublished = true
		}
	}
}

// UnansweredSummary is the one line about every session of a run that Village
// gave no answer about, and how many those are. It is "" and 0 without any.
func UnansweredSummary(result *PushResult) (string, int) {
	if result == nil {
		return "", 0
	}
	var first *unansweredError
	count := 0
	for _, session := range result.Sessions {
		var unanswered *unansweredError
		if !errors.As(session.Error, &unanswered) {
			continue
		}
		count++
		// An expired login is what the person has to do something about.
		if first == nil || refusalStatus(unanswered.cause) == http.StatusUnauthorized {
			first = unanswered
		}
	}
	switch {
	case count == 0:
		return "", 0
	case first.nothingPublished:
		return first.Sentence(), count
	case count == 1:
		return unansweredLine(first.cause, "1 session was left out"), count
	default:
		return unansweredLine(first.cause, fmt.Sprintf("%d sessions were left out", count)), count
	}
}

// readersError is a change of who can read a transcript that Village did not
// make or did not confirm. Village's own sentence for people wins over ours.
type readersError struct {
	sentence string
	cause    error
}

func (e *readersError) Sentence() string {
	if said := village.RefusalSentence(e.cause); said != "" {
		return said
	}
	return e.sentence
}

func (e *readersError) Error() string {
	if e.cause == nil {
		return e.sentence
	}
	return fmt.Sprintf("%s (%s)", e.sentence, e.cause)
}

func (e *readersError) Excerpt() string { return excerptOf(e.cause) }
func (e *readersError) Unwrap() error   { return e.cause }
