// Package findings holds what a redaction did to a string, as a list of
// positions and replacements, and does the same thing again without matching a
// pattern.
//
// A finding never holds the text it matched. Every position is a byte offset
// into the UTF-8 text of one named string, such as the toolOutput of an entry.
package findings

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/peasant-labs/redact"
)

// Digest is a SHA-256.
type Digest [sha256.Size]byte

// String returns the digest as 64 lowercase hex characters.
func (d Digest) String() string { return hex.EncodeToString(d[:]) }

// DigestOf digests a list of values under a domain. Each value has a length
// prefix, so no two different lists share an encoding.
func DigestOf(domain string, values ...string) Digest {
	hash := sha256.New()
	write := func(value string) {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write([]byte(value))
	}
	write(domain)
	for _, value := range values {
		write(value)
	}
	return Digest(hash.Sum(nil))
}

// Span is a range of bytes in a string.
type Span struct{ Offset, Length int }

func (s Span) end() int { return s.Offset + s.Length }

// Finding is one match in one string and what replaces it.
//
// The replacement is Literals[0], then the source text of Captures[0], then
// Literals[1], and so on, so there is one literal more than there are captures.
// The literals come from the rule. A rule that keeps a part of what it matched,
// as a pattern with a capture group does, names that part by its position in
// the source, and the finding does not repeat it.
type Finding struct {
	Span
	Rule     string
	Category redact.Category
	Literals []string
	Captures []Span
}

// ID names the finding within its entry. It depends on the string the finding
// is in, its position and its rule, and on nothing else, so it stays the same
// when the session grows and when the findings are made again.
func (f Finding) ID(field string) string {
	return fmt.Sprintf("%s:%d:%d:%s", field, f.Offset, f.Length, f.Rule)
}

// ParseID reads what ID returned: the string the finding is in, and where.
func ParseID(id string) (field string, at Span, rule string, err error) {
	parts := strings.SplitN(id, ":", 4)
	if len(parts) == 4 {
		var offsetErr, lengthErr error
		at.Offset, offsetErr = strconv.Atoi(parts[1])
		at.Length, lengthErr = strconv.Atoi(parts[2])
		if offsetErr == nil && lengthErr == nil && at.Offset >= 0 && at.Length > 0 && parts[0] != "" && parts[3] != "" {
			return parts[0], at, parts[3], nil
		}
	}
	return "", Span{}, "", fmt.Errorf("%w: a finding is named by its string, offset, length and rule", ErrInvalid)
}

// ErrInvalid says that a list of findings cannot belong to the string or the
// document it came with.
var ErrInvalid = errors.New("the redaction findings are not valid")

func (f Finding) validate(sourceLength int) error {
	if len(f.Literals) != len(f.Captures)+1 {
		return fmt.Errorf("%w: a replacement has %d literals for %d captures", ErrInvalid, len(f.Literals), len(f.Captures))
	}
	for _, span := range append([]Span{f.Span}, f.Captures...) {
		if span.Offset < 0 || span.Length < 0 || span.Offset > sourceLength || span.Length > sourceLength-span.Offset {
			return fmt.Errorf("%w: the range at byte %d of length %d is outside a string of %d bytes", ErrInvalid, span.Offset, span.Length, sourceLength)
		}
	}
	return nil
}

// Compare orders findings as the engine applies them: by position, and the
// longest first at one position.
func Compare(a, b Finding) int {
	return cmp.Or(cmp.Compare(a.Offset, b.Offset), cmp.Compare(b.Length, a.Length))
}

// Apply returns source with every finding replaced, in one pass and with no
// pattern matching. As in the engine, a finding that starts inside one already
// applied is skipped. The list may hold such findings, so that leaving one
// finding out lets the one below it apply.
func Apply(source string, list []Finding) (string, error) {
	if len(list) == 0 {
		return source, nil
	}
	if !slices.IsSortedFunc(list, Compare) {
		list = slices.Clone(list)
		slices.SortStableFunc(list, Compare)
	}
	var out strings.Builder
	out.Grow(len(source))
	cursor := 0
	for _, f := range list {
		if err := f.validate(len(source)); err != nil {
			return "", err
		}
		if f.Offset < cursor {
			continue
		}
		out.WriteString(source[cursor:f.Offset])
		out.WriteString(f.Literals[0])
		for i, capture := range f.Captures {
			out.WriteString(source[capture.Offset:capture.end()])
			out.WriteString(f.Literals[i+1])
		}
		cursor = f.end()
	}
	out.WriteString(source[cursor:])
	return out.String(), nil
}
