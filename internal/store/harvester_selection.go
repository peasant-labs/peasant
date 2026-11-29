package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

var (
	_ ingest.StaleAdapterSessionLister = (*Store)(nil)
	_ ingest.RepairSessionLister       = (*Store)(nil)
)

// buildListStaleAdapterSessionsQuery renders the adapter-refresh CANDIDATE list
// for the given targets and scope. It is not the refresh decision: it selects
// rows whose stored adapter stamp is below the target or whose schema this
// build re-extracts, and ingest's decideRefresh then names the lane with the
// file and index evidence. Production and its query-plan guard call the same
// builder.
func buildListStaleAdapterSessionsQuery(targets map[ingest.Harness]ingest.HarvesterVersions, nativeRefreshVersions []int, scope ingest.StoreScope) (string, []any, error) {
	if len(targets) == 0 {
		return "", nil, nil
	}
	refresh := make([]string, 0, len(nativeRefreshVersions))
	refreshArgs := make([]any, 0, len(nativeRefreshVersions))
	for _, version := range nativeRefreshVersions {
		refresh = append(refresh, "?")
		refreshArgs = append(refreshArgs, version)
	}
	refreshClause := "0"
	if len(refresh) > 0 {
		refreshClause = "s.schema_version IN (" + strings.Join(refresh, ",") + ")"
	}
	conditions := make([]string, 0, len(targets))
	args := make([]any, 0, len(targets)*(7+len(refreshArgs)))
	for _, harness := range slices.Sorted(maps.Keys(targets)) {
		target := targets[harness]
		adapter := target.AdapterVersion
		if !harness.IsKnown() || adapter < 1 {
			return "", nil, fmt.Errorf("store: select stale adapters: harness %q has invalid adapter target %d; supply registered positive harvester versions", harness, adapter)
		}
		condition := "(s.model_harness = ? AND s.schema_version <= ? AND ("
		args = append(args, string(harness), int(ingest.CurrentSchemaVersion))
		origin, limited := ingest.GenerationTargetOrigin(harness)
		if limited && target.IndexVersion > 1 {
			baseline := ingest.HarvesterVersionRegistry[harness]
			if baseline.AdapterVersion > 0 && baseline.AdapterVersion < adapter {
				// The managed-generation target applies only to sessions stored
				// from one origin; a session of any other origin settles at the
				// baseline adapter target.
				condition += "(COALESCE(s.adapter_version, 1) < ? OR (COALESCE(s.adapter_version, 1) < ? AND EXISTS (SELECT 1 FROM session_content_captures c WHERE c.session_id = s.session_id AND c.transcript_origin = ?)))"
				args = append(args, baseline.AdapterVersion, adapter, int(origin))
			} else {
				condition += "COALESCE(s.adapter_version, 1) < ?"
				args = append(args, adapter)
			}
		} else {
			condition += "COALESCE(s.adapter_version, 1) < ?"
			args = append(args, adapter)
		}
		condition += " OR " + refreshClause + ")"
		args = append(args, refreshArgs...)
		// A settled latest attempt is not adapter-refresh work: its
		// adapter revision already meets the target, so a state 6/8 authority
		// with a settled attempt stops being selected.
		if clause, clauseArgs := latestAttemptSettledClause("s", target); clause != "" {
			condition += " AND " + clause
			args = append(args, clauseArgs...)
		}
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

// ListStaleAdapterSessions selects the sessions whose stored adapter revision
// is behind this build's target for their harness, or whose stored schema is
// one this build re-extracts from native input. It is the database-driven
// replacement for the stored-tree walk that used to find adapter-refresh
// work: it reads no file, and a NULL adapter_version counts as revision 1, so
// at target 1 no legacy row is selected and nothing is re-extracted every run.
//
// nativeRefreshVersions is the exact set of stored schema versions this build
// re-extracts from native input, computed once in ingest so the two predicates
// (this selection and metadataNeedsNativeRefresh) cannot drift.
func (s *Store) ListStaleAdapterSessions(ctx context.Context, targets map[ingest.Harness]ingest.HarvesterVersions, nativeRefreshVersions []int, scope ingest.StoreScope) ([]ingest.SessionID, error) {
	if err := scope.Validate("ListStaleAdapterSessions"); err != nil {
		return nil, err
	}
	if narrowedSessionsEmpty(scope) {
		return nil, nil
	}
	query, args, err := buildListStaleAdapterSessionsQuery(targets, nativeRefreshVersions, scope)
	if err != nil {
		return nil, err
	}
	if query == "" {
		return nil, nil
	}
	return s.selectSessionIDs(ctx, query, args)
}

// The publication half is deliberately the exact complement of the binding
// predicate: it needs a capture at the row's current revision (the metadata row
// EXISTS), a recovered provenance kind (the same guard publicationBindingSQL
// applies), and an index revision that has not caught up. A row whose
// provenance is not_recovered names no capture the index could bind to, so it
// is never enumerated here; selecting it would read its pair on every harvest
// for a repair the index write can never complete.
// buildListSessionsNeedingRepairQuery renders the crash-repair work list for
// the given targets and scope. Production and its query-plan guard call the
// same builder.
func activeIncompleteNewClause(alias string) (string, any) {
	return `NOT (` + alias + `.active_generation_id IS NOT NULL AND EXISTS (SELECT 1 FROM session_generations g WHERE g.session_id = ` + alias + `.session_id AND g.generation_id = ` + alias + `.active_generation_id AND g.completeness = ?))`,
		string(indexformat.GenerationCompletenessIncompleteNew)
}

func buildListSessionsNeedingRepairQuery(targets map[ingest.Harness]ingest.HarvesterVersions, scope ingest.StoreScope) (string, []any, error) {
	if len(targets) == 0 {
		return "", nil, nil
	}
	harnessPlaceholders := make([]string, 0, len(targets))
	settleTerms := make([]string, 0, len(targets))
	settleArgs := make([]any, 0, len(targets)*3)
	args := make([]any, 0, len(targets)+1)
	for _, harness := range slices.Sorted(maps.Keys(targets)) {
		if !harness.IsKnown() {
			return "", nil, fmt.Errorf("store: select repair sessions: harness %q is not registered", harness)
		}
		harnessPlaceholders = append(harnessPlaceholders, "?")
		args = append(args, string(harness))
		// The settle fragment itself requires a latest-attempt pointer, so the
		// surrounding NOT stays false — and the session stays listed — for a
		// session with nothing.
		if fragment, fragmentArgs, ok := latestAttemptSettleFragment("s", targets[harness]); ok {
			settleTerms = append(settleTerms, "(s.model_harness = ? AND "+fragment+")")
			settleArgs = append(settleArgs, string(harness))
			settleArgs = append(settleArgs, fragmentArgs...)
		}
	}
	args = append(args, int(ingest.CurrentSchemaVersion))
	// The settle gate applies to the ARTIFACT arm only: a latest attempt that
	// has settled consumed the current pair, so re-reading it for a cleared
	// input proof is churn. The publication arm keeps LISTING unchanged: the
	// pending binding is a real fact in the inventory and in readiness, and the
	// PARSE decision is what short-circuits for a known-settled attempt.
	// Likewise, an active incomplete_new generation intentionally leaves
	// indexed_input_hash NULL until the session settles.
	artifactSettle := ""
	if len(settleTerms) > 0 {
		artifactSettle = " AND NOT (" + strings.Join(settleTerms, " OR ") + ")"
		args = append(args, settleArgs...)
	}
	incompleteClause, incompleteArg := activeIncompleteNewClause("s")
	args = append(args, incompleteArg)
	predicate, narrowedArgs := narrowedSessionPredicate("s", scope)
	args = append(args, narrowedArgs...)
	query := `SELECT s.session_id FROM sessions s
WHERE s.model_harness IN (` + strings.Join(harnessPlaceholders, ",") + `)
 AND s.schema_version <= ?
 AND (
   (s.artifact_hash IS NOT NULL AND s.indexed_input_hash IS NULL` + artifactSettle + ` AND ` + incompleteClause + `)
   OR (s.publication_capture_revision > 0
       AND s.indexed_publication_capture_revision <> s.publication_capture_revision
       AND s.cwd_provenance_kind != 'not_recovered'
       AND EXISTS (SELECT 1 FROM session_publication_metadata p
                   WHERE p.session_id = s.session_id
                     AND p.capture_revision = s.publication_capture_revision))
 )` + predicate + `
ORDER BY s.session_id`
	return query, args, nil
}

// ListSessionsNeedingRepair selects the sessions a crash between the two write
// commits can leave: a row whose pair hash is recorded but whose index input
// proof was cleared, and a row whose current publication capture the index is
// not yet bound to. Both settle in one ordinary harvest, so the next unchanged
// harvest selects nothing. It is harness-scoped and reads no file.
func (s *Store) ListSessionsNeedingRepair(ctx context.Context, targets map[ingest.Harness]ingest.HarvesterVersions, scope ingest.StoreScope) ([]ingest.SessionID, error) {
	if err := scope.Validate("ListSessionsNeedingRepair"); err != nil {
		return nil, err
	}
	if narrowedSessionsEmpty(scope) {
		return nil, nil
	}
	query, args, err := buildListSessionsNeedingRepairQuery(targets, scope)
	if err != nil {
		return nil, err
	}
	if query == "" {
		return nil, nil
	}
	return s.selectSessionIDs(ctx, query, args)
}

func (s *Store) selectSessionIDs(ctx context.Context, query string, args []any) ([]ingest.SessionID, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection: %w", err)
	}
	defer s.pool.Put(conn)
	var sessions []ingest.SessionID
	err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			sid, err := ingest.NewSessionID(stmt.ColumnText(0))
			if err != nil {
				return nil // Skip invalid session IDs; they cannot be worked anyway.
			}
			sessions = append(sessions, sid)
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("store: select session ids: %w", err)
	}
	return sessions, nil
}
