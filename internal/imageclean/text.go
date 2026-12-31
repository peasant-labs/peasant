package imageclean

import (
	"bytes"
	"encoding/base64"

	regexp "github.com/wasilibs/go-re2"
)

// NotPublished stands in the text where an image was that could not be cleaned: a
// damaged one, or a format this package does not know.
const NotPublished = "[image not published: its location, camera details, and other metadata couldn't be removed]"

const (
	// shortestImage is the number of base64 characters from which a run is
	// read as an image. Shorter ones are how code and prose name a format, and
	// have no room for a description.
	shortestImage = 64
	// narrowestLine is the shortest width at which base64 is wrapped in lines.
	narrowestLine = 40
	// shortestClaimed is the number from which a value beside an image type is
	// taken for an image in a format this package does not know. Checksums and
	// identifiers are shorter.
	shortestClaimed = 130
	// declarationWindow is how far from a value its media type is looked for.
	declarationWindow = 256
	sniffCharacters   = 24
	restDistance      = 100
	innerWindow       = 128
)

var (
	// dataURL ends a text that is followed by the bytes of an image.
	dataURL = regexp.MustCompile(`(?i)data:image\\*(?:/|%2F)[^"',\s]{1,100}(?:,|%2C)$`)
	// mediaTypeField is a JSON member that says the value beside it is an image.
	mediaTypeField = regexp.MustCompile(`(?i)(?:(?:media_?|mime_?|content_?)?type|mime)\\*"\s*:\s*\\*"image\\*/`)
	// mediaTypeName ends a text where the member itself is named after an image
	// type, as in a notebook.
	mediaTypeName = regexp.MustCompile(`(?i)"image\\*/[a-z0-9.+-]{1,60}\\*"\s*:\s*(?:\[\s*)?\\*"$`)
	// bytesField is the name of the JSON member the value belongs to.
	bytesField = regexp.MustCompile(`(?i)"(?:data|base64|b64_json|bytes|blob|body|content|image|result)\\*"\s*:\s*\\*"$`)
	// fileName is a name written with the same characters as the base64 behind
	// it, such as photos/img_ in front of the image. Base64 that starts with
	// anything else is some other file with an image inside.
	fileName = regexp.MustCompile(`^[a-z0-9/_-]{0,100}[/_-]$`)
	// innerImage is the start of an image that is long enough to be recognised
	// behind such a name. In a camera's file the fifth to eighth characters
	// hold a length.
	innerImage = regexp.MustCompile(`iVBORw0KGgoAAAAN|[/_]9j[/_]4AAQSkZJRg|[/_]9j[/_]4[A-Za-z0-9+/_-]{3}RXhpZgAA`)
	// cutNote is what a tool writes where it cut something out.
	cutNote = regexp.MustCompile(`(?i)truncated|omitted|elided|skipped|snip|\.\.\.|…|\\u2026`)
)

// letters marks the characters of both base64 alphabets.
var letters = func() (table [256]bool) {
	for _, c := range []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/-_") {
		table[c] = true
	}
	return table
}()

// Text cleans every image written as base64 in text and returns the result.
// text may be plain text, a JSON document, or JSON inside JSON: escapes are
// read as what they stand for, and what is written in their place is valid at
// every depth. The rest of the text is not touched, and a text with nothing to
// clean is returned as it is, not as a copy.
func Text(text []byte) []byte {
	var out []byte
	copied, cutAt := 0, -1
	for at := 0; at < len(text); {
		if !letters[text[at]] {
			value, size := escaped(text[at:])
			if size == 0 {
				// A row of backslashes that is no escape is passed in one step.
				for at++; text[at-1] == '\\' && at < len(text) && text[at] == '\\'; {
					at++
				}
				continue
			}
			if !letters[value] {
				at += size
				continue
			}
		}
		start := at
		run := readRun(text, start)
		at = run.end
		rest := cutAt >= 0 && isRest(text[cutAt:start], run)
		if len(run.characters) < shortestImage {
			continue
		}
		offset, clean := findImage(text, start, run)
		if clean == nil && rest && !otherFile(decodeStart(run, 0)) {
			clean = leaveOut
		}
		if clean == nil {
			continue
		}
		replacement, changed, whole := cleanRun(run, offset, clean)
		if cutAt = -1; !whole {
			cutAt = run.end
		}
		if !changed {
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(text)+len(NotPublished))
		}
		out = append(out, text[copied:start]...)
		out = append(out, run.characters[:offset]...)
		out = append(out, replacement...)
		copied = run.end
	}
	if out == nil {
		return text
	}
	return append(out, text[copied:]...)
}

// String is Text for a string.
func String(text string) string {
	if len(text) < shortestImage {
		return text
	}
	source := []byte(text)
	cleaned := Text(source)
	if &cleaned[0] == &source[0] {
		return text
	}
	return string(cleaned)
}

// isRest reports whether base64 that follows an image which stops early is the
// rest of that image, because a tool cut out the middle and said so. What the
// rest describes cannot be told, so it is not published. A quote in between ends
// the text the image is in.
func isRest(gap []byte, run base64Run) bool {
	if len(run.characters) < shortestImage || len(gap) > restDistance || bytes.IndexByte(gap, '"') >= 0 || onlyHex(run.characters) {
		return false
	}
	return cutNote.Match(gap)
}

// onlyHex reports whether the run is a number in hexadecimal, such as a
// checksum, which uses the characters of base64 too.
func onlyHex(characters []byte) bool {
	for _, c := range characters {
		if (c < '0' || c > '9') && (c|0x20 < 'a' || c|0x20 > 'f') {
			return false
		}
	}
	return true
}

// base64Run is one run of base64 in a text: its characters without line breaks
// and escapes, and where it ends, with its padding.
type base64Run struct {
	characters []byte
	end        int
	// url and std say which of the two alphabets the run uses, once a
	// character has told.
	url, std bool
	// joined is false as long as characters is a part of the text itself.
	joined bool
}

func readRun(text []byte, start int) base64Run {
	run := base64Run{characters: text[start:start], end: start}
	width := 0
	for {
		line := run.readLine(text, start)
		var padded bool
		if run.end, padded = skipPadding(text, run.end); padded {
			return run
		}
		if width == 0 {
			width = line
		}
		if line < narrowestLine || line != width {
			return run
		}
		next := skipLineBreak(text, run.end)
		if next == run.end || !lineFits(text, next, width) || startsImage(text, next) {
			return run
		}
		run.join()
		run.end = next
	}
}

// join copies the characters read so far, so that more can be added which do
// not follow them directly in the text.
func (run *base64Run) join() {
	if !run.joined {
		run.characters, run.joined = append(make([]byte, 0, 2*len(run.characters)), run.characters...), true
	}
}

// readLine adds the base64 characters from run.end on and returns how many.
func (run *base64Run) readLine(text []byte, start int) int {
	count := 0
	for run.end < len(text) {
		value, size := text[run.end], 1
		if !letters[value] {
			if value, size = escaped(text[run.end:]); size == 0 || !letters[value] {
				break
			}
			run.join()
		}
		// The two alphabets differ in two characters. The other alphabet's
		// character is not part of the run.
		std, url := run.std || value == '+' || value == '/', run.url || value == '-' || value == '_'
		if std && url {
			break
		}
		run.std, run.url = std, url
		run.end += size
		if run.joined {
			run.characters = append(run.characters, value)
		} else {
			run.characters = text[start:run.end]
		}
		count++
	}
	return count
}

var controlEscapes = map[byte]byte{'n': '\n', 'r': '\r', 't': '\t', 'b': '\b', 'f': '\f'}

// escaped reads one character that is written as an escape, as JSON or an
// address writes it: \/ \n \u002b %2B, with any number of backslashes. size is
// 0 when text does not start with one.
func escaped(text []byte) (value byte, size int) {
	switch text[0] {
	case '%':
		if len(text) >= 3 {
			if value, ok := hexByte(text[1:3]); ok {
				return value, 3
			}
		}
	case '\\':
		at := 1
		for at < len(text) && text[at] == '\\' {
			at++
		}
		if at == len(text) {
			return 0, 0
		}
		switch text[at] {
		case '/':
			return '/', at + 1
		case 'n', 'r', 't', 'b', 'f':
			return controlEscapes[text[at]], at + 1
		case 'u':
			if at+5 > len(text) {
				break
			}
			high, highOK := hexByte(text[at+1 : at+3])
			low, lowOK := hexByte(text[at+3 : at+5])
			if !highOK || !lowOK {
				break
			}
			if high != 0 {
				low = 0 // a letter of another script, never base64
			}
			return low, at + 5
		}
	}
	return 0, 0
}

func hexByte(text []byte) (value byte, ok bool) {
	for _, c := range text[:2] {
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c|0x20 >= 'a' && c|0x20 <= 'f':
			c = c | 0x20 - 'a' + 10
		default:
			return 0, false
		}
		value = value<<4 | c
	}
	return value, true
}

// character reads the next character, plain or escaped.
func character(text []byte, at int) (value byte, size int) {
	if at >= len(text) {
		return 0, 0
	}
	if value, size := escaped(text[at:]); size > 0 {
		return value, size
	}
	return text[at], 1
}

func skipPadding(text []byte, at int) (int, bool) {
	padded := false
	for range 2 {
		value, size := character(text, at)
		if value != '=' {
			break
		}
		at, padded = at+size, true
	}
	return at, padded
}

// startsImage reports whether another image starts at at, as in a list with one
// image in each line.
func startsImage(text []byte, at int) bool {
	head := make([]byte, 0, sniffCharacters)
	for len(head) < sniffCharacters {
		value, size := character(text, at)
		if size == 0 || !letters[value] {
			return false
		}
		head = append(head, value)
		at += size
	}
	_, ok := sniff(decodeStart(base64Run{characters: head, url: bytes.ContainsAny(head, "-_")}, 0))
	return ok
}

// skipQuote returns where the text behind a quote starts, at any depth of JSON
// inside JSON, or at when there is no quote.
func skipQuote(text []byte, at int) int {
	next := at
	for next < len(text) && text[next] == '\\' {
		next++
	}
	if next < len(text) && text[next] == '"' {
		return next + 1
	}
	return at
}

// skipSpace returns where the text behind spaces and line breaks starts.
func skipSpace(text []byte, at int) int {
	for {
		value, size := character(text, at)
		if value != ' ' && value != '\t' && value != '\n' && value != '\r' {
			return at
		}
		at += size
	}
}

// nextString returns where the next string of a JSON list starts when at is the
// end of one, or at. A notebook keeps each line of an image in its own string.
func nextString(text []byte, at int) int {
	end := skipQuote(text, at)
	if end == at {
		return at
	}
	comma := skipSpace(text, end)
	if comma >= len(text) || text[comma] != ',' {
		return at
	}
	quote := skipSpace(text, comma+1)
	if start := skipQuote(text, quote); start != quote {
		return start
	}
	return at
}

// skipLineBreak returns where the next line of wrapped base64 starts, or at when
// there is none. It passes an indent, the mark of a quoted line, the line number
// some tools print, and the end of a string in a list of lines.
func skipLineBreak(text []byte, at int) int {
	next, broken := at, false
	for {
		value, size := character(text, next)
		newline, indent := value == '\n' || value == '\r', value == ' ' || value == '\t' || value == '>'
		if !newline && (!broken || !indent) {
			break
		}
		broken = broken || newline
		next += size
	}
	if !broken {
		return at
	}
	if start := nextString(text, next); start != next {
		return start
	}
	digits := next
	for digits < len(text) && text[digits] >= '0' && text[digits] <= '9' {
		digits++
	}
	if digits == next {
		return next
	}
	if bytes.HasPrefix(text[digits:], []byte("→")) {
		return digits + len("→")
	}
	if value, size := character(text, digits); value == '\t' || value == ':' || value == '|' {
		return digits + size
	}
	return next
}

// lineFits reports whether the line at at is one more line of base64 that is
// wrapped at width: not longer, and not the first word of a sentence.
func lineFits(text []byte, at, width int) bool {
	count := 0
	for {
		value, size := character(text, at)
		if size == 0 || !letters[value] {
			return count > 0 && value != ' '
		}
		if count++; count > width {
			return false
		}
		at += size
	}
}

// findImage returns the cleaner for the image in run and where in the run it
// starts, or nil when the run is not an image.
func findImage(text []byte, start int, run base64Run) (offset int, clean cleaner) {
	decoded := decodeStart(run, 0)
	if clean, ok := sniff(decoded); ok {
		return 0, clean
	}
	if otherFile(decoded) {
		return 0, nil
	}
	head := run.characters[:min(len(run.characters), innerWindow)]
	if at := innerImage.FindIndex(head); at != nil && fileName.Match(head[:at[0]]) {
		if clean, ok := sniff(decodeStart(run, at[0])); ok {
			return at[0], clean
		}
	}
	if declaredImage(text, start, run) {
		return 0, leaveOut
	}
	return 0, nil
}

func (run base64Run) encoding() *base64.Encoding {
	if run.url {
		return base64.RawURLEncoding
	}
	return base64.RawStdEncoding
}

// decodeStart decodes just enough of the run to tell a format.
func decodeStart(run base64Run, offset int) []byte {
	characters := run.characters[offset:]
	characters = characters[:min(len(characters)/4*4, sniffCharacters)]
	decoded := make([]byte, base64.RawStdEncoding.DecodedLen(len(characters)))
	n, _ := run.encoding().Decode(decoded, characters)
	return decoded[:n]
}

// cleanRun returns what to write in place of the run from offset on. changed
// is false when the image has nothing to take out, whole when it stops early or
// could not be read.
func cleanRun(run base64Run, offset int, clean cleaner) (replacement []byte, changed, whole bool) {
	characters := run.characters[offset:]
	if len(characters)%4 == 1 {
		// No byte ends here: the text was cut in the middle of one.
		characters = characters[:len(characters)-1]
	}
	decoded := make([]byte, base64.RawStdEncoding.DecodedLen(len(characters)))
	n, err := run.encoding().Decode(decoded, characters)
	if err != nil {
		return []byte(NotPublished), true, false
	}
	cleaned, whole, err := clean(decoded[:n])
	if err != nil {
		return []byte(NotPublished), true, false
	}
	if bytes.Equal(cleaned, decoded[:n]) {
		return nil, false, whole
	}
	encoding := base64.StdEncoding
	if run.url {
		encoding = base64.URLEncoding
	}
	return encoding.AppendEncode(nil, cleaned), true, whole
}

// declaredImage reports whether the text around a run says that it is an
// image: an address that carries its data, or a JSON object that names an
// image type beside the data.
func declaredImage(text []byte, start int, run base64Run) bool {
	end := run.end
	before := text[max(0, start-declarationWindow):start]
	if dataURL.Match(before) {
		return true
	}
	if len(run.characters) < shortestClaimed || onlyHex(run.characters) {
		return false
	}
	if mediaTypeName.Match(before) {
		return true
	}
	if !bytesField.Match(before) || end >= len(text) {
		return false
	}
	if text[end] != '"' && text[end] != '\\' {
		return false
	}
	if brace := bytes.LastIndexAny(before, "{}"); brace >= 0 {
		before = before[brace:]
	}
	after := text[end:min(len(text), end+declarationWindow)]
	if brace := bytes.IndexAny(after, "{}"); brace >= 0 {
		after = after[:brace]
	}
	return mediaTypeField.Match(before) || mediaTypeField.Match(after)
}
