package imageclean

import (
	"bytes"
	"encoding/base64"
	"errors"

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
	// widestLine is the longest line of a wrapped file that is not an image.
	// Longer ones are files of their own, one in each line.
	widestLine = 1000
	// shortestLastLine is the number from which the last line of a wrapped file
	// needs no other sign that it belongs to it.
	shortestLastLine = 16
	// shortestClaimed is the number from which a value beside an image type is
	// taken for an image in a format this package does not know. Checksums and
	// identifiers are shorter.
	shortestClaimed = 130
	// smallestDescribed is the number of bytes up to which a damaged image is a
	// placeholder of one point, with no room for a description.
	smallestDescribed = 100
	// readableStart is how much of a value must be plain text to take the whole
	// for a text.
	readableStart = 1024
	// declarationWindow is how far from a value its media type is looked for.
	declarationWindow = 256
	sniffCharacters   = 24
	restDistance      = 100
	prefixWindow      = 200
)

var (
	// dataURL ends a text that is followed by the bytes of an image.
	dataURL = regexp.MustCompile(`(?i)data:image\\*(?:/|%2F)([^"',\s]{1,100})(?:,|%2C)$`)
	// mediaTypeField is a JSON member that says the value beside it is an image.
	mediaTypeField = regexp.MustCompile(`(?i)(?:(?:media_?|mime_?|content_?)?type|mime)\\*"\s*:\s*\\*"image\\*/([a-z0-9.+-]*)`)
	// mediaTypeName ends a text where the member itself is named after an image
	// type, as in a notebook.
	mediaTypeName = regexp.MustCompile(`(?i)"image\\*/([a-z0-9.+-]{1,60})\\*"\s*:\s*(?:\[\s*)?\\*"$`)
	// bytesField is the name of the JSON member an agent keeps an image in.
	bytesField = regexp.MustCompile(`(?i)"(?:data|base64|b64_json|bytes|blob)\\*"\s*:\s*\\*"$`)
	// cutNote is what a tool writes where it cut something out.
	cutNote = regexp.MustCompile(`(?i)\b(?:truncated|omitted|elided|skipped|snip|snipped|clipped|cut|trimmed|removed|shortened|hidden|more|characters|chars|bytes)\b|\.\.\.|…|\\u2026`)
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
	copied, cutAt, runEnd := 0, -1, -1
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
		// A run that starts where the last one stopped is the middle of a file.
		middle := at == runEnd
		if !middle && isLineMark(text, at) {
			at++
		}
		start := at
		run := readRun(text, start)
		at = run.end
		runEnd = -1
		if !run.padded {
			runEnd = run.end
		}
		if len(run.characters) < shortestImage {
			continue
		}
		var clean cleaner
		switch {
		case cutAt >= 0 && isRest(text[cutAt:start], run):
			clean = leaveOut
		case !middle:
			clean = findImage(text, start, run)
		}
		if clean == nil {
			continue
		}
		replacement, end := cleanRun(run, clean)
		if cutAt = -1; end == cutShort {
			cutAt = run.end
		} else if line := run.lineBehind(text, end); line > 0 {
			// The image ends with a full line, and what follows is not a part of it.
			at, runEnd = line, -1
			run.characters = run.characters[:end/3*4]
			replacement, _ = cleanRun(run, clean)
		}
		if replacement == nil {
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(text)+len(NotPublished))
		}
		out = append(out, text[copied:start]...)
		out = append(out, replacement...)
		copied = at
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
	if len(gap) > restDistance || bytes.IndexByte(gap, '"') >= 0 || onlyHex(run.characters) {
		return false
	}
	return cutNote.Match(gap) && !otherFile(decodeStart(run.characters, run.url))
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
	padded     bool
	// width is the number of characters in each line, and breaks are the places
	// where the run goes on in the next line.
	width  int
	breaks []lineBreak
	// url and std say which of the two alphabets the run uses, once a
	// character has told.
	url, std bool
	// joined is false as long as characters is a part of the text itself.
	joined bool
}

// lineBreak is where a line ends in the text and the next one starts, and how
// many characters the run has up to there.
type lineBreak struct {
	end, next, characters int
}

// readRun reads the base64 that starts at start. It goes on in the next line
// only where the lines are those of one wrapped file: all of the same width,
// with the same text in front.
func readRun(text []byte, start int) base64Run {
	run := base64Run{characters: text[start:start], end: start}
	var prefix []byte
	for {
		line := run.readLine(text, start)
		lineEnd := run.end
		if run.end, run.padded = skipPadding(text, run.end); run.padded {
			return run
		}
		first := run.width == 0
		if first {
			run.width = line
		}
		if line < narrowestLine || line != run.width {
			return run
		}
		if first {
			prefix = text[lineStart(text, start, run.end):start]
		}
		next := nextLine(text, run.end, prefix)
		if next == run.end {
			return run
		}
		width, fits := measureLine(text, next, len(run.characters), run.width+len(prefix))
		if first {
			// The text in front of the first line can make it shorter.
			fits = fits && (width == line || width == line+len(prefix) || run.endsWith(text, next)) && !run.complete()
			run.width = max(line, width)
		}
		if !fits || width > run.width {
			return run
		}
		run.join()
		run.breaks = append(run.breaks, lineBreak{end: lineEnd, next: next, characters: len(run.characters)})
		run.end = next
	}
}

// complete reports whether the first line of a run is a file of its own: a
// whole image, or a line too long for a wrapped file of another kind.
func (run base64Run) complete() bool {
	clean, ok := sniff(decodeStart(run.characters, run.url))
	if !ok {
		return run.width > widestLine
	}
	_, end := cleanRun(run, clean)
	return end != cutShort
}

// endsWith reports whether the line at next is the second and last one of a
// small image.
func (run base64Run) endsWith(text []byte, next int) bool {
	clean, ok := sniff(decodeStart(run.characters, run.url))
	if !ok {
		return false
	}
	run.join()
	run.end = next
	run.readLine(text, next)
	_, end := cleanRun(run, clean)
	return end != cutShort
}

// lineBehind returns the end of the line an image ends in when it fills that
// line and what follows is something else: another image, or a single line. It
// returns 0 when the run is one image.
func (run base64Run) lineBehind(text []byte, end int) int {
	for i, line := range run.breaks {
		if end%3 == 0 && line.characters == end/3*4 && (i == len(run.breaks)-1 || startsImage(text, line.next)) {
			return line.end
		}
	}
	return 0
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
	_, ok := sniff(decodeStart(head, bytes.ContainsAny(head, "-_")))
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

// lineStart returns where the line that at is in starts. end is where its base64
// ends, and how the line ends there tells how it starts: behind a line break, or
// behind the opening quote of a string that has its line breaks as escapes. It
// looks back a short way only.
func lineStart(text []byte, at, end int) int {
	marked := at
	if at > 0 && isMark(text[at-1]) {
		marked--
	}
	if marked == 0 || text[marked-1] == '"' {
		return marked
	}
	depth := countBackslashes(text[end:])
	inString := depth > 0
	if end+depth < len(text) && text[end+depth] == '"' {
		inString = true
		depth++
	}
	for i := at; i > max(0, at-prefixWindow); i-- {
		switch text[i-1] {
		case '\n':
			return i
		case 'n':
			if i > 1 && text[i-2] == '\\' {
				return i
			}
		case '"':
			// A quote inside the string has more backslashes than its own.
			before := i - 1
			for before > 0 && text[before-1] == '\\' {
				before--
			}
			if inString && i-1-before < depth {
				return i
			}
		}
	}
	if at <= prefixWindow {
		return 0
	}
	return at
}

func countBackslashes(text []byte) int {
	count := 0
	for count < len(text) && text[count] == '\\' {
		count++
	}
	return count
}

func isMark(c byte) bool { return c == '+' || c == '-' }

// isLineMark reports whether the character at at is the mark that a patch puts
// in front of a changed line. Both marks are characters of base64 too.
func isLineMark(text []byte, at int) bool {
	if !isMark(text[at]) {
		return false
	}
	if at > 0 {
		switch before := text[at-1]; {
		case before == '\n', before == '"', before == '\t', before == ' ', before == ':', before == '|', before == '\x92':
			// The last one is the end of the arrow behind a line number.
		case before == 'n' && at > 1 && text[at-2] == '\\':
		default:
			return false
		}
	}
	if startsImage(text, at+1) {
		return true
	}
	end := at
	for {
		value, size := character(text, end)
		if size == 0 || !letters[value] {
			break
		}
		end += size
	}
	if end-at < narrowestLine {
		return false
	}
	next := nextLine(text, end, nil)
	return next != end && next < len(text) && text[next] == text[at]
}

// nextLine returns where the base64 of the next line starts, or at when there
// is none. prefix is the text in front of the first line. The same text can be
// in front of the next, such as a mark, or a file's name and a line number.
func nextLine(text []byte, at int, prefix []byte) int {
	next := at
	value, size := character(text, next)
	if value == '\r' {
		next += size
		value, size = character(text, next)
	}
	if value == '\n' {
		next += size
	}
	if next = nextString(text, next); next == at {
		return at
	}
	if behind, ok := skipPrefix(text, next, prefix); ok {
		return behind
	}
	if len(prefix) > 0 && (isMark(prefix[0]) || prefix[0] == '>') {
		if next >= len(text) || text[next] != prefix[0] {
			return at
		}
		return skipIndent(text, next+1)
	}
	next = skipIndent(text, next)
	digits := skipDigits(text, next)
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

// skipPrefix passes the same text as prefix. Numbers and spaces can differ.
func skipPrefix(text []byte, at int, prefix []byte) (behind int, ok bool) {
	if len(prefix) == 0 {
		return at, false
	}
	for i := 0; ; {
		i, at = skipIndent(prefix, i), skipIndent(text, at)
		if i == len(prefix) {
			return at, true
		}
		if digits := skipDigits(prefix, i); digits != i {
			end := skipDigits(text, at)
			if end == at {
				return at, false
			}
			i, at = digits, end
			continue
		}
		if at >= len(text) || text[at] != prefix[i] {
			return at, false
		}
		i, at = i+1, at+1
	}
}

func skipIndent(text []byte, at int) int {
	for {
		value, size := character(text, at)
		if value != ' ' && value != '\t' {
			return at
		}
		at += size
	}
}

func skipDigits(text []byte, at int) int {
	for at < len(text) && text[at] >= '0' && text[at] <= '9' {
		at++
	}
	return at
}

// measureLine counts the characters of the line at at, up to one more than
// limit. fits is false when the line does not look like base64 that goes on
// after the characters read so far, but like a word.
func measureLine(text []byte, at, before, limit int) (width int, fits bool) {
	for width <= limit {
		value, size := character(text, at)
		if size == 0 || !letters[value] {
			whole := value == '=' || (before+width)%4 == 0
			return width, width > 0 && value != ' ' && (width >= shortestLastLine || whole)
		}
		width++
		at += size
	}
	return width, true
}

// findImage returns the cleaner for the image in run, or nil when the run is
// not an image. Only the first bytes and the text around the run count: other
// files hold images too, and must stay as they are.
func findImage(text []byte, start int, run base64Run) cleaner {
	head := decodeStart(run.characters, run.url)
	if clean, ok := sniff(head); ok {
		return clean
	}
	if !otherFile(head) && declaredImage(text, start, run) && !readable(run) {
		return leaveOut
	}
	return nil
}

// readable reports whether the run holds a plain text, such as an SVG or a
// placeholder in a test. No image format this package does not know is one.
func readable(run base64Run) bool {
	characters := run.characters[:min(len(run.characters)/4*4, readableStart)]
	decoded := make([]byte, base64.RawStdEncoding.DecodedLen(len(characters)))
	n, err := encodingOf(run.url).Decode(decoded, characters)
	for _, c := range decoded[:n] {
		if c < ' ' && c != '\n' && c != '\r' && c != '\t' || c >= 0x7F {
			return false
		}
	}
	return err == nil
}

func encodingOf(url bool) *base64.Encoding {
	if url {
		return base64.RawURLEncoding
	}
	return base64.RawStdEncoding
}

// decodeStart decodes just enough characters to tell a format.
func decodeStart(characters []byte, url bool) []byte {
	characters = characters[:min(len(characters)/4*4, sniffCharacters)]
	decoded := make([]byte, base64.RawStdEncoding.DecodedLen(len(characters)))
	n, _ := encodingOf(url).Decode(decoded, characters)
	return decoded[:n]
}

// cleanRun returns what to write in place of the run, or nil when the image has
// nothing to take out. end is the number of bytes the image takes, or cutShort.
func cleanRun(run base64Run, clean cleaner) (replacement []byte, end int) {
	characters := run.characters
	if len(characters)%4 == 1 {
		// No byte ends here: the text was cut in the middle of one.
		characters = characters[:len(characters)-1]
	}
	decoded := make([]byte, base64.RawStdEncoding.DecodedLen(len(characters)))
	n, err := encodingOf(run.url).Decode(decoded, characters)
	if err != nil {
		return []byte(NotPublished), cutShort
	}
	cleaned, end, err := clean(decoded[:n])
	if errors.Is(err, errDamaged) && n <= smallestDescribed && checkCutPart(decoded[:n]) == nil {
		return nil, n
	}
	if err != nil {
		return []byte(NotPublished), cutShort
	}
	if bytes.Equal(cleaned, decoded[:n]) {
		return nil, end
	}
	encoding := base64.StdEncoding
	if run.url {
		encoding = base64.URLEncoding
	}
	return encoding.AppendEncode(nil, cleaned), end
}

// declaredImage reports whether the text around a run says that it is an
// image: an address that carries its data, or a JSON object that names an
// image type beside the data.
func declaredImage(text []byte, start int, run base64Run) bool {
	end := run.end
	before := text[max(0, start-declarationWindow):start]
	if namesPicture(dataURL, before) {
		return true
	}
	if len(run.characters) < shortestClaimed || onlyHex(run.characters) {
		return false
	}
	if namesPicture(mediaTypeName, before) {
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
	return namesPicture(mediaTypeField, before) || namesPicture(mediaTypeField, after)
}

// namesPicture reports whether the pattern finds an image type. SVG is a text
// that draws, like the code around it, and stays as it is.
func namesPicture(pattern *regexp.Regexp, text []byte) bool {
	found := pattern.FindSubmatch(text)
	return found != nil && !bytes.HasPrefix(bytes.ToLower(found[1]), []byte("svg"))
}
