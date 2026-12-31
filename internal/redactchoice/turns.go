package redactchoice

import (
	"encoding/json"
	"strings"

	"github.com/peasant-labs/schema"
)

// RedactTurns returns entries with the chosen ones, and every entry that belongs
// to one of them, redacted whole, and the texts that were taken out. What the
// entry was and where stays, so the transcript keeps its shape.
func RedactTurns(entries []schema.SessionEntry, chosen []int) ([]schema.SessionEntry, TakenTexts, error) {
	taken := TakenTexts{}
	if len(chosen) == 0 {
		return entries, taken, nil
	}
	redacted := make(map[int]bool, len(chosen))
	for _, index := range chosen {
		redacted[index] = true
	}
	out := make([]schema.SessionEntry, len(entries))
	for i, entry := range entries {
		if entry.ParentIndex != nil && redacted[*entry.ParentIndex] {
			redacted[entry.EntryIndex] = true
		}
		if redacted[entry.EntryIndex] {
			taken.add(entry)
			var err error
			if entry, err = redactWhole(entry); err != nil {
				return nil, nil, err
			}
		}
		out[i] = entry
	}
	return out, taken, nil
}

// TakenTexts holds the texts of the entries that were redacted whole, by the
// role that wrote them.
type TakenTexts map[schema.Role][]string

func (t TakenTexts) add(entry schema.SessionEntry) {
	for _, text := range []*string{entry.ContentPreview, entry.ToolInput, entry.ToolOutput} {
		if text != nil && strings.TrimSpace(*text) != "" {
			t[entry.Role] = append(t[entry.Role], *text)
		}
	}
}

// RedactCopies redacts the entries of an earlier part of the session that hold
// exactly a text that was taken out. A session that was compacted has the same
// turn in both.
func (t TakenTexts) RedactCopies(entries []schema.SessionEntry) ([]schema.SessionEntry, error) {
	if len(t) == 0 {
		return entries, nil
	}
	out := make([]schema.SessionEntry, len(entries))
	for i, entry := range entries {
		for _, text := range t[entry.Role] {
			if sameText(entry.ContentPreview, text) || sameText(entry.ToolInput, text) || sameText(entry.ToolOutput, text) {
				var err error
				if entry, err = redactWhole(entry); err != nil {
					return nil, err
				}
				break
			}
		}
		out[i] = entry
	}
	return out, nil
}

func sameText(field *string, text string) bool { return field != nil && *field == text }

// Holds reports whether a title was made from a text that was taken out: it is
// a part of it, apart from the white space and the dots that shorten it.
func (t TakenTexts) Holds(title string) bool {
	flat := func(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), " ")) }
	title = strings.TrimSpace(strings.TrimRight(flat(title), ".…"))
	if title == "" {
		return false
	}
	for _, texts := range t {
		for _, text := range texts {
			if strings.Contains(flat(text), title) {
				return true
			}
		}
	}
	return false
}

// observedModelKey is the one member of an extra document that a redacted entry
// keeps: which model wrote it.
const observedModelKey = "model_id"

func redactWhole(entry schema.SessionEntry) (schema.SessionEntry, error) {
	for _, field := range []**string{&entry.ContentPreview, &entry.ToolInput, &entry.ToolOutput} {
		if *field != nil && **field != "" {
			placeholder := TextPlaceholder
			*field = &placeholder
		}
	}
	// The full text of an entry can be in a blob that its ref names.
	entry.SourceEntryRef = ""
	if entry.Extra == nil {
		return entry, nil
	}
	var document map[string]json.RawMessage
	if json.Unmarshal([]byte(*entry.Extra), &document) != nil {
		entry.Extra = nil
		return entry, nil
	}
	model, ok := document[observedModelKey]
	if !ok {
		entry.Extra = nil
		return entry, nil
	}
	raw, err := json.Marshal(map[string]json.RawMessage{observedModelKey: model})
	if err != nil {
		return entry, err
	}
	text := string(raw)
	entry.Extra = &text
	return entry, nil
}
