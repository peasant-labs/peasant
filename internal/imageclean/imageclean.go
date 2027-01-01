// Package imageclean removes the descriptive data that image files carry, such
// as the place, the camera, the author and comments, from images that are
// written as base64 inside a text or a JSON document.
//
// It is used on the copy of a transcript that leaves the computer. The saved
// transcript is never changed.
//
// The picture itself is not decoded and not compressed again. Each format is
// rebuilt from the parts a viewer needs to draw it, so a part nobody listed is
// left out rather than let through. A rotation is kept, and a colour profile
// keeps its numbers and loses its texts.
package imageclean

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// errDamaged says the bytes do not follow the format, so the descriptive data
// in them cannot be told apart from the picture.
var errDamaged = errors.New("image does not follow its format")

// errUnknownFormat says this package has no reader for the format.
var errUnknownFormat = errors.New("image format is not known")

// cleaner rebuilds one image. end is the number of bytes the image takes. An
// image that was cut short, as in a preview, is rebuilt up to the cut, and end
// is cutShort. The result shares no memory with the input.
type cleaner func(data []byte) (out []byte, end int, err error)

const cutShort = -1

var (
	jpegMagic = []byte{0xFF, markerSOI, 0xFF}
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
)

// otherImageMagic lists formats that are recognised and not cleaned.
var otherImageMagic = [][]byte{
	[]byte("II*\x00"), []byte("MM\x00*"), // TIFF and most raw camera files
	[]byte("\x00\x00\x00\x0cJXL "), []byte("\x00\x00\x00\x0cjP  "), // JPEG XL, JPEG 2000
	{0xFF, 0x4F, 0xFF, 0x51},             // JPEG 2000 without a container
	[]byte("8BPS"),                       // Photoshop
	[]byte("II+\x00"), []byte("MM\x00+"), // BigTIFF
	[]byte("IIRO"), []byte("IIRS"), []byte("MMOR"), // Olympus
	[]byte("IIU\x00"), []byte("FUJIFILMCCD-RAW"), []byte("FOVb"), []byte("\x00MRM"), // Panasonic, Fujifilm, Sigma, Minolta
}

// otherFileMagic lists files that are no images and often hold some. They are
// left as they are: taking one picture out of them would break the file.
var otherFileMagic = [][]byte{
	[]byte("%PDF"), []byte("PK\x03\x04"), []byte("PK\x05\x06"), // PDF; Office files, books and archives
	{0xD0, 0xCF, 0x11, 0xE0}, []byte("{\\rtf"), []byte("%!PS"), // older Office files
	{0x1F, 0x8B}, []byte("BZh"), []byte("7z\xBC\xAF"), {0xFD, '7', 'z', 'X', 'Z'}, {0x28, 0xB5, 0x2F, 0xFD}, []byte("Rar!"),
	[]byte("SQLite format 3"), []byte("\x7fELF"), []byte("MZ"), {0xCF, 0xFA, 0xED, 0xFE}, {0xCA, 0xFE, 0xBA, 0xBE}, []byte("\x00asm"),
	[]byte("ID3"), []byte("OggS"), []byte("fLaC"), {0x1A, 0x45, 0xDF, 0xA3}, []byte("wOFF"), []byte("wOF2"),
}

// otherFile reports whether data starts like a file that is no image.
func otherFile(data []byte) bool {
	for _, magic := range otherFileMagic {
		if bytes.HasPrefix(data, magic) {
			return true
		}
	}
	return false
}

// heifBrands are the ISO media brands that hold still pictures. A video uses
// the same container with another brand.
var heifBrands = [][]byte{
	[]byte("heic"), []byte("heix"), []byte("heim"), []byte("heis"), []byte("hevc"), []byte("hevx"),
	[]byte("hevm"), []byte("hevs"), []byte("heif"), []byte("mif1"), []byte("mif2"), []byte("msf1"), []byte("miaf"),
	[]byte("MiHB"), []byte("MiHE"), []byte("MiHA"), []byte("MiAB"), []byte("avif"), []byte("avis"), []byte("avio"),
	[]byte("avci"), []byte("avcs"), []byte("j2ki"), []byte("crx "),
}

// sniff returns the cleaner for the format data starts with. The second result
// is false when data does not start like an image.
func sniff(data []byte) (cleaner, bool) {
	switch {
	case bytes.HasPrefix(data, jpegMagic):
		return cleanJPEG, true
	case bytes.HasPrefix(data, pngMagic):
		return cleanPNG, true
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return cleanGIF, true
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return cleanWebP, true
	}
	if plainImage(data) {
		return leaveAsIs, true
	}
	for _, magic := range otherImageMagic {
		if bytes.HasPrefix(data, magic) {
			return leaveOut, true
		}
	}
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		for _, brand := range heifBrands {
			if bytes.Equal(data[8:12], brand) {
				return leaveOut, true
			}
		}
	}
	return nil, false
}

// plainImage reports whether data starts like an icon, a cursor or a bitmap.
func plainImage(data []byte) bool {
	const iconEntry, reserved = 6, 9
	if len(data) >= iconEntry && data[0] == 0 && data[1] == 0 && (data[2] == 1 || data[2] == 2) && data[3] == 0 && data[5] == 0 {
		return data[4] > 0 && len(data) > reserved && data[reserved] == 0
	}
	return len(data) >= 10 && bytes.HasPrefix(data, []byte("BM")) && bytes.Equal(data[6:10], make([]byte, 4))
}

// leaveOut is the cleaner of the formats this package cannot read.
func leaveOut([]byte) ([]byte, int, error) { return nil, cutShort, errUnknownFormat }

// leaveAsIs is the cleaner of the formats that have no place for descriptive
// data. An icon can hold a whole PNG, which can have some.
func leaveAsIs(data []byte) ([]byte, int, error) { return data, len(data), checkCutPart(data) }

// Image returns the image without its descriptive data. An image that has none
// comes back with the same bytes.
func Image(data []byte) ([]byte, error) {
	clean, ok := sniff(data)
	if !ok {
		return nil, errUnknownFormat
	}
	out, _, err := clean(data)
	return out, err
}

// describedMarks are the names under which descriptive data is stored.
var describedMarks = [][]byte{
	[]byte("tEXt"), []byte("zTXt"), []byte("iTXt"), []byte("eXIf"), []byte("Exif\x00"),
	[]byte("EXIF"), []byte("XMP "), []byte("ns.adobe.com"), []byte("<x:xmpmeta"),
}

// checkCutPart accepts the last part of an image that was cut short. A wrong
// length looks the same as a cut, and would hide the parts behind it.
func checkCutPart(data []byte) error {
	for _, mark := range describedMarks {
		if bytes.Contains(data, mark) {
			return errDamaged
		}
	}
	return nil
}

const (
	orientationTag    = 0x0112
	orientationFirst  = 2 // 1 is upright and needs no record
	orientationLast   = 8
	exifShort         = 3
	exifEntrySize     = 12
	exifHeaderSize    = 8
	minimalExifLength = 26
)

// orientation reads the rotation from a TIFF block, the body of Exif. It
// returns 0 when there is none, or when it says the picture is upright.
func orientation(tiff []byte) byte {
	if len(tiff) < exifHeaderSize {
		return 0
	}
	var order binary.ByteOrder
	switch string(tiff[:4]) {
	case "II*\x00":
		order = binary.LittleEndian
	case "MM\x00*":
		order = binary.BigEndian
	default:
		return 0
	}
	at := uint64(order.Uint32(tiff[4:]))
	if at+2 > uint64(len(tiff)) {
		return 0
	}
	count := uint64(order.Uint16(tiff[at:]))
	for i := range count {
		start := at + 2 + i*exifEntrySize
		if start+exifEntrySize > uint64(len(tiff)) {
			return 0
		}
		entry := tiff[start : start+exifEntrySize]
		if order.Uint16(entry) != orientationTag {
			continue
		}
		if order.Uint16(entry[2:]) != exifShort || order.Uint32(entry[4:]) != 1 {
			return 0
		}
		if value := order.Uint16(entry[8:]); value >= orientationFirst && value <= orientationLast {
			return byte(value)
		}
		return 0
	}
	return 0
}

// orientationOnly returns a TIFF block that holds the rotation and nothing else.
func orientationOnly(value byte) []byte {
	out := make([]byte, 0, minimalExifLength)
	out = append(out, "MM\x00*\x00\x00\x00\x08\x00\x01"...)
	out = append(out, 0x01, 0x12, 0, exifShort, 0, 0, 0, 1, 0, value, 0, 0)
	return append(out, 0, 0, 0, 0)
}
