package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/schema"
)

// StrikeIndexer parses Strike's event JSONL into the existing SessionEntry tree.
type StrikeIndexer struct {
	retainUnknown bool
	fs            FileSystem
	fullContent   bool
	// maxRecordBytes is the per-record read limit. Zero means the
	// production limit; a test injects a small one so it can prove the
	// over-limit path without building a record of production size.
	maxRecordBytes int
}

type StrikeIndexerOption func(*StrikeIndexer)

// WithStrikeFullContent disables preview truncation for detail/export overlays.
func WithStrikeFullContent(enabled bool) StrikeIndexerOption {
	return func(indexer *StrikeIndexer) { indexer.fullContent = enabled }
}

// WithStrikeMaxRecordBytes sets the per-record read limit. Zero keeps the
// production limit defaults.MaxJSONLRecordBytes. Passing the limit here
// keeps it out of any global, so tests that inject a small one stay safe
// to run in parallel.
func WithStrikeMaxRecordBytes(limit int) StrikeIndexerOption {
	return func(idx *StrikeIndexer) { idx.maxRecordBytes = limit }
}

var _ TranscriptIndexer = (*StrikeIndexer)(nil)

// SourceKind reports that Strike's entries come from a single file; every entry is in its bytes.
func (idx *StrikeIndexer) SourceKind() TranscriptSourceKind { return TranscriptSourceFile }

// NewStrikeIndexer creates a StrikeIndexer with an injected filesystem.
func NewStrikeIndexer(fs FileSystem, options ...StrikeIndexerOption) *StrikeIndexer {
	indexer := &StrikeIndexer{fs: fs}
	for _, option := range options {
		option(indexer)
	}
	return indexer
}

func (i *StrikeIndexer) IndexTranscript(_ context.Context, session DiscoveredSession) ([]schema.SessionEntry, error) {
	data, err := i.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return nil, fmt.Errorf("strike indexer: read %s: %w", session.SourcePath, err)
	}
	return i.parse(session.SessionID, data), nil
}

func (i *StrikeIndexer) IndexTranscriptBytes(_ context.Context, session DiscoveredSession, data []byte) ([]schema.SessionEntry, error) {
	return i.parse(session.SessionID, data), nil
}

var _ VersionedTranscriptIndexer = (*StrikeIndexer)(nil)
var _ StoredContentCapturer = (*StrikeIndexer)(nil)

// CaptureStoredContent reports the retained Strike transcript's own
// completeness. Ingest removes oversized records before the artifact is
// written (filterStrikeOversizedRecords) and records that in the metadata
// diagnostics, so a stored artifact carrying that mark is known to omit
// rows: it is captured as incomplete, never certified. A missing metadata
// sidecar does not omit conversation rows and does not affect completeness.
func (i *StrikeIndexer) CaptureStoredContent(ctx context.Context, session DiscoveredSession) (ContentCaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return ContentCaptureResult{}, err
	}
	data, err := i.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return ContentCaptureResult{}, captureFailure(session, 0, err)
	}
	inputHash := indexInputDigest(session, data, nil)
	// Validate all surviving records even when an earlier filter omitted some.
	// Unknown evidence remains retained; neither condition certifies backfill.
	validationSession := session
	validationSession.ContentOmitted = false
	capture, err := i.IndexTranscriptBytesForCapture(ctx, validationSession, data)
	if err != nil {
		return ContentCaptureResult{}, err
	}
	complete := !session.ContentOmitted && len(capture.RetainedUnknown) == 0
	return ContentCaptureResult{Entries: capture.Entries, Complete: complete, InputHash: inputHash, InputBytes: int64(len(data))}, nil
}

// IndexTranscriptResult verifies completion before authorizing persistent replacement.
func (i *StrikeIndexer) IndexTranscriptResult(ctx context.Context, session DiscoveredSession) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	if err := ctx.Err(); err != nil {
		return nil, completion.failure(err)
	}
	data, err := i.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return nil, completion.failure(err)
	}
	return i.IndexTranscriptBytesResult(ctx, session, data)
}

// IndexTranscriptBytesResult verifies stored bytes, not native retention completeness.
func (i *StrikeIndexer) IndexTranscriptBytesResult(ctx context.Context, session DiscoveredSession, data []byte) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	entries, err := i.parseWithCompletion(session.SessionID, data, completion)
	return completion.result(entries, err)
}

type strikeContentKind uint8

const (
	strikeContentNone strikeContentKind = iota
	strikeContentReasoning
	strikeContentText
)

type strikeParentState struct {
	position    int
	entryIndex  int
	content     strings.Builder
	contentKind strikeContentKind
}

type strikeCallState struct {
	parentIndex int
	name        string
	outputs     []string
	isError     bool
}

type strikeAssembly struct {
	sessionID       SessionID
	fullContent     bool
	entries         []schema.SessionEntry
	nextIndex       int
	parents         map[string]*strikeParentState
	turnParents     map[string]string
	ordinalParents  map[int]string
	calls           map[string]*strikeCallState
	processCalls    map[string]string
	currentTurnID   string
	currentOrdinal  int
	fallbackCounter int
}

func (i *StrikeIndexer) parse(sessionID SessionID, data []byte) []schema.SessionEntry {
	entries, _ := i.parseWithCompletion(sessionID, data, nil)
	return entries
}

func (i *StrikeIndexer) parseWithCompletion(sessionID SessionID, data []byte, completion *indexCompletion) ([]schema.SessionEntry, error) {
	var traversal unknownJSONLTraversal
	a := &strikeAssembly{
		sessionID:      sessionID,
		fullContent:    i.fullContent,
		parents:        make(map[string]*strikeParentState),
		turnParents:    make(map[string]string),
		ordinalParents: make(map[int]string),
		calls:          make(map[string]*strikeCallState),
		processCalls:   make(map[string]string),
	}

	var parseErr error
	forEachStrikeRecord(data, func(line int, raw []byte) {
		if parseErr != nil {
			return
		}
		if completion != nil {
			completion.line = line
		}
		// The limit this indexer was GIVEN, not the production constant: an
		// injected limit that nothing reads makes the registry option inert
		// for Strike alone and lets an over-limit record reach the parser.
		if strikeRecordTooLarge(raw, i.maxRecordBytes) {
			if completion != nil {
				parseErr = fmt.Errorf("record exceeds the %d-byte supported processing limit; it was not silently omitted", productionJSONLRecordLimit(i.maxRecordBytes))
			}
			return
		}
		if at, isOmission := parseOmittedRecordSentinel(raw); isOmission {
			// Peasant's own stand-in for a record ingest omitted. It is not a
			// Strike event: it becomes the placeholder entry that holds the
			// omitted record's position in the indexed transcript.
			entry, placeholderErr := omissionPlaceholderEntry(a.sessionID, HarnessStrike, a.nextIndex, at)
			if placeholderErr != nil {
				parseErr = placeholderErr
				return
			}
			a.entries = append(a.entries, entry)
			a.nextIndex++
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			return
		}
		if i.retainUnknown {
			filtered, records, whole, err := prepareUnknownJSONL(HarnessStrike, raw, line, &traversal)
			if err != nil {
				parseErr = err
				return
			}
			// Strike coalesces deltas into existing parents. Keep unknowns as
			// independent evidence entries with their physical coordinates.
			for _, record := range records {
				carrier, err := RetainedUnknownEntry(sessionID, a.nextIndex, record)
				if err != nil {
					parseErr = err
					return
				}
				a.entries = append(a.entries, carrier)
				a.nextIndex++
			}
			if whole {
				return
			}
			trimmed = filtered
		}
		var envelope strikeEnvelope
		if completion != nil {
			if err := completion.record(trimmed); err != nil {
				parseErr = err
				return
			}
		}
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			if completion != nil {
				parseErr = err
			}
			return
		}
		if completion != nil && envelope.Type == "" {
			parseErr = fmt.Errorf("record lacks its event type")
			return
		}
		if !isKnownStrikeEvent(envelope.Type) {
			return
		}
		if envelope.Type == strikeEventSessionHeader {
			if completion != nil {
				completion.recognized++
			}
			return
		}
		if completion != nil {
			if err := requireJSONObject(envelope.Data); err != nil {
				parseErr = fmt.Errorf("event data: %w", err)
				return
			}
		}
		event, err := decodeStrikeEvent(envelope.Type, envelope.Data)
		if err != nil {
			if completion != nil {
				parseErr = err
			}
			return
		}
		if completion != nil {
			completion.recognized++
		}
		a.applyDecodedEvent(envelope, event, len(trimmed))
	})

	return a.entries, parseErr
}

func (a *strikeAssembly) applyDecodedEvent(envelope strikeEnvelope, event strikeEventData, rawLength int) {
	timestamp := parseIndexTimestamp(envelope.Time)

	switch envelope.Type {
	case strikeEventUserMessage:
		a.beginTurn(event.TurnID)
		content := strikeEventText(event)
		if content != "" {
			a.appendUser(content, timestamp, rawLength)
		}

	case strikeEventTurnStarted:
		a.beginTurn(event.TurnID)

	case strikeEventAgentMessage, strikeEventTurnSteered:
		// A teammate message or a steer is injected into this agent's
		// context as input; keep it as a user turn rather than dropping it.
		if event.Text != "" {
			a.appendUser(event.Text, timestamp, rawLength)
		}

	case strikeEventAssistantText, strikeEventAssistantTextDelta, strikeEventMessageDelta, strikeEventTextDelta:
		content := strikeEventText(event)
		if content == "" {
			return
		}
		key := a.eventKey(event)
		parent := a.ensureParent(key, event, timestamp, rawLength, EntryTypeText)
		a.appendParentContent(parent, strikeContentText, content)

	case strikeEventReasoning, strikeEventReasoningDelta, strikeEventReasoningDeltaWire, strikeEventThinkingDelta:
		content := strikeReasoningText(event)
		if content == "" {
			return
		}
		key := a.eventKey(event)
		parent := a.ensureParent(key, event, timestamp, rawLength, EntryTypeThinking)
		a.appendParentContent(parent, strikeContentReasoning, content)

	case strikeEventToolBegin:
		a.beginTool(event, timestamp, rawLength)

	case strikeEventToolOutput:
		a.appendCallOutput(event.CallID, a.outputText(event))

	case strikeEventProcessStarted:
		if event.ProcessID != "" && event.CallID != "" {
			a.processCalls[event.ProcessID] = event.CallID
		}

	case strikeEventProcessOutput:
		callID := event.CallID
		if callID == "" {
			callID = a.processCalls[event.ProcessID]
		}
		a.appendCallOutput(callID, a.outputText(event))

	case strikeEventProcessExited:
		callID := event.CallID
		if callID == "" {
			callID = a.processCalls[event.ProcessID]
		}
		a.finishProcess(callID, event)

	case strikeEventToolEnd:
		a.endTool(event, timestamp, rawLength)

	case strikeEventUsageReported:
		if parent := a.lookupParent(event); parent != nil {
			in, inKnown, out, outKnown := strikeUsageCounts(event)
			if inKnown {
				a.entries[parent.position].TokensIn = &in
			}
			if outKnown {
				a.entries[parent.position].TokensOut = &out
			}
		}

	case strikeEventTurnCompleted:
		if parent := a.lookupParent(event); parent != nil {
			if reason, ok := strikeStopReason(event.StopReason); ok {
				a.entries[parent.position].StopReason = &reason
			}
		}
	}
}

func (a *strikeAssembly) beginTurn(turnID string) {
	if turnID != "" {
		if turnID == a.currentTurnID {
			return
		}
		if _, exists := a.turnParents[turnID]; exists {
			a.currentTurnID = turnID
			return
		}
	}
	a.currentOrdinal++
	a.currentTurnID = turnID
}

func (a *strikeAssembly) eventKey(event strikeEventData) string {
	if event.ProviderRequestID != "" {
		return "request:" + event.ProviderRequestID
	}
	if event.TurnID != "" {
		return "turn:" + event.TurnID
	}
	if a.currentOrdinal > 0 {
		return fmt.Sprintf("ordinal:%d", a.currentOrdinal)
	}
	a.fallbackCounter++
	return fmt.Sprintf("event:%d", a.fallbackCounter)
}

func (a *strikeAssembly) ensureParent(key string, event strikeEventData, timestamp *int64, rawLength int, entryType EntryType) *strikeParentState {
	if parent := a.parents[key]; parent != nil {
		return parent
	}
	entry := schema.SessionEntry{
		SessionID:     a.sessionID,
		EntryIndex:    a.nextIndex,
		Harness:       HarnessStrike,
		EntryType:     entryType,
		Role:          RoleAssistant,
		TimestampMs:   timestamp,
		Depth:         0,
		RawByteLength: intPointer(rawLength),
	}
	a.entries = append(a.entries, entry)
	parent := &strikeParentState{position: len(a.entries) - 1, entryIndex: a.nextIndex}
	a.parents[key] = parent
	a.nextIndex++
	if event.TurnID != "" {
		a.turnParents[event.TurnID] = key
	}
	if a.currentOrdinal > 0 {
		a.ordinalParents[a.currentOrdinal] = key
	}
	return parent
}

func (a *strikeAssembly) lookupParent(event strikeEventData) *strikeParentState {
	if event.ProviderRequestID != "" {
		if parent := a.parents["request:"+event.ProviderRequestID]; parent != nil {
			return parent
		}
	}
	if event.TurnID != "" {
		if key := a.turnParents[event.TurnID]; key != "" {
			return a.parents[key]
		}
		if parent := a.parents["turn:"+event.TurnID]; parent != nil {
			return parent
		}
	}
	if a.currentOrdinal > 0 {
		if key := a.ordinalParents[a.currentOrdinal]; key != "" {
			return a.parents[key]
		}
	}
	return nil
}

func (a *strikeAssembly) appendUser(content string, timestamp *int64, rawLength int) {
	preview := a.preview(content)
	a.entries = append(a.entries, schema.SessionEntry{
		SessionID:      a.sessionID,
		EntryIndex:     a.nextIndex,
		Harness:        HarnessStrike,
		EntryType:      EntryTypeText,
		Role:           RoleUser,
		TimestampMs:    timestamp,
		ContentPreview: &preview,
		Depth:          0,
		RawByteLength:  intPointer(rawLength),
	})
	a.nextIndex++
}

func (a *strikeAssembly) appendParentContent(parent *strikeParentState, kind strikeContentKind, content string) {
	if parent.content.Len() > 0 && parent.contentKind != kind {
		parent.content.WriteByte('\n')
	}
	parent.content.WriteString(content)
	parent.contentKind = kind
	preview := a.preview(parent.content.String())
	entry := &a.entries[parent.position]
	entry.ContentPreview = &preview
	if kind == strikeContentReasoning {
		entry.HasThinking = true
		if entry.EntryType != EntryTypeText {
			entry.EntryType = EntryTypeThinking
		}
	} else {
		entry.EntryType = EntryTypeText
	}
}

func (a *strikeAssembly) beginTool(event strikeEventData, timestamp *int64, rawLength int) {
	key := a.eventKey(event)
	parent := a.ensureParent(key, event, timestamp, rawLength, EntryTypeText)
	a.entries[parent.position].HasToolUse = true

	callID := event.CallID
	if callID == "" {
		a.fallbackCounter++
		callID = fmt.Sprintf("strike-call-%d", a.fallbackCounter)
	}
	name := event.Name
	if name == "" {
		name = event.Title
	}
	if name == "" {
		name = "unknown"
	}
	input := strikeToolInput(event.Args)
	if input == nil {
		input = strikeToolInput(event.Input)
	}
	kind := classifyToolKind(name)
	partType := string(strikeEventToolBegin)
	parentIndex := parent.entryIndex
	a.entries = append(a.entries, schema.SessionEntry{
		SessionID:     a.sessionID,
		EntryIndex:    a.nextIndex,
		Harness:       HarnessStrike,
		EntryType:     EntryTypeToolUse,
		Role:          RoleAssistant,
		TimestampMs:   timestamp,
		HasToolUse:    true,
		ToolKind:      &kind,
		ToolNamesCSV:  &name,
		ToolCallID:    &callID,
		Depth:         1,
		ParentIndex:   &parentIndex,
		ToolInput:     input,
		RawByteLength: intPointer(rawLength),
		PartType:      &partType,
	})
	a.nextIndex++
	a.calls[callID] = &strikeCallState{parentIndex: parent.entryIndex, name: name}
}

func (a *strikeAssembly) appendCallOutput(callID, output string) {
	if callID == "" || output == "" {
		return
	}
	if call := a.calls[callID]; call != nil {
		call.outputs = append(call.outputs, output)
	}
}

func (a *strikeAssembly) finishProcess(callID string, event strikeEventData) {
	call := a.calls[callID]
	if call == nil {
		return
	}
	if event.ExitCode != nil && *event.ExitCode != 0 {
		call.isError = true
		call.outputs = append(call.outputs, fmt.Sprintf("Exit code %d", *event.ExitCode))
	}
	if event.Status != "" && event.Status != "exited" {
		call.isError = true
	}
	if errorText := strikeRawValue(event.Error); errorText != nil && *errorText != "" {
		call.isError = true
		call.outputs = append(call.outputs, *errorText)
	}
}

func (a *strikeAssembly) endTool(event strikeEventData, timestamp *int64, rawLength int) {
	callID := event.CallID
	call := a.calls[callID]
	if call == nil {
		key := a.eventKey(event)
		parent := a.ensureParent(key, event, timestamp, rawLength, EntryTypeText)
		a.entries[parent.position].HasToolUse = true
		name := event.Name
		if name == "" {
			name = event.Title
		}
		if name == "" {
			name = "unknown"
		}
		if callID == "" {
			a.fallbackCounter++
			callID = fmt.Sprintf("strike-call-%d", a.fallbackCounter)
		}
		input := strikeToolInput(event.Args)
		if input == nil {
			input = strikeToolInput(event.Input)
		}
		kind := classifyToolKind(name)
		partType := string(strikeEventToolBegin)
		parentIndex := parent.entryIndex
		a.entries = append(a.entries, schema.SessionEntry{
			SessionID:     a.sessionID,
			EntryIndex:    a.nextIndex,
			Harness:       HarnessStrike,
			EntryType:     EntryTypeToolUse,
			Role:          RoleAssistant,
			TimestampMs:   timestamp,
			HasToolUse:    true,
			ToolKind:      &kind,
			ToolNamesCSV:  &name,
			ToolCallID:    &callID,
			Depth:         1,
			ParentIndex:   &parentIndex,
			ToolInput:     input,
			RawByteLength: intPointer(rawLength),
			PartType:      &partType,
		})
		a.nextIndex++
		call = &strikeCallState{parentIndex: parent.entryIndex, name: name}
		a.calls[callID] = call
	}

	if terminal := a.outputText(event); terminal != "" {
		call.outputs = append(call.outputs, terminal)
	}
	if event.IsError {
		call.isError = true
	}
	if errorText := strikeRawValue(event.Error); errorText != nil && *errorText != "" {
		call.isError = true
		call.outputs = append(call.outputs, *errorText)
	}
	output := joinStrikeOutput(call.outputs)
	preview := a.preview(output)
	partType := string(strikeEventToolEnd)
	parentIndex := call.parentIndex
	a.entries = append(a.entries, schema.SessionEntry{
		SessionID:      a.sessionID,
		EntryIndex:     a.nextIndex,
		Harness:        HarnessStrike,
		EntryType:      EntryTypeToolResult,
		Role:           RoleTool,
		TimestampMs:    timestamp,
		ContentPreview: &preview,
		IsError:        call.isError,
		ToolCallID:     &callID,
		Depth:          1,
		ParentIndex:    &parentIndex,
		ToolOutput:     &output,
		RawByteLength:  intPointer(rawLength),
		PartType:       &partType,
	})
	a.nextIndex++
}

func (a *strikeAssembly) preview(content string) string {
	if a.fullContent {
		return content
	}
	return truncateString(content, defaults.ContentPreviewLimit)
}

func strikeEventText(event strikeEventData) string {
	for _, candidate := range []string{event.Delta, event.Text} {
		if candidate != "" {
			return candidate
		}
	}
	for _, raw := range []json.RawMessage{event.Content, event.Message} {
		if value := strikeRawValue(raw); value != nil {
			return *value
		}
	}
	return ""
}

func strikeReasoningText(event strikeEventData) string {
	if event.Delta != "" {
		return event.Delta
	}
	if event.Reasoning != "" {
		return event.Reasoning
	}
	return strikeEventText(event)
}

func (a *strikeAssembly) outputText(event strikeEventData) string {
	if !a.fullContent {
		return strikeOutputText(event)
	}
	if event.StreamData != "" {
		return event.StreamData
	}
	for _, raw := range []json.RawMessage{event.Output, event.Result} {
		// Tool values are semantic JSON. Only a real JSON string can be
		// unwrapped without losing object siblings or nested structure.
		if value := strikeToolInput(raw); value != nil {
			return *value
		}
	}
	return ""
}

func strikeOutputText(event strikeEventData) string {
	if event.StreamData != "" {
		return event.StreamData
	}
	for _, raw := range []json.RawMessage{event.Output, event.Result} {
		if value := strikeRawValue(raw); value != nil {
			return *value
		}
	}
	return ""
}

func strikeRawValue(raw json.RawMessage) *string {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("[]")) {
		return nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return &text
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) == nil {
		for _, key := range []string{"text", "content", "message", "delta", "output", "result"} {
			if nested, ok := object[key]; ok {
				if value := strikeRawValue(nested); value != nil {
					return value
				}
			}
		}
	}
	compact := bytes.Buffer{}
	if json.Compact(&compact, raw) == nil {
		value := compact.String()
		return &value
	}
	value := string(raw)
	return &value
}

func strikeToolInput(raw json.RawMessage) *string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		return &text
	}
	var compact bytes.Buffer
	if json.Compact(&compact, trimmed) == nil {
		value := compact.String()
		return &value
	}
	value := string(trimmed)
	return &value
}

func joinStrikeOutput(parts []string) string {
	var output strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		if output.Len() > 0 {
			current := output.String()
			if current[len(current)-1] != '\n' && part[0] != '\n' {
				output.WriteByte('\n')
			}
		}
		output.WriteString(part)
	}
	return output.String()
}

func strikeStopReason(raw string) (schema.StopReason, bool) {
	normalized := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "-", "_"))
	var reason schema.StopReason
	switch normalized {
	case "end_turn", "stop", "completed", "complete":
		reason = schema.StopReasonEndTurn
	case "cancelled", "canceled", "abort", "aborted":
		reason = schema.StopReasonCancelled
	case "max_tokens", "length":
		reason = schema.StopReasonMaxTokens
	case "max_turn_requests", "max_turns":
		reason = schema.StopReasonMaxTurnRequests
	case "refusal", "refused":
		reason = schema.StopReasonRefusal
	default:
		return "", false
	}
	return reason, true
}

func intPointer(value int) *int { return &value }

var _ IndexerSessionNamer = (*StrikeIndexer)(nil)

// ExtractIndexedSessionNames extracts any recorded session_name extension on
// indexed Strike entries.
func (idx *StrikeIndexer) ExtractIndexedSessionNames(entries []schema.SessionEntry) (SessionNameCandidates, error) {
	return ExtractHarnessSessionNameExtra(entries), nil
}
