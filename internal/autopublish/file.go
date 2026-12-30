package autopublish

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/filelock"
)

// FileName is the rules file in the Peasant config directory, where the stored
// credential is, so a hook bound to a config directory reads the rules of that
// directory.
const FileName = "hooks.yaml"

// fileVersion is the only layout this version reads and writes.
const fileVersion = 1

// lockWait bounds how long a change waits for another writer of the file.
const lockWait = 5 * time.Second

// document is the file's layout.
type document struct {
	Version     int    `yaml:"version"`
	AutoPublish []Rule `yaml:"autoPublish"`
}

// Path is the rules file of the config directory.
func Path(configDir defaults.ConfigDirPath) string {
	return filepath.Join(string(configDir), FileName)
}

// Load reads the rules at path, in file order, and saves the start of each
// publishing rule that has none: a rule written by hand, or by an earlier
// Peasant, starts when Peasant first reads it. When the start cannot be saved
// the rule is returned without one, and a hook then sends nothing for it.
func Load(path string) ([]Rule, error) {
	rules, _, err := load(path)
	return rules, err
}

// LoadForHook is Load for a run that publishes by itself: a start that cannot
// be saved is an error, because nothing says which sessions the rule may send.
func LoadForHook(path string) ([]Rule, error) {
	rules, unsaved, err := load(path)
	if err == nil && unsaved != nil {
		err = fmt.Errorf("when automatic publishing started could not be saved, so it is not known which sessions it may send: %w", unsaved)
	}
	return rules, err
}

func load(path string) (rules []Rule, unsaved, err error) {
	rules, err = read(path)
	if err != nil || !setStarts(slices.Clone(rules), time.Now()) {
		return rules, nil, err
	}
	saved, unsaved := saveStarts(path)
	if unsaved == nil {
		return saved, nil, nil
	}
	if !slices.ContainsFunc(rules, func(rule Rule) bool { return len(rule.Events) > 0 && rule.Since.IsZero() }) {
		unsaved = nil
	}
	return rules, unsaved, nil
}

// setStarts gives each publishing rule without a start this one, and takes the
// start of a paused rule away, so a resumed rule starts when it is resumed. It
// reports whether it changed any.
func setStarts(rules []Rule, now time.Time) bool {
	changed := false
	for i := range rules {
		publishes := len(rules[i].Events) > 0
		if publishes == rules[i].Since.IsZero() {
			changed = true
			rules[i].Since = time.Time{}
			if publishes {
				rules[i].Since = now.UTC().Truncate(time.Millisecond)
			}
		}
	}
	return changed
}

// read reads the rules at path without changing the file. A missing file holds
// no rule. A file that cannot be read, or that holds an invalid or repeated
// rule, is an error: a rule decides who can read a transcript, so a rule that
// cannot be read is never guessed at.
func read(path string) ([]Rule, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []Rule{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the auto-publish rules in %s: %w; fix the file's permissions and retry", path, err)
	}
	return parse(path, raw)
}

func parse(path string, raw []byte) ([]Rule, error) {
	var doc document
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the auto-publish rules in %s: %w; correct the file or remove it, and retry", path, err)
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the auto-publish rules in %s: the file must contain exactly one YAML document; nothing was applied; remove the additional document or repair its syntax, and retry", path)
	}
	// A file written by hand may leave the version out; it is the only one.
	if doc.Version != fileVersion && doc.Version != 0 {
		return nil, fmt.Errorf("read the auto-publish rules in %s: version %d is not the version %d this Peasant reads; nothing was applied; upgrade Peasant, or rewrite the file", path, doc.Version, fileVersion)
	}
	rules := doc.AutoPublish
	if rules == nil {
		rules = []Rule{}
	}
	for _, rule := range rules {
		// A missing list is not an empty one: "events: []" pauses a rule on
		// purpose, and a forgotten key must not.
		if rule.Events == nil || rule.Collectives == nil {
			return nil, fmt.Errorf("read the auto-publish rules in %s: rule %q has no events or no collectives list; write events: [pre-push] (or [] to pause the rule) and collectives: [<collective id>], and retry", path, rule.ID)
		}
	}
	if err := validateRules(rules); err != nil {
		return nil, fmt.Errorf("read the auto-publish rules in %s: %w", path, err)
	}
	return rules, nil
}

func validateRules(rules []Rule) error {
	ids := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		if err := rule.Validate(); err != nil {
			return err
		}
		if _, duplicate := ids[rule.ID]; duplicate {
			return fmt.Errorf("rule %q is listed twice; give each rule its own identifier", rule.ID)
		}
		ids[rule.ID] = struct{}{}
	}
	return nil
}

// lock takes the file's lock, so a change from the terminal and one from the
// local web never overwrite each other.
func lock(path string) (filelock.ReleaseFunc, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, defaults.PrivateDirPerm); err != nil {
		return nil, fmt.Errorf("save the auto-publish rules in %s: create %s: %w; nothing was changed", path, dir, err)
	}
	release, err := filelock.Acquire(path+".lock", time.Now().Add(lockWait))
	if err != nil {
		return nil, fmt.Errorf("save the auto-publish rules in %s: its lock could not be taken: %w; nothing was changed; retry", path, err)
	}
	return release, nil
}

// Update applies change to the rules at path and saves the result, holding the
// file's lock. A publishing rule the change leaves without a start gets the
// time of this save. Nothing is written when change or validation fails.
func Update(path string, change func([]Rule) ([]Rule, error)) error {
	release, err := lock(path)
	if err != nil {
		return err
	}
	defer func() { _ = release() }()

	rules, err := read(path)
	if err != nil {
		return err
	}
	now := time.Now()
	setStarts(rules, now)
	changed, err := change(rules)
	if err != nil {
		return err
	}
	setStarts(changed, now)
	if err := validateRules(changed); err != nil {
		return fmt.Errorf("save the auto-publish rules in %s: %w; nothing was changed", path, err)
	}
	raw, err := yaml.Marshal(document{Version: fileVersion, AutoPublish: nonNil(changed)})
	if err != nil {
		return fmt.Errorf("save the auto-publish rules in %s: %w; nothing was changed", path, err)
	}
	return writeAtomic(path, raw)
}

// saveStarts saves the missing starts of the rules at path and returns the
// rules as saved. Another process may have saved them since they were read, so
// it reads them again under the lock and keeps what it finds. It edits only
// the since keys: the file may be written by hand, and its comments stay.
func saveStarts(path string) ([]Rule, error) {
	release, err := lock(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = release() }()
	rules, err := read(path)
	if err != nil || !setStarts(rules, time.Now()) {
		return rules, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the auto-publish rules in %s: %w", path, err)
	}
	edited, ok := editStarts(raw, rules)
	if !ok {
		if edited, err = yaml.Marshal(document{Version: fileVersion, AutoPublish: rules}); err != nil {
			return nil, fmt.Errorf("save the auto-publish rules in %s: %w; nothing was changed", path, err)
		}
	}
	return rules, writeAtomic(path, edited)
}

// editStarts writes the start of each rule into raw, the file they were read
// from. It reports false for a layout it cannot edit key by key, such as a
// rule written as a YAML alias.
func editStarts(raw []byte, rules []Rule) ([]byte, bool) {
	var doc yaml.Node
	if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, false
	}
	var items []*yaml.Node
	for i := 0; i+1 < len(doc.Content[0].Content); i += 2 {
		if doc.Content[0].Content[i].Value == "autoPublish" {
			items = doc.Content[0].Content[i+1].Content
		}
	}
	if len(items) != len(rules) {
		return nil, false
	}
	for i, item := range items {
		if item.Kind != yaml.MappingNode || item.Anchor != "" {
			return nil, false
		}
		for k := 0; k+1 < len(item.Content); k += 2 {
			if item.Content[k].Value == "since" {
				item.Content = slices.Delete(item.Content, k, k+2)
				break
			}
		}
		if !rules[i].Since.IsZero() {
			item.Content = append(item.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "since"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!timestamp", Value: rules[i].Since.Format(time.RFC3339Nano)})
		}
	}
	edited, err := yaml.Marshal(&doc)
	return edited, err == nil
}

// writeAtomic replaces path with raw through a temporary file beside it, so a
// reader sees the old rules or the new ones and never a partial file.
func writeAtomic(path string, raw []byte) (err error) {
	// A file kept elsewhere and linked here, as dotfile managers do, is
	// replaced where it is kept, so the link stays.
	if target, linkErr := filepath.EvalSymlinks(path); linkErr == nil {
		path = target
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hooks-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("save the auto-publish rules in %s: %w; nothing was changed", path, err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(defaults.PrivateFilePerm); err == nil {
		if _, err = tmp.Write(raw); err == nil {
			if err = tmp.Sync(); err == nil {
				err = tmp.Close()
			}
		}
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("save the auto-publish rules in %s: %w; the previous rules are unchanged", path, err)
	}
	return nil
}
