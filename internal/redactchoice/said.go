package redactchoice

import (
	"slices"
	"strings"

	"github.com/peasant-labs/schema"
)

// Said is one string of a session.
type Said struct {
	// Shown is the string as a review and a publish have it, and Saved as the store
	// holds it. They differ where a loaded file is left out of a message.
	Shown, Saved string
	// before is the end of the saved string before it.
	before string
}

// saidAs returns strings that are shown as the store holds them.
func saidAs(session []string) []Said {
	said := make([]Said, len(session))
	previous := ""
	for n, text := range session {
		said[n] = Said{Shown: text, Saved: text, before: previous}
		previous = text[max(0, len(text)-aroundAnchor):]
	}
	return said
}

// SaidIn returns the strings of the entries of a session. shown are the entries
// without the loaded files that are left out, and saved the same with them.
func SaidIn(shown, saved []schema.SessionEntry) (said []Said) {
	previous := ""
	for i, entry := range saved {
		texts := TextsOf(entry)
		for n, text := range TextsOf(shown[i]) {
			one := Said{Shown: text, before: previous}
			if n < len(texts) {
				one.Saved = texts[n]
				previous = one.Saved[max(0, len(one.Saved)-aroundAnchor):]
			}
			said = append(said, one)
		}
		if len(texts) > 0 {
			last := texts[len(texts)-1]
			previous = last[max(0, len(last)-aroundAnchor):]
		}
	}
	return said
}

// piece is a part that stands in the shown and in the saved string, with where it
// starts in both.
type piece struct{ shown, saved, length int }

// pieces returns what the shown string has of the saved one. The rest of it is the
// line in the place of a file.
func (s Said) pieces() []piece {
	if s.Shown == s.Saved {
		return []piece{{0, 0, len(s.Shown)}}
	}
	start, end := 0, 0
	for start < min(len(s.Shown), len(s.Saved)) && s.Shown[start] == s.Saved[start] {
		start++
	}
	for end < min(len(s.Shown), len(s.Saved))-start && s.Shown[len(s.Shown)-1-end] == s.Saved[len(s.Saved)-1-end] {
		end++
	}
	found := []piece{{0, 0, start}, {len(s.Shown) - end, len(s.Saved) - end, end}}
	// With a file on both sides, the words of the person are between two lines. A
	// paragraph that is also in a file could be either, so it is no piece.
	saved, at := s.Saved[start:len(s.Saved)-end], start
	for part := range strings.SplitSeq(s.Shown[start:len(s.Shown)-end], paragraphs) {
		if first := strings.Index(saved, part); part != "" && first >= 0 && first == strings.LastIndex(saved, part) {
			found = append(found, piece{at, start + first, len(part)})
		}
		at += len(part) + len(paragraphs)
	}
	return found
}

// paragraphs stands between the words of a person and the line for a file.
const paragraphs = "\n\n"

// inSaved returns where a place of the shown string is in the saved one.
func inSaved(pieces []piece, at span) (span, bool) {
	for _, one := range pieces {
		if one.shown <= at.start && at.end <= one.shown+one.length {
			return span{at.start - one.shown + one.saved, at.end - one.shown + one.saved}, true
		}
	}
	return span{}, false
}

// inShown returns where a place of the saved string is in the shown one.
func inShown(pieces []piece, at span) (span, bool) {
	for _, one := range pieces {
		if one.saved <= at.start && at.end <= one.saved+one.length {
			return span{at.start - one.saved + one.shown, at.end - one.saved + one.shown}, true
		}
	}
	return span{}, false
}

// WithoutFiles returns a set from In for the strings as they read without the
// loaded files. A single place in what is left of a message stays, and one in a
// file goes with it. Two messages can read the same without their files. Then a
// place stays only when the person left it in in both.
func (s Set) WithoutFiles(said []Said) Set {
	if len(s.kept) == 0 {
		return s
	}
	kept, seen := map[string][]keptPlace{}, map[string]bool{}
	for _, one := range said {
		places, holds := s.kept[one.Saved]
		var moved []keptPlace
		if len(places) > 0 {
			pieces := one.pieces()
			for _, place := range places {
				if at, ok := inShown(pieces, place.span); ok {
					moved = append(moved, keptPlace{at, place.name})
				}
			}
		}
		if seen[one.Shown] {
			moved = slices.DeleteFunc(slices.Clone(kept[one.Shown]), func(place keptPlace) bool { return !slices.Contains(moved, place) })
		}
		seen[one.Shown] = true
		if _, known := kept[one.Shown]; holds || known {
			kept[one.Shown] = moved
		}
	}
	s.kept = kept
	return s
}
