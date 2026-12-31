package push

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/filelock"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
)

// loadedFileChoicesName is the file in the Peasant config directory that keeps
// what a person chose about the loaded files of each transcript. It sits beside
// the automatic publishing rules, which a person's own choices are too.
const loadedFileChoicesName = "loaded-files.yaml"

const (
	loadedFileChoicesVersion  = 1
	loadedFileChoicesLockWait = 5 * time.Second
)

// SavedFileChoice is what is kept of one transcript. An empty choice says that
// the transcript was published and nobody chose, so the files were left out or a
// setting decided.
type SavedFileChoice struct {
	Instructions config.LoadedFileChoice `yaml:"instructions"`
	Memory       config.LoadedFileChoice `yaml:"memory"`
}

func (c SavedFileChoice) of(kind loadedfiles.Kind) config.LoadedFileChoice {
	if kind == loadedfiles.Memory {
		return c.Memory
	}
	return c.Instructions
}

type loadedFileChoicesDocument struct {
	Version     int                        `yaml:"version"`
	Transcripts map[string]SavedFileChoice `yaml:"transcripts"`
}

// LoadedFileChoices is the file of saved choices. The zero value has no file: it
// holds no choice and saves none.
type LoadedFileChoices struct {
	path  string
	saved map[string]SavedFileChoice
}

// ReadLoadedFileChoices reads the saved choices of a config directory. A missing
// file holds none. One that cannot be read is an error, because it could hold a
// person's wish to leave something out.
func ReadLoadedFileChoices(configDir defaults.ConfigDirPath) (LoadedFileChoices, error) {
	path := filepath.Join(string(configDir), loadedFileChoicesName)
	saved, err := readLoadedFileChoices(path)
	return LoadedFileChoices{path: path, saved: saved}, err
}

func readLoadedFileChoices(path string) (map[string]SavedFileChoice, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]SavedFileChoice{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read your choices about instruction and memory files in %s: %w; fix the file's permissions and try again", path, err)
	}
	var doc loadedFileChoicesDocument
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read your choices about instruction and memory files in %s: %w; correct the file or remove it, and try again", path, err)
	}
	if doc.Version > loadedFileChoicesVersion {
		return nil, fmt.Errorf("read your choices about instruction and memory files in %s: a newer peasant wrote it; run `peasant upgrade`, and try again", path)
	}
	for id, choice := range doc.Transcripts {
		if !choice.Instructions.IsValid() || !choice.Memory.IsValid() {
			return nil, fmt.Errorf("read your choices about instruction and memory files in %s: the choice for session %s must be %q or %q; correct it, and try again", path, id, config.LoadedFileInclude, config.LoadedFileLeaveOut)
		}
	}
	if doc.Transcripts == nil {
		doc.Transcripts = map[string]SavedFileChoice{}
	}
	return doc.Transcripts, nil
}

// save keeps the choices of the named transcripts, and leaves every other one in
// the file as it is.
func (c LoadedFileChoices) save(choices map[string]SavedFileChoice) (err error) {
	if c.path == "" || len(choices) == 0 {
		return nil
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("save your choices about instruction and memory files in %s: %w", c.path, err)
		}
	}()
	if err := os.MkdirAll(filepath.Dir(c.path), defaults.PrivateDirPerm); err != nil {
		return err
	}
	release, err := filelock.Acquire(c.path+".lock", time.Now().Add(loadedFileChoicesLockWait))
	if err != nil {
		return err
	}
	defer func() { _ = release() }()
	saved, err := readLoadedFileChoices(c.path)
	if err != nil {
		return err
	}
	for id, choice := range choices {
		saved[id] = choice
	}
	raw, err := yaml.Marshal(loadedFileChoicesDocument{Version: loadedFileChoicesVersion, Transcripts: saved})
	if err != nil {
		return err
	}
	return replaceFile(c.path, raw)
}

// replaceFile writes a private file through a temporary one beside it, so a
// reader sees the old choices or the new ones.
func replaceFile(path string, raw []byte) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".loaded-files-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if err = errors.Join(err, tmp.Chmod(defaults.PrivateFilePerm), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
