package store

// migrationV84 records the pair identity and producer revision that produced an
// incomplete_new active generation on sessions.
//
// An incomplete_new active generation deliberately leaves index_version = 0 and
// indexed_at = NULL so maintenance stays required until the session settles.
// Recording incomplete_artifact_hash and incomplete_indexer_version lets the
// harvest selectors distinguish an unchanged running session (already parsed
// at the current pair, producer, and adapter revisions) from a session whose
// source or producer changed. Both columns stay nullable with no backfill and
// are cleared when a complete generation becomes the active authority. Plain
// ALTER TABLE ADD COLUMN, no table rebuild, STRICT-compatible.
const migrationV84 = `
ALTER TABLE sessions ADD COLUMN incomplete_artifact_hash TEXT CHECK (
    incomplete_artifact_hash IS NULL OR (
        length(incomplete_artifact_hash) = 64 AND incomplete_artifact_hash NOT GLOB '*[^0-9a-f]*'
    )
);
ALTER TABLE sessions ADD COLUMN incomplete_indexer_version INTEGER CHECK (
    incomplete_indexer_version IS NULL OR incomplete_indexer_version > 0
);

-- V84 adds sessions.incomplete_artifact_hash and
-- sessions.incomplete_indexer_version, so the exhaustive parent-state update
-- trigger is redefined to fire on them. The trigger body is the shipped V83
-- text plus the two new columns; the parent rule is unchanged.
DROP TRIGGER IF EXISTS sessions_parent_state_au;
CREATE TRIGGER sessions_parent_state_au
AFTER UPDATE OF parent_id, model_harness, model_id, opaque_host_id,
  project_hash, start_ms, end_ms, ingested_ms, source_path, source_format,
  schema_version, git_branch, git_worktree, git_tracking, tool_version,
  pushed_at, tags, index_version, indexed_at, license_id, session_origin,
  origin_version, session_entries_hash, source_fingerprint, session_cwd,
  publication_capture_revision, index_format_version, adapter_version,
  artifact_hash, metric_seed_json, indexed_input_hash, active_generation_id,
  root_session_id, session_purpose, input_submission_count,
  content_sweep_pending, thinking_level, thinking_level_raw,
  thinking_level_history, latest_attempt_generation_id,
  latest_attempt_artifact_hash, latest_attempt_indexer_version,
  latest_attempt_failure_code, latest_attempt_failure_message,
  latest_attempt_captured_at_ms, latest_attempt_stats_json, owner_claim_id,
  incomplete_artifact_hash, incomplete_indexer_version ON sessions
BEGIN
  UPDATE sessions
   SET parent_state = CASE
         WHEN EXISTS (
  SELECT 1 FROM session_relationship_evidence r
   WHERE r.session_id = sessions.session_id
     AND r.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
     AND r.kind = 'started_by'
     AND r.target_state IN ('unknown','conflicting_current_native_evidence')
) THEN 'unresolved'
         WHEN CASE
  WHEN EXISTS (
  SELECT 1 FROM session_relationship_evidence e
   WHERE e.session_id = sessions.session_id
     AND e.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
     AND e.kind IN ('started_by','context_from')
) THEN (
    SELECT r.target_local_id FROM session_relationship_evidence r
     WHERE r.session_id = sessions.session_id
       AND r.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
       AND r.kind = 'started_by'
       AND r.target_state IN ('target_known','target_known_retained')
       AND r.target_local_id IS NOT NULL AND r.target_local_id <> ''
  )
  ELSE COALESCE(
    NULLIF((SELECT CASE WHEN json_valid(p.metadata_json) THEN json_extract(p.metadata_json, '$.parentUuid') END
              FROM session_publication_metadata p
             WHERE p.session_id = sessions.session_id), ''),
    sessions.parent_id)
END IS NOT NULL THEN 'resolved'
         ELSE 'root'
       END,
       resolved_parent_id = CASE
         WHEN EXISTS (
  SELECT 1 FROM session_relationship_evidence r
   WHERE r.session_id = sessions.session_id
     AND r.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
     AND r.kind = 'started_by'
     AND r.target_state IN ('unknown','conflicting_current_native_evidence')
) THEN NULL
         WHEN CASE
  WHEN EXISTS (
  SELECT 1 FROM session_relationship_evidence e
   WHERE e.session_id = sessions.session_id
     AND e.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
     AND e.kind IN ('started_by','context_from')
) THEN (
    SELECT r.target_local_id FROM session_relationship_evidence r
     WHERE r.session_id = sessions.session_id
       AND r.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
       AND r.kind = 'started_by'
       AND r.target_state IN ('target_known','target_known_retained')
       AND r.target_local_id IS NOT NULL AND r.target_local_id <> ''
  )
  ELSE COALESCE(
    NULLIF((SELECT CASE WHEN json_valid(p.metadata_json) THEN json_extract(p.metadata_json, '$.parentUuid') END
              FROM session_publication_metadata p
             WHERE p.session_id = sessions.session_id), ''),
    sessions.parent_id)
END IS NOT NULL THEN CASE
  WHEN EXISTS (
  SELECT 1 FROM session_relationship_evidence e
   WHERE e.session_id = sessions.session_id
     AND e.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
     AND e.kind IN ('started_by','context_from')
) THEN (
    SELECT r.target_local_id FROM session_relationship_evidence r
     WHERE r.session_id = sessions.session_id
       AND r.generation_id = COALESCE(sessions.active_generation_id, sessions.latest_attempt_generation_id)
       AND r.kind = 'started_by'
       AND r.target_state IN ('target_known','target_known_retained')
       AND r.target_local_id IS NOT NULL AND r.target_local_id <> ''
  )
  ELSE COALESCE(
    NULLIF((SELECT CASE WHEN json_valid(p.metadata_json) THEN json_extract(p.metadata_json, '$.parentUuid') END
              FROM session_publication_metadata p
             WHERE p.session_id = sessions.session_id), ''),
    sessions.parent_id)
END
         ELSE NULL
       END
 WHERE sessions.session_id = NEW.session_id;
  UPDATE store_state SET revision = revision + 1 WHERE id = 1 AND revision < 9223372036854775807;
  SELECT RAISE(ABORT, 'store: store_state.revision cannot advance past its integer ceiling; export the store and start a new one')
   WHERE changes() = 0;
END;
`
