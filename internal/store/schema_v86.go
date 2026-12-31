package store

import (
	"errors"
	"fmt"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

// redactedProjectionSchemaVersion is the schema that stores what redaction
// found in a session, so an unchanged entry is not read by the rules again.
const redactedProjectionSchemaVersion = 86

// migrationV86 adds what the check before a publish keeps. The raw generation
// stays the only copy of the transcript text: the first two tables hold no text
// from it, and the others hold only what a person chose or an agent proposed.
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
// session_redaction_choices holds what a person chose to redact or to leave in.
// A text to redact is kept as it is, because it also has to be found in messages
// that come later. A choice about one entry belongs to the row that holds the
// entry's text. When that row is deleted and the session holds the same text in
// another row, as after it is read again, the trigger moves the choice there.
// Without such a row a choice to leave something in is deleted, so it is asked
// again. A choice to redact always stays: without its entry, or when no entry
// holds its text any more, it stops every publish of the session until the
// person answers again, and entry_index says where the entry was. It is NULL for
// a text that was in no entry when it was chosen, such as one in the title. The
// text of a possible password is never kept: a choice
// about one names its place in the entry.
//
// session_redaction_suggestions holds what an agent proposed. Nothing that is
// published depends on it.
//
// session_reviews names what a person looked at before publishing: the
// generation, which a sweep then keeps, the rules, the choices and the digest of
// the result. It holds no text, and it goes when the review ends.
//
// published_transcripts names the transcript each session was last published as,
// by site and account. A publication receipt goes with its session. This row
// stays, so a transcript the person deleted online is still known as deleted when
// the session is pruned and read again. It therefore has no foreign key. It keeps
// four values of the receipt and nothing of the session: no text, title, project
// or address. keep_private is 1 while a session that was published again after
// such a deletion was not shared by the person. The project is not part of the
// key, because village keys a transcript by its owner and session; a session that
// moved to another project can have two receipts, and the newest one counts.
//
// The step fills published_transcripts from the receipts. The other tables start
// empty, and no existing row changes. IF NOT EXISTS and OR IGNORE make the step
// safe on a database that already has them.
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

CREATE TABLE IF NOT EXISTS session_redaction_choices (
  choice_id    INTEGER PRIMARY KEY,
  session_id   TEXT NOT NULL REFERENCES sessions(session_id) ON DELETE CASCADE,
  kind         TEXT NOT NULL CHECK(kind IN ('text','finding','turn','image','all_images','instructions','memory')),
  decision     TEXT NOT NULL CHECK(decision IN ('redact','leave_in')),
  body_id      INTEGER REFERENCES session_entry_bodies(body_id) ON DELETE SET NULL,
  entry_index  INTEGER,
  finding_id   TEXT,
  text         TEXT,
  image_id     TEXT CHECK(image_id IS NULL OR length(image_id) = 64),
  chosen_at_ms INTEGER NOT NULL CHECK(chosen_at_ms >= 0),
  CHECK((kind = 'text') = (text IS NOT NULL)),
  CHECK((kind = 'finding') = (finding_id IS NOT NULL)),
  CHECK((kind = 'image') = (image_id IS NOT NULL)),
  CHECK(body_id IS NULL OR kind IN ('finding','turn')),
  CHECK(entry_index IS NULL OR kind IN ('text','finding','turn'))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_redaction_choices_session ON session_redaction_choices(session_id);
CREATE INDEX IF NOT EXISTS idx_redaction_choices_body ON session_redaction_choices(body_id) WHERE body_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS session_redaction_suggestions (
  suggestion_id   INTEGER PRIMARY KEY,
  session_id      TEXT NOT NULL REFERENCES sessions(session_id) ON DELETE CASCADE,
  kind            TEXT NOT NULL CHECK(kind IN ('text','turn','image')),
  text            TEXT,
  body_id         INTEGER REFERENCES session_entry_bodies(body_id) ON DELETE CASCADE,
  image_id        TEXT CHECK(image_id IS NULL OR length(image_id) = 64),
  reason          TEXT NOT NULL,
  agent           TEXT NOT NULL,
  suggested_at_ms INTEGER NOT NULL CHECK(suggested_at_ms >= 0),
  CHECK((kind = 'text') = (text IS NOT NULL)),
  CHECK((kind = 'turn') = (body_id IS NOT NULL)),
  CHECK((kind = 'image') = (image_id IS NOT NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_redaction_suggestions_session ON session_redaction_suggestions(session_id);
CREATE INDEX IF NOT EXISTS idx_redaction_suggestions_body ON session_redaction_suggestions(body_id) WHERE body_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS session_reviews (
  session_id     TEXT NOT NULL PRIMARY KEY,
  generation_id  TEXT NOT NULL,
  policy_digest  TEXT NOT NULL CHECK(length(policy_digest) = 64),
  choices_digest TEXT NOT NULL CHECK(choices_digest IN ('','none') OR length(choices_digest) = 64),
  output_digest  TEXT NOT NULL CHECK(length(output_digest) IN (0,64)),
  reviewed_at_ms INTEGER NOT NULL CHECK(reviewed_at_ms >= 0),
  agent_state    TEXT NOT NULL CHECK(agent_state IN ('not_asked','waiting','reading','done','not_waiting')),
  agent          TEXT NOT NULL,
  FOREIGN KEY (session_id, generation_id)
    REFERENCES session_generations(session_id, generation_id) ON DELETE CASCADE
) STRICT;

CREATE TRIGGER IF NOT EXISTS session_entry_bodies_keep_choices BEFORE DELETE ON session_entry_bodies
WHEN EXISTS (SELECT 1 FROM session_redaction_choices WHERE body_id = old.body_id)
BEGIN
  UPDATE session_redaction_choices SET entry_index = old.entry_index, body_id = (
    SELECT n.body_id FROM session_entry_bodies n
    WHERE n.body_id <> old.body_id AND n.session_id = old.session_id
      AND n.entry_type IS old.entry_type AND n.role IS old.role
      AND n.content_preview IS old.content_preview AND n.tool_input IS old.tool_input AND n.tool_output IS old.tool_output
      AND n.extra IS old.extra AND n.extra_verbatim IS old.extra_verbatim
    ORDER BY abs(n.entry_index - old.entry_index) LIMIT 1)
  WHERE body_id = old.body_id;
  DELETE FROM session_redaction_choices WHERE decision = 'leave_in' AND kind IN ('finding','turn') AND body_id IS NULL AND session_id = old.session_id;
END;

CREATE TABLE IF NOT EXISTS published_transcripts (
  village_origin TEXT NOT NULL,
  owner_user_id  TEXT NOT NULL,
  session_id     TEXT NOT NULL,
  transcript_id  TEXT NOT NULL,
  keep_private   INTEGER NOT NULL DEFAULT 0 CHECK(keep_private IN (0,1)),
  PRIMARY KEY (village_origin, owner_user_id, session_id)
) STRICT;

INSERT OR IGNORE INTO published_transcripts (village_origin, owner_user_id, session_id, transcript_id)
SELECT village_origin, owner_user_id, session_id, remote_transcript_id FROM (
  SELECT village_origin, owner_user_id, session_id, remote_transcript_id, row_number() OVER (
    PARTITION BY village_origin, owner_user_id, session_id
    ORDER BY remote_updated_at DESC, published_at DESC, remote_transcript_id DESC) AS newest
  FROM session_publications)
WHERE newest = 1;
`

// ErrUnreleasedSchema says that a store has the current version number and not
// its tables, because a build that was never released made it.
var ErrUnreleasedSchema = errors.New("this store was made by a build of Peasant that was never released")

// refuseUnreleasedSchemaOnConn refuses a store that a build made while this
// migration was still being written. Its version number says that nothing is to
// be upgraded, and its tables are other ones.
func refuseUnreleasedSchemaOnConn(conn *sqlite.Conn, dbPath string) error {
	found := 0
	err := sqlitex.Execute(conn, `SELECT (SELECT COUNT(*) FROM pragma_table_info('session_redaction_choices') WHERE name = 'entry_index')
  + (SELECT COUNT(*) FROM pragma_table_info('published_transcripts') WHERE name = 'keep_private')`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error { found = stmt.ColumnInt(0); return nil },
	})
	if err != nil {
		return fmt.Errorf("store: open %s: read its tables: %w", dbPath, err)
	}
	if found != 2 {
		return fmt.Errorf("store: open %s: %w, and its tables do not fit this version; nothing was changed; put back a copy from before that build, or move this file aside and run `peasant harvest`", dbPath, ErrUnreleasedSchema)
	}
	return nil
}
