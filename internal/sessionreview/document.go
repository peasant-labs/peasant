package sessionreview

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// unreadKeys is the closed list of members whose value is made by a program and
// says nothing a person wrote: identifiers, digests, and the encrypted data a
// model provider returns. Random characters match credential rules by chance.
var unreadKeys = map[string]bool{
	"callEntryRef": true, "contentHash": true, "contentRef": true, "encrypted_content": true, "entryId": true,
	"entryRef": true, "id": true, "leafUuid": true, "messageId": true, "message_id": true, "parentEntryId": true,
	"parentSessionId": true, "parentUuid": true, "parent_tool_use_id": true, "projectHash": true, "promptId": true,
	"requestId": true, "request_id": true, "resultEntryRef": true, "rootSessionId": true, "sessionId": true,
	"session_id": true, "sha256": true, "signature": true, "sourceEntryRef": true, "sourceToolAssistantUUID": true,
	"sourceToolUseID": true, "submissionRef": true, "targetSessionId": true, "thoughtSignature": true,
	"toolCallId": true, "toolUseID": true, "toolUseId": true, "tool_use_id": true, "uuid": true,
}

// The members of a published document that the walk treats in its own way. A
// test keeps each one a member the contract still has.
const (
	memberTurns          = "turns"
	memberToolCalls      = "toolCalls"
	memberName           = "name"
	memberID             = "id"
	memberRole           = "role"
	memberImage          = "image"
	memberOmittedReason  = "omittedReason"
	memberEarlierHistory = "earlierHistory"
	memberArguments      = "arguments"
	memberResult         = "result"
	memberSourceRef      = "sourceEntryRef"
	memberCallRef        = "callEntryRef"
	memberResultRef      = "resultEntryRef"
	memberExtra          = "extra"
)

// textIn returns the string an object holds under name, or "".
func textIn(object map[string]any, name string) string {
	text, _ := object[name].(string)
	return text
}

// location is where the walk of a document is.
type location struct {
	place        Place
	tool, callID string
}

// Document reads every text of one JSON document of a published session that
// Entries has not read, whatever member holds it. place is where the document
// is. A turn, a tool call and earlier history inside it are located more
// exactly, through the source references that entries carry too.
func (rv *Reviewer) Document(place Place, document []byte, entries []schema.SessionEntry) error {
	var value any
	if err := json.Unmarshal(document, &value); err != nil {
		return fmt.Errorf("read a published document for review: %w", err)
	}
	refs := make(map[string]Place, len(entries))
	for _, entry := range entries {
		if entry.SourceEntryRef != "" {
			refs[string(entry.SourceEntryRef)] = Place{Part: PartTranscript, EntryIndex: entry.EntryIndex, Role: entry.Role}
		}
	}
	rv.walk(refs, location{place: place}, "", value)
	return nil
}

func (rv *Reviewer) walk(refs map[string]Place, at location, key string, value any) {
	switch v := value.(type) {
	case []any:
		for _, element := range v {
			next := at
			if object, ok := element.(map[string]any); ok {
				switch key {
				case memberTurns:
					next = turnLocation(refs, at, object)
				case memberToolCalls:
					next.tool, next.callID = textIn(object, memberName), textIn(object, memberID)
				}
			}
			rv.walk(refs, next, key, element)
		}
	case map[string]any:
		if key == memberImage && textIn(v, memberOmittedReason) == string(schema.OmittedReasonNotPublished) {
			rv.attached++
		}
		for _, name := range slices.Sorted(maps.Keys(v)) {
			if unreadKeys[name] && isToken(v[name]) {
				continue
			}
			next := at
			switch name {
			case memberEarlierHistory:
				next.place = Place{Part: PartEarlierHistory, EntryIndex: NoEntry}
			case memberArguments:
				next = refLocation(refs, at, textIn(v, memberCallRef))
			case memberResult:
				next = refLocation(refs, at, textIn(v, memberResultRef))
			}
			rv.walk(refs, next, name, v[name])
		}
	case string:
		rv.leaf(refs, at, key, v)
	}
}

// IsIdentifier reports whether the member name of a published document holds an
// identifier or a digest that a program made, and not a text.
func IsIdentifier(name, value string) bool { return unreadKeys[name] && isToken(value) }

// isToken reports whether value is one unbroken string, as an identifier is.
func isToken(value any) bool {
	text, ok := value.(string)
	return ok && !strings.ContainsAny(text, " \t\r\n")
}

// leaf reads one string of a document. Extra is a JSON document of its own.
func (rv *Reviewer) leaf(refs map[string]Place, at location, key, text string) {
	if key == memberExtra {
		var inner any
		marked := rv.takeImages(at.place, at.tool, at.callID, text)
		if json.Unmarshal([]byte(marked), &inner) == nil {
			rv.walk(refs, at, "", inner)
			return
		}
	}
	if secretNamed(key) || passwordNamed(key) {
		text = key + ": " + text
	}
	rv.Text(at.place, at.tool, at.callID, text)
}

func turnLocation(refs map[string]Place, at location, turn map[string]any) location {
	if at.place.Part == PartEarlierHistory {
		return at
	}
	at.place = Place{Part: PartTranscript, EntryIndex: NoEntry, Role: schema.Role(textIn(turn, memberRole))}
	return refLocation(refs, at, textIn(turn, memberSourceRef))
}

// refLocation moves at to the entry that ref names, when it names one.
func refLocation(refs map[string]Place, at location, ref string) location {
	if place, ok := refs[ref]; ok && at.place.Part == PartTranscript {
		at.place = place
	}
	return at
}

// AttachedImages counts the images attached to messages that the documents
// name without their data, because publishing leaves them on the computer.
func (rv *Reviewer) AttachedImages() int { return rv.attached }

// HoldsFinding reports whether a finding that blocks is in text, so a caller
// that prints the text can leave it out.
func HoldsFinding(text string, opts Options) bool {
	rv := NewReviewer(opts)
	rv.Text(Place{Part: PartTranscript, EntryIndex: NoEntry}, "", "", strings.TrimSpace(text))
	return Blocking(rv.findings)
}
