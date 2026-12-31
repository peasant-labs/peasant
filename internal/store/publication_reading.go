package store

import (
	"context"
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// RereadPublication is a published session whose transcript was read again after
// it was published.
type RereadPublication struct {
	// PublishedMs is when this computer got the answer that the session is
	// published. The receipt has the server's clock, which can't be compared
	// with the times below.
	PublishedMs int64
	// ReadMs, IndexerVersion and IndexFormat are of the reading the store holds.
	ReadMs         int64
	IndexerVersion int
	IndexFormat    int
	// Subagent is that another session started this one.
	Subagent bool
}

// TranscriptReading is one time a transcript was read into the store.
type TranscriptReading struct {
	IndexerVersion int
	IndexFormat    int
	// Entries is how many entries it had then.
	Entries int
	// HarvestStartedMs is when the harvest that read it began. What the
	// transcript held by then was read.
	HarvestStartedMs int64
}

// RereadPublications returns the named sessions of a harness that this account
// published and that were read again since. A publication without a local time
// is left out, and so is one that was deleted from this computer.
func (s *Store) RereadPublications(ctx context.Context, origin, owner string, harness ingest.Harness, sessionIDs []string) (map[string]RereadPublication, error) {
	out := make(map[string]RereadPublication)
	if len(sessionIDs) == 0 {
		return out, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the publications that were read again: acquire SQLite connection: %w", err)
	}
	defer s.pool.Put(conn)
	for start := 0; start < len(sessionIDs); start += indexFormatReadBatchSize {
		batch := sessionIDs[start:min(start+indexFormatReadBatchSize, len(sessionIDs))]
		query := `SELECT s.session_id, MAX(r.confirmed_at), s.indexed_at, s.index_version, COALESCE(s.index_format_version, 0), s.parent_state <> 'root'
FROM sessions s
JOIN session_publications p ON p.session_id = s.session_id
JOIN local_contribution_receipts r ON r.transcript_id = p.remote_transcript_id AND r.user_id = p.owner_user_id AND r.operation = 'publish'
WHERE p.village_origin = ? AND p.owner_user_id = ? AND p.transcript_url <> '' AND s.model_harness = ? AND s.indexed_at IS NOT NULL
AND s.session_id IN (` + sqlPlaceholders(len(batch)) + `)
GROUP BY s.session_id`
		err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{Args: append([]any{origin, owner, harness.String()}, sessionIDArgs(batch)...), ResultFunc: func(stmt *sqlite.Stmt) error {
			published, err := time.Parse(observationOrderedTimeLayout, stmt.ColumnText(1))
			if err != nil {
				return err
			}
			reread := RereadPublication{PublishedMs: published.UnixMilli(), ReadMs: stmt.ColumnInt64(2), IndexerVersion: stmt.ColumnInt(3), IndexFormat: stmt.ColumnInt(4), Subagent: stmt.ColumnBool(5)}
			if reread.ReadMs > reread.PublishedMs {
				out[stmt.ColumnText(0)] = reread
			}
			return nil
		}})
		if err != nil {
			return nil, fmt.Errorf("read the publications that were read again: %w", err)
		}
	}
	return out, nil
}

// ReadingBefore returns the last reading of a session that was in the store at a
// time, or nil when the harvest log doesn't say.
func (s *Store) ReadingBefore(ctx context.Context, sessionID string, atMs int64) (*TranscriptReading, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the harvest log of session %s: acquire SQLite connection: %w", sessionID, err)
	}
	defer s.pool.Put(conn)
	var reading *TranscriptReading
	// An attempt that failed can have changed the store, so it is no answer.
	err = sqlitex.ExecuteTransient(conn, `SELECT l.outcome, l.index_version, COALESCE(l.index_format_version, 0), l.entries_count,
(SELECT MIN(h.started_at) FROM ingest_log h WHERE h.started_at <= l.started_at AND h.finished_at >= l.finished_at)
FROM index_log l
WHERE l.session_id = ? AND l.outcome <> ? AND l.finished_at <= ?
ORDER BY l.finished_at DESC, l.id DESC LIMIT 1`, &sqlitex.ExecOptions{Args: []any{sessionID, ingest.IndexOutcomeSkipped.String(), atMs}, ResultFunc: func(stmt *sqlite.Stmt) error {
		outcome := ingest.IndexOutcome(stmt.ColumnText(0))
		if (outcome == ingest.IndexOutcomeIndexed || outcome == ingest.IndexOutcomeReindexed) && stmt.ColumnType(4) != sqlite.TypeNull {
			reading = &TranscriptReading{IndexerVersion: stmt.ColumnInt(1), IndexFormat: stmt.ColumnInt(2), Entries: stmt.ColumnInt(3), HarvestStartedMs: stmt.ColumnInt64(4)}
		}
		return nil
	}})
	if err != nil {
		return nil, fmt.Errorf("read the harvest log of session %s: %w", sessionID, err)
	}
	return reading, nil
}

// logUnloggedReading records the reading a session was published from, when the
// harvest that made it was stopped before it wrote its log. Without it, a later
// look at the log would take an earlier reading for the published one.
func logUnloggedReading(conn *sqlite.Conn, sessionID string) error {
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO index_log(session_id, provider, outcome, index_version, index_format_version, reason, started_at, finished_at)
SELECT s.session_id, s.model_harness, ?, s.index_version, s.index_format_version, 'logged when the session was published', s.indexed_at, s.indexed_at
FROM sessions s WHERE s.session_id = ? AND s.indexed_at IS NOT NULL
AND EXISTS (SELECT 1 FROM index_log l WHERE l.session_id = s.session_id)
AND NOT EXISTS (SELECT 1 FROM index_log l WHERE l.session_id = s.session_id AND l.index_version = s.index_version AND l.outcome <> ? AND l.finished_at >= s.indexed_at)`,
		&sqlitex.ExecOptions{Args: []any{ingest.IndexOutcomeReindexed.String(), sessionID, ingest.IndexOutcomeSkipped.String()}}); err != nil {
		return fmt.Errorf("log the reading session %s was published from: %w", sessionID, err)
	}
	return nil
}
