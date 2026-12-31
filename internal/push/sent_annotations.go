package push

import (
	"bytes"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/defaults"
)

// sentAnnotationsFile is the state file that remembers redacted annotations.
const sentAnnotationsFile = "sent-annotations.jsonl"

// SentAnnotations remembers, for each annotation whose text redaction changed,
// the content hashes of the forms this computer sent, and whether the older
// copies of it on other turns were looked for.
//
// Village knows an annotation only by the hash of what it received. The hash of
// the stored text can always be computed again, but the hash of a redacted form
// cannot once the patterns that made it have changed. Without this record the
// old form would stay published beside the new one.
//
// It holds annotation ids and hashes, never text. An annotation that redaction
// leaves as it is needs no record. The hashes name no account: a retraction
// reaches only the annotations of the account that sends it.
type SentAnnotations struct {
	path string
	// account is a hash of the Village and the user a push publishes to.
	// Another account can hold other copies, so a search counts for one.
	account string
}

// NewSentAnnotations returns the record kept in a peasant state directory, for
// a push with creds.
func NewSentAnnotations(stateDir defaults.StateDirPath, creds *auth.Credentials) SentAnnotations {
	if creds == nil {
		creds = &auth.Credentials{}
	}
	account := sha3.Sum256([]byte(creds.VillageURL + "\n" + creds.UserID))
	return SentAnnotations{
		path:    filepath.Join(string(stateDir), sentAnnotationsFile),
		account: hex.EncodeToString(account[:]),
	}
}

// sentAnnotation is one line of the record: a form that was sent, or a search
// that was completed.
type sentAnnotation struct {
	AnnotationID string `json:"annotationId"`
	ContentHash  string `json:"contentHash,omitempty"`
	// SearchedFor is the account whose copies on other turns were looked for.
	SearchedFor string `json:"searchedFor,omitempty"`
}

// sentRecord is the record as one push reads it.
type sentRecord struct {
	hashes   map[string][]string
	searched map[string]bool
	// known are hashes of annotations a push leaves as they are on Village.
	known map[string]bool
}

// load returns the recorded hashes of each annotation, and those whose copies
// were looked for on this account. A line that a crash cut short is skipped:
// its annotation was not sent, because a push records first.
func (s SentAnnotations) load() (sentRecord, error) {
	record := sentRecord{hashes: map[string][]string{}, searched: map[string]bool{}, known: map[string]bool{}}
	info, err := os.Stat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, err
	}
	if info.Mode().IsRegular() && info.Mode().Perm()&^defaults.PrivateFilePerm != 0 {
		if err := os.Chmod(s.path, defaults.PrivateFilePerm); err != nil {
			return record, err
		}
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return record, err
	}
	for line := range bytes.Lines(raw) {
		var entry sentAnnotation
		if json.Unmarshal(line, &entry) != nil || entry.AnnotationID == "" {
			continue
		}
		if entry.ContentHash != "" && !slices.Contains(record.hashes[entry.AnnotationID], entry.ContentHash) {
			record.hashes[entry.AnnotationID] = append(record.hashes[entry.AnnotationID], entry.ContentHash)
		}
		if entry.SearchedFor == s.account {
			record.searched[entry.AnnotationID] = true
		}
	}
	return record, nil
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
