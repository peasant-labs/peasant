// Package testimage makes small pictures with descriptive data in them, such
// as a place and a camera, for tests. Every picture and every description is
// made up here; none comes from a real file.
package testimage

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"slices"
)

// Format names a kind of image file.
type Format string

// The formats Build makes. HEIC and SVG are only a recognisable start.
const (
	JPEG         Format = "jpeg"
	PNG          Format = "png"
	GIF          Format = "gif"
	AnimatedGIF  Format = "animated_gif"
	AnimatedPNG  Format = "animated_png"
	WebP         Format = "webp"
	AnimatedWebP Format = "animated_webp"
	HEIC         Format = "heic"
	TIFF         Format = "tiff"
	SVG          Format = "svg"
)

// MediaType is the media type of the format.
func (f Format) MediaType() string {
	switch f {
	case AnimatedGIF:
		return "image/gif"
	case AnimatedPNG:
		return "image/png"
	case AnimatedWebP:
		return "image/webp"
	case SVG:
		return "image/svg+xml"
	}
	return "image/" + string(f)
}

// Detail is one kind of descriptive data.
type Detail string

// The details Build can put in a picture.
const (
	Place     Detail = "place"
	Camera    Detail = "camera"
	Author    Detail = "author"
	Comment   Detail = "comment"
	Profile   Detail = "profile"
	Thumbnail Detail = "thumbnail"
	Trailing  Detail = "trailing"
	XMP       Detail = "xmp"
)

// Mark is the text that shows the detail is present in the bytes.
func (d Detail) Mark() string { return "MADEUP-" + string(d) }

// Marks lists the mark of every detail.
func Marks() []string {
	var out []string
	for _, detail := range []Detail{Place, Camera, Author, Comment, Profile, Thumbnail, Trailing, XMP} {
		out = append(out, detail.Mark())
	}
	return out
}

// Picture says what to build.
type Picture struct {
	Format      Format
	Details     []Detail
	Orientation int
	// Width is the side of the square picture. 0 is a small one.
	Width int
}

func (p Picture) has(details ...Detail) bool {
	return slices.ContainsFunc(details, func(d Detail) bool { return slices.Contains(p.Details, d) })
}

func (p Picture) exif() bool {
	return p.Orientation != 0 || p.has(Place, Camera, Author, Thumbnail)
}

// Build returns the bytes of the picture.
func Build(p Picture) ([]byte, error) {
	if p.Width == 0 {
		p.Width = 24
	}
	var out []byte
	var err error
	switch p.Format {
	case JPEG:
		out, err = p.jpeg()
	case PNG, AnimatedPNG:
		out, err = p.png()
	case GIF, AnimatedGIF:
		out, err = p.gif()
	case WebP, AnimatedWebP:
		out, err = p.webp()
	case HEIC:
		out = append([]byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"), Place.Mark()+" "+Camera.Mark()+" and more of the file"...)
	case TIFF:
		out = append(tiff(Picture{Details: []Detail{Place, Camera}}), "the picture"...)
	case SVG:
		out = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><metadata>` + Author.Mark() + `</metadata><rect width="1" height="1"/></svg>`)
	default:
		return nil, fmt.Errorf("testimage: no format %q", p.Format)
	}
	if err != nil {
		return nil, err
	}
	if p.has(Trailing) {
		out = append(out, Trailing.Mark()...)
	}
	return out, nil
}

// pixels draws noise, so that a large picture stays large when compressed.
func pixels(side int, seed uint32) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			seed = seed*1664525 + 1013904223
			out.SetRGBA(x, y, color.RGBA{R: byte(seed >> 24), G: byte(seed >> 16), B: byte(x * 7), A: 255})
		}
	}
	return out
}

func (p Picture) jpeg() ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, pixels(p.Width, 1), &jpeg.Options{Quality: 95}); err != nil {
		return nil, err
	}
	out := []byte{0xFF, 0xD8}
	segment := func(marker byte, body []byte) {
		out = append(out, 0xFF, marker)
		out = binary.BigEndian.AppendUint16(out, uint16(len(body)+2))
		out = append(out, body...)
	}
	density := []byte("JFIF\x00\x01\x02\x01\x00\x48\x00\x48\x00\x00")
	if p.has(Thumbnail) {
		density[12], density[13] = 6, 1
		density = append(density, Thumbnail.Mark()+"!!"...)
	}
	segment(0xE0, density)
	if p.exif() {
		segment(0xE1, append([]byte("Exif\x00\x00"), tiff(p)...))
	}
	if p.has(XMP) {
		segment(0xE1, []byte("http://ns.adobe.com/xap/1.0/\x00<x:xmpmeta>"+XMP.Mark()+"</x:xmpmeta>"))
	}
	if p.has(Profile) {
		profile := icc()
		half := len(profile) / 2
		segment(0xE2, append([]byte("ICC_PROFILE\x00\x01\x02"), profile[:half]...))
		segment(0xE2, append([]byte("ICC_PROFILE\x00\x02\x02"), profile[half:]...))
	}
	if p.has(Author) {
		segment(0xED, []byte("Photoshop 3.0\x008BIM\x04\x04\x00\x00"+Author.Mark()))
	}
	if p.has(Comment) {
		segment(0xFE, []byte(Comment.Mark()))
	}
	return append(out, buf.Bytes()[2:]...), nil
}

func (p Picture) png() ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, pixels(p.Width, 1)); err != nil {
		return nil, err
	}
	const header = 8 + 25
	out := append([]byte(nil), buf.Bytes()[:header]...)
	chunk := func(name string, body []byte) {
		out = binary.BigEndian.AppendUint32(out, uint32(len(body)))
		start := len(out)
		out = append(append(out, name...), body...)
		out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[start:]))
	}
	if p.has(Profile) {
		body := bytes.NewBufferString(Profile.Mark() + "\x00\x00")
		writer := zlib.NewWriter(body)
		_, _ = writer.Write(icc())
		_ = writer.Close()
		chunk("iCCP", body.Bytes())
	}
	chunk("pHYs", []byte{0, 0, 0x16, 0x25, 0, 0, 0x16, 0x25, 1})
	if p.exif() {
		chunk("eXIf", tiff(p))
	}
	if p.has(Author) {
		chunk("tEXt", []byte("Author\x00"+Author.Mark()))
	}
	if p.has(Comment) {
		chunk("iTXt", []byte("Comment\x00\x00\x00\x00\x00"+Comment.Mark()))
		chunk("tIME", []byte{0x07, 0xE8, 1, 2, 3, 4, 5})
	}
	if p.has(XMP) {
		chunk("iTXt", []byte("XML:com.adobe.xmp\x00\x00\x00\x00\x00"+XMP.Mark()))
	}
	if p.Format == AnimatedPNG {
		side := binary.BigEndian.AppendUint32(nil, uint32(p.Width))
		control := append([]byte{0, 0, 0, 0}, append(append(side, side...), 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 10, 0, 0)...)
		chunk("acTL", []byte{0, 0, 0, 1, 0, 0, 0, 0})
		chunk("fcTL", control)
	}
	return append(out, buf.Bytes()[header:]...), nil
}

func (p Picture) gif() ([]byte, error) {
	frames := 1
	if p.Format == AnimatedGIF {
		frames = 3
	}
	moving := &gif.GIF{}
	for frame := range frames {
		palette := make(color.Palette, 256)
		for i := range palette {
			palette[i] = color.RGBA{R: byte(i), G: byte(i * 3), B: byte(i * 5), A: 255}
		}
		picture := image.NewPaletted(image.Rect(0, 0, p.Width, p.Width), palette)
		for i := range picture.Pix {
			picture.Pix[i] = byte(i * (frame + 3))
		}
		moving.Image, moving.Delay = append(moving.Image, picture), append(moving.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, moving); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	extension := func(kind byte, name, text string) {
		block := []byte{0x21, kind}
		if name != "" {
			block = append(append(block, byte(len(name))), name...)
		}
		block = append(append(append(block, byte(len(text))), text...), 0)
		out = append(out[:len(out)-1:len(out)-1], append(block, 0x3B)...)
	}
	if p.has(Comment) {
		extension(0xFE, "", Comment.Mark())
	}
	if p.has(XMP) {
		extension(0xFF, "XMP DataXMP", XMP.Mark())
	}
	return out, nil
}

// losslessWebP is a picture of 16 by 16 pixels in one colour.
const losslessWebP = "UklGRhoAAABXRUJQVlA4TA0AAAAvD8ADEAcQERGIiP4HAA=="

func (p Picture) webp() ([]byte, error) {
	plain, err := base64.StdEncoding.DecodeString(losslessWebP)
	if err != nil {
		return nil, err
	}
	picture := plain[12:]
	if p.Format == WebP && !p.exif() && !p.has(Profile, XMP) {
		return plain, nil
	}
	var body []byte
	chunk := func(name string, data []byte) {
		body = binary.LittleEndian.AppendUint32(append(body, name...), uint32(len(data)))
		body = append(body, data...)
		if len(data)%2 != 0 {
			body = append(body, 0)
		}
	}
	extended := []byte{0x10, 0, 0, 0, 15, 0, 0, 15, 0, 0}
	for flag, set := range map[byte]bool{0x02: p.Format == AnimatedWebP, 0x04: p.has(XMP), 0x08: p.exif(), 0x20: p.has(Profile)} {
		if set {
			extended[0] |= flag
		}
	}
	chunk("VP8X", extended)
	if p.has(Profile) {
		chunk("ICCP", icc())
	}
	if p.Format == AnimatedWebP {
		chunk("ANIM", []byte{0, 0, 0, 0, 0, 0})
		frame := append([]byte{0, 0, 0, 0, 0, 0, 15, 0, 0, 15, 0, 0, 100, 0, 0, 0}, picture...)
		if p.has(Comment) {
			frame = append(append(frame, "NOTE\x0e\x00\x00\x00"...), Comment.Mark()...)
		}
		chunk("ANMF", frame)
		chunk("ANMF", frame)
	} else {
		body = append(body, picture...)
	}
	if p.exif() {
		chunk("EXIF", tiff(p))
	}
	if p.has(XMP) {
		chunk("XMP ", []byte(XMP.Mark()))
	}
	out := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body)+4))
	return append(append(out, "WEBP"...), body...), nil
}

// tiff builds the block Exif is made of, with a place as a camera writes it.
func tiff(p Picture) []byte {
	type field struct {
		tag, kind uint16
		count     uint32
		data      []byte
	}
	text := func(tag uint16, value string) field {
		return field{tag, 2, uint32(len(value) + 1), append([]byte(value), 0)}
	}
	block := func(at int, fields []field, tail []byte) []byte {
		head := binary.BigEndian.AppendUint16(nil, uint16(len(fields)))
		extra := at + 2 + 12*len(fields) + 4
		var data []byte
		for _, f := range fields {
			head = binary.BigEndian.AppendUint16(head, f.tag)
			head = binary.BigEndian.AppendUint16(head, f.kind)
			head = binary.BigEndian.AppendUint32(head, f.count)
			if len(f.data) <= 4 {
				head = append(head, append(append([]byte(nil), f.data...), 0, 0, 0, 0)[:4]...)
				continue
			}
			head = binary.BigEndian.AppendUint32(head, uint32(extra+len(data)))
			data = append(data, f.data...)
			if len(data)%2 != 0 {
				data = append(data, 0)
			}
		}
		return append(append(append(head, 0, 0, 0, 0), data...), tail...)
	}
	const placeAt = 1024
	var fields []field
	if p.has(Camera) {
		fields = append(fields, text(0x010F, Camera.Mark()))
	}
	if p.Orientation != 0 {
		fields = append(fields, field{0x0112, 3, 1, []byte{0, byte(p.Orientation)}})
	}
	if p.has(Author) {
		fields = append(fields, text(0x013B, Author.Mark()))
	}
	if p.has(Place) {
		fields = append(fields, field{0x8825, 4, 1, binary.BigEndian.AppendUint32(nil, placeAt)})
	}
	out := append([]byte("MM\x00*\x00\x00\x00\x08"), block(8, fields, nil)...)
	if p.has(Thumbnail) {
		out = append(out, Thumbnail.Mark()...)
	}
	if p.has(Place) {
		out = append(out, make([]byte, placeAt-len(out))...)
		degrees := func(d, m, s uint32) []byte {
			var out []byte
			for _, n := range []uint32{d, 1, m, 1, s, 1} {
				out = binary.BigEndian.AppendUint32(out, n)
			}
			return out
		}
		out = append(out, block(placeAt, []field{
			{1, 2, 2, []byte("N\x00")}, {2, 5, 3, degrees(12, 34, 56)},
			{3, 2, 2, []byte("E\x00")}, {4, 5, 3, degrees(65, 43, 21)},
			text(0x1C, Place.Mark()),
		}, nil)...)
	}
	return out
}

// icc builds a screen profile whose texts and maker's data name the screen.
func icc() []byte {
	number := func(values ...uint32) []byte {
		out := []byte("XYZ \x00\x00\x00\x00")
		for _, v := range values {
			out = binary.BigEndian.AppendUint32(out, v)
		}
		return out
	}
	gamma := []byte("curv\x00\x00\x00\x00\x00\x00\x00\x01\x02\x33\x00\x00")
	tags := []struct {
		name string
		data []byte
	}{
		{"desc", append(append([]byte("desc\x00\x00\x00\x00\x00\x00\x00\x10"), Profile.Mark()+"\x00"...), make([]byte, 79)...)},
		{"cprt", []byte("text\x00\x00\x00\x00" + Profile.Mark() + "\x00")},
		{"wtpt", number(0xF351, 0x10000, 0x116CC)},
		{"rXYZ", number(0x6FA2, 0x38F5, 0x390)},
		{"gXYZ", number(0x6299, 0xB785, 0x18DA)},
		{"bXYZ", number(0x24A0, 0xF84, 0xB6CF)},
		{"rTRC", gamma}, {"gTRC", gamma}, {"bTRC", gamma},
		{"mmod", []byte("mmod\x00\x00\x00\x00" + Profile.Mark())},
	}
	header := make([]byte, 128)
	copy(header[8:], []byte{2, 0x10, 0, 0})
	copy(header[12:], "mntrRGB XYZ ")
	copy(header[24:], []byte{7, 0xE8, 0, 5, 0, 6, 0, 7, 0, 8, 0, 9})
	copy(header[36:], "acspAPPL")
	copy(header[48:], "MADE")
	copy(header[68:], []byte{0, 0, 0xF6, 0xD6, 0, 1, 0, 0, 0, 0, 0xD3, 0x2D})
	table := binary.BigEndian.AppendUint32(nil, uint32(len(tags)))
	start := len(header) + 4 + 12*len(tags)
	var body []byte
	for _, tag := range tags {
		table = append(table, tag.name...)
		table = binary.BigEndian.AppendUint32(table, uint32(start+len(body)))
		table = binary.BigEndian.AppendUint32(table, uint32(len(tag.data)))
		body = append(body, tag.data...)
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
	}
	out := append(append(header, table...), body...)
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	return out
}
