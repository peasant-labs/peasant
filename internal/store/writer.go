package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// deriveOpaqueHostID computes HMAC-SHA256(salt, hashInput) for a host_slugs row.
// hashInput = NormalizeRemoteURL(gitRemote) when available, else hostSlug.
// Returns (opaqueID, canonicalRemote, error).
func (s *Store) deriveOpaqueHostID(gitRemote *string, hostSlug string) (opaqueID string, canonicalRemote string, err error) {
	var hashInput string
	if gitRemote != nil && *gitRemote != "" {
		canonical, normErr := ingest.NormalizeRemoteURL(*gitRemote)
		if normErr == nil {
			canonicalRemote = canonical
			hashInput = canonical
		} else {
			// Normalize failed: use host_slug as hash input.
			hashInput = hostSlug
		}
	} else {
		hashInput = hostSlug
	}
	ph, hashErr := s.salt.Hash(hashInput)
	if hashErr != nil {
		return "", "", fmt.Errorf(
			"store.deriveOpaqueHostID: hash %q: %w — "+
				"what: HMAC-SHA256 computation failed; "+
				"why: this should never happen for valid string input; "+
				"this is a bug — please report it",
			hashInput, hashErr,
		)
	}
	return string(ph), canonicalRemote, nil
}

// SQL statements for the write path. Defined as package-level constants for readability.
const (
	// sqlInsertProject upserts a project row (V23+: canonical_cwd, canonical_remote).
	// project_hash is HMAC-SHA256(salt, canonical_remote) — computed by DeriveProjectIdentifiers.
	//
	// On conflict, canonical_cwd is updated to the shorter path — the repo root is
	// always shorter than worktree subdirectories within the same project, so this
	// picks the most canonical (closest-to-root) working directory.
	// canonical_remote is updated if the new value is non-null (backfill).
	sqlInsertProject = `INSERT INTO projects (project_hash, canonical_cwd, canonical_remote)
VALUES (?, ?, ?)
ON CONFLICT(project_hash) DO UPDATE SET
  canonical_cwd = CASE
    WHEN excluded.canonical_cwd IS NOT NULL
     AND (projects.canonical_cwd IS NULL OR LENGTH(excluded.canonical_cwd) < LENGTH(projects.canonical_cwd))
    THEN excluded.canonical_cwd
    ELSE projects.canonical_cwd
  END,
  canonical_remote = COALESCE(excluded.canonical_remote, projects.canonical_remote)`

	// sqlInsertHostSlug inserts a host_slugs row (V23+: opaque_id PK).
	// opaque_id is HMAC-SHA256(salt, canonical_remote) — computed by caller.
	sqlInsertHostSlug = `INSERT OR IGNORE INTO host_slugs (opaque_id, host_slug, git_remote, canonical_remote)
VALUES (?, ?, ?, ?)`

	// sqlInsertSession upserts a session row (V23+: opaque_host_id replaces host_slug FK).
	// Project attribution follows the source adapter's current tracked identity.
	// The publication invalidation trigger also covers legacy callers
	// that update mutable metadata without supplying a source-proven snapshot.
	// The conflict path updates only metadata fields owned by InsertSessions. It
	// marks the index stale when captured source evidence changes, but retains
	// the prior session_entries_hash for the indexer's content comparison;
	// IndexSessionEntryBatch is the authority for that hash, and the legacy
	// UpdateIndexState path still clears it when it cannot prove hash/index
	// atomicity.
	// An ordinary metadata upsert has no validated file manifest, so it clears
	// artifact_hash. MirrorArtifacts restores the captured digest before its
	// transaction commits. The last-good indexed input proof remains intact.
	sqlInsertSession = `INSERT INTO sessions (
    session_id, parent_id, model_harness, model_id, opaque_host_id, project_hash,
    start_ms, end_ms, ingested_ms, source_path, source_format,
    schema_version, git_branch, git_worktree, git_tracking, tool_version, session_origin,
    thinking_level, thinking_level_raw, thinking_level_history,
    adapter_version, metric_seed_json, source_fingerprint, artifact_hash
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
    parent_id = CASE WHEN ? THEN excluded.parent_id ELSE COALESCE(excluded.parent_id, sessions.parent_id) END,
    opaque_host_id = excluded.opaque_host_id,
    project_hash = excluded.project_hash,
    model_harness = excluded.model_harness,
    model_id = excluded.model_id,
    thinking_level = excluded.thinking_level,
    thinking_level_raw = excluded.thinking_level_raw,
    thinking_level_history = excluded.thinking_level_history,
    start_ms = excluded.start_ms,
    end_ms = excluded.end_ms,
    ingested_ms = excluded.ingested_ms,
    source_path = excluded.source_path,
    source_format = excluded.source_format,
    schema_version = excluded.schema_version,
    git_branch = excluded.git_branch,
    git_worktree = excluded.git_worktree,
    git_tracking = excluded.git_tracking,
    tool_version = excluded.tool_version,
    session_origin = sessions.session_origin,
    adapter_version = excluded.adapter_version,
    metric_seed_json = excluded.metric_seed_json,
    artifact_hash = excluded.artifact_hash,
    source_fingerprint = COALESCE(excluded.source_fingerprint,sessions.source_fingerprint)`

	sqlInsertSessionBeforeSourceFingerprint = `INSERT INTO sessions (
    session_id, parent_id, model_harness, model_id, opaque_host_id, project_hash,
    start_ms, end_ms, ingested_ms, source_path, source_format,
    schema_version, git_branch, git_worktree, git_tracking, tool_version, session_origin,
    thinking_level, thinking_level_raw, thinking_level_history
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(session_id) DO UPDATE SET
    parent_id=CASE WHEN ? THEN excluded.parent_id ELSE COALESCE(excluded.parent_id, sessions.parent_id) END, model_harness=excluded.model_harness,
    model_id=excluded.model_id, thinking_level=excluded.thinking_level,
    thinking_level_raw=excluded.thinking_level_raw, thinking_level_history=excluded.thinking_level_history,
    opaque_host_id=excluded.opaque_host_id,
    project_hash=excluded.project_hash, start_ms=excluded.start_ms,
    end_ms=excluded.end_ms, ingested_ms=excluded.ingested_ms,
    source_path=excluded.source_path, source_format=excluded.source_format,
    schema_version=excluded.schema_version, git_branch=excluded.git_branch,
    git_worktree=excluded.git_worktree, git_tracking=excluded.git_tracking,
    tool_version=excluded.tool_version, session_origin=excluded.session_origin`

	sqlSessionExists = `SELECT 1 FROM sessions WHERE session_id = ?`

	// A seed-only first row is not a successful computation. Metadata refresh
	// never replaces an existing metrics result, including its success stamps.
	sqlInsertSessionMetrics = `INSERT OR IGNORE INTO session_metrics (
    session_id, turn_count, subagent_count,
    input_tokens, output_tokens, tool_calls, duration_minutes
) VALUES (?, ?, ?, ?, ?, ?, ?)`

	sqlUpsertDailySummary = `INSERT OR REPLACE INTO daily_summary (
    date_utc, session_count, tokens_in, tokens_out, tokens_total,
    avg_duration_ms, avg_turns, tool_call_count,
    total_cost_usd, avg_cost_per_session_usd, acceptance_rate
)
SELECT
    date(s.start_ms / 1000, 'unixepoch') AS date_utc,
    COUNT(*)                              AS session_count,
    COALESCE(SUM(m.input_tokens), 0)     AS tokens_in,
    COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END), 0) AS tokens_out,
    COALESCE(SUM(m.input_tokens), 0) + COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END), 0) AS tokens_total,
    COALESCE(AVG(CASE WHEN s.active_generation_id IS NOT NULL THEN CAST(c.duration_ms AS REAL) / 60000.0 ELSE m.duration_minutes END) * 60000.0, 0) AS avg_duration_ms,
    COALESCE(AVG(` + sqlSessionConversationTurnCount + `), 0) AS avg_turns,
    COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tool_call_count ELSE m.tool_calls END), 0) AS tool_call_count,
    SUM(m.cost_total_usd)                AS total_cost_usd,
    SUM(m.cost_total_usd) / NULLIF(COUNT(*), 0) AS avg_cost_per_session_usd,
    CAST(SUM(CASE WHEN m.outcome = 'resolved' THEN 1 ELSE 0 END) AS REAL)
      / NULLIF(COUNT(*), 0)              AS acceptance_rate
FROM sessions s
JOIN session_metrics m ON s.session_id = m.session_id
LEFT JOIN session_captured_stats c ON c.session_id = s.session_id
WHERE date(s.start_ms / 1000, 'unixepoch') = ?
GROUP BY date_utc`

	sqlDeleteDailySummaryHarness = `DELETE FROM daily_summary_harness WHERE date_utc = ?`

	sqlInsertDailySummaryHarness = `INSERT INTO daily_summary_harness (
    date_utc, model_harness, session_count, tokens_in, tokens_out, tokens_total,
    avg_duration_ms, avg_turns, tool_call_count
)
SELECT
    date(s.start_ms / 1000, 'unixepoch') AS date_utc,
    s.model_harness,
    COUNT(*)                              AS session_count,
    COALESCE(SUM(m.input_tokens), 0),
    COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END), 0),
    COALESCE(SUM(m.input_tokens), 0) + COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END), 0),
    COALESCE(AVG(CASE WHEN s.active_generation_id IS NOT NULL THEN CAST(c.duration_ms AS REAL) / 60000.0 ELSE m.duration_minutes END) * 60000.0, 0),
    COALESCE(AVG(` + sqlSessionConversationTurnCount + `), 0),
    COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tool_call_count ELSE m.tool_calls END), 0)
FROM sessions s
JOIN session_metrics m ON s.session_id = m.session_id
LEFT JOIN session_captured_stats c ON c.session_id = s.session_id
WHERE date(s.start_ms / 1000, 'unixepoch') = ?
GROUP BY date_utc, s.model_harness`

	sqlDeleteDailySummaryByProject = `DELETE FROM daily_summary_by_project WHERE date_utc = ?`

	// sqlInsertDailySummaryByProject recomputes per-project daily aggregates.
	// V23+: project_path removed (projects table no longer has project_path column).
	// project_path column in daily_summary_by_project is preserved for display purposes
	// but set to canonical_cwd from the projects table.
	sqlInsertDailySummaryByProject = `INSERT INTO daily_summary_by_project (
    date_utc, project_hash, project_path, session_count, total_tokens,
    total_tool_calls, total_duration_minutes, resolved_count, failed_count,
    partial_count, avg_spec_quality, acceptance_rate, total_cost_usd
)
SELECT
    date(s.start_ms / 1000, 'unixepoch') AS date_utc,
    s.project_hash,
    MAX(p.canonical_cwd)                                     AS project_path,
    COUNT(*)                                                  AS session_count,
    COALESCE(SUM(m.input_tokens), 0) + COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tokens_out ELSE m.output_tokens END), 0) AS total_tokens,
    COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN c.tool_call_count ELSE m.tool_calls END), 0) AS total_tool_calls,
    COALESCE(SUM(CASE WHEN s.active_generation_id IS NOT NULL THEN CAST(c.duration_ms AS REAL) / 60000.0 ELSE m.duration_minutes END), 0) AS total_duration_minutes,
    SUM(CASE WHEN m.outcome = 'resolved' THEN 1 ELSE 0 END) AS resolved_count,
    SUM(CASE WHEN m.outcome = 'failed'   THEN 1 ELSE 0 END) AS failed_count,
    SUM(CASE WHEN m.outcome = 'partial'  THEN 1 ELSE 0 END) AS partial_count,
    AVG(m.spec_quality_score)                                AS avg_spec_quality,
    CAST(SUM(CASE WHEN m.outcome = 'resolved' THEN 1 ELSE 0 END) AS REAL)
      / NULLIF(COUNT(*), 0)                                  AS acceptance_rate,
    SUM(m.cost_total_usd)                                    AS total_cost_usd
FROM sessions s
JOIN session_metrics m ON s.session_id = m.session_id
LEFT JOIN session_captured_stats c ON c.session_id = s.session_id
LEFT JOIN projects p ON s.project_hash = p.project_hash
WHERE date(s.start_ms / 1000, 'unixepoch') = ?
GROUP BY date_utc, s.project_hash`
)

// InsertSessions inserts a batch of sessions + metrics within a single transaction.
// Daily summary recomputation is decoupled; call UpdateDailySummary separately.
//
// Transaction structure:
//  1. INSERT OR IGNORE INTO projects (deduplicate project_hash)
//  2. Compute opaque_host_id = HMAC-SHA256(salt, canonical_remote or host_slug)
//  3. INSERT OR IGNORE INTO host_slugs with opaque_id PK
//  4. INSERT INTO sessions with opaque_host_id FK; on conflict, update metadata
//     fields while preserving index-owned columns
//  5. INSERT OR IGNORE INTO session_metrics (initial uncomputed placeholder)
//  6. COMMIT
//
// Entries with nil Metadata are silently skipped — this occurs when extraction
// fails for a session but the pipeline continues with partial results.
func (s *Store) InsertSessions(ctx context.Context, entries []ingest.StoreEntry) (err error) {
	_, err = s.InsertSessionsWithRevisions(ctx, entries)
	return err
}

// InsertSessionsWithRevisions commits sessions, seed metrics and source-proven
// metadata together. No revision escapes a failed transaction.
func (s *Store) InsertSessionsWithRevisions(ctx context.Context, entries []ingest.StoreEntry) (map[ingest.SessionID]int64, error) {
	revisions := make(map[ingest.SessionID]int64)
	if err := s.insertSessions(ctx, entries, revisions); err != nil {
		return nil, err
	}
	return revisions, nil
}

func (s *Store) insertSessions(ctx context.Context, entries []ingest.StoreEntry, revisions map[ingest.SessionID]int64) (err error) {
	if len(entries) == 0 {
		return nil
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection: %w", err)
	}
	defer s.pool.Put(conn)

	endFn, err := beginWrite(conn, fmt.Sprintf("insert %d sessions", len(entries)))
	if err != nil {
		return err
	}
	defer endFn(&err)
	return s.insertSessionsOnConn(conn, entries, true, revisions)
}

func (s *Store) insertSessionsOnConn(conn *sqlite.Conn, entries []ingest.StoreEntry, retainStats bool, revisionMaps ...map[ingest.SessionID]int64) (err error) {
	revisions := make(map[ingest.SessionID]int64)
	if len(revisionMaps) != 0 && revisionMaps[0] != nil {
		revisions = revisionMaps[0]
	}
	hasSourceFingerprint := false
	if err = sqlitex.Execute(conn, `SELECT 1 FROM pragma_table_info('sessions') WHERE name='source_fingerprint'`, &sqlitex.ExecOptions{ResultFunc: func(*sqlite.Stmt) error { hasSourceFingerprint = true; return nil }}); err != nil {
		return fmt.Errorf("store: inspect sessions source evidence column: %w", err)
	}
	// Topological sort: parents before children to satisfy the FK constraint
	// sessions.parent_id REFERENCES sessions(session_id). When processing
	// thousands of sessions in one transaction, a child may appear before its
	// parent in the input slice, causing a FOREIGN KEY constraint failure.
	// Partitioning into roots-first is sufficient because the schema only has
	// one level of parent→child nesting (subagent sessions).
	//
	// Build a batch ID set so we can check whether a child's parent is in
	// this batch or already in the DB from a prior ingest.
	batchIDs := make(map[ingest.SessionID]bool, len(entries))
	sorted := make([]ingest.StoreEntry, 0, len(entries))
	for i := range entries {
		if entries[i].Metadata != nil {
			batchIDs[entries[i].Metadata.SessionID] = true
			if entries[i].Metadata.ParentUUID == nil {
				sorted = append(sorted, entries[i])
			}
		}
	}
	for i := range entries {
		if entries[i].Metadata != nil && entries[i].Metadata.ParentUUID != nil {
			sorted = append(sorted, entries[i])
		}
	}
	// Entries with nil Metadata are already skipped in the loop below.
	// Detect in-batch parent cycles once: members keep their logical ParentUUID
	// in metadata but receive a nil FK cache so every admitted child stores.
	batchParents := make(map[ingest.SessionID]*ingest.SessionID, len(entries))
	batchOrder := make([]ingest.SessionID, 0, len(entries))
	for i := range entries {
		if entries[i].Metadata == nil {
			continue
		}
		id := entries[i].Metadata.SessionID
		batchOrder = append(batchOrder, id)
		batchParents[id] = entries[i].Metadata.ParentUUID
	}
	batchCycles := BatchParentCycles(batchOrder, batchParents)

	for i := range sorted {
		m := sorted[i].Metadata
		if m == nil {
			continue
		}
		var seedJSON any
		if retainStats {
			encoded, seedErr := json.Marshal(m.Stats)
			if seedErr != nil {
				return fmt.Errorf("store: encode retained metric seeds for session %s before metadata insertion: %w; prior metadata and computed metrics are unchanged", m.SessionID, seedErr)
			}
			seedJSON = string(encoded)
		}
		// Writer retirement: a session that already owns an active generation
		// reads its measurements from the captured stats row. Ingest stops
		// writing the retired seed home for it here — the upsert below then
		// carries NULL, so a stale document cannot stick — and skips the
		// metrics placeholder seeding further down. Sessions without one
		// keep both, bridging the window before their first activation.
		native, err := isNativeSessionOnConn(conn, schema.SessionID(m.SessionID))
		if err != nil {
			return fmt.Errorf("store: resolve representation for session %s before metadata insertion: %w", m.SessionID, err)
		}
		if native {
			seedJSON = nil
		}
		var adapterVersion any
		if m.AdapterVersion != nil {
			adapterVersion = *m.AdapterVersion
		}
		priorCapture := publicationCaptureSnapshot{}
		if sorted[i].PublicationCapture {
			if err = validatePublicationCapture(sorted[i]); err != nil {
				return err
			}
			// Read before the upsert below: that statement names every column
			// the v51 trigger watches, so after it runs the row can no longer
			// say what the session carried beforehand.
			if priorCapture, err = readPublicationCaptureSnapshot(conn, m.SessionID); err != nil {
				return err
			}
		}

		// 1. Insert project dimension.
		// V23+: canonical_cwd = m.Project.FilePath, canonical_remote derived from git remote.
		var projectCanonicalRemote any
		if m.Git.Remote != nil && *m.Git.Remote != "" {
			if canonical, normErr := ingest.NormalizeRemoteURL(*m.Git.Remote); normErr == nil {
				projectCanonicalRemote = canonical
			}
		}
		if err = sqlitex.Execute(conn, sqlInsertProject, &sqlitex.ExecOptions{
			Args: []any{
				string(m.Project.Hash),
				m.Project.FilePath, // canonical_cwd
				projectCanonicalRemote,
			},
		}); err != nil {
			return fmt.Errorf("store: insert project %s: %w", m.Project.Hash, err)
		}

		// 2. Compute opaque_host_id for this host_slug.
		// opaque_id = HMAC-SHA256(salt, NormalizeRemoteURL(git_remote)) or HMAC-SHA256(salt, host_slug).
		opaqueHostID, canonicalRemote, opaqueErr := s.deriveOpaqueHostID(m.Git.Remote, string(m.HostSlug))
		if opaqueErr != nil {
			return fmt.Errorf("store: derive opaque host id for session %s: %w", m.SessionID, opaqueErr)
		}

		// 3. Insert host_slug dimension (V23+: opaque_id PK).
		var canonicalRemoteVal any
		if canonicalRemote != "" {
			canonicalRemoteVal = canonicalRemote
		}
		if err = sqlitex.Execute(conn, sqlInsertHostSlug, &sqlitex.ExecOptions{
			Args: []any{
				opaqueHostID,
				string(m.HostSlug),
				derefString(m.Git.Remote),
				canonicalRemoteVal,
			},
		}); err != nil {
			return fmt.Errorf("store: insert host_slug %s: %w", m.HostSlug, err)
		}

		// 4. Insert session fact.
		// The FK availability cache follows the operational scheduling edge
		// when the write derived one after child admission, and the logical
		// evidence otherwise. Independently admitted Codex and OpenCode
		// children are retained with a nil cache when their operational target
		// is absent, so a missing, unselected, unavailable, cyclic or failed
		// parent never drops an admitted child; the logical ParentUUID stays in
		// the managed metadata. A cache is written only to a target that is
		// available in this batch or already stored. Every other harness keeps
		// the legacy logical resolution and orphan skip.
		//
		// The write carries an authoritative parent edge exactly when it
		// derived one: a scheduling resolution (a target or a dispatch-root
		// nil), logical parent evidence, or relationship evidence. Durable
		// evidence of no parent (explicit-none) therefore clears the cache,
		// while a write with no evidence at all preserves whatever is
		// stored instead of clearing it. The relationship disjunct is
		// hasRelationshipAuthority, the predicate the V2 activation write
		// (pointSessionAtGenerationOnConn in index_format_v2.go) shares, so
		// the two writers cannot drift; the scheduling and legacy ParentUUID
		// disjuncts exist only at write time and stay here.
		parentAuthoritative := sorted[i].SchedulingParentResolved ||
			m.ParentUUID != nil ||
			hasRelationshipAuthority(m.Relationships)
		cacheParent := m.ParentUUID
		if sorted[i].SchedulingParentResolved && ingest.IndependentAdmissionHarness(m.ModelHarness) {
			scheduling := sorted[i].SchedulingParentID
			available := false
			if scheduling != nil && *scheduling != m.SessionID {
				if batchIDs[*scheduling] {
					available = true
				} else {
					var parentExists bool
					if err = sqlitex.Execute(conn, sqlSessionExists, &sqlitex.ExecOptions{
						Args:       []any{string(*scheduling)},
						ResultFunc: func(stmt *sqlite.Stmt) error { parentExists = true; return nil },
					}); err != nil {
						return fmt.Errorf("store: check parent %s: %w", *scheduling, err)
					}
					available = parentExists
				}
			}
			cacheParent = DesiredParentCacheID(m.SessionID, scheduling, available)
		} else if m.ParentUUID != nil {
			if *m.ParentUUID == m.SessionID || batchCycles[m.SessionID] {
				cacheParent = nil
			} else if !batchIDs[*m.ParentUUID] {
				var parentExists bool
				if err = sqlitex.Execute(conn, sqlSessionExists, &sqlitex.ExecOptions{
					Args:       []any{string(*m.ParentUUID)},
					ResultFunc: func(stmt *sqlite.Stmt) error { parentExists = true; return nil },
				}); err != nil {
					return fmt.Errorf("store: check parent %s: %w", *m.ParentUUID, err)
				}
				if !parentExists {
					if !ingest.IndependentAdmissionHarness(m.ModelHarness) {
						continue // parent not in batch or DB; skip orphan child
					}
					cacheParent = nil
				}
			}
		}
		// sessionOrigin is who drove the session, as the harness adapter's
		// evidence decided it (sorted[i].Session.Origin). An adapter that mines
		// no origin evidence — every non-Claude adapter today — leaves it
		// empty; the store resolves that to Unknown, because sessions never
		// carries the cache table's "record incomplete" empty-string marker
		// (internal/ingest/claude_evidence.go). Without evidence, a named
		// parent decides.
		sessionOrigin := sorted[i].Session.Origin
		if sessionOrigin == "" {
			sessionOrigin = sessionorigin.Unknown
		}
		if sessionOrigin == sessionorigin.Unknown && logicalParentOf(m) != nil {
			sessionOrigin = parentLinkedOrigin
		}

		// The canonical thinking level is a closed set mirrored by the
		// sessions CHECK; refuse an out-of-set value here so the caller gets
		// an actionable error instead of a bare constraint failure. The raw
		// spelling is source evidence bounded at ingest, not by the writer.
		if !m.ThinkingLevel.IsValid() {
			return fmt.Errorf("store: insert session %s: thinking level %q is not one of the canonical levels %v (store.insertSessionsOnConn, before the sessions upsert); the batch is not written; map the native value through the ingest thinking-level mapping, or leave the level empty and keep the native spelling in ThinkingLevelRaw", m.SessionID, m.ThinkingLevel, schema.AllThinkingLevels)
		}
		for i, change := range m.ThinkingLevelHistory {
			if err := change.Validate(); err != nil {
				return fmt.Errorf("store: insert session %s: thinking level history entry %d is not a valid in-session change (store.insertSessionsOnConn, before the sessions upsert); the batch is not written; keep at least one of level or raw on the entry, use a canonical level, and bound the raw spelling: %w", m.SessionID, i, err)
			}
		}
		historyArg := any(nil)
		if len(m.ThinkingLevelHistory) > 0 {
			encoded, err := json.Marshal(m.ThinkingLevelHistory)
			if err != nil {
				return fmt.Errorf("store: insert session %s: encode thinking level history: %w", m.SessionID, err)
			}
			historyArg = string(encoded)
		}

		// V23+: opaque_host_id replaces host_slug in sessions FK.
		// The FK cache follows the resolved cacheParent, never the raw logical
		// evidence: an orphaned Codex/OpenCode child stores NULL while its
		// managed metadata keeps the logical ParentUUID.
		sessionSQL := sqlInsertSession
		sessionArgs := []any{
			string(m.SessionID), derefSessionID(cacheParent), m.ModelHarness.String(),
			string(m.Model), opaqueHostID, string(m.Project.Hash), m.Timestamp.Start,
			m.Timestamp.End, derefInt64(m.Timestamp.Ingested), m.Source.FilePath,
			string(m.Source.Format), m.SchemaVersion, derefString(m.Git.Branch),
			derefString(m.Git.Worktree), derefString(m.Git.Tracking), m.Version,
			sessionOrigin.String(),
			nullableString(string(m.ThinkingLevel)), nullableString(string(m.ThinkingLevelRaw)), historyArg,
		}
		if hasSourceFingerprint {
			sessionArgs = append(sessionArgs, adapterVersion, seedJSON, sorted[i].SourceFingerprint, derefString(sorted[i].ArtifactHash))
		} else {
			sessionSQL = sqlInsertSessionBeforeSourceFingerprint
		}
		// The trailing argument feeds the parent_id CASE in the upsert's
		// conflict branch: an authoritative write carries its edge (value
		// or explicit nil), anything else preserves the stored cache.
		sessionArgs = append(sessionArgs, parentAuthoritative)
		if err = sqlitex.Execute(conn, sessionSQL, &sqlitex.ExecOptions{
			Args: sessionArgs,
		}); err != nil {
			return fmt.Errorf("store: insert session %s: %w", m.SessionID, err)
		}

		// Writer retirement: a session with an active generation reads its
		// measurements from the captured stats row, so ingest stops seeding
		// measurements for it (the placeholder insert still runs with NULLs,
		// exactly like a statless write, preserving the analysis row's
		// membership for joined readers). Sessions without one keep the
		// seeding, bridging the window before their first activation.
		// 5. Insert session metrics.
		metricArgs := []any{string(m.SessionID), nil, nil, nil, nil, nil, nil}
		if retainStats && !native {
			// The retired turn count is never seeded: the conversation count is
			// written to session_captured_stats by the activation lane (managed
			// generations) or the V1 entry write (legacy sessions), and every
			// count surface reads it from there.
			metricArgs = []any{string(m.SessionID),
				nil,
				m.Stats.SubagentCount,
				m.Stats.TokensIn,
				m.Stats.TokensOut,
				m.Stats.ToolCallCount,
				float64(m.Stats.DurationMs) / 60000.0,
			}
		}
		if err = sqlitex.Execute(conn, sqlInsertSessionMetrics, &sqlitex.ExecOptions{
			Args: metricArgs,
		}); err != nil {
			return fmt.Errorf("store: insert session_metrics %s: %w", m.SessionID, err)
		}
		if sorted[i].PublicationCapture {
			if err = validateStoredPublicationCapture(conn, sorted[i]); err != nil {
				return err
			}
			if err = upsertSessionCommitsOnConn(conn, m.SessionID, m.Git.Commits, !sorted[i].CommitCaptureComplete); err != nil {
				return err
			}
			revision, captureErr := persistPublicationCapture(conn, sorted[i], priorCapture)
			if captureErr != nil {
				return captureErr
			}
			revisions[m.SessionID] = revision
		}
		// A cursor is written only when this write ACQUIRED one. A fingerprint
		// says the source was read; it does not say a cursor was among what was
		// read, and the cursor is monotonic, so writing an unknown one as zero
		// would erase a cursor an earlier harvest acquired.
		if sorted[i].Session.Harness == ingest.HarnessOpenCode && sorted[i].EventSeq != nil {
			if err = upsertOpenCodeSeqCursorOnConn(conn, m.SessionID, *sorted[i].EventSeq); err != nil {
				return err
			}
		}

	}

	return nil
}

// UpdateDailySummary recomputes daily_summary, daily_summary_harness, and
// daily_summary_by_project for the given days.
// Called by the metrics Engine via ComputeInsights after session_metrics are computed.
//
// For each day:
// 1. INSERT OR REPLACE INTO daily_summary (recompute from sessions + session_metrics)
// 2. DELETE + INSERT INTO daily_summary_harness (recompute per model_harness)
// 3. DELETE + INSERT INTO daily_summary_by_project (recompute per project_hash)
func (s *Store) UpdateDailySummary(ctx context.Context, days []string) (err error) {
	if len(days) == 0 {
		return nil
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection: %w", err)
	}
	defer s.pool.Put(conn)

	endFn, err := beginWrite(conn, fmt.Sprintf("update the daily summary of %d days", len(days)))
	if err != nil {
		return err
	}
	defer endFn(&err)

	for _, day := range days {
		// 1. Recompute daily_summary for this day.
		if err = sqlitex.ExecuteTransient(conn, sqlUpsertDailySummary, &sqlitex.ExecOptions{
			Args: []any{day},
		}); err != nil {
			return fmt.Errorf("store: upsert daily_summary for %s: %w", day, err)
		}

		// 2. Delete existing harness rows for this day, then recompute.
		if err = sqlitex.ExecuteTransient(conn, sqlDeleteDailySummaryHarness, &sqlitex.ExecOptions{
			Args: []any{day},
		}); err != nil {
			return fmt.Errorf("store: delete daily_summary_harness for %s: %w", day, err)
		}

		if err = sqlitex.ExecuteTransient(conn, sqlInsertDailySummaryHarness, &sqlitex.ExecOptions{
			Args: []any{day},
		}); err != nil {
			return fmt.Errorf("store: insert daily_summary_harness for %s: %w", day, err)
		}

		// 3. Delete existing per-project rows for this day, then recompute.
		if err = sqlitex.ExecuteTransient(conn, sqlDeleteDailySummaryByProject, &sqlitex.ExecOptions{
			Args: []any{day},
		}); err != nil {
			return fmt.Errorf("store: delete daily_summary_by_project for %s: %w", day, err)
		}

		if err = sqlitex.ExecuteTransient(conn, sqlInsertDailySummaryByProject, &sqlitex.ExecOptions{
			Args: []any{day},
		}); err != nil {
			return fmt.Errorf("store: insert daily_summary_by_project for %s: %w", day, err)
		}
	}

	return nil
}

// buildDeleteOrphanDailySummaryByProjectSQL renders the daily_summary_by_project
// orphan delete for the given scope and the hashes to bind. The all-store form
// keeps the historical NOT IN predicate unchanged. The narrowed form restricts
// the target rows and asks about their survivors through the sessions project
// index, so it never scans the session population.
func buildDeleteOrphanDailySummaryByProjectSQL(scope ingest.ProjectScope) (string, []any) {
	predicate, args := narrowedProjectPredicate("daily_summary_by_project", scope)
	if scope.IsAll() {
		return `DELETE FROM daily_summary_by_project
WHERE project_hash NOT IN (SELECT DISTINCT project_hash FROM sessions)`, nil
	}
	return `DELETE FROM daily_summary_by_project WHERE ` + trimLeadingAnd(predicate) + `
  AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.project_hash = daily_summary_by_project.project_hash)`, args
}

// buildDeleteOrphanProjectsSQL renders the projects orphan delete for the given
// scope and the hashes to bind. The narrowed form is driven by the named hashes
// and asks about their survivors per row through idx_sessions_project.
func buildDeleteOrphanProjectsSQL(scope ingest.ProjectScope) (string, []any) {
	predicate, args := narrowedProjectPredicate("projects", scope)
	if scope.IsAll() {
		return `DELETE FROM projects
WHERE project_hash NOT IN (SELECT DISTINCT project_hash FROM sessions)`, nil
	}
	return `DELETE FROM projects WHERE ` + trimLeadingAnd(predicate) + `
  AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.project_hash = projects.project_hash)`, args
}

// CleanupOrphanProjects deletes projects and related daily_summary_by_project
// rows that have no matching session. Best-effort: non-fatal in the pipeline.
//
// Deletion order matters: daily_summary_by_project references projects via
// project_hash; the child rows are deleted first to avoid FK constraint errors.
func (s *Store) CleanupOrphanProjects(ctx context.Context, scope ingest.ProjectScope) error {
	if err := scope.Validate("CleanupOrphanProjects"); err != nil {
		return err
	}
	if narrowedProjectsEmpty(scope) {
		return nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf(
			"store.CleanupOrphanProjects: acquire connection: %w — "+
				"what: failed to obtain a DB connection from the pool; "+
				"why: pool may be exhausted or context cancelled; "+
				"how to fix: check pool size and context deadline",
			err,
		)
	}
	defer s.pool.Put(conn)

	dailySQL, dailyArgs := buildDeleteOrphanDailySummaryByProjectSQL(scope)
	// Delete child rows first (daily_summary_by_project → projects).
	if err := sqlitex.ExecuteTransient(conn, dailySQL, &sqlitex.ExecOptions{Args: dailyArgs}); err != nil {
		return fmt.Errorf(
			"store.CleanupOrphanProjects: delete orphan daily_summary_by_project: %w — "+
				"what: DELETE failed on daily_summary_by_project; "+
				"why: unexpected SQLite error; "+
				"how to fix: re-run peasant ingest; if persistent, delete the DB at ~/.local/share/peasant/peasant.db and re-ingest; local ownership claims are lost with the database, but the local owner id is kept in local-owner.json beside it",
			err,
		)
	}

	projectsSQL, projectsArgs := buildDeleteOrphanProjectsSQL(scope)
	if err := sqlitex.ExecuteTransient(conn, projectsSQL, &sqlitex.ExecOptions{Args: projectsArgs}); err != nil {
		return fmt.Errorf(
			"store.CleanupOrphanProjects: delete orphan projects: %w — "+
				"what: DELETE failed on projects; "+
				"why: unexpected SQLite error; "+
				"how to fix: re-run peasant ingest; if persistent, delete the DB at ~/.local/share/peasant/peasant.db and re-ingest; local ownership claims are lost with the database, but the local owner id is kept in local-owner.json beside it",
			err,
		)
	}

	return nil
}

// derefString returns nil (SQL NULL) for nil pointers, or the dereferenced string value.
func derefString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// derefSessionID returns nil (SQL NULL) for nil pointers, or the string representation.
func derefSessionID(p *ingest.SessionID) any {
	if p == nil {
		return nil
	}
	return string(*p)
}
