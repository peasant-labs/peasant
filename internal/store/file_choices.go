package store

import (
	"fmt"
	"math"
	"slices"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// sqlAboutFiles is true of a choice about the files the agent loaded.
const sqlAboutFiles = `kind IN ('instructions','memory')`

// sqlTranscriptOf selects the sessions of the transcript a session belongs to: the
// ones above it, and every session below one of those. It reads the parent the
// store keeps for each session, which has an index: a person can answer for all
// their sessions at once, so walking up from every answer would take long. UNION
// ends the walk at a cycle.
const sqlTranscriptOf = `WITH RECURSIVE above(id) AS (
  SELECT ?1 UNION SELECT s.resolved_parent_id FROM above JOIN sessions s ON s.session_id = above.id WHERE s.parent_state = 'resolved'
), transcript(id) AS (
  SELECT id FROM above UNION SELECT s.session_id FROM transcript JOIN sessions s ON s.parent_state = 'resolved' AND s.resolved_parent_id = transcript.id
) `

// fileChoice is a saved answer about one kind of loaded file.
type fileChoice struct {
	RedactionChoice
	session ingest.SessionID
	// own is true for an answer about the very session that is read.
	own bool
}

func (c RedactionChoice) isAboutFiles() bool {
	return c.Kind == ChoiceInstructions || c.Kind == ChoiceMemory
}

// fileChoicesOnConn returns what the person said about the files the agent
// loaded, in a session and in the others of its transcript.
func fileChoicesOnConn(conn *sqlite.Conn, id ingest.SessionID) (saved []fileChoice, err error) {
	err = sqlitex.Execute(conn, sqlTranscriptOf+`SELECT c.kind, c.decision, c.chosen_at_ms, c.session_id
FROM transcript CROSS JOIN session_redaction_choices c ON c.session_id = transcript.id WHERE c.`+sqlAboutFiles, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			choice := RedactionChoice{Kind: ChoiceKind(stmt.ColumnText(0)), Decision: Decision(stmt.ColumnText(1)), ChosenAtMs: stmt.ColumnInt64(2)}
			session := ingest.SessionID(stmt.ColumnText(3))
			saved = append(saved, fileChoice{choice, session, session == id})
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: read what was chosen about the loaded files of session %s: %w", id, err)
	}
	return saved, nil
}

// countingFileChoices returns the choices that count in a session. A person
// answers for a transcript, so an answer given in one of its sessions counts in
// all of them, one that comes later included. Leaving files out wins, unless the
// person included them in this very session afterwards.
func countingFileChoices(saved []fileChoice) (counts []RedactionChoice) {
	for _, kind := range []ChoiceKind{ChoiceInstructions, ChoiceMemory} {
		of := func(decision Decision, own bool) (last fileChoice, ok bool) {
			for _, choice := range saved {
				if choice.Kind != kind || choice.Decision != decision || own && !choice.own {
					continue
				}
				if !ok || choice.ChosenAtMs > last.ChosenAtMs {
					last, ok = choice, true
				}
			}
			return last, ok
		}
		out, leaves := of(DecisionRedact, false)
		if own, includes := of(DecisionLeaveIn, true); includes && (!leaves || own.ChosenAtMs >= out.ChosenAtMs) {
			counts = append(counts, own.RedactionChoice)
		} else if leaves {
			counts = append(counts, out.RedactionChoice)
		} else if included, ok := of(DecisionLeaveIn, false); ok {
			counts = append(counts, included.RedactionChoice)
		}
	}
	return counts
}

// fileChoicesWith returns the choices about files after what was decided now. id
// is the session they are read for.
func fileChoicesWith(saved []fileChoice, id ingest.SessionID, decided []SessionChoices) []fileChoice {
	saved = slices.Clone(saved)
	for _, one := range decided {
		without := func(choice RedactionChoice) {
			saved = slices.DeleteFunc(saved, func(known fileChoice) bool { return known.session == one.SessionID && known.Kind == choice.Kind })
		}
		for _, choice := range one.Withdrawn {
			without(choice)
		}
		for _, choice := range one.Chosen {
			if choice.isAboutFiles() {
				without(choice)
				choice.ChosenAtMs = math.MaxInt64
				saved = append(saved, fileChoice{choice, one.SessionID, one.SessionID == id})
			}
		}
	}
	return saved
}

// keepFileChoicesOnConn gives each session of a transcript what counts in it as
// its own.
func keepFileChoicesOnConn(conn *sqlite.Conn, together []string) error {
	// All are read before one is written, because a session reads the others.
	counts := map[string][]RedactionChoice{}
	for _, id := range together {
		saved, err := fileChoicesOnConn(conn, ingest.SessionID(id))
		if err != nil {
			return err
		}
		counts[id] = countingFileChoices(saved)
	}
	for id, choices := range counts {
		for _, choice := range choices {
			if err := putChoiceOnConn(conn, ingest.SessionID(id), choice, choice.ChosenAtMs); err != nil {
				return err
			}
		}
	}
	return nil
}
