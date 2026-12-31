package imageclean_test

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math/rand/v2"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/imageclean"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/testutil/testimage"
	regexp "github.com/wasilibs/go-re2"
)

//go:embed testdata/images.yaml
var imagesYAML []byte

//go:embed testdata/starts.yaml
var startsYAML []byte

//go:embed testdata/texts.yaml
var textsYAML []byte

// outcome says what cleaning a text does to the image in it.
type outcome string

const (
	outcomeCleaned outcome = "cleaned"
	outcomeSame    outcome = "same"
	outcomeLeftOut outcome = "left_out"
	outcomeRestOut outcome = "rest_left_out"
)

type imageCase struct {
	Name        string             `yaml:"name"`
	Format      testimage.Format   `yaml:"format"`
	Details     []testimage.Detail `yaml:"details"`
	Orientation int                `yaml:"orientation"`
	Width       int                `yaml:"width"`
	Padding     int                `yaml:"padding"`
	Cut         int                `yaml:"cut"`
	Damage      string             `yaml:"damage"`
	Written     string             `yaml:"written"`
	Want        outcome            `yaml:"want"`
}

func loadImageCases(t testing.TB) []imageCase {
	t.Helper()
	var doc struct {
		RequiredNames []string    `yaml:"requiredNames"`
		Cases         []imageCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(imagesYAML, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Cases
}

func (c imageCase) build(t testing.TB) []byte {
	t.Helper()
	data, err := testimage.Build(testimage.Picture{Format: c.Format, Details: c.Details, Orientation: c.Orientation, Width: c.Width})
	if err != nil {
		t.Fatal(err)
	}
	if c.Padding > 0 {
		// A larger picture chunk, so that the plain file is long enough to be
		// read as an image.
		data = append(data, make([]byte, c.Padding)...)
		binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))
		binary.LittleEndian.PutUint32(data[16:], uint32(len(data)-20))
	}
	switch c.Damage {
	case "":
	case "length":
		data = damageLength(data)
	case "junk":
		at := 20
		if c.Format == testimage.PNG {
			at = 33
		}
		data = append(append(append([]byte(nil), data[:at]...), "not a part of any image"...), data[at:]...)
	default:
		t.Fatalf("unknown damage %q", c.Damage)
	}
	if c.Cut > 0 {
		data = data[:c.Cut]
	}
	return data
}

// damageLength makes the first part of the picture claim a wrong length, so
// that the parts behind it are not where the file says they are.
func damageLength(data []byte) []byte {
	out := append([]byte(nil), data...)
	switch {
	case out[0] == 0xFF:
		binary.BigEndian.PutUint16(out[4:], 40)
	case out[0] == 0x89:
		copy(out[33:], "\x00\x10\x00\x00IDAT")
	default:
		binary.LittleEndian.PutUint32(out[16:], 1<<20)
	}
	return out
}

func wrapLines(text string, number bool) string { return wrapLinesAt(text, 76, number) }

func wrapLinesAt(text string, width int, number bool) string {
	var out strings.Builder
	for line := 1; len(text) > 0; line++ {
		size := min(width, len(text))
		if number {
			fmt.Fprintf(&out, "%6d→", line)
		}
		out.WriteString(text[:size] + "\n")
		text = text[size:]
	}
	return out.String()
}

// foundLines writes an image as grep prints it, with the file and the line.
func foundLines(encoded string) string {
	var out strings.Builder
	for i, line := range strings.Split(strings.TrimSpace(wrapLines(encoded, false)), "\n") {
		fmt.Fprintf(&out, "photo.b64:%d:%s\n", i+1, line)
	}
	return out.String()
}

func prefixLines(text, prefix string) string {
	lines := strings.TrimSpace(wrapLines(text, false))
	return prefix + strings.ReplaceAll(lines, "\n", "\n"+prefix) + "\n"
}

// pdfLines writes a file that holds a photo, in lines. The photo starts where a
// line starts.
func pdfLines(photo []byte, prefix string) string {
	const lineBytes = 57
	head := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("1 0 obj \xFB\xFF"), 40)...)
	head = head[:len(head)/lineBytes*lineBytes]
	return prefixLines(base64.StdEncoding.EncodeToString(slices.Concat(head, photo, []byte("\n%%EOF, with more pages in between"))), prefix)
}

// notebookLines writes a text as notebooks do: a list with a string for each line.
func notebookLines(t testing.TB, text string) string {
	t.Helper()
	encoded, err := json.MarshalIndent(strings.SplitAfter(strings.TrimSpace(wrapLines(text, false)), "\n"), "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func jsonText(t testing.TB, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// write puts the image into a text the way the case says.
func (c imageCase) write(t testing.TB, data []byte) string {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString(data)
	block := `[{"type":"image","source":{"type":"base64","media_type":"` + c.Format.MediaType() + `","data":"` + encoded + `"}}]`
	switch c.Written {
	case "":
		return "before " + encoded + " after"
	case "data_url":
		return `<img src="data:` + c.Format.MediaType() + `;base64,` + encoded + `">`
	case "json_field":
		return block
	case "json_escaped_slashes":
		return strings.ReplaceAll(block, "/", `\/`)
	case "json_in_json":
		return jsonText(t, map[string]string{"output": jsonText(t, map[string]string{"output": strings.ReplaceAll(block, "/", `\/`)})})
	case "wrapped":
		return "file:\n" + wrapLines(encoded, false) + "\ndone"
	case "wrapped_in_json":
		return jsonText(t, map[string]string{"stdout": "file:\n" + wrapLines(encoded, false)})
	case "numbered":
		return jsonText(t, wrapLines(encoded, true))
	case "url_alphabet":
		return "token=" + base64.URLEncoding.EncodeToString(data) + "&"
	case "percent":
		return "https://example.com/?image=" + url.QueryEscape(encoded) + "&x=1"
	case "behind_an_escape":
		return `{"text":"\u2026` + encoded + `\u2026"}`
	case "middle_missing":
		// The start holds the picture up to the gap, the end holds the rest.
		return encoded[:80] + "…120 tokens truncated…" + encoded[1001:]
	case "in_pdf":
		return jsonText(t, map[string]string{"data": base64.StdEncoding.EncodeToString(slices.Concat([]byte("%PDF-1.7\n1 0 obj\nstream\n"), data, []byte("\nendstream\n%%EOF, and five more pages behind it")))})
	case "in_pdf_at_a_line_start":
		return "file:\n" + pdfLines(data, "") + "done"
	case "in_removed_pdf_lines":
		return jsonText(t, "@@ -1,9 +0,0 @@\n"+pdfLines(data, "-"))
	case "in_added_pdf_lines":
		return "@@ -0,0 +1,9 @@\n" + pdfLines(data, "+")
	case "in_pdf_strings":
		return jsonText(t, strings.Split(strings.TrimSpace(pdfLines(data, "")), "\n"))
	case "in_an_svg":
		return `<svg xmlns="http://www.w3.org/2000/svg"><image href="data:` + c.Format.MediaType() + `;base64,` + encoded + `"/></svg>`
	case "added_lines":
		return jsonText(t, "@@ -0,0 +1,9 @@\n"+prefixLines(encoded, "+")+" the next line\n")
	case "removed_lines":
		return "@@ -1,9 +0,0 @@\n" + prefixLines(encoded, "-") + " the next line\n"
	case "patch_strings":
		return jsonText(t, strings.Split(strings.TrimSpace(prefixLines(encoded, "+")), "\n"))
	case "found_lines":
		return "found:\n" + foundLines(encoded)
	case "found_lines_first":
		// The whole result of a tool, in a document that is itself wrapped.
		return "{\n  \"type\": \"tool_result\",\n  \"output\": " + jsonText(t, foundLines(encoded)) + "\n}"
	case "found_lines_first_in_json":
		return jsonText(t, map[string]string{"output": jsonText(t, map[string]string{"stdout": foundLines(encoded)})})
	case "found_strings":
		return jsonText(t, strings.Split(strings.TrimSpace(foundLines(encoded)), "\n"))
	case "quoted_lines_first":
		return jsonText(t, map[string]string{"output": prefixLines(encoded, "> ")})
	case "address_in_added_lines":
		return jsonText(t, "@@ -0,0 +1,9 @@\n+  \"url\": \"data:"+c.Format.MediaType()+";base64,"+strings.TrimSpace(strings.ReplaceAll(wrapLines(encoded, false), "\n", "\n+"))+"\n")
	case "folded":
		// The first line has the address in front, and all lines are as long.
		address := "data:" + c.Format.MediaType() + ";base64,"
		return address + encoded[:80-len(address)] + "\n" + wrapLinesAt(encoded[80-len(address):], 80, false)
	case "full_last_line":
		// A JPEG can have any number of fill bytes in front of its end mark.
		end := len(data) - 2
		full := slices.Concat(data[:end], bytes.Repeat([]byte{0xFF}, 57-len(data)%57), data[end:])
		return "base64 -d <<END\n" + wrapLines(base64.StdEncoding.EncodeToString(full), false) + "ENDE\n"
	case "clipped":
		return encoded[:80] + " [clipped] " + encoded[1001:]
	case "notebook":
		return `{"image/png": ` + notebookLines(t, encoded) + `, "text/plain": ["<Figure>"]}`
	case "notebook_in_json":
		return jsonText(t, map[string]string{"output": jsonText(t, map[string]string{"output": notebookLines(t, encoded)})})
	case "notebook_declared":
		return `{"` + c.Format.MediaType() + `": "` + encoded + `"}`
	case "quoted_lines":
		return "> " + strings.ReplaceAll(strings.TrimSpace(wrapLines(encoded, false)), "\n", "\n> ") + "\n\nand the answer"
	case "one_in_each_line":
		// Unpadded and of the same length, as if they were lines of one image.
		plain := base64.StdEncoding.EncodeToString(append(slices.Clone(data), make([]byte, 3-len(data)%3)...))
		return plain + "\n" + plain + "\n"
	case "twice":
		return encoded + " and " + encoded
	default:
		t.Fatalf("unknown way of writing %q", c.Written)
		return ""
	}
}

var escapes = regexp.MustCompile(`\\(?:n|u2026)`)

var longRun = regexp.MustCompile(`[A-Za-z0-9+/_-]{64,}={0,2}`)

// written returns the bytes of every image in a cleaned text. A cleaned image
// is always written in one piece.
func written(t testing.TB, text string) [][]byte {
	t.Helper()
	var out [][]byte
	for _, run := range longRun.FindAllString(escapes.ReplaceAllString(text, " "), -1) {
		run = strings.TrimLeft(run, "+-") // the mark of a changed line
		encoding := base64.StdEncoding
		if strings.ContainsAny(run, "-_") {
			encoding = base64.URLEncoding
		}
		data, err := encoding.DecodeString(run)
		if err != nil {
			t.Fatalf("a cleaned image is not base64: %v", err)
		}
		out = append(out, data)
	}
	return out
}

func requireNoMarks(t testing.TB, where string, data []byte) {
	t.Helper()
	for _, mark := range testimage.Marks() {
		if bytes.Contains(data, []byte(mark)) {
			t.Errorf("%s still holds %q", where, mark)
		}
	}
}

// drawn decodes the picture to its pixels, frame by frame.
func drawn(t testing.TB, format testimage.Format, data []byte) any {
	t.Helper()
	switch format {
	case testimage.WebP, testimage.AnimatedWebP:
		// The standard library has no reader for this format. The picture is
		// the same when its compressed chunks are.
		var chunks [][]byte
		for rest := data; ; {
			at := bytes.Index(rest, []byte("VP8L"))
			if at < 0 {
				return chunks
			}
			size := 8 + int(binary.LittleEndian.Uint32(rest[at+4:]))
			chunks, rest = append(chunks, rest[at:at+size]), rest[at+size:]
		}
	case testimage.GIF, testimage.AnimatedGIF:
		frames, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("the cleaned picture cannot be drawn: %v", err)
		}
		return *frames
	}
	picture, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("the cleaned picture cannot be drawn: %v", err)
	}
	out := image.NewNRGBA(picture.Bounds())
	draw.Draw(out, out.Bounds(), picture, picture.Bounds().Min, draw.Src)
	return out.Pix
}

// turnedBy finds the rotation in a cleaned picture, or 0.
func turnedBy(data []byte) int {
	mark := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00")
	if at := bytes.Index(data, mark); at >= 0 {
		return int(data[at+len(mark)])
	}
	return 0
}

func TestText(t *testing.T) {
	t.Parallel()
	for _, c := range loadImageCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			data := c.build(t)
			before := c.write(t, data)
			after := imageclean.String(before)
			if again := imageclean.String(after); again != after {
				t.Fatalf("cleaning the cleaned text changed it again")
			}
			if json.Valid([]byte(before)) && !json.Valid([]byte(after)) {
				t.Fatalf("the document is no longer JSON:\n%.300s", after)
			}
			switch c.Want {
			case outcomeSame:
				if after != before {
					t.Fatalf("a text with nothing to remove changed:\n%.300s\n%.300s", before, after)
				}
			case outcomeLeftOut:
				if !strings.Contains(after, imageclean.NotPublished) || longRun.MatchString(after) {
					t.Fatalf("the image was not left out:\n%.300s", after)
				}
			case outcomeRestOut:
				note := "…120 tokens truncated…"
				if c.Written == "clipped" {
					note = " [clipped] "
				}
				start, rest, _ := strings.Cut(before, note)
				if after != start+note+imageclean.NotPublished || rest == "" {
					t.Fatalf("the rest of the image was not left out:\n%.300s", after)
				}
			case outcomeCleaned:
				if after == before || strings.Contains(after, imageclean.NotPublished) {
					t.Fatalf("the image was not cleaned:\n%.300s", after)
				}
				if c.Cut > 0 && !longRun.MatchString(after) {
					return // the cut was in front of the picture
				}
				if c.Written == "full_last_line" && !strings.HasSuffix(after, "ENDE\n") {
					t.Fatalf("the line behind the image is gone:\n%.300s", after)
				}
				images := written(t, after)
				want := 1
				if c.Written == "twice" || c.Written == "one_in_each_line" {
					want = 2
				}
				if len(images) != want {
					t.Fatalf("the cleaned text holds %d images, want %d", len(images), want)
				}
				for _, cleaned := range images {
					requireNoMarks(t, "the cleaned image", cleaned)
					if c.Cut > 0 {
						continue
					}
					if !reflect.DeepEqual(drawn(t, c.Format, cleaned), drawn(t, c.Format, data)) {
						t.Error("the picture changed")
					}
					if got := turnedBy(cleaned); got != c.Orientation {
						t.Errorf("the picture is turned by %d, want %d", got, c.Orientation)
					}
				}
			default:
				t.Fatalf("unknown want %q", c.Want)
			}
		})
	}
}

func TestTextWithoutAnImage(t *testing.T) {
	t.Parallel()
	var doc struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name string `yaml:"name"`
			Text string `yaml:"text"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(textsYAML, &doc); err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if got := imageclean.String(c.Text); got != c.Text {
				t.Fatalf("the text changed:\n%s\n%s", c.Text, got)
			}
		})
	}
}

// TestFileStart writes files as base64 that nothing around them describes. Only
// their first bytes say what they are.
func TestFileStart(t *testing.T) {
	t.Parallel()
	var doc struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string  `yaml:"name"`
			Start string  `yaml:"start"`
			Want  outcome `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(startsYAML, &doc); err != nil {
		t.Fatal(err)
	}
	picture, err := testimage.Build(testimage.Picture{Format: testimage.JPEG, Details: []testimage.Detail{testimage.Place}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			text := base64.StdEncoding.EncodeToString(slices.Concat([]byte(c.Start), []byte("more"), picture))
			want := text
			if c.Want == outcomeLeftOut {
				want = imageclean.NotPublished
			}
			if got := imageclean.String(text); got != want {
				t.Fatalf("want %s, got %.200s", c.Want, got)
			}
		})
	}
}

// A file with thousands of colour profiles is read as fast as one with a single
// profile, because only the first is unpacked.
func TestManyProfiles(t *testing.T) {
	t.Parallel()
	one, err := testimage.Build(testimage.Picture{Format: testimage.PNG, Details: []testimage.Detail{testimage.Profile}})
	if err != nil {
		t.Fatal(err)
	}
	const header, chunkFrame = 33, 12
	end := header + chunkFrame + int(binary.BigEndian.Uint32(one[header:]))
	many := slices.Concat(one[:end], bytes.Repeat(one[header:end], 3000), one[end:])
	want, err := imageclean.Image(one)
	if err != nil {
		t.Fatal(err)
	}
	got, err := imageclean.Image(many)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the file with many profiles is not the same as with one (%v)", err)
	}
}

// A picture that is cut anywhere, as a preview cuts it, never keeps a detail.
func TestTextCutAnywhere(t *testing.T) {
	t.Parallel()
	details := []testimage.Detail{testimage.Place, testimage.Camera, testimage.Author, testimage.Comment, testimage.Profile, testimage.Thumbnail, testimage.XMP, testimage.Trailing}
	for _, format := range []testimage.Format{testimage.JPEG, testimage.PNG, testimage.GIF, testimage.AnimatedGIF, testimage.WebP, testimage.AnimatedWebP} {
		data, err := testimage.Build(testimage.Picture{Format: format, Details: details, Orientation: 6})
		if err != nil {
			t.Fatal(err)
		}
		encoded := base64.StdEncoding.EncodeToString(data)
		for size := 64; size < len(encoded); size += 7 {
			after := imageclean.String(encoded[:size])
			decoded, _ := base64.RawStdEncoding.DecodeString(strings.TrimRight(after, "=")[:len(strings.TrimRight(after, "="))/4*4])
			requireNoMarks(t, fmt.Sprintf("%s cut at %d", format, size), decoded)
			if t.Failed() {
				return
			}
		}
	}
}

func FuzzText(f *testing.F) {
	for _, c := range loadImageCases(f) {
		f.Add([]byte(c.write(f, c.build(f))))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		requireStillJSON(t, text)
	})
}

func FuzzImage(f *testing.F) {
	for _, c := range loadImageCases(f) {
		f.Add(c.build(f))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		after, err := imageclean.Image(data)
		if err != nil || len(after) < 16 {
			return // too little is left to tell the format from
		}
		again, err := imageclean.Image(after)
		if err != nil || !bytes.Equal(again, after) {
			t.Fatalf("cleaning twice differs (%v):\n%q\n%q", err, after, again)
		}
	})
}

// TestTextChanged cleans every fixture with random damage: bytes changed, taken
// out and put in. Whatever comes, the text stays JSON when it was.
func TestTextChanged(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	for _, c := range loadImageCases(t) {
		text := c.write(t, c.build(t))
		for range 200 {
			damaged := []byte(text)
			for range 1 + random.IntN(4) {
				at := random.IntN(len(damaged))
				switch random.IntN(3) {
				case 0:
					damaged[at] = "Aa+/=\\\"\n%-_0"[random.IntN(12)]
				case 1:
					damaged = slices.Delete(damaged, at, min(len(damaged), at+random.IntN(40)))
				default:
					damaged = slices.Insert(damaged, at, damaged[:min(at, random.IntN(40))]...)
				}
				if len(damaged) == 0 {
					break
				}
			}
			requireStillJSON(t, damaged)
		}
	}
}

// A long row of one character is read in one pass, not once per character.
func TestTextLongRows(t *testing.T) {
	t.Parallel()
	for _, piece := range []string{`\`, "%", "A", "\\n", "\n", "=", "/9j/", "iVBORw0KGgo", `"data":"`} {
		requireStillJSON(t, []byte(strings.Repeat(piece, 1<<20/len(piece))))
	}
}

func requireStillJSON(t testing.TB, text []byte) {
	t.Helper()
	if after := imageclean.Text(text); json.Valid(text) && !json.Valid(after) {
		t.Fatalf("the document is no longer JSON: %q", after)
	}
}

// BenchmarkText cleans a transcript that holds 80 photos of about 1 MB.
func BenchmarkText(b *testing.B) {
	for name, details := range map[string][]testimage.Detail{"nothing_to_remove": nil, "place_and_profile": {testimage.Place, testimage.Profile}} {
		b.Run(name, func(b *testing.B) {
			picture, err := testimage.Build(testimage.Picture{Format: testimage.JPEG, Details: details, Width: 700})
			if err != nil {
				b.Fatal(err)
			}
			block := `{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"` + base64.StdEncoding.EncodeToString(picture) + `"}},`
			text := []byte("[" + strings.Repeat(block, 80) + "{}]")
			b.SetBytes(int64(len(text)))
			b.ReportMetric(float64(len(picture)), "image-bytes")
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				imageclean.Text(text)
			}
		})
	}
}
