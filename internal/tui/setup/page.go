package setup

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// MinWidth and MinHeight are the smallest window every setup screen fits in.
const (
	MinWidth  = 60
	MinHeight = 20
)

const (
	// maxContent is the widest the page gets; a wider window gets margins.
	maxContent = 108
	// valueColumn is where a setting's value starts, counted from its label.
	valueColumn = 28
	indent      = 2
)

// look is the closed set of text roles setup draws with, over the theme.
type look struct {
	strong, ink, ink2, ink3, ink4 lipgloss.Style
	amber, amberStrong            lipgloss.Style
	done, danger, rule            lipgloss.Style
	link, current                 lipgloss.Style
	harness                       map[defaults.Harness]lipgloss.Style
}

func newLook(t theme.Theme) look {
	fg := func(pair theme.ColorPair) lipgloss.Style { return lipgloss.NewStyle().Foreground(t.Color(pair)) }
	p := t.Palette
	return look{
		strong: fg(p.InkStrong).Bold(true), ink: fg(p.Ink), ink2: fg(p.Ink2), ink3: fg(p.Ink3), ink4: fg(p.Ink4),
		amber: fg(p.Amber), amberStrong: fg(p.AmberBright).Bold(true),
		done: fg(p.Success), danger: fg(p.Danger), rule: fg(p.Ink5),
		link: fg(p.InkStrong).Underline(true), current: fg(p.AmberBright).Bold(true).Underline(true),
		// Fairtrade's provider accents.
		harness: map[defaults.Harness]lipgloss.Style{
			defaults.HarnessClaudeCode: fg(p.Amber), defaults.HarnessCursor: fg(p.Clay),
			defaults.HarnessCodex: fg(p.Olive), defaults.HarnessOpenCode: fg(p.Mauve),
			defaults.HarnessGeminiCLI: fg(p.Teal),
		},
	}
}

func (l look) of(harness defaults.Harness) lipgloss.Style {
	if style, ok := l.harness[harness]; ok {
		return style
	}
	return l.ink2
}

// line is one row of a page's body. A gap is an empty row: the page gives up
// gaps, the wide ones first, before it scrolls.
type line struct {
	text  string
	gap   gapSize
	focus bool
	// bleed rows start at the window's own edge and may use its full width.
	bleed bool
}

type gapSize uint8

const (
	gapNone gapSize = iota
	gapNeeded
	gapSpare
)

type body struct {
	width int
	lines []line
}

func (b *body) add(text string) { b.lines = append(b.lines, line{text: text}) }

// gap adds one empty row that stays as long as possible.
func (b *body) gap() { b.lines = append(b.lines, line{gap: gapNeeded}) }

// wideGap adds two, the second of which goes first when rows are short.
func (b *body) wideGap() { b.lines = append(b.lines, line{gap: gapNeeded}, line{gap: gapSpare}) }

// text adds words in one style, broken at the page's width.
func (b *body) text(style lipgloss.Style, column int, words string) {
	for _, part := range strings.Split(ansi.Wrap(words, max(b.width-column, 1), ""), "\n") {
		b.add(kit.Indent(column) + style.Render(part))
	}
}

// fit returns exactly height rows. Gaps go first, then the rows furthest from
// the one in focus.
func (b body) fit(height int) []line {
	rows := b.lines
	for _, size := range []gapSize{gapSpare, gapNeeded} {
		for over := len(rows) - height; over > 0; over-- {
			at := -1
			for i := len(rows) - 1; i >= 0; i-- {
				if rows[i].gap == size {
					at = i
					break
				}
			}
			if at < 0 {
				break
			}
			rows = append(append([]line(nil), rows[:at]...), rows[at+1:]...)
		}
	}
	if len(rows) > height {
		focus := 0
		for i, row := range rows {
			if row.focus {
				focus = i
			}
		}
		start := min(max(focus-height/2, 0), len(rows)-height)
		rows = rows[start : start+height]
	}
	for len(rows) < height {
		rows = append(rows, line{})
	}
	return rows
}

// hint is one key and what it does here. The key comes from the shared key map,
// so the page never names a key that does something else.
type hint struct {
	action keymap.ActionID
	label  string
	// state is a value after the label, such as on.
	state string
}

func (l look) hints(keys keymap.Keymap, hints []hint) string {
	parts := make([]string, 0, len(hints))
	for _, h := range hints {
		part := l.ink2.Bold(true).Render(keys[h.action].Help().Key) + l.ink4.Render(" "+h.label)
		if h.state != "" {
			part += l.ink4.Render(": ") + l.done.Bold(true).Render(h.state)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, kit.Indent(4))
}

// railState is where one of the three steps stands.
type railState uint8

const (
	railTodo railState = iota
	railActive
	railDone
)

type railStep struct {
	title string
	state railState
}

// rail draws the three steps in two rows: a rule and the step's name. Done
// steps have a check as well as their colour.
func (l look) rail(steps []railStep, width int) [2]string {
	var rules, names strings.Builder
	columns := railColumns(steps, width)
	// The tick follows the name, or takes the number's place on every step when
	// one has no room for both.
	room := true
	for i, step := range steps {
		room = room && lipgloss.Width(step.title)+5 <= columns[i]
	}
	for i, step := range steps {
		if i > 0 {
			rules.WriteString(kit.Indent(1))
			names.WriteString(kit.Indent(1))
		}
		glyph, style, nameStyle := "─", l.rule, l.ink4
		name := fmt.Sprintf("%d. %s", i+1, step.title)
		switch step.state {
		case railActive:
			glyph, style, nameStyle = "━", l.amber, l.strong
		case railDone:
			style, nameStyle = l.done, l.done
			if room {
				name += " ✓"
			} else {
				name = "✓ " + step.title
			}
		}
		rules.WriteString(style.Render(strings.Repeat(glyph, columns[i])))
		names.WriteString(nameStyle.Render(kit.FitCell(name, columns[i])))
	}
	return [2]string{rules.String(), names.String()}
}

// railColumns shares the width equally, or by the length of the names when an
// equal share would cut one.
func railColumns(steps []railStep, width int) []int {
	free := width - (len(steps) - 1)
	columns := make([]int, len(steps))
	equal := true
	for i, step := range steps {
		columns[i] = free / len(steps)
		equal = equal && columns[i] >= lipgloss.Width(step.title)+3
	}
	if equal {
		columns[len(columns)-1] += free % len(steps)
		return columns
	}
	used := 0
	for i, step := range steps {
		columns[i] = lipgloss.Width(step.title) + 3
		used += columns[i]
	}
	columns[len(columns)-1] += max(free-used, 0)
	return columns
}

// page is one screen before it is laid out.
type page struct {
	rail []railStep
	body body
	// keys are rows of key hints above the last row.
	keys        [][]hint
	left, right []hint
}

// geometry is where a page's parts go in the window.
type geometry struct {
	width, height   int
	margin, content int
	top, afterRail  int
}

func layout(width, height int) geometry {
	g := geometry{width: width, height: height, margin: 1, afterRail: 1}
	if width > 84 {
		g.margin = max(2, (width-maxContent)/2)
	}
	g.content = max(min(maxContent, width-2*g.margin), 1)
	if height >= 28 {
		g.afterRail = 2
		g.top = min((height-26)/2, 5)
	}
	return g
}

// bodyHeight is the rows left for the body.
func (g geometry) bodyHeight(keyRows int) int {
	const railRows, footerRows, gapBeforeFooter = 2, 1, 1
	if keyRows > 0 {
		keyRows++
	}
	bottom := g.top / 2
	return max(g.height-g.top-railRows-g.afterRail-keyRows-gapBeforeFooter-footerRows-bottom, 1)
}

// render lays the page out over the whole window, every cell painted.
func (l look) render(t theme.Theme, keys keymap.Keymap, g geometry, p page) string {
	panel := kit.NewPanel(t)
	panel.SetSize(g.width, g.height)
	put := func(text string) { panel.Rendered(kit.Indent(g.margin) + text) }
	for range g.top {
		panel.Blank()
	}
	if len(p.rail) > 0 {
		rail := l.rail(p.rail, g.content)
		put(rail[0])
		put(rail[1])
	} else {
		panel.Blank()
		panel.Blank()
	}
	for range g.afterRail {
		panel.Blank()
	}
	for _, row := range p.body.fit(g.bodyHeight(len(p.keys))) {
		if row.bleed {
			panel.Rendered(row.text)
			continue
		}
		put(row.text)
	}
	if len(p.keys) > 0 {
		panel.Blank()
		for _, row := range p.keys {
			put(l.hints(keys, row))
		}
	}
	panel.Blank()
	left, right := l.hints(keys, p.left), l.hints(keys, p.right)
	space := max(g.content-lipgloss.Width(left)-lipgloss.Width(right), 1)
	put(left + kit.Indent(space) + right)
	return panel.View()
}
