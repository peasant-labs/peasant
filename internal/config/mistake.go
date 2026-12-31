package config

import "strings"

// The sentences a Mistake starts with. Each one says that nothing at all was
// done, so it is used only where that is true.
const (
	NothingPublished       = "Nothing was published."
	NothingRedacted        = "Nothing was redacted."
	NothingExported        = "Nothing was exported."
	NothingReviewed        = "Nothing was reviewed."
	NothingHarvested       = "Nothing was harvested."
	AutomaticPublishingOff = "Automatic publishing was not turned on."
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
func (m *Mistake) Error() string { return m.text("\n", "\n\n") }

// OneLine says the same on one line, for the web dashboard.
func (m *Mistake) OneLine() string { return m.text(" ", ". ") }

func (m *Mistake) Unwrap() error { return m.Err }

func (m *Mistake) text(beforeReason, afterReason string) string {
	text := "There's a mistake in your settings file:" + beforeReason + strings.TrimRight(strings.TrimPrefix(m.Err.Error(), "config: "), ". ")
	if m.Outcome != "" {
		text = m.Outcome + " " + text
	}
	if m.File != "" {
		text += afterReason + "Fix it in " + m.File + ", then try again."
	}
	return text
}
