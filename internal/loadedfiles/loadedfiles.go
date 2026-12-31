// Package loadedfiles is the one rule for the instruction and memory files a
// harness loads into a session by itself: CLAUDE.md, AGENTS.md, memory files and
// the like. A person did not write them in the session, and they often say
// private things, so what leaves this computer holds them only when the person
// includes them.
//
// The rule works on stored entries, because everything that leaves is built from
// them. It recognises the files by the structure the harness writes around them,
// never by what they say. A file the agent opened with a tool, or a text the
// person pasted, is part of the work and is not touched. An entry is rewritten
// where it is: none is added, removed or renumbered, and the store keeps the
// original.
package loadedfiles

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// Keep says which files stay. The zero value leaves all of them out, so a caller
// that asks nobody publishes none.
type Keep struct {
	Instructions bool
	Memory       bool
}

func (k Keep) all() bool { return k.Instructions && k.Memory }

// Kind is what a loaded file is.
type Kind string

const (
	Instructions Kind = "instructions"
	Memory       Kind = "memory"
	// unknownKind is a file whose kind this build does not know. It counts as an
	// instruction file, and stays only when both kinds do.
	unknownKind Kind = ""
)

func (k Keep) keeps(kind Kind) bool {
	switch kind {
	case Instructions:
		return k.Instructions
	case Memory:
		return k.Memory
	}
	return k.all()
}

// file is one loaded file. Its path tells two files apart and is never shown.
type file struct {
	path string
	kind Kind
}

// Found is what a session holds of the files, whether they stay or not.
type Found struct {
	files map[string]Kind
	// UnknownKinds are the kinds of harness lines this build does not know. Such
	// a line could hold the files in a new form, so its content is left out too.
	UnknownKinds []string
	// Unplaced says that the harness recorded loading the files, and this build
	// did not find where the session holds them.
	Unplaced bool
}

func (f *Found) add(files ...file) {
	if f.files == nil {
		f.files = map[string]Kind{}
	}
	for _, loaded := range files {
		f.files[loaded.path] = loaded.kind
	}
}

// Merge adds what another part of the same session holds.
func (f *Found) Merge(other Found) {
	for loaded, kind := range other.files {
		f.add(file{path: loaded, kind: kind})
	}
	for _, kind := range other.UnknownKinds {
		f.unknown(kind)
	}
	f.Unplaced = f.Unplaced || other.Unplaced
}

func (f *Found) unknown(kind string) {
	if !slices.Contains(f.UnknownKinds, kind) {
		f.UnknownKinds = append(f.UnknownKinds, kind)
	}
}

// Count is how many different files of the kind the session holds.
func (f Found) Count(kind Kind) int {
	count := 0
	for _, loaded := range f.files {
		if loaded == kind || kind == Instructions && loaded == unknownKind {
			count++
		}
	}
	return count
}

// Only returns the files of one kind.
func (f Found) Only(kind Kind) Found {
	var only Found
	for loaded, of := range f.files {
		if of == kind || kind == Instructions && of == unknownKind {
			only.add(file{path: loaded, kind: of})
		}
	}
	return only
}

// LeftOut returns the files the choice leaves out.
func (f Found) LeftOut(keep Keep) Found {
	var out Found
	for loaded, kind := range f.files {
		if !keep.keeps(kind) {
			out.add(file{path: loaded, kind: kind})
		}
	}
	return out
}

// shownNames are the file names a reader may see, in the order they are shown.
// They say nothing about a person. Any other name could, so it is only counted.
var shownNames = []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "AGENTS.override.md", "GEMINI.md"}

// List names the files without their folders: "CLAUDE.md, 2 memory files". A
// memory file is counted, because its name says what it is about.
func (f Found) List() string { return f.list("instruction ", "memory ") }

// list is List with the words for files that are only counted when no other file
// is named beside them.
func (f Found) list(lone, loneMemory string) string {
	names := map[string]int{}
	others, memory := 0, f.Count(Memory)
	for loaded, kind := range f.files {
		name := path.Base(strings.ReplaceAll(loaded, `\`, "/"))
		switch {
		case kind == Memory:
		case slices.Contains(shownNames, name):
			names[name]++
		default:
			others++
		}
	}
	var parts []string
	for _, name := range shownNames {
		switch count := names[name]; count {
		case 0:
		case 1:
			parts = append(parts, name)
		default:
			parts = append(parts, fmt.Sprintf("%d %s files", count, name))
		}
	}
	if others > 0 {
		word := "other "
		if len(parts) == 0 && memory == 0 {
			word = lone
		}
		parts = append(parts, countOf(others, word))
	}
	if memory > 0 {
		word := "memory "
		if len(parts) == 0 {
			word = loneMemory
		}
		parts = append(parts, countOf(memory, word))
	}
	return strings.Join(parts, ", ")
}

func countOf(count int, word string) string {
	if count == 1 {
		return "1 " + word + "file"
	}
	return fmt.Sprintf("%d %sfiles", count, word)
}

// line is what a reader sees in the place of the files.
func (f Found) line() string {
	what := "instructions"
	switch {
	case f.Count(Instructions) > 0 && f.Count(Memory) > 0:
		what = "instructions and memory"
	case f.Count(Memory) > 0:
		what = "memory"
	}
	if list := f.list("", ""); list != "" {
		return what + " left out (" + list + ")"
	}
	return what + " left out"
}

// LeaveOut returns the entries with the files the choice leaves out replaced by
// one line that names their kind, and what the entries held. The given entries
// are not changed.
func LeaveOut(entries []schema.SessionEntry, keep Keep) ([]schema.SessionEntry, Found) {
	out := slices.Clone(entries)
	var found Found
	for i := range out {
		switch out[i].Harness {
		case schema.HarnessClaudeCode:
			if isAttachment(out[i]) {
				leaveOutOfAttachment(&out[i], keep, &found)
			} else {
				leaveOutOfReminder(&out[i], keep, &found)
			}
		case schema.HarnessOpenCode:
			leaveOutOfRead(&out[i], keep, &found)
		}
	}
	leaveOutOfCodex(out, keep, &found)
	keepNumbers(entries, out)
	slices.Sort(found.UnknownKinds)
	return out, found
}

// keepNumbers makes the rewritten entries fold into as many turns as the original
// ones. An entry of an older store has no reference of its own, and neighbours of
// one role that say the same become one turn. So a line that replaces one of them
// replaces them all, and a line that repeats its neighbour gets another word.
// Otherwise the turns after it would get other numbers.
func keepNumbers(entries, out []schema.SessionEntry) {
	before, first := -1, -1
	for i := range entries {
		if spoken(entries[i]) == "" || entries[i].SourceEntryRef != "" || entries[i].Provenance != nil {
			if spoken(entries[i]) != "" {
				before, first = -1, -1
			}
			continue
		}
		changed := spoken(out[i]) != spoken(entries[i])
		switch {
		case before < 0 || !sameSpeech(entries[before], entries[i]):
			if first = i; before >= 0 && changed && sameSpeech(out[before], out[i]) {
				out[i].ContentPreview = new(repeatedLine + *out[i].ContentPreview)
			}
		case spoken(out[i]) != spoken(out[first]):
			line := out[i].ContentPreview
			if !changed {
				line = out[first].ContentPreview
			} else if spoken(out[first]) != spoken(entries[first]) {
				line = new(*out[first].ContentPreview + ", " + *line)
			}
			for at := first; at <= i; at++ {
				if spoken(entries[at]) != "" {
					out[at].ContentPreview = line
				}
			}
		}
		before = i
	}
}

// repeatedLine starts a line that would repeat the one before it.
const repeatedLine = "more "

// sameSpeech is when two neighbours become one turn.
func sameSpeech(a, b schema.SessionEntry) bool {
	return a.Role == b.Role && spoken(a) == spoken(b)
}

func spoken(entry schema.SessionEntry) string {
	if entry.ContentPreview == nil {
		return ""
	}
	return strings.TrimSpace(*entry.ContentPreview)
}

// HoldsRequestCopy reports whether a line Peasant could not read is one in which
// Claude Code repeats its requests to the model, the loaded files among them.
func HoldsRequestCopy(harness schema.Harness, record schema.RetainedUnknownRecord) bool {
	return harness == schema.HarnessClaudeCode && strings.HasPrefix(record.Kind, "api-request")
}

// replace puts the line that names the left out files in the place of a text.
func replace(entry *schema.SessionEntry, files Found) {
	line := files.line()
	entry.ContentPreview = &line
}

// split parts the loaded files of one place by whether they stay.
func split(files []file, keep Keep) (out Found) {
	for _, loaded := range files {
		if !keep.keeps(loaded.kind) {
			out.add(loaded)
		}
	}
	return out
}

// blockEnd returns where the block at the start of a text ends. A harness writes
// the closing tag alone on its line, so a tag among the words of a person ends
// nothing. A file can hold both tags itself: a pair inside the block belongs to
// it, and so does everything up to a closing tag that nothing after the block
// opens.
func blockEnd(text, opening, closing string) (end int, closed bool) {
	depth, at, last := 0, 0, 0
	for line := range strings.Lines(text) {
		written := strings.TrimRight(line, " \t\r\n")
		switch {
		case written == closing:
			last = at + len(written)
			if depth--; depth <= 0 {
				depth, end = 0, last
			}
		case !strings.HasPrefix(written, opening):
		case end > 0 && depth == 0:
			return end, true
		case !strings.HasSuffix(written, closing):
			depth++
		case at == 0:
			end = len(written)
		}
		at += len(line)
	}
	if end == 0 {
		end = last
	}
	return end, end > 0
}

func text(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func document(value any) *string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return new(string(encoded))
}

func sortedKeys[V any](values map[string]V) []string { return slices.Sorted(maps.Keys(values)) }
