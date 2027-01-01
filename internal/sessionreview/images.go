package sessionreview

import (
	"crypto/sha256"
	"encoding/base64"
	"slices"
	"strings"
)

// EncodedImage is one image that a text carries as base64. It never holds the
// data itself.
type EncodedImage struct {
	// MediaType is the declared type, or the type its first bytes name, such as
	// image/png.
	MediaType string
	// Bytes is the size of the decoded image. It is approximate when redaction
	// rewrote part of the data.
	Bytes int
	// Digest identifies the encoded data, so a repeated image is known as one.
	Digest [sha256.Size]byte
}

// imageMark stands where an encoded image was, in the text the detectors read.
const imageMark = "[image]"

const (
	// minDeclaredImageRun is the shortest data taken as an image when the text
	// around it declares one.
	minDeclaredImageRun = 16
	// minBareImageRun is the shortest data taken as an image on its first bytes
	// alone, such as the output of `base64 shot.png`.
	minBareImageRun = 64
	// minWrappedLine is the shortest line that continues data wrapped over
	// lines.
	minWrappedLine = 40
	// declarationWindow is how far around the data its declaration is looked
	// for.
	declarationWindow = 512
	// maxPlaceholder is the longest redaction placeholder looked for inside the
	// data.
	maxPlaceholder = 64
)

// imageMagic is the base64 form of the first bytes of each image format that
// names itself.
var imageMagic = []struct{ prefix, mediaType string }{
	{"iVBORw0KGgo", "image/png"},
	{"/9j/", "image/jpeg"},
	{"R0lGODdh", "image/gif"},
	{"R0lGODlh", "image/gif"},
}

// TakeImages returns text with the data of every base64 image replaced by a
// short mark, and the images it held in order. It finds a data: URL, a JSON
// object that names an image media type beside its data, and bare data whose
// first bytes are those of an image, also inside JSON that is itself a string.
// Random data matches credential rules by chance, so the detectors read the
// marked text, and an image is counted as an image instead.
func TakeImages(text string) (string, []EncodedImage) {
	var images []EncodedImage
	marked := ReplaceImages(text, func(image EncodedImage) (string, bool) {
		images = append(images, image)
		return imageMark, true
	})
	return marked, images
}

// ReplaceImages returns text with the data of each image TakeImages finds
// replaced by what replace returns for it, when that is true.
func ReplaceImages(text string, replace func(EncodedImage) (string, bool)) string {
	if len(text) < minDeclaredImageRun {
		return text
	}
	var out strings.Builder
	copied := 0
	for start := 0; start < len(text); {
		if !base64Byte[text[start]] {
			start++
			continue
		}
		end := runEnd(text, start)
		mediaType, ok := imageRun(text, start, end)
		if !ok {
			start = end
			continue
		}
		image, dataEnd := readImage(text, start, end)
		if image.Bytes < minDeclaredImageRun*3/4 {
			start = end
			continue
		}
		image.MediaType = mediaType
		mark, ok := replace(image)
		if !ok {
			start = dataEnd
			continue
		}
		kept := text[copied:start]
		if text[start] == '/' {
			// The backslash of an escaped slash goes with the slash.
			kept = strings.TrimSuffix(kept, `\`)
		}
		out.WriteString(kept)
		out.WriteString(mark)
		copied, start = dataEnd, dataEnd
	}
	if copied == 0 {
		return text
	}
	out.WriteString(text[copied:])
	return out.String()
}

// imageDataKeys is the closed list of member names whose value is the data of
// the image the object declares. Another member, such as a file id, is not.
var imageDataKeys = []string{"b64_json", "base64", "blob", "bytes", "data"}

// base64Byte marks the bytes of both base64 alphabets. Padding is not one of
// them: it only ends the data.
var base64Byte = func() (table [256]bool) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/-_"
	for i := range len(alphabet) {
		table[alphabet[i]] = true
	}
	return table
}()

func runEnd(text string, start int) int {
	for start < len(text) && base64Byte[text[start]] {
		start++
	}
	return start
}

// imageRun reports whether the base64 bytes text[start:end] begin an image, and
// its media type.
func imageRun(text string, start, end int) (string, bool) {
	// An escaped slash can end the run after a few bytes.
	if end-start < minDeclaredImageRun && !strings.HasPrefix(text[end:], `\/`) {
		return "", false
	}
	if mediaType, ok := declaredImage(text, start, end); ok {
		return mediaType, true
	}
	if end-start < minBareImageRun {
		return "", false
	}
	run := text[start:end]
	for _, magic := range imageMagic {
		if strings.HasPrefix(run, magic.prefix) {
			return magic.mediaType, true
		}
	}
	if strings.HasPrefix(run, "UklGR") && run[12:16] == "RUJQ" {
		return "image/webp", true
	}
	return "", false
}

// declaredImage reports the image media type that the text around the data
// declares: the head of its data: URL, or a member of the JSON object that
// holds it.
func declaredImage(text string, start, end int) (string, bool) {
	before := text[max(0, start-declarationWindow):start]
	if head, ok := strings.CutSuffix(strings.TrimSuffix(before, `\`), ";base64,"); ok {
		scheme := strings.LastIndex(head, "data:")
		if scheme < 0 {
			return "", false
		}
		return imageTypeIn(head[scheme:])
	}
	// The data is a JSON string value, in JSON or in JSON held as a string.
	value := strings.TrimRight(before, `\"`)
	key := strings.TrimRight(value, ": ")
	if len(value) == len(before) || len(key) == len(value) {
		return "", false
	}
	key = strings.TrimRight(key, `\"`)
	if !slices.Contains(imageDataKeys, key[strings.LastIndexByte(key, '"')+1:]) {
		return "", false
	}
	if brace := strings.LastIndexAny(before, "{}"); brace >= 0 {
		before = before[brace+1:]
	}
	if mediaType, ok := imageTypeIn(before); ok {
		return mediaType, true
	}
	after := text[end:min(len(text), end+declarationWindow)]
	if brace := strings.IndexAny(after, "{}"); brace >= 0 {
		after = after[:brace]
	}
	return imageTypeIn(after)
}

// imageSubtypeChars are the characters of the part after "image/".
const imageSubtypeChars = "abcdefghijklmnopqrstuvwxyz0123456789+.-"

// imageTypeIn returns the first image media type text names. Its slash may be
// escaped, as some JSON writers do.
func imageTypeIn(text string) (string, bool) {
	text = strings.ToLower(strings.ReplaceAll(text, `\/`, "/"))
	at := strings.Index(text, "image/")
	if at < 0 {
		return "", false
	}
	start := at + len("image/")
	subtype := len(text[start:]) - len(strings.TrimLeft(text[start:], imageSubtypeChars))
	if subtype == 0 {
		return "", false
	}
	return text[at : start+subtype], true
}

// readImage reads the image data that starts with text[start:end], and returns
// where it ends. The data may go on after an escaped slash, a line break, or a
// placeholder that redaction left inside it.
func readImage(text string, start, end int) (EncodedImage, int) {
	hash := sha256.New()
	chars := 0
	take := func(from, to int) {
		hash.Write([]byte(text[from:to]))
		chars += to - from
	}
	take(start, end)
	for {
		next, ok := dataContinues(text, end)
		if !ok {
			break
		}
		start, end = next, runEnd(text, next)
		take(start, end)
	}
	for end < len(text) && text[end] == '=' {
		end++
	}
	image := EncodedImage{Bytes: chars * 3 / 4}
	hash.Sum(image.Digest[:0])
	return image, end
}

// dataContinues returns where the data goes on after a break at end.
func dataContinues(text string, end int) (int, bool) {
	rest := text[end:]
	if strings.HasPrefix(rest, `\/`) {
		return end + 1, true
	}
	for _, lineBreak := range []string{"\r\n", "\n", `\r\n`, `\n`} {
		if strings.HasPrefix(rest, lineBreak) {
			next := end + len(lineBreak)
			return next, runEnd(text, next)-next >= minWrappedLine
		}
	}
	if strings.HasPrefix(rest, "<") {
		close := strings.IndexByte(rest[:min(len(rest), maxPlaceholder)], '>')
		if close > 0 && end+close+1 < len(text) && base64Byte[text[end+close+1]] {
			return end + close + 1, true
		}
	}
	return 0, false
}

// ImageData returns the bytes of the image with this digest in text, and its
// media type. An image that redaction rewrote in part has no bytes any more.
func ImageData(text string, digest [sha256.Size]byte) (data []byte, mediaType string, ok bool) {
	ReplaceImages(text, func(image EncodedImage) (string, bool) {
		if ok || image.Digest != digest {
			return "", false
		}
		mediaType, ok = image.MediaType, true
		return "", false
	})
	if !ok {
		return nil, "", false
	}
	for at := 0; at < len(text); {
		if !base64Byte[text[at]] {
			at++
			continue
		}
		end := runEnd(text, at)
		image, dataEnd := readImage(text, at, end)
		if image.Digest == digest {
			encoded := strings.NewReplacer(`\/`, "/", `\r`, "", `\n`, "", "\r", "", "\n", "", "=", "", "-", "+", "_", "/").Replace(text[at:dataEnd])
			data, err := base64.RawStdEncoding.DecodeString(encoded)
			return data, mediaType, err == nil
		}
		at = end
	}
	return nil, "", false
}
