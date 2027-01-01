package redactchoice

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/peasant-labs/peasant/internal/sessionreview"
)

// field is where a value stands in a published document.
type field struct {
	key string
	// open is true inside a part of which the contract says nothing, such as what
	// an agent program recorded beside its messages.
	open bool
	// program is true inside a part without a text of the session.
	program bool
}

// extraKey is the member of an entry that holds a JSON document as a string.
const extraKey = "extra"

// openMembers hold documents of an agent program.
var openMembers = map[string]bool{"data": true}

// programMembers hold objects without a word of the session: which program
// published it, and what it cost.
var programMembers = map[string]bool{"client": true, "cost": true}

// contractMembers is the closed list of members whose value the contract or a
// program chooses: a word of a closed set, an identifier, a digest, a time, a
// version. Every other string is a text of the session. A person can redact
// "private", and the document must still say who may read it. A test holds the
// list against the published schema.
var contractMembers = map[string]bool{
	"actor": true, "completeness": true, "contentHash": true, "contractVersion": true, "controlKind": true,
	"costModelId": true, "customType": true, "delivery": true, "endTime": true, "entryType": true, "errorType": true,
	"evidence": true, "format": true, "harness": true, "harnessVersion": true, "hash": true, "hostSlug": true,
	"inputModality": true, "kind": true, "level": true, "license": true, "mediaType": true, "messageRole": true,
	"model": true, "namespace": true, "observedCommitHash": true, "observedModel": true, "omittedReason": true,
	"origin": true, "outcome": true, "ownerId": true, "ownership": true, "partType": true, "pointer": true,
	"purpose": true, "raw": true, "ref": true, "role": true, "schemaVersion": true, "scope": true,
	"sessionOrigin": true, "source": true, "sourceRef": true, "sourceRevisionRef": true, "sourceType": true,
	"startTime": true, "state": true, "status": true, "stopReason": true, "targetLocalId": true, "targetState": true,
	"thinkingLevel": true, "thinkingLevelRaw": true, "timestamp": true, "toolKind": true, "type": true,
	"version": true, "visibilityIntent": true,
}

// modelMember is the one word an agent program records that a reader of the
// document relies on.
const modelMember = observedModelKey

// contractNames is the closed list of names in an open part that Peasant writes
// there itself or reads back. Every other name is a word of the session, such as
// a key of a structured output, and is redacted like a value. A test holds the
// list against the types Peasant writes.
var contractNames = map[string]bool{
	"attachment": true, "attachmentType": true, "bytes": true, "cache_read": true, "cache_write": true,
	"cacheRead": true, "cacheWrite": true, "cacheWrite1h": true, "claude_summary": true, "command_args": true,
	"command_name": true, "compactMetadata": true, "completeness": true, "cost": true, "cumulativeDroppedTokens": true,
	"customType": true, "data": true, "durationMs": true, "entryRef": true, "git_remote": true, "harness": true,
	"id": true, "input": true, "jsonPointer": true, "kind": true, "limitBytes": true, "line": true, "messageRole": true,
	"metadata": true, "model_id": true, "namespace": true, "omittedRecord": true, "output": true, "ownerId": true,
	"payload": true, "payloadText": true, "position": true, "postTokens": true, "preTokens": true, "public": true,
	"rawBytes": true, "reason": true, "reasoning": true, "recordIndex": true, "retainedUnknown": true, "scope": true,
	"sequence": true, "session_name": true, "sessionName": true, "source": true, "sourceEntryRef": true,
	"sourceId": true, "sourceRef": true, "sourceType": true, "subagent_role": true, "thinking_level": true,
	"thinking_level_raw": true, "tokens": true, "tokens_reasoning": true, "toolCallId": true, "total": true,
	"totalTokens": true, "trigger": true, "turnIndex": true, "type": true, "usage": true,
}

// IsContractName reports whether a name in an open part is one that Peasant
// writes or reads back.
func IsContractName(name string) bool { return contractNames[name] }

// longIdentifier is the length from which the value of an identifier member of
// an agent program is taken for one. A shorter one can be a name.
const longIdentifier = 16

// IsText reports whether a string at a member of a published document is a text
// of the session.
func IsText(member, text string) bool { return field{key: member}.isText(text) }

// HoldsText reports whether a member of a published document can hold a text of
// the session, itself or inside.
func HoldsText(member string) bool { return !programMembers[member] }

func (f field) isText(text string) bool {
	if f.program {
		return false
	}
	if strings.ContainsAny(text, " \t\r\n") {
		return true
	}
	if f.open {
		return f.key != modelMember && !(sessionreview.IsIdentifier(f.key, text) && len(text) >= longIdentifier)
	}
	return !contractMembers[f.key] && !sessionreview.IsIdentifier(f.key, text)
}

// member returns the field of a member of the object at f. ok is false for one
// without a text of the session.
func (f field) member(name string) (inner field, ok bool) {
	return field{key: name, open: f.open || openMembers[name], program: f.program}, f.open || !programMembers[name]
}

// extraDocument reads the document an entry holds as a string.
func (f field) extraDocument(text string) (any, bool) {
	if f.key != extraKey || f.open || !isDocument(text) {
		return nil, false
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var document any
	return document, decoder.Decode(&document) == nil
}

// messageMembers are the members that hold what was said, or the input or the
// output of a tool, as a whole. A single place that the person left in is in one
// of them. A detail of the session, such as its branch, can read the same and is
// another place.
var messageMembers = map[string]bool{
	"": true, "arguments": true, "content": true, "contentPreview": true, "result": true, "text": true, "toolInput": true, "toolOutput": true,
}

func (f field) isMessage() bool { return !f.open && messageMembers[f.key] }

// extraField is the field of the document an entry holds as a string.
var extraField = field{open: true}

func written(document any) (string, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}
