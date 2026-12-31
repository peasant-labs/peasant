package ingest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/peasant-labs/schema"
)

// claudeControlRecordTypes is the closed set of Claude record kinds whose
// payload is retained as a represented control entry instead of refused. The
// kinds carry harness state rather than conversation content, so a transcript
// holding them can still be certified complete.
//
// The artifact- prefix family is matched by prefix, not enumerated.
const claudeArtifactControlPrefix = "artifact-"

var claudeControlRecordTypes = map[string]bool{
	"agent-setting":      true,
	"permission-mode":    true,
	"mode":               true,
	"agent-name":         true,
	"ai-title":           true,
	"atis-latch":         true,
	"attachment":         true,
	"bridge-session":     true,
	"started":            true,
	"cost-state":         true,
	"custom-title":       true,
	"file-history-delta": true,
	"frame-link":         true,
	"fork-context-ref":   true,
	"worktree-state":     true,
	"launched":           true,
	"pr-link":            true,
}

// claudeControlRecordEnvelopeKeys describe the transcript envelope around a
// record rather than the record's own state. They are dropped from the
// retained payload so a reader sees only what the record changed. The scope
// markers (agentId, agentName, isSidechain) are deliberately KEPT.
var claudeControlRecordEnvelopeKeys = map[string]bool{
	"type":              true,
	"sessionId":         true,
	"session_id":        true,
	"uuid":              true,
	"parentUuid":        true,
	"logicalParentUuid": true,
	"timestamp":         true,
	"cwd":               true,
	"gitBranch":         true,
	"entrypoint":        true,
	"userType":          true,
	"version":           true,
	"slug":              true,
}

// claudeControlPayloadLimit caps the retained payload. A larger payload keeps
// only an identity object so one oversized record cannot bloat the index. The
// limit is generous enough to retain a whole attachment record minus its image
// bytes; embedded image data is stripped before this cap applies.
const claudeControlPayloadLimit = 256 * 1024

// claudeAttachmentTextLimit bounds a free-text attachment value (an output
// style) in the preview.
const claudeAttachmentTextLimit = 120

// claudeOwnerRotationRecordTypes are the record kinds that prove a file with no
// session records is still a Claude owner file. Membership is NOT the
// content/control split: summary is stored as text and file-history-snapshot is
// ignored, so neither is a represented control entry. The set is named once
// here beside the control set, so a rotated owner file keeps proving ownership
// without widening the control vocabulary.
var claudeOwnerRotationRecordTypes = map[string]bool{
	"summary":               true,
	"file-history-snapshot": true,
}

// claudeRequestBlobRecordKind is the bookkeeping line that repeats a message of
// a request. The conversation lines hold the same message, so the copy is
// ignored like the rest of the line.
const claudeRequestBlobRecordKind = "api-request-blob"

// claudeArtifactLedgerRecordKind has the artifact- prefix of a control record.
// It names the account, so it is ignored as bookkeeping instead of kept as a
// control entry, whose payload is shown and published.
const claudeArtifactLedgerRecordKind = "artifact-autoreact-ledger"

// claudeBookkeepingRecordKinds are the lines Claude Code writes beside the
// conversation about its own requests, tools, account and data. They hold
// nothing a reader of the session is missing, so they are known and ignored: the
// line stays in the saved transcript, and none of its fields, an account or a
// credential among them, reaches the index, the metadata or a publication.
func claudeBookkeepingRecordKinds() []string {
	return []string{
		"data-flow-records",
		"api-request",
		claudeRequestBlobRecordKind,
		"api-request-route",
		"api-request-shape",
		"tools-used",
		"session-owner",
		"derived-from",
		claudeArtifactLedgerRecordKind,
	}
}

func isClaudeBookkeepingRecord(recordType string) bool {
	return slices.Contains(claudeBookkeepingRecordKinds(), recordType)
}

// claudeBookkeepingEnvelope is what later stages read of an ignored bookkeeping
// line: its kind alone. Its other fields share names with conversation fields
// but not their types or their meaning. It reports false for any other line, and
// for a bookkeeping line that carries conversation content, which is retained
// as unread evidence (claudeUnreadPayload).
func claudeBookkeepingEnvelope(recordType string, fields map[string]json.RawMessage) ([]byte, bool) {
	if !isClaudeBookkeepingRecord(recordType) || fields["content"] != nil {
		return nil, false
	}
	if fields["message"] != nil && recordType != claudeRequestBlobRecordKind {
		return nil, false
	}
	envelope, err := json.Marshal(map[string]string{"type": recordType})
	return envelope, err == nil
}

// namesClaudeBookkeeping reports whether a bookkeeping kind occurs in the bytes
// as a JSON string, so the ones without any are never decoded.
func namesClaudeBookkeeping(raw []byte) bool {
	return slices.ContainsFunc(claudeBookkeepingRecordKinds(), func(kind string) bool {
		return bytes.Contains(raw, []byte(`"`+kind+`"`))
	})
}

// isClaudeBookkeepingLine reports whether a source line is a bookkeeping line.
func isClaudeBookkeepingLine(raw []byte) bool {
	return namesClaudeBookkeeping(raw) && isClaudeBookkeepingRecord(claudeLineKind(raw))
}

// claudeLineKind returns the kind of a source line, or "" when it has none.
func claudeLineKind(raw []byte) string {
	var line struct {
		Type claudeRecordType `json:"type"`
	}
	if json.Unmarshal(raw, &line) != nil {
		return ""
	}
	return line.Type.String()
}

// withoutClaudeBookkeeping returns a transcript without its bookkeeping lines and
// its queue lines. A request line repeats messages of the conversation, commands
// among them, so a scan of the raw transcript would read one command twice, or
// one of another session as this one's. A queued prompt ran nothing by itself.
func withoutClaudeBookkeeping(transcript []byte) []byte {
	queueName := []byte(`"` + claudeQueueRecordKind + `"`)
	if !namesClaudeBookkeeping(transcript) && !bytes.Contains(transcript, queueName) {
		return transcript
	}
	kept := make([]byte, 0, len(transcript))
	for line := range bytes.Lines(transcript) {
		queued := bytes.Contains(line, queueName) && claudeLineKind(line) == claudeQueueRecordKind
		if !queued && !isClaudeBookkeepingLine(line) {
			kept = append(kept, line...)
		}
	}
	return kept
}

// namesClaudeAccount reports whether a field of a control record names the account
// a session ran with. Such a record can be exported and published, so it never
// holds one, however the name is written.
func namesClaudeAccount(field string) bool {
	name := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(field))
	for _, part := range []string{"account", "organization", "credential", "oauth", "email"} {
		if strings.Contains(name, part) {
			return true
		}
	}
	return slices.Contains([]string{"org", "orgid", "orguuid", "orgname"}, name)
}

// withoutClaudeAccount returns a value without the fields that name the account,
// at any depth. A value that has none is returned as it was written.
func withoutClaudeAccount(raw json.RawMessage) json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || !dropClaudeAccount(value) {
		return raw
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return encoded
}

// dropClaudeAccount removes those fields and reports whether there were any.
func dropClaudeAccount(value any) bool {
	dropped := false
	switch value := value.(type) {
	case map[string]any:
		for name, field := range value {
			if namesClaudeAccount(name) {
				delete(value, name)
				dropped = true
			} else if dropClaudeAccount(field) {
				dropped = true
			}
		}
	case []any:
		for _, item := range value {
			if dropClaudeAccount(item) {
				dropped = true
			}
		}
	}
	return dropped
}

// claudeUnreadPayload is what is kept of a line this build does not read. It can
// be exported and published, and nothing says what an unknown field holds, so
// only its kind, the id of the line and the conversation in it are kept. The
// saved transcript has the whole line.
func claudeUnreadPayload(raw []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	kept := keepClaudeFields(fields, "type", "subtype", "uuid", "summary")
	for _, name := range []string{"content", "result"} {
		if value, ok := claudeUnreadContent(fields[name]); ok {
			kept[name] = value
		}
	}
	var message map[string]json.RawMessage
	if json.Unmarshal(fields["message"], &message) == nil && message != nil {
		keptMessage := keepClaudeFields(message, "role")
		if value, ok := claudeUnreadContent(message["content"]); ok {
			keptMessage["content"] = value
		}
		kept["message"], _ = json.Marshal(keptMessage)
	}
	return json.Marshal(kept)
}

// keepClaudeFields returns the named fields whose value is a text.
func keepClaudeFields(fields map[string]json.RawMessage, names ...string) map[string]json.RawMessage {
	kept := make(map[string]json.RawMessage, len(names))
	for _, name := range names {
		var text string
		if len(fields[name]) > 0 && json.Unmarshal(fields[name], &text) == nil {
			kept[name] = fields[name]
		}
	}
	return kept
}

// claudeUnreadContent returns the conversation in a content value: a text, or
// blocks with the fields this build knows. It reports false for anything else.
func claudeUnreadContent(raw json.RawMessage) (json.RawMessage, bool) {
	var text string
	if len(raw) == 0 || json.Unmarshal(raw, &text) == nil {
		return raw, len(raw) > 0
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return nil, false
	}
	for i, block := range blocks {
		blocks[i] = claudeUnreadBlock(block)
	}
	encoded, err := json.Marshal(blocks)
	return encoded, err == nil
}

// claudeUnreadBlock returns the conversation in a content block this build does
// not show. The input of a tool call is what the agent wrote, whatever its fields
// are called, so it is kept whole. A block that names no tool has no such input.
func claudeUnreadBlock(block map[string]json.RawMessage) map[string]json.RawMessage {
	kept := keepClaudeFields(block, "type", "text", "thinking", "id", "name", "tool_use_id")
	if value, ok := claudeUnreadContent(block["content"]); ok {
		kept["content"] = value
	}
	if input := block["input"]; len(input) > 0 && kept["name"] != nil {
		kept["input"] = input
	}
	return kept
}

// claudeRecordNeedsSidechainMarker reports whether a record that names its agent
// must also carry isSidechain before it can support a native subagent proof. A
// kind this build reads as part of the conversation must, and so must a record
// without a kind. Claude Code also writes bookkeeping lines into subagent
// transcripts that carry sessionId and agentId but no marker. Those lines hold
// no conversation to misplace, and new kinds arrive with new Claude Code
// versions, so an absent marker on any other kind proves nothing either way: the
// line must still name the same session and the same agent as every other
// record, and an explicit false still contradicts the proof. This decides
// admission only. How a line is stored is decided by the record-kind vocabulary,
// so a kind it does not hold stays opaque retained evidence.
func claudeRecordNeedsSidechainMarker(recordType string) bool {
	if isClaudeBookkeepingRecord(recordType) {
		return false
	}
	return recordType == "" || slices.Contains(claudeStrictRecordKinds(), recordType)
}

// isClaudeOwnerRotationRecord reports whether a record kind is one this build
// reads as owner-rotation evidence rather than conversation content.
func isClaudeOwnerRotationRecord(recordType string) bool {
	return claudeOwnerRotationRecordTypes[recordType] || isClaudeControlRecordType(recordType)
}

// isClaudeControlRecordType reports whether a record type names a control
// record this build represents. It also names claudeArtifactLedgerRecordKind,
// which an earlier build stored as a control entry, so an entry that is already
// stored is never read as conversation. claudeControlRecordKind stores no new one.
func isClaudeControlRecordType(recordType string) bool {
	if strings.HasPrefix(recordType, claudeArtifactControlPrefix) {
		return true
	}
	return claudeControlRecordTypes[recordType]
}

// ClaudeCompactBoundaryLabel is the stored part type of a Claude Code
// compact_boundary system record. The writer stores it, ControlRecordKindFor
// names it as a notice rather than a control kind, and package store spells its
// compaction facet from here, so the vocabulary has one definition.
const ClaudeCompactBoundaryLabel = "compact-boundary"

// claudeControlKindLabels names every provider kind this build retains as a
// control entry: the closed control map, the artifact- prefix family, and the
// compact_boundary system subtype (named by its wire form; the retained
// partType label is compact-boundary). The vocabulary completeness check
// compares this census with the declaration.
func claudeControlKindLabels() []string {
	labels := make([]string, 0, len(claudeControlRecordTypes)+2)
	for kind := range claudeControlRecordTypes {
		labels = append(labels, kind)
	}
	labels = append(labels, claudeArtifactControlPrefix, "compact_boundary")
	return labels
}

// claudeControlRecordKind returns the provider kind label for a control record
// this build represents, or "" when the record is not a control record. The
// compact_boundary system subtype is labeled "compact-boundary".
func claudeControlRecordKind(line claudeIndexLine) string {
	if line.Type == "system" && line.Subtype == "compact_boundary" {
		return ClaudeCompactBoundaryLabel
	}
	if isClaudeControlRecordType(line.Type) && !isClaudeBookkeepingRecord(line.Type) {
		return line.Type
	}
	return ""
}

// claudeControlRecordFields enriches a depth=0 row with the control record's
// kind, its retained payload and a short preview. It returns nil values for a
// record this build does not treat as a control record.
func claudeControlRecordFields(raw []byte, line claudeIndexLine) (partType *string, extra *string, preview *string) {
	kind := claudeControlRecordKind(line)
	if kind == "" {
		return nil, nil, nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil, nil
	}
	stripped := stripClaudeControlEnvelope(payload)
	label := kind
	extra = claudeControlRetainedPayload(kind, stripped)
	if text := claudeControlPreview(kind, stripped); text != "" {
		preview = &text
	}
	return &label, extra, preview
}

// stripClaudeControlEnvelope returns the payload without its transcript
// envelope fields and, at any depth, the account. The map is new; the caller's payload is not altered.
func stripClaudeControlEnvelope(payload map[string]json.RawMessage) map[string]json.RawMessage {
	stripped := make(map[string]json.RawMessage, len(payload))
	for key, value := range payload {
		if claudeControlRecordEnvelopeKeys[key] || namesClaudeAccount(key) {
			continue
		}
		stripped[key] = withoutClaudeAccount(value)
	}
	return stripped
}

// claudeControlRetainedPayload encodes the stripped payload, replacing it with
// an identity object once it exceeds the cap, or when the payload is not
// evidence every reader of Extra accepts. The source bytes are re-encoded
// verbatim, so a value Claude Code wrote with a lone UTF-16 surrogate escape (a
// streamed output cut mid-character), a duplicate key or invalid UTF-8 would
// otherwise be stored as an Extra the strict evidence scan refuses, and that
// one record would fail every complete-content read of the session, the share
// scan among them. rawBytes records the stripped payload size.
func claudeControlRetainedPayload(kind string, payload map[string]json.RawMessage) *string {
	payload = claudeControlPayloadWithoutImageBytes(payload)
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	rawBytes := len(encoded)
	if kind == ClaudeCompactBoundaryLabel && len(encoded) > claudeControlPayloadLimit {
		if trimmed, changed := claudeCompactPayloadWithoutPreservedMessages(payload); changed {
			if trimmedEncoded, err := json.Marshal(trimmed); err == nil {
				payload = trimmed
				encoded = trimmedEncoded
			}
		}
	}
	if len(encoded) > claudeControlPayloadLimit || ScanRawEvidenceDocument(encoded, "extra") != nil {
		encoded, err = claudeControlIdentity(kind, payload, rawBytes)
		if err != nil {
			return nil
		}
	}
	value := string(encoded)
	return &value
}

func claudeControlIdentity(kind string, payload map[string]json.RawMessage, rawBytes int) ([]byte, error) {
	identity := map[string]json.RawMessage{}
	encodedKind, err := json.Marshal(kind)
	if err != nil {
		return nil, err
	}
	identity["kind"] = encodedKind
	if kind == "attachment" {
		if attachmentType := claudeAttachmentType(payload); attachmentType != "" {
			if encoded, err := json.Marshal(attachmentType); err == nil {
				identity["attachmentType"] = encoded
			}
		}
	}
	if kind == ClaudeCompactBoundaryLabel {
		if facts, ok := claudeCompactBoundaryFacts(payload); ok {
			if encoded, err := json.Marshal(facts); err == nil && len(encoded) <= claudeCompactFactsLimit && ScanRawEvidenceDocument(encoded, "extra") == nil {
				identity["compactMetadata"] = encoded
			}
		}
	}
	identity["rawBytes"] = json.RawMessage(strconv.Itoa(rawBytes))
	return json.Marshal(identity)
}

const claudeCompactFactsLimit = 1024

type claudeCompactFacts struct {
	Trigger                 string `json:"trigger,omitempty"`
	PreTokens               *int   `json:"preTokens,omitempty"`
	PostTokens              *int   `json:"postTokens,omitempty"`
	DurationMs              *int   `json:"durationMs,omitempty"`
	CumulativeDroppedTokens *int   `json:"cumulativeDroppedTokens,omitempty"`
}

func claudeCompactBoundaryFacts(payload map[string]json.RawMessage) (claudeCompactFacts, bool) {
	raw, ok := payload["compactMetadata"]
	if !ok {
		return claudeCompactFacts{}, false
	}
	var facts claudeCompactFacts
	if json.Unmarshal(raw, &facts) != nil {
		return claudeCompactFacts{}, false
	}
	hasTokens := facts.PreTokens != nil || facts.PostTokens != nil || facts.CumulativeDroppedTokens != nil
	if facts.Trigger == "" && !hasTokens && facts.DurationMs == nil {
		return claudeCompactFacts{}, false
	}
	return facts, true
}

// ClaudeCompactionDetailsDroppedErrorType names the diagnostic warning emitted
// when a compact_boundary record carries compactMetadata whose trigger or bounds
// cannot be represented as schema.ClaudeCodeCompactionDetails.
const ClaudeCompactionDetailsDroppedErrorType = "claude_compaction_details_dropped"

// claudeCompactionDetailsFromRaw validates one compactMetadata JSON object into
// a serialized schema.ClaudeCodeCompactionDetails payload. Absent or JSON-null
// metadata returns ("", false, nil). An unknown trigger or invalid numeric
// bound drops the metadata and returns a diagnostic warning so ingest keeps the
// boundary turn without fabricating or storing raw enum strings.
func claudeCompactionDetailsFromRaw(raw json.RawMessage) (string, bool, *DiagnosticEntry) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false, nil
	}
	var facts struct {
		Trigger    string `json:"trigger"`
		PreTokens  *int64 `json:"preTokens,omitempty"`
		PostTokens *int64 `json:"postTokens,omitempty"`
		DurationMs *int64 `json:"durationMs,omitempty"`
	}
	if err := json.Unmarshal(trimmed, &facts); err != nil {
		return "", false, &DiagnosticEntry{
			ErrorType:   ClaudeCompactionDetailsDroppedErrorType,
			Location:    "Claude Code compact_boundary",
			Message:     fmt.Sprintf("compactMetadata is malformed, so claude-code.compaction.details was dropped: %v", err),
			Remediation: "No action is needed for ingest: the boundary turn is kept without compaction details.",
		}
	}
	trigger, err := schema.NewClaudeCodeCompactionTrigger(facts.Trigger)
	if err != nil {
		return "", false, &DiagnosticEntry{
			ErrorType:   ClaudeCompactionDetailsDroppedErrorType,
			Location:    "Claude Code compact_boundary",
			Message:     fmt.Sprintf("compactMetadata trigger %q is outside the closed set, so claude-code.compaction.details was dropped: %v", facts.Trigger, err),
			Remediation: "No action is needed for ingest: the boundary turn is kept without compaction details. If Claude Code introduced a new trigger, update the schema closed set.",
		}
	}
	details := schema.ClaudeCodeCompactionDetails{
		Trigger:    trigger,
		PreTokens:  facts.PreTokens,
		PostTokens: facts.PostTokens,
		DurationMs: facts.DurationMs,
	}
	if err := schema.ValidateClaudeCodeCompactionDetails(details); err != nil {
		return "", false, &DiagnosticEntry{
			ErrorType:   ClaudeCompactionDetailsDroppedErrorType,
			Location:    "Claude Code compact_boundary",
			Message:     fmt.Sprintf("compactMetadata failed validation, so claude-code.compaction.details was dropped: %v", err),
			Remediation: "No action is needed for ingest: the boundary turn is kept without compaction details.",
		}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return "", false, nil
	}
	return string(encoded), true, nil
}

// claudeCompactionDetailsFromExtra extracts and validates compactMetadata from
// a compact-boundary entry's retained Extra JSON.
func claudeCompactionDetailsFromExtra(extra *string) (string, bool) {
	if extra == nil || *extra == "" {
		return "", false
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal([]byte(*extra), &payload) != nil {
		return "", false
	}
	raw, ok := payload["compactMetadata"]
	if !ok {
		return "", false
	}
	encoded, ok, _ := claudeCompactionDetailsFromRaw(raw)
	return encoded, ok
}

func claudeCompactPayloadWithoutPreservedMessages(payload map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	raw, ok := payload["compactMetadata"]
	if !ok {
		return payload, false
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal(raw, &meta) != nil {
		return payload, false
	}
	if _, hasPreserved := meta["preservedMessages"]; !hasPreserved {
		return payload, false
	}
	delete(meta, "preservedMessages")
	encoded, err := json.Marshal(meta)
	if err != nil {
		return payload, false
	}
	return claudePayloadWithField(payload, "compactMetadata", encoded), true
}

// claudeAttachmentType returns an attachment's own kind: the nested attachment
// object's type in the real Claude shape, or the flat fallback key.
func claudeAttachmentType(payload map[string]json.RawMessage) string {
	if raw, ok := payload["attachment"]; ok {
		var attachment struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &attachment) == nil && attachment.Type != "" {
			return attachment.Type
		}
	}
	if raw, ok := payload["attachmentType"]; ok {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return value
		}
	}
	return ""
}

// claudeControlPayloadWithoutImageBytes returns the payload with an embedded
// image's base64 source data replaced by its decoded byte size. It handles both
// attachment shapes: the nested attachment object the real Claude record uses,
// and the flat fallback that carries attachmentType and source at the top
// level. The retained control payload keeps the image's identity (media type
// and size) and never its bytes, so a stored or published Extra cannot carry a
// screenshot. The caller's payload map is not modified.
func claudeControlPayloadWithoutImageBytes(payload map[string]json.RawMessage) map[string]json.RawMessage {
	if rawAttachment, ok := payload["attachment"]; ok {
		var attachment map[string]json.RawMessage
		if json.Unmarshal(rawAttachment, &attachment) == nil {
			if stripped, changed := claudeFieldsWithoutImageBytes(attachment); changed {
				encoded, err := json.Marshal(stripped)
				if err == nil {
					return claudePayloadWithField(payload, "attachment", encoded)
				}
			}
		}
	}
	stripped, changed := claudeFieldsWithoutImageBytes(payload)
	if !changed {
		return payload
	}
	return stripped
}

// claudeFieldsWithoutImageBytes returns a copy of fields with an embedded
// image's base64 source data replaced by its decoded byte size, reporting
// whether it changed anything. fields is never mutated.
func claudeFieldsWithoutImageBytes(fields map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	rawSource, ok := fields["source"]
	if !ok {
		return fields, false
	}
	var source map[string]json.RawMessage
	if json.Unmarshal(rawSource, &source) != nil {
		return fields, false
	}
	rawData, ok := source["data"]
	if !ok {
		return fields, false
	}
	var data string
	if json.Unmarshal(rawData, &data) != nil {
		return fields, false
	}
	mediaType := claudeControlValue(source, "media_type", "mediaType")
	if !strings.HasPrefix(mediaType, "image/") {
		return fields, false
	}
	delete(source, "data")
	source["byteSize"] = json.RawMessage(strconv.Itoa(claudeBase64ByteSize(data)))
	encodedSource, err := json.Marshal(source)
	if err != nil {
		return fields, false
	}
	return claudePayloadWithField(fields, "source", encodedSource), true
}

// claudePayloadWithField returns a shallow copy of payload with one field
// replaced.
func claudePayloadWithField(payload map[string]json.RawMessage, key string, value json.RawMessage) map[string]json.RawMessage {
	clone := make(map[string]json.RawMessage, len(payload))
	for existing, field := range payload {
		clone[existing] = field
	}
	clone[key] = value
	return clone
}

// claudeBase64ByteSize returns the decoded byte size of base64 data, falling
// back to the padded-length estimate when the data is not strict base64.
func claudeBase64ByteSize(data string) int {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', ' ', '\t':
			return -1
		}
		return r
	}, data)
	if decoded, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
		return len(decoded)
	}
	return len(cleaned) * 3 / 4
}

// claudeAttachmentPayload returns the nested attachment object a record carries,
// or the payload itself for the flat fallback shape. The returned map is never
// mutated.
func claudeAttachmentPayload(payload map[string]json.RawMessage) map[string]json.RawMessage {
	if raw, ok := payload["attachment"]; ok {
		var attachment map[string]json.RawMessage
		if json.Unmarshal(raw, &attachment) == nil {
			return attachment
		}
	}
	return payload
}

// claudeAttachmentPreview builds the shape-only preview for one attachment
// sub-kind. It reads only whitelisted shape fields (hook event, exit code,
// duration, counts, style, date); a command, stdout, stderr, path, prompt,
// address, instruction or file text never enters it. An empty, absent or
// unlisted sub-kind renders the kind alone.
func claudeAttachmentPreview(payload map[string]json.RawMessage) string {
	fields := claudeAttachmentPayload(payload)
	switch claudeAttachmentType(payload) {
	case "hook_success":
		return claudeHookSuccessPreview(fields)
	case "skill_listing":
		if count, ok := claudeAttachmentCount(fields, "skillCount", "count", "skills"); ok {
			return strconv.Itoa(count) + " skills listed"
		}
		return "attachment"
	case "deferred_tools_delta":
		return claudeDeferredToolsPreview(fields)
	case "output_style":
		if style := claudeSingleLine(claudeControlValue(fields, "style", "outputStyle", "value")); style != "" {
			return "style: " + truncateString(style, claudeAttachmentTextLimit)
		}
		return "attachment"
	case "total_tokens_reminder":
		if count, ok := claudeAttachmentCount(fields, "tokensLeft", "tokensRemaining", "remainingTokens"); ok {
			return strconv.Itoa(count) + " tokens left"
		}
		return "attachment"
	case "environment":
		return "environment snapshot"
	case "date", "date_change":
		if value := claudeSingleLine(claudeControlValue(fields, "date", "newDate", "currentDate", "value")); value != "" {
			return value
		}
		return "attachment"
	case "diagnostics":
		if count, ok := claudeAttachmentCount(fields, "fileCount", "count", "files", "diagnostics"); ok {
			return strconv.Itoa(count) + " files with diagnostics"
		}
		return "attachment"
	default:
		return "attachment"
	}
}

// claudeHookSuccessPreview joins the safe hook shape parts with a middle dot.
// Only the hook name/event, exit code and duration are safe; the hook's
// command and output are not.
func claudeHookSuccessPreview(fields map[string]json.RawMessage) string {
	parts := make([]string, 0, 3)
	if value := claudeControlValue(fields, "hookName", "hookEvent"); value != "" {
		parts = append(parts, value)
	}
	if value := claudeControlValue(fields, "exitCode"); value != "" {
		parts = append(parts, "exit "+value)
	}
	if value := claudeControlValue(fields, "durationMs"); value != "" {
		parts = append(parts, value+"ms")
	}
	if len(parts) == 0 {
		return "attachment"
	}
	return strings.Join(parts, " · ")
}

// claudeDeferredToolsPreview summarizes a deferred-tool delta by count. A
// present delta with no added or removed items is an update.
func claudeDeferredToolsPreview(fields map[string]json.RawMessage) string {
	added, addedPresent := claudeAttachmentCount(fields, "addedTools", "toolsAdded", "added")
	removed, removedPresent := claudeAttachmentCount(fields, "removedTools", "toolsRemoved", "removed")
	switch {
	case added > 0:
		return strconv.Itoa(added) + " tools added"
	case removed > 0:
		return strconv.Itoa(removed) + " tools removed"
	}
	if addedPresent || removedPresent {
		return "tools updated"
	}
	if _, updated := claudeAttachmentCount(fields, "updatedTools", "toolsUpdated", "updated"); updated {
		return "tools updated"
	}
	return "attachment"
}

// claudeAttachmentCount reads a count from a numeric field or from the length
// of a field holding a list. present reports that the field existed, even when
// its count is zero.
func claudeAttachmentCount(fields map[string]json.RawMessage, keys ...string) (int, bool) {
	for _, key := range keys {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		if count, ok := claudeScalarCount(raw); ok {
			return count, true
		}
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) == nil {
			return len(items), true
		}
	}
	return 0, false
}

// claudeScalarCount decodes a JSON number or numeric string.
func claudeScalarCount(raw json.RawMessage) (int, bool) {
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		if value, err := number.Int64(); err == nil {
			return int(value), true
		}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if value, err := strconv.Atoi(strings.TrimSpace(text)); err == nil {
			return value, true
		}
	}
	return 0, false
}

// claudeSingleLine collapses embedded line breaks so a free-text value cannot
// spread a control preview across lines.
func claudeSingleLine(value string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(value))
}

// claudeControlPreview builds the short, factual preview for a control kind. An
// empty result means the kind carries no readable value.
func claudeControlPreview(kind string, payload map[string]json.RawMessage) string {
	switch kind {
	case "permission-mode":
		if value := claudeControlValue(payload, "permissionMode", "mode", "value", "setting"); value != "" {
			return "permission mode: " + value
		}
		return "permission mode changed"
	case "mode":
		if value := claudeControlValue(payload, "mode", "value"); value != "" {
			return "mode: " + value
		}
		return "mode changed"
	case "agent-setting":
		if value := claudeControlValue(payload, "agentSetting", "setting", "agent", "value"); value != "" {
			return "agent: " + value
		}
		return "agent setting changed"
	case "agent-name":
		if value := claudeControlValue(payload, "agentName", "name", "value"); value != "" {
			return "agent name: " + value
		}
		return "agent renamed"
	case "ai-title":
		if value := claudeControlValue(payload, "title", "aiTitle", "value"); value != "" {
			return "session title: " + value
		}
		return "session title set"
	case "pr-link":
		number := claudeControlValue(payload, "prNumber", "number", "pr")
		repository := claudeControlValue(payload, "prRepository", "repository", "repo", "repositoryName")
		switch {
		case number != "" && repository != "":
			return "PR #" + number + " (" + repository + ")"
		case number != "":
			return "PR #" + number
		case repository != "":
			return "PR linked (" + repository + ")"
		}
		return "PR linked"
	case ClaudeCompactBoundaryLabel:
		return claudeCompactBoundaryPreview(payload)
	case "cost-state":
		return claudeCostStatePreview(payload)
	case "started":
		if value := claudeControlValue(payload, "agentId", "agent", "name", "key"); value != "" {
			return "started: " + value
		}
		return "started"
	case "attachment":
		return claudeAttachmentPreview(payload)
	default:
		if value := claudeControlFirstValue(payload); value != "" {
			return kind + ": " + value
		}
		return kind
	}
}

// claudeCompactBoundaryPreview summarizes a context compaction, omitting parts
// the payload does not carry.
func claudeCompactBoundaryPreview(payload map[string]json.RawMessage) string {
	metadata, _ := claudeCompactBoundaryFacts(payload)
	text := "Context compacted"
	if metadata.Trigger != "" {
		text += " (" + metadata.Trigger + ")"
	}
	switch {
	case metadata.PreTokens != nil && metadata.PostTokens != nil:
		text += fmt.Sprintf(": %d -> %d tokens", *metadata.PreTokens, *metadata.PostTokens)
	case metadata.PreTokens != nil:
		text += fmt.Sprintf(": %d tokens before", *metadata.PreTokens)
	case metadata.PostTokens != nil:
		text += fmt.Sprintf(": %d tokens after", *metadata.PostTokens)
	}
	if metadata.DurationMs != nil && len(text) <= 160 {
		text += fmt.Sprintf(" in %dms", *metadata.DurationMs)
	}
	return text
}

// claudeCostStatePreview summarizes the recorded cost, duration and line
// changes, joining only the parts the payload carries.
func claudeCostStatePreview(payload map[string]json.RawMessage) string {
	var parts []string
	if value := claudeControlValue(payload, "totalCostUSD", "costUsd", "totalCostUsd", "cost"); value != "" {
		parts = append(parts, "cost: $"+claudeCostText(value))
	}
	if value := claudeControlValue(payload, "totalDuration", "totalAPIDuration", "durationMs", "duration"); value != "" {
		parts = append(parts, "duration: "+claudeDurationText(value))
	}
	added := claudeControlValue(payload, "totalLinesAdded", "linesAdded", "added")
	removed := claudeControlValue(payload, "totalLinesRemoved", "linesRemoved", "removed")
	switch {
	case added != "" && removed != "":
		parts = append(parts, "lines: +"+added+"/-"+removed)
	case added != "":
		parts = append(parts, "lines: +"+added)
	case removed != "":
		parts = append(parts, "lines: -"+removed)
	}
	if len(parts) == 0 {
		return "cost state updated"
	}
	return strings.Join(parts, ", ")
}

// claudeCostText renders a monetary amount with cent precision. A value the
// payload did not record as a number is kept as it appeared.
func claudeCostText(value string) string {
	amount, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return value
	}
	return strconv.FormatFloat(amount, 'f', 2, 64)
}

// claudeDurationText renders a millisecond duration in the largest unit that
// keeps the preview short. A value the payload did not record as a number is
// kept as it appeared.
func claudeDurationText(value string) string {
	ms, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return value
	}
	switch {
	case ms >= 60000:
		return strconv.FormatFloat(ms/60000, 'f', 1, 64) + "m"
	case ms >= 1000:
		return strconv.FormatFloat(ms/1000, 'f', 1, 64) + "s"
	default:
		return strconv.FormatFloat(ms, 'f', 0, 64) + "ms"
	}
}

// claudeControlValue returns the first non-empty scalar among the named keys.
func claudeControlValue(payload map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if raw, ok := payload[key]; ok {
			if value := claudeScalarText(raw); value != "" {
				return value
			}
		}
	}
	return ""
}

// claudeControlFirstValue returns the first scalar in the payload in a stable
// key order, skipping the envelope leftovers that name the kind itself.
func claudeControlFirstValue(payload map[string]json.RawMessage) string {
	keys := make([]string, 0, len(payload))
	for key := range payload {
		if key == "type" || key == "subtype" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if value := claudeScalarText(payload[key]); value != "" {
			return value
		}
	}
	return ""
}

// claudeScalarText decodes a JSON string or number into its plain text form.
func claudeScalarText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	return ""
}

// Claude Code records its ultracode session mode as persisted attachment
// records: {"type":"attachment","attachment":{"type":"ultra_effort_enter",
// "reminderType":...}} turns the mode on and {"type":"attachment",
// "attachment":{"type":"ultra_effort_exit"}} turns it off. The per-message
// effort field carries the resolved effort and never names the mode.
const (
	claudeAttachmentUltraEffortEnter = "ultra_effort_enter"
	claudeAttachmentUltraEffortExit  = "ultra_effort_exit"
	// claudeUltracodeModeName maps identically to the canonical level without
	// raw evidence while the mode governs a turn.
	claudeUltracodeModeName = "ultracode"
)

// claudeThinkingLevelState tracks, in source order, the session mode that
// governs the thinking level of each Claude Code assistant line.
type claudeThinkingLevelState struct {
	ultracode bool
}

// observe updates the mode from one record. Only attachment records carrying
// the enter or exit attachment type change it.
func (s *claudeThinkingLevelState) observe(recordType string, attachment json.RawMessage) {
	if recordType != "attachment" || len(attachment) == 0 {
		return
	}
	switch claudeAttachmentType(map[string]json.RawMessage{"attachment": attachment}) {
	case claudeAttachmentUltraEffortEnter:
		s.ultracode = true
	case claudeAttachmentUltraEffortExit:
		s.ultracode = false
	}
}

// governing maps the level that governs an assistant line: the ultracode mode
// while it is on (superseding the recorded effort), otherwise the line's own
// effort. An empty effort outside the mode yields the zero mapping.
func (s claudeThinkingLevelState) governing(effort string) (thinkingLevelMapping, *DiagnosticEntry) {
	if s.ultracode {
		return mapClaudeEffort(claudeUltracodeModeName)
	}
	return mapClaudeEffort(effort)
}

// claudeEffortValue decodes a top-level effort value. A missing or
// non-string value is not effort evidence and never fails the line.
func claudeEffortValue(raw json.RawMessage) string {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// claudeThinkingMetadata preserves the legacy shape without interpreting
// the disabled flag or numeric budget as a level.
type claudeThinkingMetadata struct {
	Level             json.RawMessage `json:"level"`
	Disabled          json.RawMessage `json:"disabled"`
	MaxThinkingTokens json.RawMessage `json:"maxThinkingTokens"`
}

// claudeLegacyThinkingLevel decodes weak seed-only level evidence. A missing
// or malformed value yields ""; budgets and disabled flags are never mapped.
func claudeLegacyThinkingLevel(raw json.RawMessage) string {
	var metadata claudeThinkingMetadata
	if len(raw) == 0 || json.Unmarshal(raw, &metadata) != nil {
		return ""
	}
	return claudeEffortValue(metadata.Level)
}
