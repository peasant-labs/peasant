package push

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/peasant-labs/peasant/internal/ingest"
)

// AnnotationsNotPublished stops a push before it sends any annotation, for a
// reason a person can remove. Its text is for the log and for machine-readable
// output: the cause is about the rules or a file, not about the annotation's
// text. AnnotationFailure has the words for people.
type AnnotationsNotPublished struct {
	// AnnotationID is empty when no single annotation is the reason.
	AnnotationID string
	Cause        error
	advice       string
}

func (e *AnnotationsNotPublished) Error() string {
	return "annotations were not published: " + e.Cause.Error()
}

func (e *AnnotationsNotPublished) Unwrap() error { return e.Cause }

// annotationNotRedacted stops a push. One annotation whose text cannot be
// redacted means the rules do not work, so none of the others is sent either.
func annotationNotRedacted(row ingest.AnnotationPushRow, configFile string, err error) error {
	if configFile == "" {
		configFile = "config.yaml"
	}
	return &AnnotationsNotPublished{
		AnnotationID: row.ID, Cause: err,
		advice: fmt.Sprintf("one of your redaction patterns doesn't work on them. fix it in `%s`, then publish again.", HomePath(configFile)),
	}
}

// sentFileError is the refusal of a push that cannot read or write a file of
// the record. Only a missing permission is for the person to change.
func sentFileError(path string, err error) error {
	err = fmt.Errorf("use the record of sent annotations: %w", err)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	return &AnnotationsNotPublished{
		Cause:  err,
		advice: fmt.Sprintf("peasant isn't allowed to open `%s`. check that file's permissions, then publish again.", HomePath(path)),
	}
}

// AnnotationFailure is what a person reads when a publish left annotations
// behind. published is how many of their transcripts this publish sent, because
// one that was already online or failed itself was not published now. logFile is
// the log this publish wrote, or empty.
func AnnotationFailure(err error, published int, logFile string) string {
	says := "the annotations weren't published. "
	switch {
	case published == 1:
		says = "the transcript was published, but not its annotations. "
	case published > 1:
		says = "the transcripts were published, but not their annotations. "
	}
	if stopped, ok := errors.AsType[*AnnotationsNotPublished](err); ok {
		return says + stopped.advice
	}
	says += "publish again to retry.\nif this keeps happening, "
	if logFile != "" {
		says += "see `" + HomePath(logFile) + "`, or "
	}
	return says + "report it at github.com/peasant-labs/peasant/issues"
}

// PublishedOf counts the sessions in ids that result sent.
func (r *PushResult) PublishedOf(ids map[string]bool) int {
	count := 0
	if r != nil {
		for _, session := range r.Sessions {
			if ids[session.SessionID] && (session.Status == PushStatusNew || session.Status == PushStatusUpdated) {
				count++
			}
		}
	}
	return count
}

// HomePath shortens the home folder in a text that people read or pass on.
func HomePath(text string) string {
	home, err := os.UserHomeDir()
	if err != nil || len(home) < 2 {
		return text
	}
	return strings.ReplaceAll(text, home+string(filepath.Separator), "~"+string(filepath.Separator))
}

// AnnotationPushError is a failed push with the sessions whose annotations it
// covered, so that a caller can say which ones are not complete.
type AnnotationPushError struct {
	Sessions map[string]bool
	err      error
}

func (e *AnnotationPushError) Error() string { return e.err.Error() }
func (e *AnnotationPushError) Unwrap() error { return e.err }

// annotationRowSession is the session an annotation belongs to, or empty.
func annotationRowSession(row ingest.AnnotationPushRow) string {
	switch {
	case row.SessionID != nil:
		return *row.SessionID
	case row.AssociationSessionID != nil:
		return string(*row.AssociationSessionID)
	}
	return ""
}
