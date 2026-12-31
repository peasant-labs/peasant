package ingest

import (
	"bytes"
	"encoding/json"
	"maps"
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
	Prompt      json.RawMessage
	CommandMode string
	Origin      json.RawMessage
	SourceUUID  string
	IsMeta      bool
	// unclear is set when a field that says who wrote the text has a type this
	// build doesn't know.
	unclear bool
}

// claudeQueuedAuthor says who wrote a delivered queue text.
type claudeQueuedAuthor int

const (
	// claudeQueuedUnnamed is a text whose author this build can't tell.
	claudeQueuedUnnamed claudeQueuedAuthor = iota
	claudeQueuedHarness
	claudeQueuedPerson
)

// claudeQueuedCommandOf reads an attachment of the kind queued_command, and
// reports false for any other. Each field is read alone, so one of a new type
// doesn't hide the text beside it.
func claudeQueuedCommandOf(attachment json.RawMessage) (claudeQueuedCommand, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(attachment, &fields) != nil || jsonString(fields, "type") != claudeQueuedCommandKind {
		return claudeQueuedCommand{}, false
	}
	command := claudeQueuedCommand{Prompt: fields["prompt"], Origin: fields["origin"], SourceUUID: jsonString(fields, "source_uuid")}
	command.unclear = !readClaudeField(fields["commandMode"], &command.CommandMode) || !readClaudeField(fields["isMeta"], &command.IsMeta)
	return command, true
}

// readClaudeField decodes an optional field, and reports false for one of
// another type.
func readClaudeField(raw json.RawMessage, value any) bool {
	return len(raw) == 0 || json.Unmarshal(raw, value) == nil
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
	case !known || c.unclear || c.CommandMode != "" && c.CommandMode != claudeQueuedPromptMode:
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

// claudeDeliveredPrompts are the attachment lines of a transcript that deliver a
// queued text the harness did not write, by line number.
type claudeDeliveredPrompts struct {
	// typed holds a person's prompt as the user line it stands for. Every reader
	// of the transcript that counts or shows user messages reads that line
	// instead.
	typed map[int][]byte
	// unread holds what no reader of the session would see: a text whose author
	// this build can't tell, or one that names a user line with another text as
	// its source. It is the payload of the unread part that marks the session
	// partial.
	unread map[int]json.RawMessage
}

// claudePromptsDelivered sorts the queued_command attachments of a transcript.
// One whose prompt a user line shows in full is in neither map, and neither is
// one without any prompt.
func claudePromptsDelivered(transcript []byte) claudeDeliveredPrompts {
	name := []byte(`"` + claudeQueuedCommandKind + `"`)
	delivered := claudeDeliveredPrompts{typed: map[int][]byte{}, unread: map[int]json.RawMessage{}}
	if !bytes.Contains(transcript, name) {
		return delivered
	}
	lines := bytes.Split(transcript, []byte("\n"))
	var ids map[string]int
	for i, line := range lines {
		if !bytes.Contains(line, name) {
			continue
		}
		fields, command, ok := claudeQueuedLine(line)
		if !ok || command.author() == claudeQueuedHarness || !command.hasPrompt() {
			continue
		}
		if ids == nil && command.SourceUUID != "" {
			ids = claudeLineIDs(lines)
		}
		repeated, shown := claudePromptUserLine(lines, ids, i, command)
		if shown {
			continue
		}
		if !repeated && command.author() == claudeQueuedPerson {
			if record, ok := claudeTypedPromptRecord(fields, command); ok {
				delivered.typed[i+1] = record
				continue
			}
		}
		delivered.unread[i+1] = command.unreadPayload()
	}
	return delivered
}

// claudeQueuedLine decodes an attachment line that delivers a queued text. A
// line marked isMeta is the harness's, whatever its attachment says.
func claudeQueuedLine(raw []byte) (map[string]json.RawMessage, claudeQueuedCommand, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || jsonString(fields, "type") != claudeAttachmentRecordKind {
		return nil, claudeQueuedCommand{}, false
	}
	command, ok := claudeQueuedCommandOf(fields["attachment"])
	var isMeta bool
	if raw := fields["isMeta"]; len(raw) > 0 && json.Unmarshal(raw, &isMeta) == nil && isMeta {
		command.IsMeta = true
	}
	return fields, command, ok
}

// claudePromptBlocks returns the blocks of a prompt that is a list of them.
func claudePromptBlocks(content json.RawMessage) ([]map[string]json.RawMessage, bool) {
	var blocks []map[string]json.RawMessage
	err := json.Unmarshal(content, &blocks)
	return blocks, err == nil && blocks != nil
}

// hasPrompt reports whether there is anything in the prompt. A shape this build
// doesn't know counts as something.
func (c claudeQueuedCommand) hasPrompt() bool {
	if len(c.Prompt) == 0 || bytes.Equal(c.Prompt, []byte("null")) {
		return false
	}
	var text string
	if json.Unmarshal(c.Prompt, &text) == nil {
		return strings.TrimSpace(text) != ""
	}
	if blocks, ok := claudePromptBlocks(c.Prompt); ok {
		return slices.ContainsFunc(blocks, func(block map[string]json.RawMessage) bool {
			var text string
			return jsonString(block, "type") != claudeContentBlockText || json.Unmarshal(block["text"], &text) != nil || strings.TrimSpace(text) != ""
		})
	}
	return true
}

// unreadPayload is what is kept of a delivered text no reader sees: the text,
// and of its blocks what is kept of any unread one.
func (c claudeQueuedCommand) unreadPayload() json.RawMessage {
	kept := map[string]json.RawMessage{"type": json.RawMessage(`"` + claudeQueuedCommandKind + `"`)}
	prompt, ok := claudeUnreadContent(c.Prompt)
	if !ok {
		prompt, ok = claudeUnreadContent(slices.Concat([]byte("["), c.Prompt, []byte("]")))
	}
	if ok {
		// Written again, a character the evidence can't hold doesn't cost the text.
		var value any
		decoder := json.NewDecoder(bytes.NewReader(prompt))
		decoder.UseNumber()
		if decoder.Decode(&value) == nil {
			kept["prompt"], _ = json.Marshal(value)
		}
	}
	payload, _ := json.Marshal(kept)
	return payload
}

// claudeUnreadPrompt is the unread part of an attachment line, at the next
// position of the traversal.
func claudeUnreadPrompt(payload json.RawMessage, line int, traversal *unknownJSONLTraversal) (RetainedUnknown, error) {
	public := traversal.block(traversal.current())
	return NewRetainedUnknown(HarnessClaudeCode, "content_block", claudeQueuedCommandKind, UnknownSourcePosition{Line: line, JSONPointer: "/attachment", Public: public}, payload)
}

// claudeTypedPromptRecord writes an attachment line that delivers a person's
// prompt as the user line it stands for: the same id, parent and time, with the
// prompt as its message.
func claudeTypedPromptRecord(fields map[string]json.RawMessage, command claudeQueuedCommand) ([]byte, bool) {
	content, ok := command.content()
	if !ok {
		return nil, false
	}
	message, err := json.Marshal(map[string]json.RawMessage{"role": json.RawMessage(`"` + RoleUser.String() + `"`), "content": content})
	if err != nil {
		return nil, false
	}
	fields = maps.Clone(fields)
	delete(fields, "attachment")
	delete(fields, "content")
	fields["type"], fields["message"] = json.RawMessage(`"`+claudeRecordTypeUser.String()+`"`), message
	record, err := json.Marshal(fields)
	if err != nil {
		return nil, false
	}
	// A prompt the strict reader refuses would cost the whole transcript. It
	// stays the attachment it is.
	readable, _, _, err := prepareUnknownJSONL(HarnessClaudeCode, record, 1, nil)
	if err == nil {
		_, err = claudeCaptureRecordValidator(readable)
	}
	return record, err == nil
}

// claudePromptUserLine looks for the user line that repeats a prompt an
// attachment delivers: the one with the id the attachment names as its source, or
// one with the same text and no reply between the two. The same words after a
// reply were typed again. It reports whether there is one, and whether it shows
// everything the prompt holds. A source can hold another text.
func claudePromptUserLine(lines [][]byte, ids map[string]int, at int, command claudeQueuedCommand) (repeated, shown bool) {
	if id := command.SourceUUID; id != "" {
		if source, found := ids[id]; found {
			if line := claudeUserLine(lines[source]); line.UUID == id {
				repeated, shown = true, claudeShowsPrompt(line.Message.Content, command.Prompt)
			}
		}
	}
	text := claudePromptText(command.Prompt)
	if shown || text == "" {
		return repeated, shown
	}
	for _, step := range []int{-1, 1} {
		for i := at + step; i >= 0 && i < len(lines) && !claudeLineKindIs(lines[i], claudeRecordTypeAssistant); i += step {
			content := claudeUserLine(lines[i]).Message.Content
			if (claudeDeliveredText{text: claudePromptText(content)}).holds(text) {
				if repeated = true; claudeShowsPrompt(content, command.Prompt) {
					return true, true
				}
			}
		}
	}
	return repeated, false
}

// claudeShowsPrompt reports whether a user message holds the text of a prompt
// and as many images. A block of any other kind can't be compared.
func claudeShowsPrompt(message, prompt json.RawMessage) bool {
	if text := claudePromptText(prompt); text != "" && !(claudeDeliveredText{text: claudePromptText(message)}).holds(text) {
		return false
	}
	var text string
	if json.Unmarshal(prompt, &text) == nil {
		return true
	}
	images := func(content json.RawMessage) (count int, only bool) {
		blocks, ok := claudePromptBlocks(content)
		for _, block := range blocks {
			var text string
			switch kind := jsonString(block, "type"); {
			case kind == imagePartType:
				count++
			case kind != claudeContentBlockText || json.Unmarshal(block["text"], &text) != nil:
				ok = false
			}
		}
		return count, ok
	}
	wanted, comparable := images(prompt)
	has, _ := images(message)
	return comparable && has >= wanted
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

// ClaudeReadsTypedPrompts reports whether a reading by this indexer shows the
// prompts a person typed while the agent worked. The two index formats count
// their indexers apart.
func ClaudeReadsTypedPrompts(indexer, format int) bool {
	if format == GenerationRepairTargets[HarnessClaudeCode].IndexVersion {
		return indexer >= 34
	}
	return indexer >= 32
}

// ClaudeTypedPrompt says which entry of a session is a prompt a person typed
// while the agent worked. The entry itself doesn't tell it from any other
// message.
type ClaudeTypedPrompt struct {
	// TimestampMs is 0 for a line without a time.
	TimestampMs   int64
	RawByteLength int
}

// ClaudeTypedPrompts finds the typed prompts with a text in a transcript. One
// that is only an image isn't shown, so it is not among them.
func ClaudeTypedPrompts(transcript []byte) []ClaudeTypedPrompt {
	typed := claudePromptsDelivered(transcript).typed
	if len(typed) == 0 {
		return nil
	}
	lines := bytes.Split(transcript, []byte("\n"))
	var prompts []ClaudeTypedPrompt
	for _, number := range slices.Sorted(maps.Keys(typed)) {
		var line claudeIndexLine
		if json.Unmarshal(typed[number], &line) != nil || strings.TrimSpace(claudePromptText(line.Message.Content)) == "" {
			continue
		}
		prompt := ClaudeTypedPrompt{RawByteLength: len(bytes.TrimSpace(lines[number-1]))}
		if at := parseIndexTimestamp(line.Timestamp); at != nil {
			prompt.TimestampMs = *at
		}
		prompts = append(prompts, prompt)
	}
	return prompts
}
