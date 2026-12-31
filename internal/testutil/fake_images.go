package testutil

import (
	"encoding/base64"
	"math/rand/v2"
	"strconv"
	"strings"

	regexp "github.com/wasilibs/go-re2"
)

var imageMarks = map[string]string{
	"png":  "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR",
	"jpeg": "\xff\xd8\xff\xe0",
	"webp": "RIFF\x00\x00\x00\x00WEBPVP8 ",
	"raw":  "",
}

// FakeImage is the base64 form of size made-up bytes that start as the named
// format does. The bytes are the same on every run.
func FakeImage(format string, size int) string {
	random := rand.New(rand.NewPCG(uint64(size), 7))
	data := []byte(imageMarks[format])
	for len(data) < size {
		data = append(data, byte(random.IntN(256)))
	}
	return base64.StdEncoding.EncodeToString(data)
}

var (
	imageTemplate  = regexp.MustCompile(`\{\{(png|jpeg|webp|raw|wrap|slashes) (\d+)\}\}`)
	escapeTemplate = regexp.MustCompile(`\{\{escape (.*\})\}\}`)
)

// FillImages replaces the image templates in a fixture's text: {{png N}},
// {{jpeg N}}, {{webp N}} and {{raw N}} become the base64 form of N made-up
// bytes, {{wrap N}} is a png broken into lines of 76, {{slashes N}} is a jpeg
// with its slashes escaped, and {{escape {...PNG...}}} is a JSON object, with a
// 600-byte png for PNG, the way JSON holds it inside a string. So no fixture
// file holds an image.
func FillImages(text string) string {
	text = escapeTemplate.ReplaceAllStringFunc(text, func(match string) string {
		inner := escapeTemplate.FindStringSubmatch(match)[1]
		quoted := strconv.Quote(strings.ReplaceAll(inner, "PNG", FakeImage("png", 600)))
		return quoted[1 : len(quoted)-1]
	})
	return imageTemplate.ReplaceAllStringFunc(text, func(match string) string {
		parts := imageTemplate.FindStringSubmatch(match)
		size, _ := strconv.Atoi(parts[2])
		switch parts[1] {
		case "wrap":
			var lines []string
			for data := FakeImage("png", size); data != ""; {
				cut := min(76, len(data))
				lines, data = append(lines, data[:cut]), data[cut:]
			}
			return strings.Join(lines, "\n")
		case "slashes":
			return strings.ReplaceAll(FakeImage("jpeg", size), "/", `\/`)
		default:
			return FakeImage(parts[1], size)
		}
	})
}
