package store

import (
	"errors"
	"fmt"
	"slices"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/schema"
)

// ErrChoiceWithoutEntry says that a message the person redacted cannot be found
// any more, because the session was read again and its text is another one.
var ErrChoiceWithoutEntry = errors.New("a message you redacted has changed since; review this session again before publishing")

// applySavedChoicesOnConn puts what the person chose into the input of a
// publication. The messages they redacted are taken out here, so nothing that
// reads the input can publish them. The other choices go along as a set, which
// the build applies together with the redaction rules.
//
// generationID is "" for a session with no managed generation.
func applySavedChoicesOnConn(conn *sqlite.Conn, id schema.SessionID, generationID string, input *ingest.PublicationInputBundle) error {
	choices, err := redactionChoicesOnConn(conn, id, generationID)
	if err != nil || len(choices) == 0 {
		return err
	}
	set, err := RedactionSetOf(choices, input.Entries)
	if err != nil {
		return fmt.Errorf("store: apply the redaction choices of session %s: %w", id, err)
	}
	input.Choices = set
	entries, taken, err := redactchoice.RedactTurns(input.Entries, set.Turns)
	if err != nil {
		return fmt.Errorf("store: redact messages of session %s: %w", id, err)
	}
	input.Entries = entries
	if input.Quality != nil && input.Quality.TitleGenerated != nil && taken.Holds(*input.Quality.TitleGenerated) {
		quality, title := *input.Quality, redactchoice.TextPlaceholder
		quality.TitleGenerated = &title
		input.Quality = &quality
	}
	if input.Generation == nil || len(set.Turns) == 0 {
		return nil
	}
	snapshot := *input.Generation
	if snapshot.Main.Entries, _, err = redactchoice.RedactTurns(snapshot.Main.Entries, set.Turns); err != nil {
		return fmt.Errorf("store: redact messages of session %s: %w", id, err)
	}
	snapshot.Earlier = slices.Clone(snapshot.Earlier)
	for i := range snapshot.Earlier {
		content := &snapshot.Earlier[i].Content
		if content.Entries, err = taken.RedactCopies(content.Entries); err != nil {
			return fmt.Errorf("store: redact messages of session %s: %w", id, err)
		}
	}
	input.Generation = &snapshot
	return nil
}

// RedactionSetOf turns saved choices into what they redact and leave in.
// entries are those of the generation the choices were read for. A redacted
// message that is not among them is ErrChoiceWithoutEntry.
func RedactionSetOf(choices []RedactionChoice, entries []schema.SessionEntry) (redactchoice.Set, error) {
	byIndex := make(map[int]schema.SessionEntry, len(entries))
	for _, entry := range entries {
		byIndex[entry.EntryIndex] = entry
	}
	var set redactchoice.Set
	for _, choice := range choices {
		redacts := choice.Decision == DecisionRedact
		switch choice.Kind {
		case ChoiceText:
			if redacts {
				set.Redact = append(set.Redact, choice.Text)
			} else {
				set.LeaveIn = append(set.LeaveIn, choice.Text)
			}
		case ChoiceFinding:
			// A finding that is not there any more is asked about again.
			if text, ok := FindingText(byIndex[choice.EntryIndex], choice.FindingID); ok && !redacts {
				set.LeaveIn = append(set.LeaveIn, text)
			}
		case ChoiceTurn:
			_, ok := byIndex[choice.EntryIndex]
			switch {
			case redacts && !ok:
				return redactchoice.Set{}, ErrChoiceWithoutEntry
			case redacts:
				set.Turns = append(set.Turns, choice.EntryIndex)
			case ok:
				set.KeepTurns = append(set.KeepTurns, choice.EntryIndex)
			}
		case ChoiceImage:
			if redacts {
				set.Images = append(set.Images, choice.Image)
			} else {
				set.KeepImages = append(set.KeepImages, choice.Image)
			}
		case ChoiceAllImages:
			set.AllImages = redacts
		case ChoiceInstructions, ChoiceMemory:
			if redacts {
				set.LeaveOut = append(set.LeaveOut, string(choice.Kind))
			} else {
				set.Include = append(set.Include, string(choice.Kind))
			}
		default:
			return redactchoice.Set{}, fmt.Errorf("store: the choice kind %q is not one of %v", choice.Kind, AllChoiceKinds)
		}
	}
	return set, nil
}

// EntryField is a string of an entry that a finding can be in.
type EntryField string

const (
	FieldContentPreview EntryField = "contentPreview"
	FieldToolInput      EntryField = "toolInput"
	FieldToolOutput     EntryField = "toolOutput"
)

// AllEntryFields lists the fields in the order they are read.
var AllEntryFields = []EntryField{FieldContentPreview, FieldToolInput, FieldToolOutput}

// Of returns the text of the field, or "".
func (f EntryField) Of(entry schema.SessionEntry) string {
	var text *string
	switch f {
	case FieldContentPreview:
		text = entry.ContentPreview
	case FieldToolInput:
		text = entry.ToolInput
	case FieldToolOutput:
		text = entry.ToolOutput
	}
	if text == nil {
		return ""
	}
	return *text
}

// FindingText returns the text a finding covers in an entry.
func FindingText(entry schema.SessionEntry, findingID string) (string, bool) {
	field, at, _, err := findings.ParseID(findingID)
	if err != nil {
		return "", false
	}
	text := EntryField(field).Of(entry)
	if at.Offset+at.Length > len(text) {
		return "", false
	}
	return text[at.Offset : at.Offset+at.Length], true
}
