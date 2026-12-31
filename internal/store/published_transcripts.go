package store

import (
	"context"
	"fmt"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// PublishedTranscript names the transcript that this computer last published for
// a session from one village account. Unlike the publication receipt it outlives
// the session here, so a transcript the person deleted online stays deleted when
// the session is pruned and read again.
type PublishedTranscript struct {
	VillageOrigin string
	OwnerUserID   string
	SessionID     schema.SessionID
	TranscriptID  schema.TranscriptID
	// KeepPrivate says that the person published the session again after they
	// deleted its transcript, and has not shared the new one themselves.
	KeepPrivate bool
}

// PublishedTranscripts returns what this computer published from one village
// account, in the order of the sessions. A session can be gone from the store.
func (s *Store) PublishedTranscripts(ctx context.Context, origin, owner string) ([]PublishedTranscript, error) {
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the published transcripts: acquire SQLite connection: %w", err)
	}
	defer s.pool.Put(conn)
	var published []PublishedTranscript
	err = sqlitex.Execute(conn, `SELECT session_id, transcript_id, keep_private FROM published_transcripts
WHERE village_origin = ? AND owner_user_id = ? ORDER BY session_id`, &sqlitex.ExecOptions{
		Args: []any{origin, owner},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			published = append(published, PublishedTranscript{
				VillageOrigin: origin, OwnerUserID: owner,
				SessionID: schema.SessionID(stmt.ColumnText(0)), TranscriptID: schema.TranscriptID(stmt.ColumnText(1)),
				KeepPrivate: stmt.ColumnBool(2),
			})
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("read the published transcripts: %w", err)
	}
	return published, nil
}

// SetPublishedTranscript saves p in place of what the account published for the
// session before.
func (s *Store) SetPublishedTranscript(ctx context.Context, p PublishedTranscript) (err error) {
	complete := p.VillageOrigin != "" && p.OwnerUserID != "" && p.SessionID != "" && p.TranscriptID != ""
	if !complete {
		return fmt.Errorf("save a published transcript: the site, the account, the session and the transcript are all needed; nothing was saved")
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("save a published transcript: acquire SQLite connection: %w", err)
	}
	defer s.pool.Put(conn)
	endFn, err := beginWrite(conn, "save the published transcript of session "+string(p.SessionID))
	if err != nil {
		return fmt.Errorf("save a published transcript: %w", err)
	}
	defer endFn(&err)
	err = sqlitex.Execute(conn, `INSERT INTO published_transcripts (village_origin, owner_user_id, session_id, transcript_id, keep_private)
VALUES (?, ?, ?, ?, ?) ON CONFLICT (village_origin, owner_user_id, session_id)
DO UPDATE SET transcript_id = excluded.transcript_id, keep_private = excluded.keep_private`, &sqlitex.ExecOptions{
		Args: []any{p.VillageOrigin, p.OwnerUserID, string(p.SessionID), string(p.TranscriptID), p.KeepPrivate},
	})
	if err != nil {
		return fmt.Errorf("save a published transcript: %w", err)
	}
	return nil
}
