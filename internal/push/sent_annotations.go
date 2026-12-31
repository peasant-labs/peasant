package push

import (
	"bytes"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/defaults"
)

// sentAnnotationsFile is the state file that remembers redacted annotations.
const sentAnnotationsFile = "sent-annotations.jsonl"

// SentAnnotations remembers the content hashes of the forms this computer sent,
// for each annotation on a message and each one whose text redaction changed,
// and whether the older copies of it on other turns were looked for. It also
// remembers which annotations a push has named because their message is gone.
//
// Village knows an annotation only by the hash of what it received. The hash of
// a redacted form cannot be computed again once the patterns that made it have
// changed, and no hash can once a re-index has moved the annotation to another
// turn. Without this record the old form would stay published beside the new
// one.
//
// It holds annotation ids and hashes, never text. Any other annotation needs no
// record. The hashes name no account: a retraction reaches only the annotations
// of the account that sends it.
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

// sentAnnotation is one line of the record: a form that was sent, a search that
// was completed, or an annotation that a push named as lost.
type sentAnnotation struct {
	AnnotationID string `json:"annotationId"`
	ContentHash  string `json:"contentHash,omitempty"`
	// SearchedFor is the account whose copies on other turns were looked for.
	// With firstTurn after it, only the turn the annotation was made on was.
	SearchedFor string `json:"searchedFor,omitempty"`
	// SaidLost counts how often a push named the annotation as lost, and
	// FoundAgain is that count when its message came back. The line is said
	// again only for a message that was lost again.
	SaidLost   int `json:"saidLost,omitempty"`
	FoundAgain int `json:"foundAgain,omitempty"`
}

const firstTurn = "/first-turn"

// sentRecord is the record as one push reads it.
type sentRecord struct {
	hashes   map[string][]string
	searched map[string]bool
	// searchedFirst are those looked for on the turn they were made on.
	searchedFirst map[string]bool
	// known are hashes of annotations a push leaves as they are on Village.
	known map[string]bool
	said  map[string]int
	found map[string]int
}

func newSentRecord() sentRecord {
	return sentRecord{hashes: map[string][]string{}, searched: map[string]bool{}, searchedFirst: map[string]bool{}, known: map[string]bool{}, said: map[string]int{}, found: map[string]int{}}
}

// note adds one line of the record of account.
func (r sentRecord) note(entry sentAnnotation, account string) {
	id := entry.AnnotationID
	if entry.ContentHash != "" {
		r.hashes[id] = append(r.hashes[id], entry.ContentHash)
	}
	if entry.SearchedFor == account {
		r.searched[id] = true
	}
	if entry.SearchedFor == account+firstTurn {
		r.searchedFirst[id] = true
	}
	r.said[id] = max(r.said[id], entry.SaidLost)
	r.found[id] = max(r.found[id], entry.FoundAgain)
}

// saidLost reports whether a push named the annotation since it was lost.
func (r sentRecord) saidLost(id string) bool { return r.said[id] > r.found[id] }

// The record is kept twice. A hash in it cannot be computed again, so without
// one copy an annotation could stay published beside its newer form.
func (s SentAnnotations) files() [2]string {
	return [2]string{s.path, strings.TrimSuffix(s.path, ".jsonl") + "-copy.jsonl"}
}

// load returns the recorded hashes of each annotation, and those whose copies
// were looked for on this account.
//
// A file that is damaged is set aside under another name, and a new one starts
// with every line that either file still holds. When neither file was whole, a
// lost line can be a copy that a search found, so the searches count as not
// done and run again.
func (s SentAnnotations) load() (sentRecord, error) {
	var files [2]sentFile
	var known []sentAnnotation
	whole, damaged := false, false
	for i, path := range s.files() {
		file, err := readSentFile(path)
		if err != nil {
			return sentRecord{}, sentFileError(path, err)
		}
		files[i] = file
		known = append(known, file.entries...)
		whole = whole || file.exists && !file.damaged
		damaged = damaged || file.damaged
	}
	record := newSentRecord()
	entries := known[:0:0]
	seen := map[sentAnnotation]bool{}
	for _, entry := range known {
		if seen[entry] || entry.SearchedFor != "" && damaged && !whole {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
		record.note(entry, s.account)
	}
	for i, path := range s.files() {
		held := map[sentAnnotation]bool{}
		for _, entry := range files[i].entries {
			held[entry] = true
		}
		if files[i].damaged {
			if err := s.setAside(path); err != nil {
				return sentRecord{}, sentFileError(path, err)
			}
			clear(held)
		}
		missing := slices.DeleteFunc(slices.Clone(entries), func(entry sentAnnotation) bool { return held[entry] })
		if err := appendSentFile(path, missing); err != nil {
			return sentRecord{}, sentFileError(path, err)
		}
	}
	return record, nil
}

// read returns the record for a dry run. Unlike load, it repairs nothing.
func (s SentAnnotations) read() (sentRecord, error) {
	record := newSentRecord()
	for _, path := range s.files() {
		file, err := readSentFile(path)
		if err != nil {
			return sentRecord{}, sentFileError(path, err)
		}
		for _, entry := range file.entries {
			record.note(entry, s.account)
		}
	}
	return record, nil
}

// sayLost records that a push named these annotations. The push has succeeded
// by then, so a failure here only means that the next one names them again.
func (s SentAnnotations) sayLost(lost []LostAnnotation, record sentRecord) {
	var said []sentAnnotation
	for _, annotation := range lost {
		said = append(said, sentAnnotation{AnnotationID: annotation.ID, SaidLost: record.said[annotation.ID] + 1})
	}
	if err := s.add(said); err != nil {
		slog.Debug("remember the annotations named as lost", "error", err)
	}
}

// add records annotations before they are sent.
func (s SentAnnotations) add(sent []sentAnnotation) error {
	for _, path := range s.files() {
		if err := appendSentFile(path, sent); err != nil {
			return sentFileError(path, err)
		}
	}
	return nil
}

// setAside keeps a damaged file under another name, and notes it in the log
// directory. Nobody has to act on it, so no command says it.
func (s SentAnnotations) setAside(path string) error {
	now := time.Now()
	kept := path + ".damaged-" + now.Format("20060102T150405.000000000")
	if err := os.Rename(path, kept); errors.Is(err, fs.ErrNotExist) {
		return nil // another push did it
	} else if err != nil {
		return err
	}
	logs := filepath.Join(filepath.Dir(path), "logs")
	note := fmt.Sprintf("%s %s was damaged. It is kept as %s, and a new one was started.\n", now.Format(time.RFC3339), HomePath(path), HomePath(kept))
	err := os.MkdirAll(logs, defaults.PrivateDirPerm)
	if err == nil {
		err = appendPrivateFile(filepath.Join(logs, "sent-annotations.log"), []byte(note))
	}
	if err != nil {
		slog.Debug("note a damaged record of sent annotations", "kept", kept, "error", err)
	}
	return nil
}

// sentFile is what one file of the record holds.
type sentFile struct {
	entries         []sentAnnotation
	exists, damaged bool
}

// readSentFile reads one file. A line that a crash cut short is no damage: its
// annotation was not sent, because a push records first.
func readSentFile(path string) (sentFile, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return sentFile{}, nil
	}
	if err != nil {
		return sentFile{}, err
	}
	file := sentFile{exists: true}
	if !info.Mode().IsRegular() {
		file.damaged = true
		return file, nil
	}
	if info.Mode().Perm()&^defaults.PrivateFilePerm != 0 {
		if err := os.Chmod(path, defaults.PrivateFilePerm); err != nil {
			return sentFile{}, err
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return sentFile{}, err
	}
	for line := range bytes.Lines(raw) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var entry sentAnnotation
		if err := json.Unmarshal(line, &entry); err != nil {
			syntax, ok := errors.AsType[*json.SyntaxError](err)
			cutShort := ok && syntax.Offset == int64(len(line)) && line[len(line)-1] != '}'
			file.damaged = file.damaged || !cutShort
			continue
		}
		if entry.AnnotationID == "" || entry.ContentHash == "" && entry.SearchedFor == "" && entry.SaidLost == 0 && entry.FoundAgain == 0 || entry.ContentHash != "" && !isContentHash(entry.ContentHash) {
			file.damaged = true
			continue
		}
		file.entries = append(file.entries, entry)
	}
	return file, nil
}

func isContentHash(text string) bool {
	sum, err := hex.DecodeString(text)
	return err == nil && len(sum) == sha3.New256().Size()
}

// appendSentFile appends in one write and does not replace the file, so two
// pushes at once keep each other's lines. The leading line break keeps a line
// that was cut short apart from the next one.
func appendSentFile(path string, sent []sentAnnotation) error {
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
	if err := os.MkdirAll(filepath.Dir(path), defaults.PrivateDirPerm); err != nil {
		return err
	}
	return appendPrivateFile(path, lines.Bytes())
}

func appendPrivateFile(path string, text []byte) (err error) {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, defaults.PrivateFilePerm)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err := file.Write(text); err != nil {
		return err
	}
	return file.Sync()
}
