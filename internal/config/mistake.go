package config

import (
	"errors"
	"io/fs"
	"strings"
)

// The sentences a Mistake starts with, each used only where it is true. The
// "Nothing" ones say that nothing at all was done.
const (
	NothingPublished = "Nothing was published."
	NothingRedacted  = "Nothing was redacted."
	NothingExported  = "Nothing was exported."
	NothingReviewed  = "Nothing was reviewed."
	NothingHarvested = "Nothing was harvested."
	NothingChanged   = "Nothing was changed."
	// AutomaticUnchanged is for a command that turns on automatic publishing. What
	// was on before stays on.
	AutomaticUnchanged = "Automatic publishing wasn't changed."
	// AutomaticNotSetUp is for the dashboard, which saves the rule before it
	// installs the hook.
	AutomaticNotSetUp = "Automatic publishing couldn't be set up."
)

// Mistake says that the settings file stopped something, and where to fix it.
// The cause stays reachable, so an exit code or a typed refusal inside it is not
// lost.
type Mistake struct {
	// Outcome is one of the sentences above. Empty leaves it out.
	Outcome string
	// File is the settings file as a person reads it. Empty when none was read.
	File string
	Err  error
}

// Error puts the reason on its own line, for a terminal.
func (m *Mistake) Error() string {
	reason := m.reason()
	// A reason of more than one sentence ends like one.
	if strings.Contains(reason, ". ") {
		reason = endSentence(reason)
	}
	text := m.start() + "\n" + reason
	if m.File != "" {
		text += "\n\n" + strings.Join(m.help(), "\n")
	}
	return text
}

// OneLine says the same on one line, for the web dashboard.
func (m *Mistake) OneLine() string {
	text := m.start() + " " + endSentence(m.reason())
	if m.File != "" {
		text += " " + strings.Join(m.help(), " ")
	}
	return text
}

func (m *Mistake) Unwrap() error { return m.Err }

func (m *Mistake) start() string {
	return strings.TrimLeft(m.Outcome+" There's a mistake in your settings file:", " ")
}

func (m *Mistake) reason() string {
	return strings.TrimRight(strings.TrimPrefix(m.Err.Error(), "config: "), ". ")
}

// endSentence adds the stop, except after a question.
func endSentence(text string) string {
	if strings.HasSuffix(text, "?") {
		return text
	}
	return text + "."
}

// help says how such a mistake happens, for someone who never opened the file,
// and what to do. A file that cannot be read holds no edit to point at.
func (m *Mistake) help() []string {
	fix := "Fix it in " + m.File + ", or ask your agent to, then try again."
	var unreadable *fs.PathError
	if errors.As(m.Err, &unreadable) {
		return []string{fix}
	}
	return []string{"This usually happens when you or your agent edited the file by hand.", fix}
}

// FileError is an error about another file than the one that was asked for, such
// as the config.toml an old version left in place of config.yaml.
type FileError struct {
	Path string
	Err  error
}

func (e *FileError) Error() string { return e.Err.Error() }
func (e *FileError) Unwrap() error { return e.Err }
