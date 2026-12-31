package findings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/peasant-labs/redact"
)

// FormatVersion is the version of the document Record.Encode writes. It is
// part of the redaction policy digest, so raising it makes every stored
// document unreachable and each one is made again.
const FormatVersion = 1

// Field is the findings of one named string.
type Field struct {
	Name     string
	Findings []Finding
}

// Record is the stored result of redacting one entry of a session.
type Record struct {
	// EntryIndex is the position of the entry in its session. It says which
	// saved entry the record belongs to and is not part of what is recorded.
	EntryIndex int
	// Source is the digest of the entry's strings before redaction. Findings
	// are applied only to a text with this digest.
	Source Digest
	// Output is the digest of the entry's strings after redaction. Whoever
	// applies the findings compares the result with it.
	Output Digest
	// Fields holds the strings with a finding. A string that is not here was
	// read and holds nothing to redact, unless Uncovered is set.
	Fields []Field
	// Uncovered says that findings cannot express the redaction of this entry,
	// so the rules must read it each time. Fields is then empty.
	Uncovered bool
}

// FindingsOf returns the findings of one string.
func (r Record) FindingsOf(name string) []Finding {
	for _, field := range r.Fields {
		if field.Name == name {
			return field.Findings
		}
	}
	return nil
}

// The stored document. Findings of one rule with one replacement share a
// "rules" item, and a finding is a list of numbers: its offset, its length, the
// index of its rule, and an offset and a length per capture.
type (
	recordDocument struct {
		SchemaVersion int             `json:"schemaVersion"`
		Rules         []ruleDocument  `json:"rules,omitempty"`
		Fields        []fieldDocument `json:"fields,omitempty"`
		Uncovered     bool            `json:"uncovered,omitempty"`
	}
	ruleDocument struct {
		ID          string          `json:"id"`
		Category    redact.Category `json:"category"`
		Replacement []string        `json:"replacement"`
	}
	fieldDocument struct {
		Name     string  `json:"name"`
		Findings [][]int `json:"findings"`
	}
)

// Encode returns the document of the fields, or nil when there is nothing to
// say: every string was read and none holds anything to redact. The digests
// and the position are stored beside it.
func (r Record) Encode() ([]byte, error) {
	if r.Uncovered && len(r.Fields) > 0 {
		return nil, fmt.Errorf("%w: an entry that findings cannot express has findings", ErrInvalid)
	}
	if len(r.Fields) == 0 && !r.Uncovered {
		return nil, nil
	}
	document := recordDocument{SchemaVersion: FormatVersion, Uncovered: r.Uncovered}
	seen := map[string]int{}
	for _, field := range r.Fields {
		stored := fieldDocument{Name: field.Name, Findings: make([][]int, 0, len(field.Findings))}
		for _, f := range field.Findings {
			if len(f.Literals) != len(f.Captures)+1 {
				return nil, fmt.Errorf("%w: a replacement has %d literals for %d captures", ErrInvalid, len(f.Literals), len(f.Captures))
			}
			rule := ruleDocument{ID: f.Rule, Category: f.Category, Replacement: f.Literals}
			key := fmt.Sprintf("%q", append([]string{f.Rule, string(f.Category)}, f.Literals...))
			index, known := seen[key]
			if !known {
				index = len(document.Rules)
				seen[key] = index
				document.Rules = append(document.Rules, rule)
			}
			numbers := []int{f.Offset, f.Length, index}
			for _, capture := range f.Captures {
				numbers = append(numbers, capture.Offset, capture.Length)
			}
			stored.Findings = append(stored.Findings, numbers)
		}
		document.Fields = append(document.Fields, stored)
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(document); err != nil {
		return nil, fmt.Errorf("encode the redaction findings: %w", err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// Decode reads what Encode wrote. It refuses a document with any other field,
// so nothing but positions, rules and replacements can be stored as findings,
// and any spelling Encode would not write.
func Decode(source, output Digest, document []byte) (Record, error) {
	record := Record{Source: source, Output: output}
	if len(document) == 0 {
		return record, nil
	}
	// The cause is left out of every refusal: it can repeat the document.
	var stored recordDocument
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&stored); err != nil {
		return Record{}, fmt.Errorf("%w: the document is not JSON with positions, rules and replacements and no other field", ErrInvalid)
	}
	if stored.SchemaVersion != FormatVersion {
		return Record{}, fmt.Errorf("%w: the document has version %d, and this build reads version %d", ErrInvalid, stored.SchemaVersion, FormatVersion)
	}
	for _, rule := range stored.Rules {
		if rule.ID == "" || !rule.Category.IsValid() {
			return Record{}, fmt.Errorf("%w: a rule has no ID or no known category", ErrInvalid)
		}
	}
	record.Uncovered = stored.Uncovered
	for _, field := range stored.Fields {
		decoded := Field{Name: field.Name}
		for _, numbers := range field.Findings {
			if len(numbers) < 3 || len(numbers)%2 == 0 || numbers[2] < 0 || numbers[2] >= len(stored.Rules) || slices.Min(numbers) < 0 {
				return Record{}, fmt.Errorf("%w: a finding is not a position, a rule and its captures", ErrInvalid)
			}
			rule := stored.Rules[numbers[2]]
			f := Finding{Span: Span{numbers[0], numbers[1]}, Rule: rule.ID, Category: rule.Category, Literals: rule.Replacement}
			for i := 3; i < len(numbers); i += 2 {
				f.Captures = append(f.Captures, Span{numbers[i], numbers[i+1]})
			}
			decoded.Findings = append(decoded.Findings, f)
		}
		record.Fields = append(record.Fields, decoded)
	}
	again, err := record.Encode()
	if err != nil {
		return Record{}, err
	}
	if !bytes.Equal(again, document) {
		return Record{}, fmt.Errorf("%w: the document is not in the form Encode writes", ErrInvalid)
	}
	return record, nil
}
