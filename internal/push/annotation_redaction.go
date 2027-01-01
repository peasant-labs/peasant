package push

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// AnnotationText is every text of an annotation that leaves this computer.
// What it is attached to is not text: a session, an entry, another annotation,
// an association and a project are named by an identifier or a salted hash,
// which the transcript's own metadata also sends as they are.
type AnnotationText struct {
	Value         string             `json:"value"`
	Reason        *string            `json:"reason,omitempty"`
	AnnotatorName string             `json:"annotatorName,omitempty"`
	Provenance    *schema.Provenance `json:"provenance,omitempty"`
}

// provenanceMethods is the closed set schema.Provenance documents for Method.
var provenanceMethods = []string{"heuristic", "regex", "llm_judge", "manual"}

// RedactAnnotationText hides in an annotation what the redactor hides in a
// transcript. Publishing and `peasant export annotations` both use it, so a
// published annotation and an exported one hide the same things.
//
// permissible is the closed set of the annotation's type, or empty when the
// type takes any text. A value of that set, and a provenance method of its own
// set, is a word of the contract and not of the person, so no rule may rewrite
// it. A value outside the set is text like any other.
func RedactAnnotationText(text AnnotationText, permissible []string, redactor redact.JSONRedactor) (AnnotationText, error) {
	redacted, err := RedactDocument(text, redactor, "annotation", defaults.PushRedactionInputCapBytes)
	if err != nil {
		return AnnotationText{}, err
	}
	if (redacted.Reason == nil) != (text.Reason == nil) || (redacted.Provenance == nil) != (text.Provenance == nil) {
		return AnnotationText{}, errors.New("redact the annotation: a redaction rule removed a part of it instead of rewriting its text; correct the rule")
	}
	if slices.Contains(permissible, text.Value) {
		redacted.Value = text.Value
	}
	if text.Provenance == nil {
		return redacted, nil
	}
	if slices.Contains(provenanceMethods, text.Provenance.Method) {
		redacted.Provenance.Method = text.Provenance.Method
	}
	redacted.Provenance.Details, err = redactDetailNames(redacted.Provenance.Details, redactor)
	return redacted, err
}

// redactDetailNames redacts the names of the provenance details. The document
// redaction covers their values only, because the names of a transcript come
// from its format, while an importing tool chooses these. Two names that
// become the same are numbered, so no detail is lost.
func redactDetailNames(details map[string]string, redactor redact.JSONRedactor) (map[string]string, error) {
	if len(details) == 0 {
		return details, nil
	}
	names := make([]string, 0, len(details))
	for name := range details {
		names = append(names, name)
	}
	slices.Sort(names)
	redacted := make(map[string]string, len(details))
	for _, name := range names {
		base, ok := redactor.RedactJSON(name).(string)
		if !ok {
			return nil, errors.New("redact the annotation: a redaction rule changed the name of a provenance detail into something that is not text; correct the rule")
		}
		unique := base
		for n := 2; ; n++ {
			if _, taken := redacted[unique]; !taken {
				break
			}
			unique = base + "-" + strconv.Itoa(n)
		}
		redacted[unique] = details[name]
	}
	return redacted, nil
}

// AnnotationRedaction is what a push needs before it may send an annotation.
type AnnotationRedaction struct {
	// Redactor is the engine the transcripts of the same push are redacted
	// with: the built-in rules and the person's own patterns, at one level.
	Redactor redact.JSONRedactor
	// Sent remembers the redacted forms this computer sent.
	Sent SentAnnotations
	// ConfigFile is where the person's own patterns are, for a refusal to name.
	ConfigFile string
	// LostUnseen is set by a caller that cannot show the person the lost
	// annotations. They are not marked as said then, so a later push says them.
	LostUnseen bool
}

// annotationRedactor redacts the annotations of one push run. Many of them
// repeat the same few texts, so each distinct text goes through the rules once.
type annotationRedactor struct {
	engine redact.JSONRedactor
	seen   map[string]AnnotationText
}

// redact returns the item as it may be sent, with its content hash set.
func (r *annotationRedactor) redact(item schema.AnnotationPushItem, permissible []string) (schema.AnnotationPushItem, error) {
	text := AnnotationText{Value: item.Value, Reason: item.Reason, AnnotatorName: item.AnnotatorName, Provenance: item.Provenance}
	document, err := json.Marshal(text)
	if err != nil {
		return schema.AnnotationPushItem{}, fmt.Errorf("redact the annotation: encode it: %w", err)
	}
	key := strconv.FormatBool(slices.Contains(permissible, item.Value)) + string(document)
	redacted, ok := r.seen[key]
	if !ok {
		if redacted, err = RedactAnnotationText(text, permissible, r.engine); err != nil {
			return schema.AnnotationPushItem{}, err
		}
		if r.seen == nil {
			r.seen = map[string]AnnotationText{}
		}
		r.seen[key] = redacted
	}
	item.Value, item.Reason, item.AnnotatorName, item.Provenance = redacted.Value, redacted.Reason, redacted.AnnotatorName, redacted.Provenance
	item.ContentHash = item.ComputeContentHash()
	return item, nil
}
