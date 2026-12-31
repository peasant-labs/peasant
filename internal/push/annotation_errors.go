package push

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/peasant-labs/peasant/internal/ingest"
)

// AnnotationsNotPublished stops a push before it sends any annotation. Its
// text says what a person can do. The annotation and the cause are for the log
// and for machine-readable output: the cause is about the rules, not the text.
type AnnotationsNotPublished struct {
	// AnnotationID is empty when no single annotation is the reason.
	AnnotationID string
	Cause        error
	advice       string
}

func (e *AnnotationsNotPublished) Error() string {
	return "annotations weren't published: " + e.advice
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
		advice: fmt.Sprintf("one of your redaction patterns doesn't work on them. Fix it in %s, then try again.", homePath(configFile)),
	}
}

// unreadable is the refusal of a push that cannot read the record.
func (s SentAnnotations) unreadable(err error) error {
	return &AnnotationsNotPublished{Cause: err, advice: fmt.Sprintf("Peasant can't read %s. Move that file away, then try again.", homePath(s.path))}
}

// unwritable is the refusal of a push that cannot add to the record.
func (s SentAnnotations) unwritable(err error) error {
	return &AnnotationsNotPublished{Cause: err, advice: fmt.Sprintf("Peasant can't write %s. Make sure you can change that file, then try again.", homePath(s.path))}
}

// homePath shortens the home folder in a path that people read.
func homePath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
			return "~" + string(filepath.Separator) + rest
		}
	}
	return path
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
