package store

// redactedProjectionSchemaVersion is the schema that stores what redaction
// found in a session, so an unchanged entry is not read by the rules again.
const redactedProjectionSchemaVersion = 86

// migrationV86 adds two tables. The raw generation stays the only copy of the
// transcript text: neither table holds text from it.
//
// session_redaction_findings holds one row per saved entry: positions, rules and
// replacements, and the digests of the entry before and after redaction. A
// digest of a short text can be guessed, so a row must not outlive the text it
// was made from. It therefore belongs to the row that holds the text, and the
// same delete removes both. Generations of a session share that row while the
// entry does not change, and so they share its findings. findings is NULL for an
// entry that was read and has none.
//
// session_redacted_projections ties the entries of one generation together with
// the digest of the whole redacted output. A session has at most one, and
// deleting its generation deletes it.
//
// The step creates two empty tables, writes no row and rewrites none. IF NOT
// EXISTS makes the step safe on a database that already has them.
//
// The redaction_level set mirrors redact.AllRedactionLevels and the
// engine_identity set mirrors redact.AllEngines. SQLite cannot alter a CHECK,
// so a wider level or engine set needs a new migration that rebuilds the table.
const migrationV86 = `
CREATE TABLE IF NOT EXISTS session_redaction_findings (
  body_id       INTEGER PRIMARY KEY REFERENCES session_entry_bodies(body_id) ON DELETE CASCADE,
  policy_digest BLOB NOT NULL CHECK(length(policy_digest) = 32),
  source_digest BLOB NOT NULL CHECK(length(source_digest) = 32),
  output_digest BLOB NOT NULL CHECK(length(output_digest) = 32),
  findings      BLOB CHECK(findings IS NULL OR length(findings) > 0)
) STRICT;

CREATE TABLE IF NOT EXISTS session_redacted_projections (
  session_id              TEXT NOT NULL PRIMARY KEY,
  generation_id           TEXT NOT NULL,
  redaction_policy_digest TEXT NOT NULL CHECK(length(redaction_policy_digest) = 64),
  choices_digest          TEXT NOT NULL CHECK(choices_digest = 'none' OR length(choices_digest) = 64),
  redaction_level         TEXT NOT NULL CHECK(redaction_level IN ('minimal','standard','maximum')),
  rule_set_version        TEXT NOT NULL,
  engine_identity         TEXT NOT NULL CHECK(engine_identity IN ('go-re2','go-regexp')),
  output_digest           TEXT NOT NULL CHECK(length(output_digest) = 64),
  created_at_ms           INTEGER NOT NULL CHECK(created_at_ms >= 0),
  FOREIGN KEY (session_id, generation_id)
    REFERENCES session_generations(session_id, generation_id) ON DELETE CASCADE
) STRICT;
`
