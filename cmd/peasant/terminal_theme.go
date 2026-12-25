package main

import (
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/tui/termtheme"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// chosenTheme is the theme the settings name. ok is false when they name none,
// and the terminal decides.
func chosenTheme(cfg *config.Config) (th theme.Theme, ok bool) {
	if cfg == nil || cfg.Display.Theme == "" {
		return theme.New(theme.ModeDark), false
	}
	mode, err := theme.ModeFromConfig(string(cfg.Display.Theme))
	if err != nil {
		return theme.New(theme.ModeDark), false
	}
	return theme.New(mode), true
}

// terminalAnswers reports whether a program on the terminal may ask it a
// question: the program has to reach the terminal both ways, or the answer
// would land in a pipe or in the shell. It is a variable so a test can drive
// both sides without a terminal.
var terminalAnswers = func() bool { return terminalAvailable() && !dumbTerminal() }

// dumbTerminal reports a terminal that says it understands no escape codes.
func dumbTerminal() bool { return os.Getenv("TERM") == "dumb" }

// themedModel builds a program's model in the theme the settings name. With
// none, the program asks the terminal for its background if it can, and is dark
// on a terminal that does not say. Pass the finished program's model to
// termtheme.Unwrap.
func themedModel(cfg *config.Config, asks bool, build termtheme.Build) tea.Model {
	th, chosen := chosenTheme(cfg)
	if chosen || !asks {
		return build(th)
	}
	return termtheme.Ask(build)
}

// terminalColours draws view for output that shares the terminal with a command
// that does not read it, so it cannot ask for the background. A theme from the
// settings is used as it is. Without one, the text takes the terminal's own
// colours, which are readable on a dark and on a light background.
func terminalColours(chosen bool, view string) string {
	if chosen {
		return view
	}
	return ansi.Strip(view)
}

// unaskedModel draws a program that cannot ask, in the terminal's own colours.
type unaskedModel struct{ tea.Model }

func (m unaskedModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	next, command := m.Model.Update(message)
	return unaskedModel{next}, command
}

func (m unaskedModel) View() tea.View {
	view := m.Model.View()
	view.Content = terminalColours(false, view.Content)
	return view
}

var _ tea.Model = unaskedModel{}
