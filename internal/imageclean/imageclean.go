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

// cleaner rebuilds one image. An image that was cut short, as in a preview, is
// rebuilt up to the cut, and whole is false. The result shares no memory with
// the input.
type cleaner func(data []byte) (out []byte, whole bool, err error)

var (
	jpegMagic = []byte{0xFF, markerSOI, 0xFF}
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
)

// otherImageMagic lists formats that are recognised and not cleaned.
var otherImageMagic = [][]byte{
	[]byte("II*\x00"), []byte("MM\x00*"), // TIFF and most raw camera files
	[]byte("\x00\x00\x00\x0cJXL "), []byte("\x00\x00\x00\x0cjP  "), // JPEG XL, JPEG 2000
	[]byte("8BPS"), // Photoshop
}

// heifBrands are the ISO media brands that hold still pictures. A video uses
// the same container with another brand.
var heifBrands = [][]byte{
	[]byte("heic"), []byte("heix"), []byte("heim"), []byte("heis"), []byte("hevc"), []byte("hevx"),
	[]byte("mif1"), []byte("msf1"), []byte("avif"), []byte("avis"), []byte("crx "),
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

// leaveOut is the cleaner of the formats this package cannot read.
func leaveOut([]byte) ([]byte, bool, error) { return nil, false, errUnknownFormat }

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
