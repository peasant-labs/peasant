package ingest

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// A prompt a person types while the agent works is not always written as a user
// line. Claude Code can deliver it as an attachment line of the kind
// queued_command. It delivers its own notifications the same way, so a line of
// that kind says nothing about who wrote its text until its fields are read.
const (
	claudeAttachmentRecordKind  = "attachment"
	claudeQueuedCommandKind     = "queued_command"
	claudeQueuedPromptMode      = "prompt"
	claudeQueuedPersonOrigin    = "human"
	claudeQueuedNotificationTag = "task-notification"
	// claudeQueuedImageKind stands for an image of a delivered prompt. It is no
	// kind this build reads, so the image counts as a part that isn't shown.
	// Showing it needs entries of its own, which would renumber every later one,
	// and a link to a turn and a note on an entry name that number.
	claudeQueuedImageKind = "queued_image"
)

// claudeQueuedCommand is the attachment of a delivered queue text.
type claudeQueuedCommand struct {
	Type        string          `json:"type"`
	Prompt      json.RawMessage `json:"prompt"`
	CommandMode string          `json:"commandMode"`
	Origin      json.RawMessage `json:"origin"`
	SourceUUID  string          `json:"source_uuid"`
	IsMeta      bool            `json:"isMeta"`
}

// claudeQueuedAuthor says who wrote a delivered queue text.
type claudeQueuedAuthor int

const (
	// claudeQueuedUnnamed is a text whose author this build can't tell.
	claudeQueuedUnnamed claudeQueuedAuthor = iota
	claudeQueuedHarness
	claudeQueuedPerson
)

func claudeQueuedCommandOf(attachment json.RawMessage) (claudeQueuedCommand, bool) {
	var command claudeQueuedCommand
	err := json.Unmarshal(attachment, &command)
	return command, err == nil && command.Type == claudeQueuedCommandKind
}

// origin returns the kind of the origin, "" when there is none. It reports false
// for an origin of a shape this build doesn't know.
func (c claudeQueuedCommand) origin() (string, bool) {
	if len(c.Origin) == 0 || bytes.Equal(c.Origin, []byte("null")) {
		return "", true
	}
	var origin struct {
		Kind string `json:"kind"`
	}
	err := json.Unmarshal(c.Origin, &origin)
	return origin.Kind, err == nil && origin.Kind != ""
}

// author reads who wrote the text. A named person or a named notification is
// taken at its word. A line that names nobody is judged like a user line is: the
// harness marks its own with isMeta, or writes one of the shapes
// isSystemInjectedContent knows. Of those only a whole notification is surely the
// harness's, because a prompt can quote the others. Any other origin or mode names
// an author this build doesn't know. A text whose author stays unknown is never
// read as a person's.
func (c claudeQueuedCommand) author() claudeQueuedAuthor {
	origin, known := c.origin()
	switch {
	case c.IsMeta || origin == claudeQueuedNotificationTag || c.CommandMode == claudeQueuedNotificationTag:
		return claudeQueuedHarness
	case !known || c.CommandMode != "" && c.CommandMode != claudeQueuedPromptMode:
		return claudeQueuedUnnamed
	case origin == claudeQueuedPersonOrigin:
		return claudeQueuedPerson
	case origin != "":
		return claudeQueuedUnnamed
	case isClaudeQueuedNotification(claudePromptText(c.Prompt)):
		return claudeQueuedHarness
	case isSystemInjectedContent(claudePromptText(c.Prompt)):
		return claudeQueuedUnnamed
	}
	return claudeQueuedPerson
}

// content returns the prompt as the content of a user message. It reports false
// for a prompt without anything in it and for one no user message can have.
func (c claudeQueuedCommand) content() (json.RawMessage, bool) {
	var text string
	if json.Unmarshal(c.Prompt, &text) == nil {
		return c.Prompt, strings.TrimSpace(text) != ""
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(c.Prompt, &blocks) != nil || len(blocks) == 0 {
		return nil, false
	}
	for i, block := range blocks {
		switch kind := jsonString(block, "type"); {
		case kind == imagePartType:
			blocks[i] = map[string]json.RawMessage{"type": json.RawMessage(`"` + claudeQueuedImageKind + `"`)}
		case kind != claudeContentBlockText && slices.Contains(captureContentBlockKinds(HarnessClaudeCode), kind):
			return nil, false
		}
	}
	encoded, err := json.Marshal(blocks)
	return encoded, err == nil
}

// claudeTypedPrompts returns the attachment lines of a transcript that deliver a
// person's prompt, by line number, each as the user line it stands for. Every
// reader of the transcript that counts or shows user messages reads that line
// instead. An attachment whose prompt is a user line too is not among them.
func claudeTypedPrompts(transcript []byte) map[int][]byte {
	name := []byte(`"` + claudeQueuedCommandKind + `"`)
	if !bytes.Contains(transcript, name) {
		return nil
	}
	typed := make(map[int][]byte)
	lines := bytes.Split(transcript, []byte("\n"))
	var ids map[string]int
	for i, line := range lines {
		if !bytes.Contains(line, name) {
			continue
		}
		record, command, ok := claudeTypedPromptRecord(line)
		if !ok {
			continue
		}
		if ids == nil && command.SourceUUID != "" {
			ids = claudeLineIDs(lines)
		}
		if !claudePromptHasUserLine(lines, ids, i, command) {
			typed[i+1] = record
		}
	}
	return typed
}

// claudeTypedPromptRecord writes an attachment line that delivers a person's
// prompt as the user line it stands for: the same id, parent and time, with the
// prompt as its message.
func claudeTypedPromptRecord(raw []byte) ([]byte, claudeQueuedCommand, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || jsonString(fields, "type") != claudeAttachmentRecordKind {
		return nil, claudeQueuedCommand{}, false
	}
	var isMeta bool
	if raw := fields["isMeta"]; len(raw) > 0 && (json.Unmarshal(raw, &isMeta) != nil || isMeta) {
		return nil, claudeQueuedCommand{}, false
	}
	command, ok := claudeQueuedCommandOf(fields["attachment"])
	if !ok || command.author() != claudeQueuedPerson {
		return nil, command, false
	}
	content, ok := command.content()
	if !ok {
		return nil, command, false
	}
	message, err := json.Marshal(map[string]json.RawMessage{"role": json.RawMessage(`"` + RoleUser.String() + `"`), "content": content})
	if err != nil {
		return nil, command, false
	}
	delete(fields, "attachment")
	delete(fields, "content")
	fields["type"], fields["message"] = json.RawMessage(`"`+claudeRecordTypeUser.String()+`"`), message
	record, err := json.Marshal(fields)
	if err != nil {
		return nil, command, false
	}
	// A prompt the strict reader refuses would cost the whole transcript. It
	// stays the attachment it is.
	readable, _, _, err := prepareUnknownJSONL(HarnessClaudeCode, record, 1, nil)
	if err == nil {
		_, err = claudeCaptureRecordValidator(readable)
	}
	return record, command, err == nil
}

// claudePromptHasUserLine reports whether a prompt that an attachment delivers
// is written as a user line as well: one with the id the attachment names as its
// source, or one with the same text and no reply between the two. The same words
// after a reply were typed again.
func claudePromptHasUserLine(lines [][]byte, ids map[string]int, at int, command claudeQueuedCommand) bool {
	if id := command.SourceUUID; id != "" {
		if source, found := ids[id]; found && claudeUserLine(lines[source]).UUID == id {
			return true
		}
	}
	text := claudePromptText(command.Prompt)
	if text == "" {
		return false
	}
	for _, step := range []int{-1, 1} {
		for i := at + step; i >= 0 && i < len(lines) && !claudeLineKindIs(lines[i], claudeRecordTypeAssistant); i += step {
			line := claudeUserLine(lines[i])
			if (claudeDeliveredText{text: claudePromptText(line.Message.Content)}).holds(text) {
				return true
			}
		}
	}
	return false
}

// claudeLineIDs finds the lines by their ids without decoding them. A text can
// hold what looks like an id, so the line found has to be checked.
func claudeLineIDs(lines [][]byte) map[string]int {
	ids := make(map[string]int)
	field := []byte(`"uuid":"`)
	for i, line := range lines {
		for rest := line; ; {
			at := bytes.Index(rest, field)
			if at < 0 {
				break
			}
			rest = rest[at+len(field):]
			if end := bytes.IndexByte(rest, '"'); end >= 0 {
				ids[string(rest[:end])] = i
			}
		}
	}
	return ids
}

// claudeUserLine decodes a line a person's message can be in, and returns an
// empty one for any other.
func claudeUserLine(raw []byte) claudeIndexLine {
	if !claudeLineKindIs(raw, claudeRecordTypeUser) && !claudeLineKindIs(raw, claudeRecordTypeHuman) {
		return claudeIndexLine{}
	}
	var line claudeIndexLine
	if json.Unmarshal(raw, &line) != nil || line.IsMeta || line.IsCompactSummary {
		return claudeIndexLine{}
	}
	return line
}

func claudeLineKindIs(raw []byte, kind claudeRecordType) bool {
	return bytes.Contains(raw, []byte(`"`+kind.String()+`"`)) && claudeLineKind(raw) == kind.String()
}
