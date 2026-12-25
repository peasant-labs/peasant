package kit

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// ConfirmMinSize is the smallest region a Confirm renders its question and the
// two answers into; below it Confirm falls back to a single clipped line. Each
// answer has a row of its own, and the width is that of the widest one with
// the key that gives it: "› yes   enter".
var ConfirmMinSize = Size{Width: 13, Height: 4}

// ConfirmResultMsg is the typed result a Confirm emits when the user answers.
// It is the sole way a Confirm communicates outward: the parent program (or
// an [Overlay] host) switches on this message to act on the answer and to pop
// the modal. OK is true for the affirmative choice, false for cancel/back.
// This typed message is the future home of the unified [y/N] prompt every
// destructive kit action will route through.
type ConfirmResultMsg struct {
	OK bool
}

// Confirm is a modal yes/no prompt. It emits [ConfirmResultMsg] from Update
// and holds no pointer to whatever presented it (see [OverlayLayer]); the
// parent navigates on the result. The highlighted answer moves with the arrow
// keys and is submitted with ActionConfirm; ActionBack
// answers cancel outright.
type Confirm struct {
	theme   theme.Theme
	keymap  keymap.Keymap
	prompt  string
	okLabel string
	noLabel string
	// okFocused reports which of the two choices is highlighted; it starts
	// false (No) so a stray Enter on a destructive prompt cancels rather than
	// confirms.
	okFocused bool
	focused   bool
	width     int
	height    int
}

// NewConfirm builds a Confirm over theme t with the given prompt. Labels
// default to "yes"/"no" (lowercase, matching the kit's all-lowercase chrome).
func NewConfirm(t theme.Theme, prompt string) Confirm {
	return Confirm{
		theme:   t,
		keymap:  keymap.Default(),
		prompt:  prompt,
		okLabel: "yes",
		noLabel: "no",
		height:  ConfirmMinSize.Height,
		width:   ConfirmMinSize.Width,
	}
}

// WithYesFirst returns a copy of c with yes highlighted. Use it only where yes
// changes nothing by itself.
func (c Confirm) WithYesFirst() Confirm {
	c.okFocused = true
	return c
}

// Focus gives the Confirm keyboard focus. It returns no command.
func (c *Confirm) Focus() tea.Cmd { c.focused = true; return nil }

// Blur removes keyboard focus.
func (c *Confirm) Blur() { c.focused = false }

// Focused reports whether the Confirm holds focus.
func (c Confirm) Focused() bool { return c.focused }

var _ Focusable = (*Confirm)(nil)

// SetSize sets the inner region the Confirm draws into.
func (c *Confirm) SetSize(width, height int) {
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	c.width = width
	c.height = height
}

var _ Sizeable = (*Confirm)(nil)

// SizeWithin gives the Confirm the region its question needs, no wider than
// width, for a question shown over a page.
func (c *Confirm) SizeWithin(width int) {
	c.SetSize(min(max(lipgloss.Width(c.prompt), ConfirmMinSize.Width), width), ConfirmMinSize.Height)
}

// AvailableActions reports the actions a Confirm dispatches, in priority
// order, so a footer/help mount renders exactly what Confirm can do.
func (c Confirm) AvailableActions() []keymap.ActionID {
	return []keymap.ActionID{
		keymap.ActionConfirm,
		keymap.ActionBack,
		keymap.ActionUp,
		keymap.ActionDown,
		keymap.ActionLeft,
		keymap.ActionRight,
	}
}

var _ keymap.Availability = Confirm{}

// Update handles a key press. It returns the concrete Confirm (bubbles
// convention) and, when the user answers, a command that delivers the typed
// [ConfirmResultMsg]. Non-key and unmatched messages leave the model
// unchanged.
func (c Confirm) Update(msg tea.Msg) (Confirm, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return c, nil
	}
	action, ok := keymap.Match(c.keymap, keyMsg, c)
	if !ok {
		return c, nil
	}
	switch action {
	case keymap.ActionUp, keymap.ActionLeft:
		c.okFocused = true
	case keymap.ActionDown, keymap.ActionRight:
		c.okFocused = false
	case keymap.ActionConfirm:
		result := c.okFocused
		return c, func() tea.Msg { return ConfirmResultMsg{OK: result} }
	case keymap.ActionBack:
		return c, func() tea.Msg { return ConfirmResultMsg{OK: false} }
	}
	return c, nil
}

// View renders the question over its two answers. The highlighted one says
// which key gives it. Below ConfirmMinSize it returns a single clipped line.
func (c Confirm) View() string {
	styles := c.theme.Styles()
	if !ConfirmMinSize.fitsWithin(c.width, c.height) {
		return styles.Muted.Render(truncateLine(c.prompt, c.width))
	}
	answer := func(label string, at bool) string {
		if !at {
			return fitLine(styles.Base, "  "+label, c.width)
		}
		key := lipgloss.NewStyle().Foreground(c.theme.Color(c.theme.Palette.Ink4))
		row := styles.Accent.Render("› "+label) + Indent(3) + key.Render(c.keymap[keymap.ActionConfirm].Help().Key)
		return fitRenderedLine(styles.Base, row, c.width)
	}
	return strings.Join([]string{
		fitRenderedLine(styles.Base, styles.Header.Render(truncateLine(c.prompt, c.width)), c.width),
		fitLine(styles.Base, "", c.width),
		answer(c.okLabel, c.okFocused),
		answer(c.noLabel, !c.okFocused),
	}, "\n")
}
