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
	// kindPlaces is a row of RedactionChoices.Places, which is no choice about a
	// text as a whole.
	kindPlaces ChoiceKind = "places"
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
	// ChosenAtMs is when the person chose it. Saving a choice sets it.
	ChosenAtMs int64
}

// RedactionChoices are the choices that count in one session.
type RedactionChoices struct {
	// Own are those the person made in this session.
	Own []RedactionChoice
	// Elsewhere is what they redacted in another session of the same transcript:
	// the main session or one of its subagent sessions.
	Elsewhere []RedactionChoice
	// Secrets are the passwords and keys that Peasant's own rules recognised in
	// the transcript.
	Secrets []redactchoice.Secret
	// LeftIn names what the person left in in any session of the transcript.
	LeftIn []findings.Digest
	// Places are the single places of this session where the person left in a text
	// that is redacted.
	Places []redactchoice.LeftPlaces
	// files is what the person said about the files the agent loaded, here and
	// elsewhere in the transcript.
	files []fileChoice
}

func (c RedactionChoices) left() map[findings.Digest]bool {
	left := map[findings.Digest]bool{}
	for _, name := range c.LeftIn {
		left[name] = true
	}
	return left
}

// Held returns the choices to look for in the session: its own, and what a prune
// made Peasant forget in another session of the transcript. The person goes
// through each session by itself, so an answer there says nothing about this one.
func (c RedactionChoices) Held() []RedactionChoice {
	held := slices.Clone(c.Own)
	for _, choice := range c.Elsewhere {
		if choice.Text.IsForgotten() && !slices.ContainsFunc(held, choice.SameThing) {
			choice.Seen = []redactchoice.Anchor{notLookedAt}
			held = append(held, choice)
		}
	}
	return held
}

// name is the key of a choice within its session and kind.
func (c RedactionChoice) name() []byte {
	switch c.Kind {
	case ChoiceText, ChoiceMessage, kindPlaces:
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

// SessionChoices is what a person decided about one session.
type SessionChoices struct {
	SessionID ingest.SessionID
	Chosen    []RedactionChoice
	// Withdrawn are earlier choices to leave something in that are taken back, so
	// that it is asked again, and forgotten redactions of which the person says
	// that they have made them again.
	Withdrawn []RedactionChoice
	// Ended are redactions of something that is not in the transcript any more. The
	// person does not know which ones they are, so they end in this session only.
	Ended []RedactionChoice
	// Secrets names what is no longer left in anywhere in the transcript, so that
	// a password is redacted again.
	Secrets []findings.Digest
	// Places are the single places where a text stays although it is redacted. They
	// replace the ones the person chose before for the same text in the session, and
	// one without a place takes them back in the whole transcript.
	Places []redactchoice.LeftPlaces
}

// SaveRedactionChoices writes what a person decided, all or none. A choice to
// redact stays until the person leaves that very text or image in, and that ends
// it in every session of the transcript.
func (s *Store) SaveRedactionChoices(ctx context.Context, decided []SessionChoices, atMs int64) (txnErr error) {
	for _, one := range decided {
		for _, choice := range slices.Concat(one.Withdrawn, one.Ended, one.Chosen) {
			if err := choice.validate(); err != nil {
				return err
			}
		}
		if slices.ContainsFunc(one.Withdrawn, func(c RedactionChoice) bool { return c.Decision == DecisionRedact && !c.Text.IsForgotten() }) {
			return errors.New("store: a choice to redact is not taken back; only leaving the text in ends it; nothing was written")
		}
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to save redaction choices: %w; nothing was written", err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "save redaction choices")
	if err != nil {
		return err
	}
	defer endFn(&txnErr)
	// What is left in ends first, so an answer to redact the same text in another
	// session of the same request stays.
	for _, one := range decided {
		if err := noLongerLeftInOnConn(conn, one.SessionID, one.Secrets); err != nil {
			return err
		}
		for _, choice := range one.Withdrawn {
			if choice.Text.IsForgotten() {
				if err := endForgottenOnConn(conn, one.SessionID, choice, atMs); err != nil {
					return err
				}
				continue
			}
			if err := writeChoiceOnConn(conn, one.SessionID, `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND `+choice.sameKinds()+` AND name = ?3 AND rule = ?4 AND decision = ?5`, string(choice.Kind), choice.name(), choice.Rule, string(choice.Decision)); err != nil {
				return err
			}
		}
		for _, choice := range one.Ended {
			if err := writeChoiceOnConn(conn, one.SessionID, `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND kind = ?2 AND name = ?3 AND decision = 'redact'`, string(choice.Kind), choice.name()); err != nil {
				return err
			}
		}
		for _, choice := range one.Chosen {
			if choice.Decision == DecisionLeaveIn {
				if err := endRedactionOnConn(conn, one.SessionID, choice); err != nil {
					return err
				}
				if choice.Kind == ChoiceText {
					if err := endPlacesOnConn(conn, one.SessionID, choice.Text.Name); err != nil {
						return err
					}
				}
				if err := putChoiceOnConn(conn, one.SessionID, choice, atMs); err != nil {
					return err
				}
			}
		}
	}
	for _, one := range decided {
		for _, choice := range one.Chosen {
			if choice.Decision == DecisionRedact {
				if err := putRedactionOnConn(conn, one.SessionID, choice, atMs); err != nil {
					return err
				}
			}
		}
	}
	// A text that is redacted without a place to leave it in is redacted in every
	// place of the transcript, apart from those that the same request names.
	for _, one := range decided {
		for _, places := range one.Places {
			if len(places.At) == 0 {
				if err := endPlacesOnConn(conn, one.SessionID, places.Name); err != nil {
					return err
				}
			}
		}
	}
	for _, one := range decided {
		for _, places := range one.Places {
			if len(places.At) > 0 {
				if err := putPlacesOnConn(conn, one.SessionID, places, atMs); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func putPlacesOnConn(conn *sqlite.Conn, id ingest.SessionID, places redactchoice.LeftPlaces, atMs int64) error {
	return putChoiceOnConn(conn, id, RedactionChoice{Kind: kindPlaces, Decision: DecisionLeaveIn, Text: redactchoice.Text{Name: places.Name}, Seen: places.At}, atMs)
}

// endPlacesOnConn forgets the single places of a text in the whole transcript,
// because the person left it in as a whole, or redacted all of them.
func endPlacesOnConn(conn *sqlite.Conn, id ingest.SessionID, name findings.Digest) error {
	sessions, err := transcriptOnConn(conn, id)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		if err := writeChoiceOnConn(conn, session, `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND kind = ?2 AND name = ?3`, string(kindPlaces), name[:]); err != nil {
			return err
		}
	}
	return nil
}

func writeChoiceOnConn(conn *sqlite.Conn, id ingest.SessionID, query string, args ...any) error {
	if err := sqlitex.Execute(conn, query, &sqlitex.ExecOptions{Args: append([]any{string(id)}, args...)}); err != nil {
		return fmt.Errorf("store: write a redaction choice of session %s: %w; nothing was written; retry", id, err)
	}
	return nil
}

// sameKinds selects the rows about the same thing as a choice. The same text can
// be redacted by itself and as a whole message.
func (c RedactionChoice) sameKinds() string {
	if c.Kind == ChoiceText || c.Kind == ChoiceMessage {
		return `kind IN (?2, 'text', 'message')`
	}
	return `kind = ?2`
}

// endRedactionOnConn ends a redaction in every session of the transcript.
// Leaving every image in, or a kind of file, is about this session only.
func endRedactionOnConn(conn *sqlite.Conn, id ingest.SessionID, choice RedactionChoice) error {
	where := `session_id = ?1`
	if len(choice.name()) > 0 {
		where = `(session_id = ?1 OR session_id IN (` + sqlElsewhereRedacted + `))`
	}
	return writeChoiceOnConn(conn, id, `DELETE FROM session_redaction_choices WHERE `+where+` AND `+choice.sameKinds()+` AND name = ?3 AND decision = 'redact'`, string(choice.Kind), choice.name())
}

// endForgottenOnConn notes that the person has gone through a session after a
// prune. It ends the wait of this session only, whatever it holds: Peasant does
// not know the text, so it cannot say that the person saw it here. The note
// stays, because a session without one waits.
func endForgottenOnConn(conn *sqlite.Conn, id ingest.SessionID, choice RedactionChoice, atMs int64) error {
	choice.Seen = nil
	return putChoiceOnConn(conn, id, choice, atMs)
}

// putRedactionOnConn writes a choice to redact, which ends every choice to leave
// the same thing in. A text or an image is redacted in the whole transcript, so
// that ends in all of its sessions. Otherwise one of them would still say that a
// password in the text was left in.
func putRedactionOnConn(conn *sqlite.Conn, id ingest.SessionID, choice RedactionChoice, atMs int64) error {
	sessions := []ingest.SessionID{id}
	if len(choice.name()) > 0 {
		var err error
		if sessions, err = transcriptOnConn(conn, id); err != nil {
			return err
		}
	}
	for _, session := range sessions {
		if err := writeChoiceOnConn(conn, session, `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND `+choice.sameKinds()+` AND name = ?3 AND decision = 'leave_in'`, string(choice.Kind), choice.name()); err != nil {
			return err
		}
	}
	return putChoiceOnConn(conn, id, choice, atMs)
}

func putChoiceOnConn(conn *sqlite.Conn, id ingest.SessionID, choice RedactionChoice, atMs int64) error {
	return writeChoiceOnConn(conn, id, `INSERT OR REPLACE INTO session_redaction_choices(session_id, kind, name, rule, decision, forms, seen, chosen_at_ms) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)`,
		string(choice.Kind), choice.name(), choice.Rule, string(choice.Decision), encodeMarks(choice.Text.Forms), encodeAnchors(choice.Seen), atMs)
}

// With returns what the choices come to after SaveRedactionChoices wrote what
// was decided. id is the session the choices count in.
func (c RedactionChoices) With(id ingest.SessionID, decided []SessionChoices) RedactionChoices {
	without := func(list []RedactionChoice, choice RedactionChoice, decision Decision, rules bool) []RedactionChoice {
		return slices.DeleteFunc(slices.Clone(list), func(known RedactionChoice) bool {
			return known.Decision == decision && known.SameThing(choice) && (rules || known.Rule == choice.Rule)
		})
	}
	c.files = fileChoicesWith(c.files, id, decided)
	noLongerLeftIn := func(names ...findings.Digest) {
		c.LeftIn = slices.DeleteFunc(slices.Clone(c.LeftIn), func(name findings.Digest) bool { return slices.Contains(names, name) })
	}
	for _, one := range decided {
		noLongerLeftIn(one.Secrets...)
		for _, choice := range one.Withdrawn {
			if one.SessionID == id {
				c.Own = without(c.Own, choice, choice.Decision, false)
			}
		}
		for _, choice := range one.Ended {
			if one.SessionID == id {
				c.Own = slices.DeleteFunc(slices.Clone(c.Own), func(known RedactionChoice) bool {
					return known.Decision == DecisionRedact && known.Kind == choice.Kind && known.SameThing(choice)
				})
			}
		}
		for _, choice := range one.Chosen {
			if choice.Decision != DecisionLeaveIn || one.SessionID != id && len(choice.name()) == 0 {
				continue
			}
			if choice.Kind == ChoiceText && choice.Rule != redactchoice.InsideWord {
				c.LeftIn = append(slices.Clip(c.LeftIn), choice.Text.Name)
			}
			if choice.Kind == ChoiceText {
				c.setPlaces(redactchoice.LeftPlaces{Name: choice.Text.Name})
			}
			c.Own, c.Elsewhere = without(c.Own, choice, DecisionRedact, true), without(c.Elsewhere, choice, DecisionRedact, true)
			if one.SessionID == id {
				c.Own = append(without(c.Own, choice, DecisionLeaveIn, false), choice)
			}
		}
	}
	for _, one := range decided {
		for _, choice := range one.Chosen {
			if choice.Decision != DecisionRedact || one.SessionID != id && len(choice.name()) == 0 {
				continue
			}
			c.Own = without(c.Own, choice, DecisionLeaveIn, true)
			if noLongerLeftIn(choice.Text.Name); one.SessionID == id {
				c.Own = append(without(c.Own, choice, DecisionRedact, true), choice)
			} else {
				c.Elsewhere = append(without(c.Elsewhere, choice, DecisionRedact, true), choice)
			}
		}
		for _, places := range one.Places {
			if len(places.At) == 0 {
				c.setPlaces(places)
			}
		}
	}
	for _, one := range decided {
		for _, places := range one.Places {
			if one.SessionID == id && len(places.At) > 0 {
				c.setPlaces(places)
			}
		}
	}
	return c
}

func (c *RedactionChoices) setPlaces(places redactchoice.LeftPlaces) {
	c.Places = slices.DeleteFunc(slices.Clone(c.Places), func(known redactchoice.LeftPlaces) bool { return known.Name == places.Name })
	if len(places.At) > 0 {
		c.Places = append(c.Places, places)
	}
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
	if choices, err = redactionChoicesOnConn(conn, id); err != nil {
		return choices, err
	}
	return choices, s.addSecretsOnConn(ctx, conn, id, &choices)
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
	const columns = `SELECT kind, name, rule, decision, forms, seen, chosen_at_ms FROM session_redaction_choices WHERE `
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
				choice.Seen, choice.ChosenAtMs = decodeAnchors(blob(5)), stmt.ColumnInt64(6)
				if choice.Kind == kindPlaces {
					places := redactchoice.LeftPlaces{At: choice.Seen}
					copy(places.Name[:], blob(1))
					choices.Places = append(choices.Places, places)
					return nil
				}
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
	choices.takeKeptSecrets()
	choices.files, err = fileChoicesOnConn(conn, id)
	return choices, err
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
