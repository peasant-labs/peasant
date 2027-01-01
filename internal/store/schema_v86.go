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
// A text is there by its names only: digests under a key made from the salt of
// this installation, one for each way the text reads. The salt is in this
// database, so the names keep a text from being read here by accident, and not
// from someone who has the file and tries every short text. That person has the
// transcript too, until the session is pruned. A choice stays then, so that it
// counts again when the session is read again, but not the digest of a text that
// is short enough to be guessed: only that there was a redaction, and the
// session waits for the person. The table has no foreign key for that reason. A
// row to redact goes only when the person leaves that very text or image in,
// which is recorded in its place. seen names the places where a
// redacted text was last seen, each by a digest of what is around it. While one
// of them is gone, nothing of the session is published. A fixed value in it marks
// a secret that a rule recognised in another session, which was pruned. That row
// is no choice of the person, makes no session wait, and goes with the session.
// A row of the kind places holds the single places where the person left in a
// text that is redacted everywhere else: name is the text, and seen the places,
// each by a digest of the whole message it stands in, so none moves to another.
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
  session_id   TEXT NOT NULL,
  kind         TEXT NOT NULL CHECK(kind IN ('text','message','image','places','all_images','instructions','memory')),
  name         BLOB NOT NULL CHECK(length(name) = CASE WHEN kind IN ('text','message','image','places') THEN 32 ELSE 0 END),
  rule         TEXT NOT NULL,
  decision     TEXT NOT NULL CHECK(decision IN ('redact','leave_in')),
  forms        BLOB NOT NULL CHECK((length(forms) > 0) = (kind IN ('text','message'))),
  seen         BLOB NOT NULL,
  chosen_at_ms INTEGER NOT NULL CHECK(chosen_at_ms >= 0),
  PRIMARY KEY (session_id, kind, name, rule),
  CHECK(rule = '' OR decision = 'leave_in')
) STRICT;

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
	err := sqlitex.Execute(conn, `SELECT (SELECT COUNT(*) FROM sqlite_schema WHERE name = 'session_redaction_choices' AND sql LIKE '%''places''%')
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
