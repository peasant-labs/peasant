package ingest

import (
	"context"
	"errors"
	"fmt"
	"github.com/peasant-labs/schema"
)

// ContentBackfillShapeMismatch means no persisted state was changed. A force
// reindex may instead replace the canonical projection with annotation remapping.
var ContentBackfillShapeMismatch = errors.New("content backfill shape mismatch: stored canonical entries or derived rows differ; no data changed; run harvest index --force to replace entries with annotation remapping")

func NewTranscriptOrigin(n int) (TranscriptOrigin, error) {
	switch n {
	case 0:
		return TranscriptOriginFile, nil
	case 1:
		return TranscriptOriginOpenCodeLegacySQLite, nil
	case 2:
		return TranscriptOriginOpenCodeCurrentSQLite, nil
	}
	return 0, fmt.Errorf("content capture: unknown transcript origin %d; regenerate capture using a supported source", n)
}

type ContentCaptureStatus string

const (
	ContentCaptureComplete   ContentCaptureStatus = "complete"
	ContentCaptureIncomplete ContentCaptureStatus = "incomplete"
	ContentCaptureFailed     ContentCaptureStatus = "failed"
)

func NewContentCaptureStatus(s string) (ContentCaptureStatus, error) {
	switch s {
	case "complete":
		return ContentCaptureComplete, nil
	case "incomplete":
		return ContentCaptureIncomplete, nil
	case "failed":
		return ContentCaptureFailed, nil
	}
	return "", fmt.Errorf("content capture: unknown status %q; use complete, incomplete or failed before storing capture", s)
}

// ContentCaptureFailureCode says WHY a stored capture is not complete, in a
// value the selector can act on.
//
// The distinction it carries is between "not certified yet" and "this build
// cannot certify this input". A legacy preview-only capture must be certified
// once; a capture the current strict parser already refused cannot change
// until the input changes or a newer indexer ships, so re-parsing it on every
// harvest is work that can never succeed. An empty code means no failure was
// recorded, which is the not-certified-yet state.
type ContentCaptureFailureCode string

const (
	// ContentCaptureNoFailure is the absent code: nothing refused this capture.
	ContentCaptureNoFailure ContentCaptureFailureCode = ""
	// ContentCaptureUnknownDataRetained marks uninterpreted evidence. A full
	// certificate additionally requires validated payloads and source coordinates.
	ContentCaptureUnknownDataRetained ContentCaptureFailureCode = "unknown_data_retained"
	// ContentCaptureStrictRefused means the strict parser refused this exact
	// input under the recorded producer, and the tolerant projection was stored
	// instead. Previews show it; nothing certifies it.
	ContentCaptureStrictRefused ContentCaptureFailureCode = "strict_capture_refused"
	// ContentCaptureSourceRecordsOmitted means the stored transcript is KNOWN
	// to be missing source records: ingest wrote the artifact without them.
	//
	// It is named for what its predicate attests and no more. Three ingest
	// diagnostics raise it and they have different causes and different
	// remedies: a record longer than the scanner line limit, a part type this
	// build's OpenCode adapter does not know, and a part whose parent message
	// is absent from the native source. The session's own metadata diagnostics
	// say which happened and what fixes it, so nothing here should claim a
	// cause it cannot tell apart.
	//
	// What all three share is why the strict parser refuses the transcript
	// however often it is re-read: the records are not in it, and re-harvesting
	// the same source omits them again. That makes it permanent for this build
	// in the same way a refused record is, and a newer Peasant lifts it through
	// the producer term or through the bytes a re-ingest changes.
	ContentCaptureSourceRecordsOmitted ContentCaptureFailureCode = "source_records_omitted"
	// ContentCaptureLegacyPreviewOnly marks the captures the content-capture
	// migration wrote for sessions that predate it. Nothing refused them; no
	// build ever tried to certify them, so a build that can certify them owes
	// exactly one attempt and this code is NOT a steady state.
	ContentCaptureLegacyPreviewOnly ContentCaptureFailureCode = "legacy_preview_only"
)

// NewContentCaptureFailureCode returns the named code for a stored value, or
// an error for any value this build cannot name. Callers at store boundaries
// must treat that error as a refusal and never as the absent code: the
// selector acts on this value, so an unknown code read as "no failure" would
// put a session back into pending work on every harvest, forever.
func NewContentCaptureFailureCode(s string) (ContentCaptureFailureCode, error) {
	switch code := ContentCaptureFailureCode(s); code {
	case ContentCaptureNoFailure, ContentCaptureStrictRefused, ContentCaptureSourceRecordsOmitted, ContentCaptureLegacyPreviewOnly, ContentCaptureUnknownDataRetained:
		return code, nil
	}
	return "", fmt.Errorf("content capture: unknown failure code %q; use strict_capture_refused or source_records_omitted for a refusal this build recorded, legacy_preview_only for a capture that predates content capture, or the empty code when no failure was recorded, before storing capture", s)
}

type ContentSourceAuthority string

const (
	ContentSourceNewIngest       ContentSourceAuthority = "new_ingest"
	ContentSourcePeasantSnapshot ContentSourceAuthority = "peasant_snapshot"
	ContentSourceProviderSource  ContentSourceAuthority = "provider_source"
	ContentSourceNone            ContentSourceAuthority = "none"
)

func NewContentSourceAuthority(s string) (ContentSourceAuthority, error) {
	switch s {
	case "new_ingest":
		return ContentSourceNewIngest, nil
	case "peasant_snapshot":
		return ContentSourcePeasantSnapshot, nil
	case "provider_source":
		return ContentSourceProviderSource, nil
	case "none":
		return ContentSourceNone, nil
	}
	return "", fmt.Errorf("content capture: unknown source authority %q; select an attributable source before storing capture", s)
}

// ContentCaptureFormat names the shape of a stored transcript capture. The
// closed set mirrors the CHECK constraint on session_content_captures.
type ContentCaptureFormat string

const (
	// ContentCaptureFormatFull: every entry of the session is stored, so the
	// row is eligible for full_content reads.
	ContentCaptureFormatFull ContentCaptureFormat = "full"
	// ContentCaptureFormatPreviewOnly: only the bounded preview projection is
	// stored, so a full_content read of the row fails closed.
	ContentCaptureFormatPreviewOnly ContentCaptureFormat = "preview_only"
	// ContentCaptureFormatLegacyPreviewOnly: preview_only as inferred for rows
	// that predate full content capture. New ingest never writes it.
	ContentCaptureFormatLegacyPreviewOnly ContentCaptureFormat = "legacy_preview_only"
)

// AllContentCaptureFormats returns the canonical closed set in declared order.
func AllContentCaptureFormats() []ContentCaptureFormat {
	return []ContentCaptureFormat{ContentCaptureFormatFull, ContentCaptureFormatPreviewOnly, ContentCaptureFormatLegacyPreviewOnly}
}

func (f ContentCaptureFormat) String() string { return string(f) }

// NewContentCaptureFormat validates a raw capture-format string at a trust
// boundary. Unknown text fails closed instead of becoming a silent cast.
func NewContentCaptureFormat(raw string) (ContentCaptureFormat, error) {
	for _, f := range AllContentCaptureFormats() {
		if raw == string(f) {
			return f, nil
		}
	}
	return "", fmt.Errorf("content capture: unknown capture format %q read at the store boundary in ingest.NewContentCaptureFormat; the value is outside the closed set %v, so the capture cannot be trusted or rewritten; store one of those formats, or run harvest index --force to recapture the session", raw, AllContentCaptureFormats())
}

type SessionEntryWriteMode string

const (
	SessionEntryWriteReplaceAll      SessionEntryWriteMode = "replace_all"
	SessionEntryWriteContentBackfill SessionEntryWriteMode = "content_backfill"
	// SessionEntryWriteFormatConversion rewrites the stored representation of
	// entries that a prior parser run already produced. It is not a parser run:
	// it preserves the producing indexer, its timestamp and the stored input
	// proof.
	SessionEntryWriteFormatConversion SessionEntryWriteMode = "format_conversion"
	// SessionEntryWriteExplicitRebuild marks an operator-initiated rebuild
	// (manual restamp, harvest index --force, Reindex) that deliberately
	// replaces full read authority with a preview and carries honesty through
	// readiness dropping to needs-ingest. It is exempt from the last-good
	// preview-over-full refusal on the same principle as a format conversion:
	// accidental/hostile downgrades stay refused, explicit rebuilds proceed.
	SessionEntryWriteExplicitRebuild SessionEntryWriteMode = "explicit_rebuild"
)

func NewSessionEntryWriteMode(s string) (SessionEntryWriteMode, error) {
	switch s {
	case "", "replace_all":
		return SessionEntryWriteReplaceAll, nil
	case "content_backfill":
		return SessionEntryWriteContentBackfill, nil
	case "format_conversion":
		return SessionEntryWriteFormatConversion, nil
	case "explicit_rebuild":
		return SessionEntryWriteExplicitRebuild, nil
	}
	return "", fmt.Errorf("content write: unknown mode %q; use replace_all, content_backfill, format_conversion or explicit_rebuild", s)
}

type SessionContentCaptureWrite struct {
	PublicationCaptureRevision int64
	Status                     ContentCaptureStatus
	SourceAuthority            ContentSourceAuthority
	TranscriptOrigin           TranscriptOrigin
	CaptureFormat              ContentCaptureFormat
	CapturedAtMs               int64
	FailureCode                ContentCaptureFailureCode
	FailureMessage             string
}

// PublicationCaptureWrite is a caller-certified publication-capture agreement:
// the captured metadata snapshot and the working-directory provenance kind the
// caller proved by inspecting the source. It is supplied only by a caller that
// can certify both. The store records exactly what it is given and never
// derives a provenance kind of its own.
type PublicationCaptureWrite struct {
	Metadata      UnifiedMetadata
	CWDProvenance CWDProvenanceKind
}

type SessionContentCapture struct {
	PublicationCaptureRevision int64
	SessionID                  SessionID
	Status                     ContentCaptureStatus
	SourceAuthority            ContentSourceAuthority
	TranscriptOrigin           TranscriptOrigin
	CaptureFormat              ContentCaptureFormat
	EntryCount                 int
	ContentRowCount            int
	FullCaptureSHA256          string
	CapturedAtMs               int64
	FailureCode                ContentCaptureFailureCode
	FailureMessage             string
}
type SessionEntryReadMode string

const (
	SessionEntryReadPreview     SessionEntryReadMode = "preview"
	SessionEntryReadFullContent SessionEntryReadMode = "full_content"
	// SessionEntryReadAvailable reads the content that is actually stored: the
	// full content when the capture is complete, the bounded preview projection
	// otherwise. It is never gated on capture completeness, publication
	// readiness, recovery or a native source, and it never certifies content
	// for export or publication; use SessionEntryReadFullContent for that.
	SessionEntryReadAvailable SessionEntryReadMode = "available"
)

func NewSessionEntryReadMode(s string) (SessionEntryReadMode, error) {
	switch s {
	case "", "preview":
		return SessionEntryReadPreview, nil
	case "full_content":
		return SessionEntryReadFullContent, nil
	case "available":
		return SessionEntryReadAvailable, nil
	}
	return "", fmt.Errorf("content read: unknown mode %q; use preview, full_content or available", s)
}

type SessionEntryReadOptions struct {
	Mode         SessionEntryReadMode
	FromIndex    int
	Limit        int
	SoftMaxBytes int64
	// GenerationRefs keeps each entry's source ref and provenance when the
	// session reads from a managed generation. The turn fold keeps a turn with
	// no text of its own, such as a tool call carrier, only when its entry has
	// a source ref, and the stored turn counts are folded from entries that
	// have them. A reader whose turns must be the turns those counts count sets
	// this; other readers get the ref-less projection. It changes nothing for a
	// session with no managed generation.
	GenerationRefs bool
}
type SessionEntryReadPage struct {
	Entries   []schema.SessionEntry
	Capture   SessionContentCapture
	FromIndex int
	NextIndex *int
	BytesRead int64
}

// FullSessionEntryReader returns a complete verified capture from one snapshot.
// Zero selects asymmetric initial/continuation budgets; positive overrides all pages.
type FullSessionEntryReader interface {
	LoadFullSessionEntries(context.Context, SessionID, int64) ([]schema.SessionEntry, SessionContentCapture, error)
}

type SessionEntryFullReader interface {
	FullSessionEntryReader
	ListEntries(context.Context, SessionID) ([]schema.SessionEntry, error)
	ListEntriesRange(context.Context, schema.SessionID, int, int) ([]schema.SessionEntry, error)
	ReadSessionEntries(context.Context, SessionID, SessionEntryReadOptions) (SessionEntryReadPage, error)
	GetSessionContentCapture(context.Context, SessionID) (SessionContentCapture, bool, error)
}

// ContentCaptureIncompleteSession names one recovery target. The harness and
// the session start time travel with the identifier so a caller can scope,
// order and report recovery work without a second lookup per session.
type ContentCaptureIncompleteSession struct {
	SessionID SessionID
	Harness   Harness
	StartMs   int64
}

type ContentBackfillTargetStore interface {
	// One listing, one row shape. Recovery needs the harness and start time
	// beside the identifier to scope and report its work, and the cursor to
	// resume a walk, so that is the only listing offered: an identifier-only
	// variant returned a second shape for the same question and told a caller
	// less than it needs. A session that was never indexed is not listed: it has
	// no content to complete, and the index stage stores it whole.
	ListContentCaptureIncompleteSessionsAfter(context.Context, SessionID, int, StoreScope) ([]ContentCaptureIncompleteSession, error)
	LookupSessionLocation(context.Context, SessionID) (string, string, error)
	LookupSourceInfo(context.Context, SessionID) (string, SourceFormat, string, error)
	IndexSessionEntryBatch(context.Context, []SessionEntryWrite) []SessionEntryWriteResult
}
