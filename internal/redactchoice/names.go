package redactchoice

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/schema"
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

// Mark names one way a text reads.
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

// Forgotten stands for a redaction of which nothing is known any more but that
// there was one. No text matches it.
func Forgotten(name findings.Digest) Text { return Text{Name: name, Forms: []Mark{{}}} }

// IsForgotten reports whether the text is one that Forgotten made.
func (t Text) IsForgotten() bool { return len(t.Forms) == 1 && t.Forms[0].Length == 0 }

// guessable is the length in bytes below which every text of that length, or
// every likely one, can be tried against a digest in a short time.
const guessable = 20

// IsGuessable reports whether someone who has the names and their key could find
// the text by trying. A longer text can still be confirmed by someone who
// already suspects exactly that text.
func (t Text) IsGuessable() bool {
	return slices.ContainsFunc(t.Forms, func(mark Mark) bool { return mark.Length < guessable })
}

// shortWhole is the length up to which a Whole text only counts on its own.
const shortWhole = 3

// Text names a text.
func (k Key) Text(text string, whole bool) Text {
	named := Text{Name: k.Name(text), Whole: whole}
	for _, form := range Forms(text) {
		named.Forms = append(named.Forms, k.mark(form))
	}
	return named
}

// Name names a text, however it is written.
func (k Key) Name(text string) findings.Digest { return k.digest("name", Plain(text)) }

// counts reports whether a place where the text was found is one.
func (t Text) counts(text string, at span) bool {
	return !t.Whole || at.end-at.start > shortWhole || at.start == 0 && at.end == len(text)
}

// inMark reports whether a place is in a mark that stands for something
// redacted, which is not a text of the session.
func inMark(text string, at span) bool {
	for _, mark := range []string{TextPlaceholder, ImagePlaceholder} {
		from := max(0, at.end-len(mark))
		if from <= at.start && strings.Contains(text[from:min(len(text), at.start+len(mark))], mark) {
			return true
		}
	}
	return false
}

// finder looks for texts of which it only has the names.
type finder struct {
	key   Key
	texts []Text
	// starts holds the marks by the length and the value of their start.
	starts map[int]map[uint32][]found
	// secrets is set for texts that are redacted without asking. A short one only
	// counts where it stands alone.
	secrets bool
}

// found is a mark, or a place, of the text at an index of finder.texts.
type found struct {
	text int
	mark Mark
	at   span
	// said is what was found, as it reads.
	said string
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
	if f == nil || len(f.starts) == 0 {
		return nil
	}
	views := viewsOf(text)
	for _, view := range views {
		places = f.findIn(text, view, places)
	}
	for i := range places {
		places[i].at = widened(views, places[i].at)
	}
	return places
}

func (f *finder) findIn(recorded string, view view, places []found) []found {
	text := view.text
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
				end := start + candidate.mark.Length
				if end > len(text) || f.key.digest(text[start:end]) != candidate.mark.Digest {
					continue
				}
				if f.secrets && f.texts[candidate.text].IsShort() && !standsAlone(text, start, end) {
					continue
				}
				if at := view.at(start, end); f.texts[candidate.text].counts(recorded, at) && !inMark(recorded, at) {
					places = append(places, found{text: candidate.text, mark: candidate.mark, at: at, said: text[start:end]})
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

// IsGuessable reports whether so little is around the place that someone who has
// the anchor and the key could find it by trying.
func (a Anchor) IsGuessable() bool { return a[0]&1 == 1 }

// Contents names everything the messages of a session say, so a later reading can
// tell whether anything else is in them.
func (k Key) Contents(entries []schema.SessionEntry) Anchor {
	parts := []string{"contents"}
	for _, entry := range entries {
		parts = append(parts, TextsOf(entry)...)
		if entry.Extra != nil {
			parts = append(parts, *entry.Extra)
		}
	}
	digest := k.digest(parts...)
	return Anchor(digest[:8])
}

// aroundAnchor is how much on each side of a text belongs to its place.
const aroundAnchor = 32

// Anchors returns the places of each text in the strings of a session.
func (k Key) Anchors(texts []Text, session []string) [][]Anchor {
	anchors := make([][]Anchor, len(texts))
	finder := newFinder(k, texts)
	previous := ""
	for _, text := range session {
		for _, place := range finder.find(text) {
			anchors[place.text] = append(anchors[place.text], k.anchor(previous, text, place.at))
		}
		previous = text[max(0, len(text)-aroundAnchor):]
	}
	return anchors
}

// anchor names a place in a text. previous is the end of the text before.
func (k Key) anchor(previous, text string, at span) Anchor {
	before := previous + "\x00" + text[max(0, at.start-aroundAnchor):at.start]
	after := text[at.end:min(len(text), at.end+aroundAnchor)]
	before = before[max(0, len(before)-aroundAnchor):]
	digest := k.digest("place", before, after)
	anchor := Anchor(digest[:8])
	if anchor[0] &^= 1; len(before)+len(after) < guessable {
		anchor[0] |= 1
	}
	return anchor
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
// reads there, or "".
func (k Key) First(text Text, session []string) string {
	finder := newFinder(k, []Text{text})
	for _, one := range session {
		if places := finder.find(one); len(places) > 0 {
			return places[0].said
		}
	}
	return ""
}
