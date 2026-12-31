package redactchoice

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// RedactMessages returns entries with those redacted whole of which the person
// redacted every text. What the entry was and where stays, so the transcript
// keeps its shape.
func (s Set) RedactMessages(entries []schema.SessionEntry) ([]schema.SessionEntry, error) {
	var whole []Text
	for _, text := range s.Redact {
		if text.Whole {
			whole = append(whole, text)
		}
	}
	if len(whole) == 0 {
		return entries, nil
	}
	finder := newFinder(s.Key, whole)
	redacted := func(text string) bool {
		return slices.ContainsFunc(finder.find(text), func(place found) bool { return place.at == span{0, len(text)} })
	}
	out := make([]schema.SessionEntry, len(entries))
	for i, entry := range entries {
		texts := TextsOf(entry)
		if len(texts) > 0 && !slices.ContainsFunc(texts, func(text string) bool { return !redacted(text) }) {
			var err error
			if entry, err = redactWhole(entry); err != nil {
				return nil, err
			}
		}
		out[i] = entry
	}
	return out, nil
}

// TextsOf returns the texts of an entry: what was said, and the input and the
// output of a tool.
func TextsOf(entry schema.SessionEntry) (texts []string) {
	for _, text := range []*string{entry.ContentPreview, entry.ToolInput, entry.ToolOutput} {
		if text != nil && strings.TrimSpace(*text) != "" {
			texts = append(texts, *text)
		}
	}
	return texts
}

// Taker returns a function that takes out what the person redacted in a text. It
// runs no rule.
func (s Set) Taker() func(text string) string {
	redacted, secrets, left := s.finders()
	return (&Redactor{redacted: redacted, secrets: secrets, left: left}).withoutRedacted
}

// MadeFrom reports whether a title was made from a text: the text holds the
// parts of the title in their order, apart from case, white space, the dots that
// shorten it and what a rule has already taken out of it.
func MadeFrom(title, text string) bool {
	flat := func(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), " ")) }
	text, any := flat(text), false
	for _, part := range betweenMarks(strings.TrimRight(flat(title), ".…")) {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		at := strings.Index(text, part)
		if at < 0 {
			return false
		}
		text, any = text[at+len(part):], true
	}
	return any
}

// betweenMarks returns the parts of a flat title around what looks like a mark
// of a rule, such as <email> or [redacted].
func betweenMarks(title string) (parts []string) {
	closing := map[byte]string{'<': ">", '[': "]"}
	from := 0
	for at := 0; at < len(title); at++ {
		end, opens := closing[title[at]]
		if !opens {
			continue
		}
		length := strings.Index(title[at:], end)
		if length < 0 {
			continue
		}
		if name := title[at+1 : at+length]; name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_ -") != "" {
			continue
		}
		parts = append(parts, title[from:at])
		at += length
		from = at + 1
	}
	return append(parts, title[from:])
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
