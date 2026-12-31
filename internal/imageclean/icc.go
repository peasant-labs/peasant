package imageclean

import "encoding/binary"

const (
	iccHeaderSize = 128
	iccTagSize    = 12
	iccMaxTags    = 256
)

// profileTags are the numbers that turn stored colours into seen colours for
// the profiles screens and cameras use. Every other tag is a text, a maker's
// own data such as a screen's serial number, or a table for printers.
var profileTags = map[string]bool{
	"rXYZ": true, "gXYZ": true, "bXYZ": true, "wtpt": true, "chad": true,
	"rTRC": true, "gTRC": true, "bTRC": true, "kTRC": true, "cicp": true,
}

// parametricCounts is the number of values each parametric curve type has.
var parametricCounts = []int{1, 3, 4, 5, 7}

type profileTag struct {
	name string
	from uint32
	data []byte
}

// cleanProfile rebuilds a colour profile from its numbers, with a fixed date
// and fixed texts. ok is false for a profile that is damaged or that needs
// more than these numbers; the picture is then sent without it.
func cleanProfile(profile []byte) (_ []byte, ok bool) {
	if len(profile) < iccHeaderSize+4 || string(profile[36:40]) != "acsp" {
		return nil, false
	}
	space, link := string(profile[16:20]), string(profile[20:24])
	if link != "XYZ " || space != "RGB " && space != "GRAY" {
		return nil, false
	}
	class := string(profile[12:16])
	if class != "mntr" && class != "scnr" && class != "spac" {
		return nil, false
	}
	version := profile[8]
	if version != 2 && version != 4 {
		return nil, false
	}
	count := binary.BigEndian.Uint32(profile[iccHeaderSize:])
	if count > iccMaxTags || uint64(iccHeaderSize+4)+uint64(count)*iccTagSize > uint64(len(profile)) {
		return nil, false
	}
	have := map[string]bool{}
	tags := profileTexts(version)
	for i := range int(count) {
		entry := profile[iccHeaderSize+4+i*iccTagSize:]
		name := string(entry[:4])
		if !profileTags[name] || have[name] {
			continue
		}
		from, size := binary.BigEndian.Uint32(entry[4:]), binary.BigEndian.Uint32(entry[8:])
		if uint64(from)+uint64(size) > uint64(len(profile)) {
			return nil, false
		}
		data, fits := profileNumbers(profile[from : uint64(from)+uint64(size)])
		if !fits {
			return nil, false
		}
		have[name] = true
		tags = append(tags, profileTag{name: name, from: from, data: data})
	}
	needed := []string{"wtpt", "rXYZ", "gXYZ", "bXYZ", "rTRC", "gTRC", "bTRC"}
	if space == "GRAY" {
		needed = []string{"wtpt", "kTRC"}
	}
	for _, name := range needed {
		if !have[name] {
			return nil, false
		}
	}
	return buildProfile(profile, tags), true
}

// profileNumbers returns a tag's data when it is one of the number types and
// its length is the one its own counts give.
func profileNumbers(data []byte) ([]byte, bool) {
	if len(data) < 12 {
		return nil, false
	}
	size := 0
	switch string(data[:4]) {
	case "XYZ ":
		size = 20
	case "sf32":
		size = 8 + 9*4
	case "cicp":
		size = 12
	case "curv":
		values := binary.BigEndian.Uint32(data[8:])
		if values > uint32(len(data)) {
			return nil, false
		}
		size = 12 + 2*int(values)
	case "para":
		kind := int(binary.BigEndian.Uint16(data[8:]))
		if kind >= len(parametricCounts) {
			return nil, false
		}
		size = 12 + 4*parametricCounts[kind]
	default:
		return nil, false
	}
	if len(data) < size {
		return nil, false
	}
	kept := append([]byte(nil), data[:size]...)
	clear(kept[4:8])
	return kept, true
}

// profileTexts returns the two texts every profile must have, the same ones
// for every image.
func profileTexts(version byte) []profileTag {
	const name, rights = "RGB", "none"
	if version == 4 {
		return []profileTag{{name: "desc", data: profileText(name)}, {name: "cprt", data: profileText(rights)}}
	}
	// The older description has room for two more languages, both empty.
	desc := append([]byte("desc\x00\x00\x00\x00\x00\x00\x00\x04"), name+"\x00"...)
	desc = append(desc, make([]byte, 4+4+2+1+67)...)
	return []profileTag{
		{name: "desc", data: desc},
		{name: "cprt", data: append([]byte("text\x00\x00\x00\x00"), rights+"\x00"...)},
	}
}

func profileText(text string) []byte {
	out := []byte("mluc\x00\x00\x00\x00\x00\x00\x00\x01\x00\x00\x00\x0cenUS")
	out = binary.BigEndian.AppendUint32(out, uint32(2*len(text)))
	out = binary.BigEndian.AppendUint32(out, 28)
	for _, letter := range []byte(text) {
		out = append(out, 0, letter)
	}
	return out
}

func buildProfile(source []byte, tags []profileTag) []byte {
	header := make([]byte, iccHeaderSize)
	copy(header[8:12], source[8:12]) // version
	clear(header[10:12])
	copy(header[12:24], source[12:24]) // class and colour spaces
	copy(header[24:36], []byte{0x07, 0xD0, 0, 1, 0, 1})
	copy(header[36:40], "acsp")
	header[67] = source[67] & 3 // rendering intent
	copy(header[68:80], []byte{0, 0, 0xF6, 0xD6, 0, 1, 0, 0, 0, 0, 0xD3, 0x2D})

	table := binary.BigEndian.AppendUint32(nil, uint32(len(tags)))
	start := iccHeaderSize + 4 + len(tags)*iccTagSize
	var body []byte
	placed := map[uint32]int{}
	for _, tag := range tags {
		at, shared := placed[tag.from]
		if tag.from == 0 || !shared {
			at = start + len(body)
			body = append(body, tag.data...)
			for len(body)%4 != 0 {
				body = append(body, 0)
			}
			if tag.from != 0 {
				placed[tag.from] = at
			}
		}
		table = append(table, tag.name...)
		table = binary.BigEndian.AppendUint32(table, uint32(at))
		table = binary.BigEndian.AppendUint32(table, uint32(len(tag.data)))
	}
	out := append(append(header, table...), body...)
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	return out
}
