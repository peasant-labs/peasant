package mock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

var _ api.SegmentReader = (*TranscriptStore)(nil)

// TranscriptStore is a throwaway SQLite store that holds the mock sessions'
// transcripts. With the sessions section mocked, the server reads every
// transcript route from it: the segment directory and segments, and the
// positioned directory, segments, window and outline the session page reads
// with v=2. The store cuts, folds and positions those reads with its own code,
// exactly as it does for a harvested session, so the mock supplies only the
// sessions and their stored entries (storedEntries) and decides nothing about
// how a transcript is served.
//
// It lives in a directory os.MkdirTemp makes under the OS temporary directory,
// never one derived from HOME or XDG, and never opens the analytics store. It
// refuses to open when the temporary directory lies inside the real data
// directory. Close removes the directory, as does a failed open. A server
// killed before it closes the store (SIGKILL) leaves one directory named
// peasant-mock-transcripts-* in the OS temporary directory, which the OS
// cleans up and nothing reads again.
type TranscriptStore struct {
	*store.Store
	root string
}

// ServeTranscripts makes the mock transcript store the stored-session reader
// of a server whose provider mocks the sessions section, so every transcript
// read (the v1 segments and the v=2 positioned reads) serves the mock sessions
// the list and detail reads name rather than the analytics store, which does
// not hold them. It opens nothing for any other provider. dataDir is the real
// data directory the analytics store lives in. The returned close closes the
// store and removes its directory, and is never nil.
func ServeTranscripts(ctx context.Context, cfg *api.ServerConfig, p *Provider, dataDir string) (close func() error, err error) {
	progressive, ok := cfg.Provider.(*api.ProgressiveProvider)
	if !ok || !progressive.Mocked(defaults.MockSections.Sessions) {
		return func() error { return nil }, nil
	}
	transcripts, err := OpenTranscriptStore(ctx, p, dataDir)
	if err != nil {
		return nil, err
	}
	cfg.SegmentReader = transcripts
	return transcripts.Close, nil
}

// OpenTranscriptStore creates the temporary directory, opens a new store in it
// and writes every mock session the transcript routes can name. A session whose
// identifier the session ID contract refuses (the generated sessions) cannot be
// requested through a transcript route, so it is not written. dataDir is the
// real data directory; the open fails, creating nothing, when the temporary
// directory lies inside it.
func OpenTranscriptStore(ctx context.Context, p *Provider, dataDir string) (_ *TranscriptStore, err error) {
	if err := refuseInsideDataDir(dataDir); err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp("", "peasant-mock-transcripts-")
	if err != nil {
		return nil, fmt.Errorf("mock transcript store: create its temporary directory under %q: %w; nothing was opened; point TMPDIR at a writable directory", os.TempDir(), err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(root)
		}
	}()
	dbPath := string(defaults.ResolveDBFilePathWith(root))
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("mock transcript store: create %s: %w", filepath.Dir(dbPath), err)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("mock transcript store: open %s: %w", dbPath, err)
	}
	transcripts := &TranscriptStore{Store: db, root: root}
	defer func() {
		if err != nil {
			_ = db.Close()
		}
	}()
	for i := range p.sessions {
		if err := transcripts.write(ctx, &p.sessions[i]); err != nil {
			return nil, err
		}
	}
	return transcripts, nil
}

// refuseInsideDataDir fails when the OS temporary directory resolves inside the
// real data directory, so a mock run can never write beside the real store.
// A data directory that does not exist cannot hold the temporary directory.
func refuseInsideDataDir(dataDir string) error {
	if dataDir == "" {
		return fmt.Errorf("mock transcript store: no data directory was named; nothing was opened; pass the real data directory so the store can be kept out of it")
	}
	data, err := filepath.EvalSymlinks(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("mock transcript store: resolve the data directory %s: %w; nothing was opened", dataDir, err)
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return fmt.Errorf("mock transcript store: resolve the temporary directory %s: %w; nothing was opened; point TMPDIR at an existing directory outside %s", os.TempDir(), err, dataDir)
	}
	rel, err := filepath.Rel(data, tmp)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("mock transcript store: the temporary directory %s lies inside the data directory %s; nothing was opened, because the mock store must never sit beside the real store; point TMPDIR outside %s", os.TempDir(), dataDir, dataDir)
	}
	return nil
}

// Revision is the revision the v1 segment reads report: the one the mock
// detail read reports. Nothing writes to the store after it is opened, so a
// segment read pinned to the detail's revision reads exactly what the detail
// counted. The v=2 positioned reads report the store's own revision, which
// counts the writes that filled it; no reader compares the two.
func (t *TranscriptStore) Revision(context.Context) (string, error) {
	return mockReadRevision, nil
}

// Close closes the store and removes its temporary directory.
func (t *TranscriptStore) Close() error {
	return errors.Join(t.Store.Close(), os.RemoveAll(t.root))
}

func (t *TranscriptStore) write(ctx context.Context, session *ingest.Session) error {
	id, err := ingest.NewSessionID(string(session.ID))
	if err != nil {
		return nil // no transcript route accepts this identifier
	}
	entries, err := storedEntries(session)
	if err != nil {
		return err
	}
	versions, ok := ingest.HarvesterVersionRegistry[session.Harness]
	if !ok {
		return fmt.Errorf("mock transcript store: session %s names harness %q, which ingest.HarvesterVersionRegistry does not declare; no stored format can be chosen for it; give the mock session a registered harness", id, session.Harness)
	}
	metadata, err := t.metadata(id, session)
	if err != nil {
		return err
	}
	if err := t.InsertSessions(ctx, []ingest.StoreEntry{metadata}); err != nil {
		return fmt.Errorf("mock transcript store: record session %s: %w", id, err)
	}
	results := t.IndexSessionEntryBatch(ctx, []ingest.SessionEntryWrite{{
		SessionID:          id,
		Result:             indexformat.V1{Entries: entries},
		IndexVersion:       versions.IndexVersion,
		RequireFullContent: true,
		ContentCapture: ingest.SessionContentCaptureWrite{
			Status:          ingest.ContentCaptureComplete,
			SourceAuthority: ingest.ContentSourceNewIngest,
			CaptureFormat:   ingest.ContentCaptureFormatFull,
		},
	}})
	if len(results) != 1 {
		return fmt.Errorf("mock transcript store: writing the entries of session %s answered %d results, want one", id, len(results))
	}
	if results[0].Err != nil {
		return fmt.Errorf("mock transcript store: write the entries of session %s: %w", id, results[0].Err)
	}
	return nil
}

// metadata is the stored session row of one mock session: its identity,
// harness, model, project and times, as a harvest records them.
func (t *TranscriptStore) metadata(id ingest.SessionID, session *ingest.Session) (ingest.StoreEntry, error) {
	source, err := ingest.NewResolvedPath(filepath.Join(t.root, string(id)+".jsonl"))
	if err != nil {
		return ingest.StoreEntry{}, fmt.Errorf("mock transcript store: source path of session %s: %w", id, err)
	}
	var model schema.ModelID
	if session.Model != "" {
		if model, err = ingest.NewModelID(session.Model); err != nil {
			return ingest.StoreEntry{}, fmt.Errorf("mock transcript store: model of session %s: %w", id, err)
		}
	}
	start, end := session.StartTime.UnixMilli(), session.EndTime.UnixMilli()
	return ingest.StoreEntry{
		Metadata: &ingest.UnifiedMetadata{
			SchemaVersion: ingest.CurrentSchemaVersion,
			SessionID:     id,
			ModelHarness:  session.Harness,
			Model:         model,
			Timestamp:     ingest.TimestampInfo{Start: start, End: end, Ingested: &end},
			Source:        ingest.SourceInfo{FilePath: string(source), Format: ingest.SourceFormatJSONL},
			Project:       ingest.ProjectInfo{Hash: mockProjectHash(session.Project), Name: session.Project},
			Stats: ingest.StatsInfo{
				TurnCount:  len(session.Turns),
				DurationMs: end - start,
			},
			Subagents:   []ingest.SubagentRef{},
			Diagnostics: ingest.DiagnosticsInfo{Warnings: []ingest.DiagnosticEntry{}},
		},
		Session: ingest.DiscoveredSession{
			SessionID:    id,
			Harness:      session.Harness,
			SourcePath:   source,
			SourceFormat: ingest.SourceFormatJSONL,
		},
	}, nil
}
