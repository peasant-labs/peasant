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
	"github.com/peasant-labs/schema"
)

// AgentState is where a person's agent is in reading a session for them. It is
// a closed set.
type AgentState string

const (
	AgentNotAsked AgentState = "not_asked"
	AgentWaiting  AgentState = "waiting"
	AgentReading  AgentState = "reading"
	AgentDone     AgentState = "done"
	AgentStopped  AgentState = "not_waiting"
)

// AllAgentStates is the closed set of agent states.
var AllAgentStates = []AgentState{AgentNotAsked, AgentWaiting, AgentReading, AgentDone, AgentStopped}

// SessionReview says what a person looked at before publishing: the saved
// generation, the redaction rules, their choices and the digest of what came
// out. It holds no text. The one copy of the transcript stays the generation,
// which the store keeps until the review is replaced or removed. A publish makes
// the text again from it and compares the digest.
type SessionReview struct {
	SessionID    ingest.SessionID
	GenerationID string
	// PolicyDigest is the redaction policy the review started with.
	PolicyDigest string
	// ChoicesDigest and OutputDigest name what the person was last shown as the
	// result. Both are "" before that.
	ChoicesDigest string
	OutputDigest  string
	ReviewedAtMs  int64
	AgentState    AgentState
	Agent         string
}

// ErrNoReview says that no copy of the session is under review.
var ErrNoReview = errors.New("no copy of this session is under review")

// ErrReviewNeedsManagedCopy says that the store holds the session in the form of
// an older version, which cannot be kept while the session grows.
var ErrReviewNeedsManagedCopy = errors.New("the stored copy of this session is in an older form; run `peasant harvest index --force` to read it again")

// StartSessionReview starts a review of the session as it is now, in place of
// an earlier one, and returns it. A generation only the earlier review kept is
// left for the next sweep.
func (s *Store) StartSessionReview(ctx context.Context, id ingest.SessionID, policyDigest string, atMs int64) (review SessionReview, err error) {
	if !isLowerHexDigest(policyDigest) {
		return review, fmt.Errorf("store: start a review of session %s: no redaction policy was named; nothing was written", id)
	}
	err = s.writeReview(ctx, id, "start a review", func(conn *sqlite.Conn) error {
		input, err := s.committedPublicationInputOnConn(ctx, conn, id, ingest.SessionReadSelection{})
		if err != nil {
			return err
		}
		if input.Readiness != ingest.PublicationReady {
			return fmt.Errorf("the session is not ready to publish: %w", ErrNoReview)
		}
		if _, managed, err := harmonizedActiveOnConn(conn, id); err != nil {
			return err
		} else if !managed || input.Generation == nil {
			return ErrReviewNeedsManagedCopy
		}
		review = SessionReview{SessionID: id, GenerationID: input.Generation.GenerationID, PolicyDigest: policyDigest, ReviewedAtMs: atMs, AgentState: AgentNotAsked}
		if err := sqlitex.Execute(conn, sqlReleaseReviewedGeneration, &sqlitex.ExecOptions{Args: []any{string(id)}}); err != nil {
			return err
		}
		return sqlitex.Execute(conn, `INSERT OR REPLACE INTO session_reviews(session_id, generation_id, policy_digest, choices_digest, output_digest, reviewed_at_ms, agent_state, agent) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{
			Args: []any{string(id), review.GenerationID, policyDigest, review.ChoicesDigest, review.OutputDigest, atMs, string(review.AgentState), review.Agent},
		})
	})
	if err != nil {
		return SessionReview{}, err
	}
	return review, nil
}

// SetReviewOutput notes what the person was shown as the result.
func (s *Store) SetReviewOutput(ctx context.Context, id ingest.SessionID, policyDigest, choicesDigest, outputDigest string) error {
	if !isLowerHexDigest(policyDigest) || !isLowerHexDigest(outputDigest) || choicesDigest != NoRedactionChoices && !isLowerHexDigest(choicesDigest) {
		return fmt.Errorf("store: note the result of the review of session %s: a digest is missing; nothing was written", id)
	}
	return s.updateReview(ctx, id, "note the result", `policy_digest = ?2, choices_digest = ?3, output_digest = ?4`, policyDigest, choicesDigest, outputDigest)
}

// WithReviewedPublicationInput gives fn the input of a publication of the copy
// under review. The entries are those of its generation. The other details of
// the session are the current ones, and when the session has grown, what they
// measure is measured again on the reviewed entries. withChoices applies what
// the person chose, as a publish does. Without it the input is the session as
// recorded.
//
// The store may change between two reads, so fn gets the review the input
// belongs to.
func (s *Store) WithReviewedPublicationInput(ctx context.Context, id ingest.SessionID, withChoices bool, fn func(SessionReview, ingest.PublicationInputBundle) error) error {
	review, input, err := s.reviewedPublicationInput(ctx, id, withChoices)
	if err != nil {
		return fmt.Errorf("store: read the reviewed copy of session %s: %w", id, err)
	}
	return fn(review, input)
}

func (s *Store) reviewedPublicationInput(ctx context.Context, id ingest.SessionID, withChoices bool) (review SessionReview, input ingest.PublicationInputBundle, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return review, input, err
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&err)
	if review, err = sessionReviewOnConn(conn, id); err != nil {
		return review, input, err
	}
	// A newer copy that is not complete yet does not change the reviewed one.
	if input, err = s.committedPublicationInputOnConn(ctx, conn, id, ingest.SessionReadSelection{LastGood: true}); err != nil {
		return review, input, err
	}
	if input.Readiness != ingest.PublicationReady || input.Generation == nil {
		return review, input, ErrReviewNeedsManagedCopy
	}
	if input.Generation.GenerationID != review.GenerationID {
		snapshot, err := harmonizedReadSnapshotModeOnConn(conn, id, review.GenerationID, true)
		if err != nil {
			return review, input, err
		}
		useOlderGeneration(&input, snapshot)
	}
	if withChoices {
		err = s.applySavedChoicesOnConn(ctx, conn, id, &input)
	}
	return review, input, err
}

// useOlderGeneration puts the entries of an older generation into an input. The
// counts, the tokens and the quality of the session are about the newer
// messages too, so they are measured on the older entries or left out.
func useOlderGeneration(input *ingest.PublicationInputBundle, snapshot indexformat.ReadSnapshot) {
	// As in the read of the active copy, the entries of the details carry no
	// reference into the generation.
	input.Entries = slices.Clone(snapshot.Main.Entries)
	for i := range input.Entries {
		input.Entries[i].SourceEntryRef, input.Entries[i].Provenance = "", nil
	}
	turns := ingest.EntriesToTurns(snapshot.Main.Entries)
	conversation := int64(ingest.ConversationTurnCount(turns))
	times := snapshot.Metadata.Timestamp
	stats := schema.SessionStats{
		TurnCount: len(turns), ConversationTurnCount: &conversation, SubagentCount: len(snapshot.Metadata.Subagents), DurationMs: max(times.End-times.Start, 0),
	}
	for _, entry := range snapshot.Main.Entries {
		if entry.EntryType == schema.EntryTypeToolUse {
			stats.ToolCallCount++
		}
		if entry.TokensIn != nil {
			stats.TokensIn += *entry.TokensIn
		}
		if entry.TokensOut != nil {
			stats.TokensOut += *entry.TokensOut
		}
	}
	input.Metadata.Stats, input.Metadata.Timestamp = stats, times
	// A commit or a subagent session that came later belongs to the newer
	// messages.
	input.Metadata.Git.Commits, input.Metadata.Subagents = snapshot.Metadata.Git.Commits, snapshot.Metadata.Subagents
	reviewed := map[string]bool{}
	for _, commit := range snapshot.Metadata.Git.Commits {
		reviewed[commit.Hash] = true
	}
	input.Associations = slices.DeleteFunc(slices.Clone(input.Associations), func(a schema.PublishedAssociation) bool { return !reviewed[a.ObservedCommitHash] })
	snapshot.Metadata.Stats = stats
	snapshot.Session.TurnCount, snapshot.Session.ToolCallCount = stats.TurnCount, stats.ToolCallCount
	snapshot.Session.ConversationTurnCount, snapshot.Session.InputSubmissionCount = &conversation, nil
	if input.Quality != nil {
		input.Quality = &schema.QualityMetrics{TitleGenerated: input.Quality.TitleGenerated}
	}
	input.Generation = &snapshot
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
	return s.updateReview(ctx, id, "note where the agent is", `agent_state = ?2, agent = CASE WHEN ?3 = '' THEN agent ELSE ?3 END`, string(state), agent)
}

func (s *Store) updateReview(ctx context.Context, id ingest.SessionID, what, set string, args ...any) error {
	return s.writeReview(ctx, id, what, func(conn *sqlite.Conn) error {
		if err := sqlitex.Execute(conn, `UPDATE session_reviews SET `+set+` WHERE session_id = ?1`, &sqlitex.ExecOptions{Args: append([]any{string(id)}, args...)}); err != nil {
			return err
		}
		if conn.Changes() == 0 {
			return ErrNoReview
		}
		return nil
	})
}

// SetReviewPolicy notes that the review goes on under another redaction policy.
// It is for a change the person made in the review itself.
func (s *Store) SetReviewPolicy(ctx context.Context, id ingest.SessionID, from, to string) error {
	if !isLowerHexDigest(to) {
		return fmt.Errorf("store: change the policy of the review of session %s: no redaction policy was named; nothing was written", id)
	}
	return s.writeReview(ctx, id, "change the policy of the review", func(conn *sqlite.Conn) error {
		return sqlitex.Execute(conn, `UPDATE session_reviews SET policy_digest = ?3 WHERE session_id = ?1 AND policy_digest = ?2`, &sqlitex.ExecOptions{Args: []any{string(id), from, to}})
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

// SessionReview returns the review of a session, or ErrNoReview.
func (s *Store) SessionReview(ctx context.Context, id ingest.SessionID) (SessionReview, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return SessionReview{}, fmt.Errorf("store: take connection to read the review of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	return sessionReviewOnConn(conn, id)
}

func sessionReviewOnConn(conn *sqlite.Conn, id ingest.SessionID) (review SessionReview, err error) {
	found := false
	err = sqlitex.Execute(conn, `SELECT generation_id, policy_digest, choices_digest, output_digest, reviewed_at_ms, agent_state, agent FROM session_reviews WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			review = SessionReview{
				SessionID: id, GenerationID: stmt.ColumnText(0), PolicyDigest: stmt.ColumnText(1), ChoicesDigest: stmt.ColumnText(2),
				OutputDigest: stmt.ColumnText(3), ReviewedAtMs: stmt.ColumnInt64(4), AgentState: AgentState(stmt.ColumnText(5)), Agent: stmt.ColumnText(6),
			}
			return nil
		},
	})
	if err != nil {
		return SessionReview{}, fmt.Errorf("store: read the review of session %s: %w", id, err)
	}
	if !found {
		return SessionReview{}, fmt.Errorf("store: session %s: %w", id, ErrNoReview)
	}
	return review, nil
}

// ReviewChanges says how the session as it is now differs from the copy under
// review.
type ReviewChanges struct {
	// NewMessages counts the messages of the person and the agent that came
	// after the reviewed copy.
	NewMessages int
	// Changed is true when the reviewed part is not the start of the session any
	// more, for example because its text was read again and is another one.
	Changed bool
	// Active names the copy the session has now.
	Active string
}

// ReviewChanges compares the copy under review with the active one.
func (s *Store) ReviewChanges(ctx context.Context, id ingest.SessionID) (changes ReviewChanges, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return changes, fmt.Errorf("store: take connection to compare the review of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	end := sqlitex.Save(conn)
	defer end(&err)
	review, err := sessionReviewOnConn(conn, id)
	if err != nil {
		return changes, err
	}
	active, managed, err := harmonizedActiveOnConn(conn, id)
	if err != nil {
		return changes, err
	}
	if !managed {
		return ReviewChanges{Changed: true}, nil
	}
	if active == review.GenerationID {
		return ReviewChanges{Active: active}, nil
	}
	reviewedRows, err := rowsGenerationIDOnConn(conn, id, review.GenerationID)
	if err != nil {
		return changes, err
	}
	activeRows, err := rowsGenerationIDOnConn(conn, id, active)
	if err != nil {
		return changes, err
	}
	const rowsOf = `SELECT b.* FROM session_generation_entries m JOIN session_entry_bodies b ON b.session_id = m.session_id AND b.body_digest = m.body_digest
  WHERE m.session_id = ?1 AND m.partition_id = 0 AND m.generation_id = `
	err = sqlitex.Execute(conn, `WITH reviewed AS (`+rowsOf+`?2), active AS (`+rowsOf+`?3)
SELECT EXISTS (SELECT 1 FROM reviewed r WHERE NOT EXISTS (SELECT 1 FROM active a WHERE a.entry_index = r.entry_index AND `+sqlSameEntryText("a", "r")+`)),
  (SELECT COUNT(*) FROM active a WHERE a.entry_index > (SELECT COALESCE(MAX(entry_index), -1) FROM reviewed)
     AND a.depth = 0 AND a.role IN ('user', 'assistant') AND a.entry_type = 'text')`, &sqlitex.ExecOptions{
		Args: []any{string(id), reviewedRows, activeRows},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			changes = ReviewChanges{Changed: stmt.ColumnInt(0) != 0, NewMessages: stmt.ColumnInt(1), Active: active}
			return nil
		},
	})
	if err != nil {
		return ReviewChanges{}, fmt.Errorf("store: compare the review of session %s with the session as it is now: %w", id, err)
	}
	return changes, nil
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
