package imageclean

import (
	"bytes"
	"encoding/binary"
)

const (
	markerSOI   = 0xD8
	markerEOI   = 0xD9
	markerSOS   = 0xDA
	markerDQT   = 0xDB
	markerDNL   = 0xDC
	markerDRI   = 0xDD
	markerDHT   = 0xC4
	markerDAC   = 0xCC
	markerCOM   = 0xFE
	markerAPP0  = 0xE0
	markerAPP1  = 0xE1
	markerAPP2  = 0xE2
	markerAPP14 = 0xEE
	markerAPP15 = 0xEF

	jfifLength  = 14
	adobeLength = 12
	// iccChunkMax is what one segment can hold of a colour profile.
	iccChunkMax = 65519
)

var (
	jfifName  = []byte("JFIF\x00")
	exifName  = []byte("Exif\x00")
	adobeName = []byte("Adobe")
	iccName   = []byte("ICC_PROFILE\x00")
)

// cleanJPEG keeps the tables, the frame and the scans, and ends the file at the
// end marker. Of the application segments it keeps the pixel density without
// its thumbnail, the Adobe colour transform, the rotation, and the numbers of
// the colour profile.
func cleanJPEG(data []byte) ([]byte, int, error) {
	profile, usable := jpegProfile(data)
	out := make([]byte, 0, len(data))
	out = append(out, 0xFF, markerSOI)
	var wroteExif, wroteProfile bool
	at := 2
	for {
		if at >= len(data) {
			return out, cutShort, nil
		}
		if data[at] != 0xFF {
			return nil, cutShort, errDamaged
		}
		start := at
		for at < len(data) && data[at] == 0xFF {
			at++
		}
		if at >= len(data) {
			return append(out, data[start:]...), cutShort, nil
		}
		marker := data[at]
		at++
		if marker == markerEOI {
			return append(out, 0xFF, markerEOI), at, nil
		}
		described := marker >= markerAPP0 && marker <= markerAPP15 || marker == markerCOM
		if !described && !jpegPictureMarker(marker) {
			return nil, cutShort, errDamaged
		}
		body, next, whole, err := jpegSegment(data, at)
		if err != nil {
			return nil, cutShort, err
		}
		if !whole {
			if described {
				return out, cutShort, nil
			}
			if err := checkCutPart(data[start:]); err != nil {
				return nil, cutShort, err
			}
			return append(out, data[start:]...), cutShort, nil
		}
		at = next
		switch {
		case marker == markerAPP0 && bytes.HasPrefix(body, jfifName) && len(body) >= jfifLength:
			kept := append([]byte(nil), body[:jfifLength]...)
			kept[jfifLength-2], kept[jfifLength-1] = 0, 0
			out = appendJPEGSegment(out, marker, kept)
		case marker == markerAPP14 && bytes.HasPrefix(body, adobeName) && len(body) >= adobeLength:
			out = appendJPEGSegment(out, marker, body[:adobeLength])
		case marker == markerAPP1 && len(body) > len(exifName) && bytes.HasPrefix(body, exifName):
			if value := orientation(body[len(exifName)+1:]); value != 0 && !wroteExif {
				out = appendJPEGSegment(out, marker, append([]byte("Exif\x00\x00"), orientationOnly(value)...))
				wroteExif = true
			}
		case marker == markerAPP2 && bytes.HasPrefix(body, iccName):
			if usable && !wroteProfile {
				out = appendJPEGSegment(out, marker, append(append([]byte(nil), iccName...), append([]byte{1, 1}, profile...)...))
				wroteProfile = true
			}
		case described:
			// Everything else in an application segment or a comment
			// describes the picture and does not draw it.
		default:
			if !jpegTableFits(marker, body) {
				return nil, cutShort, errDamaged
			}
			out = appendJPEGSegment(out, marker, body)
			if marker == markerSOS {
				end := jpegScanEnd(data, at)
				out = append(out, data[at:end]...)
				at = end
			}
		}
	}
}

func jpegPictureMarker(marker byte) bool {
	switch marker {
	case markerSOS, markerDQT, markerDNL, markerDRI, markerDHT, markerDAC:
		return true
	case 0xC8: // reserved
		return false
	}
	return marker >= 0xC0 && marker <= 0xCF // the frame headers
}

// jpegSegment returns the body of the segment whose length starts at at. whole
// is false when the data ends before the segment does.
func jpegSegment(data []byte, at int) (body []byte, next int, whole bool, err error) {
	if at+2 > len(data) {
		return nil, 0, false, nil
	}
	length := int(binary.BigEndian.Uint16(data[at:]))
	if length < 2 {
		return nil, 0, false, errDamaged
	}
	if at+length > len(data) {
		return nil, 0, false, nil
	}
	return data[at+2 : at+length], at + length, true, nil
}

func appendJPEGSegment(out []byte, marker byte, body []byte) []byte {
	out = append(out, 0xFF, marker)
	out = binary.BigEndian.AppendUint16(out, uint16(len(body)+2))
	return append(out, body...)
}

// jpegTableFits reports whether a drawing segment has exactly the length its
// own counts give, so nothing else travels behind them.
func jpegTableFits(marker byte, body []byte) bool {
	switch marker {
	case markerDRI, markerDNL:
		return len(body) == 2
	case markerDAC:
		return len(body)%2 == 0 && len(body) <= 64
	case markerDQT:
		for len(body) > 0 {
			size := 1 + 64
			if body[0]>>4 != 0 {
				size += 64
			}
			if len(body) < size {
				return false
			}
			body = body[size:]
		}
		return true
	case markerDHT:
		for len(body) > 0 {
			if len(body) < 17 {
				return false
			}
			size := 17
			for _, count := range body[1:17] {
				size += int(count)
			}
			if len(body) < size {
				return false
			}
			body = body[size:]
		}
		return true
	case markerSOS:
		return len(body) >= 1 && len(body) == 4+2*int(body[0])
	default:
		return len(body) >= 6 && len(body) == 6+3*int(body[5])
	}
}

// jpegScanEnd returns where the compressed data that starts at at ends: at the
// next marker that is not a restart, or at the end of the data.
func jpegScanEnd(data []byte, at int) int {
	for {
		step := bytes.IndexByte(data[at:], 0xFF)
		if step < 0 {
			return len(data)
		}
		at += step
		next := at + 1
		for next < len(data) && data[next] == 0xFF {
			next++
		}
		if next >= len(data) {
			return len(data)
		}
		if code := data[next]; code != 0 && (code < 0xD0 || code > 0xD7) {
			return at
		}
		at = next + 1
	}
}

// jpegProfile joins the colour profile from its segments and returns its
// numbers. ok is false when there is none to keep.
func jpegProfile(data []byte) (profile []byte, ok bool) {
	var joined []byte
	for at := 2; at+1 < len(data) && data[at] == 0xFF; {
		marker := data[at+1]
		if marker == 0xFF {
			at++
			continue
		}
		if marker == markerSOS || marker == markerEOI {
			break
		}
		body, next, whole, err := jpegSegment(data, at+2)
		if err != nil || !whole {
			break
		}
		if marker == markerAPP2 && bytes.HasPrefix(body, iccName) && len(body) >= len(iccName)+2 {
			joined = append(joined, body[len(iccName)+2:]...)
		}
		at = next
	}
	profile, ok = cleanProfile(joined)
	return profile, ok && len(profile) <= iccChunkMax
}
