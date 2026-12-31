package push

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	regexp "github.com/wasilibs/go-re2"
)

// The refusals of a rebuild. The raw text is never the answer to one of them.
var (
	// ErrFindingsMismatch says that applying stored findings did not give the
	// text they were recorded with.
	ErrFindingsMismatch = errors.New("the stored redaction findings do not give the redacted text they were recorded with")
	// ErrFindingsMissing says that a rebuild met an entry with no stored
	// findings for its text, or one that findings cannot express, so it does not
	// know what to redact in it. The rules have to read the session again.
	ErrFindingsMissing = errors.New("an entry has no stored redaction findings to apply")
)

// FindingsRecorder redacts entries as RedactEntries does and records what it
// did as findings. Every record is checked against the output of RedactEntries
// before it is returned.
type FindingsRecorder struct {
	redactor  redact.Redactor
	templates map[string]ruleTemplate
}

// NewFindingsRecorder builds the recorder of a policy. The recorder builds its
// own redactor from the policy, so the findings and the policy digest they are
// stored under cannot come from two configurations.
//
// The maximum level is refused. There the engine renames identifiers in code
// and replaces words by their entropy, and reports neither as a match.
func NewFindingsRecorder(policy store.RedactionPolicy) (*FindingsRecorder, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	if current := store.CurrentRedactionPolicy(policy.Level, policy.CustomPatterns, policy.XDG); !reflect.DeepEqual(current, policy) {
		return nil, fmt.Errorf("record redaction findings: the policy names rule set %s and engine %s, and this build has %s and %s; nothing was redacted; build the policy with store.CurrentRedactionPolicy", policy.RuleSetVersion, policy.EngineIdentity, current.RuleSetVersion, current.EngineIdentity)
	}
	if policy.Level == redact.Maximum {
		return nil, fmt.Errorf("record redaction findings: the %s level changes text without reporting a match, so findings cannot repeat it; nothing was redacted; use RedactEntries at this level", policy.Level)
	}
	redactor, err := redact.NewRedactor(policy.Level, policy.CustomPatterns, policy.XDG)
	if err != nil {
		return nil, err
	}
	recorder := &FindingsRecorder{redactor: redactor, templates: map[string]ruleTemplate{}}
	// The engine takes the replacement of a rule by its ID, the last rule first.
	for _, rule := range redact.Rules {
		recorder.templates[rule.ID] = newRuleTemplate(rule.Pattern, rule.Replacement)
	}
	for _, pattern := range policy.CustomPatterns {
		compiled, err := regexp.Compile(pattern.Pattern)
		if err != nil {
			return nil, err
		}
		recorder.templates[pattern.ID] = newRuleTemplate(compiled, pattern.Replacement)
	}
	return recorder, nil
}

// RedactedEntries is the redacted form of a list of entries.
type RedactedEntries struct {
	Entries []schema.SessionEntry
	// Records holds one record per entry, to store.
	Records []findings.Record
	// Output is the digest of the whole redacted list.
	Output findings.Digest
	// Scanned counts the entries the rules read, because no record was given
	// or because findings cannot express the entry.
	Scanned int
}

// RedactEntries returns what the function RedactEntries returns for the same
// entries. An entry with a stored record is made from its findings, and the
// rules read only the others.
//
// The size limit of a publication holds for the entries the rules read. The
// assembled documents are held to it when they are built.
func (r *FindingsRecorder) RedactEntries(entries []schema.SessionEntry, stored map[findings.Digest]findings.Record) (RedactedEntries, error) {
	return redactWithFindings(r, entries, stored)
}

// RebuildEntries makes the redacted entries of a stored projection. Every entry
// is made from its stored findings in one pass, with no pattern matching, and
// the result must have the output digest of the projection. A difference is
// ErrFindingsMismatch and an entry with no record is ErrFindingsMissing. In
// both cases nothing is returned.
//
// A projection made with a person's choices is refused, because this applies
// the findings as the rules made them.
func RebuildEntries(projection store.RedactedProjection, entries []schema.SessionEntry, stored map[findings.Digest]findings.Record) (RedactedEntries, error) {
	if projection.ChoicesDigest != store.NoRedactionChoices {
		return RedactedEntries{}, fmt.Errorf("rebuild the redacted entries of session %s: its projection was made with the choices %q, which a rebuild does not apply; nothing was returned", projection.SessionID, projection.ChoicesDigest)
	}
	result, err := redactWithFindings(nil, entries, stored)
	if err != nil {
		return RedactedEntries{}, fmt.Errorf("rebuild the redacted entries of session %s: %w", projection.SessionID, err)
	}
	if result.Output.String() != projection.OutputDigest {
		return RedactedEntries{}, fmt.Errorf("rebuild the redacted entries of session %s: %w: the whole output differs; nothing was returned", projection.SessionID, ErrFindingsMismatch)
	}
	return result, nil
}

func redactWithFindings(r *FindingsRecorder, entries []schema.SessionEntry, stored map[findings.Digest]findings.Record) (RedactedEntries, error) {
	prepared, err := prepareEntries(entries)
	if err != nil {
		return RedactedEntries{}, err
	}
	result := RedactedEntries{Entries: make([]schema.SessionEntry, len(prepared))}
	outputs := make([]string, len(prepared))
	result.Records = make([]findings.Record, len(prepared))
	var unread []schema.SessionEntry
	var positions []int
	for i, entry := range prepared {
		source := entryDigest(entry)
		record, ok := stored[source]
		if !ok || record.Uncovered {
			unread, positions = append(unread, entry), append(positions, i)
			continue
		}
		rebuilt, err := applyToEntry(entry, record)
		if err != nil {
			return RedactedEntries{}, fmt.Errorf("entry %d: %w: %w; nothing was returned", i, ErrFindingsMismatch, err)
		}
		output := entryDigest(rebuilt)
		if record.Source != source || output != record.Output {
			return RedactedEntries{}, fmt.Errorf("entry %d: %w; nothing was returned", i, ErrFindingsMismatch)
		}
		result.Entries[i], outputs[i] = rebuilt, string(output[:])
		record.EntryIndex = entry.EntryIndex
		result.Records[i] = record
	}
	if len(unread) > 0 {
		if r == nil {
			return RedactedEntries{}, fmt.Errorf("entry %d: %w; nothing was returned", positions[0], ErrFindingsMissing)
		}
		// RedactEntries is what defines the result. It clears fields of the
		// slice it is given, so it gets a copy.
		redacted, err := RedactEntries(r.redactor, slices.Clone(unread))
		if err != nil {
			return RedactedEntries{}, err
		}
		if len(redacted) != len(unread) {
			return RedactedEntries{}, fmt.Errorf("record redaction findings: redaction returned %d entries for %d; nothing was returned", len(redacted), len(unread))
		}
		result.Scanned = len(unread)
		for n, i := range positions {
			output := entryDigest(redacted[n])
			result.Entries[i], outputs[i] = redacted[n], string(output[:])
			result.Records[i] = r.recordEntry(unread[n], redacted[n])
		}
	}
	result.Output = findings.DigestOf("peasant/redacted-entries/v1", outputs...)
	return result, nil
}

// recordEntry records one redacted entry. The record is Uncovered when the
// findings do not give exactly the redacted entry.
func (r *FindingsRecorder) recordEntry(source, redacted schema.SessionEntry) findings.Record {
	record := findings.Record{EntryIndex: source.EntryIndex, Source: entryDigest(source), Output: entryDigest(redacted)}
	uncovered := record
	uncovered.Uncovered = true
	var err error
	if record.Fields, err = r.entryFindings(source); err != nil {
		return uncovered
	}
	rebuilt, err := applyToEntry(source, record)
	if err != nil || !reflect.DeepEqual(rebuilt, redacted) {
		return uncovered
	}
	return record
}

// entryFindings returns what the rules match in each string of a prepared
// entry. With an error it returns what it found before.
func (r *FindingsRecorder) entryFindings(entry schema.SessionEntry) (fields []findings.Field, err error) {
	_, isPi, err := ingest.DecodePiEntryExtra(entry)
	if err != nil {
		return nil, err
	}
	rewriteEntry(entry, func(name, value string) string {
		var list []findings.Finding
		var fieldErr error
		if name == entryExtraField {
			list, fieldErr = r.jsonFindings(value, !isPi, true)
		} else {
			list, fieldErr = r.textFindings(value)
		}
		err = errors.Join(err, fieldErr)
		if len(list) > 0 {
			fields = append(fields, findings.Field{Name: name, Findings: list})
		}
		return value
	})
	return fields, err
}

// CountDetails returns how many different details a redaction replaces in the
// entries it was made from. A detail that is there many times counts once. The
// rules read again only an entry that findings cannot express.
func (r *FindingsRecorder) CountDetails(entries []schema.SessionEntry, records []findings.Record) (int, error) {
	prepared, err := prepareEntries(entries)
	if err != nil {
		return 0, err
	}
	if len(prepared) != len(records) {
		return 0, fmt.Errorf("count the details to redact: %d entries have %d records; redact the entries again", len(prepared), len(records))
	}
	type detail struct {
		category redact.Category
		text     string
	}
	details := map[detail]struct{}{}
	for i, entry := range prepared {
		record := records[i]
		if record.Uncovered {
			// The rules replaced something here, or the entry would be covered.
			// What they matched is still known when only its spelling was not.
			record.Fields, _ = r.entryFindings(entry)
		}
		rewriteEntry(entry, func(name, value string) string {
			for _, f := range findings.Applied(record.FindingsOf(name)) {
				details[detail{f.Category, value[f.Offset : f.Offset+f.Length]}] = struct{}{}
			}
			return value
		})
	}
	return len(details), nil
}

// applyToEntry applies the findings of a record to a prepared entry.
func applyToEntry(entry schema.SessionEntry, record findings.Record) (schema.SessionEntry, error) {
	var err error
	rebuilt := rewriteEntry(entry, func(name, value string) string {
		out, fieldErr := findings.Apply(value, record.FindingsOf(name))
		err = errors.Join(err, fieldErr)
		return out
	})
	if err != nil {
		return schema.SessionEntry{}, err
	}
	if entry.Extra == nil {
		return rebuilt, nil
	}
	// RedactEntries puts the recorded model back after the rules ran, which
	// also writes the document in its canonical form.
	if _, isPi, err := ingest.DecodePiEntryExtra(entry); err != nil || isPi {
		return rebuilt, err
	}
	model, present, err := observedModelFromExtra(entry.Extra)
	if err != nil || !present {
		return rebuilt, err
	}
	rebuilt.Extra, err = restoreObservedModelExtra(rebuilt.Extra, model)
	return rebuilt, err
}

// prepareEntries returns the entries a publication holds, in the form the
// rules read: without the parts peasant could not read, without the private
// parts of an extra document, and in valid UTF-8. It matches no pattern.
func prepareEntries(entries []schema.SessionEntry) ([]schema.SessionEntry, error) {
	prepared, _, err := ingest.LeaveOutUnreadParts(entries)
	if err != nil {
		return nil, err
	}
	for i := range prepared {
		entry := prepared[i]
		extra, isPi, err := ingest.DecodePiEntryExtra(entry)
		if err != nil {
			return nil, err
		}
		switch {
		case isPi:
			extra.Metadata = slices.Clone(extra.Metadata)
			for j := range extra.Metadata {
				if extra.Metadata[j].Data, err = ingest.SanitizePiMetadataData(extra.Metadata[j].Data, nil); err != nil {
					return nil, err
				}
			}
			entry.Extra, err = ingest.EncodePiExtra(extra)
		case entry.Harness == schema.HarnessAntigravityCLI && entry.Extra != nil:
			entry.Extra, err = ingest.StripAntigravityCLIPrivateExtra(entry)
		}
		if err != nil {
			return nil, err
		}
		prepared[i] = rewriteEntry(entry, func(name, value string) string {
			// The extra document goes through no such encoding.
			if name == entryExtraField || utf8.ValidString(value) {
				return value
			}
			// JSON encodes each invalid byte as one replacement character, and
			// so does this conversion.
			return string([]rune(value))
		})
	}
	return prepared, nil
}

// entryExtraField is the name of the one string of an entry that is a JSON
// document and is redacted as one.
const entryExtraField = "extra"

// rewriteEntry returns a copy of an entry with every string it holds passed
// through rewrite, by JSON name. A string added to schema.SessionEntry must be
// added here: a test compares the names with the type.
func rewriteEntry(e schema.SessionEntry, rewrite func(name, value string) string) schema.SessionEntry {
	rewriteString("sessionId", &e.SessionID, rewrite)
	rewriteString("harness", &e.Harness, rewrite)
	rewriteString("entryType", &e.EntryType, rewrite)
	rewriteString("role", &e.Role, rewrite)
	rewriteOptional("contentPreview", &e.ContentPreview, rewrite)
	rewriteOptional("toolKind", &e.ToolKind, rewrite)
	rewriteOptional("toolNamesCsv", &e.ToolNamesCSV, rewrite)
	rewriteOptional("stopReason", &e.StopReason, rewrite)
	rewriteOptional("toolCallId", &e.ToolCallID, rewrite)
	rewriteOptional("entryId", &e.EntryID, rewrite)
	rewriteOptional("parentEntryId", &e.ParentEntryID, rewrite)
	rewriteOptional("toolInput", &e.ToolInput, rewrite)
	rewriteOptional("toolOutput", &e.ToolOutput, rewrite)
	rewriteOptional(entryExtraField, &e.Extra, rewrite)
	rewriteOptional("partType", &e.PartType, rewrite)
	rewriteString("sourceEntryRef", &e.SourceEntryRef, rewrite)
	if e.Provenance != nil {
		p := *e.Provenance
		rewriteString("provenance.origin", &p.Origin, rewrite)
		rewriteString("provenance.actor", &p.Actor, rewrite)
		rewriteString("provenance.delivery", &p.Delivery, rewrite)
		rewriteString("provenance.ownership", &p.Ownership, rewrite)
		rewriteString("provenance.evidence", &p.Evidence, rewrite)
		rewriteString("provenance.inputModality", &p.InputModality, rewrite)
		rewriteString("provenance.submissionRef", &p.SubmissionRef, rewrite)
		e.Provenance = &p
	}
	return e
}

func rewriteString[T ~string](name string, value *T, rewrite func(name, value string) string) {
	*value = T(rewrite(name, string(*value)))
}

func rewriteOptional[T ~string](name string, value **T, rewrite func(name, value string) string) {
	if *value == nil {
		return
	}
	rewritten := T(rewrite(name, string(**value)))
	*value = &rewritten
}

// entryDigest is the digest of every string of an entry. It covers no number,
// so the position of an entry in its session does not change it.
func entryDigest(entry schema.SessionEntry) findings.Digest {
	var values []string
	rewriteEntry(entry, func(name, value string) string {
		values = append(values, name, value)
		return value
	})
	return findings.DigestOf("peasant/redaction-entry/v1", values...)
}

// textFindings returns the findings of a string that the engine redacts as
// plain text, matches that overlap an earlier one included.
func (r *FindingsRecorder) textFindings(source string) ([]findings.Finding, error) {
	matches := r.redactor.Detect(source)
	list := make([]findings.Finding, 0, len(matches))
	for _, match := range matches {
		finding, err := r.finding(source, match)
		if err != nil {
			return nil, err
		}
		list = append(list, finding)
	}
	return list, nil
}

// finding turns a match into a finding. What the engine puts in place of the
// match is compared with what the finding will put there.
func (r *FindingsRecorder) finding(source string, match redact.Match) (findings.Finding, error) {
	f := findings.Finding{Span: findings.Span{Offset: match.Offset, Length: match.Length}, Rule: match.Rule, Category: match.Category}
	matched := source[match.Offset : match.Offset+match.Length]
	replaced := r.redactor.Redact(matched, []redact.Match{{Rule: match.Rule, Length: match.Length, Category: match.Category, MatchedText: matched}})
	template, known := r.templates[match.Rule]
	switch {
	case known && replaced != template.text:
		// The replacement repeats a part of the match. Only the position of
		// that part is recorded.
		f.Literals, f.Captures = template.expand(matched, match.Offset)
		again, err := findings.Apply(source, []findings.Finding{f})
		if err != nil || again != source[:match.Offset]+replaced+source[match.Offset+match.Length:] {
			return findings.Finding{}, fmt.Errorf("record a match of redaction rule %q: its replacement is not made of the rule's text and parts of the match", match.Rule)
		}
	case known || strings.HasPrefix(match.Rule, "xdg_"):
		// The rules the engine makes from the XDG folders have no capture.
		f.Literals = []string{replaced}
	default:
		return findings.Finding{}, fmt.Errorf("record a match of redaction rule %q: the rule is not in the rule table or the policy", match.Rule)
	}
	return f, nil
}

// rulePattern is what a template needs of a compiled pattern. The rules of the
// redact module and the configured patterns are compiled by two engines. When
// the two take a match apart in another way, the entry has no record (see
// finding).
type rulePattern interface {
	FindAllStringSubmatchIndex(s string, n int) [][]int
	SubexpNames() []string
}

// ruleTemplate is the pattern of a rule and its replacement text.
type ruleTemplate struct {
	pattern rulePattern
	text    string
	tokens  [][]int
}

// templateToken matches one "$$", "${name}" or "$name" of a replacement text.
var templateToken = regexp.MustCompile(`\$(?:(\$)|\{([\pL\p{Nd}_]+)\}|([\pL\p{Nd}_]+))`)

func newRuleTemplate(pattern rulePattern, text string) ruleTemplate {
	return ruleTemplate{pattern: pattern, text: text, tokens: templateToken.FindAllStringSubmatchIndex(text, -1)}
}

// expand returns what regexp.ReplaceAllString makes of the matched text, as
// literals and ranges of the source that the match starts at offset in.
func (t ruleTemplate) expand(matched string, offset int) ([]string, []findings.Span) {
	var b findings.Replacement
	cursor := 0
	for _, groups := range t.pattern.FindAllStringSubmatchIndex(matched, -1) {
		b.Capture(offset+cursor, groups[0]-cursor)
		cursor = groups[1]
		last := 0
		for _, token := range t.tokens {
			b.Literal(t.text[last:token[0]])
			last = token[1]
			if token[2] >= 0 {
				b.Literal("$")
				continue
			}
			name := t.text[max(token[4], token[6]):max(token[5], token[7])]
			if group := t.group(name, groups); group >= 0 {
				b.Capture(offset+groups[2*group], groups[2*group+1]-groups[2*group])
			}
		}
		b.Literal(t.text[last:])
	}
	b.Capture(offset+cursor, len(matched)-cursor)
	return b.Parts()
}

// group returns the capture group a name in the replacement text stands for,
// or -1 when that group did not take part in the match.
func (t ruleTemplate) group(name string, groups []int) int {
	if number, err := strconv.Atoi(name); err == nil {
		if 2*number+1 < len(groups) && groups[2*number] >= 0 {
			return number
		}
		return -1
	}
	for number, candidate := range t.pattern.SubexpNames() {
		if candidate == name && groups[2*number] >= 0 {
			return number
		}
	}
	return -1
}

// jsonFindings returns the findings of a string that holds a JSON document, as
// redactEntryExtra redacts it: each string in the document by itself, then,
// when withText is set, the result once more as text. The two passes become one
// list. The offsets are in the document as it is written, escapes included.
func (r *FindingsRecorder) jsonFindings(document string, withText, maskNumbers bool) ([]findings.Finding, error) {
	var list []findings.Finding
	for i := 0; i < len(document); i++ {
		if document[i] != '"' {
			continue
		}
		start := i
		for i++; i < len(document) && document[i] != '"'; i++ {
			if document[i] == '\\' {
				i++
			}
		}
		if i >= len(document) {
			return nil, fmt.Errorf("record redaction findings: a string in the extra document does not end")
		}
		token := document[start : i+1]
		var text string
		if err := json.Unmarshal([]byte(token), &text); err != nil {
			return nil, fmt.Errorf("record redaction findings: a string in the extra document cannot be read")
		}
		var inner []findings.Finding
		var err error
		if trimmed := strings.TrimSpace(text); withText && len(trimmed) > 1 && strings.ContainsRune(`{["`, rune(trimmed[0])) && json.Valid([]byte(text)) {
			inner, err = r.jsonFindings(text, true, false)
		} else {
			inner, err = r.textFindings(text)
		}
		if err != nil {
			return nil, err
		}
		if len(inner) == 0 {
			continue
		}
		offsets := tokenOffsets(token, len(text))
		mapped, err := moveFindings(inner, func(offset int) int { return start + offsets[offset] }, escapeJSONText)
		if err != nil {
			return nil, err
		}
		list = append(list, mapped...)
	}
	if !withText {
		return list, nil
	}
	between, err := findings.Apply(document, list)
	if err != nil {
		return nil, err
	}
	masked, original := between, func(offset int) int { return offset }
	if maskNumbers {
		if masked, original, err = maskNumbersWithOffsets(between); err != nil {
			return nil, err
		}
	}
	asText, err := r.textFindings(masked)
	if err != nil {
		return nil, err
	}
	if asText, err = moveFindings(asText, original, nil); err != nil {
		return nil, err
	}
	return findings.Compose(document, list, asText)
}

// moveFindings rewrites findings of a derived text as findings of the text it
// came from. at maps an offset, and literal, when set, a replacement text.
func moveFindings(list []findings.Finding, at func(int) int, literal func(string) (string, error)) ([]findings.Finding, error) {
	move := func(span findings.Span) findings.Span {
		start := at(span.Offset)
		return findings.Span{Offset: start, Length: at(span.Offset+span.Length) - start}
	}
	moved := make([]findings.Finding, len(list))
	for i, f := range list {
		f.Span = move(f.Span)
		f.Captures = slices.Clone(f.Captures)
		for j := range f.Captures {
			f.Captures[j] = move(f.Captures[j])
		}
		if literal != nil {
			f.Literals = slices.Clone(f.Literals)
			for j := range f.Literals {
				var err error
				if f.Literals[j], err = literal(f.Literals[j]); err != nil {
					return nil, err
				}
			}
		}
		moved[i] = f
	}
	return moved, nil
}

// escapeJSONText returns text as it is written inside a JSON string.
func escapeJSONText(text string) (string, error) {
	encoded, err := json.Marshal(text)
	if err != nil {
		return "", err
	}
	return string(encoded[1 : len(encoded)-1]), nil
}

// tokenOffsets maps each byte offset in the text of a JSON string to the
// offset in the string as it is written, quote included. An offset inside a
// character maps to the start of that character.
func tokenOffsets(token string, textLength int) []int {
	offsets := make([]int, 0, textLength+1)
	add := func(at, width int) {
		for range width {
			offsets = append(offsets, at)
		}
	}
	for i := 1; i < len(token)-1; {
		if token[i] != '\\' {
			add(i, 1)
			i++
			continue
		}
		size := 2
		if token[i+1] == 'u' {
			size = 6
			// A surrogate pair is one character in two escapes.
			if i+12 < len(token) && strings.EqualFold(token[i+2:i+3], "d") && strings.ContainsRune("89abAB", rune(token[i+3])) && token[i+6] == '\\' && token[i+7] == 'u' {
				size = 12
			}
		}
		var character string
		if json.Unmarshal([]byte(`"`+token[i:i+size]+`"`), &character) != nil {
			break
		}
		add(i, len(character))
		i += size
	}
	for len(offsets) <= textLength {
		offsets = append(offsets, len(token)-1)
	}
	return offsets
}

// maskNumbersWithOffsets is maskJSONNumbers with a function that maps an
// offset in the masked document to the offset in doc.
func maskNumbersWithOffsets(doc string) (string, func(int) int, error) {
	spans, err := jsonNumberSpans(doc)
	if err != nil {
		return "", nil, err
	}
	masked, _, err := maskJSONNumbers(doc)
	if err != nil {
		return "", nil, err
	}
	// after[i] is the offset just after mask i, in the masked document.
	after := make([]int, len(spans))
	removed := 0
	for i, span := range spans {
		removed += span[1] - span[0] - len(jsonNumberMask)
		after[i] = span[1] - removed
	}
	return masked, func(offset int) int {
		// The last mask that ends at or before the offset gives the shift.
		n, found := slices.BinarySearch(after, offset)
		if found {
			n++
		}
		if n == 0 {
			return offset
		}
		return offset - after[n-1] + spans[n-1][1]
	}, nil
}
