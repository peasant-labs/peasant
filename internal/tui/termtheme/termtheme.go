// Package termtheme starts a Bubble Tea program in the theme that fits the
// person's terminal.
//
// The question goes through the program itself, because the program is what
// reads the terminal's input. A reader of its own would take keys typed while
// it waits and could not give them back.
package termtheme

import (
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// AnswerWait is the longest a program stays blank for the answer. A terminal
// that is slow, or never answers, gets the dark theme. Nearly every terminal
// answers the second question at once, so the full wait is rare. It is long
// enough for a satellite link: an answer that comes after a short program has
// ended would land on the shell's next line.
const AnswerWait = time.Second

// Build makes the program's real model in a theme.
type Build func(theme.Theme) tea.Model

// noAnswerMsg ends the wait.
type noAnswerMsg struct{}

// model asks the terminal for its background colour, and becomes the real model
// once the theme is known. What arrives before that, keys included, is kept and
// handed over in order.
type model struct {
	build Build
	wait  time.Duration
	// mode is what the terminal said so far.
	mode    theme.Mode
	child   tea.Model
	pending []tea.Msg
}

// Ask returns a model that follows the terminal's background. Use Unwrap on the
// model the finished program returns.
func Ask(build Build) tea.Model { return model{build: build, wait: AnswerWait, mode: theme.ModeDark} }

// Unwrap returns the real model behind one Ask made. A program that stopped
// before the theme was known gets a dark one, so a caller always has a model.
func Unwrap(final tea.Model) tea.Model {
	asked, ok := final.(model)
	switch {
	case !ok:
		return final
	case asked.child == nil:
		return asked.build(theme.New(theme.ModeDark))
	}
	return asked.child
}

func (m model) Init() tea.Cmd {
	return tea.Batch(
		// Terminals answer in order, and nearly all of them answer the second
		// question. Its answer alone means the first one will not come. The
		// program starts after it, so a program that ends at once leaves no
		// answer behind for the shell to read as typing.
		tea.Raw(ansi.RequestBackgroundColor+ansi.RequestPrimaryDeviceAttributes),
		tea.Tick(m.wait, func(time.Time) tea.Msg { return noAnswerMsg{} }),
	)
}

func (m model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.BackgroundColorMsg:
		if m.child == nil && msg.Color != nil && !msg.IsDark() {
			m.mode = theme.ModeLight
		}
		return m, nil
	case uv.PrimaryDeviceAttributesEvent, noAnswerMsg:
		if m.child == nil {
			return m.start()
		}
		// A late answer. The theme stays as it is.
		return m, nil
	}
	if m.child == nil {
		m.pending = append(m.pending, message)
		return m, nil
	}
	var command tea.Cmd
	m.child, command = m.child.Update(message)
	return m, command
}

func (m model) start() (tea.Model, tea.Cmd) {
	m.child = m.build(theme.New(m.mode))
	commands := []tea.Cmd{m.child.Init()}
	for _, message := range m.pending {
		var command tea.Cmd
		m.child, command = m.child.Update(message)
		commands = append(commands, command)
	}
	m.pending = nil
	return m, tea.Batch(commands...)
}

func (m model) View() tea.View {
	if m.child == nil {
		return tea.NewView("")
	}
	return m.child.View()
}

var _ tea.Model = model{}
