package imageclean

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"io"
	"math"
)

const (
	pngChunkFrame   = 12 // length, name and checksum
	pngProfileMax   = 4 << 20
	pngProfileChunk = "iCCP"
	pngExifChunk    = "eXIf"
)

// pngPicture are the chunks that hold the picture, also a moving one. Without
// one of them nothing can be drawn.
var pngPicture = map[string]bool{"IHDR": true, "PLTE": true, "IDAT": true, "IEND": true, "fdAT": true}

// pngLengths are the other chunks that change how the picture is drawn, with
// the longest each can be. None of them can hold a text.
var pngLengths = map[string]int{
	"tRNS": 256, "gAMA": 4, "cHRM": 32, "sRGB": 1, "cICP": 4, "mDCV": 24, "cLLI": 8,
	"sBIT": 4, "bKGD": 6, "pHYs": 9, "acTL": 8, "fcTL": 26,
}

// cleanPNG keeps the chunks that draw the picture and ends the file at the end
// chunk.
func cleanPNG(data []byte) ([]byte, int, error) {
	out := make([]byte, 0, len(data))
	out = append(out, pngMagic...)
	at := len(pngMagic)
	seen := map[string]bool{}
	for at < len(data) {
		if at+8 > len(data) {
			return append(out, data[at:]...), cutShort, nil
		}
		length, name := binary.BigEndian.Uint32(data[at:]), string(data[at+4:at+8])
		if length > math.MaxInt32 || !pngName(name) {
			return nil, cutShort, errDamaged
		}
		body := data[at+8:]
		if uint64(length)+4 > uint64(len(body)) {
			if !pngPicture[name] {
				return out, cutShort, nil
			}
			if err := checkCutPart(body); err != nil {
				return nil, cutShort, err
			}
			return append(out, data[at:]...), cutShort, nil
		}
		end := at + pngChunkFrame + int(length)
		// A viewer uses the first of these. The others are not worth reading.
		again := seen[name]
		seen[name] = true
		body = body[:length]
		switch {
		case name == "IHDR" && length != 13, name == "PLTE" && length > 768, name == "IEND" && length != 0:
			return nil, cutShort, errDamaged
		case pngPicture[name]:
			out = append(out, data[at:end]...)
			if name == "IEND" {
				return out, end, nil
			}
		case again && (name == pngExifChunk || name == pngProfileChunk):
		case name == pngExifChunk:
			if value := orientation(body); value != 0 {
				out = appendPNGChunk(out, name, orientationOnly(value))
			}
		case name == pngProfileChunk:
			if profile, ok := pngProfile(body); ok {
				out = appendPNGChunk(out, name, profile)
			}
		case pngLengths[name] > 0:
			if int(length) <= pngLengths[name] {
				out = append(out, data[at:end]...)
			}
		case name[0] >= 'A' && name[0] <= 'Z':
			// A capital says the picture cannot be drawn without it.
			return nil, cutShort, errDamaged
		}
		at = end
	}
	return out, cutShort, nil
}

func pngName(name string) bool {
	for i := range len(name) {
		if letter := name[i] | 0x20; letter < 'a' || letter > 'z' {
			return false
		}
	}
	return true
}

func appendPNGChunk(out []byte, name string, body []byte) []byte {
	out = binary.BigEndian.AppendUint32(out, uint32(len(body)))
	start := len(out)
	out = append(append(out, name...), body...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[start:]))
}

// pngProfile returns the colour profile chunk with the profile's numbers only.
// It is stored without compression, so the bytes do not depend on the version
// of the compressor.
func pngProfile(body []byte) ([]byte, bool) {
	name := bytes.IndexByte(body, 0)
	if name < 0 || name+2 > len(body) || body[name+1] != 0 {
		return nil, false
	}
	reader, err := zlib.NewReader(bytes.NewReader(body[name+2:]))
	if err != nil {
		return nil, false
	}
	profile, err := io.ReadAll(io.LimitReader(reader, pngProfileMax+1))
	if err != nil || len(profile) > pngProfileMax {
		return nil, false
	}
	cleaned, ok := cleanProfile(profile)
	if !ok {
		return nil, false
	}
	packed := bytes.NewBufferString("icc\x00\x00")
	writer, err := zlib.NewWriterLevel(packed, zlib.NoCompression)
	if err != nil {
		return nil, false
	}
	if _, err := writer.Write(cleaned); err != nil {
		return nil, false
	}
	if err := writer.Close(); err != nil {
		return nil, false
	}
	return packed.Bytes(), true
}
