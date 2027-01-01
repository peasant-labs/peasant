package redactchoice

import (
	"slices"
	"sort"
	"strings"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/redact"
)

// LeftPlaces are the single places where the person left in a text that is
// redacted everywhere else.
type LeftPlaces struct {
	// Name is the text.
	Name findings.Digest
	// At holds the anchor of each place, twice when two places have the same one.
	At []Anchor
}

// TextPlace is one place of a text in the strings of a session.
type TextPlace struct {
	// String is the index of the string, and Start and End are where the text is
	// in it.
	String, Start, End int
	Anchor             Anchor
}

// Places returns every place of a text in the strings of a session, in their
// order.
func (k Key) Places(text Text, session []string) (places []TextPlace) {
	return k.placesOf([]Text{text}, session, Before(session))[0]
}

// Before returns what stands before each of the strings of a session, which is a
// part of the anchor of a place.
func Before(session []string) []string {
	before, previous := make([]string, len(session)), ""
	for n, text := range session {
		before[n], previous = previous, text[max(0, len(text)-aroundAnchor):]
	}
	return before
}

func (k Key) placesOf(texts []Text, session, before []string) [][]TextPlace {
	of := make([][]TextPlace, len(texts))
	finder := newFinder(k, texts)
	for n, text := range session {
		hits := finder.find(text)
		slices.SortFunc(hits, func(a, b found) int { return a.at.start - b.at.start })
		for _, place := range hits {
			one := TextPlace{String: n, Start: place.at.start, End: place.at.end, Anchor: k.anchor(before[n], text, place.at)}
			// A text without an escape reads the same in more than one way.
			if !slices.Contains(of[place.text], one) {
				of[place.text] = append(of[place.text], one)
			}
		}
	}
	return of
}

// keptPlace is a place in a string that stays although its text is redacted.
type keptPlace struct {
	span
	name findings.Digest
}

// In returns the set for the copies of a session with the given strings. It finds
// the single places that the person left in. A place that cannot be told from
// another one is not left in, so its text is redacted there: when a copy has more
// or fewer places with the same words around them than the person saw, or when
// the same string stands more than once and the person did not leave in the same
// places of each.
func (s Set) In(copies ...[]string) Set {
	s.kept = nil
	if len(s.Places) == 0 {
		return s
	}
	var texts []Text
	var left [][]Anchor
	for _, one := range s.Places {
		at := slices.IndexFunc(s.Hidden(), func(text Text) bool { return !text.Whole && text.Name == one.Name })
		if at >= 0 {
			texts, left = append(texts, s.Hidden()[at]), append(left, one.At)
		}
	}
	kept, all := map[string][]keptPlace{}, map[string]bool{}
	for _, session := range copies {
		in, holding := make([][]keptPlace, len(session)), map[int]bool{}
		for n, places := range s.Key.placesOf(texts, session, Before(session)) {
			count := func(anchor Anchor) (here, seen int) {
				for _, place := range places {
					if place.Anchor == anchor {
						here++
					}
				}
				for _, one := range left[n] {
					if one == anchor {
						seen++
					}
				}
				return here, seen
			}
			for _, place := range places {
				holding[place.String] = true
				if here, seen := count(place.Anchor); here == seen {
					in[place.String] = append(in[place.String], keptPlace{span{place.Start, place.End}, texts[n].Name})
				}
			}
		}
		for n, text := range session {
			if len(in[n]) == 0 && !holding[n] {
				continue
			}
			if !all[text] {
				all[text], kept[text] = true, in[n]
				continue
			}
			kept[text] = slices.DeleteFunc(slices.Clone(kept[text]), func(place keptPlace) bool { return !slices.Contains(in[n], place) })
		}
	}
	s.kept = kept
	return s
}

// prepared is what a publish sends of a string with a single place in it that the
// person left in.
type prepared struct {
	result string
	// hidden is what readers do not see of the string. kept are the places that
	// they see, in the string and in the result.
	hidden, kept, keptResult []span
}

// passes is how often a text is redacted until nothing in it changes any more.
const passes = 4

// prepare redacts the strings with a single place that the person left in. The
// result of such a string is known as a whole, so what reads it later leaves it
// as it is. A part of the string, or a copy of it that reads differently, is
// redacted like everything else.
func (r *Redactor) prepare() {
	r.prepared, r.results = map[string]prepared{}, map[string]bool{}
	for text, places := range r.set.kept {
		if len(places) == 0 {
			continue
		}
		without := r.TakeImages(text)
		if without != text {
			places = r.moved(text, without, places)
		}
		if one, ok := r.preparedText(without, places); ok {
			r.prepared[without] = one
		}
	}
	// The result of one string can read like another string of the session, in
	// which the person left in other places.
	for text, one := range r.prepared {
		if _, another := r.set.kept[one.result]; another && one.result != text {
			delete(r.prepared, text)
		}
	}
	for _, one := range r.prepared {
		r.results[one.result] = true
	}
}

// moved returns the places of a string in the string without its images.
func (r *Redactor) moved(text, without string, places []keptPlace) (moved []keptPlace) {
	for _, one := range r.set.Hidden() {
		at := slices.IndexFunc(places, func(place keptPlace) bool { return place.name == one.Name })
		if at < 0 || one.Whole {
			continue
		}
		before, after := r.set.Key.Places(one, []string{text}), r.set.Key.Places(one, []string{without})
		if len(before) != len(after) {
			continue
		}
		for i, place := range before {
			if slices.Contains(places, keptPlace{span{place.Start, place.End}, one.Name}) {
				moved = append(moved, keptPlace{span{after[i].Start, after[i].End}, one.Name})
			}
		}
	}
	return moved
}

func (r *Redactor) preparedText(text string, places []keptPlace) (out prepared, ok bool) {
	for pass := range passes {
		hidden, applied := r.hiddenBeside(text, r.matches(text), places)
		places = slices.DeleteFunc(slices.Clone(places), func(place keptPlace) bool { return slices.ContainsFunc(hidden, place.touches) })
		if len(places) == 0 {
			return out, false
		}
		if pass == 0 {
			out.hidden, out.kept = hidden, spansOf(places)
		}
		if len(hidden) == 0 {
			out.result, out.keptResult = text, spansOf(places)
			return out, true
		}
		result, moved := r.write(text, hidden, applied, spansOf(places))
		for i := range places {
			places[i].span = moved[i]
		}
		text = result
	}
	return out, false
}

func spansOf(places []keptPlace) (spans []span) {
	for _, place := range places {
		spans = append(spans, place.span)
	}
	return spans
}

// leavesPlace reports whether a match of a rule is only about places that the
// person left in. A pattern that they wrote wins.
func leavesPlace(key Key, text string, match redact.Match, kept []keptPlace) bool {
	if OwnPattern(match.Rule) {
		return false
	}
	at := spanOf(match)
	var inside []keptPlace
	for _, place := range kept {
		if place.holds(at) {
			return true
		}
		if at.holds(place.span) {
			inside = append(inside, place)
		}
	}
	if len(inside) == 0 {
		return false
	}
	matched := text[at.start:at.end]
	values := []string{Plain(Matched(matched))}
	if match.Category == redact.CategorySecrets {
		values = SecretValues(match.Rule, matched)
	}
	return len(values) > 0 && !slices.ContainsFunc(values, func(value string) bool {
		name := key.Name(value)
		return !slices.ContainsFunc(inside, func(place keptPlace) bool { return place.name == name })
	})
}

// RuledPlaces are the places of a text, and for each whether a rule redacts it
// there, whatever the person chose.
type RuledPlaces struct {
	Places []TextPlace
	ByRule []bool
}

// RuledPlaces looks for texts in the strings of a session, for all of them at
// once. before is what Before gives for the strings as the store holds them,
// which can hold a loaded file that is left out here.
func (r *Redactor) RuledPlaces(texts, session, before []string) []RuledPlaces {
	named := make([]Text, len(texts))
	for i, text := range texts {
		named[i] = r.set.Key.Text(text, false)
	}
	of := make([]RuledPlaces, len(texts))
	matches := map[int][]redact.Match{}
	for i, places := range r.set.Key.placesOf(named, session, before) {
		of[i].Places = places
		for _, place := range places {
			found, known := matches[place.String]
			if !known {
				found = r.matches(session[place.String])
				matches[place.String] = found
			}
			of[i].ByRule = append(of[i].ByRule, slices.ContainsFunc(found, func(match redact.Match) bool {
				return spanOf(match).touches(span{place.Start, place.End})
			}))
		}
	}
	return of
}

// At returns what became of one of the places of a text in the string that was
// read: whether readers do not see it there, and whether it is a single place
// that the person left in. places are all of them in this string.
func (r Reading) At(key Key, recorded, text string, places []TextPlace, n int) (hidden, leftIn bool) {
	if r.text != recorded {
		// The images were taken out, so every place has moved.
		moved := key.Places(key.Text(text, false), []string{r.text})
		if len(moved) != len(places) {
			return r.Of(text) != Seen, false
		}
		places = moved
	}
	at := span{places[n].Start, places[n].End}
	return slices.ContainsFunc(r.hidden, at.touches), slices.Contains(r.kept, at)
}

// around is how much of a string is shown on each side of a place, in bytes.
const around = 60

// Around returns a function that gives the words before and after a place in a
// string, with every escape undone.
func Around(text string) func(place TextPlace) (before, after string) {
	views := viewsOf(text)
	last := views[len(views)-1]
	from := func(offset int) int { // where the byte at offset is in the last view
		return sort.Search(len(last.text), func(i int) bool { return last.at(i, i+1).start >= offset })
	}
	return func(place TextPlace) (before, after string) {
		start, end := from(place.Start), from(place.End)
		before, after = last.text[max(0, start-around):start], last.text[end:min(len(last.text), end+around)]
		return strings.ToValidUTF8(before, ""), strings.ToValidUTF8(after, "")
	}
}
