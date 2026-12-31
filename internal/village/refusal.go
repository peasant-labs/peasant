package village

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	regexp "github.com/wasilibs/go-re2"
)

// maxRefusalSentence bounds, in bytes, how much of Village's own words a person
// is shown.
const maxRefusalSentence = 1000

// noRefusalWords stands in for the words of an answer that has none we can show.
// The body itself is never shown: it can be a page of HTML or anything else a
// proxy sends.
const noRefusalWords = "no error text"

var refusalCodePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// refusalWords is what a refused request's body says: Village's own words, and
// the machine-readable code beside them on the routes that send one.
type refusalWords struct {
	text string
	code string
}

// readRefusal reads the {"error": ..., "code": ...} envelope of a refusal.
func readRefusal(raw []byte) refusalWords {
	var envelope struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return refusalWords{text: noRefusalWords}
	}
	words := refusalWords{text: strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1 // an answer must not drive the terminal
		}
		return r
	}, envelope.Error))}
	if words.text == "" {
		words.text = noRefusalWords
	}
	if refusalCodePattern.MatchString(envelope.Code) {
		words.code = envelope.Code
	}
	return words
}

// status renders the HTTP status and the code, when there is one.
func (w refusalWords) status(statusCode int) string {
	if w.code == "" {
		return fmt.Sprint(statusCode)
	}
	return fmt.Sprintf("%d (%s)", statusCode, w.code)
}

// sentenceForPeople returns text when it is written for a person to read: whole
// sentences on one line, from a capital letter to a full stop. Village's terse
// labels ("Transcript not found") and its operator messages ("Failed to list
// transcripts: ...; retry the request") are not, and return "".
func sentenceForPeople(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > maxRefusalSentence || !utf8.ValidString(text) {
		return ""
	}
	if !strings.Contains(text, " ") {
		return "" // one word, or nothing
	}
	if strings.ContainsFunc(text, unicode.IsControl) || !strings.ContainsAny(text[len(text)-1:], ".!?") {
		return ""
	}
	if first, _ := utf8.DecodeRuneInString(text); !unicode.IsUpper(first) {
		return ""
	}
	return text
}

// refusalError is an answer that refused a request. Error keeps the operation,
// the status and the code, for the log and for --json; Sentence is what a
// person is shown instead.
type refusalError struct {
	message  string
	sentence string
	cause    error
}

func (e *refusalError) Error() string    { return e.message }
func (e *refusalError) Sentence() string { return e.sentence }
func (e *refusalError) Unwrap() error    { return e.cause }

// refused is the error of one refused request. operation leads the message,
// with its own ": ", and may be empty.
func refused(operation string, statusCode int, raw []byte) error {
	words := readRefusal(raw)
	return &refusalError{
		message:  fmt.Sprintf("%speasant online returned %s: %s", operation, words.status(statusCode), words.text),
		sentence: sentenceForPeople(words.text),
	}
}

// explained is a refusal this package explains itself, as cause does. Village's
// own sentence for people still wins over the explanation.
func explained(cause error, raw []byte) error {
	return &refusalError{message: cause.Error(), sentence: sentenceForPeople(readRefusal(raw).text), cause: cause}
}

// spoken is an error that may carry a sentence Village wrote for people.
type spoken interface {
	error
	Sentence() string
}

var (
	_ spoken = (*refusalError)(nil)
	_ spoken = (*StatusError)(nil)
)

// RefusalSentence returns the sentence Village wrote for people in the refusal
// behind err, or "" when err is no refusal or the refusal has no such sentence.
func RefusalSentence(err error) string {
	var refusal spoken
	if errors.As(err, &refusal) {
		return refusal.Sentence()
	}
	return ""
}

// ForPeople is err as a person should read it: Village's own sentence when it
// refused with one, and err's text otherwise. The failures of an errors.Join
// each keep their line, so one refusal never hides another failure.
func ForPeople(err error) string {
	for cause := err; cause != nil; {
		if joined, ok := cause.(interface{ Unwrap() []error }); ok {
			lines := make([]string, 0, len(joined.Unwrap()))
			whole := make([]string, 0, len(joined.Unwrap()))
			for _, one := range joined.Unwrap() {
				lines = append(lines, ForPeople(one))
				whole = append(whole, one.Error())
			}
			if strings.Join(whole, "\n") == err.Error() {
				return strings.Join(lines, "\n")
			}
			break
		}
		cause = errors.Unwrap(cause)
	}
	if sentence := RefusalSentence(err); sentence != "" {
		return sentence
	}
	return err.Error()
}

// Refusals remembers the refusals of one command, for the results that carry
// only the text of an error, such as the reason of a share step.
type Refusals struct {
	mu   sync.Mutex
	seen []*StatusError
}

type refusalsKey struct{}

// WithRefusals returns a context whose refused collective reads and share
// changes are remembered.
func WithRefusals(ctx context.Context) context.Context {
	return context.WithValue(ctx, refusalsKey{}, &Refusals{})
}

// RefusalsFrom returns what WithRefusals put in ctx, or nil.
func RefusalsFrom(ctx context.Context) *Refusals {
	if ctx == nil {
		return nil
	}
	refusals, _ := ctx.Value(refusalsKey{}).(*Refusals)
	return refusals
}

func (r *Refusals) note(refusal *StatusError) {
	if r == nil || refusal.Sentence() == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, refusal)
}

// refusalLeads are the words put before a refusal that say no more than that
// the request failed. A person reads the sentence without them. Any other words
// around a refusal say what else happened, so they stay.
var refusalLeads = []string{
	"nothing was shared: ",
	"sharing with this collective failed: ",
	"taking the transcript back failed: ",
	"Peasant online refused the share, so this collective cannot read the transcript: ",
}

// ForPeople is text with every remembered refusal in it replaced by the
// sentence Village wrote for people.
func (r *Refusals) ForPeople(text string) string {
	if r == nil {
		return text
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, refusal := range r.seen {
		text = strings.ReplaceAll(text, refusal.Error(), refusal.Sentence())
		for _, lead := range refusalLeads {
			if text == lead+refusal.Sentence() {
				return refusal.Sentence()
			}
		}
	}
	return text
}
