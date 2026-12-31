package export

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// Options says which stored text an export reads and what it hides.
type Options struct {
	// Selection names the read. The zero value reads the session's authority.
	// LastGood reads the last-good full transcript while a newer incomplete
	// attempt is kept beside it; the store resolves the generation itself, so
	// no caller-supplied identifier can select a full read.
	Selection ingest.SessionReadSelection
	// Redactor hides secrets, emails and username paths in everything the
	// export returns. nil uses the standard engine without custom patterns.
	Redactor redact.JSONRedactor
	// FullText returns the text as it is stored. Only a caller whose user asked
	// for the full text sets it.
	FullText bool
	// Keep says which instruction and memory files the harness loaded stay. The
	// zero value leaves them out, also of the full text.
	Keep loadedfiles.Keep
	// Found, when set, is told what the session holds of those files.
	Found *loadedfiles.Found
}

// leaveOut is the rule for the loaded files over the stored entries.
func (o Options) leaveOut(entries []schema.SessionEntry) []schema.SessionEntry {
	left, found := loadedfiles.LeaveOut(entries, o.Keep)
	if o.Found != nil {
		o.Found.Merge(found)
	}
	return left
}

func (o Options) apply(payload *schema.SessionDetailPayload) (*schema.SessionDetailPayload, error) {
	if payload != nil && o.Keep != (loadedfiles.Keep{Instructions: true, Memory: true}) {
		payload.RetainedUnknown = slices.DeleteFunc(payload.RetainedUnknown, func(record schema.RetainedUnknownRecord) bool {
			return loadedfiles.HoldsRequestCopy(payload.Harness, record)
		})
	}
	if o.FullText {
		if err := ValidateExportPayload(payload); err != nil {
			return nil, err
		}
		return payload, nil
	}
	redactor := o.Redactor
	if redactor == nil {
		baseline, err := NewBaselineRedactor()
		if err != nil {
			return nil, err
		}
		redactor = baseline
	}
	return applyExportRedaction(payload, redactor)
}

// ExportSnapshotPayload builds one export payload through the durable
// snapshot boundary. It is the export half of the single payload-construction
// boundary shared with detail reads and publication packaging: the snapshot's
// shared lock covers hydration through final serialization, and the caller
// writes the returned payload after the lock is released. The payload is
// redacted with the standard engine.
func ExportSnapshotPayload(ctx context.Context, reader indexformat.SnapshotReader, resolver indexformat.ContentResolver, sessionID schema.SessionID) (*schema.SessionDetailPayload, error) {
	_, payload, err := transcript.BuildSnapshotDetailBytes(ctx, reader, resolver, sessionID, Options{}.leaveOut)
	if err != nil {
		return nil, err
	}
	return Options{}.apply(payload)
}

// ExportSession exports a session's authority, redacted with the standard
// engine. Filesystem and managed-root arguments remain for caller
// compatibility only.
func ExportSession(ctx context.Context, db *store.Store, fs ingest.FileSystem, sessionID string, managedRoots ...string) (*schema.SessionDetailPayload, error) {
	return ExportSessionWithOptions(ctx, db, fs, sessionID, Options{}, managedRoots...)
}

// ExportSessionSelected is ExportSession for an explicitly selected read.
func ExportSessionSelected(ctx context.Context, db *store.Store, fs ingest.FileSystem, sessionID string, selection ingest.SessionReadSelection, managedRoots ...string) (*schema.SessionDetailPayload, error) {
	return ExportSessionWithOptions(ctx, db, fs, sessionID, Options{Selection: selection}, managedRoots...)
}

// ExportSessionWithOptions reads verified full database content and context in
// one snapshot and returns it as the options say.
//
// A session with a committed managed generation is exported through the durable
// snapshot boundary: immutable blobs hydrate full arguments/results before
// folding, and the shared lock covers hydration through serialization. Legacy
// sessions without a generation use the preserved content-capture path. A
// corrupt managed artifact fails the export; it never falls back to truncated
// content.
//
// A session that keeps a newer incomplete attempt beside its last-good
// generation is REFUSED here rather than falling through to the legacy read: the
// newer attempt must never be served as the session, and the preserved legacy
// path must never leak the last-good content past the refusal. The explicit
// last-good exit is a LastGood selection, which still refuses an active
// authority that is itself only a preview.
func ExportSessionWithOptions(ctx context.Context, db *store.Store, fs ingest.FileSystem, sessionID string, opts Options, managedRoots ...string) (*schema.SessionDetailPayload, error) {
	if db.GenerationSnapshotsSupported() {
		sid, err := ingest.NewSessionID(sessionID)
		if err != nil {
			return nil, fmt.Errorf("export session %s: %w", sessionID, err)
		}
		_, payload, err := transcript.BuildSnapshotDetailBytesSelected(ctx, db, db, opts.Selection, sid, opts.leaveOut)
		if err == nil {
			payload, err = opts.apply(payload)
		}
		if err == nil {
			return payload, nil
		}
		if !errors.Is(err, transcript.ErrLegacySnapshot) {
			// A latest-attempt refusal, a corrupt artifact, or any other managed
			// failure is returned as-is: the preserved legacy path must never be
			// reached with a managed generation present.
			return nil, fmt.Errorf("export session %s: %w", sessionID, err)
		}
	}
	payload, err := buildLegacyExportPayload(ctx, db, fs, sessionID, opts)
	if err != nil {
		return nil, err
	}
	return opts.apply(payload)
}

func buildLegacyExportPayload(ctx context.Context, db *store.Store, fs ingest.FileSystem, sessionID string, opts Options) (*schema.SessionDetailPayload, error) {
	snapshot, err := db.ReadSessionContentSelected(ctx, sessionID, opts.Selection)
	if err != nil {
		return nil, fmt.Errorf("export session %s: %w", sessionID, err)
	}
	if snapshot == nil {
		return nil, fmt.Errorf("export session %s: %w", sessionID, ErrSessionNotFound)
	}
	detail, dbEntries := snapshot.Detail, opts.leaveOut(snapshot.Entries)
	sid := schema.SessionID(sessionID)
	// Build an ingest.Session so we can call SessionToDetail.
	fullSession := &ingest.Session{ID: sid}
	if detail != nil {
		fullSession.Harness = defaults.Harness(detail.ModelHarness)
		fullSession.Model = detail.ModelID
		fullSession.ThinkingLevel = detail.ThinkingLevel
		fullSession.ThinkingLevelRaw = detail.ThinkingLevelRaw
		fullSession.ThinkingLevelHistory = append([]schema.ThinkingLevelChange(nil), detail.ThinkingLevelHistory...)
		fullSession.Project = detail.ProjectName
		fullSession.ProjectPath = detail.ProjectPath
		fullSession.StartTime = time.UnixMilli(detail.StartMs)
		if detail.EndMs > 0 {
			fullSession.EndTime = time.UnixMilli(detail.EndMs)
		}
		fullSession.Metadata.TotalTokens = detail.TokensTotal
		fullSession.Metadata.TurnCount = detail.TurnCount
		conversationTurnCount := int64(detail.ConversationTurnCount)
		fullSession.ConversationTurnCount = &conversationTurnCount
		if detail.StartMs > 0 && detail.EndMs > 0 {
			fullSession.Metadata.Duration = time.Duration(detail.EndMs-detail.StartMs) * time.Millisecond
		}
		if detail.GitBranch != nil {
			fullSession.GitBranch = *detail.GitBranch
		}
		if detail.GitRemote != nil {
			fullSession.GitRemote = *detail.GitRemote
		}
		fullSession.PushedAt = detail.PushedAt
	}
	// Convert to the standardized detail payload — same as the session viewer.
	imageFacts, factErr := db.ImageFacts(ctx, sid)
	if factErr != nil {
		return nil, fmt.Errorf("export session %s: join image rows: %w", sessionID, factErr)
	}
	projection, err := transcript.EntriesToProjectionValidated(dbEntries, transcript.ProjectionOptions{Harness: fullSession.Harness, ImageFacts: imageFacts})
	if err != nil {
		return nil, fmt.Errorf("export session %s: validate captured entries: %w", sessionID, err)
	}
	payload, err := transcript.SessionToDetailValidatedWithProjection(fullSession, projection)
	if err != nil {
		return nil, fmt.Errorf("export.ExportSession: load full transcript before export: %w", err)
	}

	return payload, nil
}
