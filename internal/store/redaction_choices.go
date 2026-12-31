package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// ChoiceKind is what a person decided about. It is a closed set.
type ChoiceKind string

const (
	// ChoiceText is a text, wherever it is.
	ChoiceText ChoiceKind = "text"
	// ChoiceMessage is the whole text of a message, or of the input or the output
	// of a tool. A person who redacts a turn redacts each of its texts.
	ChoiceMessage ChoiceKind = "message"
	// ChoiceImage is one image, wherever it is.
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
	ChoiceText, ChoiceMessage, ChoiceImage, ChoiceAllImages, ChoiceInstructions, ChoiceMemory,
}

// Decision is one of the two answers a person gives.
type Decision string

const (
	DecisionRedact  Decision = "redact"
	DecisionLeaveIn Decision = "leave_in"
)

// AllDecisions is the closed set of decisions.
var AllDecisions = []Decision{DecisionRedact, DecisionLeaveIn}

// RedactionChoice is one saved answer of a person about one session. Only the
// fields its Kind uses are set. A text is there by its names only.
type RedactionChoice struct {
	Kind     ChoiceKind
	Decision Decision
	// Text is for ChoiceText and ChoiceMessage.
	Text  redactchoice.Text
	Image redactchoice.ImageID
	// Rule is what found a text that is left in, or "" for all of Peasant's own
	// rules.
	Rule string
	// Seen is where something that is redacted was when the person last looked or
	// published. A publish is refused when one of these places is gone.
	Seen []redactchoice.Anchor
}

// RedactionChoices are the choices that count in one session.
type RedactionChoices struct {
	// Own are those the person made in this session.
	Own []RedactionChoice
	// Elsewhere is what they redacted in another session of the same transcript:
	// the main session or one of its subagent sessions.
	Elsewhere []RedactionChoice
	// Files is what counts about the files the agent loaded, wherever in the
	// transcript the person said it.
	Files []RedactionChoice
}

// name is the key of a choice within its session and kind.
func (c RedactionChoice) name() []byte {
	switch c.Kind {
	case ChoiceText, ChoiceMessage:
		return c.Text.Name[:]
	case ChoiceImage:
		return c.Image[:]
	}
	return []byte{}
}

// SameThing reports whether two choices are about the same text, image or kind
// of file.
func (c RedactionChoice) SameThing(o RedactionChoice) bool {
	return c.Text.Name == o.Text.Name && c.Image == o.Image && (c.Kind == o.Kind || len(c.Text.Forms) > 0)
}

func (c RedactionChoice) validate() error {
	refuse := func(why string) error {
		return fmt.Errorf("store: a redaction choice of kind %q is not complete: %s; nothing was written", c.Kind, why)
	}
	if !slices.Contains(AllChoiceKinds, c.Kind) {
		return refuse(fmt.Sprintf("the kind is not one of %v", AllChoiceKinds))
	}
	if !slices.Contains(AllDecisions, c.Decision) {
		return refuse(fmt.Sprintf("the decision %q is not one of %v", c.Decision, AllDecisions))
	}
	switch c.Kind {
	case ChoiceText, ChoiceMessage:
		if len(c.Text.Forms) == 0 || c.Text.Whole != (c.Kind == ChoiceMessage) {
			return refuse("it names no text")
		}
	case ChoiceImage:
		if c.Image == (redactchoice.ImageID{}) {
			return refuse("it names no image")
		}
	}
	if c.Rule != "" && c.Decision == DecisionRedact {
		return refuse("a redaction counts for every rule")
	}
	return nil
}

// SaveRedactionChoices writes choices, all or none. A choice to redact stays
// until the person leaves that very text or image in. withdrawn are earlier
// choices to leave something in that they take back; it is asked again.
func (s *Store) SaveRedactionChoices(ctx context.Context, id ingest.SessionID, chosen, withdrawn []RedactionChoice, atMs int64) (txnErr error) {
	for _, choice := range slices.Concat(withdrawn, chosen) {
		if err := choice.validate(); err != nil {
			return err
		}
	}
	if slices.ContainsFunc(withdrawn, func(c RedactionChoice) bool { return c.Decision == DecisionRedact }) {
		return errors.New("store: a choice to redact is not taken back; only leaving the text in ends it; nothing was written")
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
	write := func(query string, args ...any) error {
		if err := sqlitex.Execute(conn, query, &sqlitex.ExecOptions{Args: append([]any{string(id)}, args...)}); err != nil {
			return fmt.Errorf("store: write a redaction choice of session %s: %w; nothing was written; retry", id, err)
		}
		return nil
	}
	for _, choice := range withdrawn {
		if err := write(`DELETE FROM session_redaction_choices WHERE session_id = ?1 AND kind = ?2 AND name = ?3 AND decision = 'leave_in' AND rule = ?4`, string(choice.Kind), choice.name(), choice.Rule); err != nil {
			return err
		}
	}
	for _, choice := range chosen {
		// The same text can be redacted by itself and as a whole message. Leaving
		// it in ends both, and redacting it ends every leave in.
		other := DecisionRedact
		if choice.Decision == DecisionRedact {
			other = DecisionLeaveIn
		}
		sameThing := `kind = ?2`
		if choice.Kind == ChoiceText || choice.Kind == ChoiceMessage {
			sameThing = `kind IN (?2, 'text', 'message')`
		}
		if err := write(`DELETE FROM session_redaction_choices WHERE session_id = ?1 AND `+sameThing+` AND name = ?3 AND decision = ?4`, string(choice.Kind), choice.name(), string(other)); err != nil {
			return err
		}
		if err := write(`INSERT OR REPLACE INTO session_redaction_choices(session_id, kind, name, rule, decision, forms, seen, chosen_at_ms) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)`,
			string(choice.Kind), choice.name(), choice.Rule, string(choice.Decision), encodeMarks(choice.Text.Forms), encodeAnchors(choice.Seen), atMs); err != nil {
			return err
		}
	}
	return nil
}

// RedactionChoices returns the choices that count in a session. They stay when
// the session is pruned, and count again when it is read again.
func (s *Store) RedactionChoices(ctx context.Context, id ingest.SessionID) (choices RedactionChoices, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return choices, fmt.Errorf("store: take connection to read the redaction choices of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&err)
	return redactionChoicesOnConn(conn, id)
}

// sqlElsewhereRedacted selects the sessions of the same transcript in which the
// person redacted something. It walks up from this session and from every session
// with a redaction, which are few. Two sessions with an ancestor in common, or of
// which one is above the other, belong to one transcript. UNION ends the walk at
// a cycle.
var sqlElsewhereRedacted = `WITH RECURSIVE chosen(session_id) AS (
  SELECT DISTINCT session_id FROM session_redaction_choices WHERE decision = 'redact' AND length(name) > 0 AND session_id <> ?1
), above(session_id, ancestor_id) AS (
  SELECT ?1, ?1 WHERE EXISTS (SELECT 1 FROM chosen)
  UNION SELECT session_id, session_id FROM chosen
  UNION SELECT above.session_id, ` + LogicalParentSQL("s") + ` FROM above JOIN sessions s ON s.session_id = above.ancestor_id
)
SELECT other.session_id FROM above mine JOIN above other ON other.ancestor_id = mine.ancestor_id
WHERE mine.session_id = ?1 AND other.session_id <> ?1`

func redactionChoicesOnConn(conn *sqlite.Conn, id ingest.SessionID) (choices RedactionChoices, err error) {
	const columns = `SELECT kind, name, rule, decision, forms, seen FROM session_redaction_choices WHERE `
	read := func(into *[]RedactionChoice, where string) error {
		return sqlitex.Execute(conn, columns+where+` ORDER BY chosen_at_ms, session_id, kind, name, rule`, &sqlitex.ExecOptions{
			Args: []any{string(id)},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				choice := RedactionChoice{Kind: ChoiceKind(stmt.ColumnText(0)), Rule: stmt.ColumnText(2), Decision: Decision(stmt.ColumnText(3))}
				blob := func(at int) []byte {
					raw := make([]byte, stmt.ColumnLen(at))
					stmt.ColumnBytes(at, raw)
					return raw
				}
				switch choice.Kind {
				case ChoiceText, ChoiceMessage:
					copy(choice.Text.Name[:], blob(1))
					choice.Text.Whole, choice.Text.Forms = choice.Kind == ChoiceMessage, decodeMarks(blob(4))
				case ChoiceImage:
					copy(choice.Image[:], blob(1))
				}
				choice.Seen = decodeAnchors(blob(5))
				*into = append(*into, choice)
				return nil
			},
		})
	}
	if err = read(&choices.Own, `session_id = ?1`); err == nil {
		err = read(&choices.Elsewhere, `decision = 'redact' AND kind IN ('text','message','image') AND session_id IN (`+sqlElsewhereRedacted+`)`)
	}
	if err != nil {
		return RedactionChoices{}, fmt.Errorf("store: read the redaction choices of session %s: %w", id, err)
	}
	files, err := fileChoicesOnConn(conn, id)
	if err != nil {
		return RedactionChoices{}, err
	}
	for _, choice := range files {
		choices.Files = append(choices.Files, choice.RedactionChoice)
	}
	return choices, nil
}

// markSize is the size of a stored mark: its length, its start and its digest.
const markSize = 8 + 4 + sha256.Size

func encodeMarks(marks []redactchoice.Mark) []byte {
	raw := make([]byte, 0, len(marks)*markSize)
	for _, mark := range marks {
		raw = binary.BigEndian.AppendUint64(raw, uint64(mark.Length))
		raw = binary.BigEndian.AppendUint32(raw, mark.Start)
		raw = append(raw, mark.Digest[:]...)
	}
	return raw
}

func decodeMarks(raw []byte) (marks []redactchoice.Mark) {
	for one := range slices.Chunk(raw, markSize) {
		if len(one) == markSize {
			marks = append(marks, redactchoice.Mark{Length: int(binary.BigEndian.Uint64(one)), Start: binary.BigEndian.Uint32(one[8:]), Digest: findings.Digest(one[12:])})
		}
	}
	return marks
}

func encodeAnchors(anchors []redactchoice.Anchor) []byte {
	raw := make([]byte, 0, len(anchors)*len(redactchoice.Anchor{}))
	for _, anchor := range anchors {
		raw = append(raw, anchor[:]...)
	}
	return raw
}

func decodeAnchors(raw []byte) (anchors []redactchoice.Anchor) {
	for one := range slices.Chunk(raw, len(redactchoice.Anchor{})) {
		if len(one) == len(redactchoice.Anchor{}) {
			anchors = append(anchors, redactchoice.Anchor(one))
		}
	}
	return anchors
}

func nullText(text string) any {
	if text == "" {
		return nil
	}
	return text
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
