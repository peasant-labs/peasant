package store

// commitRepositorySchemaVersion is the schema that lets a recorded commit name
// the canonical repository it belongs to.
const commitRepositorySchemaVersion = 85

// migrationV85 adds the one nullable column that names the canonical
// repository (remote URL or owner/name, as ingest defines remote identity) a
// recorded commit belongs to, on both commit projections: the current
// session_commits projection and the harmonized generation's commit children.
// NULL or empty means the commit belongs to the session's own git_remote,
// which is the state of every existing row, so the migration writes no row and
// needs no backfill. A session that runs from a workspace root and commits in
// another repository, and a subagent session whose parent carries its work,
// record the commit with the repository it belongs to; a reader cannot derive
// the value from anything else the row carries.
//
// No index, foreign key or trigger is added: a session's commits are read by
// session_id, which the existing primary key and indexes already serve. The
// value is written once per detection and re-derived only by re-ingest, which
// replaces the projection.
const migrationV85 = `ALTER TABLE session_commits ADD COLUMN repository TEXT;
ALTER TABLE session_generation_commits ADD COLUMN repository TEXT;
INSERT INTO ingest_outcome_reasons (id, kind_id, code, retired)
VALUES (174, 2, 'child_commit_rollup_failed', 0),
       (175, 2, 'commit_refresh_failed', 0);
`
