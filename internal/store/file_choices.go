package store

import (
	"fmt"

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
	own  bool
	atMs int64
}

// fileChoicesOnConn returns what counts in a session about the files the agent
// loaded. A person answers for a transcript, so an answer given in one of its
// sessions counts in all of them, one that comes later included. Leaving files
// out wins, unless the person included them in this very session afterwards.
func fileChoicesOnConn(conn *sqlite.Conn, id ingest.SessionID) ([]fileChoice, error) {
	var saved []fileChoice
	err := sqlitex.Execute(conn, sqlTranscriptOf+`SELECT c.kind, c.decision, c.chosen_at_ms, c.session_id = ?1
FROM transcript CROSS JOIN session_redaction_choices c ON c.session_id = transcript.id WHERE c.`+sqlAboutFiles, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			choice := RedactionChoice{Kind: ChoiceKind(stmt.ColumnText(0)), Decision: Decision(stmt.ColumnText(1))}
			saved = append(saved, fileChoice{choice, stmt.ColumnBool(3), stmt.ColumnInt64(2)})
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: read what was chosen about the loaded files of session %s: %w", id, err)
	}
	var counts []fileChoice
	for _, kind := range []ChoiceKind{ChoiceInstructions, ChoiceMemory} {
		of := func(decision Decision, own bool) (last fileChoice, ok bool) {
			for _, choice := range saved {
				if choice.Kind != kind || choice.Decision != decision || own && !choice.own {
					continue
				}
				if !ok || choice.atMs > last.atMs {
					last, ok = choice, true
				}
			}
			return last, ok
		}
		out, leaves := of(DecisionRedact, false)
		if own, includes := of(DecisionLeaveIn, true); includes && (!leaves || own.atMs >= out.atMs) {
			counts = append(counts, own)
		} else if leaves {
			counts = append(counts, out)
		} else if included, ok := of(DecisionLeaveIn, false); ok {
			counts = append(counts, included)
		}
	}
	return counts, nil
}

// keepFileChoicesOnConn gives each session of a transcript what counts in it as
// its own.
func keepFileChoicesOnConn(conn *sqlite.Conn, together []string) error {
	// All are read before one is written, because a session reads the others.
	counts := map[string][]fileChoice{}
	for _, id := range together {
		choices, err := fileChoicesOnConn(conn, ingest.SessionID(id))
		if err != nil {
			return err
		}
		counts[id] = choices
	}
	for id, choices := range counts {
		for _, choice := range choices {
			if err := sqlitex.Execute(conn, `INSERT OR REPLACE INTO session_redaction_choices(session_id, kind, name, rule, decision, forms, seen, chosen_at_ms) VALUES (?1, ?2, x'', '', ?3, x'', x'', ?4)`, &sqlitex.ExecOptions{
				Args: []any{id, string(choice.Kind), string(choice.Decision), choice.atMs},
			}); err != nil {
				return fmt.Errorf("keep what was chosen about the loaded files of session %s: %w", id, err)
			}
		}
	}
	return nil
}
