package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/schema"
)

// System-injected content prefixes and tags. These are harness-generated
// strings that arrive as role=user in Claude JSONL transcripts but are not
// user-authored. Each constant is the prefix (or exact match) used by
// isSystemInjectedContent to reclassify entries to role=system.
const (
	// CompactionPrefix is the leading text of a context-continuation message
	// injected when a session runs out of context.
	CompactionPrefix = "This session is being continued from a previous conversation that ran out of context. The summary below covers the earlier portion of the conversation."

	// TagSystemReminder is the opening tag for system-reminder blocks.
	TagSystemReminder = "<system-reminder>"
	// TagSystemReminderClose is the closing tag for system-reminder blocks.
	TagSystemReminderClose = "</system-reminder>"

	// TagTaskNotification is the opening tag for task-notification blocks.
	TagTaskNotification = "<task-notification>"
	// TagTaskNotificationClose is the closing tag for task-notification blocks.
	TagTaskNotificationClose = "</task-notification>"

	// TagTeammateMessage is the opening tag for teammate/subagent messages
	// injected by the harness for multi-agent coordination.
	TagTeammateMessage = "<teammate-message"
	// TagTeammateMessageClose is the closing tag for teammate messages.
	TagTeammateMessageClose = "</teammate-message>"

	// TagLocalCommand is the opening prefix for local command output
	// (stdout/stderr/caveat from user's shell commands).
	TagLocalCommand = "<local-command-"

	// TagErrorReport is the opening tag for harness-injected error reports.
	TagErrorReport = "<error-report>"
	// TagBashStdout is the opening tag for harness-injected bash output echoes.
	TagBashStdout = "<bash-stdout>"
	// TagBashInput is the opening tag for harness-injected bash input echoes.
	TagBashInput = "<bash-input>"
	// TagFeedback is the opening tag for harness-injected feedback blocks.
	TagFeedback = "<feedback>"

	// PrefixSkillBody is the leading text of a skill body injection emitted
	// when a user invokes a skill (e.g. /aura:epoch).
	PrefixSkillBody = "Base directory for this skill:"

	// ExactToolLoaded is the exact text of a tool-loaded confirmation injected
	// when a deferred tool schema is fetched.
	ExactToolLoaded = "Tool loaded."
)

// ClaudeIndexer parses Claude Code JSONL transcripts into SessionEntry slices.
type ClaudeIndexer struct {
	retainUnknown bool
	fs            FileSystem
	fullDepth     bool
	fullContent   bool
	// maxRecordBytes is the per-record read limit. Zero means the
	// production limit; a test injects a small one so it can prove the
	// over-limit path without building a record of production size.
	maxRecordBytes int
}

// ClaudeIndexerOption configures a ClaudeIndexer.
type ClaudeIndexerOption func(*ClaudeIndexer)

// WithClaudeFullDepth enables or disables full-depth content block decomposition.
// When enabled, each content block within a message becomes a depth=1 child entry.
func WithClaudeFullDepth(enabled bool) ClaudeIndexerOption {
	return func(idx *ClaudeIndexer) { idx.fullDepth = enabled }
}

// WithClaudeFullContent enables full content extraction when set to true.
// When enabled, ContentPreview is populated with the complete content string
// without truncation. Used by the export pipeline to get full transcript content.
// When disabled (default), content is truncated to defaults.ContentPreviewLimit.
func WithClaudeFullContent(enabled bool) ClaudeIndexerOption {
	return func(idx *ClaudeIndexer) { idx.fullContent = enabled }
}

// WithClaudeMaxRecordBytes sets the per-record read limit. Zero keeps the
// production limit defaults.MaxJSONLRecordBytes. Passing the limit here
// keeps it out of any global, so tests that inject a small one stay safe
// to run in parallel.
func WithClaudeMaxRecordBytes(limit int) ClaudeIndexerOption {
	return func(idx *ClaudeIndexer) { idx.maxRecordBytes = limit }
}

var _ TranscriptIndexer = (*ClaudeIndexer)(nil)
var _ VersionedTranscriptIndexer = (*ClaudeIndexer)(nil)

// IndexTranscriptResult verifies completion before authorizing persistent replacement.
func (idx *ClaudeIndexer) IndexTranscriptResult(ctx context.Context, session DiscoveredSession) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	if err := ctx.Err(); err != nil {
		return nil, completion.failure(err)
	}
	data, err := idx.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return nil, completion.failure(err)
	}
	return idx.IndexTranscriptBytesResult(ctx, session, data)
}

// IndexTranscriptBytesResult consumes precisely the supplied transcript snapshot.
func (idx *ClaudeIndexer) IndexTranscriptBytesResult(ctx context.Context, session DiscoveredSession, data []byte) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	entries, err := idx.parseJSONLWithCompletion(ctx, session.SessionID, data, completion)
	return completion.result(entries, err)
}

// SourceKind reports that Claude's entries come from a single JSONL file; every entry is in its bytes.
func (idx *ClaudeIndexer) SourceKind() TranscriptSourceKind { return TranscriptSourceFile }

// NewClaudeIndexer creates a ClaudeIndexer with an injected FileSystem.
func NewClaudeIndexer(fs FileSystem, opts ...ClaudeIndexerOption) *ClaudeIndexer {
	idx := &ClaudeIndexer{fs: fs}
	for _, opt := range opts {
		opt(idx)
	}
	return idx
}

// IndexTranscript reads a Claude JSONL transcript from disk and returns SessionEntry rows.
// Malformed lines are skipped (not fatal). Empty files return nil, nil.
func (idx *ClaudeIndexer) IndexTranscript(_ context.Context, session DiscoveredSession) ([]schema.SessionEntry, error) {
	data, err := idx.fs.ReadFile(string(session.SourcePath))
	if err != nil {
		return nil, fmt.Errorf("claude indexer: read %s: %w", session.SourcePath, err)
	}
	return idx.parseJSONL(context.Background(), session.SessionID, data)
}

// IndexTranscriptBytes parses a Claude JSONL transcript from the provided bytes.
// Used by the parallel ingest path to avoid re-reading from disk.
//
// The data must be the bytes of the transcript copy Peasant wrote, which is the
// transcript as recorded: nothing on the ingest path redacts transcript content
// at any level a user can choose.
func (idx *ClaudeIndexer) IndexTranscriptBytes(_ context.Context, session DiscoveredSession, data []byte) ([]schema.SessionEntry, error) {
	return idx.parseJSONL(context.Background(), session.SessionID, data)
}

// parseJSONL is the shared JSONL parsing kernel used by both IndexTranscript and
// IndexTranscriptBytes. Malformed lines are skipped (not fatal).
func (idx *ClaudeIndexer) parseJSONL(ctx context.Context, sessionID SessionID, data []byte) ([]schema.SessionEntry, error) {
	return idx.parseJSONLWithCompletion(ctx, sessionID, data, nil)
}

func (idx *ClaudeIndexer) parseJSONLWithCompletion(ctx context.Context, sessionID SessionID, data []byte, completion *indexCompletion) ([]schema.SessionEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return idx.parseClaudeRecords(ctx, sessionID, data, completion, false)
}

// parseClaudeRecords returns the stored entries: the source records with the
// records of one API message grouped into one reply (groupClaudeReplies).
func (idx *ClaudeIndexer) parseClaudeRecords(ctx context.Context, sessionID SessionID, data []byte, completion *indexCompletion, strict bool) ([]schema.SessionEntry, error) {
	parsed, err := idx.parseClaudeSourceRecords(ctx, sessionID, data, completion, strict)
	entries, _, groupErr := groupClaudeReplies(parsed.entries, parsed.messageIDs, idx.fullContent)
	if groupErr != nil {
		return nil, groupErr
	}
	return entries, err
}

// claudeSourceRecords is the ungrouped parse: one depth-0 entry per source
// record with its decomposed blocks, and the API message id of every reply
// record, keyed by its entry index.
type claudeSourceRecords struct {
	entries    []schema.SessionEntry
	messageIDs map[int]string
}

// parseClaudeSourceRecords keeps the decoded envelope local to one record.
// Managed candidates validate that same envelope before projecting it and
// decomposing its content; the tolerant stored index path retains its existing
// behavior.
func (idx *ClaudeIndexer) parseClaudeSourceRecords(ctx context.Context, sessionID SessionID, data []byte, completion *indexCompletion, strict bool) (claudeSourceRecords, error) {
	messageIDs := make(map[int]string)
	entries, err := idx.parseClaudeSourceEntries(ctx, sessionID, data, completion, strict, messageIDs)
	return claudeSourceRecords{entries: entries, messageIDs: messageIDs}, err
}

func (idx *ClaudeIndexer) parseClaudeSourceEntries(ctx context.Context, sessionID SessionID, data []byte, completion *indexCompletion, strict bool, messageIDs map[int]string) ([]schema.SessionEntry, error) {
	if strict {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var traversal unknownJSONLTraversal
	scanner := newJSONLRecordScanner(data, productionJSONLRecordLimit(idx.maxRecordBytes))

	var entries []schema.SessionEntry
	entryIndex := 0
	// askUserCallIDs tracks tool_call_ids of AskUserQuestion tool_use blocks seen
	// in the transcript. tool_result blocks referencing these IDs keep role=user
	// (genuine user answers) instead of being reclassified to role=tool.
	askUserCallIDs := make(map[string]bool)
	// levelState tracks the ultracode session mode in source order so each
	// assistant entry carries the level that governed it.
	var levelState claudeThinkingLevelState
	var queue claudeQueue
	prompts := claudePromptsDelivered(data)

	type replyRecordIdentity struct {
		uuid   string
		digest [sha256.Size]byte
	}
	seenReplyRecords := make(map[replyRecordIdentity]struct{})
	for scanner.Scan() {
		if strict {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		var placeholderErr error
		entries, placeholderErr = appendOmissionPlaceholders(entries, scanner, sessionID, HarnessClaudeCode, &entryIndex)
		if placeholderErr != nil {
			return entries, placeholderErr
		}
		if completion != nil {
			completion.line = scanner.Line()
		}
		raw := scanner.Bytes()
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		// Unknown-kind retention can replace trimmed with a re-encoded copy, so the
		// source size is taken first.
		sourceBytes := len(trimmed)
		if record, typed := prompts.typed[scanner.Line()]; typed {
			raw, trimmed = record, record
		}
		var unknown []RetainedUnknown
		if idx.retainUnknown {
			filtered, records, whole, err := prepareUnknownJSONL(HarnessClaudeCode, raw, scanner.Line(), &traversal)
			if err != nil {
				return nil, err
			}
			if whole {
				carrier, err := RetainedUnknownEntry(sessionID, entryIndex, records[0])
				if err != nil {
					return nil, err
				}
				carrier.RawByteLength = &sourceBytes
				if records[0].Kind == claudeQueueRecordKind {
					var queued claudeIndexLine
					if err := json.Unmarshal(raw, &queued); err == nil && len(queued.Message.Content) == 0 {
						queue.queue(len(entries), queued.Content)
					}
				}
				entries = append(entries, carrier)
				entryIndex++
				continue
			}
			trimmed, unknown = filtered, records
			if payload, unread := prompts.unread[scanner.Line()]; unread {
				record, err := claudeUnreadPrompt(payload, scanner.Line(), &traversal)
				if err != nil {
					return nil, err
				}
				unknown = append(unknown, record)
			}
		}

		var line claudeIndexLine
		decodeErr := json.Unmarshal(trimmed, &line)
		if isClaudeBookkeepingRecord(line.Type) {
			// A path that retains unknown data did this above. The others must not
			// project the message a request line repeats either.
			trimmed, line, decodeErr = []byte("{}"), claudeIndexLine{Type: line.Type}, nil
		}
		if strict {
			if decodeErr != nil {
				return nil, decodeErr
			}
			if _, omitted := parseOmittedRecordSentinel(trimmed); !omitted {
				if _, err := validateClaudeDecodedRecord(line); err != nil {
					return nil, err
				}
			}
		}
		if completion != nil {
			if err := completion.record(trimmed); err != nil {
				return nil, err
			}
			if decodeErr != nil {
				return nil, decodeErr
			}
			if line.Type == "" && line.Message.Role == "" {
				return nil, fmt.Errorf("record has neither a transcript type nor a message role")
			}
			content := line.Message.Content
			if len(content) == 0 {
				content = line.Content
			}
			if err := validateIndexContent(content); err != nil {
				return nil, err
			}
			completion.recognized++
		}
		if decodeErr == nil {
			levelState.observe(line.Type, line.Attachment)
		}
		entry, ok := claudeLineEntry(sessionID, entryIndex, trimmed, idx.fullContent, line, decodeErr)
		if ok && entry.Role == RoleAssistant {
			// The legacy thinkingMetadata.level is seed-only evidence and is
			// never stamped per turn.
			mapping, _ := levelState.governing(claudeEffortValue(line.Effort))
			entry.Extra = addThinkingLevelObservation(entry.Extra, mapping)
		}
		if !ok {
			// Malformed line — skip silently.
			entryIndex++
			continue
		}
		entry.RawByteLength = &sourceBytes
		if err := AttachRetainedUnknown(&entry, unknown); err != nil {
			return nil, err
		}
		if id, reply := claudeReplyMessageID(entry, line); reply {
			if id != "" && line.UUID != "" {
				key := replyRecordIdentity{uuid: line.UUID, digest: sha256.Sum256(raw)}
				if _, seen := seenReplyRecords[key]; seen {
					continue
				}
				seenReplyRecords[key] = struct{}{}
			}
			messageIDs[entry.EntryIndex] = id
		}
		if line.Type == claudeQueueRecordKind && len(line.Message.Content) == 0 {
			queue.queue(len(entries), line.Content)
		} else {
			_, unread := prompts.unread[scanner.Line()]
			queue.deliver(line, entry, unread)
		}
		entries = append(entries, entry)
		parentIndex := entryIndex
		entryIndex++

		// Full-depth decomposition: emit depth=1 entries for each content block.
		// An image-bearing message decomposes even when full depth is off, so
		// its text and image blocks stay in source order instead of being skipped.
		if idx.fullDepth || claudeLineHasImage(line) {
			childEntries, err := decomposeClaudeContentBlocks(ctx, idx, sessionID, &entryIndex, parentIndex, line, idx.fullContent, askUserCallIDs)
			if err != nil {
				return nil, err
			}
			// Propagate reclassified role to depth=1 children — if the parent
			// was reclassified (e.g. system-injected skill body), children must
			// inherit the reclassified role, not the original JSONL role.
			if entry.Role == RoleSystem {
				for i := range childEntries {
					childEntries[i].Role = RoleSystem
					if childEntries[i].EntryType != schema.EntryTypeImage {
						childEntries[i].EntryType = EntryTypeSystem
					}
				}
			}

			// R3: Collect AskUserQuestion tool_call_ids from depth=1 tool_use entries
			// so that subsequent tool_result blocks can be kept as role=user.
			for _, child := range childEntries {
				if child.EntryType == EntryTypeToolUse &&
					child.ToolNamesCSV != nil && *child.ToolNamesCSV == "AskUserQuestion" &&
					child.ToolCallID != nil {
					askUserCallIDs[*child.ToolCallID] = true
				}
			}

			// R2 + R6: For tool_result wrappers (depth=0 role=user where all children
			// are tool_result), reclassify the depth-0 entry to role=tool and migrate
			// content_preview from the wrapper down to its depth-1 tool_result children.
			if entry.Role == RoleUser && len(childEntries) > 0 {
				allToolResult := true
				anyAskUser := false
				for _, child := range childEntries {
					if child.EntryType != EntryTypeToolResult {
						allToolResult = false
						break
					}
					if child.Role == RoleUser { // AskUserQuestion tool_result
						anyAskUser = true
					}
				}
				if allToolResult {
					// R6: Move content_preview from depth-0 wrapper to depth-1 children
					// that have no content_preview of their own.
					if entry.ContentPreview != nil {
						for i := range childEntries {
							if childEntries[i].EntryType == EntryTypeToolResult && childEntries[i].ContentPreview == nil {
								childEntries[i].ContentPreview = entry.ContentPreview
							}
						}
						// Clear the parent's preview — it now lives on the children.
						entries[len(entries)-1].ContentPreview = nil
						entry.ContentPreview = nil
					}
					// R2: Reclassify depth-0 wrapper to role=tool unless it is a
					// mixed wrapper (some AskUserQuestion children that kept role=user).
					if !anyAskUser {
						entries[len(entries)-1].Role = RoleTool
						entries[len(entries)-1].EntryType = EntryTypeToolResult
					}
				}
			}

			entries = append(entries, childEntries...)
		}
	}

	queue.settle(sessionID, entries, idx.fullContent)

	// An omission-only scan can consume physical records without yielding an
	// iteration above. Still honor cancellation before emitting its placeholders.
	if strict {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		return entries, fmt.Errorf("claude indexer: scanner error for %s: %w", sessionID, err)
	}
	if strict && scanner.SawOversized() {
		// The classifier skips oversized physical records, while the strict
		// capture validator checks even those bytes. Preserve that distinction
		// on this exceptional path rather than silently relaxing validation.
		if _, err := validateClaudeProducerRecords(ctx, DiscoveredSession{SessionID: sessionID, Harness: HarnessClaudeCode}, data); err != nil {
			return nil, err
		}
	}

	if completion != nil && scanner.SawOversized() {
		return entries, uncertifiableOversizedRecord(scanner.Oversized(), scanner.limit)
	}
	entries, err := appendOmissionPlaceholders(entries, scanner, sessionID, HarnessClaudeCode, &entryIndex)
	if err != nil {
		return entries, err
	}
	if completion != nil {
		completion.line = scanner.Line()
	}
	return entries, nil
}

// claudeIndexLine is the minimal parsed shape for indexing (subset of claudeJSONLLine).
type claudeIndexLine struct {
	Type       string          `json:"type"`
	Subtype    string          `json:"subtype"`
	Summary    *string         `json:"summary"`
	Result     json.RawMessage `json:"result"`
	Error      json.RawMessage `json:"error"`
	UUID       string          `json:"uuid"`
	ParentUUID string          `json:"parentUuid"`
	// IsMeta is Claude Code's own marker for a user-role entry the HARNESS
	// injected rather than the human typing it: skill bodies, the
	// "[Image: original WxH, displayed at ...]" note attached to an image the
	// agent rendered, usage-limit notices, local-command caveats. It is the
	// authoritative signal — content sniffing can only ever chase the subset of
	// shapes someone has already seen.
	IsMeta           bool            `json:"isMeta"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	Timestamp        json.RawMessage `json:"timestamp"`
	StopReason       string          `json:"stop_reason"`
	Content          json.RawMessage `json:"content"` // Top-level content (system entries use this, not message.content)
	// Effort is the assistant line's resolved effort; Attachment carries the
	// nested attachment of an attachment record (ultracode mode evidence).
	// Both are decoded tolerantly by their helpers.
	Effort     json.RawMessage `json:"effort"`
	Attachment json.RawMessage `json:"attachment"`
	Message    struct {
		// ID is the API message id. Claude Code writes one message as
		// several records that share it.
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens              int `json:"input_tokens"`
			OutputTokens             int `json:"output_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		} `json:"usage,omitempty"`
	} `json:"message"`
}

// claudeContentBlock is a content block within an assistant message.
type claudeContentBlock struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Text     string `json:"text"`
	Thinking string `json:"thinking"` // Claude puts the thinking trace text here, not in `text`.
	Content  string `json:"content"`
	IsError  bool   `json:"is_error"`
}

// claudeLineEntry projects a decoded JSONL line into a SessionEntry.
// Returns (entry, true) on success, (zero, false) on parse failure.
// When fullContent is true, ContentPreview is set to the full content string
// without truncation; otherwise it is capped at defaults.ContentPreviewLimit.
func claudeLineEntry(sessionID SessionID, index int, raw []byte, fullContent bool, line claudeIndexLine, decodeErr error) (schema.SessionEntry, bool) {
	if decodeErr != nil {
		return schema.SessionEntry{}, false
	}

	entry := schema.SessionEntry{
		SessionID:  sessionID,
		EntryIndex: index,
		Harness:    HarnessClaudeCode,
	}

	// Classify entry type and role.
	entry.EntryType, entry.Role = classifyClaudeEntry(line)
	if entry.Role == RoleAssistant && ValidObservedModel(line.Message.Model) && captureModelObservation() {
		extra, marshalErr := json.Marshal(map[string]string{"model_id": line.Message.Model})
		if marshalErr == nil {
			value := string(extra)
			entry.Extra = &value
		}
	}

	// Timestamp.
	entry.TimestampMs = parseIndexTimestamp(line.Timestamp)

	// Raw byte length.
	rawLen := len(raw)
	entry.RawByteLength = &rawLen

	// Entry ID from UUID field.
	if line.UUID != "" {
		entry.EntryID = &line.UUID
	}
	if line.ParentUUID != "" {
		entry.ParentEntryID = &line.ParentUUID
	}

	// Parse content for tool use, thinking, error detection, and preview.
	var contentBlocks []claudeContentBlock
	var plainText string

	// Determine content source: prefer message.content (assistant/user entries),
	// fall back to top-level content (system entries have no message field).
	content := line.Message.Content
	if len(content) == 0 {
		content = line.Content
	}
	if len(content) == 0 {
		switch line.Type {
		case "summary":
			if line.Summary != nil {
				if summaryText := strings.TrimSpace(*line.Summary); summaryText != "" {
					if merged, mergeErr := mergeExtraStringField(entry.Extra, ClaudeSummaryExtraKey, summaryText); mergeErr == nil {
						entry.Extra = merged
					}
				}
				if fullContent {
					plainText = *line.Summary
				}
			}
		case "result":
			if fullContent {
				plainText = rawMessagePreview(line.Result)
			}
		case "system":
			if fullContent && line.Subtype == "api_error" {
				plainText = rawMessagePreview(line.Error)
			}
		}
	}

	if len(content) > 0 {
		// Try array of content blocks (assistant messages).
		if json.Unmarshal(content, &contentBlocks) != nil {
			// Try plain string (user/system messages).
			json.Unmarshal(content, &plainText)
		}
	}

	// A user prompt carried as a content-block array is one prompt, not a
	// carrier plus one subagent turn per block. Its text blocks supply the
	// carrier's complete text; a tool result makes the record a mixed wrapper
	// instead, and that path keeps its existing per-block decomposition.
	plainUserPrompt := entry.Role == RoleUser
	if plainUserPrompt {
		for _, block := range contentBlocks {
			if block.Type == "tool_result" {
				plainUserPrompt = false
				break
			}
		}
	}

	var toolNames []string
	var preview strings.Builder
	var thinkingFallback string

	if plainText != "" {
		preview.WriteString(plainText)
	}

	for _, block := range contentBlocks {
		switch block.Type {
		case "tool_use":
			entry.HasToolUse = true
			if block.Name != "" {
				toolNames = append(toolNames, block.Name)
			}
		case "thinking":
			entry.HasThinking = true
			if thinkingFallback == "" && block.Thinking != "" {
				thinkingFallback = block.Thinking
			}
		case "text":
			if block.Text == "" {
				continue
			}
			if preview.Len() == 0 {
				preview.WriteString(block.Text)
				continue
			}
			if plainUserPrompt {
				// The carrier is the whole prompt: the extension writes injected
				// editor context and the typed prompt as separate text blocks.
				preview.WriteString("\n")
				preview.WriteString(block.Text)
			}
		case "tool_result":
			if block.IsError {
				entry.IsError = true
			}
			if block.Content != "" && preview.Len() == 0 {
				preview.WriteString(block.Content)
			}
		}
	}

	// If no text/tool_result populated the preview, fall back to the thinking
	// trace so thinking-only assistant messages still surface in the UI.
	if preview.Len() == 0 && thinkingFallback != "" {
		preview.WriteString(thinkingFallback)
	}

	if len(toolNames) > 0 {
		csv := strings.Join(toolNames, ",")
		entry.ToolNamesCSV = &csv
	}

	// Reclassify empty harness entries (progress/direct/queue-operation) to system.
	// These are Claude Code harness artifacts with no content — not user input.
	if entry.Role == RoleUser && plainText == "" && len(contentBlocks) == 0 {
		switch line.Type {
		case "progress", "direct", "queue-operation":
			entry.Role = RoleSystem
			entry.EntryType = EntryTypeSystem
		}
	}

	// Inline reclassification: inspect user-role entries for system-injected content
	// or skill invocations. Uses plainText for string content, or the first text
	// block's Text field for array content (e.g., skill body injections arrive as
	// [{"type":"text","text":"Base directory for this skill: ..."}]).
	textToCheck := plainText
	if textToCheck == "" && len(contentBlocks) > 0 {
		// Extract text for system-injection check. Allow extraction when:
		// (a) ALL blocks are text, OR
		// (b) non-text blocks are all tool_result (e.g., "Tool loaded." + tool results)
		// In case (b), the text is ancillary to tool completion but is still system-injected.
		canCheck := true
		for _, block := range contentBlocks {
			if block.Type != "text" && block.Type != "tool_result" {
				canCheck = false
				break
			}
		}
		if canCheck {
			if plainUserPrompt && preview.Len() > 0 {
				textToCheck = preview.String()
			} else {
				for _, block := range contentBlocks {
					if block.Type == "text" && block.Text != "" {
						textToCheck = block.Text
						break
					}
				}
			}
		}
	}
	// isMeta is checked BEFORE the content heuristics and without requiring text:
	// the harness has already told us this entry is not human input, so no shape
	// matching is needed and an image-only meta entry (no text to sniff) is caught
	// too. Reclassified rather than dropped, exactly like the sniffed cases, so the
	// entry is still recoverable as a system turn.
	if entry.Role == RoleUser && line.IsMeta {
		entry.Role = RoleSystem
		entry.EntryType = EntryTypeSystem
	}
	if line.IsCompactSummary {
		entry.Role = RoleSystem
		entry.EntryType = EntryTypeSystem
		entry.Provenance = compactionLifecycleProvenance(schema.ContentOwnershipLocal, true)
	}

	if entry.Role == RoleUser && textToCheck != "" {
		if isSystemInjectedContent(textToCheck) {
			// System-injected entries: reclassify to role=system, entry_type=system.
			// These are <system-reminder>, <task-notification>, and built-in slash commands.
			entry.Role = RoleSystem
			entry.EntryType = EntryTypeSystem
		} else if cmdName, cmdArgs, ok := parseSkillInvocation(textToCheck); ok {
			// Skill invocation: stays role=user but write command metadata into Extra
			// so entries_writer can persist to session_commands.
			extra := `{"command_name":"` + jsonEscapeString(cmdName) + `"`
			if cmdArgs != "" {
				extra += `,"command_args":"` + jsonEscapeString(cmdArgs) + `"`
			}
			extra += `}`
			entry.Extra = &extra
		}
	}

	// hasProse is the record's own words: a non-blank text block or plain
	// text. A preview filled from a tool result or from thinking is not
	// prose, so those records stay typed by what they hold.
	hasProse := strings.TrimSpace(plainText) != ""
	if !hasProse {
		for _, block := range contentBlocks {
			if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
				hasProse = true
				break
			}
		}
	}

	// Refine entry type based on parsed content.
	if entry.Role == RoleAssistant {
		hasToolUse := entry.HasToolUse
		hasThinking := entry.HasThinking
		entry.EntryType = assistantEntryType(hasProse, hasToolUse, hasThinking)
	}
	if entry.IsError && entry.Role == RoleTool {
		entry.EntryType = EntryTypeToolResult
	}
	if entry.Role != RoleAssistant {
		entry.Extra = removeModelObservation(entry.Extra)
	}

	// Content preview — truncate to configured limit unless fullContent is set.
	if preview.Len() > 0 {
		var p string
		if fullContent {
			p = preview.String()
		} else {
			rawPreview := preview.String()
			if entry.Role == RoleUser && plainUserPrompt && len(rawPreview) > defaults.ContentPreviewLimit {
				if stripped := StripLeadingSystemReminders(rawPreview); stripped != "" {
					rawPreview = stripped
				}
			}
			p = truncateString(rawPreview, defaults.ContentPreviewLimit)
		}
		entry.ContentPreview = &p
	}

	// Control records carry harness state rather than conversation content.
	// Retain their provider kind and payload, and surface a short preview so the
	// record stays visible in the transcript. Keeping an existing preview
	// preserves any represented content, except a compaction boundary whose
	// summary is the record's whole point.
	if partType, extra, controlPreview := claudeControlRecordFields(raw, line); partType != nil {
		entry.PartType = partType
		if extra != nil {
			entry.Extra = extra
		}
		if *partType == ClaudeCompactBoundaryLabel {
			entry.Provenance = compactionLifecycleProvenance(schema.ContentOwnershipLocal, false)
		}
		if controlPreview != nil && (entry.ContentPreview == nil || *partType == ClaudeCompactBoundaryLabel) {
			// A generated control preview obeys the same bound as every other
			// preview. The full-content path keeps it whole for export and
			// publication, exactly as it does for conversation content.
			p := *controlPreview
			if !fullContent {
				p = truncateString(p, defaults.ContentPreviewLimit)
			}
			entry.ContentPreview = &p
		}
	}

	// Tokens from usage.
	// input_tokens in Claude's JSONL is only the non-cached portion;
	// the bulk of input tokens are in cache_creation and cache_read fields.
	if line.Message.Usage != nil {
		totalIn := line.Message.Usage.InputTokens +
			line.Message.Usage.CacheCreationInputTokens +
			line.Message.Usage.CacheReadInputTokens
		if totalIn > 0 {
			entry.TokensIn = &totalIn
		}
		if line.Message.Usage.OutputTokens > 0 {
			v := line.Message.Usage.OutputTokens
			entry.TokensOut = &v
		}
	}

	// StopReason from stop_reason field (depth=0 only).
	if line.StopReason != "" {
		sr := schema.StopReason(line.StopReason)
		if sr.IsValid() {
			entry.StopReason = &sr
		}
	}

	return entry, true
}

func compactionLifecycleProvenance(ownership schema.ContentOwnership, hasSummary bool) *schema.ContentProvenance {
	origin := schema.ContentOriginSystemControl
	modality := schema.InputModalityNone
	if hasSummary {
		origin = schema.ContentOriginGeneratedSummary
		modality = schema.InputModalityText
	}
	return &schema.ContentProvenance{
		Origin:        origin,
		Actor:         schema.ActorOriginHarness,
		Delivery:      schema.DeliveryOriginSystemLifecycle,
		Ownership:     ownership,
		Evidence:      schema.EvidenceNativeTyped,
		InputModality: modality,
	}
}

// claudeFullBlock is a content block with full JSON for depth=1 decomposition.
type claudeFullBlock struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"` // tool_result blocks reference their tool_use via this field
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"` // Claude puts the thinking trace text here, not in `text`.
	Content   json.RawMessage `json:"content"`
	Input     json.RawMessage `json:"input"`
	Source    json.RawMessage `json:"source"`
	IsError   bool            `json:"is_error"`
}

// decomposeClaudeContentBlocks parses a JSONL line's content blocks into depth=1 entries.
// entryIndex is incremented for each child entry emitted.
// When fullContent is true, ContentPreview is set without truncation.
// askUserCallIDs is the set of tool_call_ids that correspond to AskUserQuestion tool_use blocks
// seen earlier in the transcript; tool_result blocks that reference these IDs keep role=user
// (genuine user responses), while all other tool_result blocks are reclassified to role=tool.
func decomposeClaudeContentBlocks(ctx context.Context, idx *ClaudeIndexer, sessionID SessionID, entryIndex *int, parentIndex int, line claudeIndexLine, fullContent bool, askUserCallIDs map[string]bool) ([]schema.SessionEntry, error) {
	if fullContent && len(line.Message.Content) == 0 && line.Type == "system" {
		line.Message.Content = line.Content
		line.Message.Role = RoleSystem.String()
	}

	contentImages, attachedImages := claudeLineImages(line)
	if len(line.Message.Content) == 0 && len(attachedImages) == 0 {
		return nil, nil
	}

	var blocks []claudeFullBlock
	if len(line.Message.Content) > 0 && json.Unmarshal(line.Message.Content, &blocks) != nil {
		blocks = nil
	}
	if len(blocks) == 0 && len(attachedImages) == 0 {
		return nil, nil
	}

	role := Role(line.Message.Role)
	if !role.IsValid() {
		role = RoleAssistant
	}
	// The carrier already holds a plain user prompt's whole text. A mixed
	// tool-result wrapper keeps its per-block decomposition so its children can
	// be folded as tool calls. An image-bearing message does not skip text:
	// every block is emitted in source order.
	plainUserPrompt := role == RoleUser && len(contentImages) == 0 && len(attachedImages) == 0
	if plainUserPrompt {
		for _, block := range blocks {
			if block.Type == "tool_result" {
				plainUserPrompt = false
				break
			}
		}
	}

	var entries []schema.SessionEntry
	for _, block := range blocks {
		if block.Type == claudeQueuedImageKind || plainUserPrompt && block.Type == "text" {
			continue
		}
		entry := schema.SessionEntry{
			SessionID:   sessionID,
			EntryIndex:  *entryIndex,
			Harness:     HarnessClaudeCode,
			Role:        role,
			Depth:       1,
			ParentIndex: &parentIndex,
		}

		switch block.Type {
		case "text":
			pt := block.Type
			entry.PartType = &pt
			entry.EntryType = EntryTypeText
			if block.Text != "" {
				var p string
				if fullContent {
					p = block.Text
				} else {
					p = truncateString(block.Text, defaults.ContentPreviewLimit)
				}
				entry.ContentPreview = &p
				// Reclassify depth=1 text blocks that are system-injected.
				if isSystemInjectedContent(block.Text) {
					entry.Role = RoleSystem
					entry.EntryType = EntryTypeSystem
				}
			}
		case "tool_use":
			pt := block.Type
			entry.PartType = &pt
			entry.EntryType = EntryTypeToolUse
			entry.HasToolUse = true
			if block.Name != "" {
				entry.ToolNamesCSV = &block.Name
				// Classify tool kind from tool name.
				if kind := classifyToolKind(block.Name); kind != "" {
					entry.ToolKind = &kind
				}
			}
			if block.ID != "" {
				entry.ToolCallID = &block.ID
			}
			if len(block.Input) > 0 && string(block.Input) != "null" {
				s := string(block.Input)
				entry.ToolInput = &s
			}
		case "tool_result":
			pt := block.Type
			entry.PartType = &pt
			entry.EntryType = EntryTypeToolResult
			entry.IsError = block.IsError
			if block.ToolUseID != "" {
				entry.ToolCallID = &block.ToolUseID
			}
			// R1/R3: Canonical role — tool_result blocks are reclassified to role=tool,
			// except those that are answers to AskUserQuestion tool_use calls, which
			// are genuine user responses and keep role=user.
			if block.ToolUseID != "" && askUserCallIDs[block.ToolUseID] {
				entry.Role = RoleUser // genuine user answer to AskUserQuestion
			} else {
				entry.Role = RoleTool
			}
			if len(block.Content) > 0 && string(block.Content) != "null" {
				// Content can be a string or structured; store as-is.
				var contentStr string
				if json.Unmarshal(block.Content, &contentStr) == nil {
					entry.ToolOutput = &contentStr
				} else {
					s := string(block.Content)
					entry.ToolOutput = &s
				}
			}
		case "image":
			source := imageSourceFromRaw(block.Source)
			child, err := idx.imageChildEntry(ctx, sessionID, *entryIndex, parentIndex, role, claudeLinePartition(line), source)
			if err != nil {
				return nil, err
			}
			entries = append(entries, child)
			*entryIndex++
			continue
		case "thinking":
			pt := block.Type
			entry.PartType = &pt
			entry.EntryType = EntryTypeThinking
			entry.HasThinking = true
			// A thinking block is served as a turn of its own under its reply,
			// so it carries the time of the record that wrote it: a reader
			// times the thinking from it.
			entry.TimestampMs = parseIndexTimestamp(line.Timestamp)
			// Claude transcripts store thinking trace text in `thinking`, not `text`.
			// Fall back to `text` for older fixtures that used the legacy shape.
			text := block.Thinking
			if text == "" {
				text = block.Text
			}
			if text != "" {
				var p string
				if fullContent {
					p = text
				} else {
					p = truncateString(text, defaults.ContentPreviewLimit)
				}
				entry.ContentPreview = &p
			}
			// Track raw thinking length for analytics.
			thinkLen := len(text)
			entry.RawByteLength = &thinkLen
		default:
			pt := block.Type
			entry.PartType = &pt
			entry.EntryType = EntryTypeText
		}

		entries = append(entries, entry)
		*entryIndex++
	}
	// Attachment images are a second source, not a fallback. Dropping them when
	// the content array also has an image loses that attachment. An attachment
	// whose bytes were already emitted as a content block is the same image and
	// is not emitted twice.
	emitted := map[string]struct{}{}
	for _, source := range contentImages {
		emitted[source.MediaType+"\n"+source.Data] = struct{}{}
	}
	for _, source := range attachedImages {
		if _, already := emitted[source.MediaType+"\n"+source.Data]; already {
			continue
		}
		child, err := idx.imageChildEntry(ctx, sessionID, *entryIndex, parentIndex, role, claudeLinePartition(line), source)
		if err != nil {
			return nil, err
		}
		entries = append(entries, child)
		*entryIndex++
	}

	return entries, nil
}

// classifyClaudeEntry determines EntryType and Role from a Claude JSONL line.
func classifyClaudeEntry(line claudeIndexLine) (EntryType, Role) {
	role := Role(line.Message.Role)
	if !role.IsValid() {
		// Derive from type field.
		switch line.Type {
		case "user", "human", "direct", "progress", "queue-operation":
			role = RoleUser
		case "assistant":
			role = RoleAssistant
		default:
			role = RoleSystem
		}
	}
	if role == "human" {
		role = RoleUser
	}

	// Determine entry type. The _wrt/ reference uses .Type field; but
	// for the production schema we need our typed EntryType enum.
	switch {
	case line.Type == "system":
		return EntryTypeSystem, RoleSystem
	case role == RoleUser:
		return EntryTypeText, RoleUser
	case role == RoleAssistant:
		// Will be refined to EntryTypeToolUse if content has tool_use blocks.
		// That happens in the caller after content parsing. For now, default text.
		return EntryTypeText, RoleAssistant
	case role == RoleTool:
		return EntryTypeToolResult, RoleTool
	default:
		return EntryTypeText, role
	}
}

// jsonEscapeString returns s with JSON-special characters escaped for embedding
// in a manually-constructed JSON string value. Only the minimum set of characters
// required for valid JSON is escaped: backslash, double-quote, and ASCII controls.
func jsonEscapeString(s string) string {
	b, _ := json.Marshal(s)
	// json.Marshal wraps in double quotes; strip them.
	if len(b) >= 2 {
		return string(b[1 : len(b)-1])
	}
	return s
}

// classifyToolKind maps a tool name (from any provider) to a schema.ToolCallKind.
// Returns an empty ToolCallKind if the tool name is not recognized.
// Tool names are matched case-insensitively for robustness.
func classifyToolKind(toolName string) schema.ToolCallKind {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	switch lower {
	// Read tools
	case "read", "cat", "view", "task_read", "todoread", "memory_read", "issue_read":
		return schema.ToolCallKindRead
	// Edit tools
	case "edit", "write", "patch", "multieditstool", "multiedit", "apply_patch", "todowrite", "memory_write", "issue_write", "notebook_edit":
		return schema.ToolCallKindEdit
	// Delete tools
	case "delete", "remove", "rm":
		return schema.ToolCallKindDelete
	// Move tools
	case "move", "rename", "mv":
		return schema.ToolCallKindMove
	// Search tools
	case "grep", "glob", "search", "find", "ripgrep", "rg", "list", "ls", "list_files", "toolsearch":
		return schema.ToolCallKindSearch
	// Execute tools
	case "bash", "execute", "run", "shell", "terminal", "command", "exec_command", "exec", "sleep":
		return schema.ToolCallKindExecute
	// Think tools
	case "think", "reasoning":
		return schema.ToolCallKindThink
	// Fetch tools
	case "fetch", "webfetch", "curl", "http", "web_search", "websearch":
		return schema.ToolCallKindFetch
	default:
		return schema.ToolCallKindOther
	}
}

var _ IndexerSessionNamer = (*ClaudeIndexer)(nil)

// ExtractIndexedSessionNames extracts Claude custom-title (CustomName, preserving
// explicit "" clears) and ai-title / session_name / claude_summary (HarnessName)
// from indexed Claude transcript entries.
func (idx *ClaudeIndexer) ExtractIndexedSessionNames(entries []schema.SessionEntry) (SessionNameCandidates, error) {
	var candidates SessionNameCandidates
	var aiTitle *string
	var extraSessionName *string
	var summary *string

	for _, entry := range entries {
		if entry.Extra == nil || strings.TrimSpace(*entry.Extra) == "" {
			continue
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(*entry.Extra), &fields) != nil || fields == nil {
			continue
		}
		if entry.PartType != nil {
			switch *entry.PartType {
			case "custom-title":
				if value, ok := extractExtraStringField(fields, "customTitle", "title", "value"); ok {
					v := value
					candidates.CustomName = &v
				}
			case "ai-title":
				if value, ok := extractExtraStringField(fields, "aiTitle", "title", "value"); ok && value != "" {
					v := value
					aiTitle = &v
				}
			}
		}
		if value, ok := extractExtraStringField(fields, ClaudeSummaryExtraKey); ok && value != "" {
			v := value
			summary = &v
		}
		if value, ok := extractExtraStringField(fields, SessionNameExtraKey); ok {
			v := value
			if v == "" {
				candidates.CustomName = &v
			} else {
				extraSessionName = &v
			}
		}
	}

	candidates.HarnessName = coalesceSessionNamePtr(aiTitle, coalesceSessionNamePtr(extraSessionName, summary))
	return candidates, nil
}
