package loadedfiles

import (
	"cmp"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// Content is the text of one loaded file, for the person who decides about it. It
// stays on this computer.
type Content struct {
	// Kind is Instructions or Memory. A file of a kind this build does not know
	// counts as an instruction file.
	Kind Kind
	// Name is a file name without its folders, or "" for a name that could say
	// something about a person.
	Name string
	// Text is what the harness loaded, as it is stored.
	Text string
	// Entry is the index of the entry that holds it.
	Entry int
}

// Names returns the file names a reader may see, one for each file that has one.
func (f Found) Names() []string {
	names := []string{}
	for loaded := range f.files {
		if name := shownName(loaded); name != "" && f.files[loaded].kind != Memory {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return slices.Index(shownNames, a) - slices.Index(shownNames, b) })
	return names
}

func shownName(loaded string) string {
	name := path.Base(strings.ReplaceAll(loaded, `\`, "/"))
	if slices.Contains(shownNames, name) {
		return name
	}
	return ""
}

// Contents returns the text of every loaded file in the entries. It finds the
// files where LeaveOut does. Where files cannot be told apart they are one text.
func Contents(entries []schema.SessionEntry) (contents []Content) {
	loaded := claudeLoaded(entries)
	var recorded []agentsState
	for _, entry := range entries {
		recorded = append(recorded, recordedAgents(entry)...)
	}
	framed := false
	for _, entry := range entries {
		add := func(loaded file, text string) {
			kind, name := loaded.kind, shownName(loaded.path)
			if kind == Memory {
				name = ""
			} else {
				kind = Instructions
			}
			one := Content{Kind: kind, Name: name, Text: strings.Trim(text, blank), Entry: entry.EntryIndex}
			if one.Text != "" && !slices.Contains(contents, one) {
				contents = append(contents, one)
			}
		}
		switch entry.Harness {
		case schema.HarnessClaudeCode:
			if isAttachment(entry) {
				attachmentContents(entry, loaded, add)
			} else {
				reminderContents(entry, add)
			}
		case schema.HarnessOpenCode:
			if start, files, ok := filesOfRead(entry); ok {
				sections((*entry.ToolOutput)[start:], openCodeFile, files, add)
			}
		case schema.HarnessCodex:
			for _, frame := range codexFrames(entry, recorded) {
				framed = framed || frame.file.kind == Instructions
				add(frame.file, frame.text)
			}
		}
	}
	if framed {
		return contents
	}
	// Codex recorded the files, and no message holds them.
	for _, entry := range entries {
		for _, state := range recordedAgents(entry) {
			if text := strings.TrimSpace(state.Text); text != "" {
				contents = append(contents, Content{Kind: Instructions, Name: agentsName, Text: text, Entry: entry.EntryIndex})
			}
		}
	}
	return contents
}

func attachmentContents(entry schema.SessionEntry, loaded map[string]Kind, add func(file, string)) {
	kind, attachment, line := readAttachment(*entry.Extra)
	// The attachment as it is recorded, for a form this build does not know.
	whole := func() string {
		if written := document(attachment); written != nil {
			return *written
		}
		return *entry.Extra
	}
	if copied, is := copiedFile(kind, attachment, loaded); is {
		add(copied, cmp.Or(written(attachment["snippet"]), written(attachment["content"]), whole()))
		return
	}
	if slices.Contains(knownAttachmentKinds, kind) {
		if files := filesWithin(kind, line); len(files) > 0 {
			withinContents(kind, line, files, add)
		}
		return
	}
	files, _ := attachedFiles(kind, attachment, Keep{})
	var listed []json.RawMessage
	switch kind {
	case instructionsKind:
		_ = json.Unmarshal(attachment["files"], &listed)
	case relevantMemoriesKind:
		_ = json.Unmarshal(attachment["memories"], &listed)
	}
	if len(files) == 0 {
		return
	}
	if len(listed) != len(files) {
		add(files[0], cmp.Or(written(attachment["content"]), whole()))
		return
	}
	for i, raw := range listed {
		add(files[i], cmp.Or(written(raw), string(raw)))
	}
}

// written returns the text of a file in the forms Claude Code records it: the text
// itself, or an object that holds it as its content, at some depth.
func written(raw json.RawMessage) string {
	if said := text(raw); said != "" {
		return said
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil {
		return ""
	}
	for _, name := range []string{"content", "file"} {
		if said := written(members[name]); said != "" {
			return said
		}
	}
	return ""
}

// withinContents adds the files inside a line of a kind that usually holds none.
func withinContents(kind string, line map[string]json.RawMessage, files []file, add func(file, string)) {
	found := false
	var look func(value any)
	look = func(value any) {
		switch value := value.(type) {
		case string:
			if named := reminderFiles(value); len(named) > 0 {
				found = true
				sections(value, reminderFile, named, add)
			} else if index := memoryIndex(value); len(index) > 0 && slices.Contains(contextKinds, kind) {
				found = true
				_, below, _ := strings.Cut("\n"+value, "\n"+memoryHeadingLine+"\n")
				add(index[0], below)
			}
		case []any:
			for _, inner := range value {
				look(inner)
			}
		case map[string]any:
			for _, name := range sortedKeys(value) {
				look(value[name])
			}
		}
	}
	for _, name := range sortedKeys(line) {
		var value any
		if json.Unmarshal(line[name], &value) == nil {
			look(value)
		}
	}
	if !found {
		// They are there in a form this build does not know.
		if written := document(line); written != nil {
			add(files[0], *written)
		}
	}
}

func reminderContents(entry schema.SessionEntry, add func(file, string)) {
	if entry.ContentPreview == nil || entry.Role != schema.RoleUser && entry.Role != schema.RoleSystem || !strings.Contains(*entry.ContentPreview, reminderOpen) {
		return
	}
	before, words := cutReminders(strings.TrimLeft(*entry.ContentPreview, blank))
	_, after := cutLastReminders(words)
	for _, reminder := range append(before, after...) {
		if files := reminderFiles(reminder); len(files) > 0 {
			sections(reminder, reminderFile, files, add)
		}
	}
}

func reminderFile(line string) bool {
	files := reminderFiles(line)
	return len(files) == 1 && strings.HasPrefix(line, reminderFileOpen)
}

func openCodeFile(line string) bool { return strings.HasPrefix(line, openCodeFileMarker) }

// sections adds the files of a text in which a line stands before each of them.
// When the lines do not fit the files, the whole text is the first one.
func sections(text string, heading func(line string) bool, files []file, add func(file, string)) {
	var parts []string
	for line := range strings.Lines(text) {
		if heading(line) {
			parts = append(parts, "")
		} else if len(parts) > 0 {
			parts[len(parts)-1] += line
		}
	}
	if len(parts) != len(files) {
		add(files[0], text)
		return
	}
	// The tag that closes the text is no part of the last file.
	last := strings.TrimRight(parts[len(parts)-1], blank)
	parts[len(parts)-1] = strings.TrimSuffix(last, reminderClose)
	for i, part := range parts {
		if strings.Trim(part, blank) == "" {
			add(files[i], text) // the file is there, and its text in a form not known
			continue
		}
		add(files[i], part)
	}
}
