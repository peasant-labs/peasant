package store

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	sqlite "github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

var (
	_ ingest.SessionIndexStateReader = (*Store)(nil)
	_ ingest.RecordedTextReader      = (*Store)(nil)
)

// ReadIndexState captures the actual nullable SQL state. A missing row returns
// nil, nil; database access failures return an error. It does not read source
// files or run a parser, and does not turn unknown input into a successful proof.
func (s *Store) ReadIndexState(ctx context.Context, sessionID ingest.SessionID) (_ *ingest.SessionIndexState, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: capture index state for session %s before parsing: take connection: %w; no replacement was authorized; restore database access and retry", sessionID, err)
	}
	defer s.pool.Put(conn)
	defer sqlitex.Save(conn)(&err)
	return readIndexStateOnConn(conn, sessionID)
}

// ReadRecordedText says how much of a session's text the database holds. Text
// that is as long as a preview can be was cut, unless its full text is stored
// too. A generation always has the full text.
func (s *Store) ReadRecordedText(ctx context.Context, sessionID ingest.SessionID) (recorded ingest.RecordedText, err error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return recorded, fmt.Errorf("store: read how much text of session %s is recorded: take connection: %w; nothing was replaced; restore database access and retry", sessionID, err)
	}
	defer s.pool.Put(conn)
	err = sqlitex.Execute(conn, `SELECT COALESCE(g.ts_end, (SELECT MAX(e.timestamp_ms) FROM session_entries e WHERE e.session_id = s.session_id), 0),
g.generation_id IS NULL AND EXISTS (SELECT 1 FROM session_entries e WHERE e.session_id = s.session_id
  AND length(CAST(e.content_preview AS BLOB)) > ?
  AND NOT EXISTS (SELECT 1 FROM session_entry_full_content f WHERE f.session_id = e.session_id AND f.entry_index = e.entry_index))
FROM sessions s
LEFT JOIN session_generations g ON g.session_id = s.session_id AND g.generation_id = s.active_generation_id
WHERE s.session_id = ?`, &sqlitex.ExecOptions{
		// A preview ends before a character that does not fit, so it can be up
		// to three bytes shorter than the limit.
		Args: []any{defaults.ContentPreviewLimit - utf8.UTFMax, string(sessionID)},
		ResultFunc: func(row *sqlite.Stmt) error {
			recorded = ingest.RecordedText{EndMs: row.ColumnInt64(0), Cut: row.ColumnInt(1) == 1}
			return nil
		},
	})
	if err != nil {
		return recorded, fmt.Errorf("store: read how much text of session %s is recorded: %w; nothing was replaced; restore database access and retry", sessionID, err)
	}
	return recorded, nil
}

func validateIndexInputClaim(write ingest.SessionEntryWrite) error {
	if write.ExpectedState != nil && write.ExpectedState.SessionID != write.SessionID {
		return &ingest.StaleIndexWorkError{SessionID: write.SessionID}
	}
	// A claimed identity is what the write establishes when the captured state
	// records none. It must be a digest, and it must agree with the captured
	// state whenever that state records an identity; both are checked with or
	// without an input proof, because the claim is a fact about the pair the
	// write consumed.
	if write.ArtifactIdentity != nil && write.ExpectedState == nil {
		return fmt.Errorf("store: artifact identity claim for session %s has no captured SQL state; replacement was refused before changing rows; capture the current state before claiming the pair identity", write.SessionID)
	}
	if write.ArtifactIdentity != nil && !validIndexInputHash(*write.ArtifactIdentity) {
		return fmt.Errorf("store: artifact identity claim for session %s is not a valid digest; replacement was refused before changing rows; supply the actual consumed pair identity or omit the claim", write.SessionID)
	}
	if write.ArtifactIdentity != nil && write.ExpectedState != nil && write.ExpectedState.ArtifactHash != nil && *write.ArtifactIdentity != *write.ExpectedState.ArtifactHash {
		return fmt.Errorf("store: artifact identity claim for session %s contradicts the captured state; replacement was refused before changing rows; capture the actual current pair identity and retry", write.SessionID)
	}
	if write.IndexedInputHash == nil {
		return nil
	}
	storedIdentity := write.ExpectedState != nil && write.ExpectedState.ArtifactHash != nil && validIndexInputHash(*write.ExpectedState.ArtifactHash)
	claimedIdentity := write.ArtifactIdentity != nil && validIndexInputHash(*write.ArtifactIdentity)
	if !validIndexInputHash(*write.IndexedInputHash) || write.ExpectedState == nil ||
		write.IndexerVersion < 1 || (!storedIdentity && !claimedIdentity) {
		return fmt.Errorf("store: input proof for session %s lacks a valid digest, captured artifact identity or positive producing indexer revision; replacement was refused before changing rows; supply the actual captured SQL state and successfully consumed input, or omit the input proof", write.SessionID)
	}
	return nil
}

func validIndexInputHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	for _, character := range hash {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func sameIndexState(a, b *ingest.SessionIndexState) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.SessionID == b.SessionID && a.Harness == b.Harness && a.IndexerVersion == b.IndexerVersion &&
		a.PublicationCaptureRevision == b.PublicationCaptureRevision &&
		a.PublicationBound == b.PublicationBound && a.ContentStatus == b.ContentStatus &&
		sameIndexValue(a.ArtifactHash, b.ArtifactHash) && sameIndexValue(a.IndexVersion, b.IndexVersion) &&
		sameIndexValue(a.IndexedAt, b.IndexedAt) && sameIndexValue(a.IndexedInputHash, b.IndexedInputHash) &&
		sameIndexValue(a.SessionEntriesHash, b.SessionEntriesHash)
}

func sameIndexValue[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
