package redactchoice

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/findings"
)

// Key turns a text into names that say nothing about it to someone without the
// key. A choice is kept as names, never as its text: it can be about a possible
// password, and it outlives the session.
type Key struct{ secret [sha256.Size]byte }

// NewKey makes the key of an installation from its salt.
func NewKey(salt []byte) Key {
	var key Key
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte("peasant/redacted-texts/v1"))
	mac.Sum(key.secret[:0])
	return key
}

func (k Key) digest(parts ...string) (digest findings.Digest) {
	mac := hmac.New(sha256.New, k.secret[:])
	for _, part := range parts {
		mac.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		mac.Write([]byte(part))
	}
	mac.Sum(digest[:0])
	return digest
}

// startLength is how much of a text its first name covers. Finding a name in a
// long text reads the text once for each different length up to this one.
const startLength = 16

// Mark names one way a text is written.
type Mark struct {
	Length int
	// Start names the first bytes, which is quick to look for. Digest decides.
	Start  uint32
	Digest findings.Digest
}

func (k Key) mark(text string) Mark {
	rolling := k.rolling(min(len(text), startLength))
	for i := range rolling.length {
		rolling.push(text[i])
	}
	return Mark{Length: len(text), Start: rolling.sum(), Digest: k.digest(text)}
}

// rollingHash hashes a window of a text that moves on byte by byte.
type rollingHash struct {
	length            int
	factor, out, last uint64
}

func (k Key) rolling(length int) *rollingHash {
	r := &rollingHash{length: length, factor: binary.BigEndian.Uint64(k.secret[:8]) | 1, out: 1}
	for range length {
		r.out *= r.factor
	}
	return r
}

func (r *rollingHash) push(b byte) { r.last = r.last*r.factor + uint64(b) + 1 }
func (r *rollingHash) pull(b byte) { r.last -= r.out * (uint64(b) + 1) }
func (r *rollingHash) sum() uint32 { return uint32((r.last * 0x9E3779B97F4A7C15) >> 32) }

// Text is a text of a session, by its names only.
type Text struct {
	// Name is the same for every way the text is written.
	Name  findings.Digest
	Forms []Mark
	// Whole is the whole text of a message, or of the input or the output of a
	// tool. A very short one, such as "ok", only counts where it is all there is.
	Whole bool
}

// shortWhole is the length up to which a Whole text only counts on its own.
const shortWhole = 3

// Text names a text.
func (k Key) Text(text string, whole bool) Text {
	plain := Plain(text)
	named := Text{Name: k.Name(text), Whole: whole}
	for _, form := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(WrittenForms(plain), WrittenForms(text))))) {
		named.Forms = append(named.Forms, k.mark(form))
	}
	return named
}

// Name names a text, however it is written.
func (k Key) Name(text string) findings.Digest { return k.digest("name", Plain(text)) }

// Plain returns what a text says when it was taken out of a JSON string, or out
// of a JSON document that is itself a string.
func Plain(text string) string {
	for range 2 {
		var plain string
		if json.Unmarshal([]byte(`"`+text+`"`), &plain) != nil {
			break
		}
		text = plain
	}
	return text
}

// counts reports whether a place where the text was found is one.
func (t Text) counts(text string, at span) bool {
	return !t.Whole || at.end-at.start > shortWhole || at.start == 0 && at.end == len(text)
}

// inMark reports whether a place is in the mark that stands for something
// redacted, which is not a text of the session.
func inMark(text string, at span) bool {
	from := max(0, at.end-len(TextPlaceholder))
	return from <= at.start && strings.Contains(text[from:min(len(text), at.start+len(TextPlaceholder))], TextPlaceholder)
}

// finder looks for texts of which it only has the names.
type finder struct {
	key   Key
	texts []Text
	// starts holds the marks by the length and the value of their start.
	starts map[int]map[uint32][]found
}

// found is a mark, or a place, of the text at an index of finder.texts.
type found struct {
	text int
	mark Mark
	at   span
}

func newFinder(key Key, texts []Text) *finder {
	f := &finder{key: key, texts: texts, starts: map[int]map[uint32][]found{}}
	for i, text := range texts {
		for _, mark := range text.Forms {
			length := min(mark.Length, startLength)
			if f.starts[length] == nil {
				f.starts[length] = map[uint32][]found{}
			}
			f.starts[length][mark.Start] = append(f.starts[length][mark.Start], found{text: i, mark: mark})
		}
	}
	return f
}

// find returns every place of the texts in text, also one inside another.
func (f *finder) find(text string) (places []found) {
	if f == nil {
		return nil
	}
	for length, starts := range f.starts {
		if length == 0 || len(text) < length {
			continue
		}
		rolling := f.key.rolling(length)
		for i := range len(text) {
			rolling.push(text[i])
			start := i + 1 - length
			if start < 0 {
				continue
			}
			if start > 0 {
				rolling.pull(text[start-1])
			}
			for _, candidate := range starts[rolling.sum()] {
				at := span{start, start + candidate.mark.Length}
				if at.end <= len(text) && f.key.digest(text[at.start:at.end]) == candidate.mark.Digest && f.texts[candidate.text].counts(text, at) && !inMark(text, at) {
					places = append(places, found{text: candidate.text, mark: candidate.mark, at: at})
				}
			}
		}
	}
	return places
}

// Anchor names a place where a text was seen by what is around it, so a later
// reading of the session can tell whether that place is still there. What comes
// before the first text of a message is the message before. Without that, a
// changed message could pass for an identical one that stands elsewhere.
type Anchor [8]byte

// aroundAnchor is how much on each side of a text belongs to its place.
const aroundAnchor = 32

// Anchors returns the places of each text in the strings of a session.
func (k Key) Anchors(texts []Text, session []string) [][]Anchor {
	anchors := make([][]Anchor, len(texts))
	finder := newFinder(k, texts)
	previous := ""
	for _, text := range session {
		for _, place := range finder.find(text) {
			before := previous + "\x00" + text[max(0, place.at.start-aroundAnchor):place.at.start]
			after := text[place.at.end:min(len(text), place.at.end+aroundAnchor)]
			digest := k.digest("place", before[max(0, len(before)-aroundAnchor):], after)
			anchors[place.text] = append(anchors[place.text], Anchor(digest[:8]))
		}
		previous = text[max(0, len(text)-aroundAnchor):]
	}
	return anchors
}

// AllThere reports whether every place in seen is still in now.
func AllThere(seen, now []Anchor) bool {
	left := map[Anchor]int{}
	for _, anchor := range now {
		left[anchor]++
	}
	for _, anchor := range seen {
		if left[anchor]--; left[anchor] < 0 {
			return false
		}
	}
	return true
}

// First returns the first place of a text in the strings of a session, as it
// reads outside a JSON string, or "".
func (k Key) First(text Text, session []string) string {
	finder := newFinder(k, []Text{text})
	for _, one := range session {
		if places := finder.find(one); len(places) > 0 {
			first := one[places[0].at.start:places[0].at.end]
			if json.Valid([]byte(one)) {
				first = Plain(first)
			}
			return first
		}
	}
	return ""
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
