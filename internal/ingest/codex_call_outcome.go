package ingest

import (
	"bytes"
	"encoding/json"

	"github.com/peasant-labs/schema"
)

// codexEventMCPToolCallEnd is the event that closes an MCP call in Codex's
// older history. This build keeps it as opaque evidence and reads only which
// call it closes and whether that call failed.
const codexEventMCPToolCallEnd = "mcp_tool_call_end"

// codexItemStatus is how a completed Codex item says its work ended.
type codexItemStatus string

const (
	codexItemStatusCompleted codexItemStatus = "completed"
	codexItemStatusFailed    codexItemStatus = "failed"
	// codexItemStatusDeclined is a call the person refused, so it never ran.
	codexItemStatusDeclined codexItemStatus = "declined"
)

// codexCallOutcomes records, by native call id, whether each Codex tool call
// failed.
//
// Codex does not write a failure on a call's output: the output holds text
// only. It names the outcome in a separate event that carries the call's id,
// and three events do: patch_apply_end (success), mcp_tool_call_end (result)
// and item_completed (the item's id is the call's id, and status is how it
// ended). A call that no such event closes has no recorded outcome, and stays
// unmarked: its output's text can say anything and proves nothing.
type codexCallOutcomes map[string]bool

// observe reads one raw history record. A later event about the same call
// replaces an earlier one, as a repeated completion replaces the item. It
// takes the record as it was written, because an event this build does not
// interpret never reaches the decoded form.
func (outcomes codexCallOutcomes) observe(record []byte) {
	// Every record passes here and most are large and unrelated, so the names
	// are looked for before anything is decoded.
	if !bytes.Contains(record, []byte(codexEventPatchApplyEnd)) &&
		!bytes.Contains(record, []byte(codexEventMCPToolCallEnd)) &&
		!bytes.Contains(record, []byte(codexNativeEventItemCompleted)) {
		return
	}
	var envelope struct {
		Type    string `json:"type"`
		Payload struct {
			Type    string          `json:"type"`
			CallID  string          `json:"call_id"`
			Success json.RawMessage `json:"success"`
			Result  json.RawMessage `json:"result"`
			Item    json.RawMessage `json:"item"`
		} `json:"payload"`
	}
	if json.Unmarshal(record, &envelope) != nil || envelope.Type != codexTypeEventMsg {
		return
	}
	event := envelope.Payload
	switch event.Type {
	case codexEventPatchApplyEnd:
		var success *bool
		if json.Unmarshal(event.Success, &success) == nil && success != nil {
			outcomes.set(event.CallID, !*success)
		}
	case codexEventMCPToolCallEnd:
		var result struct {
			Ok *struct {
				IsError bool `json:"isError"`
			} `json:"Ok"`
			Err *string `json:"Err"`
		}
		if json.Unmarshal(event.Result, &result) == nil && (result.Ok != nil || result.Err != nil) {
			outcomes.set(event.CallID, result.Err != nil || result.Ok.IsError)
		}
	case string(codexNativeEventItemCompleted):
		var item struct {
			ID     string          `json:"id"`
			Status codexItemStatus `json:"status"`
		}
		if json.Unmarshal(event.Item, &item) != nil {
			return
		}
		switch item.Status {
		case codexItemStatusCompleted:
			outcomes.set(item.ID, false)
		case codexItemStatusFailed, codexItemStatusDeclined:
			outcomes.set(item.ID, true)
		}
	}
}

func (outcomes codexCallOutcomes) set(callID string, failed bool) {
	if callID != "" {
		outcomes[callID] = failed
	}
}

// markNodes puts each recorded failure on the captured output of its call, and
// on the item that reports the call. It runs after the replay because an outcome
// can precede or follow the output.
func (outcomes codexCallOutcomes) markNodes(nodes []CodexCapturedNode) {
	for i := range nodes {
		if isCodexToolOutput(nodes[i].NativeType) || codexItemCallTypes[nodes[i].NativeType] {
			nodes[i].CallFailed = outcomes[nodes[i].CallID]
		}
	}
}

// markEntries is markNodes for the entries of the retained-format indexer.
func (outcomes codexCallOutcomes) markEntries(entries []schema.SessionEntry) {
	for i := range entries {
		if entries[i].EntryType == EntryTypeToolResult && entries[i].ToolCallID != nil {
			entries[i].IsError = entries[i].IsError || outcomes[*entries[i].ToolCallID]
		}
	}
}

func isCodexToolOutput(nativeType string) bool {
	return nativeType == codexResponseFunctionOut || nativeType == codexResponseCustomCallOut
}
