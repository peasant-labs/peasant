package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// lostMessage identifies one message of a lost annotation. While an anchor is
// unresolved, its entry_id column holds a JSON list of them, one for each
// message the annotation was on: the other columns have room for the first only.
type lostMessage struct {
	EntryID    string `json:"entryId,omitempty"`
	ToolCallID string `json:"toolCallId,omitempty"`
	EntryType  string `json:"entryType"`
	Role       string `json:"role"`
	PartType   string `json:"partType,omitempty"`
	TextHash   string `json:"textHash,omitempty"`
}

func lostMessageOf(anchor entryTargetAnchor) lostMessage {
	message := lostMessage{
		EntryID: anchor.entryID, ToolCallID: anchor.toolCallID,
		EntryType: anchor.entryType, Role: anchor.role, PartType: anchor.partType,
	}
	if isKnownByItsWords(anchor) {
		sum := sha256.Sum256([]byte(anchor.contentPreview))
		message.TextHash = hex.EncodeToString(sum[:])
	}
	return message
}

// isKnownByItsWords reports whether the words of an entry tell it from another
// one. Only a message somebody wrote does that, when its text is whole. The
// text of an attachment, an image, a control record or an omitted record comes
// from its kind, and the stored text of a long message is cut off.
func isKnownByItsWords(anchor entryTargetAnchor) bool {
	if anchor.contentPreview == "" || mayBeCut(anchor.contentPreview) || strings.Contains(anchor.contentPreview, "[image omitted]") {
		return false
	}
	switch schema.EntryType(anchor.entryType) {
	case schema.EntryTypeText, schema.EntryTypeThinking:
		return anchor.partType == "" || anchor.partType == string(schema.TurnPartTypeText)
	default:
		return false
	}
}

// mayBeCut reports whether a stored preview can be the start of a longer text.
// It ends before a character that does not fit, so it can be up to three bytes
// shorter than the limit.
func mayBeCut(preview string) bool {
	return len(preview) > defaults.ContentPreviewLimit-utf8.UTFMax
}

func (m lostMessage) hasID() bool { return m.EntryID != "" || m.ToolCallID != "" }

// keys are what m can be found by, the surest first. The words alone count only
// for a message without an id: with one, a message that has the same words and
// another id is another message.
func (m lostMessage) keys() []lostMessage {
	var keys []lostMessage
	if m.EntryID != "" {
		keys = append(keys, lostMessage{EntryID: m.EntryID})
	}
	if m.ToolCallID != "" {
		keys = append(keys, lostMessage{ToolCallID: m.ToolCallID, EntryType: m.EntryType, Role: m.Role, PartType: m.PartType})
	}
	if m.hasID() || m.TextHash != "" {
		keys = append(keys, m)
	}
	return keys
}

// markAnnotationLost records that the messages of a person's annotation are no
// longer in the session, and what they were, so a later re-index can find them.
func markAnnotationLost(conn *sqlite.Conn, sessionID string, target entryAnnotationTarget) error {
	anchor := entryTargetAnchor{}
	if len(target.anchors) == target.endIndex-target.entryIndex && len(target.anchors) > 0 {
		messages := make([]lostMessage, 0, len(target.anchors))
		for _, message := range target.anchors {
			messages = append(messages, lostMessageOf(message))
		}
		encoded, err := json.Marshal(messages)
		if err != nil {
			return fmt.Errorf("store: encode the lost messages of annotation %s: %w", target.annotationID, err)
		}
		anchor.entryID = string(encoded)
	}
	return writeAnnotationTargetAnchorOnConn(conn, target.annotationID, sessionID, target.entryIndex, target.endIndex, AnnotationTargetAnchorUnresolved, anchor)
}

// lostAnnotation is a person's annotation whose messages were gone the last
// time the session was indexed.
type lostAnnotation struct {
	target   entryAnnotationTarget
	messages []lostMessage
}

// readLostAnnotations reads those of one session that can be found again. One
// that an older version lost has no messages recorded and stays lost.
func readLostAnnotations(conn *sqlite.Conn, sessionID string) ([]lostAnnotation, error) {
	var lost []lostAnnotation
	err := sqlitex.Execute(conn, `SELECT ata.annotation_id, ata.entry_index, ata.end_index, ata.entry_id
FROM annotation_target_anchors ata
JOIN annotations a ON a.id = ata.annotation_id
WHERE ata.session_id = ? AND ata.state = 'unresolved' AND ata.entry_id IS NOT NULL
  AND ata.entry_index IS NOT NULL
  AND a.superseded_by IS NULL AND a.retired_at IS NULL
ORDER BY ata.entry_index, ata.annotation_id`, &sqlitex.ExecOptions{
		Args: []any{sessionID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			annotation := lostAnnotation{target: entryAnnotationTarget{
				annotationID: stmt.ColumnText(0), entryIndex: stmt.ColumnInt(1), endIndex: stmt.ColumnInt(2),
			}}
			if json.Unmarshal([]byte(stmt.ColumnText(3)), &annotation.messages) != nil {
				return nil
			}
			lost = append(lost, annotation)
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the lost annotations of session %s: %w", sessionID, err)
	}
	return lost, nil
}

// find returns the messages' place in entries when it is certain: each one
// matches exactly one entry, and they follow each other as before. A message
// without an id must also be where it was, because somebody can write the same
// words again elsewhere.
func (l lostAnnotation) find(entries map[lostMessage][]int) (start, end int, found bool) {
	if len(l.messages) == 0 || len(l.messages) != l.target.endIndex-l.target.entryIndex {
		return 0, 0, false
	}
	for i, message := range l.messages {
		at := -1
		for _, key := range message.keys() {
			if places := entries[key]; len(places) == 1 {
				at = places[0]
				break
			}
		}
		if i == 0 {
			start = at
		}
		if at < 0 || at != start+i || !message.hasID() && at != l.target.entryIndex+i {
			return 0, 0, false
		}
	}
	return start, start + len(l.messages), true
}

// restoreLostAnnotations puts the annotations in lost back on their messages
// when those are in the session again, and returns how many it put back.
func restoreLostAnnotations(conn *sqlite.Conn, sessionID string, lost []lostAnnotation, anchors []entryTargetAnchor) (int, error) {
	if len(lost) == 0 {
		return 0, nil
	}
	entries := map[lostMessage][]int{}
	for _, anchor := range anchors {
		for _, key := range lostMessageOf(anchor).keys() {
			entries[key] = append(entries[key], anchor.entryIndex)
		}
	}
	restored := 0
	for _, annotation := range lost {
		start, end, found := annotation.find(entries)
		if !found {
			continue
		}
		if err := insertEntryAnnotationTarget(conn, sessionID, annotation.target, start, end, nil); err != nil {
			return restored, err
		}
		restored++
	}
	return restored, nil
}
