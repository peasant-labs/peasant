package push

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/peasant-labs/peasant/internal/defaults"
)

// sentAnnotationsFile is the state file that remembers redacted annotations.
const sentAnnotationsFile = "sent-annotations.jsonl"

// SentAnnotations remembers, for each annotation whose text redaction changed,
// the content hashes of the forms this computer sent.
//
// Village knows an annotation only by the hash of the text it received. The hash of
// the stored text can always be computed again, but the hash of a redacted form
// cannot once the patterns that made it have changed. Without this record the
// old form would stay published beside the new one.
//
// It holds annotation ids and hashes, never text. An annotation redaction
// leaves as it is needs no record. A hash is retracted only when Village's manifest for
// this account also holds it, so the record needs no account.
type SentAnnotations struct{ path string }

// NewSentAnnotations returns the record kept in a peasant state directory.
func NewSentAnnotations(stateDir defaults.StateDirPath) SentAnnotations {
	return SentAnnotations{path: filepath.Join(string(stateDir), sentAnnotationsFile)}
}

// sentAnnotation is one line of the record.
type sentAnnotation struct {
	AnnotationID string `json:"annotationId"`
	ContentHash  string `json:"contentHash"`
}

// load returns the recorded hashes of each annotation. A line that a crash cut
// short is skipped: its annotation was not sent, because a push records first.
func (s SentAnnotations) load() (map[string][]string, error) {
	if s.path == "" {
		return nil, errors.New("no state directory was given")
	}
	raw, err := os.ReadFile(s.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	recorded := map[string][]string{}
	for line := range bytes.Lines(raw) {
		var entry sentAnnotation
		if json.Unmarshal(line, &entry) != nil || entry.AnnotationID == "" || entry.ContentHash == "" {
			continue
		}
		if !slices.Contains(recorded[entry.AnnotationID], entry.ContentHash) {
			recorded[entry.AnnotationID] = append(recorded[entry.AnnotationID], entry.ContentHash)
		}
	}
	return recorded, nil
}

// add records annotations before they are sent. It appends in one write and does
// not replace the file, so two pushes at once keep each other's lines. The
// leading line break keeps a line that was cut short apart from the next one.
func (s SentAnnotations) add(sent []sentAnnotation) (err error) {
	if len(sent) == 0 {
		return nil
	}
	var lines bytes.Buffer
	lines.WriteByte('\n')
	encoder := json.NewEncoder(&lines)
	for _, entry := range sent {
		if err := encoder.Encode(entry); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(s.path), defaults.PrivateDirPerm); err != nil {
		return err
	}
	file, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, defaults.PrivateFilePerm)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err := file.Write(lines.Bytes()); err != nil {
		return err
	}
	return file.Sync()
}

// failed is the refusal of a push that cannot read or write the record.
func (s SentAnnotations) failed(err error) error {
	return fmt.Errorf("annotations were not sent: the record of sent annotations (%s) could not be used: %w", s.path, err)
}
