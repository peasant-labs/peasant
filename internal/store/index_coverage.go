package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// sessionsWithoutEntriesChunkSize bounds one entries-membership IN-list below
// the SQLite variable limit, the same conservative ceiling the classifier
// prefetch uses. The failed set behind a forced rebuild can name thousands of
// sessions, so the membership read walks it in chunks of this size rather than
// binding it all at once.
const sessionsWithoutEntriesChunkSize = 900

var _ ingest.IndexCoverageReader = (*Store)(nil)

// sessionMembershipChunkQuery runs ONE chunk's stored-entry membership read and
// reports each session that holds at least one session_entries row. It exists
// as a per-store seam because SQLite offers no portable way to fail one
// statement on demand, and the all-or-nothing contract - a later chunk that
// fails discards the chunks that already succeeded - must be exercised against
// the real chunk loop. Production stores leave it nil.
type sessionMembershipChunkQuery func(conn *sqlite.Conn, chunk []ingest.SessionID, record func(ingest.SessionID)) error

// ReadableSessionIDs names the sessions the store holds with a transcript. A
// session whose row was stored and whose transcript was not is left out.
func (s *Store) ReadableSessionIDs(ctx context.Context) (map[string]bool, error) {
	stored, err := s.AllSessionIDs(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]ingest.SessionID, len(stored))
	for i, id := range stored {
		ids[i] = ingest.SessionID(id)
	}
	empty, err := s.SessionsWithoutEntries(ctx, ids)
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(stored))
	for _, id := range ids {
		if !empty[id] {
			readable[id.String()] = true
		}
	}
	return readable, nil
}

// SessionsWithoutEntries reports which of the given sessions hold no
// session_entries rows. Every distinct requested session is present in the
// answer: true means no entries rows exist for it, false means at least one
// does. Sessions never requested are never present.
//
// The read is one SELECT DISTINCT per chunk over the requested IDs: no
// per-session savepoint, no per-session round trip. An empty request answers
// empty without touching a connection.
func (s *Store) SessionsWithoutEntries(ctx context.Context, sessionIDs []ingest.SessionID) (map[ingest.SessionID]bool, error) {
	without := make(map[ingest.SessionID]bool, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return without, nil
	}
	distinct := make([]ingest.SessionID, 0, len(sessionIDs))
	for _, id := range sessionIDs {
		if _, seen := without[id]; seen {
			continue
		}
		without[id] = true
		distinct = append(distinct, id)
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: SessionsWithoutEntries: take connection for %d session(s): %w; no membership was reported; check the analytics store is open and retry", len(distinct), err)
	}
	defer s.pool.Put(conn)

	for start := 0; start < len(distinct); start += sessionsWithoutEntriesChunkSize {
		end := start + sessionsWithoutEntriesChunkSize
		if end > len(distinct) {
			end = len(distinct)
		}
		if err := s.readSessionsWithoutEntriesChunk(conn, distinct[start:end], without); err != nil {
			// All-or-nothing: a chunk that fails discards every earlier
			// chunk's rows, so the caller can never read a partial count.
			return nil, fmt.Errorf("store: SessionsWithoutEntries: read entries membership for sessions %d-%d of %d: %w; no membership was reported; re-run the harvest, and if the failure persists check the analytics store is readable",
				start, end, len(distinct), err)
		}
	}
	return without, nil
}

// readSessionsWithoutEntriesChunk reads one chunk's membership into without.
// It runs the real SQLite query unless a test installed a chunk seam.
func (s *Store) readSessionsWithoutEntriesChunk(conn *sqlite.Conn, chunk []ingest.SessionID, without map[ingest.SessionID]bool) error {
	record := func(id ingest.SessionID) { without[id] = false }
	if s.sessionMembershipChunk != nil {
		return s.sessionMembershipChunk(conn, chunk, record)
	}
	placeholders := make([]string, len(chunk))
	args := make([]any, len(chunk))
	for i, id := range chunk {
		placeholders[i] = "?"
		args[i] = string(id)
	}
	// Membership spans both representations: mirror rows for legacy and
	// file-backed sessions, active-generation mapping rows for harmonized
	// ones (whose mirror rows are gone).
	query := `SELECT DISTINCT session_id FROM session_entries WHERE session_id IN (` + strings.Join(placeholders, ",") + `)
UNION SELECT DISTINCT m.session_id FROM session_generation_entries m
JOIN sessions s ON s.session_id = m.session_id
WHERE m.session_id IN (` + strings.Join(placeholders, ",") + `)
AND ` + activeRowsOfM(conn) + ` AND m.partition_id = 0`
	args = append(args, args...)
	return sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			record(ingest.SessionID(stmt.ColumnText(0)))
			return nil
		},
	})
}
