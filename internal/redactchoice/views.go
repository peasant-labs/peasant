package redactchoice

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// view is a text as it reads after its escapes were undone, once or more often.
// A tool's input and output are often JSON, and hold JSON in their strings. A
// person means what a text says, however it is written.
type view struct {
	text string
	// from and to are where each byte of text is in the text as recorded. They
	// are nil for that text itself.
	from, to []int32
	// documents are the parts of text that are a JSON document, and escapes is
	// where the text as recorded has the escapes in them. An escape is only
	// redacted as a whole, so the document can still be read.
	documents, escapes []span
}

// deepest is how many times escapes are undone.
const deepest = 6

// viewsOf returns every way a text reads.
func viewsOf(text string) []view {
	first := view{text: text}
	if isDocument(text) {
		first.documents = []span{{0, len(text)}}
	}
	views := []view{first}
	for range deepest {
		last := &views[len(views)-1]
		next, changed := last.unescaped()
		if !changed {
			break
		}
		views = append(views, next)
	}
	return views
}

// widened returns a place in the text as recorded with every escape of a
// document that it starts or ends in. An agent program can write C:\temp\rosa into
// JSON without care, and then the r of a name reads as a part of an escape.
func widened(views []view, at span) span {
	for {
		before := at
		for _, v := range views {
			for _, edge := range []int{at.start, at.end} {
				n := sort.Search(len(v.escapes), func(i int) bool { return v.escapes[i].end > edge })
				if n < len(v.escapes) && v.escapes[n].start < edge {
					at.start, at.end = min(at.start, v.escapes[n].start), max(at.end, v.escapes[n].end)
				}
			}
		}
		if at == before {
			return at
		}
	}
}

// at returns the place in the recorded text of the bytes from start to end.
func (v view) at(start, end int) span {
	if v.from == nil || start == end {
		return span{start, end}
	}
	return span{int(v.from[start]), int(v.to[end-1])}
}

// unescaped undoes the escapes of a JSON string once, and notes the escapes of
// the documents in v.
func (v *view) unescaped() (view, bool) {
	if !strings.Contains(v.text, `\`) {
		return view{}, false
	}
	next := view{from: make([]int32, 0, len(v.text)), to: make([]int32, 0, len(v.text))}
	var out strings.Builder
	changed, document := false, 0
	// quote is where the string that is being read starts in the next view.
	quote := -1
	for i := 0; i < len(v.text); {
		for document < len(v.documents) && v.documents[document].end <= i {
			document, quote = document+1, -1
		}
		inside := document < len(v.documents) && v.documents[document].start <= i
		said, length := escape(v.text[i:])
		if length == 0 {
			said, length = v.text[i:i+1], 1
			if inside && said == `"` {
				if quote < 0 {
					quote = out.Len() + 1
				} else {
					if whole := out.String(); isDocument(whole[quote:]) {
						next.documents = append(next.documents, span{quote, len(whole)})
					}
					quote = -1
				}
			}
		} else {
			changed = true
			if inside {
				v.escapes = append(v.escapes, v.at(i, i+length))
			}
		}
		at := v.at(i, i+length)
		out.WriteString(said)
		for range len(said) {
			next.from, next.to = append(next.from, int32(at.start)), append(next.to, int32(at.end))
		}
		i += length
	}
	next.text = out.String()
	return next, changed
}

// escape reads the escape at the start of text. The length is 0 when there is
// none.
func escape(text string) (said string, length int) {
	if len(text) < 2 || text[0] != '\\' {
		return "", 0
	}
	switch text[1] {
	case '"', '\\', '/':
		return text[1:2], 2
	case 'b':
		return "\b", 2
	case 'f':
		return "\f", 2
	case 'n':
		return "\n", 2
	case 'r':
		return "\r", 2
	case 't':
		return "\t", 2
	case 'u':
		char, ok := hexUnit(text)
		if !ok {
			return "", 0
		}
		if !utf16.IsSurrogate(char) {
			return string(char), 6
		}
		if low, ok := hexUnit(text[6:]); ok {
			if pair := utf16.DecodeRune(char, low); pair != utf8.RuneError {
				return string(pair), 12
			}
		}
	}
	return "", 0
}

// hexUnit reads \uXXXX at the start of text.
func hexUnit(text string) (rune, bool) {
	if len(text) < 6 || text[0] != '\\' || text[1] != 'u' {
		return 0, false
	}
	var unit rune
	for _, digit := range text[2:6] {
		value := strings.IndexRune("0123456789abcdef", digit|0x20)
		if value < 0 {
			return 0, false
		}
		unit = unit<<4 | rune(value)
	}
	return unit, true
}

// isDocument reports whether a text is a JSON object, list or string.
func isDocument(text string) bool {
	trimmed := strings.TrimLeft(text, " \t\r\n")
	return trimmed != "" && strings.IndexByte(`{["`, trimmed[0]) >= 0 && json.Valid([]byte(text))
}

// bareValues returns where a JSON document has numbers, true, false and null.
// They stand without quotes, so only a whole one can be replaced.
func bareValues(text string) (values []span) {
	if !isDocument(text) {
		return nil
	}
	inString, start := false, -1
	for i := 0; i < len(text); i++ {
		switch char := text[i]; {
		case inString && char == '\\':
			i++
		case char == '"':
			inString = !inString
		case inString:
		case strings.IndexByte("{}[]:, \t\r\n", char) >= 0:
			if start >= 0 {
				values, start = append(values, span{start, i}), -1
			}
		case start < 0:
			start = i
		}
	}
	return values
}

// where returns every place of part in text, however either is written, apart
// from the marks that stand for something redacted.
func where(text, part string) (places []span) {
	if part == "" {
		return nil
	}
	forms := Forms(part)
	views := viewsOf(text)
	for _, view := range views {
		for _, form := range forms {
			for from := 0; ; {
				at := strings.Index(view.text[from:], form)
				if at < 0 {
					break
				}
				place := widened(views, view.at(from+at, from+at+len(form)))
				if !inMark(text, place) {
					places = append(places, place)
				}
				from += at + 1
			}
		}
	}
	return places
}

// Forms returns the different ways a text reads.
func Forms(text string) (forms []string) {
	forms = []string{text}
	for _, view := range viewsOf(text) {
		if view.text != forms[len(forms)-1] && view.text != "" {
			forms = append(forms, view.text)
		}
	}
	return forms
}

// Holds reports whether text holds part, however either is written.
func Holds(text, part string) bool { return len(where(text, part)) > 0 }

// Plain returns what a text says when every escape is undone.
func Plain(text string) string {
	forms := Forms(text)
	return forms[len(forms)-1]
}
