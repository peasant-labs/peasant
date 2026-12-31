package loadedfiles

import (
	"encoding/json"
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
	reminderFilesHeading  = "# claudeMd"
	reminderMemoryMeaning = "memory"
)

// instructionFileKinds are the kinds Claude Code gives instruction files. A
// memory file has a kind that ends in "Mem", such as AutoMem.
var instructionFileKinds = []string{"User", "Project", "Local", "Managed"}

// knownAttachmentKinds are the attachment kinds that hold no loaded file. A kind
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
func leaveOutOfAttachment(entry *schema.SessionEntry, keep Keep, found *Found) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(*entry.Extra), &fields) != nil {
		return
	}
	var attachment map[string]json.RawMessage
	if json.Unmarshal(fields[attachmentPart], &attachment) != nil || attachment == nil {
		attachment = fields
	}
	kind := text(attachment["type"])
	if kind == "" {
		kind = text(fields["attachmentType"])
	}
	if kind == "" || slices.Contains(knownAttachmentKinds, kind) {
		return
	}
	rest := claudeAttachment{Type: kind}
	files, stay := attachedFiles(kind, attachment, keep)
	if files == nil {
		found.unknown(shownKind(kind))
		if !keep.all() {
			entry.Extra = document(claudeLine{Attachment: rest})
		}
		return
	}
	found.add(files...)
	out := split(files, keep)
	if len(out.files) == 0 {
		return
	}
	rest.Files = stay
	entry.Extra = document(claudeLine{Attachment: rest})
	replace(entry, out)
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
	if len(kind) > maxShownKindLength || strings.ContainsFunc(kind, odd) {
		return "unnamed"
	}
	return kind
}

// leaveOutOfReminder handles a message that starts with system reminders. Older
// versions of Claude Code put the files there, before the words of the person,
// which stay.
func leaveOutOfReminder(entry *schema.SessionEntry, keep Keep, found *Found) {
	if entry.ContentPreview == nil || entry.Role != schema.RoleUser && entry.Role != schema.RoleSystem {
		return
	}
	rest := strings.TrimLeft(*entry.ContentPreview, " \t\r\n")
	var kept []string
	changed := false
	for strings.HasPrefix(rest, reminderOpen) {
		reminder, after, closed := cutReminder(rest)
		if !closed {
			break
		}
		rest = strings.TrimLeft(after, " \t\r\n")
		files := reminderFiles(reminder)
		found.add(files...)
		if out := split(files, keep); len(out.files) > 0 {
			// One reminder is one text, so it goes as a whole.
			all := Found{}
			all.add(files...)
			reminder, changed = all.line(), true
		}
		kept = append(kept, reminder)
	}
	if !changed {
		return
	}
	if rest != "" {
		kept = append(kept, rest)
	}
	entry.ContentPreview = new(strings.Join(kept, "\n\n"))
}

// cutReminder cuts the first reminder off. A file can hold the closing tag
// itself, so a second closing tag that no reminder opens still belongs to it.
func cutReminder(message string) (reminder, after string, closed bool) {
	end := strings.Index(message, reminderClose)
	if end < 0 {
		return "", "", false
	}
	end += len(reminderClose)
	for {
		next := strings.Index(message[end:], reminderClose)
		opens := strings.Index(message[end:], reminderOpen)
		if next < 0 || opens >= 0 && opens < next {
			return message[:end], message[end:], true
		}
		end += next + len(reminderClose)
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
	if len(files) == 0 && strings.Contains(reminder, "\n"+reminderFilesHeading+"\n") {
		return []file{{path: reminderFilesHeading, kind: unknownKind}}
	}
	return files
}

func isWholePath(name string) bool {
	return strings.HasPrefix(name, "/") || strings.HasPrefix(name, "~") || len(name) > 2 && name[1] == ':' && (name[2] == '\\' || name[2] == '/')
}
