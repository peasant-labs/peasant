package store

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// The refusals of a stored redaction. None of them is a reason to use the raw
// text instead: a caller that must hand out redacted text removes what is
// stored with InvalidateRedactedProjection and redacts again, or stops.
var (
	ErrProjectionImmutable = errors.New("a redacted projection with another output already exists for this generation, policy and choices")
	ErrProjectionCorrupt   = errors.New("the stored redaction findings are damaged or are not what the same policy gives now")
	// ErrGenerationNotActive says that the session moved on while it was
	// redacted. Read the session again and redact what it holds now.
	ErrGenerationNotActive = errors.New("the generation is not the active one of its session")
)

const redactedProjectionTable = "session_redacted_projections"

// RedactedProjection says what one generation of a session looks like after
// redaction, by the digest of the output. The output itself is not stored: it
// is made from the raw generation and the stored findings, and compared with
// OutputDigest.
type RedactedProjection struct {
	SessionID             ingest.SessionID
	GenerationID          string
	RedactionPolicyDigest string
	// ChoicesDigest names the person's choices about single findings that the
	// output was made with: NoRedactionChoices, or 64 lowercase hex
	// characters. The findings do not depend on it.
	ChoicesDigest  string
	RedactionLevel redact.RedactionLevel
	RuleSetVersion string
	EngineIdentity string
	// OutputDigest is the digest of the redacted entries in order.
	OutputDigest string
	CreatedAtMs  int64
}

func (p RedactedProjection) validate() error {
	if err := validatePolicyColumns(p.RedactionLevel, p.RuleSetVersion, p.EngineIdentity); err != nil {
		return err
	}
	for name, digest := range map[string]string{"policy": p.RedactionPolicyDigest, "output": p.OutputDigest} {
		if !isLowerHexDigest(digest) {
			return fmt.Errorf("store: write the redacted projection of session %s: the %s digest %q is not 64 lowercase hex characters; nothing was written", p.SessionID, name, digest)
		}
	}
	if p.ChoicesDigest != NoRedactionChoices && !isLowerHexDigest(p.ChoicesDigest) {
		return fmt.Errorf("store: write the redacted projection of session %s: the choices digest %q is neither %q nor 64 lowercase hex characters; nothing was written; pass store.NoRedactionChoices when the session has no choices", p.SessionID, p.ChoicesDigest, NoRedactionChoices)
	}
	if p.CreatedAtMs < 0 {
		return fmt.Errorf("store: write the redacted projection of session %s: creation time %d is before 1970; nothing was written; pass the time in Unix milliseconds", p.SessionID, p.CreatedAtMs)
	}
	return nil
}

// RedactedProjection returns the projection of a generation under a policy and
// a set of choices, or ok == false. A projection made for another generation,
// policy or set of choices is not an answer, so it is not returned.
func (s *Store) RedactedProjection(ctx context.Context, id ingest.SessionID, generationID, policyDigest, choicesDigest string) (projection RedactedProjection, ok bool, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return RedactedProjection{}, false, fmt.Errorf("store: take connection to read the redacted projection of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	stored, ok, err := readProjectionOnConn(conn, id)
	if err != nil || !ok || stored.GenerationID != generationID || stored.RedactionPolicyDigest != policyDigest || stored.ChoicesDigest != choicesDigest {
		return RedactedProjection{}, false, err
	}
	return stored, true, nil
}

// RedactionFindings returns the session's stored records under a policy, by
// source. A source that is not in the result has no record, and the rules read
// it. A record can come from an earlier generation of the session, because an
// unchanged entry keeps its row.
//
// The record of an entry proves itself: applying its findings must give the
// text its Output digest names (see push.RebuildEntries).
func (s *Store) RedactionFindings(ctx context.Context, id ingest.SessionID, policyDigest string) (map[findings.Digest]findings.Record, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: take connection to read the redaction findings of session %s: %w", id, err)
	}
	defer s.pool.Put(conn)
	records := map[findings.Digest]findings.Record{}
	err = eachFindingsRowOnConn(conn, id, func(row findingsRow) error {
		if row.policy.String() != policyDigest {
			return nil
		}
		record, err := findings.Decode(row.source, row.output, row.document)
		if err != nil {
			return fmt.Errorf("%w: %w; nothing was returned; remove them with InvalidateRedactedProjection and redact the session again", ErrProjectionCorrupt, err)
		}
		record.EntryIndex = row.entryIndex
		records[record.Source] = record
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("store: read the redaction findings of session %s: %w", id, err)
	}
	return records, nil
}

// StoreRedactedProjection writes the projection of the active generation and
// the record of each of its entries, and removes what they replace: an earlier
// projection of the session, and every record that is not in this one. A
// session therefore never holds more than one projection and one record per
// entry, whatever number of policies it was redacted under.
//
// Writing the same result again changes nothing, the creation time included.
// Two results that name the same text and the same policy and differ are
// refused: ErrProjectionCorrupt for a record, and ErrProjectionImmutable for
// the whole output. A stored record that names another text than the one given
// is replaced, so a result that was made from text the session does not hold
// does not stay in the way of the right one.
//
// The store cannot check that the records hold no transcript text beyond what
// findings.Decode refuses. They come from push.FindingsRecorder.
func (s *Store) StoreRedactedProjection(ctx context.Context, p RedactedProjection, records []findings.Record) (txnErr error) {
	if err := p.validate(); err != nil {
		return err
	}
	policy, err := hex.DecodeString(p.RedactionPolicyDigest)
	if err != nil {
		return fmt.Errorf("store: write the redacted projection of session %s: %w; nothing was written", p.SessionID, err)
	}
	given := make(map[int]findingsRow, len(records))
	for _, record := range records {
		document, err := record.Encode()
		if err == nil {
			_, err = findings.Decode(record.Source, record.Output, document)
		}
		if err != nil {
			return fmt.Errorf("store: write the redaction findings of session %s: %w; nothing was written", p.SessionID, err)
		}
		given[record.EntryIndex] = findingsRow{policy: findings.Digest(policy), source: record.Source, output: record.Output, document: document}
	}

	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to write the redacted projection of session %s: %w; nothing was written", p.SessionID, err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "write the redacted projection of session "+p.SessionID.String())
	if err != nil {
		return err
	}
	defer endFn(&txnErr)

	active, err := readActiveGenerationOnConn(conn, p.SessionID)
	if err != nil {
		return err
	}
	if active == nil || *active != p.GenerationID {
		return fmt.Errorf("store: write the redacted projection of session %s, generation %s: %w; nothing was written; read the session again and redact its active generation", p.SessionID, p.GenerationID, ErrGenerationNotActive)
	}
	bodies, err := mainBodyIDsOnConn(conn, p.SessionID, p.GenerationID)
	if err != nil {
		return err
	}
	rows := make(map[int64]findingsRow, len(given))
	for index, row := range given {
		body, ok := bodies[index]
		if !ok {
			return fmt.Errorf("store: write the redaction findings of session %s: generation %s has no saved entry %d in the database, so the findings would have no source; nothing was written; read the session again and redact its active generation", p.SessionID, p.GenerationID, index)
		}
		rows[body] = row
	}
	var replaced []int64
	if err := eachFindingsRowOnConn(conn, p.SessionID, func(stored findingsRow) error {
		row, ok := rows[stored.bodyID]
		switch {
		case !ok || stored.policy != row.policy || stored.source != row.source:
			replaced = append(replaced, stored.bodyID)
		case stored.output != row.output || !bytes.Equal(stored.document, row.document):
			return ErrProjectionCorrupt
		default:
			delete(rows, stored.bodyID)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("store: write the redacted projection of session %s: %w; nothing was written; remove what is stored with InvalidateRedactedProjection and write again", p.SessionID, err)
	}
	for _, body := range replaced {
		if err := sqlitex.Execute(conn, `DELETE FROM session_redaction_findings WHERE body_id = ?`, &sqlitex.ExecOptions{Args: []any{body}}); err != nil {
			return fmt.Errorf("store: remove replaced redaction findings of session %s: %w; nothing was written; retry", p.SessionID, err)
		}
	}
	for body, row := range rows {
		var document any
		if len(row.document) > 0 {
			document = row.document
		}
		if err := sqlitex.Execute(conn, `INSERT INTO session_redaction_findings(body_id, policy_digest, source_digest, output_digest, findings) VALUES (?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{Args: []any{body, row.policy[:], row.source[:], row.output[:], document}}); err != nil {
			return fmt.Errorf("store: write redaction findings of session %s: %w; nothing was written; retry", p.SessionID, err)
		}
	}

	stored, ok, err := readProjectionOnConn(conn, p.SessionID)
	if err != nil {
		return err
	}
	if ok && stored.GenerationID == p.GenerationID && stored.RedactionPolicyDigest == p.RedactionPolicyDigest && stored.ChoicesDigest == p.ChoicesDigest {
		same := p
		same.CreatedAtMs = stored.CreatedAtMs
		if same == stored {
			return nil
		}
		// With a record that was not there before, the stored output was made
		// from something else and is replaced.
		if len(rows) == 0 {
			return fmt.Errorf("store: write the redacted projection of session %s, generation %s: %w; the stored one is unchanged; the same inputs made two results, so check that every redaction input is in the policy", p.SessionID, p.GenerationID, ErrProjectionImmutable)
		}
	}
	if err := sqlitex.Execute(conn, `INSERT OR REPLACE INTO session_redacted_projections(session_id, generation_id, redaction_policy_digest, choices_digest, redaction_level, rule_set_version, engine_identity, output_digest, created_at_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{
		Args: []any{string(p.SessionID), p.GenerationID, p.RedactionPolicyDigest, p.ChoicesDigest, string(p.RedactionLevel), p.RuleSetVersion, p.EngineIdentity, p.OutputDigest, p.CreatedAtMs},
	}); err != nil {
		return fmt.Errorf("store: write the redacted projection of session %s, generation %s: %w; nothing was written; retry", p.SessionID, p.GenerationID, err)
	}
	return nil
}

// InvalidateRedactedProjection removes a session's projection and findings. A
// session without them is not an error.
func (s *Store) InvalidateRedactedProjection(ctx context.Context, id ingest.SessionID) (txnErr error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("store: take connection to remove the redacted projection of session %s: %w; nothing was removed", id, err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "remove the redacted projection of session "+id.String())
	if err != nil {
		return err
	}
	defer endFn(&txnErr)
	for _, statement := range []string{
		`DELETE FROM session_redacted_projections WHERE session_id = ?`,
		`DELETE FROM session_redaction_findings WHERE body_id IN (SELECT body_id FROM session_entry_bodies WHERE session_id = ?)`,
	} {
		if err := sqlitex.Execute(conn, statement, &sqlitex.ExecOptions{Args: []any{string(id)}}); err != nil {
			return fmt.Errorf("store: remove the redacted projection of session %s: %w; nothing was removed; retry", id, err)
		}
	}
	return nil
}

func readProjectionOnConn(conn *sqlite.Conn, id schema.SessionID) (p RedactedProjection, ok bool, err error) {
	err = sqlitex.Execute(conn, `SELECT generation_id, redaction_policy_digest, choices_digest, redaction_level, rule_set_version, engine_identity, output_digest, created_at_ms FROM session_redacted_projections WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			ok = true
			p = RedactedProjection{
				SessionID:             id,
				GenerationID:          stmt.ColumnText(0),
				RedactionPolicyDigest: stmt.ColumnText(1),
				ChoicesDigest:         stmt.ColumnText(2),
				RedactionLevel:        redact.RedactionLevel(stmt.ColumnText(3)),
				RuleSetVersion:        stmt.ColumnText(4),
				EngineIdentity:        stmt.ColumnText(5),
				OutputDigest:          stmt.ColumnText(6),
				CreatedAtMs:           stmt.ColumnInt64(7),
			}
			return nil
		},
	})
	if err != nil {
		return RedactedProjection{}, false, fmt.Errorf("store: read the redacted projection of session %s: %w", id, err)
	}
	return p, ok, nil
}

// findingsRow is one row of session_redaction_findings with the position of its
// entry.
type findingsRow struct {
	bodyID                 int64
	entryIndex             int
	policy, source, output findings.Digest
	document               []byte
}

// eachFindingsRowOnConn visits the findings of every saved entry of a session,
// those of a superseded generation included.
func eachFindingsRowOnConn(conn *sqlite.Conn, id schema.SessionID, visit func(findingsRow) error) error {
	return sqlitex.Execute(conn, `SELECT f.body_id, b.entry_index, f.policy_digest, f.source_digest, f.output_digest, f.findings
FROM session_entry_bodies b JOIN session_redaction_findings f ON f.body_id = b.body_id WHERE b.session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{string(id)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			row := findingsRow{bodyID: stmt.ColumnInt64(0), entryIndex: stmt.ColumnInt(1), document: make([]byte, stmt.ColumnLen(5))}
			stmt.ColumnBytes(2, row.policy[:])
			stmt.ColumnBytes(3, row.source[:])
			stmt.ColumnBytes(4, row.output[:])
			stmt.ColumnBytes(5, row.document)
			return visit(row)
		},
	})
}

// mainBodyIDsOnConn returns the row that holds the text of each main entry of
// a generation, by position.
func mainBodyIDsOnConn(conn *sqlite.Conn, id schema.SessionID, generationID string) (map[int]int64, error) {
	rowsGeneration, err := rowsGenerationIDOnConn(conn, id, generationID)
	if err != nil {
		return nil, err
	}
	bodies := map[int]int64{}
	if err := sqlitex.Execute(conn, `SELECT m.entry_index, b.body_id
FROM session_generation_entries m JOIN session_entry_bodies b ON b.session_id = m.session_id AND b.body_digest = m.body_digest
WHERE m.session_id = ? AND m.generation_id = ? AND m.partition_id = 0`, &sqlitex.ExecOptions{
		Args: []any{string(id), rowsGeneration},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			bodies[stmt.ColumnInt(0)] = stmt.ColumnInt64(1)
			return nil
		},
	}); err != nil {
		return nil, fmt.Errorf("store: look up the saved entries of session %s, generation %s: %w", id, generationID, err)
	}
	return bodies, nil
}
