package kit

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// FrameMinSize is the smallest outer size a Frame can draw its title, one row
// of content and its footer into. Below it Frame renders one clipped line.
var FrameMinSize = Size{Width: 4, Height: 3}

const (
	// frameRoomyHeight is the shortest window with an empty row under the title
	// and above the footer, and frameTallHeight the shortest with rows to spare
	// above the title.
	frameRoomyHeight = 14
	frameTallHeight  = 28
	// hintGap is the space between two key hints, and tightHintGap that of a
	// window too narrow for it.
	hintGap      = 4
	tightHintGap = 2
)

// Frame lays out one full page: a title, the content, and a row of key hints,
// with air around them and no lines. It is the ONE place page-chrome accounting
// lives. A caller sets Frame's OUTER size (the region the terminal gives it)
// with [Frame.SetSize]; Frame takes its margins, title, and footer off exactly
// once and exposes the remaining INNER content size via
// [Frame.InnerWidth]/[Frame.InnerHeight]. Every child component is sized from
// those inner values and never subtracts a margin itself.
//
// Frame renders whatever content string it is handed via [Frame.SetContent]
// (typically a child component's View()). It does not own the child; it owns
// the page around it.
type Frame struct {
	theme   theme.Theme
	title   string
	hints   []string
	content string

	// outerWidth/outerHeight are the full region the frame occupies.
	outerWidth  int
	outerHeight int
}

// NewFrame builds a Frame over theme t. Title and hints are optional.
func NewFrame(t theme.Theme) Frame { return Frame{theme: t} }

// WithTitle returns a copy of f with its title set.
func (f Frame) WithTitle(title string) Frame {
	f.title = title
	return f
}

// WithHints returns a copy of f with its row of key hints, the most important
// one first. Hints that don't fit are left out whole, from the end, so no hint
// is ever cut; put the key that shows the others early.
func (f Frame) WithHints(hints []string) Frame {
	f.hints = hints
	return f
}

// SetContent sets the body string Frame draws. The content is expected to
// already be sized to InnerWidth x InnerHeight (Frame clips and pads
// defensively, but sizing is the child's job via the inner size Frame reports).
func (f *Frame) SetContent(content string) { f.content = content }

// SetSize sets Frame's OUTER width and height (the region the terminal gave
// it). This is the only size a caller sets on a Frame; children are sized
// from InnerWidth/InnerHeight.
func (f *Frame) SetSize(width, height int) {
	f.outerWidth, f.outerHeight = max(width, 0), max(height, 0)
}

// SetSize on a Frame satisfies Sizeable, but note the semantics differ from
// every other component: Frame receives its OUTER size and hands INNER sizes
// down. That asymmetry is the whole point of the type.
var _ Sizeable = (*Frame)(nil)

// frameRows is where the page's rows go, from the top.
type frameRows struct{ top, title, afterTitle, beforeHints, hints, bottom int }

func (f Frame) rows() frameRows {
	r := frameRows{title: 1, hints: 1}
	if f.title == "" {
		r.title = 0
	}
	if f.outerHeight >= frameRoomyHeight {
		r.afterTitle, r.beforeHints = r.title, 1
	}
	if f.outerHeight >= frameTallHeight {
		r.top = min((f.outerHeight-26)/2, 5)
		r.bottom = r.top / 2
	}
	return r
}

func (r frameRows) sum() int {
	return r.top + r.title + r.afterTitle + r.beforeHints + r.hints + r.bottom
}

// margin is the empty columns on each side.
func (f Frame) margin() int {
	if f.outerWidth <= 84 {
		return 1
	}
	return 3
}

// InnerWidth is the content width a child should be sized to. It is always
// >= 0; a frame too narrow for any content reports 0 and relies on the
// child's truncation-safe fallback.
func (f Frame) InnerWidth() int {
	return max(f.outerWidth-2*f.margin(), 0)
}

// InnerHeight is the content height a child should be sized to.
func (f Frame) InnerHeight() int { return max(f.outerHeight-f.rows().sum(), 0) }

// View renders the page, every cell painted. Below FrameMinSize it returns a
// truncation-safe fallback, a single clipped line.
func (f Frame) View() string {
	styles := f.theme.Styles()
	if !FrameMinSize.fitsWithin(f.outerWidth, f.outerHeight) {
		if f.outerWidth <= 0 {
			return ""
		}
		label := f.title
		if label == "" {
			label = f.content
		}
		return styles.Muted.Render(truncateLine(label, f.outerWidth))
	}

	rows, inner := f.rows(), f.InnerWidth()
	panel := NewPanel(f.theme)
	panel.SetSize(f.outerWidth, f.outerHeight)
	put := func(line string) { panel.Rendered(Indent(f.margin()) + line) }
	blank := func(count int) {
		for range count {
			panel.Blank()
		}
	}
	blank(rows.top)
	if rows.title > 0 {
		put(fitRenderedLine(styles.Base, styles.Header.Render(truncateLine(f.title, inner)), inner))
	}
	blank(rows.afterTitle)
	content := strings.Split(f.content, "\n")
	for i := range f.InnerHeight() {
		line := ""
		if i < len(content) {
			line = content[i]
		}
		put(fitRenderedLine(styles.Base, line, inner))
	}
	blank(rows.beforeHints)
	put(f.hintRow(inner))
	blank(rows.bottom)
	return panel.View()
}

// hintRow joins the hints that fit.
func (f Frame) hintRow(width int) string {
	for _, gap := range []int{hintGap, tightHintGap} {
		if row := strings.Join(f.hints, Indent(gap)); lipgloss.Width(row) <= width {
			return row
		}
	}
	for count := len(f.hints) - 1; count > 0; count-- {
		if row := strings.Join(f.hints[:count], Indent(tightHintGap)); lipgloss.Width(row) <= width {
			return row
		}
	}
	return ""
}
