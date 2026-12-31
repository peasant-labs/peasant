package ingest

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/peasant-labs/schema"
)

// claudeQueueRecordKind is the line Claude Code writes when a prompt or a
// notification enters or leaves the queue that fills up while the agent works.
const claudeQueueRecordKind = "queue-operation"

// claudeQueue decides which queue lines of one transcript hold something no
// other line does. A queued text is written again when it is delivered, as a
// user message or a queued_command attachment, so its queue lines are
// bookkeeping. A prompt that was withdrawn is in its queue lines alone.
//
// The delivery follows the queue line, so the indexing pass collects both and
// settles them at its end.
type claudeQueue struct {
	lines     []claudeQueueLine
	delivered []claudeDeliveredText
}

// claudeQueueLine is a queue line that has a text, and the position of its entry.
type claudeQueueLine struct {
	position int
	text     string
}

// claudeDeliveredText is the text of one delivered message. Claude Code can put
// queued prompts together in one message, each on lines of its own, but it puts
// none in a message it wrote itself.
type claudeDeliveredText struct {
	text        string
	fromHarness bool
}

// holds reports whether a queued text is the message, or whole lines of it.
func (d claudeDeliveredText) holds(text string) bool {
	if d.fromHarness {
		return d.text == text
	}
	return strings.Contains("\n"+d.text+"\n", "\n"+text+"\n")
}

// queue records a queue line whose entry is stored at a position. A line whose
// content is no text is left as it is.
func (q *claudeQueue) queue(position int, content json.RawMessage) {
	var text string
	if len(content) == 0 || json.Unmarshal(content, &text) != nil {
		return
	}
	q.lines = append(q.lines, claudeQueueLine{position: position, text: strings.TrimSpace(text)})
}

// deliver records the text of a delivered message. A person's prompt is a user
// line here, also when an attachment delivered it (claudeTypedPrompts). Any other
// queued_command attachment is shown without its text, so it counts only when the
// harness wrote that. A text whose author isn't known stays unread evidence.
func (q *claudeQueue) deliver(line claudeIndexLine, entry schema.SessionEntry) {
	text := ""
	switch {
	case line.IsCompactSummary:
	case line.Type == claudeRecordTypeUser.String() || line.Type == claudeRecordTypeHuman.String():
		text = claudePromptText(line.Message.Content)
	case line.Type == claudeAttachmentRecordKind && entry.Extra != nil && strings.Contains(*entry.Extra, `"`+claudeQueuedCommandKind+`"`):
		if command, ok := claudeQueuedCommandOf(line.Attachment); ok && (line.IsMeta || command.author() == claudeQueuedHarness) {
			text = claudePromptText(command.Prompt)
		}
	}
	if text != "" {
		q.delivered = append(q.delivered, claudeDeliveredText{text: text, fromHarness: line.IsMeta || entry.Role == RoleSystem})
	}
}

// settle replaces the entry of every queue line that adds nothing with the one a
// queue line without a text has. Of a text that is nowhere else it keeps the
// first line, so the text is stored once.
func (q *claudeQueue) settle(sessionID SessionID, entries []schema.SessionEntry, fullContent bool) {
	kept := make(map[string]bool)
	for _, line := range q.lines {
		if !kept[line.text] && !q.accountsFor(line.text) {
			kept[line.text] = true
			continue
		}
		entry := &entries[line.position]
		bare, _ := claudeLineEntry(sessionID, entry.EntryIndex, []byte("{}"), fullContent, claudeIndexLine{Type: claudeQueueRecordKind}, nil)
		bare.RawByteLength = entry.RawByteLength
		*entry = bare
	}
}

func (q *claudeQueue) accountsFor(text string) bool {
	if text == "" || isClaudeQueuedNotification(text) {
		return true
	}
	for _, delivered := range q.delivered {
		if delivered.holds(text) {
			return true
		}
	}
	return false
}

// isClaudeQueuedNotification reports whether a queued text is nothing but
// notifications of the harness. Each must be closed, with only space between and
// after them: anything else there can be what a person typed. The other shapes of
// isSystemInjectedContent don't count, because one can be quoted in a prompt.
func isClaudeQueuedNotification(text string) bool {
	rest := strings.TrimSpace(text)
	if rest == "" {
		return false
	}
	for rest != "" {
		closing := claudeNotificationClosing(rest)
		end := strings.Index(rest, closing)
		if closing == "" || end < 0 {
			return false
		}
		rest = strings.TrimSpace(rest[end+len(closing):])
	}
	return true
}

// claudeNotificationClosing returns the closing tag of the notification a text
// begins with, or "" when it begins with none.
func claudeNotificationClosing(text string) string {
	switch {
	case strings.HasPrefix(text, TagTaskNotification):
		return TagTaskNotificationClose
	case strings.HasPrefix(text, TagSystemReminder):
		return TagSystemReminderClose
	case strings.HasPrefix(text, TagTeammateMessage+" "), strings.HasPrefix(text, TagTeammateMessage+">"):
		return TagTeammateMessageClose
	}
	return ""
}

// claudePromptText returns the text of a prompt, its text blocks each on lines
// of their own. A record that carries tool results is not a prompt.
func claudePromptText(content json.RawMessage) string {
	// Tool results are most of a large transcript, so they are not decoded here.
	isList := bytes.HasPrefix(content, []byte("["))
	if isList && bytes.Contains(content, []byte(`"tool_result"`)) {
		return ""
	}
	var text string
	if json.Unmarshal(content, &text) == nil {
		return strings.TrimSpace(text)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == claudeContentBlockText {
			texts = append(texts, strings.TrimSpace(block.Text))
		}
	}
	return strings.Join(texts, "\n")
}
