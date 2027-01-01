// Package redactchoice applies what a person chose to redact, or to leave in,
// on top of the redaction rules.
package redactchoice

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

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
	// Key made the names in the set.
	Key Key
	// Redact holds texts that are redacted wherever they are. It wins over
	// everything else.
	Redact []Text
	// Secrets holds what Peasant's own rules recognised as a password or a key
	// somewhere in the transcript, apart from what the person left in. It is
	// redacted like the texts in Redact.
	Secrets []Text
	// LeftSecrets holds the other ones, which the person left in somewhere in the
	// transcript. It is for the review only, and changes nothing.
	LeftSecrets []Text
	// LeaveIn holds what a rule matches and what is published as it is. The
	// patterns the person wrote in the settings win over it.
	LeaveIn []LeftIn
	// Places holds the single places where a text of Redact or Secrets is left in.
	// They count after In has found them.
	Places []LeftPlaces
	// kept holds the strings of the session with a text of Places in them, and
	// which places of it stay.
	kept map[string][]keptPlace
	// Images holds the images to redact, and AllImages redacts every image, one
	// that comes later included.
	Images    []ImageID
	AllImages bool
	// KeepImages holds the images AllImages does not cover.
	KeepImages []ImageID
	// Include and LeaveOut name the kinds of files a harness put into the
	// session, such as its instruction files, that the person decided about.
	Include, LeaveOut []string
}

// LeftIn is a text the person left in, and the rule that found it. Another rule
// that finds the same text later is another question.
type LeftIn struct {
	Text
	// Rule is "" for a text that is left in for every rule of Peasant's own.
	Rule string
}

// NoRule stands for the rule of a text that a person left in and that no rule
// found, such as a suggestion they turned down. It lets nothing through that a
// rule redacts.
const NoRule = "none"

// Redacts reports whether the person redacted this very text.
func (s Set) Redacts(text string, whole bool) bool {
	name := s.Key.Name(text)
	return slices.ContainsFunc(s.Redact, func(redacted Text) bool { return redacted.Whole == whole && redacted.Name == name })
}

// Hidden returns every text that the set redacts.
func (s Set) Hidden() []Text { return slices.Concat(s.Redact, s.Secrets) }

// Leaves reports whether the person left in this very text, which rule found.
func (s Set) Leaves(text, rule string, whole bool) bool {
	name := s.Key.Name(text)
	return slices.ContainsFunc(s.LeaveIn, func(left LeftIn) bool {
		return left.Whole == whole && left.Name == name && (left.Rule == rule || left.Rule == "")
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
	return len(s.Redact)+len(s.Secrets)+len(s.LeaveIn)+len(s.Images)+len(s.KeepImages)+len(s.Include)+len(s.LeaveOut) == 0 && !s.AllImages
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
	redacted := make([]string, len(s.Redact))
	for i, one := range s.Redact {
		redacted[i] = fmt.Sprint(one.Whole, one.Name)
	}
	add("redact", redacted)
	if len(s.Secrets) > 0 {
		secrets := make([]string, len(s.Secrets))
		for i, one := range s.Secrets {
			secrets[i] = one.Name.String()
		}
		add("secrets", secrets)
	}
	left := make([]string, len(s.LeaveIn))
	for i, one := range s.LeaveIn {
		left[i] = fmt.Sprint(one.Whole, one.Name, one.Rule)
	}
	add("leave-in", left)
	if len(s.Places) > 0 {
		places := make([]string, len(s.Places))
		for i, one := range s.Places {
			at := slices.Clone(one.At)
			slices.SortFunc(at, func(a, b Anchor) int { return bytes.Compare(a[:], b[:]) })
			places[i] = fmt.Sprint(one.Name, at)
		}
		add("places", places)
	}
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
	add("include", s.Include)
	add("leave-out", s.LeaveOut)
	return findings.DigestOf("peasant/redaction-choices/v2", values...).String()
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
	// redacted and left look for the texts of the set. left holds only those
	// that no rule of the engine finds, because the engine names the others.
	redacted, left *finder
	// secrets finds what is redacted without a question.
	secrets *finder
	leaves  map[findings.Digest][]string
	images  map[ImageID]bool
	kept    map[ImageID]bool
	// prepared holds the strings with a single place that the person left in, and
	// results what is sent of them.
	prepared map[string]prepared
	results  map[string]bool
}

// ErrNotApplied says that a published part still holds something the person
// redacted. It never names it.
var ErrNotApplied = errors.New("what is to be published still holds something you redacted")

// finders returns what finds the texts to redact, the secrets, and the passages
// that the person left in and that no single rule names.
func (s Set) finders() (redacted, secrets, left *finder) {
	var passages []Text
	for _, one := range s.LeaveIn {
		if !one.Whole && one.Rule != NoRule && one.Rule != InsideWord && OwnPattern(one.Rule) {
			passages = append(passages, one.Text)
		}
	}
	secrets = newFinder(s.Key, s.Secrets)
	secrets.secrets = true
	return newFinder(s.Key, s.Redact), secrets, newFinder(s.Key, passages)
}

// NewRedactor puts set on top of base, which is, or wraps, the redaction engine.
func NewRedactor(base Rules, set Set) (*Redactor, error) {
	engine, ok := engineOf(base)
	if !ok {
		return nil, errors.New("apply the redaction choices of a session: the redactor gives no access to its rules; nothing was redacted")
	}
	r := &Redactor{Rules: base, engine: engine, set: set, leaves: map[findings.Digest][]string{}, images: map[ImageID]bool{}, kept: map[ImageID]bool{}}
	r.redacted, r.secrets, r.left = set.finders()
	for _, one := range set.LeaveIn {
		if !one.Whole { // what the rules take out of a message is another question
			r.leaves[one.Name] = append(r.leaves[one.Name], one.Rule)
		}
	}
	for _, image := range set.Images {
		r.images[image] = true
	}
	for _, image := range set.KeepImages {
		r.kept[image] = true
	}
	r.prepare()
	return r, nil
}

// RedactJSON implements ingest.TextRedactor. A string the choices touch is
// redacted by itself; the rules read every other one in its document.
func (r *Redactor) RedactJSON(value any) any {
	var own []func(any) any
	stripped := r.takeOut(value, field{}, nil, &own)
	redacted := r.withContract(field{}, stripped, r.Rules.RedactJSON(stripped))
	redacted = r.withoutRedactedIn(field{}, redacted)
	for _, put := range own {
		redacted = put(redacted)
	}
	eachNames(field{}, redacted, r.name)
	return redacted
}

// name redacts a name in an open part.
func (r *Redactor) name(name string) string { return r.withoutRedacted(r.ApplyRules(name)) }

// eachNames puts change of every name of an open part in place of it, apart from
// the names of the contract. Two names never become one, because an object with
// the same name twice is refused.
func eachNames(at field, value any, change func(name string) string) {
	switch v := value.(type) {
	case []any:
		for i := range v {
			eachNames(at, v[i], change)
		}
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(v)) {
			inner, ok := at.member(name)
			if !ok {
				continue
			}
			eachNames(inner, v[name], change)
			if !at.open || contractNames[name] {
				continue
			}
			changed := change(name)
			if changed == name {
				continue
			}
			member := v[name]
			delete(v, name)
			for _, taken := v[changed]; taken; _, taken = v[changed] {
				changed += "_"
			}
			v[changed] = member
		}
	}
}

// withContract puts back the words of the contract that a pattern of the person
// matched. A pattern such as "user" is about what the session says. What a rule
// of Peasant's own matched stays redacted.
func (r *Redactor) withContract(at field, before, after any) any {
	switch b := before.(type) {
	case string:
		a, ok := after.(string)
		if !ok || a == b {
			return after
		}
		if _, document := at.extraDocument(b); document {
			return r.extra(b)
		}
		if !at.isText(b) && r.onlyOwnPatterns(b) {
			return b
		}
	case []any:
		if a, ok := after.([]any); ok && len(a) == len(b) {
			for i := range a {
				a[i] = r.withContract(at, b[i], a[i])
			}
		}
	case map[string]any:
		if a, ok := after.(map[string]any); ok {
			for name := range a {
				inner, hasText := at.member(name)
				if !hasText {
					inner = field{program: true}
				}
				if value, ok := b[name]; ok {
					a[name] = r.withContract(inner, value, a[name])
				}
			}
		}
	}
	return after
}

// onlyOwnPatterns reports whether no rule of Peasant's own finds anything in a
// text.
func (r *Redactor) onlyOwnPatterns(text string) bool {
	return !slices.ContainsFunc(r.engine.Detect(text), func(match redact.Match) bool { return !OwnPattern(match.Rule) })
}

// withoutRedactedIn takes out what the person redacted in the strings the rules
// have left. They saw the text as the rules leave it, so what they redacted can
// be there only now.
func (r *Redactor) withoutRedactedIn(at field, value any) any {
	if len(r.set.Hidden()) == 0 {
		return value
	}
	return eachText(at, value, func(at field, text string) string {
		if _, ok := at.extraDocument(text); ok {
			return r.extra(text)
		}
		return r.withoutRedacted(text)
	})
}

// eachText puts change of every text of the session in place of it.
func eachText(at field, value any, change func(at field, text string) string) any {
	switch v := value.(type) {
	case string:
		if at.isText(v) {
			return change(at, v)
		}
	case json.Number:
		// A number of the contract, such as the position of an entry, is no text.
		if text := change(at, v.String()); at.open && text != v.String() {
			return text
		}
	case []any:
		for i := range v {
			v[i] = eachText(at, v[i], change)
		}
	case map[string]any:
		for name := range v {
			if inner, ok := at.member(name); ok {
				v[name] = eachText(inner, v[name], change)
			}
		}
	}
	return value
}

// HasChoices reports whether the person chose anything for the session.
func (r *Redactor) HasChoices() bool {
	// Loaded files are left out before a text gets here, and a choice about them
	// must not change how the rest is written.
	texts := r.set
	texts.Include, texts.LeaveOut = nil, nil
	return !texts.Empty()
}

// Extra redacts what an entry holds in its extra member.
func (r *Redactor) Extra(text string) string { return r.extra(r.TakeImages(text)) }

// extra redacts the document an entry holds as a string: its values, and its
// names apart from those of the contract, which a reader looks for. The rules of
// Peasant's own read it as a text once more, because some match a name together
// with its value.
func (r *Redactor) extra(text string) string {
	document, ok := field{key: extraKey}.extraDocument(text)
	if !ok {
		return r.text(nil, field{key: extraKey}, text)
	}
	changed := false
	document = eachText(extraField, document, func(_ field, text string) string {
		redacted := r.withoutRedacted(r.ApplyRules(text))
		changed = changed || redacted != text
		return redacted
	})
	eachNames(extraField, document, func(name string) string {
		redacted := r.name(name)
		changed = changed || redacted != name
		return redacted
	})
	if changed {
		out, err := written(document)
		if err != nil {
			return TextPlaceholder
		}
		text = out
	}
	if out := r.ShippedRules(text); json.Valid([]byte(out)) {
		return out
	}
	return text
}

// Matches returns what the rules find in a text, whatever the person chose.
func (r *Redactor) Matches(text string) []redact.Match { return r.engine.Detect(text) }

// matches returns what the rules find in a text. A pattern of the person, such as
// one letter, can also match in a mark that stands for something redacted. That
// is no text of the session, and a mark in pieces would not be known for one.
func (r *Redactor) matches(text string) []redact.Match {
	return slices.DeleteFunc(r.engine.Detect(text), func(match redact.Match) bool {
		return OwnPattern(match.Rule) && inMark(text, spanOf(match))
	})
}

// ApplyRules redacts a text with the rules and the patterns of the person, without
// their choices. It leaves the marks in it whole.
func (r *Redactor) ApplyRules(text string) string { return r.engine.Redact(text, r.matches(text)) }

// ShippedRules redacts a text with the rules of Peasant's own alone.
func (r *Redactor) ShippedRules(text string) string {
	return r.engine.Redact(text, slices.DeleteFunc(r.engine.Detect(text), func(match redact.Match) bool { return OwnPattern(match.Rule) }))
}

// RedactMetadata implements ingest.TextRedactor. The paths the rules redact in
// the session's details stay redacted: a choice to leave a text in is about the
// transcript.
func (r *Redactor) RedactMetadata(meta *schema.UnifiedMetadata) *schema.UnifiedMetadata {
	redacted := r.Rules.RedactMetadata(meta)
	if redacted == nil {
		return nil
	}
	if r.onlyOwnPatterns(string(meta.HostSlug)) {
		redacted.HostSlug = meta.HostSlug
	}
	if len(r.set.Hidden()) == 0 {
		return redacted
	}
	for _, text := range []*string{
		&redacted.CWD, &redacted.Source.FilePath, &redacted.Project.FilePath, &redacted.Project.Name,
	} {
		*text = r.withoutRedacted(*text)
	}
	for _, text := range []**string{&redacted.Git.Remote, &redacted.Git.Branch, &redacted.Git.Worktree, &redacted.Git.Tracking} {
		if *text != nil {
			replaced := r.withoutRedacted(**text)
			*text = &replaced
		}
	}
	redacted.Diagnostics.Warnings = slices.Clone(redacted.Diagnostics.Warnings)
	for i := range redacted.Diagnostics.Warnings {
		warning := &redacted.Diagnostics.Warnings[i]
		warning.Location, warning.Message = r.withoutRedacted(warning.Location), r.withoutRedacted(warning.Message)
	}
	return redacted
}

// takeOut returns value with every string the choices touch left empty, and
// adds to own what puts each one back, redacted.
func (r *Redactor) takeOut(value any, at field, object map[string]any, own *[]func(any) any) any {
	switch v := value.(type) {
	case string:
		if !r.touches(at, v) {
			return v
		}
		text := ""
		if _, ok := at.extraDocument(v); ok {
			text = r.Extra(v)
		} else {
			text = r.text(object, at, v)
		}
		*own = append(*own, func(any) any { return text })
		return ""
	case []any:
		out := make([]any, len(v))
		for i, element := range v {
			from := len(*own)
			out[i] = r.takeOut(element, at, nil, own)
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
			inner, ok := at.member(name)
			if !ok {
				out[name] = element
				continue
			}
			from := len(*own)
			out[name] = r.takeOut(element, inner, v, own)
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
func (r *Redactor) touches(at field, text string) bool {
	if !at.isText(text) {
		return false
	}
	if r.Finds(text) {
		return true
	}
	if len(r.leaves) > 0 && (slices.ContainsFunc(r.engine.Detect(text), func(match redact.Match) bool { return r.leavesMatch(text, match) })) {
		return true
	}
	if strings.Contains(text, TextPlaceholder) || strings.Contains(text, ImagePlaceholder) {
		if len(r.matches(text)) != len(r.engine.Detect(text)) {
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
func (r *Redactor) Text(text string) string { return r.text(nil, field{}, text) }

// Reading is a text with what readers do not see of it.
type Reading struct {
	text, result string
	hidden       []span
	// kept are the single places that the person left in, in text and in result.
	kept, keptResult []span
	// leftIn are the matches of the rules that the person left in.
	leftIn []string
	// passages are what they left in that no single rule names.
	passages []string
}

// Finds reports whether a text holds something the person redacted, or something
// they left in that no rule of the engine names.
func (r *Redactor) Finds(text string) bool {
	return len(r.redacted.find(text)) > 0 || len(r.left.find(text)) > 0 || len(r.secrets.find(text)) > 0
}

// Read reads a text as a publish does.
func (r *Redactor) Read(text string) Reading {
	text = r.TakeImages(text)
	matches := r.matches(text)
	hidden, _ := r.hidden(text, matches)
	reading := Reading{text: text, result: r.apply(text, matches), hidden: hidden}
	if one, ok := r.prepared[text]; ok {
		reading.result, reading.hidden, reading.kept, reading.keptResult = one.result, one.hidden, one.kept, one.keptResult
	}
	// A publish redacts a text more than once, and what is left can match again.
	for range 3 {
		again := r.Text(reading.result)
		if again == reading.result {
			break
		}
		reading.result = again
	}
	for _, passage := range r.left.find(text) {
		reading.passages = append(reading.passages, text[passage.at.start:passage.at.end])
	}
	for _, match := range matches {
		if r.leavesMatch(text, match) {
			reading.leftIn = append(reading.leftIn, text[match.Offset:match.Offset+match.Length])
		}
	}
	return reading
}

// Result returns the text as it is sent.
func (r Reading) Result() string { return r.result }

// InsideLeftIn reports whether a value is, or is inside, something that a rule
// would redact in the text and that the person left in.
func (r Reading) InsideLeftIn(value string) bool {
	return slices.ContainsFunc(r.leftIn, func(left string) bool { return Holds(left, value) })
}

// InsidePassage reports whether a value is inside a passage that the person left
// in.
func (r Reading) InsidePassage(value string) bool {
	return slices.ContainsFunc(r.passages, func(passage string) bool { return Holds(passage, value) })
}

// Sight is what readers see of a value in a text.
type Sight int

const (
	// NotThere is a value that is not in the text.
	NotThere Sight = iota
	// Hidden is one of which readers see nothing.
	Hidden
	// InPart is one of which something is redacted.
	InPart
	// Seen is one that they see whole.
	Seen
)

// Of returns what readers see of a value at the place where they see most of
// it. A single place that the person left in is no part of the answer.
func (r Reading) Of(value string) (sight Sight) {
	for _, place := range where(r.text, value) {
		if slices.ContainsFunc(r.kept, func(kept span) bool { return kept.holds(place) }) {
			continue
		}
		here := Seen
		for _, hidden := range r.hidden {
			if hidden.holds(place) {
				here = Hidden
				break
			} else if hidden.touches(place) {
				here = InPart
			}
		}
		sight = max(sight, here)
	}
	if slices.ContainsFunc(where(r.result, value), func(place span) bool {
		return !slices.ContainsFunc(r.keptResult, func(kept span) bool { return kept.holds(place) })
	}) {
		return Seen
	}
	return min(sight, InPart)
}

// InsidePlace reports whether a value is, or is inside, a single place that the
// person left in.
func (r Reading) InsidePlace(value string) bool {
	return len(r.kept) > 0 && slices.ContainsFunc(where(r.text, value), func(place span) bool {
		return slices.ContainsFunc(r.kept, func(kept span) bool { return kept.holds(place) })
	})
}

// text redacts one string with the choices applied. object holds the string at
// at, when it is a member of one.
func (r *Redactor) text(object map[string]any, at field, text string) string {
	key := at.key
	text = r.TakeImages(text)
	if at.isMessage() {
		if r.results[text] {
			return text
		}
		if one, ok := r.prepared[text]; ok {
			r.Rules.RedactJSON(one.counted)
			return one.result
		}
	}
	matches := r.matches(text)
	if object != nil && !r.leavesText(text) {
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
			if withName, ok := whole[key].(string); ok && withName != r.engine.Redact(text, r.engine.Detect(text)) {
				return r.withoutRedacted(withName)
			}
		}
	}
	return r.apply(text, matches)
}

func (r *Redactor) leavesText(text string) bool {
	return len(r.leaves) > 0 && len(r.leaves[r.set.Key.Name(text)]) > 0
}

// Matched returns the value in what a rule matched. The rules read a text as it
// is recorded, so in a JSON document a match can end with the backslashes of the
// quote after the value.
func Matched(match string) string {
	if value := strings.TrimRight(match, `\`); value != "" {
		return value
	}
	return match
}

// leavesMatch reports whether the person left in what a rule matches.
func (r *Redactor) leavesMatch(text string, match redact.Match) bool {
	if len(r.leaves) == 0 {
		return false
	}
	return slices.ContainsFunc(r.leaves[r.set.Key.Name(Matched(text[match.Offset:match.Offset+match.Length]))], func(rule string) bool {
		return rule == match.Rule || rule == "" && !OwnPattern(match.Rule)
	})
}

type span struct{ start, end int }

func (s span) touches(o span) bool { return s.start < o.end && o.start < s.end }
func (s span) holds(o span) bool   { return s.start <= o.start && o.end <= s.end }

func spanOf(match redact.Match) span { return span{match.Offset, match.Offset + match.Length} }

// hidden is the one place that decides what is redacted in a text. It returns
// the places readers do not see, in order and apart from each other, and the
// matches of the rules that are applied as they are.
//
// What the person redacted, the matches of their own patterns and the other
// matches are hidden, apart from the matches they left in and what Peasant's own
// rules find inside those. Two hidden places that overlap are one. A text that
// was left in and overlaps a hidden place is hidden too, so nobody is left with
// a part of it: redacting always wins.
func (r *Redactor) hidden(text string, matches []redact.Match) (places []span, applied []redact.Match) {
	return r.hiddenBeside(text, matches, nil)
}

// hiddenBeside is hidden with single places that the person left in.
func (r *Redactor) hiddenBeside(text string, matches []redact.Match, kept []keptPlace) (places []span, applied []redact.Match) {
	var left []span
	for _, match := range matches {
		if r.leavesMatch(text, match) {
			left = append(left, spanOf(match))
		}
	}
	for _, place := range r.left.find(text) {
		left = append(left, place.at)
	}
	if len(kept) > 0 {
		// What the person left in as a whole hides nothing, around a place neither.
		var parts []span
		matches, parts = r.withoutPlaces(text, slices.DeleteFunc(slices.Clone(matches), func(match redact.Match) bool {
			return r.leavesMatch(text, match) || !OwnPattern(match.Rule) && slices.ContainsFunc(left, func(l span) bool { return l != spanOf(match) && l.holds(spanOf(match)) })
		}), kept)
		places = append(places, parts...)
	}
	end := 0
	for _, match := range matches {
		at := spanOf(match)
		inside := !OwnPattern(match.Rule) && slices.ContainsFunc(left, func(l span) bool { return l != at && l.holds(at) })
		if at.start < end || inside || r.leavesMatch(text, match) {
			continue
		}
		end = at.end
		applied = append(applied, match)
	}
	places = append(places, r.redactedBeside(text, kept)...)
	for _, match := range applied {
		places = append(places, spanOf(match))
	}
	for places = joined(places); ; {
		before := len(left)
		left = slices.DeleteFunc(left, func(l span) bool {
			hides := slices.ContainsFunc(places, l.touches)
			if hides {
				places = append(places, l)
			}
			return hides
		})
		places = joined(places)
		if len(left) == before {
			break
		}
	}
	// A match that is a hidden place by itself keeps the marker of its rule.
	applied = slices.DeleteFunc(applied, func(match redact.Match) bool { return !slices.Contains(places, spanOf(match)) })
	return places, applied
}

// apply redacts text with the matches of the rules and the choices.
func (r *Redactor) apply(text string, matches []redact.Match) string {
	places, applied := r.hidden(text, matches)
	out, _ := r.write(text, places, applied, nil)
	// See withoutRedactedIn.
	return r.withoutRedacted(out)
}

// write puts marks in the hidden places of a text. It returns where the kept
// places, which are apart from those, are in the result.
func (r *Redactor) write(text string, places []span, applied []redact.Match, kept []span) (string, []span) {
	mark := marker(text, TextPlaceholder)
	var out strings.Builder
	moved := slices.Clone(kept)
	cursor := 0
	pass := func(end int) {
		for i, at := range kept {
			if at.start >= cursor && at.end <= end {
				moved[i] = span{at.start - cursor + out.Len(), at.end - cursor + out.Len()}
			}
		}
		out.WriteString(text[cursor:end])
	}
	for _, at := range places {
		pass(at.start)
		if n := slices.IndexFunc(applied, func(match redact.Match) bool { return spanOf(match) == at }); n >= 0 {
			match := applied[n]
			match.Offset = 0
			out.WriteString(r.engine.Redact(text[at.start:at.end], []redact.Match{match}))
		} else {
			out.WriteString(mark(at))
		}
		cursor = at.end
	}
	pass(len(text))
	return out.String(), moved
}

// replace puts mark in place of the texts the person redacted. It runs no rule.
func (r *Redactor) replace(text, mark string) string {
	places := r.redactedIn(text)
	if len(places) == 0 {
		return text
	}
	put := marker(text, mark)
	var out strings.Builder
	cursor := 0
	for _, at := range places {
		out.WriteString(text[cursor:at.start] + put(at))
		cursor = at.end
	}
	out.WriteString(text[cursor:])
	return out.String()
}

func (r *Redactor) withoutRedacted(text string) string { return r.replace(text, TextPlaceholder) }

// redactedIn returns where text holds something the person redacted.
func (r *Redactor) redactedIn(text string) []span { return r.redactedBeside(text, nil) }

// redactedBeside is redactedIn without the single places that the person left in.
func (r *Redactor) redactedBeside(text string, kept []keptPlace) []span {
	var places []span
	stays := func(finder *finder, place found) bool {
		return !finder.texts[place.text].Whole && slices.Contains(kept, keptPlace{place.at, finder.texts[place.text].Name})
	}
	for _, place := range r.redacted.find(text) {
		if !stays(r.redacted, place) {
			places = append(places, place.at)
		}
	}
	if secrets := r.secrets.find(text); len(secrets) > 0 {
		// Inside a passage that the person left in, it stands because they said so.
		left := r.left.find(text)
		for _, secret := range secrets {
			if !stays(r.secrets, secret) && !slices.ContainsFunc(left, func(passage found) bool { return passage.at.holds(secret.at) }) {
				places = append(places, secret.at)
			}
		}
	}
	if len(places) == 0 {
		return nil
	}
	// A part of a number in a JSON document cannot be replaced by a mark.
	for _, value := range bareValues(text) {
		if slices.ContainsFunc(places, value.touches) {
			places = append(places, value)
		}
	}
	return joined(places)
}

// marker returns what to write in a place of a text. A number in a JSON document
// becomes a string.
func marker(text, mark string) func(at span) string {
	bare := bareValues(text)
	return func(at span) string {
		if slices.Contains(bare, at) {
			return `"` + mark + `"`
		}
		return mark
	}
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

// MaskWith returns text with mark in place of each of the given texts, however
// they are written. It runs no rule.
func MaskWith(text string, texts []string, mark string) string {
	named := make([]Text, len(texts))
	for i, one := range texts {
		named[i] = Key{}.Text(one, false)
	}
	return (&Redactor{redacted: newFinder(Key{}, named), secrets: newFinder(Key{}, nil), left: newFinder(Key{}, nil)}).replace(text, mark)
}

// Verify refuses a published document that still holds a text or an image the
// person redacted.
func (r *Redactor) Verify(document []byte) error {
	var value any
	if err := json.Unmarshal(document, &value); err != nil {
		return fmt.Errorf("check the redaction choices of a session: %w", err)
	}
	return r.verify(field{}, value)
}

func (r *Redactor) verify(at field, value any) (err error) {
	eachNames(at, value, func(name string) string {
		if len(r.redactedIn(name)) > 0 {
			err = ErrNotApplied
		}
		return name
	})
	if err != nil {
		return err
	}
	eachText(at, value, func(at field, text string) string {
		if err != nil {
			return text
		}
		if document, ok := at.extraDocument(text); ok {
			err = r.verify(extraField, document)
			return text
		}
		if !(at.isMessage() && r.results[text]) && len(r.redactedIn(text)) > 0 {
			err = ErrNotApplied
			return text
		}
		if r.set.AllImages || len(r.images) > 0 {
			_, images := sessionreview.TakeImages(text)
			if slices.ContainsFunc(images, r.redactsImage) {
				err = ErrNotApplied
			}
		}
		return text
	})
	return err
}
