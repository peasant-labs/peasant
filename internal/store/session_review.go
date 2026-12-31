package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// AgentState is where a person's agent is in reading a session for them. It is
// a closed set.
type AgentState string

const (
	AgentNotAsked AgentState = "not_asked"
	AgentWaiting  AgentState = "waiting"
	AgentReading  AgentState = "reading"
	AgentDone     AgentState = "done"
	AgentStopped  AgentState = "stopped"
)

// AllAgentStates is the closed set of agent states.
var AllAgentStates = []AgentState{AgentNotAsked, AgentWaiting, AgentReading, AgentDone, AgentStopped}

// SessionReview is the copy of a session a person looks at before publishing.
// The store keeps its generation until the review is replaced or removed, so
// what is published later is that copy, also when the session has grown.
type SessionReview struct {
	SessionID    ingest.SessionID
	GenerationID string
	// Input is the session's details as they were, as JSON. The entries are not
	// in it: they are read from the generation.
	Input []byte
	// PolicyDigest is the redaction policy the person saw.
	PolicyDigest string
	ReviewedAtMs int64
	AgentState   AgentState
	Agent        string
}

// ErrNoReview says that no copy of the session is under review.
var ErrNoReview = errors.New("no copy of this session is under review")

// SaveSessionReview starts a review of the active generation, in place of an
// earlier one. A generation only the earlier review kept is left for the next
// sweep.
func (s *Store) SaveSessionReview(ctx context.Context, review SessionReview) (txnErr error) {
	if !isLowerHexDigest(review.PolicyDigest) || len(review.Input) == 0 {
		return fmt.Errorf("store: start a review of session %s: the review names no redaction policy or no session details; nothing was written", review.SessionID)
	}
	return s.writeReview(ctx, review.SessionID, "start a review", func(conn *sqlite.Conn) error {
		active, err := readActiveGenerationOnConn(conn, review.SessionID)
		if err != nil {
			return err
		}
		if active == nil || *active != review.GenerationID {
			return fmt.Errorf("store: start a review of session %s: %w; nothing was written; read the session again", review.SessionID, ErrGenerationNotActive)
		}
		if err := sqlitex.Execute(conn, sqlReleaseReviewedGeneration, &sqlitex.ExecOptions{Args: []any{string(review.SessionID)}}); err != nil {
			return err
		}
		return sqlitex.Execute(conn, `INSERT OR REPLACE INTO session_reviews(session_id, generation_id, input, policy_digest, reviewed_at_ms, agent_state, agent) VALUES (?, ?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{
			Args: []any{string(review.SessionID), review.GenerationID, review.Input, review.PolicyDigest, review.ReviewedAtMs, string(AgentNotAsked), ""},
		})
	})
}

// sqlReleaseReviewedGeneration flags a session for the sweep when its review
// holds a generation that nothing else does.
const sqlReleaseReviewedGeneration = `UPDATE sessions SET content_sweep_pending = 1 WHERE session_id = ?1 AND EXISTS (
  SELECT 1 FROM session_reviews r WHERE r.session_id = ?1 AND r.generation_id IS NOT sessions.active_generation_id)`

// SetAgentState notes where the person's agent is. Suggestions are only
// expected between waiting and done, and a person can stop waiting at any time.
func (s *Store) SetAgentState(ctx context.Context, id ingest.SessionID, state AgentState, agent string) error {
	if !slices.Contains(AllAgentStates, state) {
		return fmt.Errorf("store: the agent state %q is not one of %v; nothing was written", state, AllAgentStates)
	}
	return s.writeReview(ctx, id, "note where the agent is", func(conn *sqlite.Conn) error {
		if err := sqlitex.Execute(conn, `UPDATE session_reviews SET agent_state = ?2, agent = CASE WHEN ?3 = '' THEN agent ELSE ?3 END WHERE session_id = ?1`, &sqlitex.ExecOptions{Args: []any{string(id), string(state), agent}}); err != nil {
			return err
		}
		if conn.Changes() == 0 {
			return fmt.Errorf("session %s: %w", id, ErrNoReview)
		}
		return nil
	})
}

// DeleteSessionReview ends the review of a session. A session without one is
// not an error. The saved choices stay.
func (s *Store) DeleteSessionReview(ctx context.Context, id ingest.SessionID) error {
	return s.writeReview(ctx, id, "end the review", func(conn *sqlite.Conn) error {
		for _, statement := range []string{sqlReleaseReviewedGeneration, `DELETE FROM session_reviews WHERE session_id = ?1`} {
			if err := sqlitex.Execute(conn, statement, &sqlitex.ExecOptions{Args: []any{string(id)}}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) writeReview(ctx context.Context, id ingest.SessionID, what string, write func(*sqlite.Conn) error) (txnErr error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to %s of session %s: %w; nothing was written", what, id, err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, what+" of session "+id.String())
	if err != nil {
		return err
	}
	defer endFn(&txnErr)
	if err := write(conn); err != nil {
		return fmt.Errorf("store: %s of session %s: %w", what, id, err)
	}
	return nil
}

// SessionReview returns the review of a session, or ok == false.
func (s *Store) SessionReview(ctx context.Context, id ingest.SessionID) (review SessionReview, ok bool, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return SessionReview{}, false, fmt.Errorf("store: take connection to read the review of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	err = sqlitex.Execute(conn, `SELECT generation_id, input, policy_digest, reviewed_at_ms, agent_state, agent FROM session_reviews WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			ok = true
			review = SessionReview{
				SessionID: id, GenerationID: stmt.ColumnText(0), Input: make([]byte, stmt.ColumnLen(1)), PolicyDigest: stmt.ColumnText(2),
				ReviewedAtMs: stmt.ColumnInt64(3), AgentState: AgentState(stmt.ColumnText(4)), Agent: stmt.ColumnText(5),
			}
			stmt.ColumnBytes(1, review.Input)
			return nil
		},
	})
	if err != nil {
		return SessionReview{}, false, fmt.Errorf("store: read the review of session %s: %w", id, err)
	}
	return review, ok, nil
}

// ReviewedSnapshot reads the generation under review in full, with every entry
// checked against its digest.
func (s *Store) ReviewedSnapshot(ctx context.Context, id ingest.SessionID, generationID string) (snapshot indexformat.ReadSnapshot, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return snapshot, fmt.Errorf("store: take connection to read the reviewed copy of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&err)
	saved := false
	if err := sqlitex.Execute(conn, `SELECT 1 FROM session_generations WHERE session_id = ? AND generation_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id), generationID}, ResultFunc: func(*sqlite.Stmt) error { saved = true; return nil },
	}); err != nil {
		return snapshot, fmt.Errorf("store: look up the reviewed copy of session %s: %w", id, err)
	}
	if !saved {
		return snapshot, fmt.Errorf("store: read the reviewed copy of session %s: %w; review the session again", id, ErrNoReview)
	}
	return harmonizedReadSnapshotModeOnConn(conn, id, generationID, true)
}

// ActiveGenerationID returns the generation a session is read from, or "" when
// it has none in the database.
func (s *Store) ActiveGenerationID(ctx context.Context, id ingest.SessionID) (string, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return "", fmt.Errorf("store: take connection to read the active generation of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	active, err := readActiveGenerationOnConn(conn, id)
	if err != nil || active == nil {
		return "", err
	}
	return *active, nil
}
