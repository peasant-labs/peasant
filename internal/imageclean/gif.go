package imageclean

import "bytes"

const (
	gifHeaderSize  = 13
	gifImage       = 0x2C
	gifExtension   = 0x21
	gifTrailer     = 0x3B
	gifControl     = 0xF9
	gifApplication = 0xFF
)

// cleanGIF keeps the frames, their timing and the repeat count, and ends the
// file at the end mark. Comments and other applications' data are left out.
func cleanGIF(data []byte) ([]byte, int, error) {
	if len(data) < gifHeaderSize {
		return append([]byte(nil), data...), cutShort, nil
	}
	at := gifHeaderSize + gifColours(data[10])
	if at >= len(data) {
		return append([]byte(nil), data...), cutShort, nil
	}
	out := append(make([]byte, 0, len(data)), data[:at]...)
	for at < len(data) {
		start := at
		switch data[at] {
		case gifTrailer:
			return append(out, gifTrailer), at + 1, nil
		case gifImage:
			if at+10 > len(data) {
				return append(out, data[start:]...), cutShort, nil
			}
			at += 10 + gifColours(data[at+9]) + 1
			end, whole := gifBlocks(data, at)
			if !whole {
				return append(out, data[start:]...), cutShort, nil
			}
			out, at = append(out, data[start:end]...), end
		case gifExtension:
			if at+2 > len(data) {
				return out, cutShort, nil
			}
			kind := data[at+1]
			end, whole := gifBlocks(data, at+2)
			if !whole {
				return out, cutShort, nil
			}
			block := data[start:end]
			switch {
			case kind == gifControl && len(block) == 8, kind == gifApplication && gifRepeat(block):
				out = append(out, block...)
			}
			at = end
		default:
			return nil, cutShort, errDamaged
		}
	}
	return out, cutShort, nil
}

// gifColours is the size of the colour table a flags byte announces.
func gifColours(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 3 << (flags&7 + 1)
}

// gifBlocks returns the end of the list of blocks that starts at at.
func gifBlocks(data []byte, at int) (end int, whole bool) {
	for at < len(data) {
		size := int(data[at])
		at += size + 1
		if size == 0 {
			return at, true
		}
	}
	return len(data), false
}

// gifRepeat reports whether an application block is exactly a repeat count.
func gifRepeat(block []byte) bool {
	const nameEnd, size = 14, 19
	if len(block) != size || block[nameEnd] != 3 || block[nameEnd+1] != 1 {
		return false
	}
	name := block[2:nameEnd]
	return bytes.Equal(name, []byte("\x0bNETSCAPE2.0")) || bytes.Equal(name, []byte("\x0bANIMEXTS1.0"))
}
