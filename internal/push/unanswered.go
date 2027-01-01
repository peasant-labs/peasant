package push

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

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
	return unansweredLine(e.cause, "this session was not published")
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

// Unanswered reports whether Village left a question of the run unanswered, for
// the whole run or for one of its sessions. Such a run sends no annotations: the
// line it ends with speaks of everything it did not send.
func Unanswered(result *PushResult, err error) bool {
	if errors.Is(err, ErrVillageUnanswered) {
		return true
	}
	_, count := UnansweredSummary(result)
	return count > 0
}

// SentToVillage reports whether the run published or updated a session, and
// whether Village may hold a change of a session that failed.
func (r *PushResult) SentToVillage() (sent, maySent bool) {
	if r == nil {
		return false, false
	}
	for _, session := range r.Sessions {
		var readers *readersError
		sent = sent || session.Status == PushStatusNew || session.Status == PushStatusUpdated
		maySent = maySent || session.MayBeOnline || (errors.As(session.Error, &readers) && !readers.refused)
	}
	return sent, maySent
}

// settleUnanswered tells the sessions Village gave no answer about whether the
// run published anything else, once it is over.
func settleUnanswered(result *PushResult) {
	if result == nil {
		return
	}
	if sent, maySent := result.SentToVillage(); sent || maySent {
		return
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
		return unansweredLine(first.cause, "1 session was not published"), count
	default:
		return unansweredLine(first.cause, fmt.Sprintf("%d sessions were not published", count)), count
	}
}

// readersError is a change of who can read a transcript that Village refused or
// did not confirm. A lost answer or an error on Village's side can follow a
// change that was made, so only a refusal says that nothing changed. Village's
// own sentence for people then wins over ours.
type readersError struct {
	refused bool
	// page is where the person can see on Village who can read the transcript.
	page  string
	cause error
}

// newReadersError is the error of an owner update that ended with this status,
// 0 when no answer arrived. cause is nil for an answer that does not match.
func newReadersError(page string, statusCode int, cause error) *readersError {
	refused := statusCode >= http.StatusBadRequest && statusCode < http.StatusInternalServerError
	return &readersError{refused: refused, page: page, cause: cause}
}

func (e *readersError) line() string {
	if e.refused {
		return "couldn't change who can read this transcript. try again."
	}
	return "village couldn't confirm who can read this transcript. check it at " + e.page + ", then try again."
}

func (e *readersError) Sentence() string {
	if said := village.RefusalSentence(e.cause); e.refused && said != "" {
		return said
	}
	return e.line()
}

func (e *readersError) Error() string {
	if e.cause == nil {
		return e.line()
	}
	return fmt.Sprintf("%s (%s)", e.line(), e.cause)
}

func (e *readersError) Excerpt() string { return excerptOf(e.cause) }
func (e *readersError) Unwrap() error   { return e.cause }

// ReadersSummary is the line of each transcript whose readers a run could not
// change, a line that several share once, and how many those transcripts are.
func ReadersSummary(result *PushResult) (lines []string, count int) {
	if result == nil {
		return nil, 0
	}
	for _, session := range result.Sessions {
		var readers *readersError
		if !errors.As(session.Error, &readers) {
			continue
		}
		count++
		if line := readers.Sentence(); !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	return lines, count
}
