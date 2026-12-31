package imageclean

import "encoding/binary"

const (
	webpHeaderSize  = 12
	webpFrameHeader = 16
	webpFlagXMP     = 0x04
	webpFlagExif    = 0x08
	webpFlagProfile = 0x20
)

// cleanWebP keeps the picture, its transparency and its frames, and ends the
// file where the container says it ends.
func cleanWebP(data []byte) ([]byte, int, error) {
	size := uint64(binary.LittleEndian.Uint32(data[4:])) + 8
	if size < webpHeaderSize {
		return nil, cutShort, errDamaged
	}
	cut := size > uint64(len(data))
	if !cut {
		data = data[:size]
	}
	out := append(make([]byte, 0, len(data)), data[:webpHeaderSize]...)
	flagsAt := -1
	seen := map[string]bool{}
	var kept byte
	for at := webpHeaderSize; at < len(data); {
		if at+8 > len(data) {
			if !cut {
				return nil, cutShort, errDamaged
			}
			break
		}
		name, length := string(data[at:at+4]), uint64(binary.LittleEndian.Uint32(data[at+4:]))
		if uint64(at)+8+length > uint64(len(data)) {
			if !cut {
				return nil, cutShort, errDamaged
			}
			if webpPicture(name) || name == "ANMF" {
				if err := checkCutPart(data[at+8:]); err != nil {
					return nil, cutShort, err
				}
				out = append(out, data[at:]...)
			}
			break
		}
		body := data[at+8 : at+8+int(length)]
		at += 8 + int(length+length%2)
		again := seen[name]
		seen[name] = true
		switch {
		case again && (name == "ICCP" || name == "EXIF"):
		case name == "VP8X":
			if length != 10 {
				return nil, cutShort, errDamaged
			}
			flagsAt = len(out) + 8
			out = appendWebPChunk(out, name, body)
		case webpPicture(name), name == "ANIM" && length == 6:
			out = appendWebPChunk(out, name, body)
		case name == "ANMF":
			frame, err := webpFrame(body)
			if err != nil {
				return nil, cutShort, err
			}
			out = appendWebPChunk(out, name, frame)
		case name == "ICCP":
			if profile, ok := cleanProfile(body); ok {
				out = appendWebPChunk(out, name, profile)
				kept |= webpFlagProfile
			}
		case name == "EXIF":
			tiff := body
			if len(body) > 6 && string(body[:4]) == "Exif" {
				tiff = body[6:]
			}
			if value := orientation(tiff); value != 0 {
				out = appendWebPChunk(out, name, orientationOnly(value))
				kept |= webpFlagExif
			}
		}
	}
	if flagsAt >= 0 {
		out[flagsAt] = out[flagsAt]&^(webpFlagXMP|webpFlagExif|webpFlagProfile) | kept
	}
	end := len(data)
	if cut {
		// The container still says how long the whole file was.
		size -= uint64(len(data) - len(out))
		end = cutShort
	} else {
		size = uint64(len(out))
	}
	binary.LittleEndian.PutUint32(out[4:], uint32(size-8))
	return out, end, nil
}

func webpPicture(name string) bool {
	return name == "VP8 " || name == "VP8L" || name == "ALPH"
}

// webpFrame keeps the picture chunks of one frame of a moving picture.
func webpFrame(body []byte) ([]byte, error) {
	if len(body) < webpFrameHeader {
		return nil, errDamaged
	}
	out := append(make([]byte, 0, len(body)), body[:webpFrameHeader]...)
	for at := webpFrameHeader; at < len(body); {
		if at+8 > len(body) {
			return nil, errDamaged
		}
		length := uint64(binary.LittleEndian.Uint32(body[at+4:]))
		if uint64(at)+8+length > uint64(len(body)) {
			return nil, errDamaged
		}
		if name := string(body[at : at+4]); webpPicture(name) {
			out = appendWebPChunk(out, name, body[at+8:at+8+int(length)])
		}
		at += 8 + int(length+length%2)
	}
	return out, nil
}

func appendWebPChunk(out []byte, name string, body []byte) []byte {
	out = binary.LittleEndian.AppendUint32(append(out, name...), uint32(len(body)))
	out = append(out, body...)
	if len(body)%2 != 0 {
		out = append(out, 0)
	}
	return out
}
