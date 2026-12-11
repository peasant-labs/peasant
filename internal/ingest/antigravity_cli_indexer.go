package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/schema"
)

// AntigravityCLISubagentRoleExtraKey is private persisted evidence carrying
// subagentDescriptor.role for metrics title computation; stripped before publish.
const AntigravityCLISubagentRoleExtraKey string = "subagent_role"

type antigravityCLIStepStatus string

const (
	antigravityCLIStatusRunning antigravityCLIStepStatus = "RUNNING"
	antigravityCLIStatusDone    antigravityCLIStepStatus = "DONE"
	antigravityCLIStatusError   antigravityCLIStepStatus = "ERROR"
)

type antigravityCLIRecordSource string

const (
	antigravityCLISourceUserExplicit antigravityCLIRecordSource = "USER_EXPLICIT"
	antigravityCLISourceModel        antigravityCLIRecordSource = "MODEL"
)

type antigravityCLIRecord struct {
	Type            string                     `json:"type"`
	Source          antigravityCLIRecordSource `json:"source"`
	Status          antigravityCLIStepStatus   `json:"status"`
	StepIndex       *int                       `json:"step_index"`
	CreatedAt       json.RawMessage            `json:"created_at"`
	Content         *string                    `json:"content"`
	Thinking        *string                    `json:"thinking"`
	Error           json.RawMessage            `json:"error"`
	ToolCalls       []antigravityCLIToolCall   `json:"tool_calls"`
	InputTokens     int                        `json:"input_tokens"`
	OutputTokens    int                        `json:"output_tokens"`
	CacheReadTokens int                        `json:"cache_read_tokens"`
	Model           string                     `json:"model"`
	Media           []json.RawMessage          `json:"media"`
}

type antigravityCLIToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// AntigravityCLIIndexer parses Antigravity CLI JSONL transcripts into canonical
// schema.SessionEntry rows.
type AntigravityCLIIndexer struct {
	fs             FileSystem
	fullContent    bool
	maxRecordBytes int
}

// AntigravityCLIIndexerOption configures an AntigravityCLIIndexer.
type AntigravityCLIIndexerOption func(*AntigravityCLIIndexer)

// WithAntigravityCLIFullContent disables preview truncation when full source
// content overlays are needed.
func WithAntigravityCLIFullContent(enabled bool) AntigravityCLIIndexerOption {
	return func(i *AntigravityCLIIndexer) {
		i.fullContent = enabled
	}
}

// WithAntigravityCLIMaxRecordBytes overrides the per-record scanner limit. Zero
// keeps defaults.MaxJSONLRecordBytes.
func WithAntigravityCLIMaxRecordBytes(limit int) AntigravityCLIIndexerOption {
	return func(i *AntigravityCLIIndexer) {
		i.maxRecordBytes = limit
	}
}

// NewAntigravityCLIIndexer constructs an AntigravityCLIIndexer.
func NewAntigravityCLIIndexer(fs FileSystem, opts ...AntigravityCLIIndexerOption) *AntigravityCLIIndexer {
	indexer := &AntigravityCLIIndexer{fs: fs}
	for _, opt := range opts {
		opt(indexer)
	}
	return indexer
}

var _ TranscriptIndexer = (*AntigravityCLIIndexer)(nil)
var _ VersionedTranscriptIndexer = (*AntigravityCLIIndexer)(nil)
var _ AuthoritativeTranscriptIndexer = (*AntigravityCLIIndexer)(nil)
var _ StoredContentCapturer = (*AntigravityCLIIndexer)(nil)

// SourceKind declares that Antigravity CLI entries come from a single transcript file.
func (i *AntigravityCLIIndexer) SourceKind() TranscriptSourceKind { return TranscriptSourceFile }

// IndexTranscript reads the transcript file at session.SourcePath with tolerant
// preview parsing.
func (i *AntigravityCLIIndexer) IndexTranscript(ctx context.Context, session DiscoveredSession) ([]schema.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if i.fs == nil {
		return nil, fmt.Errorf("antigravity-cli indexer: filesystem is nil")
	}
	data, err := i.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return nil, fmt.Errorf("antigravity-cli indexer: read %s: %w", session.SourcePath, err)
	}
	return i.IndexTranscriptBytes(ctx, session, data)
}

// IndexTranscriptBytes parses raw transcript bytes with tolerant preview parsing.
func (i *AntigravityCLIIndexer) IndexTranscriptBytes(ctx context.Context, session DiscoveredSession, data []byte) ([]schema.SessionEntry, error) {
	return i.indexTranscriptBytes(ctx, session, data, false)
}

// IndexTranscriptPrefixBytes parses a strict prefix of raw transcript bytes,
// holding back trailing unfinished RUNNING tool results that later records may
// settle.
func (i *AntigravityCLIIndexer) IndexTranscriptPrefixBytes(ctx context.Context, session DiscoveredSession, data []byte) ([]schema.SessionEntry, error) {
	return i.indexTranscriptBytes(ctx, session, data, true)
}

func (i *AntigravityCLIIndexer) indexTranscriptBytes(ctx context.Context, session DiscoveredSession, data []byte, prefixMode bool) ([]schema.SessionEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, _, err := i.parse(ctx, session, data, i.fullContent, nil, false, prefixMode)
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// IndexTranscriptResult verifies complete input before certifying a V1 result.
func (i *AntigravityCLIIndexer) IndexTranscriptResult(ctx context.Context, session DiscoveredSession) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	if err := ctx.Err(); err != nil {
		return nil, completion.failure(err)
	}
	if i.fs == nil {
		return nil, completion.failure(fmt.Errorf("filesystem is nil"))
	}
	data, err := i.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return nil, completion.failure(err)
	}
	return i.IndexTranscriptBytesResult(ctx, session, data)
}

// IndexTranscriptBytesResult verifies raw transcript bytes before certifying a V1 result.
func (i *AntigravityCLIIndexer) IndexTranscriptBytesResult(ctx context.Context, session DiscoveredSession, data []byte) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	entries, _, err := i.parse(ctx, session, data, i.fullContent, completion, false, false)
	return completion.result(entries, err)
}

// IndexTranscriptForCapture performs authoritative full-content indexing with
// retained-unknown extraction from session.SourcePath.
func (i *AntigravityCLIIndexer) IndexTranscriptForCapture(ctx context.Context, session DiscoveredSession) (TranscriptCaptureResult, error) {
	if i.fs == nil {
		return TranscriptCaptureResult{}, captureFailure(session, 0, fmt.Errorf("filesystem is nil"))
	}
	return captureTranscriptFile(ctx, i.fs, i, session)
}

// IndexTranscriptBytesForCapture performs authoritative full-content indexing
// with retained-unknown extraction on raw bytes.
func (i *AntigravityCLIIndexer) IndexTranscriptBytesForCapture(ctx context.Context, session DiscoveredSession, data []byte) (TranscriptCaptureResult, error) {
	return i.indexTranscriptBytesForCapture(ctx, session, data, false)
}

// IndexTranscriptPrefixBytesForCapture performs authoritative full-content
// indexing on a strict prefix of raw transcript bytes without finalizing
// trailing unfinished RUNNING tool results.
func (i *AntigravityCLIIndexer) IndexTranscriptPrefixBytesForCapture(ctx context.Context, session DiscoveredSession, data []byte) (TranscriptCaptureResult, error) {
	return i.indexTranscriptBytesForCapture(ctx, session, data, true)
}

func (i *AntigravityCLIIndexer) indexTranscriptBytesForCapture(ctx context.Context, session DiscoveredSession, data []byte, prefixMode bool) (TranscriptCaptureResult, error) {
	if session.ContentOmitted {
		return TranscriptCaptureResult{}, captureFailure(session, 0, fmt.Errorf("the stored transcript omits source records that ingest left out before writing it, so a strict capture cannot certify it as the source's own"))
	}
	completion := &indexCompletion{ctx: ctx, session: session}
	entries, ignored, err := i.parse(ctx, session, data, true, completion, true, prefixMode)
	if err != nil {
		return TranscriptCaptureResult{}, err
	}
	unknown, err := retainedUnknownEntries(entries)
	if err != nil {
		return TranscriptCaptureResult{}, err
	}
	return TranscriptCaptureResult{Entries: entries, IgnoredRecords: ignored, RetainedUnknown: unknown}, nil
}

// CaptureStoredContent hashes and validates the stored Antigravity CLI transcript.
func (i *AntigravityCLIIndexer) CaptureStoredContent(ctx context.Context, session DiscoveredSession) (ContentCaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return ContentCaptureResult{}, err
	}
	if i.fs == nil {
		return ContentCaptureResult{}, captureFailure(session, 0, fmt.Errorf("filesystem is nil"))
	}
	data, err := i.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return ContentCaptureResult{}, captureFailure(session, 0, err)
	}
	role := i.lookupSubagentRole(session)
	session.antigravitySubagentRole = &role
	inputHash := indexInputDigest(session, data, nil)
	validationSession := session
	validationSession.ContentOmitted = false
	capture, err := i.IndexTranscriptBytesForCapture(ctx, validationSession, data)
	if err != nil {
		return ContentCaptureResult{}, err
	}
	complete := !session.ContentOmitted && len(capture.RetainedUnknown) == 0
	return ContentCaptureResult{
		Entries:    capture.Entries,
		Complete:   complete,
		InputHash:  inputHash,
		InputBytes: int64(len(data)),
	}, nil
}

type antigravityCLIPendingSnapshot struct {
	output    string
	ts        *int64
	rawLen    int
	stepIndex *int
}

type antigravityCLIPendingCall struct {
	toolCallID string
	toolName   string
	running    *antigravityCLIPendingSnapshot
	finished   bool
}

type antigravityCLIActiveBatch struct {
	parentIndex    int
	calls          []*antigravityCLIPendingCall
	inFlightByStep map[int]int
	inFlightFIFO   []int
	nextUnassigned int
}

type antigravityCLIParseAssembly struct {
	sessionID   SessionID
	fullContent bool
	entries     []schema.SessionEntry
	ignored     []IgnoredSourceRecord
	nextIndex   int
	activeBatch *antigravityCLIActiveBatch
}

func (i *AntigravityCLIIndexer) parse(
	ctx context.Context,
	session DiscoveredSession,
	data []byte,
	fullContent bool,
	completion *indexCompletion,
	captureMode bool,
	prefixMode bool,
) ([]schema.SessionEntry, []IgnoredSourceRecord, error) {
	data = trimLeadingUTF8BOM(data)
	limit := productionJSONLRecordLimit(i.maxRecordBytes)
	scanner := newJSONLRecordScanner(data, limit)
	assembly := &antigravityCLIParseAssembly{
		sessionID:   session.SessionID,
		fullContent: fullContent,
	}
	var traversal unknownJSONLTraversal

	handleOversized := func(lineNum int) error {
		if scanner.SawOversized() {
			if captureMode {
				return &captureCorruptionError{err: captureFailure(session, lineNum, uncertifiableOversizedRecord(scanner.Oversized(), limit))}
			}
			if completion != nil {
				completion.line = lineNum
				return uncertifiableOversizedRecord(scanner.Oversized(), limit)
			}
		}
		if completion != nil {
			// In completion/capture mode, pre-filtered _peasant_omitted lines still
			// produce omission placeholders via scanner omissions (unless ContentOmitted
			// failed captureMode above).
			for _, at := range scanner.TakeOmissions() {
				entry, err := omissionPlaceholderEntry(session.SessionID, HarnessAntigravityCLI, assembly.nextIndex, at)
				if err != nil {
					return err
				}
				assembly.entries = append(assembly.entries, entry)
				assembly.nextIndex++
				completion.recognized++
			}
			return nil
		}
		var err error
		assembly.entries, err = appendOmissionPlaceholders(assembly.entries, scanner, session.SessionID, HarnessAntigravityCLI, &assembly.nextIndex)
		return err
	}

	failStrict := func(lineNum int, err error) error {
		if captureMode {
			return &captureCorruptionError{err: captureFailure(session, lineNum, malformedSourceRecord{cause: err})}
		}
		return err
	}

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if err := handleOversized(scanner.Line()); err != nil {
			return nil, nil, err
		}
		lineNum := scanner.Line()
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		if completion != nil {
			completion.line = lineNum
		}

		if completion != nil {
			if err := completion.record(raw); err != nil {
				return nil, nil, failStrict(lineNum, err)
			}
		}

		trimmed := raw
		if captureMode {
			filtered, unknownRecords, whole, err := prepareUnknownJSONL(HarnessAntigravityCLI, raw, lineNum, &traversal)
			if err != nil {
				return nil, nil, failStrict(lineNum, err)
			}
			for _, record := range unknownRecords {
				carrier, err := RetainedUnknownEntry(session.SessionID, assembly.nextIndex, record)
				if err != nil {
					return nil, nil, err
				}
				assembly.entries = append(assembly.entries, carrier)
				assembly.nextIndex++
			}
			if whole {
				if completion != nil {
					completion.recognized++
				}
				continue
			}
			trimmed = filtered
		}

		var rec antigravityCLIRecord
		if err := json.Unmarshal(trimmed, &rec); err != nil {
			if completion != nil {
				return nil, nil, failStrict(lineNum, err)
			}
			continue
		}
		if rec.Type == "" {
			if completion != nil {
				return nil, nil, failStrict(lineNum, fmt.Errorf("record lacks its type"))
			}
			continue
		}
		recordType, known := parseAntigravityCLIRecordType(rec.Type)
		if !known {
			continue
		}
		if completion != nil {
			if err := validateAntigravityCLIRecord(recordType, rec); err != nil {
				return nil, nil, failStrict(lineNum, err)
			}
			completion.recognized++
		}
		assembly.applyRecord(recordType, rec, len(trimmed), captureMode)
	}

	if err := handleOversized(scanner.Line()); err != nil {
		return nil, nil, err
	}
	if err := scanner.Err(); err != nil {
		if completion != nil {
			return nil, nil, failStrict(scanner.Line(), err)
		}
	}
	if !prefixMode {
		assembly.flushActiveBatch()
	}
	var subagentRole string
	if session.antigravitySubagentRole != nil {
		subagentRole = *session.antigravitySubagentRole
	} else {
		subagentRole = i.lookupSubagentRole(session)
	}
	if subagentRole != "" {
		if err := attachAntigravityCLISubagentRoleToEntries(assembly.entries, subagentRole); err != nil {
			return nil, nil, err
		}
	}
	return assembly.entries, assembly.ignored, nil
}

func validateAntigravityCLIRecord(recordType antigravityCLIRecordType, rec antigravityCLIRecord) error {
	switch recordType {
	case antigravityCLIRecordUserInput:
		if rec.Content == nil && len(rec.Media) == 0 {
			return fmt.Errorf("USER_INPUT requires content or media")
		}
		for _, item := range rec.Media {
			if err := requireJSONObject(item); err != nil {
				return fmt.Errorf("USER_INPUT media item: %w", err)
			}
		}
	case antigravityCLIRecordPlannerResponse:
		if modelName := strings.TrimSpace(rec.Model); modelName != "" {
			if _, err := schema.NewObservedModelID(modelName); err != nil {
				return fmt.Errorf("PLANNER_RESPONSE model: %w", err)
			}
		}
		if rec.InputTokens < 0 || rec.OutputTokens < 0 || rec.CacheReadTokens < 0 {
			return fmt.Errorf("PLANNER_RESPONSE token count cannot be negative")
		}
		for _, tc := range rec.ToolCalls {
			if strings.TrimSpace(tc.Name) == "" {
				return fmt.Errorf("PLANNER_RESPONSE tool_call requires name")
			}
			args := bytes.TrimSpace(tc.Args)
			if len(args) > 0 && !bytes.Equal(args, []byte("null")) {
				if err := requireJSONObject(args); err != nil {
					return fmt.Errorf("PLANNER_RESPONSE tool_call args: %w", err)
				}
			}
		}
	}
	return nil
}

func (a *antigravityCLIParseAssembly) preview(text string) string {
	if a.fullContent {
		return text
	}
	return truncateString(text, defaults.ContentPreviewLimit)
}

func (a *antigravityCLIParseAssembly) previewPtr(text string) *string {
	if text == "" {
		return nil
	}
	out := a.preview(text)
	return &out
}

func (a *antigravityCLIParseAssembly) applyRecord(recordType antigravityCLIRecordType, rec antigravityCLIRecord, rawLength int, captureMode bool) {
	ts := parseIndexTimestamp(rec.CreatedAt)
	switch recordType {
	case antigravityCLIRecordUserInput:
		a.flushActiveBatch()
		content := derefString(rec.Content)
		var extra *string
		if len(rec.Media) > 0 {
			if encoded, err := json.Marshal(map[string]int{"media_count": len(rec.Media)}); err == nil {
				s := string(encoded)
				extra = &s
			}
		}
		a.entries = append(a.entries, schema.SessionEntry{
			SessionID:      a.sessionID,
			EntryIndex:     a.nextIndex,
			Harness:        HarnessAntigravityCLI,
			Role:           RoleUser,
			EntryType:      EntryTypeText,
			TimestampMs:    ts,
			ContentPreview: a.previewPtr(content),
			Extra:          extra,
			RawByteLength:  intPointer(rawLength),
		})
		a.nextIndex++

	case antigravityCLIRecordPlannerResponse:
		a.flushActiveBatch()
		a.applyPlannerResponse(rec, ts, rawLength)

	case antigravityCLIRecordGeneric:
		a.applyGenericRecord(rec, ts, rawLength)

	case antigravityCLIRecordSystemMessage:
		a.entries = append(a.entries, schema.SessionEntry{
			SessionID:      a.sessionID,
			EntryIndex:     a.nextIndex,
			Harness:        HarnessAntigravityCLI,
			Role:           RoleSystem,
			EntryType:      EntryTypeSystem,
			TimestampMs:    ts,
			ContentPreview: a.previewPtr(derefString(rec.Content)),
			RawByteLength:  intPointer(rawLength),
		})
		a.nextIndex++

	case antigravityCLIRecordCheckpoint:
		if captureMode {
			a.ignored = append(a.ignored, IgnoredSourceRecord{
				Kind:   string(antigravityCLIRecordCheckpoint),
				Reason: IgnoredRecordControl,
			})
		}

	case antigravityCLIRecordErrorMessage:
		output := joinAntigravityText(derefString(rec.Content), antigravityCLIErrorText(rec.Error))
		a.entries = append(a.entries, schema.SessionEntry{
			SessionID:      a.sessionID,
			EntryIndex:     a.nextIndex,
			Harness:        HarnessAntigravityCLI,
			Role:           RoleSystem,
			EntryType:      EntryTypeError,
			IsError:        true,
			TimestampMs:    ts,
			ContentPreview: a.previewPtr(output),
			RawByteLength:  intPointer(rawLength),
		})
		a.nextIndex++
	}
}

func (a *antigravityCLIParseAssembly) applyPlannerResponse(rec antigravityCLIRecord, ts *int64, rawLength int) {
	parentIndex := a.nextIndex
	content := derefString(rec.Content)
	thinking := derefString(rec.Thinking)
	errText := antigravityCLIErrorText(rec.Error)
	if content == "" && rec.Status == antigravityCLIStatusError && errText != "" {
		content = errText
	}

	hasProse := content != ""
	hasTools := len(rec.ToolCalls) > 0
	hasThinking := thinking != ""
	entryType := assistantEntryType(hasProse, hasTools, hasThinking)

	var tokensIn, tokensOut *int
	if rec.InputTokens > 0 {
		v := rec.InputTokens
		tokensIn = &v
	}
	if rec.OutputTokens > 0 {
		v := rec.OutputTokens
		tokensOut = &v
	}

	extraMap := make(map[string]any)
	if rec.CacheReadTokens > 0 {
		extraMap["cache_read"] = rec.CacheReadTokens
	}
	if modelName := strings.TrimSpace(rec.Model); modelName != "" {
		if observed, err := schema.NewObservedModelID(modelName); err == nil {
			extraMap["model_id"] = observed.String()
		}
	}
	var extraPtr *string
	if len(extraMap) > 0 {
		if encoded, err := json.Marshal(extraMap); err == nil {
			s := string(encoded)
			extraPtr = &s
		}
	}

	var toolNames []string
	for _, tc := range rec.ToolCalls {
		if name := strings.TrimSpace(tc.Name); name != "" {
			toolNames = append(toolNames, name)
		}
	}
	var toolNamesCSV *string
	if len(toolNames) > 0 {
		joined := strings.Join(toolNames, ",")
		toolNamesCSV = &joined
	}

	a.entries = append(a.entries, schema.SessionEntry{
		SessionID:      a.sessionID,
		EntryIndex:     parentIndex,
		Harness:        HarnessAntigravityCLI,
		Role:           RoleAssistant,
		EntryType:      entryType,
		TimestampMs:    ts,
		ContentPreview: a.previewPtr(content),
		TokensIn:       tokensIn,
		TokensOut:      tokensOut,
		HasToolUse:     hasTools,
		HasThinking:    hasThinking,
		ToolNamesCSV:   toolNamesCSV,
		IsError:        rec.Status == antigravityCLIStatusError,
		Extra:          extraPtr,
		RawByteLength:  intPointer(rawLength),
	})
	a.nextIndex++

	if hasThinking {
		parentRef := parentIndex
		a.entries = append(a.entries, schema.SessionEntry{
			SessionID:      a.sessionID,
			EntryIndex:     a.nextIndex,
			Harness:        HarnessAntigravityCLI,
			Role:           RoleAssistant,
			EntryType:      EntryTypeThinking,
			Depth:          1,
			ParentIndex:    &parentRef,
			HasThinking:    true,
			TimestampMs:    ts,
			ContentPreview: a.previewPtr(thinking),
			RawByteLength:  intPointer(rawLength),
		})
		a.nextIndex++
	}

	if !hasTools {
		return
	}

	batch := &antigravityCLIActiveBatch{
		parentIndex:    parentIndex,
		calls:          make([]*antigravityCLIPendingCall, 0, len(rec.ToolCalls)),
		inFlightByStep: make(map[int]int),
	}
	for k, tc := range rec.ToolCalls {
		callID := strings.TrimSpace(tc.ID)
		if callID == "" {
			callID = fmt.Sprintf("antigravity-call-%d-%d", parentIndex, k)
		}
		toolName := strings.TrimSpace(tc.Name)
		if toolName == "" {
			toolName = "unknown"
		}
		toolKind := classifyAntigravityToolKind(toolName)
		toolInput := antigravityCLIToolInput(tc.Args)
		parentRef := parentIndex

		a.entries = append(a.entries, schema.SessionEntry{
			SessionID:     a.sessionID,
			EntryIndex:    a.nextIndex,
			Harness:       HarnessAntigravityCLI,
			Role:          RoleAssistant,
			EntryType:     EntryTypeToolUse,
			Depth:         1,
			ParentIndex:   &parentRef,
			TimestampMs:   ts,
			HasToolUse:    true,
			ToolCallID:    &callID,
			ToolNamesCSV:  &toolName,
			ToolKind:      &toolKind,
			ToolInput:     toolInput,
			RawByteLength: intPointer(rawLength),
		})
		a.nextIndex++

		batch.calls = append(batch.calls, &antigravityCLIPendingCall{
			toolCallID: callID,
			toolName:   toolName,
		})
	}
	a.activeBatch = batch
}

func (a *antigravityCLIParseAssembly) applyGenericRecord(rec antigravityCLIRecord, ts *int64, rawLength int) {
	output := joinAntigravityText(derefString(rec.Content), antigravityCLIErrorText(rec.Error))
	canPair := a.activeBatch != nil && (rec.Source == "" || rec.Source == antigravityCLISourceModel)
	if canPair {
		if callIdx, ok := a.matchBatchCall(rec); ok {
			call := a.activeBatch.calls[callIdx]
			if rec.Status == antigravityCLIStatusRunning {
				call.running = &antigravityCLIPendingSnapshot{
					output:    output,
					ts:        ts,
					rawLen:    rawLength,
					stepIndex: rec.StepIndex,
				}
				if rec.StepIndex != nil {
					a.activeBatch.inFlightByStep[*rec.StepIndex] = callIdx
				}
				if !slices.Contains(a.activeBatch.inFlightFIFO, callIdx) {
					a.activeBatch.inFlightFIFO = append(a.activeBatch.inFlightFIFO, callIdx)
				}
				return
			}
			if call.running != nil {
				if output == "" && call.running.output != "" {
					output = call.running.output
				}
				a.clearInFlight(callIdx, call.running.stepIndex)
				call.running = nil
			}
			call.finished = true
			a.emitToolResult(a.activeBatch.parentIndex, call, output, rec.Status == antigravityCLIStatusError, ts, rawLength)
			return
		}
	}

	// Orphan GENERIC emits at depth 0 under RoleSystem so it stays visible
	// without inflating schema.IsConversationTurn.
	entryType := EntryTypeSystem
	isErr := false
	if rec.Status == antigravityCLIStatusError {
		entryType = EntryTypeError
		isErr = true
	}
	a.entries = append(a.entries, schema.SessionEntry{
		SessionID:      a.sessionID,
		EntryIndex:     a.nextIndex,
		Harness:        HarnessAntigravityCLI,
		Role:           RoleSystem,
		EntryType:      entryType,
		IsError:        isErr,
		TimestampMs:    ts,
		ContentPreview: a.previewPtr(output),
		RawByteLength:  intPointer(rawLength),
	})
	a.nextIndex++
}

func (a *antigravityCLIParseAssembly) matchBatchCall(rec antigravityCLIRecord) (int, bool) {
	batch := a.activeBatch
	if batch == nil {
		return 0, false
	}
	if rec.StepIndex != nil {
		if idx, ok := batch.inFlightByStep[*rec.StepIndex]; ok && !batch.calls[idx].finished {
			return idx, true
		}
	} else if rec.Status != antigravityCLIStatusRunning && len(batch.inFlightFIFO) > 0 {
		for _, idx := range batch.inFlightFIFO {
			if !batch.calls[idx].finished {
				return idx, true
			}
		}
	}
	if batch.nextUnassigned < len(batch.calls) {
		idx := batch.nextUnassigned
		batch.nextUnassigned++
		return idx, true
	}
	return 0, false
}

func (a *antigravityCLIParseAssembly) clearInFlight(callIdx int, stepIndex *int) {
	batch := a.activeBatch
	if batch == nil {
		return
	}
	if stepIndex != nil {
		if current, ok := batch.inFlightByStep[*stepIndex]; ok && current == callIdx {
			delete(batch.inFlightByStep, *stepIndex)
		}
	}
	for k, existing := range batch.inFlightFIFO {
		if existing == callIdx {
			batch.inFlightFIFO = append(batch.inFlightFIFO[:k], batch.inFlightFIFO[k+1:]...)
			break
		}
	}
}

func (a *antigravityCLIParseAssembly) flushActiveBatch() {
	batch := a.activeBatch
	if batch == nil {
		return
	}
	for _, call := range batch.calls {
		if call.finished || call.running == nil {
			continue
		}
		call.finished = true
		a.emitToolResult(batch.parentIndex, call, call.running.output, false, call.running.ts, call.running.rawLen)
		call.running = nil
	}
	a.activeBatch = nil
}

func (a *antigravityCLIParseAssembly) emitToolResult(
	parentIndex int,
	call *antigravityCLIPendingCall,
	output string,
	isError bool,
	ts *int64,
	rawLength int,
) {
	parentRef := parentIndex
	callID := call.toolCallID
	toolName := call.toolName
	preview := a.previewPtr(output)
	a.entries = append(a.entries, schema.SessionEntry{
		SessionID:      a.sessionID,
		EntryIndex:     a.nextIndex,
		Harness:        HarnessAntigravityCLI,
		Role:           RoleTool,
		EntryType:      EntryTypeToolResult,
		Depth:          1,
		ParentIndex:    &parentRef,
		TimestampMs:    ts,
		ToolCallID:     &callID,
		ToolNamesCSV:   &toolName,
		ToolOutput:     preview,
		ContentPreview: preview,
		IsError:        isError,
		RawByteLength:  intPointer(rawLength),
	})
	a.nextIndex++
}

func classifyAntigravityToolKind(toolName string) schema.ToolCallKind {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "replace_file_content", "multi_replace_file_content", "write_to_file":
		return schema.ToolCallKindEdit
	case "command_status", "send_command_input", "read_terminal":
		return schema.ToolCallKindExecute
	case "read_url_content":
		return schema.ToolCallKindFetch
	case "view_file_outline", "view_code_item":
		return schema.ToolCallKindRead
	}
	if kind := classifyCursorToolKind(toolName); kind != schema.ToolCallKindOther {
		return kind
	}
	return classifyToolKind(toolName)
}

func antigravityCLIToolInput(raw json.RawMessage) *string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err == nil {
		s := buf.String()
		return &s
	}
	s := string(trimmed)
	return &s
}

func antigravityCLIErrorText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var text string
	if json.Unmarshal(trimmed, &text) == nil {
		return text
	}
	var buf bytes.Buffer
	if json.Compact(&buf, trimmed) == nil {
		return buf.String()
	}
	return string(trimmed)
}

func joinAntigravityText(primary, secondary string) string {
	switch {
	case primary != "" && secondary != "":
		return primary + "\n" + secondary
	case primary != "":
		return primary
	default:
		return secondary
	}
}

func (i *AntigravityCLIIndexer) lookupSubagentRole(session DiscoveredSession) string {
	if i == nil || i.fs == nil || session.SessionID == "" {
		return ""
	}
	if src := strings.TrimSpace(session.SourcePath.String()); src != "" {
		debugPath := filepath.Join(filepath.Dir(filepath.Clean(src)), defaults.DirDebug.String(), session.SessionID.String()+antigravityExtJSON)
		if meta, matched, decided, err := readAntigravityCLISubagentFile(i.fs, debugPath, session.ParentUUID, session.SessionID); err == nil && decided {
			if matched {
				return meta.role
			}
			return ""
		}
	}
	if session.ParentUUID != nil && *session.ParentUUID != session.SessionID {
		if root := antigravityCLIRootForSession(session); root != "" {
			subPath := antigravityCLISubagentPath(root, *session.ParentUUID, session.SessionID)
			if meta, matched, decided, err := readAntigravityCLISubagentFile(i.fs, subPath, session.ParentUUID, session.SessionID); err == nil && decided && matched {
				return meta.role
			}
		}
	}
	return ""
}

func attachAntigravityCLISubagentRoleToEntries(entries []schema.SessionEntry, role string) error {
	for idx := range entries {
		if IsRetainedUnknownCarrier(entries[idx]) || isOmissionPlaceholder(entries[idx]) {
			continue
		}
		updated, err := attachAntigravityCLISubagentRole(entries[idx].Extra, role)
		if err != nil {
			return err
		}
		entries[idx].Extra = updated
		return nil
	}
	return nil
}

func attachAntigravityCLISubagentRole(existing *string, role string) (*string, error) {
	if existing == nil {
		encoded, err := json.Marshal(map[string]string{
			AntigravityCLISubagentRoleExtraKey: role,
		})
		if err != nil {
			return nil, err
		}
		s := string(encoded)
		return &s, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*existing), &fields); err != nil {
		return nil, fmt.Errorf("antigravity-cli: decode existing entry extra before attaching subagent role: %w", err)
	}
	if fields == nil {
		fields = make(map[string]json.RawMessage, 1)
	}
	encodedRole, err := json.Marshal(role)
	if err != nil {
		return nil, err
	}
	fields[AntigravityCLISubagentRoleExtraKey] = encodedRole
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	s := string(encoded)
	return &s, nil
}

func decodeAntigravityCLISubagentRoleFields(entry schema.SessionEntry) (map[string]json.RawMessage, string, bool, error) {
	if entry.Harness != HarnessAntigravityCLI || entry.Extra == nil {
		return nil, "", false, nil
	}
	if IsRetainedUnknownCarrier(entry) || isOmissionPlaceholder(entry) {
		return nil, "", false, nil
	}
	rawBytes := []byte(*entry.Extra)
	if err := schema.ScanRawJSONDocument(rawBytes, schema.RawJSONPathPolicy{
		MaxDocumentBytes: max(len(rawBytes), 8<<20),
		MaxDocumentDepth: 64,
	}); err != nil {
		return nil, "", false, fmt.Errorf("antigravity-cli: decode entry extra JSON: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawBytes, &fields); err != nil {
		return nil, "", false, fmt.Errorf("antigravity-cli: decode entry extra JSON: %w", err)
	}
	if fields == nil {
		return nil, "", false, fmt.Errorf("antigravity-cli: entry extra JSON must be an object")
	}
	raw, present := fields[AntigravityCLISubagentRoleExtraKey]
	if !present {
		return fields, "", false, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, "", false, fmt.Errorf("antigravity-cli: entry extra %q cannot be null", AntigravityCLISubagentRoleExtraKey)
	}
	var role string
	if err := json.Unmarshal(raw, &role); err != nil {
		return nil, "", false, fmt.Errorf("antigravity-cli: decode entry extra %q: %w", AntigravityCLISubagentRoleExtraKey, err)
	}
	if !utf8.ValidString(role) {
		return nil, "", false, fmt.Errorf("antigravity-cli: entry extra %q contains invalid UTF-8", AntigravityCLISubagentRoleExtraKey)
	}
	trimmed := strings.TrimSpace(role)
	if trimmed == "" {
		return nil, "", false, fmt.Errorf("antigravity-cli: entry extra %q cannot be empty", AntigravityCLISubagentRoleExtraKey)
	}
	return fields, trimmed, true, nil
}

// DecodeAntigravityCLISubagentRole extracts private subagentDescriptor.role
// evidence attached to an Antigravity CLI SessionEntry, if present.
func DecodeAntigravityCLISubagentRole(entry schema.SessionEntry) (string, bool, error) {
	_, role, ok, err := decodeAntigravityCLISubagentRoleFields(entry)
	return role, ok, err
}

// StripAntigravityCLIPrivateExtra removes private Antigravity CLI metadata keys
// from SessionEntry.Extra before outbound publication, preserving any wire keys.
func StripAntigravityCLIPrivateExtra(entry schema.SessionEntry) (*string, error) {
	fields, _, present, err := decodeAntigravityCLISubagentRoleFields(entry)
	if err != nil {
		return nil, err
	}
	if !present {
		return entry.Extra, nil
	}
	delete(fields, AntigravityCLISubagentRoleExtraKey)
	if len(fields) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	s := string(encoded)
	return &s, nil
}

var _ IndexerSessionNamer = (*AntigravityCLIIndexer)(nil)

// ExtractIndexedSessionNames extracts the recorded Antigravity CLI subagent
// role from typed entry extensions as a harness-tier session name candidate.
func (i *AntigravityCLIIndexer) ExtractIndexedSessionNames(entries []schema.SessionEntry) (SessionNameCandidates, error) {
	var candidates SessionNameCandidates
	for _, entry := range entries {
		if entry.Harness != schema.HarnessAntigravityCLI {
			continue
		}
		role, ok, err := DecodeAntigravityCLISubagentRole(entry)
		if err != nil {
			return SessionNameCandidates{}, fmt.Errorf("read the typed evidence of indexed row %d of session %s while looking for its harness-native name: %w; prior metrics were preserved; reindex the session, then recompute", entry.EntryIndex, entry.SessionID, err)
		}
		if ok {
			roleCopy := role
			candidates.HarnessName = &roleCopy
		}
	}
	return candidates, nil
}
