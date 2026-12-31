package ingest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/schema"
)

// StoreScope narrows a database-driven pass to a named set of stored sessions.
//
// The ZERO VALUE IS INVALID. Every pass that takes one refuses it with an
// actionable error before it reads or writes anything, so a forgotten argument
// or a never-initialized caller value can never silently become whole-store
// work. Build one with AllStoredSessions or StoredSessions.
type StoreScope struct {
	kind storeScopeKind
	ids  []SessionID
}

type storeScopeKind uint8

const (
	storeScopeUnset storeScopeKind = iota // invalid
	storeScopeAll
	storeScopeNarrowed
)

// AllStoredSessions is the full-run scope: every stored session. A full run's
// SQL result is unchanged by carrying it.
func AllStoredSessions() StoreScope {
	return StoreScope{kind: storeScopeAll}
}

// StoredSessions narrows the scope to ids. The scope owns a sorted,
// deduplicated copy and drops empty ids.
//
// A nil or empty input is a NARROWED scope that selects NO session. It never
// widens to the whole store: an empty selection must stay empty, because a
// silently-wide scope would turn every scoped run into a full run. Use
// AllStoredSessions for the full run.
func StoredSessions(ids []SessionID) StoreScope {
	unique := make([]SessionID, 0, len(ids))
	seen := make(map[SessionID]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	slices.Sort(unique)
	return StoreScope{kind: storeScopeNarrowed, ids: unique}
}

// Narrowed reports whether the scope names a cohort, and returns a copy of its
// ids. The all-store scope reports false. The zero scope also reports false, so
// a caller MUST call Validate before asking: Narrowed alone cannot tell
// "everything" from "uninitialized".
func (s StoreScope) Narrowed() ([]SessionID, bool) {
	if s.kind != storeScopeNarrowed {
		return nil, false
	}
	return slices.Clone(s.ids), true
}

// IsAll reports whether the scope is the full-store value.
func (s StoreScope) IsAll() bool { return s.kind == storeScopeAll }

// Validate refuses the zero scope. operation names the pass that received it,
// so the error states where the bad value was met.
func (s StoreScope) Validate(operation string) error {
	if s.kind == storeScopeAll || s.kind == storeScopeNarrowed {
		return nil
	}
	return fmt.Errorf(
		"store: %s was given a zero StoreScope; a pass with no scope would read or write the whole store, "+
			"which a narrowed run must never do; where: the ingest.StoreScope argument of store.%s in internal/ingest/store_iface.go; "+
			"when: before any connection was taken or row was read; impact: no row was read or written; "+
			"fix: pass ingest.AllStoredSessions() for a full run or ingest.StoredSessions(ids) for a named cohort",
		operation, operation)
}

// ProjectScope narrows CleanupOrphanProjects to a named set of project
// identities. The ZERO VALUE IS INVALID, on the same rule as StoreScope:
// every pass that takes one refuses it before doing any work.
type ProjectScope struct {
	kind   storeScopeKind
	hashes []ProjectHash
}

// AllProjects is the full-run scope: every stored project.
func AllProjects() ProjectScope {
	return ProjectScope{kind: storeScopeAll}
}

// Projects narrows the scope to hashes. The scope owns a sorted, deduplicated
// copy and drops empty hashes.
//
// A nil or empty input is a NARROWED scope that selects NO project. It never
// widens to the whole store. Use AllProjects for the full run.
func Projects(hashes []ProjectHash) ProjectScope {
	unique := make([]ProjectHash, 0, len(hashes))
	seen := make(map[ProjectHash]struct{}, len(hashes))
	for _, hash := range hashes {
		if hash == "" {
			continue
		}
		if _, duplicate := seen[hash]; duplicate {
			continue
		}
		seen[hash] = struct{}{}
		unique = append(unique, hash)
	}
	slices.Sort(unique)
	return ProjectScope{kind: storeScopeNarrowed, hashes: unique}
}

// Narrowed reports whether the scope names projects, and returns a copy of
// their hashes. The all-store scope reports false. The zero scope also reports
// false, so a caller MUST call Validate before asking.
func (s ProjectScope) Narrowed() ([]ProjectHash, bool) {
	if s.kind != storeScopeNarrowed {
		return nil, false
	}
	return slices.Clone(s.hashes), true
}

// IsAll reports whether the scope is the full-store value.
func (s ProjectScope) IsAll() bool { return s.kind == storeScopeAll }

// Validate refuses the zero scope, naming the pass that received it.
func (s ProjectScope) Validate(operation string) error {
	if s.kind == storeScopeAll || s.kind == storeScopeNarrowed {
		return nil
	}
	return fmt.Errorf(
		"store: %s was given a zero ProjectScope; a pass with no scope would delete orphan projects across the whole store, "+
			"which a narrowed run must never do; where: the ingest.ProjectScope argument of store.%s in internal/ingest/store_iface.go; "+
			"when: before any connection was taken or row was deleted; impact: no row was read or deleted; "+
			"fix: pass ingest.AllProjects() for a full run or ingest.Projects(hashes) for a named set",
		operation, operation)
}

// SessionSourceReader is the store capability LOCATE uses to re-read sessions
// the store already records. Both reads are batched: one primary-key read and
// one parent-index read, never a scan of the session population.
type SessionSourceReader interface {
	// StoredSessionSources returns the stored rows named by ids, keyed by id.
	// Sessions that are not stored are absent from the map; an empty input
	// returns an empty map without reading anything.
	StoredSessionSources(ctx context.Context, ids []SessionID) (map[SessionID]StoredSessionSource, error)
	// StoredChildren returns the stored sessions whose logical parent is one of
	// the named parents, keyed by that parent.
	//
	// It covers both halves of a stored child. A child whose availability cache
	// is populated is read through idx_sessions_parent. A child stored before
	// its parent is found only through its durable logical-parent evidence: the
	// started_by target of its generation, or, for a legacy pair that carries no
	// generation evidence, the publication metadata's parentUuid. Both durable
	// reads are driven from the named parents and seek their target indexes.
	// Without the second half a Codex or OpenCode child stored before its
	// parent would be invisible.
	StoredChildren(ctx context.Context, parents []SessionID) (map[SessionID][]StoredSessionSource, error)
}

// DerivedLookupReader is the store capability the teammate-link and Codex
// duplicate/parent decisions use. Every method is an indexed read; none scans
// the stored population.
type DerivedLookupReader interface {
	// CountClaudeIdentityDeclarers counts the stored root transcripts that
	// declare id, through the partial identity index (one row per root path).
	CountClaudeIdentityDeclarers(ctx context.Context, id ClaudeTeammateIdentity) (int, error)
	// CountClaudeIdentitySpawners counts the distinct spawner transcripts that
	// name id, through the (team, name) spawns index.
	CountClaudeIdentitySpawners(ctx context.Context, id ClaudeTeammateIdentity) (int, error)
	// ClaudeIdentitySpawnerPaths returns the stored spawner transcript paths
	// that name (team, name), read through the (team, name) spawns index.
	//
	// The read is bounded: at most two paths are returned, which is enough for
	// the caller's zero/one/many decision. Every path the bound reads comes
	// back, in path order, so a caller that sees more than one can refuse the
	// ambiguous identity instead of silently taking the first. An identity no
	// stored transcript spawns returns an empty slice.
	ClaudeIdentitySpawnerPaths(ctx context.Context, team, name string) ([]string, error)
	// CountCodexRolloutsBySession counts the catalogued rollout paths that carry
	// id. Two paths mean the id is a duplicate and the run must refuse it.
	CountCodexRolloutsBySession(ctx context.Context, id SessionID) (int, error)
	// CodexRolloutPaths returns the catalogued rollout paths that carry id, in
	// path order, for a parent lookup.
	CodexRolloutPaths(ctx context.Context, id SessionID) ([]ResolvedPath, error)
}

// CurrentCommitAssociation is the push-facing projection of a durable local
// association. It carries no session ID because the enclosing publish identity
// supplies it on the wire.
type CurrentCommitAssociation struct {
	ID                 schema.AssociationID
	ObservedCommitHash string
}

// SessionLocation holds the host_slug, parent_id, and diff-relevant DB columns
// for a session already in the database. Populated by BulkLookupSessionLocations
// before the DIFF stage so classifySession can use DB state without reading metadata.json.
type SessionLocation struct {
	// Readiness is a bulk repair hint, not a substitute for the bundle read.
	ProjectHash          schema.ProjectHash
	OpaqueHostID         string
	GitRemote            *string
	PublicationReadiness PublicationReadiness
	// PublicationBound is the binding half alone: a current metadata capture
	// the stored index records. Readiness ANDs content eligibility on top, so
	// a bound refusal or preview is not ready but is not unbound either.
	PublicationBound bool
	CaptureRevision  int64
	// AdapterVersion is sessions.adapter_version: the newest adapter revision
	// this row's stored work has been parsed at. A retained latest attempt
	// advances it without replacing the active generation.
	AdapterVersion          *int
	HostSlug                string
	ParentID                string // empty string if the session has no parent
	IngestedMs              *int64 // nil if unknown; populated from DB ingested_ms column
	SchemaVersion           int    // 0 if unknown; populated from DB schema_version column
	SourceFingerprint       []byte // nil for rows created before captured-source evidence
	SourceEvidenceSupported bool   // true when the backing schema carries source_fingerprint
	// ContentFailureCode is the stored session_content_captures.failure_code,
	// the empty code when no capture row exists. The DIFF classifier reads it
	// with the two fields below to recognize a refusal this build cannot lift
	// without opening the pair.
	ContentFailureCode ContentCaptureFailureCode
	// ContentPublishable reports the store's canonical full-content
	// eligibility independently of publication metadata binding. A partial
	// capture is eligible only when its stored entries were certified as full
	// and carry the required proof. This bulk hint does not verify the payload;
	// the full-content reader still checks it before returning any content.
	ContentPublishable bool
	// IndexerVersion is the stored sessions.index_version: the revision of the
	// parser that produced the stored index.
	IndexerVersion int
	// IndexedInputHash is the stored sessions.indexed_input_hash. It is the
	// proof that the stored index consumed a specific captured input; nil means
	// the write recorded no proof, so nothing anchors the stored result to the
	// bytes it claims to describe.
	IndexedInputHash *string
	// TranscriptOrigin is the stored session_content_captures.transcript_origin
	// (0 / TranscriptOriginFile when no capture row exists).
	TranscriptOrigin TranscriptOrigin
}

// MetricSeedStore reads stored adapter statistics independently of computed
// results. A nil seed means no stored input has been reconciled yet.
type MetricSeedStore interface {
	GetMetricSeed(ctx context.Context, sessionID SessionID) (*StatsInfo, error)
}

// StoredMetadataReader recovers only recorded metadata from one SQL snapshot.
// Sparse JSON preserves absent historical fields, especially adapter statistics;
// computed metrics are not a substitute for missing extraction evidence.
type StoredMetadataReader interface {
	ReadStoredMetadata(ctx context.Context, sessionID SessionID) ([]byte, error)
}

// SessionLocationLookup is satisfied by anything that can answer where a
// session id already lives in the store: its host slug and parent id, or
// that it is not stored yet. It names exactly the one method SessionStore
// and MetricsStore below both already declare for their own reasons; this
// narrow form lets a consumer that needs only this one capability (for
// example, confirming a cross-run linking candidate is really persisted
// before pointing a child at it) depend on that capability alone, without
// pulling in either wider store interface.
type SessionLocationLookup interface {
	// LookupSessionLocation returns the host_slug and parent_id for a known
	// session. Returns empty strings and nil error if the session is not in
	// the DB yet.
	LookupSessionLocation(ctx context.Context, sessionID SessionID) (hostSlug string, parentID string, err error)
}

// LogicalParentReader is the optional store capability that answers the ONE
// logical-parent question: the started_by evidence target of the session's
// active generation (or its latest attempt when none is active), falling back
// to the availability cache. A nil answer means no known logical parent; it
// never proves a root.
//
// It is deliberately narrower than SessionLocationLookup. The location lookup
// answers which cached row exists, which is what on-disk path construction
// needs; a consumer that must know WHO the parent is — for example, keeping an
// ancestor-cycle walk honest — depends on this accessor instead, so it follows
// the durable evidence even while the availability cache is NULL.
type LogicalParentReader interface {
	LogicalParentForSession(ctx context.Context, sessionID SessionID) (*string, error)
}

// OpenCodeSeqCursorStore is the optional store capability that records the
// OpenCode change cursor: the last ingested newest-event sequence per session.
// A store that implements it lets the pipeline re-ingest a session whose current
// sequence moved past the stored value even when no time column changed, closing
// the in-place-rewrite blind spot. A store that does not implement it keeps the
// clock-only behaviour.
type OpenCodeSeqCursorStore interface {
	BulkLookupOpenCodeSeqCursors(ctx context.Context, sessionIDs []SessionID) (map[SessionID]int64, error)
	UpsertOpenCodeSeqCursor(ctx context.Context, sessionID SessionID, seq int64) error
}

// ParentCacheReconcile names one stored independently admitted child whose
// logical parent became available after the child was admitted. The store
// applies it as an FK availability-cache update only when both rows exist and
// no parent-cache cycle would form. It never re-extracts, relocates, or
// re-selects the child, and it never rewrites the managed logical evidence.
type ParentCacheReconcile struct {
	Child  SessionID
	Parent SessionID
}

// OrphanParentReconciler is the optional store capability that heals the FK
// availability cache of an independently admitted child after a later harvest
// makes its logical parent available, and re-queues the settled parent-linked
// rows whose origin verdict predates that repair so the next origin resolve
// pass re-judges them. Every parent-link repair resets the row's origin
// watermark. The production store implements it; a store that does not keeps
// the cache and the origin watermarks unchanged.
type OrphanParentReconciler interface {
	// ListUncachedChildrenOfParents returns the stored, still-uncached
	// independently admitted children whose durable logical-parent evidence
	// names one of the given parents. The lookup is scoped to the named
	// targets and reads persisted evidence only: it never opens a managed
	// metadata file and never enumerates unrelated stored roots.
	ListUncachedChildrenOfParents(ctx context.Context, parents []SessionID, harnesses []Harness) ([]ParentCacheReconcile, error)
	// ReconcileParentCache applies the given cache updates in one transaction.
	// An update whose child or parent is not stored, whose edge is a
	// self-parent, or that would close a parent-cache cycle is skipped; every
	// other update commits or the whole reconciliation rolls back.
	ReconcileParentCache(ctx context.Context, updates []ParentCacheReconcile) error
	// InvalidateStaleParentOrigins resets origin_version to 0 for every stored
	// codex or opencode row in scope that carries a parent link but an unknown
	// origin verdict at the current rule version, and returns how many rows it
	// re-queued. It is idempotent: a second application returns zero. Claude
	// Code rows and parentless roots are never touched.
	InvalidateStaleParentOrigins(ctx context.Context, scope StoreScope) (int64, error)
}

// SessionStore abstracts SQLite persistence for the pipeline.
// Defined in ingest (not store) to maintain the DI direction:
// store implements this interface; pipeline depends on it.
type SessionStore interface {
	InsertSessions(ctx context.Context, entries []StoreEntry) error
	// LookupSessionLocation returns the host_slug and parent_id for a known session.
	// Returns empty strings and nil error if the session is not in the DB yet.
	LookupSessionLocation(ctx context.Context, sessionID SessionID) (hostSlug string, parentID string, err error)
	// BulkLookupSessionLocations returns host_slug and parent_id for all given
	// session IDs in a single query. Sessions not found in the DB are omitted
	// from the returned map (not an error). This is the preferred method for
	// pre-populating a cache before the DIFF stage to avoid per-session queries.
	BulkLookupSessionLocations(ctx context.Context, sessionIDs []SessionID) (map[SessionID]SessionLocation, error)
	// UpsertSessionCommits atomically replaces all commit rows for a session
	// (DELETE + INSERT within a transaction). An empty commits slice deletes
	// all existing rows for the session without inserting new ones.
	// Non-fatal in the pipeline: callers log on error and continue.
	UpsertSessionCommits(ctx context.Context, sessionID SessionID, commits []CommitInfo) error
	// CleanupOrphanProjects deletes projects and related daily_summary_by_project
	// rows that have no corresponding session in the sessions table. This can occur
	// when sessions are deleted from the DB (e.g., via prune) but their project
	// dimension rows are left behind.
	// Best-effort: callers should log and continue on error.
	CleanupOrphanProjects(ctx context.Context, scope ProjectScope) error
	Close() error
}

// StoreEntry pairs extracted metadata with its discovered session.
type StoreEntry struct {
	CommitCaptureComplete bool
	ArtifactHash          *string
	// PublicationCapture explicitly opts into a source-inspected snapshot.
	// Legacy callers leave it false and cannot accidentally establish readiness.
	PublicationCapture bool
	CWDProvenance      CWDProvenanceKind
	Metadata           *UnifiedMetadata
	Session            DiscoveredSession
	SourceFingerprint  []byte
	// SchedulingParentResolved marks that SchedulingParentID is the operational
	// edge derived after child admission, so a nil value means a dispatch root
	// rather than "not derived". The writer resolves the FK availability cache
	// from it for independently admitted harnesses.
	SchedulingParentResolved bool
	SchedulingParentID       *SessionID
	// EventSeq is the OpenCode event cursor this write ACQUIRED, or nil when
	// the materialization observed none.
	//
	// The distinction has to be representable: the cursor is a monotonic
	// per-session sequence, so a stored zero asserts "no events ever", which
	// is a claim, not an absence. A nil cursor preserves whatever is stored,
	// and a caller that simply never learned one cannot overwrite a cursor an
	// earlier harvest acquired.
	EventSeq *int64
}

// MetricsStore abstracts the analytics read/write path for session entries
// and metrics. Defined in ingest (not store) to maintain the DI direction:
// store implements this interface; metrics engine depends on it.
type MetricsStore interface {
	// IndexSessionEntries atomically replaces all entries for a session
	// (DELETE + INSERT within a transaction).
	IndexSessionEntries(ctx context.Context, sessionID SessionID, entries []schema.SessionEntry) error
	// SessionEntriesExist returns true if session_entries rows exist for the session.
	SessionEntriesExist(ctx context.Context, sessionID SessionID) (bool, error)
	// SaveMetrics persists a SessionMetrics row via INSERT OR REPLACE.
	SaveMetrics(ctx context.Context, metrics *SessionMetrics) error
	// GetMetrics returns the SessionMetrics for a session, or nil if none exists.
	GetMetrics(ctx context.Context, sessionID SessionID) (*SessionMetrics, error)
	// GetTitleContext returns the session harness and the most precise stored
	// project root: session worktree first, then project canonical cwd.
	GetTitleContext(ctx context.Context, sessionID SessionID) (schema.Harness, string, error)
	// MetricsExist returns true if session_metrics exists for the session
	// with compute_version >= the given version.
	MetricsExist(ctx context.Context, sessionID SessionID, computeVersion int) (bool, error)
	// ListEntries returns all session_entries for a session ordered by entry_index.
	ListEntries(ctx context.Context, sessionID SessionID) ([]schema.SessionEntry, error)
	// UpdateDailySummary recomputes daily_summary aggregations for the given days.
	// Decoupled from InsertSessions so the pipeline controls when aggregation runs.
	UpdateDailySummary(ctx context.Context, days []string) error
	// UpdateIndexState sets the index_version and indexed_at for a session
	// after successful indexing. indexed_at is in Unix milliseconds.
	UpdateIndexState(ctx context.Context, sessionID SessionID, version int, indexedAtMs int64) error
	// ListStaleIndexSessions compares each session's historical index_version
	// (the producing indexer revision) against its harness target. Harnesses absent
	// from targets are excluded; an empty map selects nothing. A narrowed scope
	// restricts the comparison to its ids and is refused when it is the zero value.
	ListStaleIndexSessions(ctx context.Context, targets map[Harness]HarvesterVersions, scope StoreScope) ([]SessionID, error)
	// LookupSessionLocation returns the host_slug and parent_id for a session.
	// Returns ("", "", nil) if the session is not found in the DB.
	// Used by reconstructFromMetadata to avoid scanning all host directories.
	LookupSessionLocation(ctx context.Context, sessionID SessionID) (hostSlug string, parentID string, err error)
	// LookupSourceInfo returns source_path, source_format, and model_harness for a session.
	// Returns ("", "", "", nil) if the session is not found.
	// Used by reconstructFromSourceInfo as a fallback when peasant-sync metadata is missing.
	LookupSourceInfo(ctx context.Context, sessionID SessionID) (sourcePath string, sourceFormat SourceFormat, provider string, err error)
}

// IndexCoverageReader is the optional store capability that answers which of
// the given sessions hold no session_entries rows.
//
// The pipeline uses it at finalize to split failed index attempts into truly
// empty sessions and sessions that kept their previous entries. A store that
// does not implement it leaves the run's coverage unavailable rather than
// guessed: the pipeline reports no empty count at all.
//
// The returned map carries every distinct requested session: true means the
// session holds no entries rows, false means it holds at least one. Sessions
// never requested are never present. Callers treat a missing key as retained
// (false): a session is only ever reported empty on the store's explicit word,
// never on an absence.
type IndexCoverageReader interface {
	SessionsWithoutEntries(ctx context.Context, sessionIDs []SessionID) (map[SessionID]bool, error)
}

// SessionEntryWrite is one session's replacement entry set for the INDEX stage.
// Result is the sole payload; IndexVersion must match its concrete format.
// IndexerVersion zero preserves the producing parser and its timestamp while
// still recording the representation actually written. A non-zero revision
// commits the producer and timestamp in the same atomic write.
type SessionEntryWrite struct {
	// CaptureRevision binds this index write to the captured publication metadata.
	CaptureRevision          int64
	Mode                     SessionEntryWriteMode
	RequireFullContent       bool
	ContentCapture           SessionContentCaptureWrite
	SessionID                SessionID
	Result                   indexformat.Result
	IndexVersion             int
	IndexerVersion           int
	IncompleteIndexerVersion int
	IndexedAtMs              int64
	// ExpectedState is the SQL snapshot captured before parsing. A nil value
	// selects an unproven legacy write, which cannot retain an input proof.
	ExpectedState *SessionIndexState
	// PublicationCapture, when non-nil, records the certified
	// publication-capture agreement for this session in the SAME transaction as
	// this write, from the supplied metadata snapshot and provenance kind, and
	// binds the write to the resulting revision. The caller certifies the
	// provenance kind; the store records what it is given and never derives
	// one. Nil leaves the stored agreement and CaptureRevision as they are.
	PublicationCapture *PublicationCaptureWrite
	// IndexedInputHash identifies the input actually consumed by this parser run.
	// Supplying it requires an artifact identity: either the expected state
	// records one, or this write establishes it from the pair it consumed.
	IndexedInputHash *string
	// ArtifactIdentity is the artifact hash of the pair this parser consumed.
	// A row written before the artifact-hash column existed has no identity to
	// check the pair against; the ordinary index write establishes it here, in
	// the same commit that records the entries and the input proof, so the
	// session settles instead of being re-selected forever. A stored identity
	// is never overwritten by this field: the mirror owns live pair changes.
	// When establishing a missing identity the caller must verify the consumed
	// transcript against the pair's non-empty metadata content checksum first;
	// captureIndexInput performs that validation for ordinary indexing, and a
	// checksum-less pair must not be established.
	ArtifactIdentity *string
}

// SessionIndexState is the complete stored state used to condition an index
// replacement. Nil fields mean SQL NULL, never an empty string or a target value.
// IndexerVersion maps to the historical sessions.index_version column.
type SessionIndexState struct {
	PublicationCaptureRevision int64
	SessionID                  SessionID
	// ActiveGenerationID is empty when no generation is active. The shared
	// index-state snapshot carries it so validation names the same authority.
	ActiveGenerationID string
	// ActiveGenerationRedacted reports that the active generation was read from
	// a saved copy that `peasant redact` had rewritten.
	ActiveGenerationRedacted bool
	Harness                  Harness
	ArtifactHash             *string
	IndexerVersion           int
	IndexVersion             *int
	IndexedAt                *int64
	IndexedInputHash         *string
	SessionEntriesHash       *string
	// PublicationBound reports that the stored index write is bound to the
	// current publication metadata capture. It is read in the same snapshot as
	// the fields above, and it is the revision half of publication readiness:
	// readiness ANDs a current metadata schema version on top of it, because
	// binding and schema currency are different facts. The store owns the one
	// predicate both sides use (store.publicationBindingSQL).
	PublicationBound bool
	// ContentStatus is the stored session_content_captures.status for this
	// session. A session with no capture row reads as ContentCaptureIncomplete:
	// absent content is never evidence of a complete capture.
	ContentStatus ContentCaptureStatus
	// ContentFailureCode is the stored session_content_captures.failure_code.
	// It separates a capture that has not been certified yet from one this
	// build's parser already refused, which is what lets the selector give a
	// refusal a steady state instead of re-parsing it every harvest.
	ContentFailureCode ContentCaptureFailureCode
	// LatestAttemptArtifactHash is the latest attempt's recorded pair
	// identity, or nil when no attempt exists. It is read-only evidence
	// for the settle comparison; the store never derives a full read from it.
	LatestAttemptArtifactHash *string
	// LatestAttemptIndexerVersion is the producer revision the latest
	// attempt was parsed with, or nil when no attempt exists.
	LatestAttemptIndexerVersion *int
	// LatestAttemptAdapterVersion is the adapter revision recorded on the
	// latest attempt's generation row, or nil when no attempt
	// exists or the row carries none.
	LatestAttemptAdapterVersion *int
	// IncompleteArtifactHash is the pair identity recorded when an
	// incomplete_new generation became the active authority, or nil when none
	// is settled.
	IncompleteArtifactHash *string
	// IncompleteIndexerVersion is the producer revision recorded when an
	// incomplete_new generation became the active authority, or nil when none
	// is settled.
	IncompleteIndexerVersion *int
	// ActiveGenerationCompleteness is the completeness of the active
	// generation row, or empty when no active generation exists.
	ActiveGenerationCompleteness indexformat.GenerationCompleteness
	// ActiveGenerationAdapterVersion is the adapter revision recorded on the
	// active generation row, or nil when no active generation exists or the
	// row carries none.
	ActiveGenerationAdapterVersion *int
}

// Completed reports whether this snapshot is a finished index, the only stored
// state that still has something to serve a reader. The rule is a positive
// producer revision AND a recorded completion time: a producer revision with no
// completion time has never served, and a completion time with no producer
// revision names no parser output. The format stamp is not a substitute for
// either half.
//
// The migration that added the index format version backfilled its column with
// this same predicate written out in SQL. That statement is frozen history: it
// is a literal inside the shipped migration, and no live query builds SQL from
// this method or from a shared constant, so this method is the only place the
// rule can change. The other reader of the rule, the metric-input refusal, calls
// this method instead of restating it. A migration-slot needle pins the frozen
// bytes, and the store's own V54 fixture exercises what that SQL decided.
func (s *SessionIndexState) Completed() bool {
	return s != nil && s.IndexerVersion > 0 && s.IndexedAt != nil
}

// errOnlyOriginal says that a saved copy was not read, because it is a redacted
// one and the database holds the text it was made from.
var errOnlyOriginal = errors.New("the saved copy is a redacted one; the text in the database is kept")

// holdsOriginalOf reports whether the database holds the recorded text of a
// saved copy that `peasant redact` rewrote. Earlier versions of that command,
// and the timer that ran it, overwrote the copy and left the database as it
// was. When the harness has deleted its own file too, the database is the only
// place with that text, so the copy must never be indexed over it.
//
// A session without a generation does not say what its text was read from.
// Then a cleared input proof does: the rewrite cleared it, and indexing the
// rewritten copy would have set it again.
func (s *SessionIndexState) holdsOriginalOf(saved *UnifiedMetadata) bool {
	if !saved.Redaction.Applied || !s.Completed() {
		return false
	}
	if s.ActiveGenerationID != "" {
		return !s.ActiveGenerationRedacted
	}
	return s.IndexedInputHash == nil
}

// RecordedText says how much of a session's text the database holds.
type RecordedText struct {
	// Cut reports a message that is stored without its end.
	Cut bool
	// EndMs is the time of the last thing that was read, in Unix milliseconds.
	EndMs int64
}

// RecordedTextReader reads RecordedText from the store.
type RecordedTextReader interface {
	ReadRecordedText(ctx context.Context, sessionID SessionID) (RecordedText, error)
}

// PublicationIndexBind is one bind-only index write: the stored index of
// SessionID was built from the bytes IndexedInputHash names, and it is settled
// against the refreshed pair, and bound to the metadata capture at
// CaptureRevision, without parsing or replacing entries.
type PublicationIndexBind struct {
	SessionID SessionID
	// ExpectedState is the SQL state captured with the index input. The store
	// refuses the bind when the row no longer reads the same.
	ExpectedState *SessionIndexState
	// IndexedInputHash is the digest of the transcript bytes the caller read.
	// The store binds only when the stored input proof equals it.
	IndexedInputHash string
	// CaptureRevision is the current publication metadata capture revision the
	// index is bound to. Zero binds nothing and only advances the index time.
	CaptureRevision int64
	// IndexedAtMs is the time of this settle. The store records it as the
	// session's index time, so a pair saved this run is not selected again as
	// saved after it was indexed.
	IndexedAtMs int64
}

// PublicationIndexBinder is the constant-size index write of the rule "bind
// without a re-parse", which Pipeline.capturedInputBindsWithoutReparse in
// index_selection.go states once. An implementation does not re-decide that
// rule: it is a compare-and-swap against the captured state. A store without
// it is served by the ordinary parse and write.
type PublicationIndexBinder interface {
	BindPublicationIndex(ctx context.Context, bind PublicationIndexBind) error
}

// StaleIndexWorkError means the captured SQL state changed before the index
// replacement. The caller must capture current input and plan a new parser run.
type StaleIndexWorkError struct {
	SessionID SessionID
}

var _ error = (*StaleIndexWorkError)(nil)

func (e *StaleIndexWorkError) Error() string {
	return fmt.Sprintf("store: captured index state for session %s changed before replacement; this parser result was refused and current entries and producer evidence were preserved; capture current input and retry indexing", e.SessionID)
}

// SessionReadSelection selects WHICH generation a store read answers for. The
// zero value is authority mode: the active generation, or the preserved
// legacy/certificate read when the session has none.
//
// LastGood asks for the last-good FULL authority explicitly, bypassing the
// latest-attempt block so export and publication can serve the active
// generation while a newer incomplete preview is kept beside it. The
// selector deliberately carries no generation identifier: the store resolves
// the generation internally, so no caller-supplied id can select a full read.
type SessionReadSelection struct {
	// LastGood selects the last-good full authority instead of refusing on a
	// latest attempt. The store still refuses when the active
	// authority is itself only a preview.
	LastGood bool
}

// SelectedSnapshotReader is the explicit-selection form of the store's
// authoritative snapshot read. The selector names only the last-good intent:
// the store resolves the generation internally, so no caller-supplied
// generation identifier can select a full read. It is the read contract the
// transcript and export selected builders consume.
type SelectedSnapshotReader interface {
	WithSessionSnapshotSelected(context.Context, schema.SessionID, SessionReadSelection, func(indexformat.ReadSnapshot) error) error
}

// SessionIndexStateReader captures SQL evidence only. The indexing caller must
// separately bind this snapshot to the captured files before claiming coherence.
type SessionIndexStateReader interface {
	ReadIndexState(context.Context, SessionID) (*SessionIndexState, error)
}

// SessionEntryWriteResult reports the outcome for one SessionEntryWrite.
type SessionEntryWriteResult struct {
	SessionID    SessionID
	EntriesCount int  // canonical projection rows committed by the format handler
	Written      bool // true when the write request completed, including an unchanged-row skip
	Skipped      bool // true when existing entry projections already matched and no entry rows were replaced
	// LatestAttemptPreview reports that the write retained the latest preview
	// attempt instead of replacing the active authority. The active generation
	// is unchanged, the latest-attempt pointer records the attempt, and the counts
	// stay zero.
	LatestAttemptPreview bool
	Stats                SessionEntryWriteStats
	Err                  error
}

// SessionEntryBatchStore is required to persist pipeline index results. Metrics
// consumers may omit it, but indexing then refuses before modifying entries.
// It commits replacements and producer stamps in one outer transaction while
// preserving per-session rollback with savepoints, including single-item batches.
type SessionEntryBatchStore interface {
	IndexSessionEntryBatch(ctx context.Context, writes []SessionEntryWrite) []SessionEntryWriteResult
}

// IndexFormatSupport describes the formats the actual writer can persist and
// read. A declaration in HarvesterVersionRegistry alone does not supply support.
type IndexFormatSupport interface {
	SupportsIndexFormat(version int) bool
}

// AnnotationRunState records the exact inputs used by the last completed
// classifier annotation pass for one session. If all stored values still match,
// the ANNOTATE stage can skip loading entries and running classifiers.
type AnnotationRunState struct {
	SessionID          SessionID
	SessionEntriesHash string
	MetricsOutputHash  string
	ComputeVersion     int
	ClassifierVersion  int
	AnnotatedAt        time.Time
}

// AnnotationRunInputs carries the bounded session state needed to decide
// whether a classifier annotation pass is current. MetricsOutputHash reflects
// actual metric values, not merely the stored producer version or proof column.
type AnnotationRunInputs struct {
	SessionID             SessionID
	SessionEntriesHash    string
	HasSessionEntriesHash bool
	ComputeVersion        int
	HasComputeVersion     bool
	MetricsOutputHash     string
	State                 *AnnotationRunState
}

// AnnotationRunStateStore is an optional metrics-store capability. Stores that
// implement it let ClassifierAnnotator skip unchanged sessions. Stores that do
// not implement it keep the older always-run behaviour.
type AnnotationRunStateStore interface {
	GetCurrentSessionEntriesHash(ctx context.Context, sessionID SessionID) (hash string, ok bool, err error)
	GetAnnotationRunState(ctx context.Context, sessionID SessionID) (*AnnotationRunState, error)
	SaveAnnotationRunState(ctx context.Context, state AnnotationRunState) error
}

// AnnotationRunInputStore is an optional metrics-store capability that resolves
// all state needed for the classifier annotation skip decision through one
// bounded read. Stores that do not implement it keep the older safe lookup path.
type AnnotationRunInputStore interface {
	AnnotationRunStateStore
	GetAnnotationRunInputs(ctx context.Context, sessionID SessionID) (*AnnotationRunInputs, error)
}

// TranscriptSourceKind is where a harness's ENTRIES come from.
//
// It is the one axis on which the indexers genuinely differ, and naming it once
// is what stops each caller from guessing. Callers used to guess by asking whether
// in-memory bytes happened to be available, which is a question about the CALLER's
// state rather than about the indexer, and it got OpenCode wrong: OpenCode writes
// a single JSON session file, so bytes were always available, so the bytes path
// was always chosen, and the indexer threw them away because its entries are not
// in them.
type TranscriptSourceKind int

const (
	// TranscriptSourceKindUnknown is the zero value, and the kind of any indexer
	// that has not declared one. Indexing REFUSES it.
	//
	// It fails closed for the same reason the redaction policy refuses a level it
	// has no disposition for: the compile-time interface guard forces the METHOD
	// to exist, and can force nothing about the VALUE it returns, so an indexer
	// that forgets - or mis-writes - its declaration arrives here. Treating that
	// as a file source is a guess, and the guess is wrong for exactly the harness
	// shape this type was introduced for: a directory-source harness that writes
	// one JSON session file has bytes available, so it would be handed them, and
	// would discard them and index nothing while the import reported success.
	TranscriptSourceKindUnknown TranscriptSourceKind = iota
	// TranscriptSourceFile means the entries are in the transcript bytes, so the
	// indexer can parse them in memory and never needs to touch the provider.
	TranscriptSourceFile
	// TranscriptSourceDirectory means the entries are spread over a tree under a
	// provider root, so there are no single-file bytes that contain them. The
	// caller must preserve DiscoveredSession.OriginalRoot; a root derived from the
	// source path points at the written copy, not the provider.
	TranscriptSourceDirectory
)

// AllTranscriptSourceKinds is every kind the dispatch has to answer for,
// including the zero value.
//
// The zero value is a member on purpose: its arm is a refusal, and a refusal
// nobody exercises is indistinguishable from a fall-through. The dispatch corpus
// walks this set, so a kind added here without an arm - or an arm quietly folded
// into another - is a test failure rather than a behaviour nobody checked.
//
// That corpus is its only consumer today, which is a considered stopping point
// rather than an oversight: this states a contract about the type rather than
// giving a test an entry point it otherwise lacks. The stronger form is an
// enumeration a production predicate DERIVES from, since it then cannot drift
// from the type without breaking the build. Prefer that if a predicate here can
// be expressed over the set.
var AllTranscriptSourceKinds = []TranscriptSourceKind{
	TranscriptSourceKindUnknown,
	TranscriptSourceFile,
	TranscriptSourceDirectory,
}

func (k TranscriptSourceKind) String() string {
	switch k {
	case TranscriptSourceFile:
		return "file"
	case TranscriptSourceDirectory:
		return "directory"
	}
	return "unknown"
}

// TranscriptIndexer parses a harness's transcript into SessionEntry slices.
// One implementation per harness.
type TranscriptIndexer interface {
	// SourceKind reports where this indexer's entries come from, so a caller
	// dispatches on the indexer's own contract rather than on what it happens to
	// have loaded.
	SourceKind() TranscriptSourceKind

	// IndexTranscript reads the transcript itself: the file at session.SourcePath
	// for a file source, or the tree under session.OriginalRoot for a directory
	// source.
	IndexTranscript(ctx context.Context, session DiscoveredSession) ([]schema.SessionEntry, error)

	// IndexTranscriptBytes parses a transcript already held in data, avoiding a
	// second read after the ingest write.
	//
	// Only a TranscriptSourceFile indexer is called this way. A directory source
	// has no bytes that contain its entries, so handing it any would mean handing
	// it something to discard - which is what used to happen, and which hid the
	// fact that its root had been lost.
	IndexTranscriptBytes(ctx context.Context, session DiscoveredSession, data []byte) ([]schema.SessionEntry, error)
}

// VersionedTranscriptIndexer supplies a concrete representation when a harness
// adopts a format other than V1. Existing slice-returning indexers remain V1;
// callers never relabel those slices as a different representation.
type VersionedTranscriptIndexer interface {
	TranscriptIndexer
	IndexTranscriptResult(context.Context, DiscoveredSession) (indexformat.Result, error)
	IndexTranscriptBytesResult(context.Context, DiscoveredSession, []byte) (indexformat.Result, error)
}

// SessionTranscriptSourceResolver lets an indexer select its typed source per
// discovered session when one harness has more than one physical
// representation. The generic pipeline owns dispatch; provider indexers own the
// representation decision.
type SessionTranscriptSourceResolver interface {
	TranscriptSourceKindFor(DiscoveredSession) TranscriptSourceKind
}

// MetricsComputer computes metrics for sessions. Returns the count of sessions
// that were actually (re)computed.
type MetricsComputer interface {
	ComputeMetrics(ctx context.Context, sessionIDs []SessionID) (int, error)
}

// MetricsRecomputer refreshes metrics after a successful index operation in
// this invocation. Last-good values remain stored until the new save succeeds.
type MetricsRecomputer interface {
	RecomputeMetrics(ctx context.Context, sessionIDs []SessionID) (int, error)
}

// SessionMetricsEnsurer proves current metrics for one session after either a
// successful conditional save or reuse of matching captured inputs and output.
type SessionMetricsEnsurer interface {
	EnsureSessionMetrics(context.Context, SessionID) (computed, current bool, err error)
}

// MetricSession is the bounded metadata needed to scope downstream maintenance.
type MetricSession struct {
	SessionID SessionID
	Harness   Harness
	StartMS   int64
}

type MetricSessionReader interface {
	ListMetricSessions(context.Context, SessionID, int, StoreScope) ([]MetricSession, error)
}

// InsightsComputer recomputes daily_summary aggregations for the given days.
type InsightsComputer interface {
	ComputeInsights(ctx context.Context, days []string) error
}

// SessionAnalyzer composes MetricsComputer and InsightsComputer.
// The metrics Engine implements both; Pipeline takes a single SessionAnalyzer field.
type SessionAnalyzer interface {
	MetricsComputer
	InsightsComputer
}

// TextRedactor applies privacy-preserving redaction to session metadata and transcripts.
// redact.DefaultRedactor implements this interface.
type TextRedactor interface {
	// RedactMetadata returns a deep copy of meta with sensitive fields redacted.
	// The original pointer is never mutated.
	RedactMetadata(meta *UnifiedMetadata) *UnifiedMetadata
	// RedactJSON recursively applies RedactText to all string values in a JSON-decoded
	// value tree (string, []any, map[string]any). Non-string scalar types (bool, float64,
	// json.Number, nil) pass through unchanged. Used by redactTranscript to redact
	// transcript files in-place after copy to tmpDir.
	RedactJSON(value any) any
	// Level returns the redaction level as a string (e.g. "minimal", "standard", "maximum").
	Level() string
	// RuleSetVersion returns the semantic version of the compiled rule set (e.g. "1.1.0").
	// Populated into RedactionInfo.RuleSetVersion on every redaction write.
	RuleSetVersion() string
}

// ModelInfo represents a model entry from the models reference table.
type ModelInfo struct {
	ModelID               string
	ProviderKey           string
	DisplayName           string
	Family                *string
	ContextWindow         *int
	MaxOutput             *int
	Reasoning             bool
	ToolCall              bool
	CostInputPerMTok      *float64
	CostOutputPerMTok     *float64
	CostReasoningPerMTok  *float64
	CostCacheReadPerMTok  *float64
	CostCacheWritePerMTok *float64
	ReleaseDate           *string
	LastSynced            string
}

// ModelsSyncer abstracts the model registry for enrichment queries.
// Implemented by *store.Store. Used by MetricFuncs that need model data
// (e.g., computeContextUtilization, computeCost) via the closure pattern.
type ModelsSyncer interface {
	// SyncModels upserts model entries into the models table.
	SyncModels(ctx context.Context, models []ModelInfo) error
	// GetModel returns a single model by ID and provider key, or nil if not found.
	GetModel(ctx context.Context, modelID, providerKey string) (*ModelInfo, error)
	// GetContextWindow returns the context window for any matching model.
	// Second return is false if model not found (not an error).
	GetContextWindow(ctx context.Context, modelID string) (int, bool, error)
}

// IngestLogger records pipeline audit log entries.
// It is a separate interface rather than a MetricsStore method so audit
// logging stays single-responsibility and independently injectable; both
// are satisfied by *store.Store in production.
type IngestLogger interface {
	LogIngestRun(ctx context.Context, entry IngestLogEntry) error
}

// IndexLogger records per-session indexing audit log entries.
// Separate from IngestLogger because index_log entries are written during the
// INDEX stage (before ingest_log row exists). Both are satisfied by *store.Store.
type IndexLogger interface {
	LogIndexEntry(ctx context.Context, entry IndexLogEntry) error
}

// SessionClassifier annotates sessions using registered classifiers.
// Implemented by metrics.ClassifierAnnotator; injected into Pipeline via WithClassifier.
// Annotate is best-effort: per-session errors are logged and skipped, never fatal.
type SessionClassifier interface {
	// Annotate runs all classifiers for the given session and persists non-nil results.
	Annotate(ctx context.Context, sessionID SessionID) error
}

// ProfiledSessionClassifier is an optional extension for classifiers that can
// report aggregate annotation detail to the index profiler.
type ProfiledSessionClassifier interface {
	SessionClassifier
	// AnnotateWithProfile runs Annotate and records implementation-specific timing
	// and counters into profiler. A nil profiler must behave like Annotate.
	// Detail that costs work per annotation result is recorded only when
	// profiler.AnnotationResultDetail is set; the always-on profile must not
	// pay per entry.
	AnnotateWithProfile(ctx context.Context, sessionID SessionID, profiler *IndexProfiler) error
}

// BufferedSessionClassifier is an optional ANNOTATE-stage fast path. It lets the
// pipeline prepare annotation writes for many sessions in parallel, then flush
// those prepared writes through larger serial store batches. Both methods
// follow AnnotateWithProfile's profiler rule.
type BufferedSessionClassifier interface {
	SessionClassifier
	PrepareAnnotations(ctx context.Context, sessionID SessionID, profiler *IndexProfiler) (SessionAnnotationBatch, error)
	FlushAnnotationBatches(ctx context.Context, batches []SessionAnnotationBatch, profiler *IndexProfiler) []SessionAnnotationBatchResult
}

// SessionAnnotationParams holds the inputs for creating a session-level annotation.
// Uses ingest-package types to keep the DI boundary clean: store implements
// AnnotationStore without creating an import cycle.
type SessionAnnotationParams struct {
	SessionID        string
	AnnotatorID      string // V16: UUID FK to annotators.id
	AnnotationTypeID string // V16: UUID FK to annotation_types.id
	Value            string
	Confidence       *float64
	Reason           *string
	Provenance       *schema.Provenance
}

// EntryAnnotationParams holds the inputs for creating an entry-level annotation.
// Uses ingest-package types to keep the DI boundary clean: store implements
// AnnotationStore without creating an import cycle.
type EntryAnnotationParams struct {
	SessionID        string
	EntryIndex       int
	EndIndex         int    // half-open [start, end); 0 = single-entry (EntryIndex + 1)
	AnnotatorID      string // V16: UUID FK to annotators.id
	AnnotationTypeID string // V16: UUID FK to annotation_types.id
	Value            string
	Confidence       *float64
	Reason           *string
	Provenance       *schema.Provenance
}

// CreateAnnotationParams holds the inputs for creating an annotation.
// Exactly one of SessionID or EntryTarget must be set.
// Uses ingest-package types to keep the DI boundary clean: store implements
// AnnotationStore without creating an import cycle.
type CreateAnnotationParams struct {
	// Exactly one target arm must be set.
	SessionID   *string      // ARM 1: session-level annotation
	EntryTarget *EntryTarget // ARM 2: entry-level annotation

	AnnotatorID      string // UUID FK to annotators.id
	AnnotationTypeID string // UUID FK to annotation_types.id
	Value            string

	Confidence *float64
	Reason     *string
	Provenance *schema.Provenance
}

// EntryTarget is the compound target for entry-level annotations.
// Defined here (ingest) for use in CreateAnnotationParams.
type EntryTarget struct {
	SessionID  string
	EntryIndex int
	EndIndex   int // half-open [start, end); 0 means single-entry (entry_index + 1)
}

// AnnotationDedupResult indicates the outcome of a deduplication check when
// persisting an annotation. Used by persistResult to decide whether to skip,
// supersede, or create a new annotation.
type AnnotationDedupResult int

const (
	// DedupCreate indicates no existing annotation was found; a new one should be created.
	DedupCreate AnnotationDedupResult = iota
	// DedupSkip indicates an existing annotation with the same content hash was found;
	// no new annotation is needed.
	DedupSkip
	// DedupSupersede indicates an existing annotation with a different content hash was
	// found; the old annotation should be superseded by the new one.
	DedupSupersede
)

// String returns the string representation of the dedup result.
func (d AnnotationDedupResult) String() string {
	switch d {
	case DedupCreate:
		return "create"
	case DedupSkip:
		return "skip"
	case DedupSupersede:
		return "supersede"
	default:
		return "unknown"
	}
}

// FindAnnotationParams holds the query parameters for looking up an existing
// annotation by its logical identity (type + target + annotator). Used by
// FindExistingAnnotation to support content-hash-based deduplication.
type FindAnnotationParams struct {
	// AnnotationTypeID is the UUID FK to annotation_types.id.
	AnnotationTypeID string
	// AnnotatorID is the UUID FK to annotators.id.
	AnnotatorID string
	// SessionID is set for session-level annotations.
	SessionID *string
	// EntryIndex is set for entry-level annotations (along with SessionID).
	EntryIndex *int
}

// ExistingAnnotation holds the ID and content hash of an annotation found by
// FindExistingAnnotation. Used to decide whether to skip or supersede.
type ExistingAnnotation struct {
	// ID is the UUID primary key of the existing annotation.
	ID string
	// ContentHash is the SHA3-256 hash stored on the existing annotation.
	// Empty string if no content_hash has been computed yet.
	ContentHash string
}

// ClassifierAnnotationWrite is one classifier result prepared for persistence.
// Create holds the annotation body and target. Find holds the logical identity
// used for de-duplication. ContentHash must be computed from the same fields in
// Create, before the write reaches the store.
type ClassifierAnnotationWrite struct {
	Create      CreateAnnotationParams
	Find        FindAnnotationParams
	ContentHash string
}

// SessionAnnotationWrite adds profile grouping metadata to one prepared
// classifier annotation write. The store persists Write; the classifier uses the
// remaining fields to attribute results in profile output.
type SessionAnnotationWrite struct {
	Write          ClassifierAnnotationWrite
	TypeID         string
	Value          string
	TargetKind     AnnotationProfileTargetKind
	ClassifierTime time.Duration
}

// SessionAnnotationBatch is the prepared annotation work for one session.
// Skipped means state proved the session current and no store flush is needed.
// PreparationFailed means at least one result's write could not be prepared;
// the remaining writes still flush best-effort, but the session's ANNOTATE
// outcome is a preparation failure.
type SessionAnnotationBatch struct {
	SessionID         SessionID
	Writes            []SessionAnnotationWrite
	RunState          *AnnotationRunState
	Input             *MetricInput
	Owners            []ClassifierAnnotationOwner
	Skipped           bool
	PreparationFailed bool
}

// ClassifierAnnotationOwner declares output responsibility even for empty results.
type ClassifierAnnotationOwner struct {
	AnnotatorID      string
	AnnotationTypeID string
}

// SessionAnnotationBatchResult reports the best-effort outcome for one prepared
// session batch. Per-write failures are reported in Results; Err is for
// batch-level failures such as setup, commit, or run-state persistence.
type SessionAnnotationBatchResult struct {
	SessionID SessionID
	Results   []ClassifierAnnotationWriteResult
	Err       error
}

// ClassifierAnnotationWriteResult reports the best-effort outcome for one
// ClassifierAnnotationWrite. Err is scoped to this one write unless every result
// reports the same setup or commit failure.
type ClassifierAnnotationWriteResult struct {
	Dedup                AnnotationDedupResult
	AnnotationID         string
	ExistingAnnotationID string
	Profile              ClassifierAnnotationWriteProfile
	Err                  error
}

// ClassifierAnnotationWriteProfile reports the timed SQL work for one classifier
// annotation write when index profiling is enabled.
type ClassifierAnnotationWriteProfile struct {
	SavepointCount    int
	SavepointTime     time.Duration
	DedupLookupCount  int
	DedupLookupTime   time.Duration
	InsertParentCount int
	InsertParentTime  time.Duration
	InsertTargetCount int
	InsertTargetTime  time.Duration
	UpdateHashCount   int
	UpdateHashTime    time.Duration
	SupersedeCount    int
	SupersedeTime     time.Duration
}

func (p ClassifierAnnotationWriteProfile) PersistenceTime() time.Duration {
	return p.SavepointTime +
		p.DedupLookupTime +
		p.InsertParentTime +
		p.InsertTargetTime +
		p.UpdateHashTime +
		p.SupersedeTime
}

func (p *ClassifierAnnotationWriteProfile) Add(other ClassifierAnnotationWriteProfile) {
	p.SavepointCount += other.SavepointCount
	p.SavepointTime += other.SavepointTime
	p.DedupLookupCount += other.DedupLookupCount
	p.DedupLookupTime += other.DedupLookupTime
	p.InsertParentCount += other.InsertParentCount
	p.InsertParentTime += other.InsertParentTime
	p.InsertTargetCount += other.InsertTargetCount
	p.InsertTargetTime += other.InsertTargetTime
	p.UpdateHashCount += other.UpdateHashCount
	p.UpdateHashTime += other.UpdateHashTime
	p.SupersedeCount += other.SupersedeCount
	p.SupersedeTime += other.SupersedeTime
}

// ClassifierAnnotationBatchStore is an optional annotation-store capability.
// Implementations can persist all classifier annotations for one session in one
// outer transaction while using per-result savepoints to keep bad results from
// rolling back good results.
type ClassifierAnnotationBatchStore interface {
	ApplyClassifierAnnotations(ctx context.Context, writes []ClassifierAnnotationWrite) []ClassifierAnnotationWriteResult
}

// ProfiledClassifierAnnotationBatchStore adds opt-in timing detail for the
// classifier batch writer. Normal callers keep using ClassifierAnnotationBatchStore.
type ProfiledClassifierAnnotationBatchStore interface {
	ApplyClassifierAnnotationsWithProfile(ctx context.Context, writes []ClassifierAnnotationWrite, stats *AnnotationProfileStats) []ClassifierAnnotationWriteResult
}

// ClassifierAnnotationSessionBatchStore persists prepared classifier annotation
// writes for multiple sessions in one serial store call.
type ClassifierAnnotationSessionBatchStore interface {
	ApplyClassifierAnnotationBatches(ctx context.Context, batches []SessionAnnotationBatch) []SessionAnnotationBatchResult
}

// ProfiledClassifierAnnotationSessionBatchStore adds opt-in timing detail for
// the multi-session classifier annotation writer.
type ProfiledClassifierAnnotationSessionBatchStore interface {
	ApplyClassifierAnnotationBatchesWithProfile(ctx context.Context, batches []SessionAnnotationBatch, stats *AnnotationProfileStats) []SessionAnnotationBatchResult
}

// AnnotationStore abstracts annotation write operations for the pipeline ANNOTATE stage.
// Defined in ingest (not store) to maintain the DI direction:
// store implements this interface; the pipeline depends on it.
// *store.Store satisfies this interface via CreateSessionAnnotation, CreateEntryAnnotation,
// and GetAnnotatorIDByName.
type AnnotationStore interface {
	// CreateSessionAnnotation persists a session-level annotation and returns its UUID.
	// annotatorID and annotationTypeID must reference existing rows.
	CreateSessionAnnotation(ctx context.Context, p SessionAnnotationParams) (string, error)
	// CreateEntryAnnotation persists an entry-level annotation and returns its UUID.
	// The target entry span is [EntryIndex, EndIndex); EndIndex=0 defaults to EntryIndex+1.
	CreateEntryAnnotation(ctx context.Context, p EntryAnnotationParams) (string, error)
	// GetAnnotatorIDByName returns the UUID for the annotator with the given name.
	// Returns "", nil if no annotator with that name exists.
	GetAnnotatorIDByName(ctx context.Context, name string) (string, error)
	// GetAnnotationTypeID returns the UUID for the annotation type with the given type_id string.
	// Returns "", nil if no annotation type with that type_id exists.
	GetAnnotationTypeID(ctx context.Context, typeID string) (string, error)
	// FindExistingAnnotation looks up the most recent non-superseded annotation
	// matching the given (annotation_type_id, annotator_id, target) triple.
	// Returns nil, nil if no matching annotation exists.
	FindExistingAnnotation(ctx context.Context, p FindAnnotationParams) (*ExistingAnnotation, error)
	// SupersedeAnnotation marks the annotation with oldID as superseded by newID.
	// Sets superseded_by = newID and updated_at = now on the old annotation.
	SupersedeAnnotation(ctx context.Context, oldID, newID string) error
	// UpdateContentHash sets the content_hash column on the given annotation.
	// Called after creating a new annotation to persist its computed content hash.
	UpdateContentHash(ctx context.Context, annotationID, contentHash string) error
	// CreateAnnotationAndSupersede creates a new annotation, supersedes oldID, and
	// sets the content_hash — all within a single SQLite transaction. oldID is the
	// UUID of the annotation to supersede; contentHash is the hash to set on the new
	// annotation. Returns the new annotation's UUID.
	CreateAnnotationAndSupersede(ctx context.Context, params CreateAnnotationParams, oldID string, contentHash string) (string, error)
}

// RecordedProject is one project ingestion has stamped sessions with: the
// canonical identity and the working directory that produced it.
//
// It exists because those two are not interchangeable. An identity derived from
// an origin remote is shared by every clone; an identity derived from a path
// belongs to exactly the directory a session was recorded in, which is not
// necessarily a repository root. Deciding whether a recorded project belongs to
// a given repository needs both values.
type RecordedProject struct {
	// Hash is the canonical project identity carried by the sessions.
	Hash string
	// CanonicalCwd is the shortest working directory observed for Hash, or ""
	// when none was recorded.
	CanonicalCwd string
}

// HeldSession is a session that cannot be pushed yet because its metrics have
// not been computed.
//
// It carries the project identity, not just the ID, because the notice built
// from it is per-repository: a hook firing in one repository must not print
// another repository's session identifiers on every commit.
type HeldSession struct {
	// SessionID is the held session's identifier.
	SessionID string
	// ProjectHash is the canonical project identity the session carries.
	ProjectHash string
}

// PushSessionRow carries all fields needed by the push pipeline.
// Returned by push candidate query methods. Includes push-specific fields
// (IngestedMs, PushedAt, SourceFilePath, SourceFormat) that are not
// on the display-oriented SessionRow in the store package.
type PushSessionRow struct {
	SessionID      string
	ParentID       string // empty if the session has no parent; subagents resolve their on-disk path under {parentID}/subagents/
	ModelHarness   string
	ModelID        string
	HostSlug       string
	ProjectHash    string
	ProjectName    string
	ProjectPath    string // raw session worktree, falling back to the project's canonical cwd
	StartMs        int64
	EndMs          int64
	IngestedMs     int64
	PushedAt       *int64 // nil = never pushed
	SourceFilePath string
	SourceFormat   string
	GitBranch      *string
	GitRemote      string // git remote URL from host_slugs (empty if unknown); used for branch-aware selection
	ToolVersion    *string
	// TurnCount is the number of folded turns; it feeds the wire turnCount.
	TurnCount int
	// ConversationTurnCount is the conversation turn count a reader is shown.
	ConversationTurnCount int
	ToolCalls             int
	InputTokens           int
	OutputTokens          int
	TokensTotal           int
	DurationMs            int64
	// SessionOrigin is who drove the session, read from the
	// sessions.session_origin column. It reaches the push wire through the transcript
	// document, so a Village consumer reads the producer's decision instead of
	// re-deriving one from turn shapes.
	SessionOrigin string
	// OwnerClaimID is the sessions.owner_claim_id claim pointer, or nil when
	// unclaimed. Together with the local owner and the named claim entry it
	// decides the projected artifact identity on local read surfaces.
	OwnerClaimID *string
	// AdapterVersion is the sessions.adapter_version producer stamp, or nil
	// when unknown.
	AdapterVersion *int
}

// IsSelectedByBranch reports the branch-aware selection result for this row
// using the legacy positional matcher. Clone-aware command paths must resolve
// ProjectPath across the complete row cohort and call MatchBranchCandidate
// instead. A nil GitBranch is treated as an unknown branch ("").
func (r PushSessionRow) IsSelectedByBranch(sel SelectionMatcher) BranchMatch {
	branch := ""
	if r.GitBranch != nil {
		branch = *r.GitBranch
	}
	return sel.MatchBranch(Harness(r.ModelHarness), r.GitRemote, r.ProjectName, branch, SessionID(r.SessionID))
}

// PushLogEntry is a single row in the push_log table.
// One row is written per peasant push run (at end of push pipeline).
type PushLogEntry struct {
	StartedAt       int64
	FinishedAt      *int64
	VillageURL      string
	SessionsPushed  int
	SessionsUpdated int
	SessionsSkipped int
	SessionsFailed  int
	ErrorMessage    *string
	UserID          string
	Username        string
}

// PublishResult holds the server-assigned transcript identifier
// returned after a successful upload.
type PublishResult struct {
	TranscriptID string
}

// AnnotationQueryStore abstracts the annotation query operations needed by the annotation push pipeline.
// Defined in ingest (not store) to maintain the DI direction:
// store implements this interface; the annotation push function depends on it.
type AnnotationQueryStore interface {
	// ReadAnnotationPushSnapshot selects active records and validates their
	// entry-coordinate formats in one database snapshot. Historical diagnostics
	// and hash-only retractions do not need the current index to be readable.
	ReadAnnotationPushSnapshot(context.Context, AnnotationReadSelection, bool) (AnnotationPushSnapshot, error)
	// ListSystemAnnotations returns all non-superseded annotations whose type has
	// system origin (OriginSystem). Used by the push pipeline to collect annotations
	// that the village can accept; push rejects unknown or user-defined type_ids.
	ListSystemAnnotations(ctx context.Context) ([]AnnotationPushRow, error)

	// ListSupersededAnnotations returns system-origin retraction candidates.
	// Rows come from two independent sources: annotations superseded by another
	// annotation, and active classifier annotations whose repaired entry target
	// became superseded. Target-loss rows rely on the persisted content hash so
	// the client can retract the exact annotation Village already stored.
	ListSupersededAnnotations(ctx context.Context) ([]AnnotationPushRow, error)

	// ListUnresolvedAnnotationTargetAnchors returns active entry annotations whose
	// durable target repair state is unresolved. An empty sessionID means all
	// sessions. Push uses this trust-boundary check before building wire payloads.
	ListUnresolvedAnnotationTargetAnchors(ctx context.Context, sessionID string) ([]AnnotationTargetAnchorRow, error)
}

// AnnotationReadSelection keeps the existing publication selection policy with
// its caller. These predicates inspect only the supplied metadata, perform no
// I/O, and must not attempt a second Store read while the snapshot is held.
type AnnotationReadSelection interface {
	IncludesAnnotation(AnnotationPushRow) bool
	IncludesLost(AnnotationPushRow) bool
	IncludesRetraction(AnnotationPushRow) bool
}

// AnnotationPushSnapshot is local read state, not a public wire payload.
type AnnotationPushSnapshot struct {
	Annotations []AnnotationPushRow
	// Lost are the annotations of people whose message is no longer in the
	// transcript. Each has the last entries it was on.
	Lost        []AnnotationPushRow
	Retractions []AnnotationPushRow
}

type AnnotationTargetAnchorRow struct {
	AnnotationID  string
	SessionID     string
	AnnotatorName string
	AnnotatorKind string
	TypeID        string
	ContentHash   *string
}

// AnnotationPushRow is the push-specific view of an annotation.
// Carries the subset of fields needed to construct an AnnotationPushItem.
type AnnotationPushRow struct {
	ID                   string
	TargetKind           schema.TargetKind
	TargetAssociationID  *schema.AssociationID
	AssociationSessionID *SessionID // local selection context; never serialized on the wire
	SessionID            *string
	EntryIndex           *int
	EntryEndIndex        *int
	AnnotationID         *string
	ProjectHash          *string
	TypeID               string
	PermissibleValues    []string // closed set of the type; nil when the type takes any text; never on the wire
	Value                string
	IsPrimary            bool
	Confidence           *float64
	Reason               *string
	AnnotatorName        string
	AnnotatorKind        schema.AnnotatorKind // decides publication; never on the wire
	Provenance           *schema.Provenance
	// ContentHash is the schema.ComputeAnnotationHash of the annotation as it was
	// made, on the entry it was made on. Nil when it was not stored.
	ContentHash *string
	// AnnotationTypeID and AnnotatorID are local ids that ContentHash covers;
	// never on the wire.
	AnnotationTypeID string
	AnnotatorID      string
}

// StaleAdapterSessionLister is the database-driven inventory of sessions whose
// stored adapter revision is behind this build, or whose stored schema this
// build re-extracts from native input. It replaces the stored-tree walk the
// ordinary harvest used to run to find adapter-refresh work. The production
// store implements it; a store that does not is treated as having no such work.
type StaleAdapterSessionLister interface {
	ListStaleAdapterSessions(ctx context.Context, targets map[Harness]HarvesterVersions, nativeRefreshVersions []int, scope StoreScope) ([]SessionID, error)
}

// RepairSessionLister is the database-driven inventory of sessions a crash
// between the two write commits can leave: a saved pair whose index input
// proof was cleared, or a current publication capture the index is not bound
// to. Both settle in one ordinary harvest. The production store implements it.
type RepairSessionLister interface {
	ListSessionsNeedingRepair(ctx context.Context, targets map[Harness]HarvesterVersions, scope StoreScope) ([]SessionID, error)
}
