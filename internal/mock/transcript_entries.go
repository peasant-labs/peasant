package mock

import (
	"fmt"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/schema"
)

// storedEntries lays one mock session out as the entries a harvest stores for
// it: each turn is one top-level entry, followed by one tool_use child entry per
// tool call that carries the call's input and its result. Entry indexes run in
// that stored order from 0, so a session without tool calls keeps its turn
// identities and a session with them leaves room for its children, as a stored
// session does. A nested turn's parent index follows its parent to the new
// index. A turn that names no entry type is a plain text message.
func storedEntries(session *ingest.Session) ([]schema.SessionEntry, error) {
	entries := make([]schema.SessionEntry, 0, len(session.Turns))
	indexOf := make(map[int]int, len(session.Turns))
	next := 0
	for _, turn := range session.Turns {
		if _, duplicate := indexOf[turn.Index]; duplicate {
			return nil, fmt.Errorf("mock store entries for session %s: turn identity %d appears twice in the mock session; no entries were served, because two turns cannot share one stored entry; give every mock turn its own index", session.ID, turn.Index)
		}
		index := next
		indexOf[turn.Index] = index
		next++

		entryType := turn.EntryType
		if entryType == "" {
			entryType = schema.EntryTypeText
		}
		content := turn.Content
		entry := schema.SessionEntry{
			SessionID:      session.ID,
			EntryIndex:     index,
			Harness:        session.Harness,
			EntryType:      entryType,
			Role:           turn.Role,
			TimestampMs:    storedTimestamp(turn),
			ContentPreview: &content,
			TokensIn:       turn.TokensIn,
			TokensOut:      turn.TokensOut,
			HasToolUse:     len(turn.ToolCalls) > 0,
			HasThinking:    turn.HasThinking,
			StopReason:     turn.StopReason,
			Depth:          turn.Depth,
			SourceEntryRef: schema.SourceEntryRef(turn.SourceEntryRef),
		}
		if turn.ParentIndex != nil {
			parent, ok := indexOf[*turn.ParentIndex]
			if !ok {
				return nil, fmt.Errorf("mock store entries for session %s: turn %d names parent turn %d, which does not precede it; no entries were served, because a nested turn folds into an earlier parent; point the mock turn at an earlier turn", session.ID, turn.Index, *turn.ParentIndex)
			}
			entry.ParentIndex = &parent
		}
		entries = append(entries, entry)

		for _, call := range turn.ToolCalls {
			child := toolCallEntry(session, turn, call, next, index)
			entries = append(entries, child)
			next++
		}
	}
	return entries, nil
}

func toolCallEntry(session *ingest.Session, turn ingest.Turn, call ingest.ToolCall, index, parent int) schema.SessionEntry {
	id, name, input := call.ID, call.Name, call.Arguments
	entry := schema.SessionEntry{
		SessionID:    session.ID,
		EntryIndex:   index,
		Harness:      session.Harness,
		EntryType:    schema.EntryTypeToolUse,
		Role:         turn.Role,
		TimestampMs:  storedTimestamp(turn),
		HasToolUse:   true,
		IsError:      call.IsError,
		ToolCallID:   &id,
		ToolNamesCSV: &name,
		ToolInput:    &input,
		// The fold joins tool calls from depth-1 children to the entry their
		// parent index names, whatever that entry's own depth.
		Depth:       1,
		ParentIndex: &parent,
	}
	if call.Result != "" {
		result := call.Result
		entry.ToolOutput = &result
	}
	return entry
}

func storedTimestamp(turn ingest.Turn) *int64 {
	if turn.Timestamp.IsZero() {
		return nil
	}
	ms := turn.Timestamp.UnixMilli()
	return &ms
}
