package store

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

const sqlUpdateIndexState = `UPDATE sessions SET index_version = ?, indexed_at = ?, session_entries_hash = NULL, indexed_input_hash = NULL, indexed_publication_capture_revision = 0 WHERE session_id = ?`

const sqlUpdateIndexStateWithSessionEntriesHash = `UPDATE sessions SET index_version = ?, indexed_at = ?, session_entries_hash = ?, indexed_input_hash = ?, indexed_publication_capture_revision = 0 WHERE session_id = ?`

// validateIndexerRevisionOnConn runs under the same transaction as entry writes.
// A force or source refresh must not replace output produced by a newer parser.
func validateIndexerRevisionOnConn(conn *sqlite.Conn, sessionID ingest.SessionID, version int) error {
	found := false
	if err := sqlitex.ExecuteTransient(conn, "SELECT index_version FROM sessions WHERE session_id = ?", &sqlitex.ExecOptions{
		Args: []any{string(sessionID)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			if stored := stmt.ColumnInt(0); stored > version {
				return fmt.Errorf("session %s was indexed by revision %d, newer than this writer's revision %d; use a newer Peasant build to refresh it without losing parser output", sessionID, stored, version)
			}
			return nil
		},
	}); err != nil {
		return fmt.Errorf("store: validate indexer revision before replacing entries: %w", err)
	}
	if !found {
		return fmt.Errorf("store: cannot index session %s before its metadata is stored; import the session and retry", sessionID)
	}
	return nil
}

// UpdateIndexState is a legacy stamp-only write. It sets the producer and time
// but clears output/input proofs that it cannot bind to an atomic entry write.
func (s *Store) UpdateIndexState(ctx context.Context, sessionID ingest.SessionID, version int, indexedAtMs int64) (err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection: %w", err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "stamp the index state of session "+sessionID.String())
	if err != nil {
		return err
	}
	defer endFn(&err)
	if err := validateIndexerRevisionOnConn(conn, sessionID, version); err != nil {
		return err
	}

	if err := sqlitex.ExecuteTransient(conn, sqlUpdateIndexState, &sqlitex.ExecOptions{
		Args: []any{version, indexedAtMs, string(sessionID)},
	}); err != nil {
		return fmt.Errorf("store: update index state for %s: %w", sessionID, err)
	}
	return nil
}

// UpdateIndexStateWithSessionEntriesHash is a legacy stamp-only write. It records
// the supplied producer and output digest but clears the indexed input proof;
// only IndexSessionEntryBatch binds captured input to the matching entry write.
func (s *Store) UpdateIndexStateWithSessionEntriesHash(ctx context.Context, sessionID ingest.SessionID, version int, indexedAtMs int64, sessionEntriesHash string) (err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection: %w", err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "stamp the index state of session "+sessionID.String())
	if err != nil {
		return err
	}
	defer endFn(&err)
	if err := validateIndexerRevisionOnConn(conn, sessionID, version); err != nil {
		return err
	}

	if err := updateIndexStateWithSessionEntriesHashOnConn(conn, sessionID, version, indexedAtMs, sessionEntriesHash, nil); err != nil {
		return err
	}
	return nil
}

func updateIndexStateWithSessionEntriesHashOnConn(conn *sqlite.Conn, sessionID ingest.SessionID, version int, indexedAtMs int64, sessionEntriesHash string, indexedInputHash *string) error {
	var inputHash any
	if indexedInputHash != nil {
		inputHash = *indexedInputHash
	}
	if err := sqlitex.ExecuteTransient(conn, sqlUpdateIndexStateWithSessionEntriesHash, &sqlitex.ExecOptions{
		Args: []any{version, indexedAtMs, sessionEntriesHash, inputHash, string(sessionID)},
	}); err != nil {
		return fmt.Errorf("store: update index state and session_entries_hash for %s: %w", sessionID, err)
	}
	return nil
}

// buildListStaleIndexSessionsQuery renders the stale-index work list for the
// given targets and scope. Production and its query-plan guard call the same
// builder, so the guarded statement is the statement production runs.
func buildListStaleIndexSessionsQuery(targets map[ingest.Harness]ingest.HarvesterVersions, scope ingest.StoreScope) (string, []any, error) {
	if len(targets) == 0 {
		return "", nil, nil
	}
	conditions := make([]string, 0, len(targets))
	args := make([]any, 0, len(targets)*7)
	for _, harness := range slices.Sorted(maps.Keys(targets)) {
		target := targets[harness]
		version := target.IndexerVersion
		if !harness.IsKnown() || version < 1 {
			return "", nil, fmt.Errorf("store: select stale indexes: harness %q has invalid indexer target %d; supply registered positive harvester versions", harness, version)
		}
		condition := "(s.model_harness = ? AND "
		args = append(args, string(harness))
		origin, limited := ingest.GenerationTargetOrigin(harness)
		if limited && target.IndexVersion > 1 {
			baseline := ingest.HarvesterVersionRegistry[harness]
			if baseline.IndexerVersion > 0 && baseline.IndexerVersion < version {
				// The managed-generation target applies only to sessions stored
				// from one origin; a session of any other origin settles at the
				// baseline indexer target.
				condition += "(s.index_version < ? OR (s.index_version < ? AND EXISTS (SELECT 1 FROM session_content_captures c WHERE c.session_id = s.session_id AND c.transcript_origin = ?)))"
				args = append(args, baseline.IndexerVersion, version, int(origin))
			} else {
				condition += "s.index_version < ?"
				args = append(args, version)
			}
		} else {
			condition += "s.index_version < ?"
			args = append(args, version)
		}
		if clause, clauseArgs := latestAttemptSettledClause("s", target); clause != "" {
			condition += " AND " + clause
			args = append(args, clauseArgs...)
		}
		// An active incomplete_new generation intentionally leaves
		// sessions.index_version at 0 until the session settles; any real
		// source change enters through discovery rather than stale-index
		// selection.
		incompleteClause, incompleteArg := activeIncompleteNewClause("s")
		condition += " AND " + incompleteClause
		args = append(args, incompleteArg)
		conditions = append(conditions, condition+")")
	}
	predicate, narrowedArgs := narrowedSessionPredicate("s", scope)
	args = append(args, narrowedArgs...)
	where, err := scopedWhere(conditions, predicate)
	if err != nil {
		return "", nil, err
	}
	return "SELECT s.session_id FROM sessions s WHERE " + where + " ORDER BY s.session_id", args, nil
}

// ListStaleIndexSessions selects only registered harness targets. The legacy SQL
// index_version column records the actual indexer revision, not an index format.
//
// A session whose latest attempt has fully settled against the
// harness's producer and adapter targets is excluded: its attempt is known to
// consume the current pair under the current build, so re-parsing it would be
// pure churn. A facet that moved (a newer pair, a producer or adapter target
// bump) keeps the session selected, and the following run replaces the latest
// attempt once.
func (s *Store) ListStaleIndexSessions(ctx context.Context, targets map[ingest.Harness]ingest.HarvesterVersions, scope ingest.StoreScope) ([]ingest.SessionID, error) {
	if err := scope.Validate("ListStaleIndexSessions"); err != nil {
		return nil, err
	}
	if narrowedSessionsEmpty(scope) {
		return nil, nil
	}
	query, args, err := buildListStaleIndexSessionsQuery(targets, scope)
	if err != nil {
		return nil, err
	}
	if query == "" {
		return nil, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection: %w", err)
	}
	defer s.pool.Put(conn)

	var sessions []ingest.SessionID
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			raw := stmt.ColumnText(0)
			sid, err := ingest.NewSessionID(raw)
			if err != nil {
				// Skip invalid session IDs (should not happen in practice).
				return nil
			}
			sessions = append(sessions, sid)
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: list stale index sessions: %w", err)
	}
	return sessions, nil
}
