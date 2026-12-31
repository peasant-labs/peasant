package privacycheck

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// HiddenKind is what a hidden value is. It is a closed set.
type HiddenKind string

const (
	HiddenKeys     HiddenKind = "keys"
	HiddenPaths    HiddenKind = "paths"
	HiddenEmails   HiddenKind = "emails"
	HiddenPersonal HiddenKind = "personal_details"
	HiddenProject  HiddenKind = "project_details"
)

// AllHiddenKinds is the closed set, in the order it is shown.
var AllHiddenKinds = []HiddenKind{HiddenKeys, HiddenPaths, HiddenEmails, HiddenPersonal, HiddenProject}

// Category is the redaction category of the kind.
func (k HiddenKind) Category() redact.Category {
	switch k {
	case HiddenKeys:
		return redact.CategorySecrets
	case HiddenPaths:
		return redact.CategoryPaths
	case HiddenEmails, HiddenPersonal:
		return redact.CategoryPII
	case HiddenProject:
		return redact.CategoryProject
	}
	return ""
}

// emailRule is the redaction rule for email addresses.
const emailRule = "email"

// hiddenKindOf returns the kind of one match. A category this version does not
// know is an error: a count that leaves it out would be wrong.
func hiddenKindOf(match redact.Match) (HiddenKind, error) {
	return HiddenKindOf(match.Rule, match.Category)
}

// HiddenKindOf returns the kind of what a rule redacts.
func HiddenKindOf(rule string, category redact.Category) (HiddenKind, error) {
	if err := category.Validate(); err != nil {
		return "", err
	}
	switch {
	case rule == emailRule:
		return HiddenEmails, nil
	case category == redact.CategorySecrets:
		return HiddenKeys, nil
	case category == redact.CategoryPaths:
		return HiddenPaths, nil
	case category == redact.CategoryPII:
		return HiddenPersonal, nil
	default:
		return HiddenProject, nil
	}
}

// hiddenValues holds the distinct values redaction hid, by digest.
type hiddenValues map[hiddenValue]struct{}

type hiddenValue struct {
	kind   HiddenKind
	digest [sha256.Size]byte
}

func (h hiddenValues) add(kind HiddenKind, value string) {
	h[hiddenValue{kind, sha256.Sum256([]byte(value))}] = struct{}{}
}

// countingRedactor is the redactor of a publish, and it notes what each call
// hid. It returns what the redactor it holds returns, unchanged.
type countingRedactor struct {
	ingest.TextRedactor
	detector redact.Redactor
	values   hiddenValues
	err      error
}

func newCountingRedactor(r redact.Redactor) *countingRedactor {
	return &countingRedactor{TextRedactor: r, detector: r, values: hiddenValues{}}
}

// Rules gives the choices of a person access to the engine underneath.
func (c *countingRedactor) Rules() redactchoice.Rules { return c.TextRedactor }

// RedactJSON implements ingest.TextRedactor.
func (c *countingRedactor) RedactJSON(value any) any {
	redacted := c.TextRedactor.RedactJSON(value)
	c.compare(value, redacted, HiddenKeys)
	return redacted
}

// RedactMetadata implements ingest.TextRedactor. A field of the metadata that
// no rule matched and that still changed held a private path.
func (c *countingRedactor) RedactMetadata(meta *ingest.UnifiedMetadata) *ingest.UnifiedMetadata {
	redacted := c.TextRedactor.RedactMetadata(meta)
	before, beforeErr := jsonTree(meta)
	after, afterErr := jsonTree(redacted)
	if err := errors.Join(beforeErr, afterErr); err != nil {
		c.err = fmt.Errorf("count what redaction hid in the session details: %w", err)
		return redacted
	}
	c.compare(before, after, HiddenPaths)
	return redacted
}

func jsonTree(meta *schema.UnifiedMetadata) (value any, err error) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(raw, &value)
	return value, err
}

// compare notes what differs between a value and its redacted form. whole is
// the kind of a string that changed although no rule matches inside it, such as
// the value of a member whose name says it is a secret.
func (c *countingRedactor) compare(before, after any, whole HiddenKind) {
	switch was := before.(type) {
	case string:
		if is, ok := after.(string); ok && is != was {
			c.note(was, whole)
		}
	case []any:
		if is, ok := after.([]any); ok && len(is) == len(was) {
			for i := range was {
				c.compare(was[i], is[i], whole)
			}
		}
	case map[string]any:
		if is, ok := after.(map[string]any); ok {
			for key := range was {
				c.compare(was[key], is[key], whole)
			}
		}
	}
}

// note counts the values the rules match in a string that redaction changed. A
// match inside encoded image data is a chance match, not something hidden.
func (c *countingRedactor) note(text string, whole HiddenKind) {
	marked, images := sessionreview.TakeImages(text)
	end := 0
	found := false
	for _, match := range c.detector.Detect(marked) {
		if match.Offset < end {
			continue // inside the longer match before it, which was replaced
		}
		found = true
		end = match.Offset + match.Length
		kind, err := hiddenKindOf(match)
		if err != nil {
			c.err = fmt.Errorf("count what redaction hid: %w", err)
			return
		}
		c.values.add(kind, match.MatchedText)
	}
	if !found && len(images) == 0 {
		c.values.add(whole, text)
	}
}
