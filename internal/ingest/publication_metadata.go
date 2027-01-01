package ingest

import (
	"context"
	"fmt"
	"slices"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/schema"
)

// CWDProvenanceKind records what the source inspection established, not a
// directory guessed from the project, the managed file, or the current process.
type CWDProvenanceKind string

const (
	CWDSourceExact     CWDProvenanceKind = "source_exact"
	CWDSourceWorkspace CWDProvenanceKind = "source_workspace"
	CWDSourceWorktree  CWDProvenanceKind = "source_worktree"
	CWDSourceAbsent    CWDProvenanceKind = "source_absent"
	CWDNotRecovered    CWDProvenanceKind = "not_recovered"
)

// AllCWDProvenanceKinds is the closed set a session row can store.
var AllCWDProvenanceKinds = []CWDProvenanceKind{CWDSourceExact, CWDSourceWorkspace, CWDSourceWorktree, CWDSourceAbsent, CWDNotRecovered}

// NamesFolder reports whether the kind says which folder a session was recorded
// in. It is an allow-list: every other kind, and one added later, names none.
func (k CWDProvenanceKind) NamesFolder() bool {
	return k == CWDSourceExact || k == CWDSourceWorktree
}

func NewCWDProvenanceKind(raw string) (CWDProvenanceKind, error) {
	v := CWDProvenanceKind(raw)
	if !slices.Contains(AllCWDProvenanceKinds, v) {
		return "", fmt.Errorf("ingest: unknown CWD provenance during metadata capture; publication cannot use unverified evidence; inspect the source with peasant ingest and retry")
	}
	return v, nil
}

// PublicationReadiness describes capture/index consistency, not wire validation.
// In particular, model validation remains the publication consumer's obligation.
type PublicationReadiness string

const (
	PublicationReady       PublicationReadiness = "ready"
	PublicationNeedsIngest PublicationReadiness = "needs_ingest"
)

// PublicationInputBundle is read from one database snapshot. A committed read
// includes the selected generation and composes its count and graph facts into
// Metadata; capture-only reads leave Generation nil. Stored capture evidence is
// never rewritten. Generation blobs may only be hydrated during the callback.
type PublicationInputBundle struct {
	Generation         *indexformat.ReadSnapshot
	ProjectPath        string
	ContentCapture     SessionContentCapture
	Metadata           schema.UnifiedMetadata
	Entries            []schema.SessionEntry
	Quality            *schema.QualityMetrics
	Associations       []schema.PublishedAssociation
	SessionOrigin      sessionorigin.Origin
	ReceiptProjectHash schema.ProjectHash
	CaptureRevision    int64
	Readiness          PublicationReadiness
	// LatestAttemptPending reports that the session retains a latest
	// incomplete preview beside its last-good full generation. Publication is
	// refused while it is set, because publishing would certify the newer
	// preview as the session; an explicit last-good read clears it and uploads
	// the last-good authority instead. The pending fact itself stays visible in
	// the inventory and in readiness; this flag only names why the refusal
	// happened, so the caller can report the actionable coexistence reason.
	LatestAttemptPending bool
	// UnreadParts is how many parts of the session peasant could not read. They
	// are already left out of Entries and of the hydrated detail when
	// push.LoadPublicationInput returns, and the review states the count.
	UnreadParts int
	// Choices is what the person chose to redact or to leave in. The messages
	// they redacted are already taken out of Entries and Generation; a build
	// applies the rest.
	Choices redactchoice.Set
	// LoadedFiles are the instruction and memory files the harness loaded into
	// the session. The ones the choice leaves out are already replaced in
	// Entries and in the hydrated detail when push.LoadPublicationInput returns.
	LoadedFiles loadedfiles.Found
}

// PublicationInputReader keeps managed content alive through the
// callback. Consumers hydrate the generation there, then release the snapshot
// before performing network I/O. An error is a refusal, not a legacy fallback.
//
// The selected form names which generation the read answers for: a LastGood
// selection bypasses only the latest-attempt refusal and uploads the last-good
// authority through the unchanged active read. The zero selection is authority
// mode and behaves exactly like WithCommittedPublicationInput.
type PublicationInputReader interface {
	indexformat.ContentResolver
	WithCommittedPublicationInput(context.Context, SessionID, func(PublicationInputBundle) error) error
	WithCommittedPublicationInputSelected(context.Context, SessionID, SessionReadSelection, func(PublicationInputBundle) error) error
}

// PublicationCaptureStore is optional so existing SessionStore callers retain
// their API. Only an explicitly source-proven capture receives a revision.
type PublicationCaptureStore interface {
	InsertSessionsWithRevisions(context.Context, []StoreEntry) (map[SessionID]int64, error)
}

// SessionCommitMergeStore retains prior bindings when source recovery observes
// only a subset of historical Git evidence (or Git is no longer available).
type SessionCommitMergeStore interface {
	MergeSessionCommits(context.Context, SessionID, []CommitInfo) error
}

// SessionCommitProjectionStore writes the current commit projection without
// clearing the saved pair identity. preserveExisting false replaces that
// projection, matching a complete detection. true merges, matching an
// incomplete detection that must not drop a binding Git could not rediscover.
// The association ledger stays append-only either way.
type SessionCommitProjectionStore interface {
	ListSessionCommits(context.Context, SessionID) ([]CommitInfo, error)
	WriteSessionCommitProjection(context.Context, SessionID, []CommitInfo, bool) error
}
