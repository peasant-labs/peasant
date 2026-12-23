package main

import (
	"io"
	"os"

	"charm.land/lipgloss/v2"
	"golang.org/x/term"
)

// cliStyle colours the few words of plain command output that carry a state.
// It returns the text as it is when the output is not a terminal, or when
// NO_COLOR asks for none, so a pipe or a log file never holds escape codes.
//
// The colours are the terminal's own, because a plain command does not know
// whether the person's terminal is dark or light.
type cliStyle struct{ enabled bool }

func newCLIStyle(out io.Writer) cliStyle {
	file, isFile := out.(*os.File)
	if !isFile || os.Getenv("NO_COLOR") != "" || !term.IsTerminal(int(file.Fd())) {
		return cliStyle{}
	}
	return cliStyle{enabled: true}
}

func (s cliStyle) render(style lipgloss.Style, text string) string {
	if !s.enabled {
		return text
	}
	return style.Render(text)
}

// done is the colour of a finished step.
func (s cliStyle) done(text string) string {
	return s.render(lipgloss.NewStyle().Foreground(lipgloss.Green), text)
}

// link underlines an address.
func (s cliStyle) link(text string) string {
	return s.render(lipgloss.NewStyle().Underline(true), text)
}

// strong is for the one key or command a line is about.
func (s cliStyle) strong(text string) string {
	return s.render(lipgloss.NewStyle().Bold(true), text)
}
