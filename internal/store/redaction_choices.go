package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// ChoiceKind is what a saved choice is about. It is a closed set.
type ChoiceKind string

const (
	// ChoiceText is a text, wherever it is in the session. Redacting one keeps
	// the exact text, so it also covers messages that come later.
	ChoiceText ChoiceKind = "text"
	// ChoiceFinding is one thing the rules or the check found in one entry. The
	// person leaves it in, or redacts its text wherever it is in the session. It
	// keeps no text, so it is how a possible password is redacted.
	ChoiceFinding ChoiceKind = "finding"
	// ChoiceTurn is one whole entry.
	ChoiceTurn ChoiceKind = "turn"
	// ChoiceImage is one image, wherever it is in the session.
	ChoiceImage ChoiceKind = "image"
	// ChoiceAllImages is every image, one that comes later included.
	ChoiceAllImages ChoiceKind = "all_images"
	// ChoiceInstructions and ChoiceMemory are the files a harness puts into a
	// session by itself, such as CLAUDE.md, and its memory files.
	ChoiceInstructions ChoiceKind = "instructions"
	ChoiceMemory       ChoiceKind = "memory"
)

// AllChoiceKinds is the closed set of choice kinds.
var AllChoiceKinds = []ChoiceKind{
	ChoiceText, ChoiceFinding, ChoiceTurn, ChoiceImage, ChoiceAllImages, ChoiceInstructions, ChoiceMemory,
}

// Decision is one of the two answers a person gives.
type Decision string

const (
	DecisionRedact  Decision = "redact"
	DecisionLeaveIn Decision = "leave_in"
)

// AllDecisions is the closed set of decisions.
var AllDecisions = []Decision{DecisionRedact, DecisionLeaveIn}

// NoEntryIndex is the EntryIndex of a choice whose entry is not in the
// generation that was asked for.
const NoEntryIndex = -1

// RedactionChoice is one saved answer of a person about one session. Only the
// fields its Kind uses are set.
type RedactionChoice struct {
	// ID is set on a choice that was read. A choice that is taken back by its ID
	// needs nothing else.
	ID       int64
	Kind     ChoiceKind
	Decision Decision
	// EntryIndex and FindingID name a finding, and EntryIndex alone a turn. For a
	// text it is an entry that held it when it was chosen, or NoEntryIndex.
	EntryIndex int
	FindingID  string
	// WasIndex is where the entry was, when EntryIndex is NoEntryIndex.
	WasIndex int
	// Text is the exact text of ChoiceText.
	Text  string
	Image redactchoice.ImageID
}

// validate checks an answer that is saved, or one that is taken back. A message
// that is not in the copy any more can only be taken back.
func (c RedactionChoice) validate(takenBack bool) error {
	refuse := func(why string) error {
		return fmt.Errorf("store: a redaction choice of kind %q is not complete: %s; nothing was written", c.Kind, why)
	}
	if takenBack && c.ID != 0 {
		return nil
	}
	if !slices.Contains(AllChoiceKinds, c.Kind) {
		return refuse(fmt.Sprintf("the kind is not one of %v", AllChoiceKinds))
	}
	if !slices.Contains(AllDecisions, c.Decision) {
		return refuse(fmt.Sprintf("the decision %q is not one of %v", c.Decision, AllDecisions))
	}
	switch c.Kind {
	case ChoiceText:
		if c.Text == "" {
			return refuse("it has no text")
		}
	case ChoiceFinding:
		if c.FindingID == "" || c.EntryIndex < 0 {
			return refuse("it names no finding in an entry")
		}
	case ChoiceTurn:
		if c.EntryIndex < 0 && (!takenBack || c.EntryIndex != NoEntryIndex) {
			return refuse("it names no entry")
		}
	case ChoiceImage:
		if c.Image == (redactchoice.ImageID{}) {
			return refuse("it names no image")
		}
	}
	return nil
}

// where is the condition that finds the row of a choice, without its decision.
func (c RedactionChoice) where(id schema.SessionID, rowsGeneration string, bodies map[int]int64) (string, []any, error) {
	if c.ID != 0 {
		return `session_id = ? AND choice_id = ?`, []any{string(id), c.ID}, nil
	}
	clause, args := `session_id = ? AND kind = ?`, []any{string(id), string(c.Kind)}
	switch c.Kind {
	case ChoiceText:
		return clause + ` AND text = ?`, append(args, c.Text), nil
	case ChoiceImage:
		return clause + ` AND image_id = ?`, append(args, c.Image.String()), nil
	case ChoiceFinding, ChoiceTurn:
		if c.EntryIndex == NoEntryIndex {
			return clause + ` AND NOT EXISTS (` + sqlChoiceEntryIndex("session_redaction_choices.body_id", "?") + `)`, append(args, rowsGeneration), nil
		}
		body, ok := bodies[c.EntryIndex]
		if !ok {
			return "", nil, fmt.Errorf("store: a redaction choice of session %s is about entry %d, which the reviewed copy does not hold in the database; nothing was written; read the session again and choose there", id, c.EntryIndex)
		}
		return clause + ` AND body_id = ? AND finding_id IS ?`, append(args, body, nullText(c.FindingID)), nil
	}
	return clause, args, nil
}

func nullText(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// SaveRedactionChoices writes choices about a saved generation and takes back
// others, together. A choice replaces the earlier one about the same thing.
func (s *Store) SaveRedactionChoices(ctx context.Context, id ingest.SessionID, generationID string, chosen, takenBack []RedactionChoice, atMs int64) (txnErr error) {
	for i, choice := range slices.Concat(takenBack, chosen) {
		if err := choice.validate(i < len(takenBack)); err != nil {
			return err
		}
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to save the redaction choices of session %s: %w; nothing was written", id, err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "save the redaction choices of session "+id.String())
	if err != nil {
		return err
	}
	defer endFn(&txnErr)
	rowsGeneration, err := rowsGenerationIDOnConn(conn, id, generationID)
	if err != nil {
		return err
	}
	bodies, err := mainBodyIDsOnConn(conn, id, generationID)
	if err != nil {
		return err
	}
	for i, choice := range slices.Concat(takenBack, chosen) {
		if i >= len(takenBack) {
			choice.ID = 0
		}
		clause, args, err := choice.where(id, rowsGeneration, bodies)
		if err != nil {
			return err
		}
		if err := sqlitex.Execute(conn, `DELETE FROM session_redaction_choices WHERE `+clause, &sqlitex.ExecOptions{Args: args}); err != nil {
			return fmt.Errorf("store: replace a redaction choice of session %s: %w; nothing was written; retry", id, err)
		}
		if i < len(takenBack) {
			continue
		}
		var body, entryIndex, image any
		if choice.Kind == ChoiceFinding || choice.Kind == ChoiceTurn {
			body = bodies[choice.EntryIndex]
		}
		if choice.Kind == ChoiceText && choice.EntryIndex != NoEntryIndex {
			entryIndex = choice.EntryIndex
		}
		if choice.Kind == ChoiceImage {
			image = choice.Image.String()
		}
		if err := sqlitex.Execute(conn, `INSERT INTO session_redaction_choices(session_id, kind, decision, body_id, entry_index, finding_id, text, image_id, chosen_at_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{
			Args: []any{string(id), string(choice.Kind), string(choice.Decision), body, entryIndex, nullText(choice.FindingID), nullText(choice.Text), image, atMs},
		}); err != nil {
			return fmt.Errorf("store: write a redaction choice of session %s: %w; nothing was written; retry", id, err)
		}
	}
	return nil
}

// RedactionChoices returns the saved choices of a session, in the order they
// were made. An EntryIndex is a position in the given generation. An entry
// whose text that generation has in another place is found there. A choice about
// an entry it does not have has NoEntryIndex.
func (s *Store) RedactionChoices(ctx context.Context, id ingest.SessionID, generationID string) (choices []RedactionChoice, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection to read the redaction choices of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&err)
	return redactionChoicesOnConn(conn, id, generationID)
}

func redactionChoicesOnConn(conn *sqlite.Conn, id ingest.SessionID, generationID string) (choices []RedactionChoice, err error) {
	rowsGeneration, err := rowsGenerationIDOnConn(conn, id, generationID)
	if err != nil {
		return nil, err
	}
	err = sqlitex.Execute(conn, `SELECT c.kind, c.decision, c.finding_id, c.text, c.image_id,
  (`+sqlChoiceEntryIndex("c.body_id", "?2")+`), c.choice_id,
  COALESCE((SELECT entry_index FROM session_entry_bodies WHERE body_id = c.body_id), c.entry_index)
FROM session_redaction_choices c WHERE c.session_id = ?1 ORDER BY c.choice_id`, &sqlitex.ExecOptions{
		Args: []any{string(id), rowsGeneration},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			choice := RedactionChoice{
				ID: stmt.ColumnInt64(6), Kind: ChoiceKind(stmt.ColumnText(0)), Decision: Decision(stmt.ColumnText(1)),
				FindingID: stmt.ColumnText(2), Text: stmt.ColumnText(3),
			}
			if choice.Kind == ChoiceImage {
				image, err := redactchoice.ParseImageID(stmt.ColumnText(4))
				if err != nil {
					return err
				}
				choice.Image = image
			}
			if choice.Kind == ChoiceFinding || choice.Kind == ChoiceTurn {
				choice.EntryIndex, choice.WasIndex = NoEntryIndex, NoEntryIndex
				if stmt.ColumnType(7) != sqlite.TypeNull {
					choice.WasIndex = stmt.ColumnInt(7)
				}
				if stmt.ColumnType(5) != sqlite.TypeNull {
					choice.WasIndex = 0
					choice.EntryIndex = stmt.ColumnInt(5)
				}
			}
			if choice.Kind == ChoiceText {
				if choice.EntryIndex = NoEntryIndex; stmt.ColumnType(7) != sqlite.TypeNull {
					choice.EntryIndex = stmt.ColumnInt(7)
				}
			}
			choices = append(choices, choice)
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the redaction choices of session %s: %w", id, err)
	}
	return choices, nil
}

// sqlChoiceEntryIndex selects the position, in a generation, of the entry a
// choice is about: the entry itself, or else the nearest one with its text.
func sqlChoiceEntryIndex(bodyID, rowsGeneration string) string {
	return `SELECT m.entry_index FROM session_entry_bodies o
     JOIN session_entry_bodies n ON ` + sqlSameEntryText("n", "o") + `
     JOIN session_generation_entries m ON m.session_id = n.session_id AND m.body_digest = n.body_digest AND m.partition_id = 0
    WHERE o.body_id = ` + bodyID + ` AND m.generation_id = ` + rowsGeneration + `
    ORDER BY n.body_id <> o.body_id, abs(n.entry_index - o.entry_index) LIMIT 1`
}

// sqlSameEntryText is the condition that two rows of session_entry_bodies hold
// the same text. The position and the token counts of an entry can change when
// a session is read again, and its text stays.
func sqlSameEntryText(a, b string) string {
	clause := a + `.session_id = ` + b + `.session_id`
	for _, column := range []string{"entry_type", "role", "content_preview", "tool_input", "tool_output", "extra", "extra_verbatim"} {
		clause += ` AND ` + a + `.` + column + ` IS ` + b + `.` + column
	}
	return clause
}

// SuggestionKind is what an agent suggests to redact. It is a closed set.
type SuggestionKind string

const (
	SuggestText  SuggestionKind = "text"
	SuggestTurn  SuggestionKind = "turn"
	SuggestImage SuggestionKind = "image"
)

// AllSuggestionKinds is the closed set of suggestion kinds.
var AllSuggestionKinds = []SuggestionKind{SuggestText, SuggestTurn, SuggestImage}

// RedactionSuggestion is something an agent proposes to redact. It changes
// nothing that is published: only a person's choice does.
type RedactionSuggestion struct {
	ID         int64
	Kind       SuggestionKind
	Text       string
	EntryIndex int
	Image      redactchoice.ImageID
	// Reason says in a few words why, such as "a person's full name".
	Reason string
	// Agent is the harness name of the agent that suggested it, or "".
	Agent string
}

// SessionSuggestions are suggestions about one saved generation of a session.
type SessionSuggestions struct {
	SessionID    ingest.SessionID
	GenerationID string
	Suggestions  []RedactionSuggestion
}

// AddRedactionSuggestions writes suggestions, of one session or of several,
// together, and returns how many are new. One that is already there is not
// written again.
func (s *Store) AddRedactionSuggestions(ctx context.Context, all []SessionSuggestions, atMs int64) (added int, txnErr error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return 0, fmt.Errorf("store: take connection to save suggestions: %w; nothing was written", err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "save suggestions")
	if err != nil {
		return 0, err
	}
	defer endFn(&txnErr)
	for _, one := range all {
		n, err := addSuggestionsOnConn(conn, one.SessionID, one.GenerationID, one.Suggestions, atMs)
		if err != nil {
			return 0, err
		}
		added += n
	}
	return added, nil
}

func addSuggestionsOnConn(conn *sqlite.Conn, id ingest.SessionID, generationID string, suggestions []RedactionSuggestion, atMs int64) (added int, err error) {
	bodies, err := mainBodyIDsOnConn(conn, id, generationID)
	if err != nil {
		return 0, err
	}
	for _, suggestion := range suggestions {
		var body, image any
		switch suggestion.Kind {
		case SuggestText:
			if suggestion.Text == "" {
				return 0, errors.New("store: a suggestion has no text; nothing was written")
			}
		case SuggestTurn:
			found, ok := bodies[suggestion.EntryIndex]
			if !ok {
				return 0, fmt.Errorf("store: a suggestion is about entry %d, which session %s does not hold in the database; nothing was written", suggestion.EntryIndex, id)
			}
			body = found
		case SuggestImage:
			image = suggestion.Image.String()
		default:
			return 0, fmt.Errorf("store: the suggestion kind %q is not one of %v; nothing was written", suggestion.Kind, AllSuggestionKinds)
		}
		if err := sqlitex.Execute(conn, `INSERT INTO session_redaction_suggestions(session_id, kind, text, body_id, image_id, reason, agent, suggested_at_ms)
SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8 WHERE NOT EXISTS (
  SELECT 1 FROM session_redaction_suggestions WHERE session_id = ?1 AND kind = ?2 AND text IS ?3 AND body_id IS ?4 AND image_id IS ?5)`, &sqlitex.ExecOptions{
			Args: []any{string(id), string(suggestion.Kind), nullText(suggestion.Text), body, image, suggestion.Reason, suggestion.Agent, atMs},
		}); err != nil {
			return 0, fmt.Errorf("store: write a suggestion for session %s: %w; nothing was written; retry", id, err)
		}
		added += conn.Changes()
	}
	return added, nil
}

// RedactionSuggestions returns the suggestions for a session, oldest first. An
// EntryIndex is a position in the given generation, as in RedactionChoices.
func (s *Store) RedactionSuggestions(ctx context.Context, id ingest.SessionID, generationID string) (suggestions []RedactionSuggestion, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection to read the suggestions for session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&err)
	bodies, err := mainBodyIDsOnConn(conn, id, generationID)
	if err != nil {
		return nil, err
	}
	positions := make(map[int64]int, len(bodies))
	for index, body := range bodies {
		positions[body] = index
	}
	err = sqlitex.Execute(conn, `SELECT suggestion_id, kind, text, body_id, image_id, reason, agent FROM session_redaction_suggestions WHERE session_id = ? ORDER BY suggestion_id`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			suggestion := RedactionSuggestion{
				ID: stmt.ColumnInt64(0), Kind: SuggestionKind(stmt.ColumnText(1)), Text: stmt.ColumnText(2),
				Reason: stmt.ColumnText(5), Agent: stmt.ColumnText(6),
			}
			switch suggestion.Kind {
			case SuggestTurn:
				index, ok := positions[stmt.ColumnInt64(3)]
				if !ok {
					return nil // the entry is not in this copy of the session
				}
				suggestion.EntryIndex = index
			case SuggestImage:
				image, err := redactchoice.ParseImageID(stmt.ColumnText(4))
				if err != nil {
					return err
				}
				suggestion.Image = image
			}
			suggestions = append(suggestions, suggestion)
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the suggestions for session %s: %w", id, err)
	}
	return suggestions, nil
}
