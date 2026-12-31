package loadedfiles

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// Claude Code writes the files it loads as an attachment line of the kind
// "instructions". Each file names its kind, and a field beside the attachment
// repeats the text as the model saw it.
const (
	attachmentPart        = "attachment"
	instructionsKind      = "instructions"
	nestedMemoryKind      = "nested_memory"
	relevantMemoriesKind  = "relevant_memories"
	sessionMemoryKind     = "current_session_memory"
	memoryFileKindSuffix  = "Mem"
	maxShownKindLength    = 64
	reminderOpen          = "<system-reminder>"
	reminderClose         = "</system-reminder>"
	reminderFileOpen      = "Contents of "
	reminderFilesHeading  = "# " + instructionsField
	reminderMemoryMeaning = "memory"
	instructionsField     = "claudeMd"
	blank                 = " \t\r\n"
	quotes                = "\"'`"
)

// contextKinds are the kinds whose text Claude Code writes itself, and into which
// it can put the files.
var contextKinds = []string{"prompt_snapshot", "session_context"}

// copyKinds are the kinds in which Claude Code writes the text of a file into the
// session by itself: when a file it read has changed, and when a person mentions
// or selects one. What the agent does with a tool is not among them.
var copyKinds = []string{"already_read_file", "edited_text_file", "file", "selected_lines_in_ide"}

// The folders Claude Code loads instruction and memory files from, beside the
// files it loads by their name.
const (
	claudeProjects    = "/.claude/projects/"
	claudeMemory      = "/memory/"
	claudeAgentMemory = "/.claude/agent-memory"
	claudeRules       = "/.claude/rules/"
	memoryIndexName   = "MEMORY.md"
	memoryHeadingLine = "## " + memoryIndexName
	memoryIsEmpty     = "Your " + memoryIndexName + " is currently empty."
)

// instructionFileKinds are the kinds Claude Code gives instruction files. A
// memory file has a kind that ends in "Mem", such as AutoMem.
var instructionFileKinds = []string{"User", "Project", "Local", "Managed"}

// knownAttachmentKinds are the attachment kinds that are not made for loaded files. A kind
// that is not among them may be a new form of the files, so its content does not
// leave this computer until somebody looks at it and adds it here.
var knownAttachmentKinds = []string{
	"agent_listing_delta", "agent_mention", "already_read_file", "async_hook_response",
	"auto_mode", "auto_mode_exit", "budget_usd", "command_permissions",
	"compact_file_reference", "compaction_reminder", "context_efficiency",
	"critical_system_reminder", "date", "date_change", "deferred_tools_delta",
	"diagnostics", "directory", "dynamic_skill", "edited_image_file", "edited_text_file",
	"environment", "file", "hook_additional_context", "hook_blocking_error",
	"hook_cancelled", "hook_error_during_execution", "hook_non_blocking_error",
	"hook_permission_decision", "hook_stopped_continuation", "hook_success",
	"hook_system_message", "image", "invoked_skills", "max_turns_reached",
	"mcp_instructions_delta", "mcp_resource", "model", "opened_file_in_ide",
	"output_style", "output_token_usage", "pdf_reference", "plan_file_reference",
	"plan_mode", "plan_mode_exit", "plan_mode_reentry", "prompt_snapshot",
	"queued_command", "remote_session_change", "selected_lines_in_ide",
	"session_context", "skill_discovery", "skill_listing", "structured_output",
	"task_reminder", "task_status", "team_context", "teammate_mailbox", "todo",
	"todo_reminder", "token_usage", "total_tokens_reminder", "ultra_effort_enter",
	"ultra_effort_exit", "ultrathink_effort", "verify_plan_reminder",
}

type claudeFile struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

// claudeLine is what stays of an attachment line whose files are left out.
type claudeLine struct {
	Attachment claudeAttachment `json:"attachment"`
}

type claudeAttachment struct {
	Type  string            `json:"type"`
	Files []json.RawMessage `json:"files,omitempty"`
}

func isAttachment(entry schema.SessionEntry) bool {
	return entry.PartType != nil && *entry.PartType == attachmentPart && entry.Extra != nil
}

// leaveOutOfAttachment handles one attachment line. What stays of it is written
// anew from the fields known here, so a field that repeats the text goes too.
func leaveOutOfAttachment(entry *schema.SessionEntry, keep Keep, loaded map[string]Kind, found *Found) {
	kind, attachment, line := readAttachment(*entry.Extra)
	var (
		files []file
		stay  []json.RawMessage
	)
	known := slices.Contains(knownAttachmentKinds, kind)
	copied, isCopy := copiedFile(kind, attachment, loaded)
	if isCopy {
		files = []file{copied}
	} else if known {
		if files = filesWithin(kind, line); len(files) == 0 {
			return
		}
	} else {
		files, stay = attachedFiles(kind, attachment, keep)
	}
	rest := claudeAttachment{Type: shownKind(kind)}
	if files == nil {
		found.unknown(rest.Type)
		if !keep.all() {
			entry.Extra = document(claudeLine{Attachment: rest})
		}
		return
	}
	out := split(files, keep)
	if len(out.files) == 0 {
		found.add(files...)
		return
	}
	if known && !isCopy {
		// The files are inside one text, so it goes as a whole.
		found.addText(files)
		out.add(files...)
	} else {
		found.add(files...)
	}
	rest.Files = stay
	entry.Extra = document(claudeLine{Attachment: rest})
	replace(entry, out)
}

// readAttachment returns the kind of an attachment line, its attachment and the
// whole line. The line itself is the attachment when it names none. An attachment
// that is not an object has no kind, whatever stands beside it.
func readAttachment(extra string) (kind string, attachment, line map[string]json.RawMessage) {
	if json.Unmarshal([]byte(extra), &line) != nil || line == nil {
		return "", nil, nil
	}
	raw, nested := line[attachmentPart]
	if !nested {
		return text(line["attachmentType"]), line, line
	}
	if json.Unmarshal(raw, &attachment) != nil || attachment == nil {
		return "", nil, line
	}
	return text(attachment["type"]), attachment, line
}

// claudeLoaded returns the files that Claude Code says it loaded.
func claudeLoaded(entries []schema.SessionEntry) map[string]Kind {
	loaded := map[string]Kind{}
	for _, entry := range entries {
		if entry.Harness != schema.HarnessClaudeCode || !isAttachment(entry) {
			continue
		}
		if kind, attachment, _ := readAttachment(*entry.Extra); !slices.Contains(knownAttachmentKinds, kind) {
			files, _ := attachedFiles(kind, attachment, Keep{})
			for _, one := range files {
				loaded[one.path] = one.kind
			}
		}
	}
	return loaded
}

// copiedFile returns the loaded file of which a line holds a copy. The line names
// the file, so its path tells.
func copiedFile(kind string, attachment map[string]json.RawMessage, loaded map[string]Kind) (copied file, is bool) {
	if !slices.Contains(copyKinds, kind) {
		return file{}, false
	}
	copied.path = text(attachment["filename"])
	if copied.kind, is = loaded[copied.path]; is {
		return copied, true
	}
	copied.kind, is = kindOfPath(copied.path)
	return copied, is
}

func kindOfPath(name string) (kind Kind, is bool) {
	name = strings.ReplaceAll(name, `\`, "/")
	_, project, inProject := strings.Cut(name, claudeProjects)
	switch {
	case inProject && strings.Contains(project, claudeMemory), strings.Contains(name, claudeAgentMemory):
		return Memory, true
	case strings.Contains(name, claudeRules), slices.Contains(shownNames, path.Base(name)):
		return Instructions, true
	}
	return unknownKind, false
}

// memoryIndex returns the memory file a system prompt holds under its heading.
func memoryIndex(prompt string) []file {
	_, below, found := strings.Cut("\n"+prompt, "\n"+memoryHeadingLine+"\n")
	if below = strings.TrimSpace(below); !found || below == "" || strings.HasPrefix(below, memoryIsEmpty) {
		return nil
	}
	return []file{{path: memoryIndexName, kind: Memory}}
}

// filesWithin returns the files inside a line of a kind that usually holds none.
// Claude Code gives them a field of their own, and writes them into the text of
// the context and of the system prompt as it does into a reminder.
func filesWithin(kind string, line map[string]json.RawMessage) []file {
	var files []file
	var look func(value any)
	look = func(value any) {
		switch value := value.(type) {
		case string:
			if slices.Contains(contextKinds, kind) {
				files = append(files, reminderFiles(value)...)
				files = append(files, memoryIndex(value)...)
			}
		case []any:
			for _, inner := range value {
				look(inner)
			}
		case map[string]any:
			for name, inner := range value {
				if name != instructionsField || inner == nil || inner == "" {
					look(inner)
					continue
				}
				written, _ := inner.(string)
				named := reminderFiles(written)
				if len(named) == 0 {
					named = []file{{path: instructionsField, kind: unknownKind}}
				}
				files = append(files, named...)
			}
		}
	}
	for name, raw := range line {
		var value any
		if json.Unmarshal(raw, &value) == nil {
			look(map[string]any{name: value})
		}
	}
	// The name of the field says less than the files found in another place.
	if named := slices.DeleteFunc(slices.Clone(files), func(f file) bool { return f.kind == unknownKind }); len(named) > 0 {
		return named
	}
	return files
}

// attachedFiles returns the files an attachment holds and the ones among them
// that stay. It returns no files for a kind this build does not know, and one of
// an unknown kind for a known attachment whose content it cannot read.
func attachedFiles(kind string, attachment map[string]json.RawMessage, keep Keep) (files []file, stay []json.RawMessage) {
	unread := []file{{path: kind, kind: unknownKind}}
	switch kind {
	case instructionsKind:
		var listed []json.RawMessage
		if json.Unmarshal(attachment["files"], &listed) != nil {
			return unread, nil
		}
		for _, raw := range listed {
			var loaded claudeFile
			if json.Unmarshal(raw, &loaded) != nil {
				return unread, nil
			}
			files = append(files, file{path: loaded.Path, kind: claudeKind(loaded.Type)})
			if keep.keeps(claudeKind(loaded.Type)) {
				stay = append(stay, raw)
			}
		}
		if len(files) == 0 {
			return unread, nil
		}
		return files, stay
	case nestedMemoryKind:
		var content claudeFile
		if json.Unmarshal(attachment["content"], &content) != nil {
			return []file{{path: text(attachment["path"]), kind: unknownKind}}, nil
		}
		return []file{{path: text(attachment["path"]), kind: claudeKind(content.Type)}}, nil
	case relevantMemoriesKind:
		var memories []claudeFile
		if json.Unmarshal(attachment["memories"], &memories) != nil || len(memories) == 0 {
			return []file{{path: kind, kind: Memory}}, nil
		}
		for _, memory := range memories {
			files = append(files, file{path: memory.Path, kind: Memory})
		}
		return files, nil
	case sessionMemoryKind:
		return []file{{path: text(attachment["path"]), kind: Memory}}, nil
	}
	return nil, nil
}

func claudeKind(raw string) Kind {
	switch {
	case slices.Contains(instructionFileKinds, raw):
		return Instructions
	case strings.HasSuffix(raw, memoryFileKindSuffix):
		return Memory
	}
	return unknownKind
}

// shownKind is a kind as a person may read it. The harness chose the word, so
// one that does not look like a kind is not shown.
func shownKind(kind string) string {
	odd := func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-'
	}
	if kind == "" || len(kind) > maxShownKindLength || strings.ContainsFunc(kind, odd) {
		return "unnamed"
	}
	return kind
}

// leaveOutOfReminder handles a message that starts or ends with system reminders.
// Older versions of Claude Code put the files there, beside the words of the
// person, which stay. A reminder between those words was pasted.
func leaveOutOfReminder(entry *schema.SessionEntry, keep Keep, found *Found) {
	if entry.ContentPreview == nil || entry.Role != schema.RoleUser && entry.Role != schema.RoleSystem || !strings.Contains(*entry.ContentPreview, reminderOpen) {
		return
	}
	before, words := cutReminders(strings.TrimLeft(*entry.ContentPreview, blank))
	words, after := cutLastReminders(words)
	changed := false
	leaveOut := func(reminders []string) {
		for i, reminder := range reminders {
			files := reminderFiles(reminder)
			if out := split(files, keep); len(out.files) == 0 {
				found.add(files...)
				continue
			}
			// One reminder is one text, so it goes as a whole.
			found.addText(files)
			var all Found
			all.add(files...)
			reminders[i], changed = all.line(), true
		}
	}
	leaveOut(before)
	leaveOut(after)
	if !changed {
		return
	}
	parts := before
	if words != "" {
		parts = append(parts, words)
	}
	entry.ContentPreview = new(strings.Join(append(parts, after...), "\n\n"))
}

// cutReminders cuts the reminders off the start of a message.
func cutReminders(message string) (reminders []string, rest string) {
	rest = message
	for strings.HasPrefix(rest, reminderOpen) {
		end, closed := blockEnd(rest, reminderOpen, reminderClose)
		if !closed {
			if len(reminderFiles(rest)) == 0 {
				break
			}
			// The files go, also when nothing says where they end.
			end = len(rest)
		}
		reminders = append(reminders, rest[:end])
		rest = strings.TrimLeft(rest[end:], blank)
	}
	return reminders, rest
}

// cutLastReminders cuts the reminders off the end of a message when they hold
// files.
func cutLastReminders(message string) (rest string, reminders []string) {
	if !strings.HasSuffix(strings.TrimRight(message, blank), "\n"+reminderClose) {
		return message, nil
	}
	for start := 0; ; {
		next := strings.Index(message[start:], "\n"+reminderOpen)
		if next < 0 {
			return message, nil
		}
		start += next + 1
		last, after := cutReminders(message[start:])
		if after == "" {
			if slices.ContainsFunc(last, func(reminder string) bool { return len(reminderFiles(reminder)) > 0 }) {
				return strings.TrimRight(message[:start], blank), last
			}
			return message, nil
		}
		// Words follow this one, so it is among them. Look behind it.
		if len(last) > 0 {
			start = len(message) - len(after) - 1
		}
	}
}

// reminderFiles returns the files a reminder names. Each starts with a line such
// as "Contents of /a/CLAUDE.md (project instructions):".
func reminderFiles(reminder string) []file {
	var files []file
	for line := range strings.Lines(reminder) {
		named, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), reminderFileOpen)
		if !ok {
			continue
		}
		if named, ok = strings.CutSuffix(named, ":"); !ok || !isWholePath(named) {
			continue
		}
		kind := Instructions
		if at := strings.LastIndex(named, " ("); at >= 0 && strings.HasSuffix(named, ")") {
			if strings.Contains(named[at:], reminderMemoryMeaning) {
				kind = Memory
			}
			named = named[:at]
		}
		files = append(files, file{path: named, kind: kind})
	}
	if len(files) == 0 && strings.Contains("\n"+reminder, "\n"+reminderFilesHeading+"\n") {
		return []file{{path: reminderFilesHeading, kind: unknownKind}}
	}
	return files
}

func isWholePath(name string) bool {
	return strings.HasPrefix(name, "/") || strings.HasPrefix(name, "~") || len(name) > 2 && name[1] == ':' && (name[2] == '\\' || name[2] == '/')
}
