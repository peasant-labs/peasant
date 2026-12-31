package findings

import "slices"

// Compose returns findings on source that do in one pass what two lists do one
// after the other: first on source, then second on the result of first.
//
// Where a finding of the second list touches text that the first list wrote,
// the two become one finding over the source text of both, under the rule of
// the second. The parts of the first replacement that the second leaves alone
// stay in the replacement. A finding of the first list that is covered this way
// stays in the result below the one that covers it. Only findings of the second
// list that apply are kept.
func Compose(source string, first, second []Finding) ([]Finding, error) {
	written, err := writtenPieces(source, first)
	if err != nil {
		return nil, err
	}
	var composed []Finding
	cursor := 0
	for _, f := range second {
		if err := f.validate(written.length); err != nil {
			return nil, err
		}
		if f.Offset < cursor {
			continue
		}
		cursor = f.end()
		start, before := written.sourceStart(f.Offset)
		end, after := written.sourceEnd(f.end())
		var replacement Replacement
		replacement.add(before)
		replacement.Literal(f.Literals[0])
		for i, capture := range f.Captures {
			replacement.add(written.cut(capture.Offset, capture.end()))
			replacement.Literal(f.Literals[i+1])
		}
		replacement.add(after)
		literals, captures := replacement.Parts()
		composed = append(composed, Finding{
			Span: Span{Offset: start, Length: end - start}, Rule: f.Rule, Category: f.Category,
			Literals: literals, Captures: captures,
		})
	}
	// At equal positions the covering finding goes first, so it is the one that
	// applies.
	composed = append(composed, first...)
	slices.SortStableFunc(composed, Compare)
	return composed, nil
}

// piece is a part of a written text: a range of the source, or literal text.
type piece struct {
	at      int // offset in the written text
	literal string
	kept    Span
	// finding is the source range of the finding that wrote the piece, and
	// wrote the range of the written text it filled. Both are unset for text
	// that no finding touched.
	finding *Span
	wrote   Span
}

func (p piece) length() int {
	if p.literal != "" {
		return len(p.literal)
	}
	return p.kept.Length
}

type pieces struct {
	list   []piece
	length int
}

func (w *pieces) add(p piece) {
	p.at = w.length
	w.length += p.length()
	w.list = append(w.list, p)
}

// writtenPieces lists what Apply writes, by where each part comes from.
func writtenPieces(source string, list []Finding) (pieces, error) {
	var w pieces
	cursor := 0
	for _, f := range list {
		if err := f.validate(len(source)); err != nil {
			return pieces{}, err
		}
		if f.Offset < cursor {
			continue
		}
		w.add(piece{kept: Span{cursor, f.Offset - cursor}})
		firstPiece, start := len(w.list), w.length
		covered := f.Span
		w.add(piece{literal: f.Literals[0], finding: &covered})
		for i, capture := range f.Captures {
			w.add(piece{kept: capture, finding: &covered})
			w.add(piece{literal: f.Literals[i+1], finding: &covered})
		}
		for i := firstPiece; i < len(w.list); i++ {
			w.list[i].wrote = Span{start, w.length - start}
		}
		cursor = f.end()
	}
	w.add(piece{kept: Span{cursor, len(source) - cursor}})
	return w, nil
}

// sourceStart maps the start of a range in the written text to the source. A
// range that starts inside what a finding wrote starts where that finding does,
// and before holds what the finding wrote ahead of the range.
func (w pieces) sourceStart(offset int) (start int, before []piece) {
	for _, p := range w.list {
		if offset >= p.at+p.length() {
			continue
		}
		if p.finding == nil {
			return p.kept.Offset + offset - p.at, nil
		}
		return p.finding.Offset, w.cut(p.wrote.Offset, offset)
	}
	return w.list[len(w.list)-1].kept.end(), nil
}

// sourceEnd is sourceStart for the end of a range.
func (w pieces) sourceEnd(offset int) (end int, after []piece) {
	for _, p := range slices.Backward(w.list) {
		if offset <= p.at {
			continue
		}
		if p.finding == nil {
			return p.kept.Offset + offset - p.at, nil
		}
		return p.finding.end(), w.cut(offset, p.wrote.end())
	}
	return w.list[0].kept.Offset, nil
}

// cut returns the pieces of one range of the written text.
func (w pieces) cut(from, to int) []piece {
	var out []piece
	for _, p := range w.list {
		start, end := max(from, p.at)-p.at, min(to, p.at+p.length())-p.at
		if start >= end {
			continue
		}
		if p.literal != "" {
			p.literal = p.literal[start:end]
		} else {
			p.kept = Span{p.kept.Offset + start, end - start}
		}
		out = append(out, p)
	}
	return out
}

// Replacement joins literal text and ranges of the source into the Literals and
// Captures of a finding. The zero value is empty.
type Replacement struct {
	literals []string
	captures []Span
}

// Literal adds text that comes from a rule.
func (r *Replacement) Literal(text string) {
	if len(r.literals) == 0 {
		r.literals = []string{""}
	}
	r.literals[len(r.literals)-1] += text
}

// Capture adds a range of the source. Two ranges that touch become one.
func (r *Replacement) Capture(offset, length int) {
	r.Literal("")
	if length == 0 {
		return
	}
	if last := len(r.captures) - 1; last >= 0 && r.literals[last+1] == "" && r.captures[last].end() == offset {
		r.captures[last].Length += length
		return
	}
	r.captures = append(r.captures, Span{offset, length})
	r.literals = append(r.literals, "")
}

// Parts returns the Literals and Captures of the finding.
func (r *Replacement) Parts() ([]string, []Span) {
	r.Literal("")
	return r.literals, r.captures
}

func (r *Replacement) add(list []piece) {
	for _, p := range list {
		if p.literal != "" {
			r.Literal(p.literal)
		} else {
			r.Capture(p.kept.Offset, p.kept.Length)
		}
	}
}
