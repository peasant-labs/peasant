package redactchoice

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	regexp "github.com/wasilibs/go-re2"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/redact"
)

// LeftPlaces are the single places where the person left in a text that is
// redacted everywhere else.
type LeftPlaces struct {
	// Name is the text.
	Name findings.Digest
	// At names each place by the whole string it stands in, where in it, and what
	// comes before the string. So a place never moves to another message, however
	// alike the two are. It is there twice when the same string stands twice.
	At []Anchor
}

// TextPlace is one place of a text in the strings of a session.
type TextPlace struct {
	// String is the index of the string, and Start and End are where the text is
	// in it.
	String, Start, End int
	// Anchor names the place as LeftPlaces does, by the string the store holds.
	Anchor Anchor
	// ForFile says that the place is in the line that stands for a loaded file. It
	// has no anchor, because nobody said it.
	ForFile bool
}

// place names a place in a string, whose digest is whole. previous is the end of
// the string before.
func (k Key) place(previous, text string, whole findings.Digest, at span) Anchor {
	near := k.anchor(previous, text, at)
	digest := k.digest("left place", string(near[:]), string(whole[:]), strconv.Itoa(at.start))
	return Anchor(digest[:8])
}

// Places returns every place of a text in the strings of a session, in their
// order.
func (k Key) Places(text Text, session []string) (places []TextPlace) {
	return k.placesOf([]Text{text}, saidAs(session))[0]
}

func (k Key) placesOf(texts []Text, session []Said) [][]TextPlace {
	of := make([][]TextPlace, len(texts))
	finder := newFinder(k, texts)
	for n, said := range session {
		hits := finder.find(said.Shown)
		slices.SortFunc(hits, func(a, b found) int { return a.at.start - b.at.start })
		var whole findings.Digest
		var pieces []piece
		if len(hits) > 0 {
			whole, pieces = k.digest("string", said.Saved), said.pieces()
		}
		for _, place := range hits {
			one := TextPlace{String: n, Start: place.at.start, End: place.at.end}
			if at, ok := inSaved(pieces, place.at); ok {
				one.Anchor = k.place(said.before, said.Saved, whole, at)
			} else {
				one.ForFile = true
			}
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
// another one is not left in, so its text is redacted there: when the same string
// stands more often or less often than the person saw, or when they did not leave
// in the same places of each.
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
		for n, places := range s.Key.placesOf(texts, saidAs(session)) {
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
	// counted is the string without the matches that hide nothing of it. The rules
	// read it once, so that what counts matches has each of the others as one.
	counted string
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

func (r *Redactor) preparedText(recorded string, all []keptPlace) (out prepared, ok bool) {
	text, places := recorded, slices.Clone(all)
	for range passes {
		hidden, applied := r.hiddenBeside(text, r.matches(text), places)
		if slices.ContainsFunc(places, func(place keptPlace) bool { return slices.ContainsFunc(hidden, place.touches) }) {
			// Something hides a place, perhaps only in what is left of the string.
			// What the review shows is made without that place from the start.
			var stay []keptPlace
			for i, place := range places {
				if !slices.ContainsFunc(hidden, place.touches) {
					stay = append(stay, all[i])
				}
			}
			if len(stay) == 0 {
				return out, false
			}
			return r.preparedText(recorded, stay)
		}
		if out.kept == nil {
			out.hidden, out.kept = hidden, spansOf(places)
			out.counted = r.countedOf(text, hidden)
		}
		result, moved := r.write(text, hidden, applied, spansOf(places))
		// The mark of a rule can match the rule again, as in /home/<USER>.
		if result == text {
			out.result, out.keptResult = text, spansOf(places)
			return out, true
		}
		for i := range places {
			places[i].span = moved[i]
		}
		text = result
	}
	return out, false
}

// countedOf returns a text without the matches that are not hidden.
func (r *Redactor) countedOf(text string, hidden []span) string {
	rest := []span{{0, len(text)}}
	for _, match := range r.matches(text) {
		if !slices.ContainsFunc(hidden, spanOf(match).touches) {
			rest = without(rest, spanOf(match))
		}
	}
	parts := make([]string, len(rest))
	for i, part := range rest {
		parts[i] = text[part.start:part.end]
	}
	return strings.Join(parts, " ")
}

func spansOf(places []keptPlace) (spans []span) {
	for _, place := range places {
		spans = append(spans, place.span)
	}
	return spans
}

// withoutPlaces takes the single places that the person left in out of what the
// rules match. Of a match around such a place everything else stays hidden: it
// returns the other matches, and the parts around the places.
//
// A place inside a password is no place to leave in, because readers would see a
// part of it. Then the match stays as it is, and the place is hidden too.
func (r *Redactor) withoutPlaces(text string, matches []redact.Match, kept []keptPlace) (others []redact.Match, parts []span) {
	passwords := slices.Concat(matches, r.passwordsLikeAddresses(text))
	kept = slices.DeleteFunc(slices.Clone(kept), func(place keptPlace) bool {
		refused := slices.ContainsFunc(passwords, func(match redact.Match) bool {
			return spanOf(match).touches(place.span) && (OwnPattern(match.Rule) || inPassword(text, match, place.span))
		})
		if refused {
			parts = append(parts, place.span)
		}
		return refused
	})
	if len(kept) == 0 {
		return matches, parts
	}
	var views []view
	for _, match := range matches {
		rest := []span{spanOf(match)}
		for _, place := range kept {
			rest = without(rest, place.span)
		}
		if len(rest) == 1 && rest[0] == spanOf(match) {
			others = append(others, match)
			continue
		}
		if views == nil {
			views = viewsOf(text)
		}
		for _, mark := range marksIn(text) {
			rest = without(rest, mark)
		}
		for _, part := range rest {
			// A rule can match from the middle of an escape on.
			part = besidePlaces(text, widened(views, part), kept)
			if strings.ContainsFunc(Plain(text[part.start:part.end]), isLetterOrDigit) {
				parts = append(parts, part)
			}
		}
	}
	return others, parts
}

// besidePlaces returns a part of a match without the sign that separates it from
// a place, such as the one between a name and a password.
func besidePlaces(text string, part span, kept []keptPlace) span {
	separates := func(at int) bool { return text[at] == ':' || text[at] == '=' }
	for _, place := range kept {
		shorter := part
		switch {
		case part.end == place.start && separates(part.end-1):
			shorter.end--
		case part.start == place.end && separates(part.start):
			shorter.start++
		}
		if shorter.start < shorter.end {
			part = shorter
		}
	}
	return part
}

// without cuts a span out of others.
func without(spans []span, cut span) (rest []span) {
	for _, one := range spans {
		if !one.touches(cut) {
			rest = append(rest, one)
			continue
		}
		if one.start < cut.start {
			rest = append(rest, span{one.start, cut.start})
		}
		if cut.end < one.end {
			rest = append(rest, span{cut.end, one.end})
		}
	}
	return rest
}

// marksIn returns where a text has marks that stand for something redacted.
func marksIn(text string) (marks []span) {
	for _, mark := range []string{TextPlaceholder, ImagePlaceholder} {
		for from := 0; ; {
			at := strings.Index(text[from:], mark)
			if at < 0 {
				break
			}
			marks = append(marks, span{from + at, from + at + len(mark)})
			from += at + len(mark)
		}
	}
	return marks
}

// passwordsLikeAddresses returns the passwords in a text that read as an email
// address too, as in DB_PASSWORD=hunter@example.org. The rules name only the
// address there, so they read the text once more with another sign in it, which
// every rule for passwords takes as a part of one.
func (r *Redactor) passwordsLikeAddresses(text string) []redact.Match {
	if !strings.Contains(text, "@") {
		return nil
	}
	return slices.DeleteFunc(r.engine.Detect(strings.ReplaceAll(text, "@", "+")), func(match redact.Match) bool {
		return match.Category != redact.CategorySecrets || OwnPattern(match.Rule)
	})
}

// moreLogin finds a second sign after the login of a URL. The password goes on up
// to the last one.
var moreLogin = regexp.MustCompile(`^[^\s/?#"'\\]*@`)

// hostAfter is the rest of an address after the name in it.
var hostAfter = regexp.MustCompile(`^@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)

// inPassword reports whether a place is only a part of a password that a rule
// matched. In the login of a curl command a host can follow, as in
// admin:clover@example.org, and what is before it is no such part. In a URL the
// rule ends before the host, and anywhere else the host belongs to the password.
func inPassword(text string, match redact.Match, place span) bool {
	if match.Category != redact.CategorySecrets {
		return false
	}
	if match.Rule == "basic_auth_uri" && moreLogin.MatchString(text[match.Offset+match.Length:]) {
		return true
	}
	marks := marksIn(text)
	login := match.Rule == "curl_user_password"
	for _, value := range secretSpans(match.Rule, text[match.Offset:match.Offset+match.Length]) {
		values := []span{{match.Offset + value.start, match.Offset + value.end}}
		for _, mark := range marks {
			values = without(values, mark)
		}
		for _, value := range values {
			if !value.touches(place) || place.holds(value) || login && value.start == place.start && hostAfter.MatchString(text[place.end:value.end]) {
				continue
			}
			return true
		}
	}
	return false
}

// RuledPlaces are the places of a text, and for each whether a rule redacts it
// there, whatever the person chose.
type RuledPlaces struct {
	Places []TextPlace
	ByRule []bool
}

// RuledPlaces looks for texts in the strings of a session, for all of them at
// once.
func (r *Redactor) RuledPlaces(texts []string, session []Said) []RuledPlaces {
	named := make([]Text, len(texts))
	for i, text := range texts {
		named[i] = r.set.Key.Text(text, false)
	}
	of := make([]RuledPlaces, len(texts))
	matches := map[int][]redact.Match{}
	for i, places := range r.set.Key.placesOf(named, session) {
		of[i].Places = places
		for _, place := range places {
			found, known := matches[place.String]
			if !known {
				found = r.matches(session[place.String].Shown)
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
