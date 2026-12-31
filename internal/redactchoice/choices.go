// Package redactchoice applies what a person chose to redact, or to leave in,
// on top of the redaction rules.
package redactchoice

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// What readers see in place of something a person redacted. The rules keep
// their own markers.
const (
	TextPlaceholder  = sessionreview.RedactedMark
	ImagePlaceholder = "[image redacted]"
)

// ImageID names an image by the digest of its encoded data.
type ImageID [32]byte

// String returns the ID as 64 lowercase hex characters.
func (id ImageID) String() string { return hex.EncodeToString(id[:]) }

// ParseImageID reads what String wrote.
func ParseImageID(text string) (ImageID, error) {
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != len(ImageID{}) || strings.ToLower(text) != text {
		return ImageID{}, errors.New("an image is named by 64 lowercase hex characters")
	}
	return ImageID(raw), nil
}

// Set is what a person's choices come to for one session. The zero Set changes
// nothing.
type Set struct {
	// Redact holds texts that are redacted wherever they are in the session.
	Redact []string
	// LeaveIn holds what a rule matches and what is published as it is. Redact
	// wins over it, and so do the patterns the person wrote in the settings.
	LeaveIn []LeftIn
	// Images holds the images to redact, and AllImages redacts every image, one
	// that comes later included.
	Images    []ImageID
	AllImages bool
	// KeepImages holds the images AllImages does not cover.
	KeepImages []ImageID
	// Turns holds the positions of the entries that are redacted whole, and
	// KeepTurns those an agent suggested to redact and the person leaves in.
	Turns, KeepTurns []int
	// Include and LeaveOut name the kinds of files a harness put into the
	// session, such as its instruction files, that the person decided about.
	Include, LeaveOut []string
}

// LeftIn is a text the person left in, and the rule that found it. Another rule
// that finds the same text later is another question.
type LeftIn struct {
	Text string
	// Rule is "" for a text that is left in for every rule of Peasant's own.
	Rule string
}

// Leaves reports whether the person left in what rule finds as text.
func (s Set) Leaves(text, rule string) bool {
	forms := WrittenForms(text)
	return slices.ContainsFunc(s.LeaveIn, func(left LeftIn) bool {
		return (left.Rule == rule || left.Rule == "") && slices.Contains(forms, left.Text)
	})
}

// OwnPattern reports whether a rule is one the person wrote in the settings.
func OwnPattern(rule string) bool { return !shippedRules()[rule] }

var shippedRules = sync.OnceValue(func() map[string]bool {
	ids := make(map[string]bool, len(redact.Rules))
	for _, rule := range redact.Rules {
		ids[rule.ID] = true
	}
	return ids
})

// Empty reports whether the set changes nothing.
func (s Set) Empty() bool {
	return len(s.Redact)+len(s.LeaveIn)+len(s.Images)+len(s.KeepImages)+len(s.Turns)+len(s.KeepTurns)+len(s.Include)+len(s.LeaveOut) == 0 && !s.AllImages
}

// Digest names the set: none, or 64 lowercase hex characters. It does not
// depend on the order the choices were made in.
func (s Set) Digest(none string) string {
	if s.Empty() {
		return none
	}
	var values []string
	add := func(name string, items []string) {
		items = slices.Compact(slices.Sorted(slices.Values(items)))
		values = append(values, name, fmt.Sprint(len(items)))
		values = append(values, items...)
	}
	add("redact", s.Redact)
	left := make([]string, len(s.LeaveIn))
	for i, one := range s.LeaveIn {
		left[i] = fmt.Sprintf("%d:%s%s", len(one.Rule), one.Rule, one.Text)
	}
	add("leave-in", left)
	names := func(images []ImageID) []string {
		out := make([]string, len(images))
		for i, image := range images {
			out[i] = image.String()
		}
		return out
	}
	add("images", names(s.Images))
	add("keep-images", names(s.KeepImages))
	add("all-images", []string{fmt.Sprint(s.AllImages)})
	positions := func(turns []int) []string {
		out := make([]string, len(turns))
		for i, turn := range turns {
			out[i] = fmt.Sprint(turn)
		}
		return out
	}
	add("turns", positions(s.Turns))
	add("keep-turns", positions(s.KeepTurns))
	add("include", s.Include)
	add("leave-out", s.LeaveOut)
	return findings.DigestOf("peasant/redaction-choices/v1", values...).String()
}

// Rules is the redactor of a publish. It is ingest.TextRedactor.
type Rules interface {
	RedactMetadata(*schema.UnifiedMetadata) *schema.UnifiedMetadata
	RedactJSON(any) any
	Level() string
	RuleSetVersion() string
}

// Engine is what the choices need of a redactor beside redacting documents.
type Engine interface {
	Detect(string) []redact.Match
	Redact(string, []redact.Match) string
}

// engineOf finds the engine in a redactor, or in the one it wraps.
func engineOf(rules Rules) (Engine, bool) {
	for rules != nil {
		if engine, ok := rules.(Engine); ok {
			return engine, true
		}
		wrapper, ok := rules.(interface{ Rules() Rules })
		if !ok {
			return nil, false
		}
		rules = wrapper.Rules()
	}
	return nil, false
}

// Redactor is the redactor of a publish with a person's choices applied. The
// rules run as before; the choices take a match away, or add one.
type Redactor struct {
	Rules
	engine Engine
	set    Set
	forms  []string
	keep   map[string][]LeftIn
	images map[ImageID]bool
	kept   map[ImageID]bool
}

// ErrNotApplied says that a published part still holds something the person
// redacted. It never names it.
var ErrNotApplied = errors.New("what is to be published still holds something you redacted")

// NewRedactor puts set on top of base, which is, or wraps, the redaction engine.
func NewRedactor(base Rules, set Set) (*Redactor, error) {
	engine, ok := engineOf(base)
	if !ok {
		return nil, errors.New("apply the redaction choices of a session: the redactor gives no access to its rules; nothing was redacted")
	}
	r := &Redactor{Rules: base, engine: engine, set: set, keep: map[string][]LeftIn{}, images: map[ImageID]bool{}, kept: map[ImageID]bool{}}
	for _, text := range set.Redact {
		if strings.TrimSpace(text) == "" {
			return nil, errors.New("apply the redaction choices of a session: a text to redact is blank; nothing was redacted")
		}
		r.forms = append(r.forms, WrittenForms(text)...)
	}
	slices.SortFunc(r.forms, func(a, b string) int { return len(b) - len(a) })
	r.forms = slices.Compact(r.forms)
	for _, left := range set.LeaveIn {
		r.keep[left.Text] = append(r.keep[left.Text], left)
	}
	for _, image := range set.Images {
		r.images[image] = true
	}
	for _, image := range set.KeepImages {
		r.kept[image] = true
	}
	return r, nil
}

// WrittenForms returns text and how it is written inside a JSON string, and
// inside a JSON document that is itself a string. A tool's input and output are
// often such documents.
func WrittenForms(text string) []string {
	forms := []string{text}
	for range 2 {
		last := forms[len(forms)-1]
		for _, escapeHTML := range []bool{false, true} {
			forms = append(forms, jsonForm(last, escapeHTML))
		}
	}
	slices.Sort(forms)
	return slices.Compact(forms)
}

// Holds reports whether text holds part, as it is or as it is written inside a
// JSON string.
func Holds(text, part string) bool {
	return part != "" && slices.ContainsFunc(WrittenForms(part), func(form string) bool { return strings.Contains(text, form) })
}

func jsonForm(text string, escapeHTML bool) string {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(escapeHTML)
	if encoder.Encode(text) != nil {
		return text
	}
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(out.String(), `"`), "\n"), `"`)
}

// RedactJSON implements ingest.TextRedactor. A string the choices touch is
// redacted by itself; the rules read every other one in its document.
func (r *Redactor) RedactJSON(value any) any {
	var own []func(any) any
	stripped := r.takeOut(value, "", nil, &own)
	redacted := r.Rules.RedactJSON(stripped)
	for _, put := range own {
		redacted = put(redacted)
	}
	return redacted
}

// RedactMetadata implements ingest.TextRedactor. The paths the rules redact in
// the session's details stay redacted: a choice to leave a text in is about the
// transcript.
func (r *Redactor) RedactMetadata(meta *schema.UnifiedMetadata) *schema.UnifiedMetadata {
	redacted := r.Rules.RedactMetadata(meta)
	if redacted == nil || len(r.forms) == 0 {
		return redacted
	}
	for _, text := range []*string{
		&redacted.CWD, &redacted.Source.FilePath, &redacted.Project.FilePath, &redacted.Project.Name,
	} {
		*text = r.replaceForms(*text)
	}
	redacted.HostSlug = schema.HostSlug(r.replaceForms(string(redacted.HostSlug)))
	for _, text := range []**string{&redacted.Git.Remote, &redacted.Git.Branch, &redacted.Git.Worktree, &redacted.Git.Tracking} {
		if *text != nil {
			replaced := r.replaceForms(**text)
			*text = &replaced
		}
	}
	redacted.Diagnostics.Warnings = slices.Clone(redacted.Diagnostics.Warnings)
	for i := range redacted.Diagnostics.Warnings {
		warning := &redacted.Diagnostics.Warnings[i]
		warning.Location, warning.Message = r.replaceForms(warning.Location), r.replaceForms(warning.Message)
	}
	return redacted
}

// takeOut returns value with every string the choices touch left empty, and
// adds to own what puts each one back, redacted.
func (r *Redactor) takeOut(value any, key string, object map[string]any, own *[]func(any) any) any {
	switch v := value.(type) {
	case string:
		if !r.touches(key, v) {
			return v
		}
		text := r.text(object, key, v)
		*own = append(*own, func(any) any { return text })
		return ""
	case []any:
		out := make([]any, len(v))
		for i, element := range v {
			from := len(*own)
			out[i] = r.takeOut(element, "", nil, own)
			for n := from; n < len(*own); n++ {
				put := (*own)[n]
				(*own)[n] = func(parent any) any {
					list := parent.([]any)
					list[i] = put(list[i])
					return list
				}
			}
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, element := range v {
			from := len(*own)
			out[name] = r.takeOut(element, name, v, own)
			for n := from; n < len(*own); n++ {
				put := (*own)[n]
				(*own)[n] = func(parent any) any {
					members := parent.(map[string]any)
					members[name] = put(members[name])
					return members
				}
			}
		}
		return out
	default:
		return value
	}
}

// touches reports whether the choices can change a string.
func (r *Redactor) touches(key, text string) bool {
	if structural(key, text) {
		return false
	}
	for _, form := range r.forms {
		if strings.Contains(text, form) {
			return true
		}
	}
	for kept := range r.keep {
		if strings.Contains(text, kept) {
			return true
		}
	}
	if r.set.AllImages || len(r.images) > 0 {
		_, images := sessionreview.TakeImages(text)
		return slices.ContainsFunc(images, func(image sessionreview.EncodedImage) bool { return r.redactsImage(image) })
	}
	return false
}

// TakeImages returns text without the data of the images the person redacted.
func (r *Redactor) TakeImages(text string) string {
	if !r.set.AllImages && len(r.images) == 0 {
		return text
	}
	return sessionreview.ReplaceImages(text, func(image sessionreview.EncodedImage) (string, bool) {
		return ImagePlaceholder, r.redactsImage(image)
	})
}

func (r *Redactor) redactsImage(image sessionreview.EncodedImage) bool {
	id := ImageID(image.Digest)
	return r.images[id] || r.set.AllImages && !r.kept[id]
}

// Text redacts one text as a publish does.
func (r *Redactor) Text(text string) string { return r.text(nil, "", text) }

// text redacts one string with the choices applied. object holds the string
// under key, when it is a member of one.
func (r *Redactor) text(object map[string]any, key, text string) string {
	text = sessionreview.ReplaceImages(text, func(image sessionreview.EncodedImage) (string, bool) {
		return ImagePlaceholder, r.redactsImage(image)
	})
	matches := r.engine.Detect(text)
	if object != nil && len(r.keep[text]) == 0 {
		// Some rules read a value together with the name it is under. Such a
		// value is redacted as a whole, and no choice is taken inside it.
		beside := make(map[string]any, len(object))
		for name, value := range object {
			if _, isText := value.(string); isText {
				value = ""
			}
			beside[name] = value
		}
		beside[key] = text
		if whole, ok := r.Rules.RedactJSON(beside).(map[string]any); ok {
			if withName, ok := whole[key].(string); ok && withName != r.engine.Redact(text, matches) {
				return r.replaceForms(withName)
			}
		}
	}
	return r.apply(text, matches)
}

type span struct{ start, end int }

func (s span) touches(o span) bool { return s.start < o.end && o.start < s.end }
func (s span) holds(o span) bool   { return s.start <= o.start && o.end <= s.end }

// apply redacts text with the matches of the rules, without those the person
// left in, and with the texts the person redacted.
func (r *Redactor) apply(text string, matches []redact.Match) string {
	var left []span
	leaves := func(match redact.Match) bool {
		return slices.ContainsFunc(r.keep[text[match.Offset:match.Offset+match.Length]], func(one LeftIn) bool {
			return one.Rule == match.Rule || one.Rule == "" && !OwnPattern(match.Rule)
		})
	}
	for _, match := range matches {
		if leaves(match) {
			left = append(left, span{match.Offset, match.Offset + match.Length})
		}
	}
	var applied []redact.Match
	end := 0
	for _, match := range matches {
		at := span{match.Offset, match.Offset + match.Length}
		// What Peasant's own rules find inside a text that was left in stays too.
		// A pattern of the person is applied, unless it is what they left in.
		inside := !OwnPattern(match.Rule) && slices.ContainsFunc(left, func(l span) bool { return l.holds(at) })
		if at.start < end || inside || leaves(match) {
			continue
		}
		end = at.end
		applied = append(applied, match)
	}
	own := r.formSpans(text)
	// A text the person redacted and a match that overlap become one, so no part
	// of either is left. A match that holds the text keeps its own marker.
	for i := 0; i < len(own); i++ {
		for n := 0; n < len(applied); n++ {
			at := span{applied[n].Offset, applied[n].Offset + applied[n].Length}
			if !own[i].touches(at) {
				continue
			}
			if at.holds(own[i]) {
				own = slices.Delete(own, i, i+1)
				i--
				break
			}
			own[i] = span{min(own[i].start, at.start), max(own[i].end, at.end)}
			applied = slices.Delete(applied, n, n+1)
			n = -1
		}
	}
	own = joined(own)
	var out strings.Builder
	cursor := 0
	between := func(to int) {
		var inside []redact.Match
		for _, match := range applied {
			if match.Offset >= cursor && match.Offset+match.Length <= to {
				match.Offset -= cursor
				inside = append(inside, match)
			}
		}
		out.WriteString(r.engine.Redact(text[cursor:to], inside))
	}
	for _, at := range own {
		between(at.start)
		out.WriteString(TextPlaceholder)
		cursor = at.end
	}
	between(len(text))
	return out.String()
}

// formSpans returns where text holds something the person redacted.
func (r *Redactor) formSpans(text string) []span {
	var found []span
	for _, form := range r.forms {
		for from := 0; ; {
			at := strings.Index(text[from:], form)
			if at < 0 {
				break
			}
			start := from + at
			found = append(found, span{start, start + len(form)})
			from = start + 1
		}
	}
	return joined(found)
}

// joined sorts spans and makes one of each group that overlaps.
func joined(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var out []span
	for _, s := range spans {
		if last := len(out) - 1; last >= 0 && s.start < out[last].end {
			out[last].end = max(out[last].end, s.end)
			continue
		}
		out = append(out, s)
	}
	return out
}

// Mask returns text without the texts a person redacted. It runs no rule.
func Mask(text string, redacted []string) string {
	return MaskWith(text, redacted, TextPlaceholder)
}

// MaskWith is Mask with another mark.
func MaskWith(text string, redacted []string, mark string) string {
	r := &Redactor{}
	for _, chosen := range redacted {
		r.forms = append(r.forms, WrittenForms(chosen)...)
	}
	return r.replaceFormsWith(text, mark)
}

func (r *Redactor) replaceForms(text string) string {
	return r.replaceFormsWith(text, TextPlaceholder)
}

func (r *Redactor) replaceFormsWith(text, mark string) string {
	var out strings.Builder
	cursor := 0
	for _, at := range r.formSpans(text) {
		out.WriteString(text[cursor:at.start] + mark)
		cursor = at.end
	}
	return out.String() + text[cursor:]
}

// Verify refuses a published document that still holds a text or an image the
// person redacted.
func (r *Redactor) Verify(document []byte) error {
	var value any
	if err := json.Unmarshal(document, &value); err != nil {
		return fmt.Errorf("check the redaction choices of a session: %w", err)
	}
	return r.verify("", value)
}

func (r *Redactor) verify(key string, value any) error {
	switch v := value.(type) {
	case string:
		if structural(key, v) {
			return nil
		}
		if len(r.formSpans(v)) > 0 {
			return ErrNotApplied
		}
		if r.set.AllImages || len(r.images) > 0 {
			_, images := sessionreview.TakeImages(v)
			if slices.ContainsFunc(images, r.redactsImage) {
				return ErrNotApplied
			}
		}
	case []any:
		for _, element := range v {
			if err := r.verify("", element); err != nil {
				return err
			}
		}
	case map[string]any:
		for name, element := range v {
			if err := r.verify(name, element); err != nil {
				return err
			}
		}
	}
	return nil
}

// structuralKeys is the closed list of members whose value is a word of the
// contract and not something a person or a tool wrote. A text such as "user"
// may be redacted in the transcript and must not break the document.
var structuralKeys = map[string]bool{
	"actor": true, "category": true, "completeness": true, "delivery": true, "entryType": true, "errorType": true,
	"evidence": true, "format": true, "group": true, "harness": true, "inputModality": true, "kind": true,
	"license": true, "modelHarness": true, "origin": true, "ownership": true, "partType": true, "provider": true,
	"purpose": true, "reason": true, "role": true, "schemaVersion": true, "sessionOrigin": true, "status": true,
	"stopReason": true, "toolKind": true, "type": true, "version": true, "visibility": true,
}

// structural reports whether a string belongs to the document and not to the
// session: a word of the contract, an identifier or a time.
func structural(key, text string) bool {
	if structuralKeys[key] || sessionreview.IsIdentifier(key, text) {
		return true
	}
	_, err := time.Parse(time.RFC3339Nano, text)
	return err == nil
}
