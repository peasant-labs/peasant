package ingest

import (
	"bytes"
	"encoding/json"
	"html"
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// A completed item says the same as the response record beside it, in a shape of
// its own: its text blocks have other type names, and reasoning, plans, reviews
// and calls keep their text in fields no response has. This file is the one
// place that knows those fields. They follow Codex's public source,
// codex-rs/protocol/src/items.rs at c38deaad (2026-12-24, after 0.180.0).

// The node types of the items that have no response record of their own kind.
const (
	codexItemCommand         = "command_execution"
	codexItemFileChange      = "file_change"
	codexItemMCPCall         = "mcp_tool_call"
	codexItemDynamicCall     = "dynamic_tool_call"
	codexItemCollabCall      = "collab_agent_tool_call"
	codexItemWebSearch       = "web_search"
	codexItemImageGeneration = "image_generation"
	codexItemImageView       = "image_view"
	codexItemPlan            = "plan"
	codexItemHookPrompt      = "hook_prompt"
	codexItemReviewStart     = "entered_review_mode"
	codexItemReviewEnd       = "exited_review_mode"
	codexItemCompaction      = "context_compaction"
)

// codexItemCallTypes are the items that report a call.
var codexItemCallTypes = map[string]bool{
	codexItemCommand: true, codexItemFileChange: true, codexItemMCPCall: true, codexItemDynamicCall: true,
	codexItemCollabCall: true, codexItemWebSearch: true, codexItemImageGeneration: true, codexItemImageView: true,
}

// codexItemTextBlocks names, per item type, the block type that holds its text
// and the response block type that means the same.
var codexItemTextBlocks = map[string]struct{ native, response string }{
	"UserMessage":  {native: "text", response: "input_text"},
	"AgentMessage": {native: "Text", response: "output_text"},
}

func codexItemTextBlockKinds() []string {
	kinds := []string{}
	for _, block := range codexItemTextBlocks {
		kinds = append(kinds, block.native)
	}
	return kinds
}

// codexResponseBlockType names the response block type an item's block stands
// for. Any other block keeps its type.
func codexResponseBlockType(itemType, blockType string) string {
	if block, known := codexItemTextBlocks[itemType]; known && blockType == block.native {
		return block.response
	}
	return blockType
}

// codexItemWithResponseBlocks returns the item's content with its text blocks
// typed as a response types them. A block that names the type and holds no text
// string is left as it is, to be kept as unknown.
func codexItemWithResponseBlocks(itemType string, content json.RawMessage) (json.RawMessage, error) {
	if _, known := codexItemTextBlocks[itemType]; !known {
		return content, nil
	}
	var blocks []json.RawMessage
	if json.Unmarshal(content, &blocks) != nil {
		return content, nil
	}
	changed := false
	for i, raw := range blocks {
		var block map[string]json.RawMessage
		var kind string
		if json.Unmarshal(raw, &block) != nil || json.Unmarshal(block["type"], &kind) != nil {
			continue
		}
		response := codexResponseBlockType(itemType, kind)
		if _, isText := codexJSONText(block["text"]); response == kind || !isText {
			continue
		}
		encoded, err := json.Marshal(map[string]json.RawMessage{"type": json.RawMessage(`"` + response + `"`), "text": block["text"]})
		if err != nil {
			return nil, err
		}
		blocks[i], changed = encoded, true
	}
	if !changed {
		return content, nil
	}
	return json.Marshal(blocks)
}

// codexItemText is the text an item keeps outside content and summary, one
// string per block a reader sees. ok is false when the item has a text field
// this build can't read: the caller then keeps the item as unknown.
func codexItemText(nativeType string, item json.RawMessage) (summary, content []string, ok bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(item, &fields) != nil {
		return nil, nil, false
	}
	switch nativeType {
	case codexResponseMessage, codexItemCompaction, codexResponseFunctionCall, codexResponseCustomCall,
		codexResponseFunctionOut, codexResponseCustomCallOut:
		return nil, nil, true
	case codexResponseReasoning:
		summary, summaryOK := codexJSONTexts(fields["summary_text"])
		content, contentOK := codexJSONTexts(fields["raw_content"])
		return summary, content, summaryOK && contentOK
	case codexItemPlan:
		return codexItemOneText(fields["text"])
	case codexItemReviewStart:
		return codexItemOneText(fields["user_facing_hint"])
	case codexItemHookPrompt:
		var fragments []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(fields["fragments"], &fragments) != nil {
			return nil, nil, false
		}
		for _, fragment := range fragments {
			content = append(content, fragment.Text)
		}
		return nil, content, true
	case codexItemReviewEnd:
		var review struct {
			Explanation string `json:"overall_explanation"`
			Findings    []struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"findings"`
		}
		if output := fields["review_output"]; len(output) > 0 && json.Unmarshal(output, &review) != nil {
			return nil, nil, false
		}
		content = append(content, review.Explanation)
		for _, finding := range review.Findings {
			content = append(content, finding.Title, finding.Body)
		}
		return nil, content, true
	default:
		_, readable := codexItemCall(nativeType, item)
		return nil, nil, readable
	}
}

// codexItemIsReadable reports whether every text field of the item has the shape
// this build reads.
func codexItemIsReadable(nativeType string, item json.RawMessage) bool {
	_, _, ok := codexItemText(nativeType, item)
	return ok
}

func codexItemOneText(raw json.RawMessage) (summary, content []string, ok bool) {
	text, ok := codexJSONText(raw)
	return nil, []string{text}, ok
}

// codexJSONText reads one string. A missing field and null are not strings.
func codexJSONText(raw json.RawMessage) (string, bool) {
	var text *string
	if json.Unmarshal(raw, &text) != nil || text == nil {
		return "", false
	}
	return *text, true
}

// codexJSONTexts reads a list of strings. A missing field and null are an empty
// list.
func codexJSONTexts(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var texts []string
	err := json.Unmarshal(raw, &texts)
	return texts, err == nil
}

// codexItemCall reads an item that reports a call as the call it reports. The
// item's id is the call's id. ok is false for an item that is not a call.
func codexItemCall(nativeType string, item json.RawMessage) (codexItemPayload, bool) {
	var fields struct {
		ID           string          `json:"id"`
		Server       string          `json:"server"`
		Tool         string          `json:"tool"`
		Arguments    json.RawMessage `json:"arguments"`
		Changes      json.RawMessage `json:"changes"`
		Output       json.RawMessage `json:"aggregated_output"`
		Stdout       string          `json:"stdout"`
		Stderr       string          `json:"stderr"`
		Result       json.RawMessage `json:"result"`
		Results      json.RawMessage `json:"results"`
		ContentItems json.RawMessage `json:"content_items"`
		Error        json.RawMessage `json:"error"`
	}
	if !codexItemCallTypes[nativeType] || json.Unmarshal(item, &fields) != nil {
		return codexItemPayload{}, false
	}
	call := codexItemPayload{Type: nativeType, CallID: fields.ID, Name: fields.Tool, Arguments: fields.Arguments}
	switch nativeType {
	case codexItemCommand:
		call.Name, call.Arguments, call.Output = "exec_command", codexItemFields(item, "command", "cwd", "interaction_input"), fields.Output
	case codexItemFileChange:
		call.Name, call.Arguments = "apply_patch", fields.Changes
		if output := strings.TrimSpace(fields.Stdout + "\n" + fields.Stderr); output != "" {
			call.Output, _ = json.Marshal(output)
		}
	case codexItemMCPCall:
		// Codex names the call of a server's tool this way in its own records.
		call.Name = "mcp__" + fields.Server + "__" + fields.Tool
		call.Output = codexFirstPresent(fields.Error, fields.Result)
	case codexItemDynamicCall:
		call.Output = codexFirstPresent(fields.Error, fields.ContentItems)
	case codexItemCollabCall:
		call.Arguments = codexItemFields(item, "prompt", "model", "reasoning_effort", "receiver_thread_ids")
	case codexItemWebSearch:
		call.Name, call.Arguments, call.Output = codexItemWebSearch, codexItemFields(item, "query"), codexFirstPresent(fields.Results)
	case codexItemImageGeneration:
		// The result is the image itself, which is not text.
		call.Name, call.Arguments = codexItemImageGeneration, codexItemFields(item, "revised_prompt", "saved_path")
	case codexItemImageView:
		call.Name, call.Arguments = "view_image", codexItemFields(item, "path")
	}
	return call, true
}

// codexItemFields returns the named fields the item has, as one object.
func codexItemFields(item json.RawMessage, names ...string) json.RawMessage {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(item, &fields)
	for name, value := range fields {
		if !slices.Contains(names, name) || len(codexFirstPresent(value)) == 0 {
			delete(fields, name)
		}
	}
	encoded, _ := json.Marshal(fields)
	return encoded
}

// codexFirstPresent returns the first value that is there and is not null.
func codexFirstPresent(values ...json.RawMessage) json.RawMessage {
	for _, value := range values {
		if trimmed := bytes.TrimSpace(value); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			return value
		}
	}
	return nil
}

// codexCarriedPayload reads the item a captured record holds: the payload of a
// response, or the item inside a completed-item event, with the text the item
// keeps in its own fields added as blocks.
func codexCarriedPayload(envelopeType string, raw json.RawMessage) (codexItemPayload, error) {
	if envelopeType != codexTypeEventMsg {
		return decodeCodexItemPayload(raw), nil
	}
	var event codexHistoryReplayPayload
	if err := json.Unmarshal(raw, &event); err != nil {
		return codexItemPayload{}, err
	}
	if event.Type != string(codexNativeEventItemCompleted) || len(event.Item) == 0 {
		return decodeCodexItemPayload(raw), nil
	}
	payload := decodeCodexItemPayload(event.Item)
	if !payload.Delivery.isCorrelated() && event.Delivery.isCorrelated() {
		payload.Delivery = event.Delivery
	}
	for i, block := range payload.Content {
		payload.Content[i].ContentType = codexResponseBlockType(payload.Type, block.ContentType)
	}
	nativeType, _, _ := codexItemNativeType(codexItemBody{Type: payload.Type})
	if call, isCall := codexItemCall(nativeType, event.Item); isCall {
		return call, nil
	}
	summary, content, _ := codexItemText(nativeType, event.Item)
	payload.Summary = codexWithTexts(payload.Summary, "summary_text", summary)
	payload.Content = codexWithTexts(payload.Content, "reasoning_text", content)
	return payload, nil
}

// codexWithTexts adds the texts that no block already holds.
func codexWithTexts(blocks []codexMessageBlock, blockType string, texts []string) []codexMessageBlock {
	held := len(blocks)
	for _, text := range texts {
		if !slices.ContainsFunc(blocks[:held], func(block codexMessageBlock) bool { return block.Text == text }) {
			blocks = append(blocks, codexMessageBlock{ContentType: blockType, Text: text})
		}
	}
	return blocks
}

// codexNodeContent is what one captured message or reasoning record says, to
// compare a response with the event that reports the same item.
type codexNodeContent struct {
	payload codexItemPayload
	// text is all of its text. An event joins a reply's blocks with nothing
	// between them, so this does too.
	text string
	// media is how many blocks hold something other than text, and unread is
	// whether a block could not be read.
	media  int
	unread bool
}

func codexContentOf(envelopeType string, raw json.RawMessage) codexNodeContent {
	payload, err := codexCarriedPayload(envelopeType, raw)
	content := codexNodeContent{payload: payload, unread: err != nil}
	var text strings.Builder
	for _, block := range slices.Concat(payload.Summary, payload.Content) {
		switch {
		case block.ContentType == codexOpaqueBlock:
			content.unread = true
		case codexMediaContentTypes()[block.ContentType]:
			content.media++
		default:
			text.WriteString(block.Text)
		}
	}
	content.text = strings.TrimSpace(text.String())
	return content
}

func (content codexNodeContent) empty() bool { return content.text == "" && content.media == 0 }

// replaces reports whether an event may take the place of the record that
// already holds its item. It has to be read in full and to hold no less. An
// event never takes the place of a record that says more than text: the call a
// tool's output answers, or the sender of a message between agents.
func (event codexNodeContent) replaces(held codexNodeContent, heldEnvelope string) bool {
	if event.unread {
		return false
	}
	if heldEnvelope == codexTypeEventMsg {
		// The item was completed again, and the last completion is its state.
		return !event.empty() || held.empty()
	}
	if held.payload.Type == codexResponseAgentMessage || held.payload.CallID != event.payload.CallID {
		return false
	}
	return len(event.text) >= len(held.text) && event.media >= held.media
}

// The markup that Codex writes in a response and takes out of its event.
const (
	codexPlanOpen, codexPlanClose         = "<proposed_plan>", "</proposed_plan>"
	codexCitationOpen, codexCitationClose = "<oai-mem-citation>", "</oai-mem-citation>"
	codexHookPromptOpen                   = "<hook_prompt"
)

// codexMediaLabels are the parts Codex puts around a picture or a sound in a
// response. Its event has only the picture or the sound.
var codexMediaLabels = []struct{ open, close string }{
	{"<image", ">"}, {"</image", ">"}, {"<audio", ">"}, {"</audio", ">"},
}

// comparable is the text without the markup only a response has, with every run
// of space as one space.
func (content codexNodeContent) comparable() string {
	text := content.text
	if content.media > 0 {
		var kept strings.Builder
		for _, block := range content.payload.Content {
			if !codexIsMediaLabel(block.Text) {
				kept.WriteString(block.Text)
			}
		}
		text = kept.String()
	}
	text = codexWithoutBlocks(text, codexCitationOpen, codexCitationClose)
	text = codexWithoutBlocks(text, codexPlanOpen, codexPlanClose)
	return codexOneSpace(text)
}

func codexOneSpace(text string) string { return strings.Join(strings.Fields(text), " ") }

func codexIsMediaLabel(text string) bool {
	return slices.ContainsFunc(codexMediaLabels, func(label struct{ open, close string }) bool {
		return strings.HasPrefix(text, label.open) && strings.Index(text, label.close) == len(text)-1
	})
}

// codexWithoutBlocks removes each open..close block. As in Codex, a block that
// is never closed runs to the end.
func codexWithoutBlocks(text, open, close string) string {
	var kept strings.Builder
	for {
		before, rest, found := strings.Cut(text, open)
		kept.WriteString(before)
		if !found {
			return kept.String()
		}
		_, text, _ = strings.Cut(rest, close)
	}
}

// codexCopyKey groups the records that can be a response and its event.
type codexCopyKey struct {
	segment    int
	ownership  CodexOwnership
	nativeType string
	user       bool
	text       string
	media      bool
}

// joinCopies finds each response and event that report one item under two ids,
// and leaves one of them. Codex gives the event of a typed message an id of its
// own, and older records have none. The two say the same, so each record
// answers at most one other: two messages with the same words are two pairs.
func (state *codexReplayState) joinCopies() {
	if !state.hasLoneEvent() {
		return
	}
	waiting := map[string]map[codexCopyKey][]int{codexTypeResponse: {}, codexTypeEventMsg: {}}
	contents := map[int]codexNodeContent{}
	for index, node := range state.nodes {
		if !codexNodeIsShown(node) || !codexHoldsText(node.NativeType) {
			continue
		}
		content := codexContentOf(node.EnvelopeType, node.Payload)
		contents[index] = content
		if state.paired[index] || !codexCanBeCopied(node.NativeType) {
			continue
		}
		other := codexTypeEventMsg
		if node.EnvelopeType == codexTypeEventMsg {
			other = codexTypeResponse
		}
		key := codexCopyKey{
			segment: node.SegmentOrdinal, ownership: node.Ownership, nativeType: node.NativeType,
			user: node.NativeRole == string(RoleUser), text: content.comparable(),
		}
		key.media = key.text == "" && content.media > 0
		indexes := waiting[other][key]
		if len(indexes) == 0 {
			waiting[node.EnvelopeType][key] = append(waiting[node.EnvelopeType][key], index)
			continue
		}
		first := indexes[len(indexes)-1]
		waiting[other][key] = indexes[:len(indexes)-1]
		state.joinPair(first, index, contents)
	}
	state.dropRepeatedText(contents)
}

// hasLoneEvent reports whether an event with text has found no response by id.
func (state *codexReplayState) hasLoneEvent() bool {
	for index, node := range state.nodes {
		if node.EnvelopeType == codexTypeEventMsg && !state.paired[index] && codexHoldsText(node.NativeType) {
			return true
		}
	}
	return false
}

func codexHoldsText(nativeType string) bool {
	return codexCanBeCopied(nativeType) || codexRepeatsMessage(nativeType)
}

// codexCanBeCopied reports whether Codex writes the item as a response and as an
// event that say the same.
func codexCanBeCopied(nativeType string) bool {
	return nativeType == codexResponseMessage || nativeType == codexResponseReasoning
}

// codexRepeatsMessage reports whether the item's text can also be part of a
// message.
func codexRepeatsMessage(nativeType string) bool {
	return nativeType == codexItemPlan || nativeType == codexItemHookPrompt
}

func codexNodeIsShown(node CodexCapturedNode) bool {
	return node.Ownership != CodexOwnershipReverted && node.Ownership != CodexOwnershipExcluded
}

// joinPair keeps the first record's place and identity, with the content of the
// event when it holds as much as the response.
func (state *codexReplayState) joinPair(first, second int, contents map[int]codexNodeContent) {
	event, response := first, second
	if state.nodes[first].EnvelopeType == codexTypeResponse {
		event, response = second, first
	}
	source := response
	if contents[event].replaces(contents[response], codexTypeResponse) {
		source = event
	}
	eventOrdinal, responseOrdinal := state.nodes[event].Ordinal, state.nodes[response].Ordinal
	kept := &state.nodes[first]
	if source != first {
		kept.takeContent(state.nodes[second])
		contents[first] = contents[second]
	}
	if kept.ItemID == "" {
		kept.ItemID = state.nodes[second].ItemID
	}
	state.nodes[second].Ownership = CodexOwnershipExcluded
	state.paired[first], state.paired[second] = true, true
	state.correlations = append(state.correlations, CodexCapturedCorrelation{
		Kind:            CodexCorrelationPairedResponseEvent,
		ItemID:          kept.ItemID,
		EventOrdinal:    codexInt64Ptr(eventOrdinal),
		ResponseOrdinal: codexInt64Ptr(responseOrdinal),
		Refs:            []schema.SourceEntryRef{kept.Ref},
	})
}

// takeContent replaces what the node says and keeps which node it is.
func (node *CodexCapturedNode) takeContent(from CodexCapturedNode) {
	node.SegmentOrdinal = from.SegmentOrdinal
	node.Ordinal = from.Ordinal
	node.LineIndex = from.LineIndex
	node.ByteStart = from.ByteStart
	node.ByteEndExclusive = from.ByteEndExclusive
	node.EnvelopeType = from.EnvelopeType
	node.NativeType = from.NativeType
	node.NativeRole = from.NativeRole
	node.TurnID = from.TurnID
	node.Payload = from.Payload
	node.TimestampMs = from.TimestampMs
	if from.CallID != "" {
		node.CallID = from.CallID
	}
	if bodyChangedMetadata(from.Metadata) {
		node.Metadata = from.Metadata
	}
}

// dropRepeatedText leaves out the event of a plan or a hook when a message
// already holds its text: Codex writes a plan inside the reply that made it,
// and sends a hook's text to the model as a user message.
func (state *codexReplayState) dropRepeatedText(contents map[int]codexNodeContent) {
	for index := range state.nodes {
		node := &state.nodes[index]
		content := contents[index]
		if codexRepeatsMessage(node.NativeType) && content.text != "" && state.messageHolds(index, contents) {
			node.Ownership = CodexOwnershipExcluded
		}
	}
}

// messageHolds reports whether a message in the same segment has the text of
// the plan or hook at index.
func (state *codexReplayState) messageHolds(index int, contents map[int]codexNodeContent) bool {
	item := state.nodes[index]
	for other, message := range contents {
		node := state.nodes[other]
		if node.NativeType != codexResponseMessage || node.SegmentOrdinal != item.SegmentOrdinal || !codexNodeIsShown(node) {
			continue
		}
		if message.holdsPlan(item.NativeType, contents[index]) || message.holdsHookPrompt(item.NativeType, contents[index]) {
			return true
		}
	}
	return false
}

func (message codexNodeContent) holdsPlan(nativeType string, plan codexNodeContent) bool {
	if nativeType != codexItemPlan || !strings.Contains(message.text, codexPlanOpen) {
		return false
	}
	text := codexOneSpace(codexWithoutBlocks(message.text, codexCitationOpen, codexCitationClose))
	return strings.Contains(text, codexOneSpace(plan.text))
}

func (message codexNodeContent) holdsHookPrompt(nativeType string, prompt codexNodeContent) bool {
	if nativeType != codexItemHookPrompt || !strings.HasPrefix(message.text, codexHookPromptOpen) {
		return false
	}
	text := html.UnescapeString(message.text)
	return !slices.ContainsFunc(prompt.payload.Content, func(fragment codexMessageBlock) bool {
		return !strings.Contains(text, fragment.Text)
	})
}
