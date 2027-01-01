package ingest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// DiffStatus categorizes a discovered session for incremental ingestion.
type DiffStatus int

const (
	DiffNew       DiffStatus = iota // No existing metadata
	DiffUpdated                     // Source newer or schema version changed
	DiffUnchanged                   // Already ingested, no changes
	DiffActive                      // Source file modified < staleness threshold ago
)

const (
	// downstreamIndexBatchLimit bounds the compute/annotate grouping in the
	// streamed downstream loop. It is not a write budget: the design's knob
	// table governs the staging and activation batches through WriteConfig,
	// and this grouping keeps its long-standing value unchanged.
	downstreamIndexBatchLimit   = 64
	annotationFlushSessionLimit = 256
	annotationFlushWriteLimit   = 4096
)

// String returns a human-readable name for the DiffStatus.
func (s DiffStatus) String() string {
	switch s {
	case DiffNew:
		return "new"
	case DiffUpdated:
		return "updated"
	case DiffUnchanged:
		return "unchanged"
	case DiffActive:
		return "active"
	default:
		return "unknown"
	}
}

// DiffResult pairs each discovered session with its diff status.
type DiffResult struct {
	Sessions []DiffEntry
}

// DiffEntry associates a DiscoveredSession with its computed DiffStatus.
type DiffEntry struct {
	Session      DiscoveredSession
	Status       DiffStatus
	Decision     RefreshDecision
	retainedOnly bool // No current native discovery context accompanies this stored session.
	// pairRepair marks a session whose saved pair is missing or damaged. It is
	// re-ingested from its native source regardless of the database-first
	// freshness verdict: there is no usable stored input to prefer.
	pairRepair bool
	// repairMetadataPath is the owned metadata locator the repair already
	// resolved. The native write path stops there instead of falling back to a
	// whole-tree lookup for a sidecar the database already knows is missing.
	repairMetadataPath string
	// savedPairAhead marks a pairRepair entry whose saved pair is whole and only
	// ahead of its row (savedPairIsAhead). It is finished from that pair.
	savedPairAhead bool
}

// PipelineResult summarizes a pipeline run.
type PipelineResult struct {
	Summary  PipelineSummary
	Sessions []SessionResult
	Duration time.Duration
	IndexLog []IndexLogEntry // per-session indexing outcomes (populated during INDEX stage)
	// IndexCoverage splits the failed index attempts into sessions with no
	// stored entries and sessions that kept their previous entries. Nil
	// means unavailable, never zero: the store could not answer, or a
	// membership chunk failed. Computed at finalize from FailedIndexSessions
	// plus the entries-membership capability.
	IndexCoverage *IndexCoverage `json:"indexCoverage,omitempty"`
	// Census counts the sessions this run refreshed, by reason. It is built
	// from the same refresh rows the audit stores. On a dry run it forecasts
	// FILTER decisions; indexed bytes are unknown until indexing takes place.
	Census *RefreshCensus `json:"census,omitempty"`
	// CensusStored is true only when this invocation wrote both the outcome
	// rows and every index-log entry used to calculate the census. A failed
	// audit can leave a partial set of rows, so a terminal must not present the
	// in-memory census as the stored one in that case.
	CensusStored bool `json:"-"`
	// CensusForecastNeedsReindexRouting means a reindex dry run stopped
	// before the routing and index decisions that assign refresh reasons.
	CensusForecastNeedsReindexRouting bool `json:"-"`
	// WriteLane is the store-write lane's wait and busy totals for the run.
	// Nil when the run had no profiler.
	WriteLane *WriteLaneStats `json:"write_lane,omitempty"`
	// DiscoveryDiagnostics names source locations an adapter could not fully
	// enumerate. Discovery stayed non-fatal per location, so the run continued;
	// these records make each skipped location visible to the caller.
	DiscoveryDiagnostics []DiscoveryDiagnostic
	// ScopeReport records what a session-scoped run located. It is nil for a
	// full run, and tagged out of the command JSON so `harvest --format json`
	// keeps exactly today's fields.
	ScopeReport *ScopeReport `json:"-"`
	// Diagnostics carries local nonfatal maintenance warnings to post-render
	// reporting. It is not a new HTTP/WS or command JSON contract field.
	Diagnostics []DiagnosticEntry `json:"-"`
	// Unindexed is what the run could not index and the store holds without a
	// finished index.
	Unindexed Unindexed `json:"-"`
	// CutShort is true when the run's context ended before its last step that
	// handles sessions. The run still ends without an error, but sessions were
	// left out and its counts are not the counts of an import. A stop that
	// lands later, while the run cleans up, cut nothing short. A dry run handles
	// no session and never sets it.
	CutShort bool `json:"-"`
}

// PipelineSummary holds aggregate counts for a pipeline run.
type PipelineSummary struct {
	RetainedUnknownKinds []RetainedUnknownKindCount `json:"retained_unknown_kinds,omitempty"`
	New                  int
	Updated              int
	Unchanged            int
	// ExcludedBySelection counts sessions the saved selection left out. They
	// are not "unchanged": nothing has stored them.
	ExcludedBySelection int
	Active              int
	Errors              int
	Indexed             int                           // sessions successfully indexed into session_entries
	Computed            int                           // sessions whose metrics were (re)computed
	StoreError          error                         // non-nil if DB insert failed; pipeline continued normally
	HarvesterVersions   map[Harness]HarvesterVersions // current targets, not successful per-session producer stamps
	MetadataVersion     int                           // CurrentSchemaVersion used this run
	// ReminedEvidenceRecords is how many cached discovery evidence records this
	// run had to mine again. It is greater than zero on the first run after an
	// upgrade that added a field the cached records do not carry, and zero on
	// every warm run afterwards.
	ReminedEvidenceRecords int
	// OriginResolve is what the stored-origin resolve pass did before this run
	// wrote anything of its own.
	OriginResolve ResolveReport
	// OriginResolveError is non-nil when that pass could not finish. The run
	// continues: an unjudged row keeps the visible fail-safe value and is listed
	// again next time, so a failure here delays a verdict rather than losing one.
	OriginResolveError error
	// ContentCaptureRemaining is how many in-scope sessions still lack their
	// full stored text after this run stopped the content pass on its budget.
	// Zero when the pass finished. The next harvest continues without a cursor.
	ContentCaptureRemaining int `json:"content_remaining,omitempty"`
	// RebuiltFromFiles is how many sessions `harvest index --all` recorded in
	// the database from their saved files this run (rows that were absent).
	RebuiltFromFiles int `json:"rebuilt_from_files,omitempty"`
	// RebuildSkipped names the sessions whose saved copy was damaged or stale
	// and was skipped by the rebuild: a torn pair, or a valid pair whose bytes
	// no longer match the recorded row. Their database rows are left untouched.
	RebuildSkipped []SessionID `json:"rebuild_skipped,omitempty"`
	// RefusedRecordKinds aggregates this run's strict-parser refusals by
	// harness and kind: one row per refused kind with the sessions it
	// refused. Empty when every session certified.
	RefusedRecordKinds []RecordKindRefusalCount `json:"refused_record_kinds,omitempty"`
}

// SessionResult records the outcome of processing a single session.
type SessionResult struct {
	SessionID  SessionID
	Harness    Harness
	ParentUUID *SessionID // non-nil for subagent sessions
	Status     DiffStatus // Classified status from diff phase; does NOT change on processing error.
	// Decision names why this session was refreshed and which lane carried it.
	// None and source_compare write no refresh outcome row.
	Decision   RefreshDecision
	OutputPath string // Final output directory (empty for dry-run, skipped, or error).
	Error      error  // non-nil if processing failed; check Failure before trusting Status.
	// ExcludedBySelection marks a session the saved selection left out. Its
	// Status stays DiffUnchanged for callers that only skip it.
	ExcludedBySelection bool
	// FirstStored is true only when the session had no sessions row and no
	// saved pair under peasant-sync/ before this run. Automatic claiming reads
	// this flag, never the diff status: a session first seen while active is
	// claimed, and a forced or rebuilt re-process is not.
	FirstStored bool
	// NotStored is why the store did not take what the run read from this
	// session: its row or its transcript is missing from the store, though the
	// saved copy was written. Such a session was not imported. The next harvest
	// stores it.
	NotStored error
	// Indexed is true when the run stored this session's transcript entries. An
	// unchanged session is indexed when an earlier run stored only its row.
	Indexed bool
}

// Failure is why the session was not imported, or nil when it was.
func (r SessionResult) Failure() error {
	if r.Error != nil {
		return r.Error
	}
	return r.NotStored
}

// PipelineConfig holds runtime configuration for the pipeline.
type PipelineConfig struct {
	Sources            map[Harness]SourceConfig
	OutputDir          ResolvedPath
	Force              bool // re-ingest everything
	IncludeActive      bool // include sessions still being written
	StalenessThreshold time.Duration
	DryRun             bool
	Reindex            bool // scan peasant-sync output and re-process sessions with stale or missing index data
	// RebuildAll is set by `harvest index --all`: the whole-tree rebuild. It
	// records saved pairs the database does not yet identify, and it is the one
	// by-design full hash pass over the tree, so it also reads each already
	// recorded pair to report a saved copy whose bytes no longer match its row.
	// A plain `harvest index` (RebuildAll false) records absent rows only and
	// never reads an already recorded pair.
	RebuildAll bool
	// Harness restricts stored-session maintenance independently from discovery
	// source paths. Nil allows all registered harnesses.
	Harness *Harness
	// Parallelism controls the number of concurrent session workers.
	// 0 means "use runtime.NumCPU()". Set to 1 for sequential (legacy) behavior.
	Parallelism int
	// Write carries the write.* budgets the pipeline enforces: batch bounds,
	// per-worker buffers, staged-memory caps, and the flush interval. The zero
	// value means every shipped default; the harvest command fills it from
	// the user configuration. Resolved through writeConfig at the use sites.
	Write WriteConfig
	// IndexProfiler receives the run's timing observations. Every import
	// entry point passes one; the pipeline stores its stage totals with the
	// audit row. Nil records nothing and stores no stage row.
	IndexProfiler *IndexProfiler
	// DisableRefreshSkips runs an adapter refresh of a managed generation
	// without its skips: no unchanged proof and no unchanged settle. The
	// refresh still takes the stored-metadata lane its decision names, and the
	// index stage parses the stored transcript as it did before those skips
	// existed. Every store capability stays wired; only the pipeline declines
	// to use the skips.
	//
	// Baseline only: it lets a measurement time the skips against the work
	// they avoid on the same prepared base, and no command sets it. It is read
	// at one decision point, managedGenerationRefreshLane, which gates both
	// skips.
	DisableRefreshSkips bool
	// Validator overrides the store's optional managed-generation validator.
	Validator ManagedGenerationValidator
	// Progress receives ProgressEvents from each pipeline stage.
	// Nil means no progress reporting.
	Progress *ProgressState
	// KnownSources names where a selected session's source is, for a caller
	// that already found it. A session-scoped run then reads that source instead
	// of searching each harness by id, which some formats cannot answer. A
	// stored session still reads its recorded source first.
	KnownSources map[SessionID]KnownSource
	// AllowedSessionIDs restricts which sessions the run may touch.
	// nil means all sessions pass the filter (backward compatible).
	// Non-nil means every discovery-driven session must be in the map.
	// A session-scoped run sets it to the report's upkeep set: the processed
	// members plus every recorded member whose source could not be read again,
	// so store-side upkeep for an unreadable session still runs. An empty
	// non-nil map means NO session passes.
	// The session list handed to DIFF holds only the processed members, so this
	// gate never widens what is processed; it only keeps store passes narrowed
	// to the set they may touch.
	AllowedSessionIDs map[SessionID]bool
	// AllowedSessionIDsIsSelection reports the sessions AllowedSessionIDs
	// leaves out as excluded by selection rather than unchanged. Kickstart
	// sets it, because its allowlist is the user's selection; a --session or
	// single-session reindex scope is not, and keeps reporting unchanged.
	AllowedSessionIDsIsSelection bool
	// CoverSessions, when set, names the sessions this run covers. It receives
	// the complete discovered cohort once, right after DISCOVER, so it can read
	// which session started which. A session it leaves out is not this run's
	// work: it is not processed, not maintained in the store and not reported.
	// It cannot be combined with Scope, AllowedSessionIDs or Reindex.
	CoverSessions func(context.Context, []DiscoveredSession) (map[SessionID]bool, error)
	// Since filters sessions by age: only sessions with ModTime (or CreatedAt)
	// at or after this time are processed.
	// nil means no time-based filter (backward compatible).
	Since *time.Time
	// PrepareSessionFilter receives the complete discovered-session cohort once,
	// immediately after DISCOVER and before any SessionFilter call. It lets a
	// filter establish cohort-wide identity multiplicity without per-session lazy
	// matching. nil means no preparation is required.
	PrepareSessionFilter func(context.Context, []DiscoveredSession) error
	// SessionFilter optionally restricts which discovered sessions are processed.
	// Called during the FILTER stage after DISCOVER and DIFF. Returns true to
	// include the session. nil means no filter (all sessions pass).
	// Typically built from the config selection index by the CLI layer.
	SessionFilter func(DiscoveredSession) bool
	// SessionExclusionFilter reports whether exact prepared deny evidence applies
	// to a session. It runs for roots and children before parent inheritance, so a
	// selected parent cannot re-admit an exactly denied child. nil means no exact
	// exclusion filter.
	SessionExclusionFilter func(DiscoveredSession) bool
	// Scope narrows the run to named sessions and their related members. nil
	// means the full run. Build it with NewSessionScope; a scope with no ids or
	// an unset policy is refused at the start of Run.
	Scope *SessionScope
	// RefreshCommits asks a scoped run to detect commits for an unchanged
	// named session and write only those rows. It does not re-extract or
	// re-index. Off by default, so a plain scoped harvest leaves an unchanged
	// session untouched, including emitting no detector warning.
	RefreshCommits bool
	// Command is the words the user typed that entered this run: "harvest",
	// "harvest index", or "harvest logs". `open` sets "harvest", because it
	// re-enters harvest. It exists only to render a scope miss in the words the
	// user typed.
	Command string
	// CommandPrefix is the shell-quoted command that reaches this store, for
	// example "peasant --data-dir '/srv/peasant'". It is used only inside the
	// commands a scope message suggests, never in the message label. Empty is
	// the zero value and renders a bare "peasant"; every command caller sets
	// it, and the dashboard always sets --data-dir.
	CommandPrefix string
}

// Discoverer discovers sessions from configured sources.
type Discoverer interface {
	Discover(ctx context.Context) ([]DiscoveredSession, error)
}

// DiffResolver classifies discovered sessions into diff categories.
type DiffResolver interface {
	Diff(sessions []DiscoveredSession) DiffResult
}

// MetadataExtractor extracts metadata from a session.
type MetadataExtractor interface {
	ExtractMetadata(ctx context.Context, session DiscoveredSession) (*UnifiedMetadata, error)
}

// SessionWriter writes processed session output atomically.
type SessionWriter interface {
	WriteSession(ctx context.Context, entry DiffEntry, meta *UnifiedMetadata) (string, error)
}

// OrphanCleaner removes stale temporary directories.
type OrphanCleaner interface {
	CleanOrphans()
}

// indexedMeta pairs a discovered session with its extracted start timestamp
// and the output transcript path for use in the INDEX and COMPUTE stages.
//
// outputTranscriptPath points at the copy Peasant wrote, NOT at the provider's
// own file, so the indexer reads what was stored. transcriptData, when non-nil,
// holds those same bytes in memory (from the workerResult arena) so the indexer
// can skip a second disk read.
//
// Both are the transcript AS RECORDED. No level a user can choose redacts
// transcript content at ingest: the pipeline's redactor is applied to METADATA
// before it is written, and it has no production caller today (see WithRedactor).
// What protects a publish is metadata redaction on the outward push path plus the
// village's server-side secret scan. This is stated here because the comment it
// replaces asserted the reverse as settled fact, and that assertion - repeated
// one layer downstream - is what got the outward safety-net re-redaction deleted.
type indexedMeta struct {
	retainedUnknown []RetainedUnknownKindCount
	captureRevision int64
	capturedSource  *captureFileSystem
	// published reports that this run committed the artifact being indexed,
	// so its full-content capture is attributed to the new ingest rather than
	// to the stored snapshot it would otherwise be read from.
	published            bool
	session              DiscoveredSession
	startMs              int64
	outputTranscriptPath string // final on-disk path: {sessionDir}/{sessionId}--transcript.{ext}
	transcriptData       []byte // nil = read from outputTranscriptPath; non-nil = use directly
	metadataData         []byte // nil = read from disk; non-nil = the worker's committed metadata bytes, used directly
	indexed              bool   // true if already indexed in the drain loop (skip INDEX, include in COMPUTE)
	// managedGenerationRefresh marks a pair this run refreshed on the
	// adapter-behind / adapter-stamp-absent stored-metadata lane for a managed
	// generation. The index stage may settle it through the unchanged proof
	// instead of parsing the transcript.
	managedGenerationRefresh bool
}

// Pipeline composes all ingest stages with dependency injection.
// It is the concrete implementation of Discoverer, DiffResolver, and OrphanCleaner.
type Pipeline struct {
	// runLockPath is the WithRunLock lock file; empty takes no lock.
	// runLockNoWait fails a held lock after one runLockPoll attempt (WithRunLockNoWait).
	runLockPath   string
	runLockNoWait bool

	fs             FileSystem
	git            GitResolver
	adapters       map[Harness]AdapterFactory
	config         PipelineConfig
	progressLogger *slog.Logger
	slogLogger     *slog.Logger
	store          SessionStore // nil = skip DB insert (backward compatible)
	salt           salt.Salt    // per-installation HMAC salt for project hash derivation

	// adapterCapabilities caches what each registered adapter declares, read
	// once per harness by adapterCapabilityFor. The factory's inputs are
	// pipeline fields that do not change after construction, so the answer
	// cannot change either.
	adapterCapabilitiesMu sync.Mutex
	adapterCapabilities   map[Harness]adapterCapability

	// generationIDs optionally assigns the installed identity of each
	// managed generation candidate. Production leaves it nil and mints a fresh
	// opaque identity per attempt; a deterministic caller injects its own.
	generationIDs func(DiscoveredSession) string
	// parseInputContextFieldsOverride replaces the per-harness list of
	// captured metadata fields the parsed rows depend on. Only a test sets it.
	parseInputContextFieldsOverride func(Harness) []string

	// resolvedVersions caches the effective harness targets once, after the
	// store capability gate has decided whether managed generations are enabled.
	// versionTargets is read in hot per-session loops, so the overlay is
	// resolved once rather than on every lookup.
	resolvedVersions map[Harness]HarvesterVersions

	// contentRecoveries holds this run's completed stored-content repairs,
	// keyed by session, so the index log and summary can report them.
	contentRecoveries map[SessionID]contentRecovery
	// pairRepairOwned names the candidates whose saved pair the pair-repair
	// pass found missing or damaged. The ordinary index inventory skips them:
	// their pair is not a readable index input, and the pair-repair pass owns
	// the outcome, so re-attempting the index read only repeats an acquisition
	// failure. Populated by appendPairRepairWork before the index inventory runs.
	pairRepairOwned map[SessionID]bool
	// contentCaptureStoppedOnBudget reports that the one-time full-content pass
	// stopped this run on its byte budget, with sessions still to capture.
	contentCaptureStoppedOnBudget bool
	// contentCaptureRemaining is how many in-scope sessions still lack a full
	// capture after a budget-stopped run; zero otherwise.
	contentCaptureRemaining int
	// rebuiltFromFiles counts the rows `harvest index --all` recorded from saved
	// files this run; rebuildStale names the saved copies it skipped as damaged
	// or stale. Both are reported once at the end of the rebuild.
	rebuiltFromFiles int
	rebuildStale     []SessionID
	// claimer assigns local ownership of this run's new sessions. Nil keeps
	// automatic claiming off (signed out, dry run, or a file-only run).
	claimer SessionClaimer

	// locationCache is pre-populated before the DIFF stage via BulkLookupSessionLocations.
	// It maps SessionID → SessionLocation (host_slug + parent_id) for sessions already
	// in the DB, enabling O(1) fast-path lookups in findMetadataPath without per-session
	// DB round-trips. Nil before Run() populates it.
	locationCache map[SessionID]SessionLocation

	// storeWriteMu is the fallback serializer for SQLite write phases that do not
	// have a storeWriteLane. Streamed ingest and reindex paths use a lane so all
	// concurrent DB INSERT, INDEX, COMPUTE, and ANNOTATE writers share one queue.
	storeWriteMu sync.Mutex

	// reminedEvidence is how many cached evidence records this run's discovery
	// had to mine again, collected from the adapters that can report it.
	reminedEvidence int

	// maxJSONLRecordBytes is the per-record read limit the pre-redaction
	// oversized-record filter applies. Zero, the production value, means
	// defaults.MaxJSONLRecordBytes. It is the same parameter
	// IndexerRegistryOptions.MaxRecordBytes already gives the indexers, on the
	// one JSONL read the pipeline owns itself, so a caller that must exercise
	// the over-limit path can do it without building a record of production
	// size and without mutating anything global.
	maxJSONLRecordBytes int

	// arenaSizeBytes is the staging-arena capacity (in bytes) for this
	// pipeline's runs. Zero, the production value, keeps the environment
	// default: the EnvArenaSizeBytes override when it parses as a positive
	// integer, else DefaultArenaSizeBytes. A caller that must bound memory or
	// exercise the arena-full path injects a size here instead of mutating the
	// process environment for every test in the binary.
	arenaSizeBytes int64

	// originResolve and originResolveErr hold what the stored-origin pass did
	// this run. They live on the pipeline rather than in Run because the report
	// is assembled by a helper the reindex path shares, where the pass does not
	// run at all and the zero report is the truthful answer.
	originResolve    ResolveReport
	originResolveErr error

	// seqCursorCache maps SessionID → the last ingested OpenCode event sequence,
	// pre-loaded before the DIFF stage when the store records the change cursor. A
	// session whose current sequence exceeds its cached cursor is re-ingested even
	// when no time column moved, closing the in-place-rewrite blind spot. Nil when
	// the store does not record the cursor, which keeps the clock-only behaviour.
	seqCursorCache map[SessionID]int64

	// discoveryDiagnostics accumulates per-location discovery failures reported
	// by adapters during discover(), copied into every PipelineResult so a
	// skipped database is visible even though discovery stayed non-fatal.
	discoveryDiagnostics []DiscoveryDiagnostic
	// scopeReport is what a session-scoped run's LOCATE built. It is nil for a
	// full run and copied onto PipelineResult at REPORT.
	scopeReport        *ScopeReport
	diagnosticsMu      sync.Mutex
	diagnostics        []DiagnosticEntry
	diagnosticSessions map[sessionDiagnostic]struct{}
	// unrecoveredContent holds what stored-content recovery could not complete
	// until the index stage has had its turn. See reportUnrecoveredContent.
	unrecoveredContent []sessionDiagnostic
	// refreshReasons names why a maintenance pass queued a session. Guarded by
	// diagnosticsMu and reset with the diagnostics at the start of each run.
	refreshReasons map[SessionID]OutcomeReason
	// writeLaneStats records the store-write lane's wait and busy time for the
	// run. Nil when the run has no profiler.
	writeLaneStats *writeLaneRecorder
	// auditWritten reports that this run's ingest_log row was attempted, so the
	// early-exit audit does not write a second one.
	auditWritten  bool
	diagnosticSet map[DiagnosticEntry]struct{}
	// A report claim is scoped to a session, diagnostic lane, and cause.
	// Different lanes each owe their own report, even in the same harvest.
	sourceRunStateMu         sync.Mutex
	laneCauseReportedThisRun map[laneCauseReport]struct{}
	// unroutedRepairs are forced repairs whose source could not be routed to
	// native re-ingestion. They are counted once as failed sessions. A session
	// the process path already failed is not counted again.
	unroutedRepairMu   sync.Mutex
	unroutedRepairs    []SessionResult
	unroutedRepairSeen map[SessionID]struct{}

	// v2 analytics stages (all optional; nil = skip stage).
	redactor               TextRedactor                  // REDACT stage: applied before writing metadata to disk
	indexers               map[Harness]TranscriptIndexer // INDEX stage: parses transcripts into session_entries
	harvesterVersions      map[Harness]HarvesterVersions // current targets, independent from stored producer stamps
	metricsStore           MetricsStore                  // INDEX stage: persists session_entries
	analyzer               SessionAnalyzer               // COMPUTE stage: computes metrics + insights
	logger                 IngestLogger                  // AUDIT stage: records ingest run to ingest_log
	indexLogger            IndexLogger                   // INDEX stage: records per-session indexing outcomes to index_log
	gitAnalyzer            GitDiffAnalyzer               // EXTRACT+WRITE stage: commit detection (optional)
	commitTranscriptReader CommitTranscriptReader

	classifier SessionClassifier // ANNOTATE stage: runs classifiers + persists results (optional; nil = skip).
}

type storeWriteJob struct {
	run  func()
	done chan struct{}
}

type storeWriteLane struct {
	jobs chan storeWriteJob
	wg   sync.WaitGroup
}

func newStoreWriteLane(buffer int) *storeWriteLane {
	if buffer < 1 {
		buffer = 1
	}
	lane := &storeWriteLane{jobs: make(chan storeWriteJob, buffer)}
	lane.wg.Add(1)
	go func() {
		defer lane.wg.Done()
		for job := range lane.jobs {
			job.run()
			close(job.done)
		}
	}()
	return lane
}

func (lane *storeWriteLane) do(run func()) {
	if lane == nil {
		run()
		return
	}
	done := make(chan struct{})
	lane.jobs <- storeWriteJob{run: run, done: done}
	<-done
}

func (lane *storeWriteLane) close() {
	if lane == nil {
		return
	}
	close(lane.jobs)
	lane.wg.Wait()
}

// runStoreWrite serializes one store write. stage names the caller's stage,
// so the time the job waited for the lane is attributed to it.
func (p *Pipeline) runStoreWrite(lane *storeWriteLane, stage Stage, run func()) {
	p.writeLaneStats.run(stage, time.Now, func(job func()) {
		if lane != nil {
			lane.do(job)
			return
		}
		p.storeWriteMu.Lock()
		defer p.storeWriteMu.Unlock()
		job()
	}, run)
}

// PipelineOption configures optional pipeline behavior.
type PipelineOption func(*Pipeline)

// WithStore injects a SessionStore for DB persistence.
// When set, successfully processed sessions are batch-inserted into the store
// after all disk writes complete. Insert failures are non-fatal.
func WithStore(s SessionStore) PipelineOption {
	return func(p *Pipeline) { p.store = s }
}

// WithGenerationID overrides the installed identity assigned to
// managed-generation candidates. Production leaves it unset so every attempt
// mints a fresh opaque identity; a deterministic caller injects a stable
// source. The identity must be a single confined path component.
func WithGenerationID(assign func(DiscoveredSession) string) PipelineOption {
	return func(p *Pipeline) { p.generationIDs = assign }
}

// WithSalt injects a per-installation HMAC salt for project hash derivation.
// When set, DeriveProjectIdentifiers uses HMAC-SHA256(salt, normalizedRemote)
// instead of the zero salt, making project hashes opaque and
// installation-specific.
func WithSalt(s salt.Salt) PipelineOption {
	return func(p *Pipeline) { p.salt = s }
}

// WithRedactor injects a TextRedactor into the ingest pipeline.
//
// When set, it redacts metadata via RedactMetadata and transforms transcript
// content: processSession runs it over each whole transcript body for the
// single-file source formats before those bytes are written and indexed.
//
// No production constructor currently passes this option, so normal ingest writes
// transcript content as recorded. Adding a production caller also requires the
// onboarding privacy disclosure to explain automatic content redaction.
func WithRedactor(r TextRedactor) PipelineOption {
	return func(p *Pipeline) { p.redactor = r }
}

// WithIndexers injects per-provider indexers for one pipeline.
//
// T is the caller's map element type, so the composed registry output
// (map[Harness]Indexer) and a deliberately compatibility-typed map
// (map[Harness]TranscriptIndexer) both compile unchanged. The pipeline's seam
// stays compatibility-typed on purpose: every non-nil value is copied into the
// pipeline's own map, so the pipeline never aliases the caller's map and a later
// mutation of that map cannot change what a running pipeline dispatches to. A
// nil map leaves the seam unset.
//
// When set (along with MetricsStore), transcripts are parsed into session_entries
// after disk writes. Indexing errors are non-fatal.
func WithIndexers[T TranscriptIndexer](idx map[Harness]T) PipelineOption {
	return func(p *Pipeline) {
		if idx == nil {
			p.indexers = nil
			return
		}
		copied := make(map[Harness]TranscriptIndexer, len(idx))
		for harness, indexer := range idx {
			var seam TranscriptIndexer = indexer
			if seam == nil {
				continue
			}
			copied[harness] = seam
		}
		p.indexers = copied
	}
}

// WithMaxJSONLRecordBytes sets the per-record read limit the pre-redaction
// oversized-record filter applies to every JSONL harness. Zero, the production
// value, means defaults.MaxJSONLRecordBytes.
//
// It mirrors IndexerRegistryOptions.MaxRecordBytes on the read the pipeline
// performs itself, so the whole omit-and-continue path can be exercised with a
// small record. Set both to the same value: the filter decides what is omitted
// and the indexers decide what they will certify.
func WithMaxJSONLRecordBytes(limit int) PipelineOption {
	return func(p *Pipeline) { p.maxJSONLRecordBytes = limit }
}

// WithArenaSizeBytes sets the staging-arena capacity (in bytes) for this
// pipeline's runs. Zero, the production value, keeps the environment default:
// the EnvArenaSizeBytes override when it parses as a positive integer, else
// DefaultArenaSizeBytes. A test injects a small arena here instead of setting
// the process environment, which would serialize every other test in the
// binary that must also observe the same value.
func WithArenaSizeBytes(size int64) PipelineOption {
	return func(p *Pipeline) { p.arenaSizeBytes = size }
}

// WithMetricsStore injects a MetricsStore for session_entries persistence.
// Required by the INDEX stage to store indexed entries.
func WithMetricsStore(ms MetricsStore) PipelineOption {
	return func(p *Pipeline) { p.metricsStore = ms }
}

// WithAnalyzer injects a SessionAnalyzer for metrics and insights computation.
// When set, ComputeMetrics and ComputeInsights run after indexing.
// Computation errors are non-fatal.
func WithAnalyzer(a SessionAnalyzer) PipelineOption {
	return func(p *Pipeline) { p.analyzer = a }
}

// WithLogger injects an IngestLogger for audit trail recording.
// When set, each pipeline run writes an IngestLogEntry after the REPORT stage.
// Logging errors are non-fatal.
func WithLogger(l IngestLogger) PipelineOption {
	return func(p *Pipeline) { p.logger = l }
}

// WithIndexLogger injects an IndexLogger for per-session index audit recording.
// When set, each session indexing attempt writes an IndexLogEntry during the INDEX stage.
// Logging errors are non-fatal.
func WithIndexLogger(l IndexLogger) PipelineOption {
	return func(p *Pipeline) { p.indexLogger = l }
}

// WithSlogLogger injects the structured logger used by stored-content
// recovery and the harvest-start content sweep. Every other pipeline log line
// still goes to slog.Default(). When unset, these use slog.Default() as well.
func WithSlogLogger(l *slog.Logger) PipelineOption {
	return func(p *Pipeline) { p.slogLogger = l }
}

func (p *Pipeline) log() *slog.Logger {
	if p != nil && p.slogLogger != nil {
		return p.slogLogger
	}
	return slog.Default()
}

// WithGitDiffAnalyzer injects a GitDiffAnalyzer for commit detection.
// When set, extraction runs timestamp-based commit detection. A scoped run
// refreshes detection for an unchanged session only when RefreshCommits is
// set, and then without extracting or indexing it. Detection errors are
// non-fatal: warnings are recorded and the run continues.
func WithGitDiffAnalyzer(a GitDiffAnalyzer) PipelineOption {
	return func(p *Pipeline) { p.gitAnalyzer = a }
}

// WithCommitTranscriptReader injects the bounded reader used by commit command
// validation. Database origins never call it.
func WithCommitTranscriptReader(reader CommitTranscriptReader) PipelineOption {
	return func(p *Pipeline) { p.commitTranscriptReader = reader }
}

// WithClassifier injects a SessionClassifier for the ANNOTATE stage.
// When set, classifiers run after COMPUTE for each successfully indexed session.
// Annotation errors are non-fatal.
func WithClassifier(c SessionClassifier) PipelineOption {
	return func(p *Pipeline) { p.classifier = c }
}

// NewPipeline constructs a Pipeline with injected dependencies.
// Returns an error if adapters is empty.
func NewPipeline(fs FileSystem, git GitResolver, adapters map[Harness]AdapterFactory, cfg PipelineConfig, opts ...PipelineOption) (*Pipeline, error) {
	if len(adapters) == 0 {
		return nil, fmt.Errorf("NewPipeline: adapters map must not be empty")
	}
	// Fail closed on unusable write budgets before the first session is read.
	// A zero Write resolves to the shipped defaults here; an explicit but
	// invalid one refuses with the knob, the bound, and the fix. The capacity
	// check runs at the effective worker count, which config load cannot know.
	resolvedWrite, err := cfg.Write.validatedWithDefaults(parallelWorkers(cfg))
	if err != nil {
		return nil, fmt.Errorf("NewPipeline: %w", err)
	}
	if err := resolvedWrite.checkCapacities(parallelWorkers(cfg)); err != nil {
		return nil, fmt.Errorf("NewPipeline: %w", err)
	}
	p := &Pipeline{
		fs:       fs,
		git:      git,
		adapters: adapters,
		config:   cfg,
	}
	for _, opt := range opts {
		opt(p)
	}
	p.resolvedVersions = p.resolveVersionTargets()
	if err := p.validateHarvesterVersions(); err != nil {
		return nil, err
	}
	return p, nil
}

// storedParentSet reports which out-of-cohort logical parents already exist in
// the committed store. An independently admitted child whose parent is already
// stored keeps its available operational edge, stable nested location and FK
// cache instead of being treated as an orphan. The pre-DIFF location cache
// already covers discovered parents; sessions not discovered this run are
// resolved by one bulk lookup. On a lookup failure the pending targets keep
// their legacy available edge rather than being re-homed as orphans.
func (p *Pipeline) storedParentSet(ctx context.Context, entries []DiffEntry) map[SessionID]bool {
	cohort := make(map[SessionID]bool, len(entries))
	for i := range entries {
		cohort[entries[i].Session.SessionID] = true
	}
	needed := make(map[SessionID]bool)
	stored := make(map[SessionID]bool)
	for i := range entries {
		parent := entries[i].Session.ParentUUID
		if parent == nil || cohort[*parent] {
			continue
		}
		if _, ok := p.locationCache[*parent]; ok {
			stored[*parent] = true
			continue
		}
		needed[*parent] = true
	}
	if len(needed) == 0 || p.store == nil {
		return stored
	}
	ids := make([]SessionID, 0, len(needed))
	for id := range needed {
		ids = append(ids, id)
	}
	locations, err := p.store.BulkLookupSessionLocations(ctx, ids)
	if err != nil {
		// A transient store failure must not re-home an admitted child under a
		// root it does not own. Keep the legacy available-parent edge for the
		// unresolved targets; the next successful harvest resolves them.
		// The cause is classified into a bounded reason code before logging:
		// the raw dependency error can carry a private path or stored value,
		// and this warning must never reproduce it.
		slog.Warn("pipeline: resolve stored scheduling parents",
			"reason", storeLookupReasonCode(err),
			"pending_parents", len(ids),
			"what", "could not confirm stored logical parents for independent child scheduling",
			"why", "the session-location lookup failed",
			"user_impact", "an independently admitted child keeps its previous nested location and FK cache until the next harvest",
			"how_to_fix", "restore database access and rerun harvest")
		for id := range needed {
			stored[id] = true
		}
		return stored
	}
	for id := range locations {
		if needed[id] {
			stored[id] = true
		}
	}
	return stored
}

// Run executes the full ingest pipeline and returns a summary result.
//
// Stages:
//  1. DISCOVER: For each enabled provider, create adapter via factory, call Discover()
//  2. DIFF: Categorize each discovered session
//  3. FILTER: Skip unchanged/active sessions (unless overridden)
//  4. EXTRACT + REDACT + WRITE: Extract metadata, redact, and atomically write output
//  5. INDEX: Parse transcripts into session_entries (best-effort)
//  6. COMPUTE: Compute metrics + insights for indexed sessions (best-effort)
//  7. CLEANUP: Remove orphan .tmp-* directories
//  8. REPORT: Return PipelineResult
//  9. AUDIT: Write ingest_log entry (best-effort)
func (p *Pipeline) Run(ctx context.Context) (result *PipelineResult, err error) {
	// A scope that cannot narrow a run, or that narrows it twice, is refused
	// before the run lock and before any stage: a refused run reads no source
	// and touches no store row.
	if err := p.config.validateScope(); err != nil {
		return nil, err
	}
	p.resetDiagnostics()
	p.resetUnavailableReportsThisRun()
	p.resetUnroutedRepairs()
	p.locationCache = nil
	p.seqCursorCache = nil
	defer func() {
		if result != nil {
			result.Diagnostics = p.snapshotDiagnostics()
			result.Unindexed = p.unindexed(ctx, result.Sessions)
		}
	}()
	if err := p.validateHarvesterVersions(); err != nil {
		return nil, err
	}
	start := time.Now()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("pipeline start: %w", err)
	}
	unlock, err := p.lockRun(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	p.auditWritten = false
	p.writeLaneStats = nil
	if p.config.IndexProfiler != nil {
		p.writeLaneStats = &writeLaneRecorder{startedAt: start}
	}
	if p.config.Progress != nil {
		p.config.Progress.setWriteLane(p.writeLaneStats)
	}
	// A run that ends early still stores the profile it measured. It runs
	// before the lock is released.
	defer func() {
		if err != nil {
			p.auditInterruptedRun(ctx, start, err)
		}
	}()

	// REINDEX mode: alternative code path that scans peasant-sync output
	// instead of discovering from source providers.
	if p.config.Reindex {
		return p.runReindex(ctx, start)
	}

	// A session-scoped run locates its cohort first. LOCATE only reads, and it
	// must finish before the harvest-start sweep, before any deferred write, and
	// before the audit row: an unusable selection is refused with nothing
	// recorded. A full run has no located value and keeps DISCOVER below.
	located, err := p.locateScopedRun(ctx)
	if err != nil {
		return nil, err
	}
	if located != nil {
		// A dry run reads the evidence cache so its links are decided exactly,
		// but it writes nothing: the deferred evidence upserts are what a real
		// run applies and a forecast must not.
		if !p.config.DryRun {
			if err := p.applyDeferredWrites(ctx, located); err != nil {
				return nil, err
			}
		}
	}

	// Harvest-start recovery precedes discovery: every session the crash
	// marker flags is swept before this harvest selects or commits
	// anything, so crash leftovers recover even when the input is
	// unchanged and nothing re-selects the session. A run that learns what it
	// covers from discovery sweeps right after that, still before its first
	// write. Until then it covers no session.
	if p.config.CoverSessions != nil {
		p.config.AllowedSessionIDs = map[SessionID]bool{}
	} else if err := p.sweepFlaggedSessionsAtStart(ctx); err != nil {
		return nil, err
	}

	prog := p.config.Progress

	// Stage 1: DISCOVER. A session-scoped run already located its cohort, so it
	// has nothing to discover.
	discoverProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageDiscover})
	discoveryProgress := &pipelineDiscoveryProgress{state: prog}
	var discoveryReporter DiscoveryProgress
	if prog != nil {
		discoveryReporter = discoveryProgress
	}
	var allSessions []DiscoveredSession
	var duplicateResults []SessionResult
	if located != nil {
		allSessions = located.sessions
		duplicateResults = located.refusals
	} else {
		allSessions, err = p.discover(ctx, discoveryReporter)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDiscover, Done: discoveryProgress.done, Total: discoveryProgress.total, Err: err})
			p.recordIndexProfileStage(StageDiscover, discoverProfileStart, 0, 0)
			if ctx.Err() != nil || !p.hasUsableRetainedSession(ctx) {
				if ctx.Err() == nil && p.hasStoredMetricRefresh() {
					// Native discovery can fail even though stored entries remain
					// sufficient for downstream retry. Preserve the discovery error.
					_, _, _, days := p.refreshStoredMetrics(ctx)
					if len(days) > 0 {
						if insightErr := p.analyzer.ComputeInsights(ctx, slices.Collect(maps.Keys(days))); insightErr != nil {
							slog.Warn("harvest: refresh stored-session daily summaries", "error", insightErr)
						}
					}
				}
				return nil, fmt.Errorf("pipeline discover: %w", err)
			}
			p.reportDiagnostic(DiagnosticEntry{ErrorType: "native_discovery_unavailable", Location: "native discovery", Message: err.Error() + "; continuing maintenance of usable stored sessions", Remediation: "Restore access to the configured harness sources and retry harvest to acquire unseen native changes."})
		}
	}
	discoveryDone, discoveryTotal := len(allSessions), len(allSessions)
	if discoveryProgress.reported {
		discoveryDone, discoveryTotal = discoveryProgress.done, discoveryProgress.total
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDiscover, Done: discoveryDone, Total: discoveryTotal})
	p.recordIndexProfileStage(StageDiscover, discoverProfileStart, len(allSessions), len(allSessions))
	prepareProfileStart := time.Now()
	if p.config.PrepareSessionFilter != nil {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("pipeline prepare session filter after discovery: %w", err)
		}
		if err := p.config.PrepareSessionFilter(ctx, allSessions); err != nil {
			p.recordIndexProfileStage(StagePrepare, prepareProfileStart, 0, len(allSessions))
			return nil, fmt.Errorf("pipeline prepare session filter after discovery: %w", err)
		}
	}
	if p.config.CoverSessions != nil {
		covered, err := p.config.CoverSessions(ctx, allSessions)
		if err != nil {
			return nil, fmt.Errorf("pipeline choose the sessions this run covers: %w", err)
		}
		if covered == nil {
			// A nil allowlist means every session, so no answer must stay empty.
			covered = map[SessionID]bool{}
		}
		p.config.AllowedSessionIDs = covered
		if err := p.sweepFlaggedSessionsAtStart(ctx); err != nil {
			return nil, err
		}
	}
	if located == nil {
		// After the selection is prepared, so a duplicate this run does not cover
		// is skipped by the FILTER stage like any other session instead of failing
		// a run that was scoped to something else.
		allSessions, duplicateResults = refuseDuplicateSessionIDs(p.fs, allSessions, p.inRunScope)
	}
	if p.config.CoverSessions != nil {
		// After the duplicate refusal, which has to see a second copy of a covered
		// id wherever it is.
		allSessions = slices.DeleteFunc(allSessions, func(s DiscoveredSession) bool { return !p.includesSession(s.SessionID) })
	}
	for _, refused := range duplicateResults {
		p.reportSessionDiagnostic(refused.SessionID, DiagnosticEntry{ErrorType: "duplicate_session_id", Location: string(refused.Harness) + " " + string(refused.SessionID), Message: refused.Error.Error(), Remediation: "Move one of the files out of the harness directory (keep a copy; it may be the only one) and retry harvest."})
	}

	// Fill in the verdict on every session an EARLIER run stored, before this
	// run writes any session of its own.
	//
	// The order is the safety property, not a convenience: the pass sees only
	// rows a previous run persisted. A parent link may be repaired after
	// insert (an authoritative activation write, the reconcile heal, the
	// bounded invalidation), and every repair resets origin_version to 0, so a
	// row this pass finalises that a later write re-parents is re-queued and
	// the next pass re-judges it. It rides the discovery that has just run,
	// so the evidence cache it reads is already warm and no transcript is opened
	// twice.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("pipeline prepare session filter: %w", err)
	}
	p.originResolve, p.originResolveErr = p.resolveStoredOrigins(ctx)
	if err := pipelineCancellation(ctx, p.originResolveErr); err != nil {
		return nil, fmt.Errorf("pipeline prepare stored origins: %w", err)
	}

	// Pre-DIFF: bulk-load session locations from DB to avoid per-session queries
	// in findMetadataPath. A single SELECT ... WHERE session_id IN (...) replaces
	// 4010× ReadDir + N× Stat calls, making the DIFF stage O(1) per session.
	if p.store != nil {
		ids := make([]SessionID, len(allSessions))
		for i, s := range allSessions {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("pipeline prepare session locations: %w", err)
			}
			ids[i] = s.SessionID
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("pipeline prepare session locations: %w", err)
		}
		cache, err := p.store.BulkLookupSessionLocations(ctx, ids)
		if err := pipelineCancellation(ctx, err); err != nil {
			return nil, fmt.Errorf("pipeline prepare session locations: %w", err)
		}
		if err == nil {
			p.locationCache = cache
		}
		// On error, paths fall back to a walk. Before any rewrite, processSession
		// still checks the authoritative stored schema with a bounded lookup.

		// Load the OpenCode change cursor when the store records it, so the DIFF
		// stage can re-ingest a session whose newest event sequence moved past the
		// last ingested value even when no time column changed. A store without the
		// cursor capability keeps the clock-only behaviour.
		if cursorStore, ok := p.store.(OpenCodeSeqCursorStore); ok {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("pipeline prepare session cursors: %w", err)
			}
			cursors, cursorErr := cursorStore.BulkLookupOpenCodeSeqCursors(ctx, ids)
			if err := pipelineCancellation(ctx, cursorErr); err != nil {
				return nil, fmt.Errorf("pipeline prepare session cursors: %w", err)
			}
			if cursorErr == nil {
				p.seqCursorCache = cursors
			}
		}
	}
	p.recordIndexProfileStage(StagePrepare, prepareProfileStart, len(allSessions), len(allSessions))

	// Stage 2: DIFF
	diffProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageDiff, Total: len(allSessions)})
	diffResult, err := p.diff(ctx, allSessions, prog)
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDiff, Done: len(diffResult.Sessions), Total: len(allSessions), Err: err})
	p.recordIndexProfileStage(StageDiff, diffProfileStart, len(diffResult.Sessions), len(allSessions))
	if err != nil {
		return nil, fmt.Errorf("pipeline diff: %w", err)
	}

	// Stage 3: FILTER + Stage 4a: EXTRACT + WRITE
	filterProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageFilter, Total: len(diffResult.Sessions)})

	// (indexedMeta defined at package level for use by helper methods)

	// Separate sessions into two buckets:
	//   skipped — unselected or unchanged captured sources: no processing.
	//   toProcess — new or changed sources, including active sessions.
	var sessionResults []SessionResult
	sessionResults = append(sessionResults, duplicateResults...)
	var indexSessions []indexedMeta // sessions to index after write
	var toProcessEntries []DiffEntry
	var dryRunIndexRefreshes []SessionResult
	dryRunSessions := make([]SessionResult, 0, len(diffResult.Sessions))
	// A duplicate-id refusal never reaches DIFF, so the dry-run forecast has
	// to carry the same failed result the real run counts. Otherwise the
	// summary reports 0 errors and the command exits 0.
	if p.config.DryRun {
		dryRunSessions = append(dryRunSessions, duplicateResults...)
	}
	recordDryRun := func(entry DiffEntry, status DiffStatus) {
		if !p.config.DryRun {
			return
		}
		dryRunSessions = append(dryRunSessions, SessionResult{
			SessionID:  entry.Session.SessionID,
			Harness:    entry.Session.Harness,
			ParentUUID: entry.Session.ParentUUID,
			Status:     status,
			Decision:   entry.Decision,
		})
	}
	excludeBySelection := func(entry DiffEntry) {
		excluded := SessionResult{
			SessionID:           entry.Session.SessionID,
			Harness:             entry.Session.Harness,
			ParentUUID:          entry.Session.ParentUUID,
			Status:              DiffUnchanged,
			ExcludedBySelection: true,
		}
		if p.config.DryRun {
			dryRunSessions = append(dryRunSessions, excluded)
		}
		sessionResults = append(sessionResults, excluded)
		emitAdvance(prog, StageFilter, 1, len(diffResult.Sessions))
	}

	// Track which root sessions passed the selection filter so subagents
	// can inherit their parent's fate (rejected parent → rejected children).
	filterPassedParents := make(map[SessionID]bool)
	// Unchanged sessions a scoped run may refresh commits for. Collected here
	// and applied after repair selection, so a session that will be extracted
	// is not detected twice.
	var unchangedCommitRefresh []DiffEntry

	for _, entry := range diffResult.Sessions {
		advanceFilter := func() {
			emitAdvance(prog, StageFilter, 1, len(diffResult.Sessions))
		}
		// AllowedSessionIDs filter: skip sessions not in the allowed set.
		if !p.includesSession(entry.Session.SessionID) {
			if p.config.AllowedSessionIDsIsSelection {
				excludeBySelection(entry)
				continue
			}
			recordDryRun(entry, DiffUnchanged)
			sessionResults = append(sessionResults, SessionResult{
				SessionID:  entry.Session.SessionID,
				Harness:    entry.Session.Harness,
				ParentUUID: entry.Session.ParentUUID,
				Status:     DiffUnchanged,
				Decision:   entry.Decision,
			})
			advanceFilter()
			continue
		}

		// Exact child denials take precedence over inherited parent admission.
		// The callback is lookup-only over the cohort prepared after discovery.
		if p.config.SessionExclusionFilter != nil && p.config.SessionExclusionFilter(entry.Session) {
			excludeBySelection(entry)
			continue
		}

		// SessionFilter: skip sessions rejected by the selection index filter.
		// Codex and OpenCode children receive their own selection decision: the
		// filter runs against the child itself, and no parent is rescued or
		// widened because a child exists. The filter leaves a child out when the
		// session that started it is out. A positively selected child is not
		// rescued from its own explicit exclusion or denied SessionFilter, and
		// a selected child never admits its parent or siblings. Every other
		// harness keeps its existing inheritance: root sessions are checked
		// against the filter and subagents inherit their parent's result.
		if p.config.SessionFilter != nil {
			if IndependentAdmissionHarness(entry.Session.Harness) {
				if !p.config.SessionFilter(entry.Session) {
					excludeBySelection(entry)
					continue
				}
			} else if entry.Session.ParentUUID == nil {
				if !p.config.SessionFilter(entry.Session) {
					excludeBySelection(entry)
					continue
				}
				filterPassedParents[entry.Session.SessionID] = true
			} else if !filterPassedParents[*entry.Session.ParentUUID] {
				excludeBySelection(entry)
				continue
			}
		}

		// Since filter: skip sessions older than the cutoff. A discovered
		// session's own start is the created time the harness recorded, or the
		// file time when it recorded none.
		if !p.withinRunAge(discoveredSessionStart(entry.Session)) {
			recordDryRun(entry, DiffUnchanged)
			sessionResults = append(sessionResults, SessionResult{
				SessionID:  entry.Session.SessionID,
				Harness:    entry.Session.Harness,
				ParentUUID: entry.Session.ParentUUID,
				Status:     DiffUnchanged,
				Decision:   entry.Decision,
			})
			advanceFilter()
			continue
		}

		// A supported source the discovery hint could not prove unchanged is
		// decided inside the bounded root worker, with captured bytes, never
		// captured into the whole-batch discovery maps. A source the hint
		// proves unchanged (known clock, no newer schema, no captured evidence
		// to re-compare) is recorded as-is: no native read, no stat.
		if supportsSessionCapture(entry.Session) && entry.Status != DiffUnchanged && !p.config.DryRun {
			toProcessEntries = append(toProcessEntries, entry)
			advanceFilter()
			continue
		}
		if supportsSessionCapture(entry.Session) && entry.Status != DiffUnchanged && p.config.DryRun {
			// Dry-run has no workers or staging. Compare one temporary capture
			// at a time, retaining only the classification in its report.
			captured, captureErr := p.captureSession(ctx, entry.Session)
			if captureErr != nil {
				entry.Status = DiffUpdated
			} else {
				if captured.Session != nil {
					entry.Session = *captured.Session
				}
				status, err := p.classifyCapturedSession(ctx, entry.Session, captured)
				if err != nil {
					return nil, err
				}
				entry.Status = status
			}
		}
		switch entry.Status {
		case DiffUnchanged:
			recordDryRun(entry, DiffUnchanged)
			if p.config.DryRun && entry.Decision.IsRefresh() && entry.Decision.Lane == RefreshLaneStoredIndex {
				dryRunIndexRefreshes = append(dryRunIndexRefreshes, SessionResult{
					SessionID: entry.Session.SessionID, Status: DiffUpdated, Decision: entry.Decision,
				})
			}
			sessionResults = append(sessionResults, SessionResult{
				SessionID:  entry.Session.SessionID,
				Harness:    entry.Session.Harness,
				ParentUUID: entry.Session.ParentUUID,
				Status:     DiffUnchanged,
				Decision:   entry.Decision,
			})
			if p.refreshesUnchangedCommits() {
				unchangedCommitRefresh = append(unchangedCommitRefresh, entry)
			}
		case DiffActive:
			recordDryRun(entry, DiffActive)
			// Activity is diagnostic only; capture a finite source view by default.
			toProcessEntries = append(toProcessEntries, entry)
		default: // DiffNew, DiffUpdated
			recordDryRun(entry, entry.Status)
			toProcessEntries = append(toProcessEntries, entry)
		}
		advanceFilter()
	}
	priorEntries := len(toProcessEntries)
	toProcessEntries = p.appendStoredAdapterWork(ctx, toProcessEntries, allSessions)
	// A stored session whose saved pair is missing or damaged is re-ingested
	// from its native source here. The repair no longer waits for an explicit
	// --force --session: a session with no usable stored input has nothing to
	// protect. The inventory is database-driven and reads only the selected
	// sessions' own locators.
	toProcessEntries = p.appendPairRepairWork(ctx, toProcessEntries, allSessions)
	maintenanceQueued := make(map[SessionID]bool, len(toProcessEntries)-priorEntries)
	for _, entry := range toProcessEntries[priorEntries:] {
		maintenanceQueued[entry.Session.SessionID] = true
		// The maintenance passes carry the decision that queued each session;
		// the session's final status alone does not name it.
		if entry.Decision.IsRefresh() {
			p.markRefreshReason(entry.Session.SessionID, entry.Decision.OutcomeReason())
		}
	}
	keptResults := sessionResults[:0]
	for _, result := range sessionResults {
		if !maintenanceQueued[result.SessionID] {
			keptResults = append(keptResults, result)
		}
	}
	sessionResults = keptResults
	// A scoped run asked to refresh commits does so for sessions that stay
	// unchanged. A plain scoped harvest, a full harvest, and a dry run do
	// not. The refresh writes commit rows only: no extraction, no index
	// rewrite, no transcript write.
	p.refreshUnchangedCommits(ctx, unchangedCommitRefresh, maintenanceQueued)
	keptDryRun := dryRunSessions[:0]
	for _, result := range dryRunSessions {
		if !maintenanceQueued[result.SessionID] {
			keptDryRun = append(keptDryRun, result)
		}
	}
	dryRunSessions = keptDryRun
	for _, entry := range toProcessEntries[priorEntries:] {
		recordDryRun(entry, entry.Status)
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageFilter, Done: len(diffResult.Sessions), Total: len(diffResult.Sessions)})
	p.recordIndexProfileStage(StageFilter, filterProfileStart, len(toProcessEntries), len(diffResult.Sessions))
	toProcess := len(toProcessEntries)

	// Derive the local operational scheduling edge after the admission
	// decision. Missing, unselected, and cyclic parents yield no edge; each
	// admitted child without an edge is an independent dispatch root. An
	// already-stored parent stays available so a normal child keeps its stable
	// location. The logical ParentUUID is retained untouched on every entry.
	toProcessEntries = ApplySchedulingParents(toProcessEntries, p.storedParentSet(ctx, toProcessEntries))

	// Dry-run uses the same allowed-session, time, positive-selection, exact-
	// denial, parent-inheritance, and duplicate-id decisions as a real run.
	// It stops only after that shared FILTER pass and performs no extraction,
	// write, or store action. A refusal counts as one error, matching REPORT.
	if p.config.DryRun {
		forecast := make([]SessionResult, 0, len(toProcessEntries)+len(dryRunIndexRefreshes))
		forecast = append(forecast, dryRunIndexRefreshes...)
		for _, entry := range toProcessEntries {
			forecast = append(forecast, SessionResult{
				SessionID: entry.Session.SessionID, Status: entry.Status, Decision: entry.Decision,
			})
		}
		census := refreshCensus(p.refreshOutcomes(forecast, nil, 0), nil)
		result := &PipelineResult{
			Duration:             time.Since(start),
			Sessions:             dryRunSessions,
			Census:               &census,
			DiscoveryDiagnostics: p.discoveryDiagnostics,
			ScopeReport:          p.scopeReport,
		}
		result.Summary.ReminedEvidenceRecords = p.reminedEvidence
		result.Summary.HarvesterVersions = maps.Clone(p.versionTargets())
		result.Summary.MetadataVersion = int(CurrentSchemaVersion)
		result.Summary.OriginResolve = p.originResolve
		result.Summary.OriginResolveError = p.originResolveErr
		for _, session := range dryRunSessions {
			if session.Error != nil {
				result.Summary.Errors++
				continue
			}
			if session.ExcludedBySelection {
				result.Summary.ExcludedBySelection++
				continue
			}
			switch session.Status {
			case DiffNew:
				result.Summary.New++
			case DiffUpdated:
				result.Summary.Updated++
			case DiffUnchanged:
				result.Summary.Unchanged++
			case DiffActive:
				result.Summary.Active++
			}
		}
		return result, nil
	}
	emitProgress(prog, ProgressEvent{Kind: KindCandidates, Stage: StageExtract, Total: toProcess})

	// Stage 4a: EXTRACT + WRITE — parallel pool, one goroutine per root session.
	//
	// Each root session owns its full operational subtree. Within one goroutine,
	// the root is processed first, then each child is processed in series.
	// This eliminates the directory race where a parent's RemoveAll races with
	// a child's MkdirAll on the same {hostSlug}/{parentID}/ path.
	//
	// Roots and children are derived from the operational scheduling edge, not
	// the logical ParentUUID: an admitted child with no edge is a dispatch root
	// even when its logical parent names another session. Cycles were already
	// removed from the operational graph, so every admitted entry is reachable
	// from exactly one root and no admitted child waits forever.
	//
	// The StagingBuffer still enforces parent-before-child ordering at DB
	// INSERT time for available parents, just as before.
	entryByID := make(map[SessionID]DiffEntry, len(toProcessEntries))
	childrenOf := make(map[SessionID][]SessionID, len(toProcessEntries))
	inBatch := make(map[SessionID]bool, len(toProcessEntries))
	externalParents := make(map[SessionID]struct{})
	for _, e := range toProcessEntries {
		inBatch[e.Session.SessionID] = true
		entryByID[e.Session.SessionID] = e
	}
	var rootEntries []DiffEntry
	for _, e := range toProcessEntries {
		if parent := OperationalParentID(e.Session); parent != nil {
			if inBatch[*parent] {
				childrenOf[*parent] = append(childrenOf[*parent], e.Session.SessionID)
				continue // child: will be processed by its root's goroutine
			}
		}
		if e.Session.ParentUUID != nil {
			if _, ok := inBatch[*e.Session.ParentUUID]; !ok {
				externalParents[*e.Session.ParentUUID] = struct{}{}
			}
		}
		rootEntries = append(rootEntries, e)
	}

	// A denominator is usable only if every queued item has a measured input.
	byteSizes := make(map[SessionID]int64, len(toProcessEntries))
	var extractBytes int64
	for _, entry := range toProcessEntries {
		if prog == nil {
			break
		}
		size := p.extractInputBytes(ctx, entry)
		if size <= 0 || size > int64(^uint64(0)>>1)-extractBytes {
			extractBytes = 0
			break
		}
		byteSizes[entry.Session.SessionID] = size
		extractBytes += size
	}
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageExtract, Total: toProcess, BytesTotal: extractBytes, reads: prog.planReads(toProcessEntries, allSessions)})
	var extractDoneAtomic atomic.Int64
	workers := parallelWorkers(p.config)

	// StagingBuffer holds completed workerResults until their parent is DB-committed.
	// Capacity = number of sessions to process; the arena is the EnvArenaSizeBytes
	// override when set, else 2 GiB (WithArenaSizeBytes injects a size directly).
	staging := NewStagingBuffer(len(toProcessEntries)+1, p.stagingArenaSize())
	for parentID := range externalParents {
		// The parent is outside this batch, so DB insertion is the authority on
		// whether it already exists. Mark it committed only for staging order.
		// A parent that is neither in this batch nor already stored does not
		// fail an FK: the store skips the child row instead, so discovery must
		// not set a ParentUUID whose parent it did not discover.
		staging.Commit(parentID)
	}

	// Fan out: one goroutine per root. Each goroutine processes the root then
	// its entire subtree via BFS, so no two goroutines ever write to the same
	// {hostSlug}/{parentID}/ directory tree concurrently.
	// Stage 4a: EXTRACT+WRITE — workers run in a goroutine so drain can run
	// concurrently. StagingBuffer is MPMC: Add (workers) and Drain/Commit (main
	// goroutine) must overlap so the ring buffer can recycle arena space.
	// Running runParallel synchronously and draining after it returns would
	// deadlock once the 2 GiB arena fills — producers wait in copyToArena for
	// arenaTail to advance, but drain only starts after runParallel returns.
	//
	// workersDone is closed once runParallel returns, so the drain loop wakes
	// on the producers finishing instead of polling for them.
	workersDone := make(chan struct{})
	// Every session can independently fail reconciliation. The controller reads
	// errors after workers finish, so reserve the complete bounded run's capacity
	// rather than assuming full drain batches while producers run concurrently.
	errChSize := len(toProcessEntries) + 1
	if errChSize < 16 {
		errChSize = 16
	}
	errCh := make(chan error, errChSize)
	indexQueueSize := workers * 2
	if indexQueueSize < 1 {
		indexQueueSize = 1
	}
	indexCh := make(chan streamedIndexWork, indexQueueSize)
	indexDoneCh := make(chan DrainBatch, errChSize)
	downstreamCh := make(chan indexedMeta, indexQueueSize)
	writeLane := newStoreWriteLane(indexQueueSize)

	var wg sync.WaitGroup
	var drainResults []SessionResult
	var drainIndexed []indexedMeta
	var drainIndexLogEntries []IndexLogEntry
	var drainRefusedKinds []RecordKindRefusal
	var drainDownstream streamedDownstreamResult

	// Stage 4a: EXTRACT+WRITE workers goroutine.
	// Processes all root entries and their subtrees in parallel, writing to staging.
	wg.Add(1)
	go func() {
		defer wg.Done()
		extractProfileStart := time.Now()
		runParallel(ctx.Err, rootEntries, workers, func(entry DiffEntry) workerResult {
			// Process root.
			wr := p.processSession(ctx, entry, writeLane)
			wr.schedulingParentID = OperationalParentID(entry.Session)
			wr.schedulingResolved = true
			extractDoneAtomic.Add(1)
			emitProgress(prog, ProgressEvent{Kind: KindAdvance, Stage: StageExtract, Delta: 1, Total: toProcess, BytesDelta: byteSizes[entry.Session.SessionID], Session: entry.Session.SessionID})
			staging.Add(ctx, wr)
			// The root's heap payload must not outlive transfer to the arena,
			// including while this worker walks a large descendant subtree.
			wr.transcriptData = nil
			// BFS over subtree: process all descendants inline (same goroutine →
			// no directory races on the parent's {hostSlug}/{parentID}/ tree).
			queue := childrenOf[entry.Session.SessionID]
			for len(queue) > 0 {
				childID := queue[0]
				queue = queue[1:]
				childEntry := entryByID[childID]
				cwr := p.processSession(ctx, childEntry, writeLane)
				cwr.schedulingParentID = OperationalParentID(childEntry.Session)
				cwr.schedulingResolved = true
				extractDoneAtomic.Add(1)
				emitProgress(prog, ProgressEvent{Kind: KindAdvance, Stage: StageExtract, Delta: 1, Total: toProcess, BytesDelta: byteSizes[childEntry.Session.SessionID], Session: childEntry.Session.SessionID})
				staging.Add(ctx, cwr)
				// Enqueue grandchildren (if any).
				queue = append(queue, childrenOf[childID]...)
			}
			// Nil out transcriptData: the arena already holds a copy (via
			// staging.Add → copyToArena). runParallel stores the return value
			// in its results slice, so keeping the heap bytes alive here
			// doubles memory usage for every session until runParallel returns.
			wr.transcriptData = nil
			return wr
		})
		extractDone := int(extractDoneAtomic.Load())
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageExtract, Done: extractDone, Total: toProcess})
		p.recordIndexProfileStage(StageExtract, extractProfileStart, extractDone, toProcess)
		close(workersDone)
	}()

	// Stage 4b: Consumer goroutine — DB INSERT + INDEX coordination.
	// Drains staging, inserts to DB, and streams eligible sessions to INDEX.
	wg.Add(1)
	go func() {
		defer wg.Done()
		dbInsertProfileStart := time.Now()
		defer close(indexCh) // signal INDEX goroutine to stop when consumer exits
		emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageDBInsert, Total: len(toProcessEntries)})
		drainResults = p.drainLoop(ctx, staging, workersDone, indexCh, indexDoneCh, errCh, prog, len(toProcessEntries), writeLane)
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDBInsert, Done: len(drainResults), Total: len(toProcessEntries)})
		p.recordIndexProfileStage(StageDBInsert, dbInsertProfileStart, len(drainResults), len(toProcessEntries))
	}()

	// INDEX goroutine: reads streamed metadata from consumer and indexes each session.
	// Arena data is still valid until parser workers finish reading each drain batch.
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageIndex, Total: len(toProcessEntries)})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(downstreamCh)
		indexProfileStart := time.Now()
		drainIndexed, drainIndexLogEntries, drainRefusedKinds = p.indexLoop(ctx, indexCh, indexDoneCh, prog, IndexOutcomeIndexed, "pipeline", downstreamCh, writeLane)
		p.recordIndexProfileStage(StageIndex, indexProfileStart, len(drainIndexed), len(toProcessEntries))
	}()

	// COMPUTE + ANNOTATE goroutine: starts as soon as INDEX stores one session.
	wg.Add(1)
	go func() {
		defer wg.Done()
		drainDownstream = p.runStreamedDownstream(ctx, downstreamCh, prog, len(toProcessEntries), "pipeline", writeLane)
	}()

	// Controller: wait for all goroutines to complete.
	wg.Wait()
	writeLane.close()
	close(errCh)

	// Collect store errors (last error wins — existing behavior).
	var storeErr error
	for err := range errCh {
		storeErr = err
	}

	// Merge goroutine session results into main result slice.
	sessionResults = append(sessionResults, drainResults...)

	// Stage 4c: maintain stored indexes independently of native discovery.
	// Newly reconciled and older-producer sessions are checked first; the managed
	// inventory also covers missing proofs and failures at an unchanged revision.
	if p.metricsStore != nil {
		contentProfileStart := time.Now()
		emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageContent})
		backfilled, stoppedOnBudget, remaining, backfillErr := p.backfillIncompleteContent(ctx, defaults.OrdinaryHarvestContentBudgetBytes)
		if backfillErr != nil {
			slog.Warn("pipeline: incomplete content recovery", "error", backfillErr)
		}
		p.contentRecoveries = backfilled
		p.contentCaptureStoppedOnBudget = stoppedOnBudget
		p.contentCaptureRemaining = remaining
		// The stage ends short (Done < Total) when the budget stopped it, so the
		// renderer shows the backlog it left; Total is what this run could still
		// have captured.
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageContent, Done: len(backfilled), Total: len(backfilled) + remaining})
		p.recordIndexProfileStage(StageContent, contentProfileStart, len(backfilled), len(backfilled)+remaining)
		staleIDs, staleErr := p.metricsStore.ListStaleIndexSessions(ctx, p.indexerTargets(), p.runStoreScope())
		if staleErr != nil {
			slog.Warn("pipeline: list stale index sessions",
				"error", staleErr,
				"what", "failed to query sessions needing re-indexing",
				"why", "DB query error on sessions table",
				"user_impact", "sessions indexed with older logic will not be auto-upgraded",
				"how_to_fix", "run peasant harvest index --all to force re-index all sessions")
		}
		// Build a set of already-queued session IDs for O(1) lookup.
		queued := make(map[SessionID]bool, len(indexSessions))
		for _, im := range indexSessions {
			queued[im.session.SessionID] = true
		}
		for _, im := range drainIndexed {
			queued[im.session.SessionID] = true
		}
		for _, result := range drainResults {
			if result.NotStored != nil {
				queued[result.SessionID] = true
			}
		}
		// The ordinary index inventory is database-driven only: stale producer
		// revisions, plus the sessions a crash between the two write commits can
		// leave (the repair predicate). Neither reads the tree; each hit reads
		// only its own pair when it is indexed. The two inventories select from
		// the same table and are not disjoint, so the candidates are
		// deduplicated before anything is counted or processed.
		repairIDs := p.repairSessions(ctx)
		candidates := make([]SessionID, 0, len(staleIDs)+len(repairIDs))
		seenCandidates := make(map[SessionID]bool, len(staleIDs)+len(repairIDs))
		for _, inventory := range [][]SessionID{staleIDs, repairIDs} {
			for _, sid := range inventory {
				if seenCandidates[sid] {
					continue
				}
				seenCandidates[sid] = true
				candidates = append(candidates, sid)
			}
		}
		// Every candidate this pass does not index is counted so a stored
		// session can never disappear into the run's unchanged total without a
		// signal. The selection skip is the one the user can act on; the
		// missing-input count names the sessions whose pair and recorded source
		// are both unavailable.
		var selectionSkipped, missingInput int
		// A recovered session is content-repaired, not complete: it still gets
		// the same adapter/indexer evaluation as every other eligible target. An
		// already-current session sees an equal input hash and writes nothing.
		for _, sid := range candidates {
			if queued[sid] {
				continue
			}
			// The session allowlist is the run's ingest scope, and it also gates
			// stored-session maintenance here. Skip an out-of-scope session
			// before reading its pair: the run must not reconstruct or report
			// refusals for a session it was never going to upgrade, and the
			// report names the count instead.
			if !p.includesSession(sid) {
				selectionSkipped++
				continue
			}

			// Reconstruct DiscoveredSession from peasant-sync metadata.
			reconstructed, startMs, transcriptPath, metadataErr := p.reconstructFromMetadata(ctx, sid)
			if metadataErr != nil {
				p.reportMetadataRefusal(string(sid), metadataErr)
				slog.Warn("pipeline: stored metadata refused", "session_id", sid, "error", metadataErr)
				continue // Unsupported is not missing: never bypass through DB source info.
			}
			if reconstructed == nil {
				// Fallback: reconstruct from DB source_path/source_format.
				// This handles sessions (e.g. subagents) that were indexed from
				// the original source but don't have peasant-sync metadata.
				reconstructed, startMs, transcriptPath, metadataErr = p.reconstructFromSourceInfo(ctx, sid)
				if metadataErr != nil {
					p.reportMetadataRefusal(string(sid), metadataErr)
					continue
				}
				if reconstructed == nil {
					missingInput++
					continue
				}
			}
			// An age filter leaves a session out exactly as a session filter does,
			// so it is counted the same way: `harvest --since` must not skip stored
			// maintenance without saying so.
			if !p.withinRunAge(startMs) {
				selectionSkipped++
				continue
			}
			// The pair-repair pass owns a session whose saved pair is missing
			// or damaged: its pair is not a readable index input, and that pass
			// already re-ingested it from native input or reported the
			// unavailable source once. Queueing it here would only read the same
			// unreadable pair and repeat the acquisition failure.
			if p.pairRepairOwned[sid] {
				continue
			}
			queued[sid] = true
			if p.indexTargetNeedsWork(ctx, reindexTarget{session: *reconstructed, startMs: startMs, transcriptPath: transcriptPath}) {
				indexSessions = append(indexSessions, indexedMeta{session: *reconstructed, startMs: startMs, outputTranscriptPath: transcriptPath})
			}
		}
		// A scoped run's inventory is the cohort itself, so "outside this run's
		// selection" describes nothing it could act on; the diagnostic is a
		// full-run report and is not computed for a scoped run. The missing-input
		// count below still names a cohort member whose own upkeep could not run.
		p.reportStaleIndexOutsideSelection(selectionSkipped)
		if missingInput > 0 {
			p.reportDiagnostic(DiagnosticEntry{
				ErrorType:   "stale_index_missing_input",
				Location:    "stored index maintenance",
				Message:     fmt.Sprintf("%d stored session(s) with pending index maintenance have neither a readable managed pair nor a recorded source and were not processed by this run", missingInput),
				Remediation: "Restore each session's managed pair or its recorded native source, then run peasant harvest index to process them.",
			})
		}
	}

	// Heal the FK availability cache of stored independently admitted children
	// whose logical parent this harvest made available. The discovered
	// independent sessions are the reconciliation targets, so an already-stored
	// parent whose earlier reconciliation failed is retried on this harvest
	// without waiting for a new session. A child rewritten this harvest already
	// had its cache decided by the write path and is left alone. Only the cache
	// moves; the children were never re-extracted, relocated or re-selected.
	p.reconcileOrphanParentCaches(ctx, diffResult.Sessions, installedEntries(sessionResults))

	// Roll the commit bindings of subagent sessions up to their parents and
	// back down, so a parent is publishable with a commit its child made. The
	// association ledger carries the binding; stored metadata is not rewritten.
	p.rollUpChildSessionCommits(ctx, sessionResults)

	// Stages 5-9: INDEX, COMPUTE, CLEANUP, REPORT, AUDIT (shared with runReindex).
	return p.indexComputeAndFinalize(ctx, indexSessions, drainIndexed, sessionResults, storeErr, start, append(drainIndexLogEntries, p.contentRecoveryLogEntries()...), IndexOutcomeIndexed, "pipeline", &drainDownstream, drainRefusedKinds)
}

// installedEntries names the sessions whose write path actually installed a
// pair this run. The reverse parent-cache heal must skip those only; a session
// that was queued and settled without a write still needs the heal.
func installedEntries(results []SessionResult) []DiffEntry {
	written := make([]DiffEntry, 0, len(results))
	for i := range results {
		if results[i].Error != nil || results[i].OutputPath == "" {
			continue
		}
		written = append(written, DiffEntry{Session: DiscoveredSession{
			SessionID: results[i].SessionID,
			Harness:   results[i].Harness,
		}})
	}
	return written
}

// contentRecoveryReason labels a stored-content repair in the index log.
// Recovery reuses the reindexed outcome with this reason: no new outcome
// value and no new JSON shape, but the repair is visible and counted.
const contentRecoveryReason = "content recovered from retained input"

// contentRecoveryLogEntries reports this run's completed stored-content
// repairs as index log entries, so a repair a preliminary sweep performed
// does not disappear from the run's reported outcomes.
func (p *Pipeline) contentRecoveryLogEntries() []IndexLogEntry {
	if len(p.contentRecoveries) == 0 {
		return nil
	}
	ids := make([]SessionID, 0, len(p.contentRecoveries))
	for id := range p.contentRecoveries {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	entries := make([]IndexLogEntry, 0, len(ids))
	for _, id := range ids {
		recovery := p.contentRecoveries[id]
		reason := contentRecoveryReason
		entries = append(entries, p.makeIndexLogEntry(indexedMeta{session: recovery.session, outputTranscriptPath: recovery.session.SourcePath.String()}, IndexOutcomeReindexed, recovery.entries, recovery.recoveredAt, &reason, nil))
	}
	return entries
}

// drainLoop is the consumer goroutine for stage 4b (DB INSERT).
//
// It loops until all workers have finished and the staging buffer is empty,
// draining completed workerResults in batches. For each batch it:
//  1. Performs DB INSERT (InsertSessions + UpsertSessionCommits) — best-effort.
//  2. Calls staging.Commit(ids) — marks sessions as DB-committed so their
//     children become eligible for the next Drain (Commit BEFORE Ack is deliberate).
//  3. Streams each indexable session to INDEX with a drain-batch completion token.
//  4. Calls staging.AckBatch(batch) only after INDEX parser workers finish reading
//     every streamed session that belongs to the batch.
//
// Store errors are sent to errCh (buffered); the controller collects them after wg.Wait.
//
// The loop blocks on events instead of polling: the ready signal wakes it when
// a slot is published, workersDone when the producers finish, indexDoneCh when
// the INDEX stage releases a drain batch, and ctx on cancellation. Option B:
// on ctx.Done only the ctx arm is disabled; the loop keeps draining published
// results and returns once the producers return, so a cancelled run keeps the
// same per-session results and Summary.Errors it has today.
func (p *Pipeline) drainLoop(
	ctx context.Context,
	staging *StagingBuffer,
	workersDone <-chan struct{},
	indexCh chan<- streamedIndexWork,
	indexDoneCh <-chan DrainBatch,
	errCh chan<- error,
	prog *ProgressState,
	toProcess int,
	writeLane *storeWriteLane,
) (sessionResults []SessionResult) {
	pendingAckBatches := 0
	ackBatch := func(batch DrainBatch) {
		staging.AckBatch(batch)
		if pendingAckBatches > 0 {
			pendingAckBatches--
		}
	}
	drainReadyAcks := func() {
		for {
			select {
			case batch := <-indexDoneCh:
				ackBatch(batch)
			default:
				return
			}
		}
	}
	sendIndexWork := func(work streamedIndexWork) {
		for {
			select {
			case indexCh <- work:
				return
			case batch := <-indexDoneCh:
				ackBatch(batch)
			}
		}
	}
	waitForPendingAcks := func() {
		for pendingAckBatches > 0 {
			batch := <-indexDoneCh
			ackBatch(batch)
		}
	}

	// ctxArm is set to nil once ctx ends, so the loop stops selecting on it
	// without busy-looping on an already-closed channel (Option B).
	ctxArm := ctx.Done()

	for {
		drainReadyAcks()
		done := isClosed(workersDone) // observed before Drain, as today
		batch := staging.Drain()

		if len(batch.Results) > 0 {
			var batchMetas []indexedMeta
			var committedIDs []SessionID
			var failedIDs []SessionID
			mirrorFailed := p.mirrorDrainedBatch(ctx, batch.Results, writeLane, errCh)
			for index := range batch.Results {
				wr := &batch.Results[index]
				indexReady := wr.result.Error == nil && !mirrorFailed[wr.result.SessionID]
				if indexReady && wr.result.OutputPath != "" && wr.meta != nil {
					batchMetas = append(batchMetas, indexedMeta{
						session:                  sessionFromWorkerResult(*wr),
						startMs:                  wr.startMs,
						outputTranscriptPath:     wr.outputTranscriptPath,
						transcriptData:           wr.transcriptData,
						metadataData:             workerMetadataJSON(wr),
						capturedSource:           wr.capturedSource,
						published:                wr.artifact != nil,
						managedGenerationRefresh: wr.managedGenerationRefresh,
					})
				}
				sessionResults = append(sessionResults, wr.result)
				if wr.meta != nil {
					for _, diagnostic := range wr.meta.Diagnostics.Warnings {
						p.retainSessionDiagnostic(wr.result.SessionID, diagnostic)
					}
				}
				// A failed parent is never marked committed: admitted children
				// of a failed parent drain independently with a nil parent
				// cache instead of waiting on a commit that never lands.
				if wr.result.Error != nil || mirrorFailed[wr.result.SessionID] {
					failedIDs = append(failedIDs, wr.result.SessionID)
				} else {
					committedIDs = append(committedIDs, wr.result.SessionID)
				}
			}

			// Commit BEFORE Ack — unlocks children for next Drain sooner.
			// Failed parents are recorded separately so their admitted
			// children release without falsely claiming a DB commit.
			staging.Commit(committedIDs...)
			staging.MarkFailed(failedIDs...)

			if len(batchMetas) == 0 {
				staging.AckBatch(batch)
			} else {
				batch.Metas = batchMetas
				completion := newIndexBatchCompletion(batch, len(batchMetas))
				pendingAckBatches++
				for _, im := range batchMetas {
					sendIndexWork(streamedIndexWork{meta: im, batch: completion})
				}
			}
			emitAdvance(prog, StageDBInsert, len(batch.Results), toProcess)
			continue
		}

		if done {
			// Workers finished and buffer is empty — release all INDEX-owned arena batches.
			waitForPendingAcks()
			break
		}
		select {
		case <-staging.ready:
			// A slot was published; re-drain.
		case <-workersDone:
			// Producers finished; re-drain, then exit.
		case batch := <-indexDoneCh:
			// INDEX finished a batch. Blocked producers wait on this ack to
			// free arena space, so the drainer must keep receiving it here.
			ackBatch(batch)
		case <-ctxArm:
			// Cancelled. Keep today's accounting: stop selecting on ctx only
			// (a closed ctx.Done would busy-loop), keep draining published
			// results, and return once the producers return.
			ctxArm = nil
			continue
		}
	}
	return sessionResults
}

// isClosed reports whether ch has been closed without consuming a value from a
// still-open channel. It is the non-blocking observation the drain loop uses
// for the producers-done broadcast.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type streamedIndexWork struct {
	meta  indexedMeta
	batch *indexBatchCompletion
}

type streamedDownstreamResult struct {
	Computed         int
	ComputeDone      int
	AnnotateDone     int
	ComputeDuration  time.Duration
	AnnotateDuration time.Duration
	Days             map[string]bool
}

type indexBatchCompletion struct {
	batch     DrainBatch
	remaining atomic.Int64
}

func newIndexBatchCompletion(batch DrainBatch, workItems int) *indexBatchCompletion {
	if workItems < 1 {
		panic("ingest: streamed INDEX batch must have at least one work item")
	}
	completion := &indexBatchCompletion{batch: batch}
	completion.remaining.Store(int64(workItems))
	return completion
}

func (completion *indexBatchCompletion) completeWorkItem() (DrainBatch, bool) {
	if completion == nil {
		return DrainBatch{}, false
	}
	remaining := completion.remaining.Add(-1)
	if remaining < 0 {
		panic("ingest: streamed INDEX batch completion underflow")
	}
	return completion.batch, remaining == 0
}

// indexLoop is the INDEX goroutine for stage 4b.
//
// It reads per-session work from indexCh. Parser workers run with bounded
// parallelism, and the goroutine that consumes parsed results performs all
// SQLite writes serially. A drain batch is signalled on indexDoneCh after every
// parser that can read its arena-backed transcript data has completed.
//
// outcome and logPrefix are forwarded to the writer for log annotation; use
// IndexOutcomeIndexed/"pipeline" for normal ingest.
//
// indexLoop has no panic recovery: crashes are intentional (per design decision).
func (p *Pipeline) indexLoop(
	ctx context.Context,
	indexCh <-chan streamedIndexWork,
	indexDoneCh chan<- DrainBatch,
	prog *ProgressState,
	outcome IndexOutcome,
	logPrefix string,
	downstreamCh chan<- indexedMeta,
	writeLane *storeWriteLane,
) (indexed []indexedMeta, logEntries []IndexLogEntry, refused []RecordKindRefusal) {
	workers := parallelWorkers(p.config)
	if workers < 1 {
		workers = 1
	}
	gate := newStagedBytesGate(p.writeConfig().StagedMemoryBytes)
	parsedCh := make(chan indexParseResult, workers)
	var activeParses atomic.Int64
	var maxActiveParses atomic.Int64
	var parserWG sync.WaitGroup
	parserWG.Add(workers)
	for range workers {
		go func() {
			defer parserWG.Done()
			for work := range indexCh {
				result := p.parseIndexMeta(ctx, work.meta, &activeParses, &maxActiveParses, logPrefix, writeLane)
				result = p.admitNativeResult(ctx, result, gate)
				if batch, complete := work.batch.completeWorkItem(); complete {
					indexDoneCh <- batch
				}
				parsedCh <- result
			}
		}()
	}
	go func() {
		parserWG.Wait()
		close(parsedCh)
	}()

	profileEnabled := p.config.IndexProfiler != nil && p.indexers != nil && p.metricsStore != nil
	profileSessions := []IndexProfileSession(nil)
	profileBatch := IndexProfileBatch{Source: logPrefix, QueueCapacity: cap(indexCh)}
	// The reusable batch buffer is pre-sized to the configured session cap:
	// the drain never holds more than one bounded batch.
	writeCfg := p.writeConfig()
	pending := make([]indexParseResult, 0, writeCfg.BatchSessions)
	flushPending := func(results []indexParseResult) {
		for _, result := range results {
			if result.refusedKind != nil {
				refused = append(refused, *result.refusedKind)
			}
		}
		flush := p.flushIndexParseResultsWithProgress(ctx, results, outcome, logPrefix, writeLane, func() {
			emitAdvance(prog, StageIndex, 1, 0)
		})
		for i, indexedResult := range flush.indexed {
			indexed = append(indexed, indexedResult)
			if flush.logEntries[i].SessionID != "" {
				logEntries = append(logEntries, flush.logEntries[i])
			}
			if indexedResult.indexed && downstreamCh != nil {
				select {
				case downstreamCh <- indexedResult:
				case <-ctx.Done():
				}
			}
		}
		if profileEnabled {
			for _, profileSession := range flush.profileSessions {
				profileBatch.Sessions++
				profileBatch.WorkItems++
				profileBatch.Entries += profileSession.Entries
				profileBatch.Bytes += profileSession.Bytes
				profileBatch.ParseDuration += profileSession.ParseDuration
				profileSessions = append(profileSessions, profileSession)
			}
			profileBatch.WriteDuration += flush.writeDuration
			profileBatch.WriteTxs += flush.writeTxs
			profileBatch.WriteSavepoints += flush.writeSavepoints
			profileBatch.WriteSkipped += flush.writeSkipped
			profileBatch.WriteStats.Add(flush.writeStats)
		}
	}
	drainIndexParseResultsWithGate(parsedCh, pending, writeCfg, flushPending, gate.blocked, p.config.IndexProfiler)
	p.config.IndexProfiler.RecordStagedPeak(gate.Peak())
	if profileEnabled && profileBatch.WorkItems > 0 {
		profileBatch.MaxParseWorkers = int(maxActiveParses.Load())
		p.config.IndexProfiler.Record(profileBatch, profileSessions)
	}
	return indexed, logEntries, refused
}

type indexParseResult struct {
	releaseStaged   func()
	retainedUnknown []RetainedUnknownKindCount
	fullContent     bool
	// partial reports that the strict parser refused the transcript and the
	// tolerant projection was stored instead, as an incomplete capture whose
	// recorded reason is strictRefusal. Previews show it; nothing certifies it.
	partial       bool
	strictRefusal string
	// refusalCode is why the strict parser refused, as the value the selector
	// reads back to decide that re-trying cannot help.
	refusalCode ContentCaptureFailureCode
	// refusedKind names the harness record kind the strict parser refused, so
	// the run report can aggregate refusals by kind. Nil unless the refusal is
	// an unrepresented kind; omissions and corruption leave it unset.
	refusedKind *RecordKindRefusal
	// omissionsRecorded reports that the stored entries account for every
	// record ingest left out, because a placeholder entry stands in each
	// omitted record's position. Such a capture is incomplete but holds the
	// whole session's text, so it is written as FULL content and stays
	// readable, exportable and publishable; a partial capture without that
	// proof is written as the bounded preview it is.
	omissionsRecorded bool
	unknownRecorded   bool
	// assessment is the one final write-selection authority for V1 captures.
	// The flags above remain as parser inputs and diagnostics, but the flush
	// paths derive the store write from this assessment, never from the flags
	// alone. It is valid only when assessmentReady is true.
	assessment      CaptureAssessment
	assessmentReady bool
	im              indexedMeta
	input           *CapturedIndexInput
	output          indexformat.Result
	// bindPublication marks a result that parsed nothing because the stored
	// index already matches the captured input: the flush binds that index to
	// the refreshed metadata capture and writes no entry.
	bindPublication bool
	// generationCandidate carries a validated managed-generation candidate with its
	// captured content when the harness's declared output format is a managed
	// generation. The write path stages and activates it instead of committing
	// a bare entry replacement.
	generationCandidate *GenerationCandidate
	// images is the parse-time image batch. It is installed only after the
	// generation is accepted, or after a format-1 entry write commits. A held,
	// skipped, or rejected attempt drops it.
	images     *imageBatch
	entryCount int
	startedAt  int64
	logEntry   IndexLogEntry
	// managedUnchangedSettleDuration is the time the unchanged settlement of a managed
	// generation spent on the serialized write lane. It is the write half of a
	// result that settled a generation and parsed nothing.
	managedUnchangedSettleDuration time.Duration
	// managedReferenceDuration is the time the install of a context change
	// as a reference spent on the serialized write lane. It is the write
	// half of a result that installed a reference and parsed nothing.
	managedReferenceDuration time.Duration
	parseDuration            time.Duration
	bytes                    int64
}

// permanentRefusalCode names the refusal when this build can never clear it,
// and ContentCaptureNoFailure when it might.
//
// A session whose stored transcript is marked as missing records is refused
// for that reason whatever else the parser would have said, so it is checked
// first: the strict parser stops at the omission before it can reach a record
// it does not represent.
func permanentRefusalCode(session DiscoveredSession, err error) ContentCaptureFailureCode {
	var corruption *captureCorruptionError
	if errors.As(err, &corruption) {
		return ContentCaptureNoFailure
	}
	if session.ContentOmitted {
		return ContentCaptureSourceRecordsOmitted
	}
	var unrepresented *UnrepresentedRecordError
	if errors.As(err, &unrepresented) {
		return ContentCaptureStrictRefused
	}
	return ContentCaptureNoFailure
}

// permanentRefusalDiagnostic tells the user what was stored and what it costs
// them, in the words of the cause. Every cause leaves previews working; they
// differ in what the session may still be used for and in what would fix it.
//
// omissionsRecorded is what tells the two omission cases apart, and it is the
// difference the user feels. When a placeholder entry stands in each omitted
// record's place, the stored entries still describe the whole session: it is
// certified as full content and previews, export AND publication all carry it
// with its placeholder and its partial flag. When the same code is raised with
// nothing standing in the gap, content is simply missing, the capture stays a
// bounded preview, and export and publication stay refused.
func permanentRefusalDiagnostic(sid SessionID, code ContentCaptureFailureCode, omissionsRecorded bool, err error) DiagnosticEntry {
	entry := DiagnosticEntry{
		ErrorType: "content_capture_incomplete", Location: string(sid),
		Message:     fmt.Sprintf("index session %s: the strict parser refused the transcript: %v; the represented entries were stored as an incomplete capture, so previews show them while export and publication stay refused until a complete capture exists", sid, err),
		Remediation: "Regenerate the source with a supported harness version or upgrade Peasant so every record is represented, then rerun harvest index --force.",
	}
	if code != ContentCaptureSourceRecordsOmitted {
		return entry
	}
	if omissionsRecorded {
		// The record is gone, but its place is not: the session is stored
		// whole around a placeholder that names the size, the limit and the
		// line, and everything a complete session can do this session can do
		// too. Saying "publication stays refused" here would send a user to
		// repair a session that is already publishable.
		entry.Message = fmt.Sprintf("index session %s: %v; every other record was stored, with a placeholder entry standing in each omitted record's place, so this session is kept as full content and previews, export and publication all carry it with its placeholder and its partial flag", sid, err)
		entry.Remediation = "Read, export or publish the session as it stands; the placeholder and the partial flag travel with it. To recover the omitted record itself, make it smaller at the source and re-harvest, or re-harvest with a build whose per-record limit is larger; the session's metadata diagnostics name each omitted record, its line and its size."
		return entry
	}
	// Two ingest diagnostics raise this code with nothing standing in the
	// gap and each has its own remedy: upgrade for a part type this build
	// cannot render, or accept that the native source never had the missing
	// parent. Which one happened is recorded in the session's metadata, so
	// this points there instead of naming a cause it cannot tell apart, and
	// it must not contradict what the message already tells the user to do.
	entry.Remediation = "Ingest omitted source records from this transcript, so re-harvesting the same source omits them again. The session's metadata diagnostics name each omitted record and what fixes it; act on those, or accept the stored preview."
	return entry
}

// ExceedsWriteBudget reports whether the pending write batch must be flushed
// BEFORE the next parsed result joins it. It is the one splitter: the single
// home of the count and byte terms, exported so every grouping site can ask
// it — including the store-side staging and activation lanes and the
// migration's body sub-transactions (design section 0.5), which must not
// re-implement these terms.
//
// Two sites in this package group parsed results into SQLite writes: the
// streaming drain that every session takes on an ordinary harvest and on a
// reindex, and indexBatch, which groups the stale-session waves. Both bound
// the same thing for the same reason, so they ask the same question here
// rather than each spelling it out: a batch stops at the configured session
// cap, and a non-empty batch stops before its full strings would exceed the
// configured byte cap.
//
// A single result larger than the whole budget is still written, alone: the
// batch it would join is flushed first, and the empty-batch term then admits
// it. Refusing it instead would lose the session.
func ExceedsWriteBudget(cfg WriteConfig, pendingCount int, pendingBytes, nextBytes int64, sessionCaps ...int) bool {
	cap := cfg.BatchSessions
	if len(sessionCaps) > 0 {
		cap = sessionCaps[0]
	}
	if pendingCount >= cap {
		return true
	}
	return pendingCount > 0 && pendingBytes+nextBytes > cfg.BatchBytes
}

// drainIndexParseResults groups everything the parsers produce into write
// batches and hands each batch to flush, in order, until the channel closes.
//
// It takes results one at a time and then absorbs whatever else has already
// arrived, so a burst of small sessions becomes one write rather than many.
// The batch it accumulates is bounded by ExceedsWriteBudget, which is the
// memory bound on the primary harvest path: without it a long run of large
// transcripts is held in full, in memory, until the parsers stop.
//
// pending is the caller's reusable buffer; it is cleared before return.
func drainIndexParseResults(parsedCh <-chan indexParseResult, pending []indexParseResult, cfg WriteConfig, flush func([]indexParseResult)) {
	drainIndexParseResultsWithGate(parsedCh, pending, cfg, flush, nil)
}

func indexResultWriteBytes(result indexformat.Result) int64 {
	if v1, ok := result.(indexformat.V1); ok {
		return fullEntryWriteBytes(v1.Entries)
	}
	if v2, ok := result.(indexformat.V2); ok {
		return generationCandidateWriteBytes(&GenerationCandidate{Result: v2})
	}
	return 0
}

func indexParseWriteBytes(result indexParseResult) int64 {
	if result.generationCandidate != nil {
		return generationCandidateWriteBytes(result.generationCandidate)
	}
	return indexResultWriteBytes(result.output)
}

// indexBatch parses a batch, then serializes SQLite writes through one goroutine.
func (p *Pipeline) indexBatch(ctx context.Context, metas []indexedMeta, outcome IndexOutcome, logPrefix string, progress ...func(indexedMeta)) ([]indexedMeta, []IndexLogEntry, []RecordKindRefusal) {
	indexed := make([]indexedMeta, 0, len(metas))
	logs := make([]IndexLogEntry, 0, len(metas))
	var refused []RecordKindRefusal
	if len(metas) == 0 {
		return indexed, logs, refused
	}
	if p.indexers == nil || p.metricsStore == nil {
		for _, im := range metas {
			indexed = append(indexed, indexedMeta{session: im.session, startMs: im.startMs})
			logs = append(logs, IndexLogEntry{})
		}
		return indexed, logs, refused
	}

	var activeParses atomic.Int64
	var maxActiveParses atomic.Int64

	workers := max(1, parallelWorkers(p.config))
	// Retain at most one bounded parser wave, not every full session in a
	// reindex invocation. The wave is capped by the configured session cap,
	// and the writer further splits each wave by full bytes.
	writeCfg := p.writeConfig()
	gate := newStagedBytesGate(writeCfg.StagedMemoryBytes)
	profileSessions := make([]IndexProfileSession, 0, len(metas))
	profileBatch := IndexProfileBatch{Source: logPrefix, Sessions: len(metas), WorkItems: len(metas)}
	pending := make([]indexParseResult, 0, writeCfg.BatchSessions)
	flushPending := func() {
		if len(pending) == 0 {
			return
		}
		flush := p.flushIndexParseResults(ctx, pending, outcome, logPrefix, nil)
		indexed = append(indexed, flush.indexed...)
		logs = append(logs, flush.logEntries...)
		for _, result := range pending {
			if result.refusedKind != nil {
				refused = append(refused, *result.refusedKind)
			}
			if len(progress) > 0 && progress[0] != nil {
				progress[0](result.im)
			}
		}
		for _, profileSession := range flush.profileSessions {
			profileBatch.Entries += profileSession.Entries
			profileBatch.Bytes += profileSession.Bytes
			profileBatch.ParseDuration += profileSession.ParseDuration
			profileSessions = append(profileSessions, profileSession)
		}
		profileBatch.WriteDuration += flush.writeDuration
		profileBatch.WriteTxs += flush.writeTxs
		profileBatch.WriteSavepoints += flush.writeSavepoints
		profileBatch.WriteSkipped += flush.writeSkipped
		profileBatch.WriteStats.Add(flush.writeStats)
		clear(pending)
		pending = pending[:0]
	}
	parsed := make(chan indexParseResult, workers)
	work := make(chan indexedMeta)
	var parsers sync.WaitGroup
	for range workers {
		parsers.Add(1)
		go func() {
			defer parsers.Done()
			for im := range work {
				result := p.parseIndexMeta(ctx, im, &activeParses, &maxActiveParses, logPrefix, nil)
				parsed <- p.admitNativeResult(ctx, result, gate)
			}
		}()
	}
	go func() {
		for _, im := range metas {
			work <- im
		}
		close(work)
		parsers.Wait()
		close(parsed)
	}()
	drainIndexParseResultsWithGate(parsed, pending, writeCfg, func(batch []indexParseResult) {
		pending = batch
		flushPending()
	}, gate.blocked, p.config.IndexProfiler)
	p.config.IndexProfiler.RecordStagedPeak(gate.Peak())
	profileBatch.MaxParseWorkers = int(maxActiveParses.Load())
	p.config.IndexProfiler.Record(profileBatch, profileSessions)
	return indexed, logs, refused
}

func (p *Pipeline) parseIndexMeta(ctx context.Context, im indexedMeta, activeParses *atomic.Int64, maxActiveParses *atomic.Int64, logPrefix string, writeLane *storeWriteLane) (result indexParseResult) {
	result = indexParseResult{im: im, startedAt: time.Now().UnixMilli(), bytes: p.indexProfileBytes(im)}
	defer func() {
		result.im.transcriptData = nil
		if im.capturedSource != nil {
			// Staging slots outlive parsing. Drop the detached source tree now,
			// not at the end of a potentially large ingest run.
			im.capturedSource.release()
			result.im.capturedSource = nil
		}
	}()
	if p.indexers == nil || p.metricsStore == nil {
		return result
	}
	if err := p.checkStoredMetadataVersion(ctx, im.session.SessionID); err != nil {
		p.reportMetadataRefusal(string(im.session.SessionID), err)
		slog.Warn(logPrefix+": stored metadata refused", "session_id", im.session.SessionID, "error", err)
		errMsg := err.Error()
		result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeError, 0, result.startedAt, nil, &errMsg)
		return result
	}
	indexer, ok := p.indexers[im.session.Harness]
	if !ok {
		reason := "no indexer for provider"
		result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
		return result
	}

	active := activeParses.Add(1)
	if sourceIndexer, ok := indexer.(*OpenCodeIndexer); ok && im.capturedSource != nil {
		capturedIndexer := *sourceIndexer
		capturedIndexer.fs = im.capturedSource
		indexer = &capturedIndexer
	}
	recordIndexProfileMax(maxActiveParses, active)
	parseStart := time.Now()
	input, err := p.captureIndexInput(ctx, im, indexer)
	if errors.Is(err, errOnlyOriginal) {
		activeParses.Add(-1)
		reason := err.Error()
		result.bytes = 0
		result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
		return result
	}
	defer func() {
		if input != nil {
			input.openCodeSnapshot = nil
		}
	}()
	var output indexformat.Result
	parsed := false
	// The effective declared format follows the session's own captured layout:
	// a session whose native snapshot this build cannot read keeps the stored
	// baseline format and is served by the ordinary adapter refresh, even when
	// the harness target is the managed-generation override.
	declaredSession := im.session
	if input != nil {
		declaredSession = input.session
	}
	declared := p.sessionVersionTarget(declaredSession).IndexVersion
	if err == nil {
		result.input = input
		// The write binds the index to the current metadata capture when the
		// input is one the capture vouches for; otherwise the caller's
		// revision stands, and a stored fallback's is unbound, so a tree
		// re-read without byte proof holds publication instead of certifying it.
		if input.bindsPublication() {
			result.im.captureRevision = input.expected.PublicationCaptureRevision
		}
		// A managed generation on the adapter-behind / adapter-stamp-absent
		// lane settles without a transcript parse when the store proves the
		// captured input reproduces the active generation. The proof runs after
		// the pair install and the managed mirror (the index input's expected
		// state was captured after both); the settle runs on the same
		// serialized write lane as every other store write. A failed proof, a
		// proof error, or a refused settle parses; the store keeps the old
		// generation active until that parse commits.
		forceParse := false
		_, canProve := p.metricsStore.(ManagedGenerationUnchangedProver)
		if input.managedGenerationRefresh && canProve && input.metadata != nil && input.expected != nil && p.supportsManagedGenerationRefresh(input.session.Harness) {
			// Once the proof is attempted the session parses, unless the
			// proof holds or a context mismatch is validated and settled.
			forceParse = true
		}
		// Settlement cannot accept a different indexer revision. Keep the
		// parse mandatory, but do not ask the store to prove a snapshot it
		// cannot settle. Adapter-only refreshes still take the proof path.
		if forceParse && input.expected.IndexerVersion == p.sessionVersionTarget(input.session).IndexerVersion {
			requiresValidation := !p.adapterSupportsStoredExtraction(input.session.Harness)
			proofStart := time.Now()
			proof, proofErr := p.proveManagedGenerationUnchanged(ctx, input)
			originallyProven := proofErr == nil && proof.Proven
			if requiresValidation && originallyProven {
				// Cheap stored-digest proof never settles a native-only source
				// whose projection is lossy; downgrade before telemetry/logging so
				// StageRefreshProof records Done=0 and output_preserving_proof_failed
				// always carries a non-empty mismatch if validation later falls through.
				proof.Proven = false
				if proof.Mismatch == UnchangedMismatchNone {
					proof.Mismatch = UnchangedNotProvenMetadata
				}
			}
			proven := 0
			if proofErr == nil && proof.Proven {
				proven = 1
			}
			p.config.IndexProfiler.RecordStage(StageRefreshProof, time.Since(proofStart), proven, 1)
			slog.Info(logPrefix+": refresh proof", "session_id", im.session.SessionID, "proven", proof.Proven, "mismatch", proof.Mismatch, "error", proofErr)
			var validated *ValidatedContext
			needsValidation := proofErr == nil && ((!proof.Proven && proof.Mismatch.IsContext()) || (requiresValidation && originallyProven))
			if needsValidation {
				var validation ManagedGenerationValidationResult
				var compared *GenerationMetadataCandidate
				validation, validated, compared = p.validateRefresh(ctx, input, indexer)
				switch validation.Outcome {
				case ValidationProven:
					proof.Proven = true
					proof.Mismatch = UnchangedMismatchNone
				case ValidationNotProven:
					proof.Mismatch = validation.Mismatch
				}
				// Every term but the context held and the context differs:
				// install the new context as a generation that references the
				// stored parse. Any refusal or error parses below.
				if validation.Outcome == ValidationNotProven && validation.Mismatch.IsContext() {
					if installed, duration := p.referenceManagedGeneration(ctx, input, writeLane, compared); installed {
						reason := indexManagedReferenceReason
						result.managedReferenceDuration = duration
						result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
						result.bytes = 0
						input.transcript, input.tree = nil, nil
						activeParses.Add(-1)
						return result
					}
				}
			}
			if proofErr == nil && !proof.Proven && p.adapterDeclaresOutputPreserving(input.session.Harness) {
				p.reportDiagnostic(DiagnosticEntry{
					ErrorType:   "output_preserving_proof_failed",
					Location:    string(input.session.SessionID),
					Message:     fmt.Sprintf("the %s producer declared output-preserving but its unchanged proof was not proven (%s); the transcript will be parsed", input.session.Harness, proof.Mismatch),
					Remediation: "Review the producer declaration and proof mismatch before relying on an unchanged-output optimization.",
				})
			}
			if proofErr == nil && proof.Proven {
				_, duration, settleErr := p.settleManagedGenerationUnchanged(ctx, input, writeLane, validated)
				if settleErr == nil {
					// Preserve the historical index-log reason for report continuity.
					reason := indexManagedRefreshReason + " (unchanged)"
					result.managedUnchangedSettleDuration = duration
					result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
					result.bytes = 0
					input.transcript, input.tree = nil, nil
					activeParses.Add(-1)
					return result
				}
				slog.Warn(logPrefix+": unchanged generation settlement refused", "session_id", im.session.SessionID, "error", settleErr)
			}
		}
		if !forceParse && p.capturedInputBindsWithoutReparse(input) {
			// The rule "bind without a re-parse" holds: the flush binds the
			// stored index to the refreshed metadata capture in one
			// constant-size write.
			result.bindPublication = true
			reason := indexBindWithoutReparseReason
			result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
		} else if forceParse || p.capturedInputNeedsWork(input) {
			parsed = true
			// A harness whose declared output format is a managed generation is
			// produced through its GenerationBuilder, which carries the captured
			// bytes and prior evidence the activation stages. Only the strict
			// format-1 path keeps the stored parser dispatch.
			//
			// An indexer that declares a managed format without implementing the
			// builder keeps the versioned exit below: that combination is a REAL
			// driver, not a refusal. A registered harness that declares format 2
			// without a builder adopts the format through its own versioned result
			// exit; the format-mismatch guard further down remains the backstop.
			// Wrappers that embed a builder-bearing indexer promote the builder
			// surface silently and change this dispatch, so a wrapper owns its
			// optional surfaces explicitly.
			usedGenerationCandidate := false
			// Images are staged on the parse, not written. They are saved just
			// before the transcript that shows them.
			stagedImages := &imageBatch{}
			result.images = stagedImages
			ctx = withImageStaging(ctx, stagedImages)
			if declared != strictIndexFormat {
				candidate, builder, candidateErr := p.buildGenerationCandidate(ctx, input, indexer)
				if builder {
					usedGenerationCandidate = true
					if candidateErr != nil {
						err = candidateErr
					} else {
						candidateCopy := candidate
						result.generationCandidate = &candidateCopy
						output = candidate.Result
					}
				}
			}
			if !usedGenerationCandidate {
				output, err = parseCapturedIndexInput(ctx, indexer, input, declared)
			}
			// A refusal NOTHING ABOUT THIS BUILD CAN LIFT is not an empty store:
			// the represented entries are stored as an incomplete capture, the
			// refusal is recorded with the capture and reported once, and
			// previews show what was stored. A malformed transcript stays a
			// visible error.
			//
			// Two causes qualify. The strict parser met a well-formed record this
			// build does not represent; or the stored transcript is KNOWN to be
			// missing records, because ingest removed a source record over the
			// per-record limit before writing the artifact. Re-reading either one
			// gives the same answer, and re-harvesting the same source omits the
			// same record again.
			//
			// What the session may still do depends on whether the gap is
			// accounted for. A record ingest left out leaves a PLACEHOLDER entry
			// in its place, so the stored entries still describe the whole
			// session: that capture is certified as full content and export and
			// publication carry it with its partial flag. Every other refusal
			// stores a bounded preview, and export and publication stay refused
			// until a complete capture exists.
			_, strict := indexer.(AuthoritativeTranscriptIndexer)
			canRetryTolerantly := err != nil && strict && declared == strictIndexFormat
			if canRetryTolerantly && ctx.Err() == nil {
				if code := permanentRefusalCode(im.session, err); code != ContentCaptureNoFailure {
					if tolerant, tolerantErr := input.ParseTolerant(ctx, indexer); tolerantErr == nil {
						result.partial, result.strictRefusal, result.refusalCode = true, err.Error(), code
						if code == ContentCaptureStrictRefused {
							var unrepresented *UnrepresentedRecordError
							if errors.As(err, &unrepresented) {
								result.refusedKind = &RecordKindRefusal{Harness: unrepresented.Harness, Kind: unrepresented.Kind}
							}
						}
						// A session whose only gap is an omitted source record
						// carries a placeholder entry in that record's place,
						// so the tolerant projection still describes the whole
						// session and is stored as full content. The same code
						// raised WITHOUT a placeholder (an OpenCode part this
						// build cannot render, an orphan graph part) leaves
						// content simply missing and stays a preview.
						result.omissionsRecorded = code == ContentCaptureSourceRecordsOmitted && outputRecordsItsOmissions(tolerant)
						p.reportSessionDiagnostic(im.session.SessionID, permanentRefusalDiagnostic(im.session.SessionID, code, result.omissionsRecorded, err))
						output, err = tolerant, nil
					}
				}
			}
		} else {
			reason := "stored index already matches captured input and current producer"
			result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
		}
		input.transcript, input.tree = nil, nil
	}
	// Full local evidence needs valid payloads and capture-assigned coordinates.
	// Public byte/depth budgets are checked later, at export/publication only.
	if err == nil && parsed {
		if v1, ok := output.(indexformat.V1); ok {
			if outputRecordsItsOmissions(output) {
				result.partial, result.omissionsRecorded = true, true
				result.refusalCode = ContentCaptureSourceRecordsOmitted
				result.strictRefusal = "oversized source records were omitted with positional placeholders"
			}
			var unknown []RetainedUnknown
			unknown, err = retainedUnknownEntries(v1.Entries)
			if err == nil && len(unknown) > 0 {
				result.retainedUnknown = retainedUnknownCounts(unknown)
				result.partial = true
				if result.refusalCode == ContentCaptureSourceRecordsOmitted && result.omissionsRecorded {
					// Mixed accounted case: the omission placeholders and the
					// retained unknown evidence are both present. Preserve
					// both facts internally with all counts; the stored code
					// stays the existing omission code. Never overwrite one
					// reason to erase the other.
					if projected, projectErr := CollectRetainedUnknown(v1.Entries, im.session.Harness); projectErr == nil && len(projected) == len(unknown) {
						result.unknownRecorded = true
						result.strictRefusal = "oversized source records were omitted with positional placeholders; uninterpreted source data was retained with complete payload and source coordinates; interpretation is partial and outbound transfer limits apply"
					} else {
						result.strictRefusal += "; surviving unknown source data was retained privately, but its coordinates do not validate"
					}
				} else if result.refusalCode == ContentCaptureSourceRecordsOmitted && !result.omissionsRecorded {
					result.strictRefusal += "; surviving unknown source data was retained privately, but the earlier source omission remains unaccounted"
				} else {
					result.refusalCode = ContentCaptureUnknownDataRetained
					result.strictRefusal = "uninterpreted source data was retained locally; export and publication require an outbound evidence projection"
					if projected, projectErr := CollectRetainedUnknown(v1.Entries, im.session.Harness); projectErr == nil && len(projected) == len(unknown) {
						result.unknownRecorded = true
						result.strictRefusal = "uninterpreted source data was retained with complete payload and source coordinates; interpretation is partial and outbound transfer limits apply"
					}
				}
			}
		}
	}
	// Only the strict format-1 capture path certifies complete content. A
	// declared non-strict format is stored as declared, never as a full capture.
	_, authoritative := indexer.(AuthoritativeTranscriptIndexer)
	strictCompleteParse := err == nil && parsed && declared == strictIndexFormat
	result.fullContent = authoritative && strictCompleteParse && !result.partial
	// One final write decision owns V1 admission. The flags above remain as
	// parser inputs and diagnostics, but the flush paths derive the store
	// write from this assessment. An assessment error refuses the candidate
	// before any counting or persistence: no parse failure becomes successful
	// retained accounting.
	if err == nil && parsed {
		// The assessment certifies only parses by a certifying parser. A
		// successful parse by a non-authoritative indexer is stored through
		// the flag-derived capture below (uncertified preview, no refusal
		// code): assessing it would stamp a strict refusal no strict parser
		// ever raised, and the settled-refusal selector would then treat the
		// session as permanently resolved and skip the worker re-read that
		// heals parent-cache moves and changed-pair mirrors on later
		// harvests. Genuine refusals still flow through the assessment via
		// their Unaccounted flag and validated evidence.
		if _, isV1 := output.(indexformat.V1); isV1 && result.generationCandidate == nil && authoritative {
			strictAuthoritative := authoritative && declared == strictIndexFormat
			if assessment, assessErr := AssessCapture(V1CaptureFacts(
				im.session.Harness, output, strictAuthoritative, im.session.ContentOmitted,
			)); assessErr != nil {
				err = assessErr
			} else {
				result.assessment = assessment
				result.assessmentReady = true
				// Candidate counts come only from validated selected evidence.
				// They stay candidates until the store outcome confirms commit.
				result.retainedUnknown = assessment.CandidateCounts()
			}
		}
	}
	result.parseDuration = time.Since(parseStart)
	activeParses.Add(-1)
	if err == nil && parsed {
		var version int
		version, err = indexformat.VersionOf(output)
		if err == nil && version != declared {
			err = fmt.Errorf("indexer result format %d does not match declared format %d for harness %s; no entries were replaced; correct the indexer declaration or concrete output", version, declared, im.session.Harness)
		}
	}
	if err != nil {
		var empty *unverifiedEmptyIndexError
		if errors.As(err, &empty) {
			p.reportSessionDiagnostic(im.session.SessionID, DiagnosticEntry{ErrorType: "index_empty_unverified", Location: string(im.session.SessionID), Message: empty.Error(), Remediation: "Restore readable source records, or use an indexer that verifies completed-empty input, and retry harvest."})
			reason := empty.Error()
			result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
			return result
		}
		slog.Warn(logPrefix+": index transcript", "session_id", im.session.SessionID, "error", err)
		// A refusal about the source bytes is reported once. The audit row still
		// records every attempt, and the parse still runs every harvest, so a
		// repaired source is seen; only the user-facing repeat settles.
		if cause, ok := sourceUnavailableCause(err); !ok || p.settleUnavailableSource(ctx, im.session.SessionID, SourceLaneIndex, cause, writeLane, StageIndex) {
			p.reportIndexRefusal(im.session.SessionID, err)
		}
		errMsg := err.Error()
		result.logEntry = p.makeIndexLogEntry(im, IndexOutcomeError, 0, result.startedAt, nil, &errMsg)
		if DiskFull(err) {
			result.logEntry.StoreErr = err
		}
		return result
	}
	result.output = output
	if v1, ok := output.(indexformat.V1); ok {
		result.entryCount = len(v1.Entries)
	}
	return result
}

// indexBindWithoutReparseReason is the index-log reason of a session settled
// by the rule "bind without a re-parse" (capturedInputBindsWithoutReparse).
const indexBindWithoutReparseReason = "stored index already matches captured input and current producer; bound to the refreshed metadata capture"

// indexManagedRefreshReason is the index-log reason of a managed generation
// settled by the unchanged proof. The disposition the store reported is
// appended. Its wording is kept deliberately, from when a metadata copy could
// also settle a session, so run reports stay comparable across builds.
const indexManagedRefreshReason = "stored index already matches captured input; refreshed the managed generation metadata without a parse"

// bindPublicationIndex performs the bind-only index write the rule "bind
// without a re-parse" (capturedInputBindsWithoutReparse) selected. It
// re-checks that the saved pair is still the one the input was captured from,
// then binds through the writer lane. A refused bind is reported as an index
// error and changes nothing: the session stays unbound and the next harvest
// selects it again.
func (p *Pipeline) bindPublicationIndex(ctx context.Context, result indexParseResult, logPrefix string, writeLane *storeWriteLane) (IndexLogEntry, time.Duration) {
	start := time.Now()
	sid := result.im.session.SessionID
	err := ctx.Err()
	binder, ok := p.metricsStore.(PublicationIndexBinder)
	if err == nil && (!ok || result.input == nil) {
		err = fmt.Errorf("%s: bind the index of session %s to its refreshed metadata capture: the store cannot bind without a parse or the captured input is gone; where: ingest.Pipeline.bindPublicationIndex, at the index write; impact: no row changed and the session stays unbound; fix: rerun harvest so the ordinary index path settles it", logPrefix, sid)
	}
	if err == nil {
		// Only an input the capture vouches for is bound to it; any other is
		// settled without a binding, as the ordinary write would leave it.
		revision := int64(0)
		if result.input.bindsPublication() {
			revision = result.input.expected.PublicationCaptureRevision
		}
		err = p.withCurrentIndexInput(ctx, result.input, func() error {
			var bindErr error
			p.runStoreWrite(writeLane, StageIndex, func() {
				bindErr = binder.BindPublicationIndex(ctx, PublicationIndexBind{
					SessionID:        sid,
					ExpectedState:    result.input.expected,
					IndexedInputHash: result.input.inputHash,
					CaptureRevision:  revision,
					IndexedAtMs:      time.Now().UnixMilli(),
				})
			})
			return bindErr
		})
	}
	if err == nil {
		return result.logEntry, time.Since(start)
	}
	slog.Warn(logPrefix+": bind index to metadata capture", "session_id", sid, "error", err)
	errMsg := err.Error()
	logEntry := p.makeIndexLogEntry(result.im, IndexOutcomeError, 0, result.startedAt, nil, &errMsg)
	logEntry.StoreErr = err
	return logEntry, time.Since(start)
}

type indexWriteFlush struct {
	indexed         []indexedMeta
	logEntries      []IndexLogEntry
	profileSessions []IndexProfileSession
	writeDuration   time.Duration
	writeTxs        int
	writeSavepoints int
	writeSkipped    int
	writeStats      SessionEntryWriteStats
}

func (p *Pipeline) flushIndexParseResults(ctx context.Context, results []indexParseResult, outcome IndexOutcome, logPrefix string, writeLane *storeWriteLane) indexWriteFlush {
	return p.flushIndexParseResultsWithProgress(ctx, results, outcome, logPrefix, writeLane, nil)
}

// flushIndexParseResultsWithProgress is flushIndexParseResults with an
// optional per-result callback. emit runs exactly once for every result
// position. Generation candidates emit as soon as their own commit completes, not
// when the whole batch does, so progress keeps moving while a slow candidate
// is still preparing. Other result kinds carry no such promise: they may emit
// only after the managed-generation candidates in the same batch drain.
func (p *Pipeline) flushIndexParseResultsWithProgress(ctx context.Context, results []indexParseResult, outcome IndexOutcome, logPrefix string, writeLane *storeWriteLane, emit func()) indexWriteFlush {
	batchStore, ok := p.metricsStore.(SessionEntryBatchStore)
	var flush indexWriteFlush
	if !ok || len(results) == 0 {
		flush = p.flushIndexParseResultsOneByOne(ctx, results, outcome, logPrefix, writeLane, emit)
	} else {
		flush = p.flushIndexParseResultsBatch(ctx, results, batchStore, outcome, logPrefix, writeLane, emit)
	}
	flush.attachTimings()
	return flush
}

// attachTimings copies each attempt's measured parse time, write time and
// parsed bytes onto its index_log entry. An attempt that neither parsed nor
// wrote keeps nil: not measured.
func (flush *indexWriteFlush) attachTimings() {
	for i := range flush.logEntries {
		if i >= len(flush.profileSessions) || flush.logEntries[i].SessionID == "" {
			continue
		}
		profile := flush.profileSessions[i]
		if profile.ParseDuration <= 0 && profile.WriteDuration <= 0 {
			continue
		}
		flush.logEntries[i].ParseDuration = &profile.ParseDuration
		flush.logEntries[i].WriteDuration = &profile.WriteDuration
		flush.logEntries[i].Bytes = &profile.Bytes
	}
}

func (p *Pipeline) flushIndexParseResultsOneByOne(ctx context.Context, results []indexParseResult, outcome IndexOutcome, logPrefix string, writeLane *storeWriteLane, emit func()) indexWriteFlush {
	flush := indexWriteFlush{
		indexed:         make([]indexedMeta, 0, len(results)),
		logEntries:      make([]IndexLogEntry, 0, len(results)),
		profileSessions: make([]IndexProfileSession, 0, len(results)),
	}
	for _, result := range results {
		if result.bindPublication {
			result.logEntry, _ = p.bindPublicationIndex(ctx, result, logPrefix, writeLane)
		}
		indexedMeta, logEntry, profileSession := p.writeIndexParseResult(ctx, result, outcome, logPrefix, writeLane)
		if result.releaseStaged != nil {
			result.releaseStaged()
		}
		flush.indexed = append(flush.indexed, indexedMeta)
		flush.logEntries = append(flush.logEntries, logEntry)
		flush.profileSessions = append(flush.profileSessions, profileSession)
		flush.writeDuration += profileSession.WriteDuration
		if emit != nil {
			emit()
		}
	}
	return flush
}

func (p *Pipeline) flushIndexParseResultsBatch(ctx context.Context, results []indexParseResult, batchStore SessionEntryBatchStore, outcome IndexOutcome, logPrefix string, writeLane *storeWriteLane, emit func()) indexWriteFlush {
	flush := indexWriteFlush{
		indexed:         make([]indexedMeta, len(results)),
		logEntries:      make([]IndexLogEntry, len(results)),
		profileSessions: make([]IndexProfileSession, len(results)),
	}
	// record is the single place a result's final outcome is stored, and it
	// emits the result's one progress advance, so no branch can store an
	// outcome without reporting it.
	record := func(position int, indexed indexedMeta, logEntry IndexLogEntry, profileSession IndexProfileSession) {
		if results[position].releaseStaged != nil {
			results[position].releaseStaged()
		}
		flush.indexed[position] = indexed
		flush.logEntries[position] = logEntry
		flush.profileSessions[position] = profileSession
		if emit != nil {
			emit()
		}
	}
	writes := make([]SessionEntryWrite, 0, len(results))
	writePositions := make([]int, 0, len(results))
	// imageErrs says, beside each write, why its images were not saved.
	imageErrs := make([]error, 0, len(results))
	nativePositions := make([]int, 0)
	nowMs := time.Now().UnixMilli()
	for i, result := range results {
		if result.bindPublication {
			logEntry, bindDuration := p.bindPublicationIndex(ctx, result, logPrefix, writeLane)
			flush.writeDuration += bindDuration
			record(i, indexedMeta{session: result.im.session, startMs: result.im.startMs}, logEntry, p.makeIndexProfileSession(result, logEntry, bindDuration))
			continue
		}
		if result.output == nil || p.metricsStore == nil {
			record(i, indexedMeta{session: result.im.session, startMs: result.im.startMs}, result.logEntry, p.makeIndexProfileSession(result, result.logEntry, result.managedUnchangedSettleDuration+result.managedReferenceDuration))
			continue
		}
		if result.generationCandidate != nil {
			// Managed generations stage and activate their own files and rows;
			// they never travel through the entry-replacement batch.
			nativePositions = append(nativePositions, i)
			continue
		}
		if result.input == nil {
			// Parsed output without its captured input has no expected state
			// and no input identity to prove. Refuse to stamp it: an error
			// outcome is visible; a fabricated empty capture would not be.
			err := fmt.Errorf("%s: session %s produced parsed output without a captured input, so the store cannot verify what was parsed; the stored index was preserved; capture the input through the ordinary index path and retry", logPrefix, result.im.session.SessionID)
			p.reportIndexRefusal(result.im.session.SessionID, err)
			errMsg := err.Error()
			logEntry := p.makeIndexLogEntry(result.im, IndexOutcomeError, 0, result.startedAt, nil, &errMsg)
			record(i, indexedMeta{session: result.im.session, startMs: result.im.startMs}, logEntry, p.makeIndexProfileSession(result, logEntry, 0))
			continue
		}
		capture := SessionContentCaptureWrite{}
		// requireFullContent selects the store's full-content path. It is the
		// certified-complete case AND the one incompleteness that still holds
		// every entry, because a bounded preview may never be read whole,
		// exported or published, and an omitted-records session must be.
		// The assessment is the one final write decision for V1 captures;
		// the flags above remain as parser inputs and diagnostics.
		requireFullContent := result.fullContent
		if result.assessmentReady {
			assessed, assessErr := result.assessment.ContentCapture(contentAuthorityFor(result), result.im.session.TranscriptOrigin, nowMs)
			if assessErr != nil {
				err := fmt.Errorf("%s: session %s assessment refused the store write; the stored index was preserved: %w", logPrefix, result.im.session.SessionID, assessErr)
				p.reportIndexRefusal(result.im.session.SessionID, err)
				errMsg := err.Error()
				logEntry := p.makeIndexLogEntry(result.im, IndexOutcomeError, 0, result.startedAt, nil, &errMsg)
				record(i, indexedMeta{session: result.im.session, startMs: result.im.startMs}, logEntry, p.makeIndexProfileSession(result, logEntry, 0))
				continue
			}
			capture = assessed
			requireFullContent = assessed.CaptureFormat == ContentCaptureFormatFull
		} else if result.fullContent {
			capture = SessionContentCaptureWrite{Status: ContentCaptureComplete, SourceAuthority: contentAuthorityFor(result), TranscriptOrigin: result.im.session.TranscriptOrigin, CaptureFormat: ContentCaptureFormatFull, CapturedAtMs: nowMs}
		} else if result.partial {
			format := ContentCaptureFormatPreviewOnly
			if result.omissionsRecorded || result.unknownRecorded {
				format = ContentCaptureFormatFull
				requireFullContent = true
			}
			capture = SessionContentCaptureWrite{Status: ContentCaptureIncomplete, SourceAuthority: contentAuthorityFor(result), TranscriptOrigin: result.im.session.TranscriptOrigin, CaptureFormat: format, CapturedAtMs: nowMs, FailureCode: result.refusalCode, FailureMessage: result.strictRefusal}
		}
		// The pair identity this parse consumed. It establishes the stored
		// artifact identity only when the captured state has none: a row that
		// predates the artifact-hash column would otherwise refuse before
		// parsing forever (no identity to check the pair against). A stored
		// identity was already checked by captureIndexInput and is never
		// overwritten here; live pair changes belong to the mirror.
		var artifactIdentity *string
		if result.input.expected != nil && result.input.expected.ArtifactHash == nil {
			identity := result.input.artifactHash
			artifactIdentity = &identity
		}
		target := p.sessionVersionTarget(result.input.session)
		// Operator-initiated rebuilds (harvest index --force, Reindex) carry
		// explicit intent through the last-good guard on the same principle as
		// a format conversion: accidental preview-over-full stays refused
		// while deliberate downgrade-then-restore proceeds.
		writeMode := SessionEntryWriteReplaceAll
		if p.config.Force || p.config.Reindex || outcome == IndexOutcomeReindexed {
			writeMode = SessionEntryWriteExplicitRebuild
		}
		// Images go first here too. Without them the entries are stored without
		// the input proof, so the next import reads the session again.
		inputProof := &result.input.inputHash
		imagesErr := p.saveStagedImages(ctx, result)
		if imagesErr != nil {
			inputProof = nil
		}
		imageErrs = append(imageErrs, imagesErr)
		writes = append(writes, SessionEntryWrite{
			CaptureRevision:    result.im.captureRevision,
			Mode:               writeMode,
			RequireFullContent: requireFullContent,
			ContentCapture:     capture,
			SessionID:          result.im.session.SessionID,
			Result:             result.output,
			IndexVersion:       target.IndexVersion,
			IndexerVersion:     target.IndexerVersion,
			IndexedAtMs:        nowMs,
			ExpectedState:      result.input.expected,
			IndexedInputHash:   inputProof,
			ArtifactIdentity:   artifactIdentity,
		})
		writePositions = append(writePositions, i)
	}

	writeResults := make([]SessionEntryWriteResult, len(writes))
	writeDurations := make([]time.Duration, len(writes))
	writeDuration := time.Duration(0)
	if len(writes) > 0 {
		order := make([]int, len(writes))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(i, j int) bool { return writes[order[i]].SessionID < writes[order[j]].SessionID })
		for _, i := range order {
			writeStart := time.Now()
			writeResults[i].SessionID = writes[i].SessionID
			// A cancelled run stops after the commit that observed the
			// cancellation: the sessions behind it are reported as errors, not
			// written. The write path no longer takes a per-artifact lock, so
			// the cancellation is observed here rather than as a side effect of
			// acquiring one.
			if err := ctx.Err(); err != nil {
				writeResults[i].Err = err
				writeResults[i].Written = false
				writeDurations[i] = time.Since(writeStart)
				continue
			}
			// Hold one session's file ownership before entering the writer lane.
			// Parent/child ownership is never nested; each item commits atomically.
			err := p.withCurrentIndexInput(ctx, results[writePositions[i]].input, func() error {
				p.runStoreWrite(writeLane, StageIndex, func() {
					flush.writeTxs++
					flush.writeSavepoints++
					written := batchStore.IndexSessionEntryBatch(ctx, []SessionEntryWrite{writes[i]})
					if len(written) != 1 || written[0].SessionID != writes[i].SessionID {
						writeResults[i].Err = fmt.Errorf("%s: store did not return the one requested session %s", logPrefix, writes[i].SessionID)
					} else {
						writeResults[i] = written[0]
					}
				})
				return writeResults[i].Err
			})
			if err != nil {
				writeResults[i].Err = err
				writeResults[i].Written = false
			}
			writeDurations[i] = time.Since(writeStart)
			writeDuration += writeDurations[i]
		}
		flush.writeDuration = writeDuration
	}
	// Generation candidates stage their content files before the serialized write
	// lane, and each candidate commits through the lane as soon as its own
	// staging completes: a slow candidate no longer delays the commits of the
	// others, and every commit reports its own progress immediately.
	p.stageAndCommitGenerations(ctx, results, nativePositions, outcome, logPrefix, writeLane, func(position int, indexed indexedMeta, logEntry IndexLogEntry, profileSession IndexProfileSession) {
		flush.writeDuration += profileSession.WriteDuration
		record(position, indexed, logEntry, profileSession)
	})
	for i, writeResult := range writeResults {
		perSessionWriteDuration := writeDurations[i]
		flush.writeStats.Add(writeResult.Stats)
		if writeResult.Skipped {
			flush.writeSkipped++
		}
		position := writePositions[i]
		result := results[position]
		writeErr := writeResult.Err
		if writeErr == nil && !writeResult.Written {
			writeErr = fmt.Errorf("%s: store did not report session %s as written", logPrefix, result.im.session.SessionID)
		}
		if writeErr != nil {
			p.reportIndexRefusal(result.im.session.SessionID, writeErr)
			slog.Warn(logPrefix+": store session entries", "session_id", result.im.session.SessionID, "error", writeErr)
			errMsg := writeErr.Error()
			logEntry := p.makeIndexLogEntry(result.im, IndexOutcomeError, result.entryCount, result.startedAt, nil, &errMsg)
			logEntry.StoreErr = writeErr
			record(position, indexedMeta{session: result.im.session, startMs: result.im.startMs}, logEntry, p.makeIndexProfileSession(result, logEntry, perSessionWriteDuration))
			continue
		}
		result.entryCount = writeResult.EntriesCount
		if err := imageErrs[i]; err != nil {
			p.reportIndexRefusal(result.im.session.SessionID, err)
			slog.Warn(logPrefix+": store session images", "session_id", result.im.session.SessionID, "error", err)
			errMsg := err.Error()
			logEntry := p.makeIndexLogEntry(result.im, IndexOutcomeError, result.entryCount, result.startedAt, nil, &errMsg)
			logEntry.StoreErr = err
			record(position, indexedMeta{session: result.im.session, startMs: result.im.startMs}, logEntry, p.makeIndexProfileSession(result, logEntry, perSessionWriteDuration))
			continue
		}
		p.dropOtherImages(ctx, result, logPrefix)
		logEntry := p.makeIndexLogEntry(result.im, outcome, result.entryCount, result.startedAt, nil, nil)
		indexed := indexedMeta{session: result.im.session, startMs: result.im.startMs, indexed: true, retainedUnknown: result.retainedUnknown}
		if len(result.retainedUnknown) > 0 {
			remediation := "Keep the source capture; re-index with a position-aware adapter before exporting or publishing this session."
			if result.unknownRecorded {
				remediation = "Export within the public transfer limits, or publish to a receiver supporting retained_unknown_v1 within those limits; complete evidence remains stored locally and interpretation remains partial."
			}
			p.reportSessionDiagnostic(result.im.session.SessionID, DiagnosticEntry{ErrorType: "unknown_data_retained", Location: string(result.im.session.SessionID), Message: result.strictRefusal, Remediation: remediation})
		} else if result.omissionsRecorded {
			p.reportSessionDiagnostic(result.im.session.SessionID, permanentRefusalDiagnostic(result.im.session.SessionID, result.refusalCode, true, errors.New(result.strictRefusal)))
		}
		record(position, indexed, logEntry, p.makeIndexProfileSession(result, logEntry, perSessionWriteDuration))
	}
	return flush
}

// contentAuthorityFor names where a certified full capture's bytes came from:
// an artifact this run committed is new ingest, a native OpenCode directory
// tree is the provider source, and anything else was parsed from the stored
// managed snapshot. The label never claims a native read that did not happen.
func contentAuthorityFor(result indexParseResult) ContentSourceAuthority {
	switch {
	case result.im.published:
		return ContentSourceNewIngest
	case result.input != nil && result.input.kind == TranscriptSourceDirectory:
		return ContentSourceProviderSource
	}
	return ContentSourcePeasantSnapshot
}

func (p *Pipeline) makeIndexProfileSession(result indexParseResult, logEntry IndexLogEntry, writeDuration time.Duration) IndexProfileSession {
	return IndexProfileSession{
		SessionID:     result.im.session.SessionID,
		Harness:       result.im.session.Harness,
		SourcePath:    p.indexProfileSourcePath(result.im),
		Outcome:       logEntry.Outcome,
		Entries:       result.entryCount,
		Bytes:         result.bytes,
		ParseDuration: result.parseDuration,
		WriteDuration: writeDuration,
	}
}

func (p *Pipeline) writeIndexParseResult(ctx context.Context, result indexParseResult, outcome IndexOutcome, logPrefix string, writeLane *storeWriteLane) (indexedMeta, IndexLogEntry, IndexProfileSession) {
	im := result.im
	ok := false
	logEntry := result.logEntry
	writeDuration := result.managedUnchangedSettleDuration + result.managedReferenceDuration
	entriesCount := result.entryCount
	if result.output != nil && p.metricsStore != nil {
		// A split entries/stamp fallback could overwrite last-good output and
		// report success after the producer stamp failed. Refuse before any write.
		errMsg := "index persistence requires atomic entry and indexer-state writes; configure a SessionEntryBatchStore and retry; existing entries were preserved"
		p.reportIndexRefusal(im.session.SessionID, errors.New(errMsg))
		slog.Warn(logPrefix+": store session entries", "session_id", im.session.SessionID, "error", errMsg)
		logEntry = p.makeIndexLogEntry(im, IndexOutcomeError, entriesCount, result.startedAt, nil, &errMsg)
	}

	indexedResult := indexedMeta{session: im.session, startMs: im.startMs, indexed: ok}
	profileSession := IndexProfileSession{
		SessionID:     im.session.SessionID,
		Harness:       im.session.Harness,
		SourcePath:    p.indexProfileSourcePath(im),
		Outcome:       logEntry.Outcome,
		Entries:       entriesCount,
		Bytes:         result.bytes,
		ParseDuration: result.parseDuration,
		WriteDuration: writeDuration,
	}
	return indexedResult, logEntry, profileSession
}

// profileStages returns the run's stage totals with the lane wait each stage's
// store writes accumulated. Nil when the run has no profiler.
func (p *Pipeline) profileStages() []IndexProfileStage {
	stages := p.config.IndexProfiler.StageTotals()
	for i := range stages {
		stages[i].LaneWait += p.writeLaneStats.stageWait(stages[i].Stage)
	}
	return stages
}

// auditInterruptedRun stores the profile of a run that was cancelled or timed
// out before its AUDIT stage. It writes the audit row and
// the stage rows measured so far. The stored message names the class of the
// ending only: an error's text can carry source paths. The write is best
// effort and ignores the run's cancellation, since the run is already over.
func (p *Pipeline) auditInterruptedRun(ctx context.Context, start time.Time, runErr error) {
	if p.logger == nil || p.auditWritten || p.config.DryRun {
		return
	}
	// Only a cancelled or timed-out run is recorded. A refused run, such as an
	// unusable session scope, keeps its promise that nothing was recorded.
	var message string
	switch {
	case errors.Is(runErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		message = "run timed out before its audit stage"
	case errors.Is(runErr, context.Canceled) || ctx.Err() != nil:
		message = "run cancelled before its audit stage"
	default:
		return
	}
	p.auditWritten = true
	finishedAt := time.Now().UnixMilli()
	entry := IngestLogEntry{
		StartedAt:    start.UnixMilli(),
		FinishedAt:   &finishedAt,
		ErrorMessage: &message,
		SourcePath:   collectSourcePaths(p.config.Sources),
		Stages:       p.profileStages(),
	}
	if err := p.logger.LogIngestRun(context.WithoutCancel(ctx), entry); err != nil {
		slog.Warn("pipeline: log interrupted ingest run", "error", err)
	}
}

func recordIndexProfileMax(maxValue *atomic.Int64, value int64) {
	for {
		current := maxValue.Load()
		if value <= current || maxValue.CompareAndSwap(current, value) {
			return
		}
	}
}

func (p *Pipeline) recordIndexProfileStage(stage Stage, started time.Time, done int, total int) {
	if p == nil {
		return
	}
	p.config.IndexProfiler.RecordStage(stage, time.Since(started), done, total)
}

func (p *Pipeline) indexProfileBytes(im indexedMeta) int64 {
	if len(im.transcriptData) > 0 {
		return int64(len(im.transcriptData))
	}
	if im.outputTranscriptPath == "" {
		return 0
	}
	info, err := p.fs.Stat(im.outputTranscriptPath)
	if err != nil || info.IsDir() {
		return 0
	}
	return info.Size()
}

func (p *Pipeline) indexProfileSourcePath(im indexedMeta) string {
	if im.outputTranscriptPath != "" {
		return im.outputTranscriptPath
	}
	return string(im.session.SourcePath)
}

// collectSourcePaths gathers all configured source directory paths from the
// pipeline's provider configurations and returns them as a semicolon-joined
// string pointer (nil if no paths are configured).
func collectSourcePaths(sources map[Harness]SourceConfig) *string {
	var paths []string
	for _, cfg := range sources {
		if !cfg.Enabled {
			continue
		}
		for _, p := range cfg.Paths {
			paths = append(paths, p.String())
		}
	}
	if len(paths) == 0 {
		return nil
	}
	joined := strings.Join(paths, ";")
	return &joined
}

// discover runs all enabled provider adapters and collects discovered sessions.
// If some providers succeed and others fail, partial results are returned.
// Only returns an error if ALL providers fail.
func (p *Pipeline) discover(ctx context.Context, progress DiscoveryProgress) ([]DiscoveredSession, error) {
	var all []DiscoveredSession
	var providerErrors []error
	enabledCount := 0
	for provider, factory := range p.adapters {
		cfg, ok := p.config.Sources[provider]
		if !ok || !cfg.Enabled {
			continue
		}
		enabledCount++
		adapter := factory(p.fs, p.git, p.salt)
		if progress != nil {
			AttachDiscoveryProgress(adapter, progress)
		}
		// The local store doubles as the discovery evidence cache, so an
		// unchanged transcript is never read and parsed again.
		if cache, ok := p.store.(ClaudeEvidenceCache); ok && !p.config.DryRun {
			AttachClaudeEvidenceCache(adapter, cache)
		}
		// The full walk decides teammate links from the store's two indexed
		// identity counts instead of an in-memory pass over the whole evidence
		// table. It attaches only beside the evidence cache: a run that reads no
		// cache (a dry run) mines its own view and links from that.
		if _, caching := p.store.(ClaudeEvidenceCache); caching && !p.config.DryRun {
			if derived, ok := p.store.(DerivedLookupReader); ok {
				AttachClaudeDerivedLookup(adapter, derived)
			}
		}
		// The full Codex walk keeps the derived rollout catalog current, so a
		// later scoped run can answer the duplicate and parent questions
		// without walking the sessions tree. A dry run writes nothing, and an
		// adapter that keeps no catalog ignores the store.
		if catalog, ok := p.store.(CodexRolloutCatalogStore); ok && !p.config.DryRun {
			AttachCodexRolloutCatalog(adapter, catalog)
		}
		// The local store also answers where a session id already lives, so
		// cross-run linking can confirm a candidate spawner is really
		// persisted before trusting it.
		if p.store != nil {
			AttachSessionLocationLookup(adapter, p.store)
			// The ancestor-cycle walk asks who the parent is, not which
			// cached row exists, so it takes the evidence-first accessor when
			// the store carries one; a store that does not leaves the walk
			// reading only this run's own candidate edges.
			if parentReader, ok := p.store.(LogicalParentReader); ok {
				AttachLogicalParentLookup(adapter, parentReader)
			}
		}
		sessions, err := adapter.Discover(ctx, cfg)
		// Per-location discovery failures are collected whether or not the whole
		// provider errored, so a partially-enumerated provider still reports the
		// databases it skipped.
		if reporter, ok := adapter.(DiscoveryDiagnosticReporter); ok {
			p.discoveryDiagnostics = append(p.discoveryDiagnostics, reporter.DiscoveryDiagnostics()...)
		}
		if err != nil {
			providerErrors = append(providerErrors, fmt.Errorf("discover %s: %w", provider, err))
			// A partial run must say which harness it could not read. The
			// all-failed case returns the joined error below; a run with at least
			// one healthy provider otherwise loses every session of this harness
			// silently and exits 0.
			p.discoveryDiagnostics = append(p.discoveryDiagnostics, failedProviderDiagnostic(provider, err))
			continue
		}
		// Read the re-mine count immediately after the Discover it describes:
		// DiscoveryStatistics scopes it to the most recent call, and the next
		// provider's adapter is a different object with its own count.
		if stats, ok := adapter.(DiscoveryStatistics); ok {
			p.reminedEvidence += stats.ReminedCount()
		}
		all = append(all, sessions...)
	}
	// If all enabled providers failed, return a combined error.
	if len(providerErrors) > 0 && len(providerErrors) == enabledCount {
		return nil, fmt.Errorf("all providers failed: %w", errors.Join(providerErrors...))
	}
	return all, nil
}

// resolveStoredOrigins runs the stored-row origin pass for this run.
//
// It is best effort, like the other store-backed stages: a store that cannot
// answer leaves its rows unjudged, and an unjudged row keeps the visible
// fail-safe value and is listed again on the next run. Losing a verdict is not
// possible here; only delaying one is.
func (p *Pipeline) resolveStoredOrigins(ctx context.Context) (ResolveReport, error) {
	if p.config.DryRun {
		return ResolveReport{}, nil
	}
	backing, ok := p.store.(OriginResolverStore)
	if !ok {
		return ResolveReport{}, nil
	}
	cache, _ := p.store.(ClaudeEvidenceCache)
	resolver, err := NewOriginResolver(backing, cache, p.originEvidenceMiners())
	if err != nil {
		return ResolveReport{}, err
	}
	report, err := resolver.ResolveStoredOrigins(ctx, OriginRuleVersion, p.runStoreScope())
	if err != nil {
		slog.Warn("ingest: resolve stored session origins",
			"error", err,
			"what", "some stored sessions did not get an origin verdict this run",
			"why", "the resolve pass stopped on a store error",
			"user_impact", "those sessions stay visible in every list, which is the fail-safe value, until a later run judges them",
			"how_to_fix", "re-run peasant ingest; the pass resumes at the first row it did not reach")
	}
	return report, err
}

// originEvidenceMiners builds the per-harness miners the resolve pass uses to
// re-read a stored transcript.
//
// It walks EVERY registered adapter, not only the enabled ones. A harness whose
// source is switched off still recorded transcripts that this build knows how to
// read, and treating those rows as unmineable would finalise them on the stored
// preview alone - exactly the outcome the degraded watermark exists to prevent.
func (p *Pipeline) originEvidenceMiners() map[Harness]OriginEvidenceMiner {
	miners := make(map[Harness]OriginEvidenceMiner, len(p.adapters))
	for harness, factory := range p.adapters {
		if miner, ok := factory(p.fs, p.git, p.salt).(OriginEvidenceMiner); ok {
			miners[harness] = miner
		}
	}
	return miners
}

// diff categorizes each discovered session.
//
// Every session is classified independently, but the ORDER of the result is
// not free: FILTER groups a parent with the child sessions that follow it, so
// the entry at each discovery index must remain the entry for that session.
// The stage therefore runs the same classifier in a bounded worker pool and
// reassembles the entries at their discovery indices. A large store spends most
// of this stage reading one metadata file per session that predates the
// database-first path; those reads are independent, so the pool spreads that
// wait across the configured workers instead of one core.
//
// The pool stops on cancellation. A per-session error is reported at its
// discovery position, and the partially filled result keeps whatever prefix
// was classified before it, matching the sequential walk it replaces.
func (p *Pipeline) diff(ctx context.Context, sessions []DiscoveredSession, prog *ProgressState) (DiffResult, error) {
	result := DiffResult{
		Sessions: make([]DiffEntry, 0, len(sessions)),
	}
	if len(sessions) == 0 {
		return result, ctx.Err()
	}

	// classified records one session's outcome and whether the pool actually
	// reached it. An unreached entry is distinguishable from a genuine
	// no-change verdict, which lets the reassembly below stop at the exact
	// point a cancelled pool stopped.
	type classified struct {
		status   DiffStatus
		decision RefreshDecision
		err      error
		done     bool
	}

	// One advance per finished session; the store adds each delta, so the
	// count is monotone no matter which worker finishes first.
	classifications := runParallel(
		func() error { return ctx.Err() },
		sessions,
		parallelWorkers(p.config),
		func(session DiscoveredSession) classified {
			status, decision, err := p.classifySessionWithDecision(ctx, session)
			emitAdvance(prog, StageDiff, 1, len(sessions))
			return classified{status: status, decision: decision, err: err, done: true}
		},
	)

	for index := range sessions {
		outcome := classifications[index]
		if !outcome.done {
			// The pool stopped before this session, which only happens when
			// the run's context is done.
			return result, ctx.Err()
		}
		if outcome.err != nil {
			return result, outcome.err
		}
		result.Sessions = append(result.Sessions, DiffEntry{
			Session:  sessions[index],
			Status:   outcome.status,
			Decision: outcome.decision,
		})
	}

	return result, ctx.Err()
}

// pipelineCancellation distinguishes cancellation from best-effort lookup errors.
// Dependencies may return a cancellation error before the parent context observes it.
func pipelineCancellation(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// readAgainWithoutChange reports whether a session that a forced harvest read
// again, and whose saved transcript stays, differs from its stored metadata in
// nothing but when it was read. Its stored ingest time then stays too: a publish
// compares it, so a new one would upload an unchanged session again. A file
// written after that time keeps the new one, because the time also says which
// writes were already looked at.
func readAgainWithoutChange(session DiscoveredSession, stored, read *UnifiedMetadata) bool {
	if stored == nil || stored.Timestamp.Ingested == nil || *stored.Timestamp.Ingested <= 0 || session.ModTime.After(time.UnixMilli(*stored.Timestamp.Ingested)) {
		return false
	}
	withoutTimes := func(meta *UnifiedMetadata) string {
		compared := *meta
		compared.Timestamp.Ingested, compared.AdapterVersion = nil, nil
		return schema.ComputeMetadataHash(&compared)
	}
	return stored.ContentHash == read.ContentHash &&
		stored.Redaction.Applied == read.Redaction.Applied &&
		stored.Redaction.Level == read.Redaction.Level &&
		stored.Redaction.RuleSetVersion == read.Redaction.RuleSetVersion &&
		withoutTimes(stored) == withoutTimes(read)
}

// identityMatchesLocation compares the complete adapter-derived project
// identity. An empty remote still carries a meaningful path-derived identity.
func identityMatchesLocation(meta *UnifiedMetadata, loc SessionLocation) bool {
	if meta == nil || string(meta.HostSlug) != loc.HostSlug {
		return false
	}
	if loc.ProjectHash != "" && meta.Project.Hash != loc.ProjectHash {
		return false
	}
	remote := ""
	if meta.Git.Remote != nil {
		remote = *meta.Git.Remote
	}
	storedRemote := ""
	if loc.GitRemote != nil {
		storedRemote = *loc.GitRemote
	}
	return NormalizeRemoteForMatch(remote) == NormalizeRemoteForMatch(storedRemote)
}

// ClassifyAgainstStore provides a preliminary discovery hint from source time
// and metadata schema version. The ingest pipeline supersedes this hint with
// captured evidence before deciding a supported source is unchanged. Callers
// such as Kickstart may use the hint to avoid redundant discovery work, but it
// is not proof that the source bytes were consumed.
//
// The caller supplies a location whose IngestedMs is set; a session with no
// store record is DiffNew by definition and never reaches here.
func ClassifyAgainstStore(session DiscoveredSession, loc SessionLocation, _ time.Duration) DiffStatus {
	return freshnessStatus(session, loc)
}

func freshnessStatus(session DiscoveredSession, loc SessionLocation) DiffStatus {
	evidence := refreshEvidence{
		FreshnessFutureSchema:      loc.SchemaVersion > CurrentSchemaVersion,
		FreshnessClockMoved:        loc.IngestedMs != nil && *loc.IngestedMs > 0 && session.ModTime.After(time.UnixMilli(*loc.IngestedMs)),
		FreshnessSchemaOld:         metadataNeedsNativeRefresh(loc.SchemaVersion),
		FreshnessPublicationNeeded: loc.PublicationReadiness == PublicationNeedsIngest,
	}
	return evidence.freshnessStatus()
}

func (in refreshEvidence) freshnessStatus() DiffStatus {
	if !in.FreshnessFutureSchema && (in.FreshnessClockMoved || in.FreshnessSchemaOld || in.FreshnessPublicationNeeded) {
		return DiffUpdated
	}
	return DiffUnchanged
}

// classifySession provides the discovery-time hint. Selected supported sources
// are classified again with captured bytes before the authoritative no-op.
func (p *Pipeline) classifySession(ctx context.Context, session DiscoveredSession) (DiffStatus, error) {
	status, _, err := p.classifySessionWithDecision(ctx, session)
	return status, err
}

// classifySessionWithDecision is the diff-phase entry point. It returns the
// decision that names the work the status summarizes, including a pair the row
// locates but no longer has.
func (p *Pipeline) classifySessionWithDecision(ctx context.Context, session DiscoveredSession) (DiffStatus, RefreshDecision, error) {
	status, err := p.classifyCapturedSession(ctx, session, nil)
	if err != nil {
		return status, RefreshDecision{}, err
	}
	evidence, hasEvidence := p.refreshEvidenceForClassification(session, nil)
	var decision RefreshDecision
	if hasEvidence {
		decision = decideRefresh(evidence)
	}
	if _, ok := p.locationCache[session.SessionID]; !ok {
		// Store-free and legacy file fallbacks carry their evidence in the
		// saved metadata and the owned capture marker, not a row.
		if metadata, metaErr := p.metadataForRewrite(ctx, session); metaErr == nil {
			sourceCompare := metadata != nil && metadata.SchemaVersion >= CurrentSchemaVersion
			if !sourceCompare && metadata != nil {
				if metaPath, pathErr := p.findMetadataPath(ctx, session); pathErr == nil && metaPath != "" {
					if _, markerErr := p.fs.Stat(fileCaptureEvidencePath(metaPath)); markerErr == nil {
						sourceCompare = true
					}
				}
			}
			evidence = p.refreshEvidenceForFile(session, metadata, sourceCompare)
			decision = decideRefresh(evidence)
		}
	}
	if decision.Reason == RefreshReasonPublicationUnbound && !p.publicationBindable(ctx, session.SessionID) {
		evidence.PublicationCannotBind = true
		decision = decideRefresh(evidence)
	}
	if session.Harness == HarnessOpenCode && (decision.Lane == RefreshLaneStoredIndex || decision.Reason == RefreshReasonNone) {
		// OpenCode's changed clock is the session row's updated time, not the
		// file mtime. It can sit older than the ingest audit clock and still be
		// newer than the stored capture; that is source change evidence the
		// stored-index lane must not skip.
		if p.openCodeSessionClockMoved(ctx, session) {
			evidence.OpenCodeClockMoved = true
			decision = decideRefresh(evidence)
		}
	}
	if status != DiffActive {
		if decision.IsRefresh() {
			// The public summary is derived from the decision. A stored-index
			// decision still reports unchanged (the index lane rewrote no native
			// image); a native or stored-metadata decision reports updated.
			status = decision.Status()
		} else if decision.Reason == RefreshReasonSourceCompare {
			// The compare has not run yet. Queue the worker; its captured
			// comparison settles the public status and writes nothing on a
			// match. Activity keeps its own status.
			status = DiffUpdated
		}
	}
	return status, decision, nil
}

func supportsSessionCapture(session DiscoveredSession) bool {
	return session.TranscriptOrigin != TranscriptOriginFile || (session.SourceFormat == SourceFormatJSONL && session.Harness != HarnessStrike)
}

func (p *Pipeline) classifyCapturedSession(ctx context.Context, session DiscoveredSession, captured *MaterializedTranscript) (DiffStatus, error) {
	if err := ctx.Err(); err != nil {
		return DiffNew, err
	}
	existingMeta, guardErr := p.metadataForRewrite(ctx, session)
	if guardErr != nil {
		p.reportMetadataRefusal(string(session.SessionID), guardErr)
		return DiffUnchanged, nil
	}
	isActive := p.config.StalenessThreshold > 0 && time.Since(session.stalenessSourceTime()) < p.config.StalenessThreshold

	// Force always processes a session; activity is diagnostic, not exclusion.
	if p.config.Force {
		if isActive {
			return DiffActive, nil
		}
		return DiffNew, nil
	}
	evidence, hasEvidence := p.refreshEvidenceForClassification(session, captured)
	var decision RefreshDecision
	if hasEvidence {
		decision = decideRefresh(evidence)
	}
	if captured == nil && decision.Lane == RefreshLaneStoredIndex {
		if isActive {
			return DiffActive, nil
		}
		if decision.Reason == RefreshReasonPublicationUnbound && !p.publicationBindable(ctx, session.SessionID) {
			// A bind needs the stored pair and a current captured snapshot. A
			// missing pair or a capture row the index cannot reach is a native
			// repair, not a publication bind.
			evidence.PublicationCannotBind = true
			decision = decideRefresh(evidence)
		} else {
			p.markRefreshReason(session.SessionID, decision.OutcomeReason())
			return DiffUnchanged, nil
		}
	}
	if captured == nil && decision.Lane == RefreshLaneStoredMetadata {
		if isActive {
			return DiffActive, nil
		}
		p.markRefreshReason(session.SessionID, decision.OutcomeReason())
		return DiffUpdated, nil
	}
	if captured == nil && (decision.Reason == RefreshReasonAdapterBehindNativeOnly || decision.Reason == RefreshReasonSourceChanged) {
		if isActive {
			return DiffActive, nil
		}
		p.markRefreshReason(session.SessionID, decision.OutcomeReason())
		return DiffUpdated, nil
	}
	// Extraction from stored input preserves an unknown acquisition clock.
	// Once its adapter revision is current, a discovered native file still needs acquisition: no
	// previous ingest time proves that its content was already consumed.
	unknownAcquisition := existingMeta != nil &&
		(existingMeta.Timestamp.Ingested == nil || *existingMeta.Timestamp.Ingested <= 0)
	if unknownAcquisition && !session.ModTime.IsZero() {
		if isActive {
			return DiffActive, nil
		}
		return DiffUpdated, nil
	}

	// DB-first freshness (v8+): use recorded clocks/schema when available. The
	// compatibility check above still inspects any existing metadata artifact so
	// stale DB mirror state cannot authorize overwriting a future file version.
	if loc, ok := p.locationCache[session.SessionID]; ok && loc.IngestedMs != nil {
		// A refusal this build cannot lift is a steady state, not change
		// evidence. Its stored readiness stays "needs ingest" forever, so
		// leaving it in the readiness trigger would re-open the session on
		// every harvest: the worker reads the native source and the index
		// writes the same refusal again. The trigger still fires for a legacy
		// preview (no recorded refusal), for changed bytes (the fingerprint
		// comparison below stays first), and once a newer indexer or a missing
		// input proof lifts the steady state.
		refusalSettled := loc.permanentRefusalSettled(p.versionTargets()[session.Harness])
		freshness := loc
		if refusalSettled {
			freshness.PublicationReadiness = PublicationReady
		}
		status := freshnessStatus(session, freshness)
		needsPublicationRepair := loc.PublicationReadiness == PublicationNeedsIngest && loc.CaptureRevision > 0
		if captured == nil && status == DiffUpdated && needsPublicationRepair {
			// Publication readiness is a repair hint, not change evidence.
			// Before any capture it re-reads native input only for a session
			// that has no stored artifact to hold its input: a legacy row
			// with nothing under the managed tree can be repaired from the
			// native source alone. A session whose stored pair exists keeps
			// its stored-first path: its clock, schema, cursor and captured
			// evidence decide whether native input is read, and the ordinary
			// index write binds publication once a capture exists.
			// Fingerprint-bearing rows with no capture are selected separately
			// by the native publication-capture decision.
			settled := loc
			settled.PublicationReadiness = PublicationReady
			if freshnessStatus(session, settled) == DiffUnchanged {
				if metaPath, err := p.findMetadataPath(ctx, session); err == nil && metaPath != "" {
					status = DiffUnchanged
				}
			}
		}
		// The stored lanes never read the native source. The stored-index lane
		// is settled by the index inventory from the stored pair, so the
		// session stays out of the native worker. The stored-metadata lane is
		// queued so processSession can re-derive the metadata from the stored
		// transcript.
		if captured != nil && decision.Lane == RefreshLaneStoredIndex && identityMatchesLocation(captured.Metadata, loc) {
			// A native capture already acquired the bytes for a compare, but
			// the stored pair is the input the indexer reads and the identity
			// matches. The pair must also still describe the same structural
			// source context: a reparented child or a moved source locator is a
			// native rewrite even when the bytes are identical.
			stored := p.storedMetadataForDecision(ctx, session)
			parentMatches := !IndependentAdmissionHarness(session.Harness) ||
				(stored != nil && sameParentSession(stored.ParentUUID, captured.Metadata.ParentUUID))
			structureMatches := stored == nil || (parentMatches &&
				stored.Source == captured.Metadata.Source &&
				stored.HostSlug == captured.Metadata.HostSlug &&
				stored.Project.Hash == captured.Metadata.Project.Hash)
			if structureMatches {
				p.markRefreshReason(session.SessionID, decision.OutcomeReason())
				return DiffUnchanged, nil
			}
			evidence.StructuralMismatch = true
			decision = decideRefresh(evidence)
		}
		nativeRefresh := captured != nil && loc.SourceEvidenceSupported && decision.IsRefresh()
		if nativeRefresh && decision.Lane != RefreshLaneStoredIndex {
			status = decision.Status()
			p.markRefreshReason(session.SessionID, decision.OutcomeReason())
		} else if captured != nil && decision.Reason == RefreshReasonSourceCompare {
			status = DiffUnchanged
		}
		if captured != nil && status == DiffUnchanged {
			// Bytes that compare equal still do not prove the stored pair
			// carries the discovered structural context. A reparented child, a
			// moved source locator or a re-attributed project is a native
			// rewrite even when the transcript is byte-identical. The stored FK
			// cache must also match the location the write path would install
			// at, so a newly available parent can relocate a root-owned child.
			stored := p.storedMetadataForDecision(ctx, session)
			parentMatches := true
			cacheMatches := true
			if IndependentAdmissionHarness(session.Harness) {
				parentMatches = stored != nil && sameParentSession(stored.ParentUUID, captured.Metadata.ParentUUID)
				expectedParent := ""
				if session.SchedulingParentID != nil {
					expectedParent = string(*session.SchedulingParentID)
				}
				cacheMatches = loc.ParentID == expectedParent
			}
			structureMatches := stored == nil || (parentMatches &&
				stored.Source == captured.Metadata.Source &&
				stored.HostSlug == captured.Metadata.HostSlug &&
				stored.Project.Hash == captured.Metadata.Project.Hash &&
				cacheMatches)
			if !structureMatches {
				evidence.StructuralMismatch = true
				decision = decideRefresh(evidence)
				status = DiffUpdated
				p.markRefreshReason(session.SessionID, decision.OutcomeReason())
			}
		}
		// Captured-source evidence decides a supported source, and only a
		// capture produces it. Before the capture (captured == nil) the clock
		// hint cannot prove a source that already holds a fingerprint
		// unchanged: an append can land between the previous capture and its
		// ingest stamp, so that row goes to the worker, whose captured
		// comparison above is the authority. A refusal this build already
		// recorded is the one exception: re-reading the same source refuses
		// the same record again, so the clock hint stands and the steady state
		// is left alone. A store that cannot hold the evidence at all cannot
		// prove the source unchanged either, so its supported sources go to
		// the worker as well. A row in an evidence-holding store that has no
		// fingerprint has nothing to compare, so the clock hint stands and the
		// session is left alone: no native read, no stat. The first capture any
		// clock, schema or force reason triggers acquires the evidence. After a
		// capture, a row that still holds no fingerprint records what it read.
		needsCapture := captured == nil && !refusalSettled &&
			(!loc.SourceEvidenceSupported || len(loc.SourceFingerprint) > 0)
		needsFingerprint := captured != nil && loc.SourceEvidenceSupported && len(loc.SourceFingerprint) == 0
		needsEvidence := needsCapture || needsFingerprint
		if status == DiffUnchanged && supportsSessionCapture(session) && needsEvidence {
			if isActive {
				return DiffActive, nil
			}
			return DiffUpdated, nil
		}
		if status == DiffUnchanged && loc.ProjectHash != "" {
			if captured != nil {
				if !identityMatchesLocation(captured.Metadata, loc) {
					return DiffUpdated, nil
				}
			} else if factory, ok := p.adapters[session.Harness]; ok && p.git != nil && !supportsSessionCapture(session) {
				// Supported sources defer identity to the root worker's capture;
				// preliminary discovery must not read their payloads again.
				meta, err := factory(p.fs, p.git, p.salt).ExtractMetadata(ctx, session)
				if err != nil {
					return DiffUnchanged, err
				}
				p.keepStoredProject(ctx, session, meta)
				if !identityMatchesLocation(meta, loc) {
					return DiffUpdated, nil
				}
			}
		}
		// The change cursor is an additional trigger on top of the clock: a session
		// the clock reports unchanged is re-ingested when its newest event sequence
		// moved past the last ingested value, catching an in-place rewrite that
		// moved no time column. It only fires for a session that already has a
		// stored cursor, so a first sighting never mass-re-ingests.
		if status == DiffUnchanged {
			if storedSeq, tracked := p.seqCursorCache[session.SessionID]; tracked && session.EventSeq > storedSeq {
				if isActive {
					return DiffActive, nil
				}
				return DiffUpdated, nil
			}
		}
		return status, nil
	}

	// File fallback: DB has no record for this session (pre-migration data or first run).
	// Read metadata.json from disk for backward compat (preserves pre-v8 behavior).
	metaPath, err := p.findMetadataPath(ctx, session)
	if err != nil {
		return DiffNew, err
	}
	if metaPath == "" {
		// No metadata file found; new session.
		// Still respect staleness for new sessions.
		if isActive {
			return DiffActive, nil
		}
		return DiffNew, nil
	}

	if err := ctx.Err(); err != nil {
		return DiffNew, err
	}
	data, err := p.fs.ReadFile(metaPath)
	if err := pipelineCancellation(ctx, err); err != nil {
		return DiffNew, err
	}
	if err != nil {
		if isActive {
			return DiffActive, nil
		}
		return DiffNew, nil
	}

	// Parse existing metadata to compare.
	var existing UnifiedMetadata
	if err := json.Unmarshal(data, &existing); err != nil {
		// Corrupt metadata: re-ingest.
		if isActive {
			return DiffActive, nil
		}
		return DiffNew, nil
	}
	if captured == nil && supportsSessionCapture(session) {
		// The owned marker beside the metadata is the file-only counterpart
		// of the store's captured fingerprint, and only the worker's capture
		// can compare it. A present marker sends the session to the worker,
		// whose comparison below settles it at the cost of one source read.
		// An absent marker beside an artifact this marker-writing generation
		// produced is interrupted evidence, unknown rather than current, so
		// the worker re-reads the source and writes the marker again. An
		// absent marker beside an older artifact predates the evidence: the
		// clock hint below stands and no native input is read.
		if _, markerErr := p.fs.Stat(fileCaptureEvidencePath(metaPath)); markerErr == nil || existing.SchemaVersion >= CurrentSchemaVersion {
			if isActive {
				return DiffActive, nil
			}
			return DiffUpdated, nil
		}
	}
	if captured != nil {
		// Private evidence is bound to the exact successful metadata file, whose
		// content hash also verifies the managed transcript. Legacy/missing or
		// interrupted evidence refreshes once; ingest audit time is not freshness.
		evidence, readErr := p.fs.ReadFile(fileCaptureEvidencePath(metaPath))
		digest := sha256.Sum256(data)
		want := append(fileCaptureEvidence(captured), digest[:]...)
		transcriptPath := filepath.Join(filepath.Dir(metaPath), fmt.Sprintf("%s--transcript.%s", session.SessionID, session.SourceFormat))
		transcript, transcriptErr := p.fs.ReadFile(transcriptPath)
		matchingEvidence := readErr == nil && transcriptErr == nil && bytes.Equal(evidence, want)
		// The stored producer revision is part of the evidence: an artifact
		// written by an older parser keeps its old projection and failure text
		// even when the source bytes and marker still match. A file-only
		// harvest has no store row to carry that rule, so it is applied here.
		matchingCapture := matchingEvidence &&
			!adapterRevisionBehind(existing.AdapterVersion, p.versionTargets()[session.Harness]) &&
			existing.SchemaVersion >= CurrentSchemaVersion &&
			existing.ContentHash == schema.ComputeTranscriptHash(transcript)
		if matchingCapture {
			return DiffUnchanged, nil
		}
		return DiffUpdated, nil
	}

	// Source modified more recently than ingest time: re-ingest.
	if existing.Timestamp.Ingested != nil {
		ingestedMs := *existing.Timestamp.Ingested
		if ingestedMs > 0 {
			ingestedTime := time.UnixMilli(ingestedMs)
			if session.ModTime.After(ingestedTime) {
				if isActive {
					return DiffActive, nil
				}
				return DiffUpdated, nil
			}
		}
	}

	// Optional metadata fields do not make retained native evidence stale.
	if metadataNeedsNativeRefresh(existing.SchemaVersion) {
		if isActive {
			return DiffActive, nil
		}
		return DiffUpdated, nil
	}

	// Staleness check last: file may be being written but already ingested.
	if isActive {
		return DiffActive, nil
	}

	return DiffUnchanged, nil
}

// findMetadataPath searches for an existing metadata file for a session.
//
// Output structure is {outputDir}/{hostSlug}/{sessionId}/{sessionId}--metadata.json.
// Since the hostSlug is not known during the diff phase (it requires extraction),
// we walk one level of the outputDir looking for a matching sessionId directory.
// Returns empty string if no metadata file is found.
func (p *Pipeline) findMetadataPath(ctx context.Context, session DiscoveredSession) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	outputDir := string(p.config.OutputDir)
	metaFilename := fmt.Sprintf("%s%s", session.SessionID, defaults.MetadataSuffix)

	// Fast path: if the session is in the pre-populated location cache, we know
	// its host_slug. Construct the path directly and Stat just that one file.
	// The cache is populated by BulkLookupSessionLocations before the DIFF stage,
	// replacing 4010× ReadDir with a single DB query + O(1) map lookups.
	if loc, ok := p.locationCache[session.SessionID]; ok && loc.HostSlug != "" {
		var candidate string
		if loc.ParentID != "" {
			candidate = fmt.Sprintf("%s/%s/%s/%s/%s/%s", outputDir, loc.HostSlug, loc.ParentID, defaults.DirSubagents.String(), session.SessionID, metaFilename)
		} else {
			candidate = fmt.Sprintf("%s/%s/%s/%s", outputDir, loc.HostSlug, session.SessionID, metaFilename)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		_, err := p.fs.Stat(candidate)
		if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
			return "", cancelErr
		}
		if err == nil {
			return candidate, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", managedInputIOError(candidate, err)
		}
		// File not at expected path (e.g. output moved) — fall through to walk.
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}
	entries, err := p.fs.ReadDir(outputDir)
	if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
		return "", cancelErr
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil // outputDir doesn't exist yet
		}
		return "", managedInputIOError(outputDir, err)
	}

	for _, hostEntry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !hostEntry.IsDir() {
			continue
		}
		hostDir := fmt.Sprintf("%s/%s", outputDir, hostEntry.Name())

		// Check flat layout: {hostSlug}/{sessionID}/{metaFilename}
		candidate := fmt.Sprintf("%s/%s/%s", hostDir, session.SessionID, metaFilename)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		_, err := p.fs.Stat(candidate)
		if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
			return "", cancelErr
		}
		if err == nil {
			return candidate, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", managedInputIOError(candidate, err)
		}

		// Check nested subagent layout: {hostSlug}/{parentID}/subagents/{sessionID}/{metaFilename}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		sessionEntries, err := p.fs.ReadDir(hostDir)
		if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
			return "", cancelErr
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return "", managedInputIOError(hostDir, err)
		}
		for _, sessionEntry := range sessionEntries {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if !sessionEntry.IsDir() {
				continue
			}
			nested := fmt.Sprintf("%s/%s/%s/%s/%s", hostDir, sessionEntry.Name(), defaults.DirSubagents.String(), session.SessionID, metaFilename)
			if err := ctx.Err(); err != nil {
				return "", err
			}
			_, err := p.fs.Stat(nested)
			if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
				return "", cancelErr
			}
			if err == nil {
				return nested, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", managedInputIOError(nested, err)
			}
		}
	}

	return "", nil // not found
}

// fileCaptureEvidence is private local evidence, not part of wire metadata.
// Include pre-redaction identity so redacted logs also detect upstream repair.
func fileCaptureEvidence(captured *MaterializedTranscript) []byte {
	remote := ""
	if captured.Metadata.Git.Remote != nil {
		remote = NormalizeRemoteForMatch(*captured.Metadata.Git.Remote)
	}
	identity := sha256.Sum256([]byte(fmt.Sprintf("%q/%q/%q", captured.Metadata.HostSlug, captured.Metadata.Project.Hash, remote)))
	return append(append([]byte(nil), captured.SourceFingerprint...), identity[:]...)
}

func fileCaptureEvidencePath(metaPath string) string {
	return strings.TrimSuffix(metaPath, defaults.MetadataSuffix) + fileCaptureEvidenceSuffix
}

// fileCaptureEvidenceSuffix names the owned marker file beside a session's
// metadata; fileCaptureEvidenceName is that file's base name for one session.
const fileCaptureEvidenceSuffix = "--source-capture"

func fileCaptureEvidenceName(sid SessionID) string { return string(sid) + fileCaptureEvidenceSuffix }

// captureSession detaches source bytes and metadata before any managed writes.
// Every lane that reads a native source captures it here, so this is where a
// session whose folder is gone keeps its stored project.
func (p *Pipeline) captureSession(ctx context.Context, session DiscoveredSession) (*MaterializedTranscript, error) {
	captured, err := p.captureNativeSession(ctx, session)
	if err != nil {
		return nil, err
	}
	if captured.Session != nil {
		session = *captured.Session
	}
	p.keepStoredProject(ctx, session, captured.Metadata)
	return captured, nil
}

// captureNativeSession reads the source. Legacy mutable multi-file formats
// retain their existing reader limitations.
func (p *Pipeline) captureNativeSession(ctx context.Context, session DiscoveredSession) (*MaterializedTranscript, error) {
	factory, ok := p.adapters[session.Harness]
	if !ok {
		return nil, fmt.Errorf("no adapter for provider %s", session.Harness)
	}
	if err := session.TranscriptOrigin.Validate(); err != nil {
		return nil, err
	}
	adapterFS := p.fs
	var capturedSource *captureFileSystem
	var data []byte
	var piConsumedBytes int
	var err error
	if session.TranscriptOrigin == TranscriptOriginFile {
		if reader, ok := p.fs.(sourcePrefixReader); ok && session.SourceFormat == SourceFormatJSONL {
			data, err = reader.ReadSourcePrefix(session.SourcePath.String())
		} else {
			data, err = p.fs.ReadFile(session.SourcePath.String())
		}
		if err == nil && session.SourceFormat == SourceFormatJSONL && session.Harness != HarnessStrike {
			if session.Harness == HarnessPi {
				// Classify the original capture before any lossy prefix removal.
				// The adapter also receives these bytes so semantic validation and
				// incomplete-tail diagnostics describe the acquired view.
				var doc piDocument
				doc, err = parsePiDocument(ctx, data)
				piConsumedBytes = doc.consumedBytes
			} else {
				// A leading byte order mark is not part of the first record.
				// Dropping it here, before redaction and parsing, keeps the
				// first record redacted and indexed like every other one.
				data, err = completeJSONLPrefix(trimLeadingUTF8BOM(data))
				if err != nil {
					// A record that is not complete JSON is a present source
					// whose bytes cannot be used, distinct from a missing file.
					err = malformedSourceRecord{cause: err}
				}
			}
		}
		if err != nil {
			// A malformed record already names its one remedy: repair the
			// record. Readability advice would contradict it, because the
			// source was read; only the other capture failures get it.
			var malformed malformedSourceRecord
			if errors.As(err, &malformed) {
				return nil, fmt.Errorf("capture transcript source for %s: %w", session.SessionID, err)
			}
			return nil, fmt.Errorf("capture transcript source for %s: %w; prior stored state remains unchanged; restore source readability and retry", session.SessionID, err)
		}
		if session.Harness != HarnessOpenCode {
			adapterFS = capturedSourceFileSystem{FileSystem: p.fs, path: session.SourcePath.String(), data: data}
		}
	}
	adapter := factory(adapterFS, p.git, p.salt)
	if session.Harness == HarnessOpenCode && session.TranscriptOrigin == TranscriptOriginFile {
		// Keep the factory's real SQLite opener, but detach JSON metadata and
		// message/part reads for the queued directory indexer.
		capturedSource = newCaptureFileSystem(p.fs)
		capturedSource.files[session.SourcePath.String()] = captureFile{data: data}
		if openCode, ok := adapter.(*OpenCodeAdapter); ok {
			openCode.fs = capturedSource
		}
	}
	if session.TranscriptOrigin != TranscriptOriginFile {
		if acquirer, ok := adapter.(CursorTranscriptMaterializer); ok {
			// The cursor materialization checks the consumed row against
			// discovery and acquires the cursor from the same read snapshot
			// as the transcript, so the acquisition evidence describes what
			// was read. Its diagnostics are the run's: an unavailable cursor
			// is reported once and stays unknown, never an acquired zero.
			acquired, err := acquirer.MaterializeTranscriptWithCursor(ctx, session)
			if err != nil {
				return nil, err
			}
			for _, diagnostic := range acquired.Diagnostics {
				p.reportSessionDiagnostic(session.SessionID, diagnostic)
			}
			captured := MaterializedTranscript{Metadata: acquired.Metadata, Data: acquired.Transcript, SourceFingerprint: acquired.SourceFingerprint, Session: acquired.Session}
			if acquired.EventSeq != nil {
				captured.EventSeq, captured.EventSeqObserved = *acquired.EventSeq, true
			}
			return &captured, nil
		}
		materializer, ok := adapter.(TranscriptMaterializer)
		if !ok {
			return nil, fmt.Errorf("materialize session %s: adapter lacks managed source support; no state written; use the production OpenCode adapter", session.SessionID)
		}
		captured, err := materializer.MaterializeTranscript(ctx, session)
		if err != nil {
			return nil, err
		}
		return &captured, nil
	}
	meta, err := adapter.ExtractMetadata(ctx, session)
	if err != nil {
		return nil, err
	}
	if session.Harness == HarnessPi {
		data = data[:piConsumedBytes]
	}
	captured := newMaterializedTranscript(meta, data, session.EventSeq)
	if appender, ok := adapter.(TranscriptSourceFingerprintAppender); ok {
		fpSession := session
		if fpSession.ParentUUID == nil && meta != nil {
			fpSession.ParentUUID = meta.ParentUUID
		}
		fp, fpErr := appender.AppendSourceFingerprint(ctx, fpSession, captured.SourceFingerprint)
		if fpErr != nil {
			return nil, fpErr
		}
		captured.SourceFingerprint = fp
	}
	captured.capturedSource = capturedSource
	return &captured, nil
}

// processSession atomically writes the accepted capture and carries its bytes
// and evidence into the existing store and streamed indexing path.
func (p *Pipeline) processNativeSession(ctx context.Context, entry DiffEntry, writeLane *storeWriteLane) workerResult {
	var existingMeta *UnifiedMetadata
	var existingMetaErr error
	if !entry.pairRepair {
		existingMeta, existingMetaErr = p.metadataForRewrite(ctx, entry.Session)
	}
	return p.processNativeSessionWithMeta(ctx, entry, existingMeta, existingMetaErr, writeLane)
}

func (p *Pipeline) processNativeSessionWithMeta(ctx context.Context, entry DiffEntry, existingMeta *UnifiedMetadata, existingMetaErr error, writeLane *storeWriteLane) workerResult {
	session := entry.Session
	result := SessionResult{
		SessionID:  session.SessionID,
		Harness:    session.Harness,
		ParentUUID: session.ParentUUID,
		Status:     entry.Status,
		Decision:   entry.Decision,
	}
	fail := func(err error) workerResult {
		result.Error = err
		return workerResult{result: result}
	}
	// Prefetch is only a discovery optimization. A missing or stale cache must
	// never authorize overwriting a newer stored schema, even under --force.
	if err := p.checkStoredRewriteVersion(ctx, session.SessionID, session.Harness); err != nil {
		p.reportMetadataRefusal(string(session.SessionID), err)
		result.Status = DiffUnchanged
		return workerResult{result: result}
	}
	if !entry.pairRepair && existingMetaErr != nil {
		p.reportMetadataRefusal(string(session.SessionID), existingMetaErr)
		result.Status = DiffUnchanged
		return workerResult{result: result}
	}
	// Refuse to overwrite a pair a newer adapter than this build produced,
	// before the capture spends any work: the check reads the header of the
	// existing metadata only. installManagedPair checks it again against the
	// final destination.
	var metadataPath string
	if entry.repairMetadataPath != "" {
		// The repair already resolved this session's owned locator; stopping at
		// it keeps the repair database-driven end to end. A missing sidecar is
		// absent by definition and must not trigger a whole-tree lookup.
		if _, statErr := p.fs.Stat(entry.repairMetadataPath); statErr == nil {
			metadataPath = entry.repairMetadataPath
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return fail(managedInputIOError(entry.repairMetadataPath, statErr))
		}
	} else {
		var pathErr error
		metadataPath, pathErr = p.findMetadataPath(ctx, session)
		if pathErr != nil {
			return fail(pathErr)
		}
	}
	if metadataPath != "" {
		if existing, err := p.fs.ReadFile(metadataPath); err == nil {
			// A future or skewed saved file beside a current row is a version
			// skew, not a hard failure: the database row already classified this
			// session, so preserve the newer producer's pair and surface the
			// refusal as a warning, exactly as the stored-metadata guards above
			// do. A hard error here would drop an authoritative unchanged row.
			if headerErr := checkReplacementHeader(existing, session, p.versionTargets()); headerErr != nil {
				p.reportMetadataRefusal(string(session.SessionID), headerErr)
				result.Status = DiffUnchanged
				return workerResult{result: result}
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fail(managedInputIOError(metadataPath, err))
		}
	}

	captured, err := p.captureSession(ctx, session)
	if err != nil {
		return fail(&adapterAcquisitionError{cause: err})
	}
	if captured.Session != nil {
		// Preserve the operational edge across the capture update: the capture
		// refreshes logical discovery facts, never the scheduling decision.
		schedulingEdge := session.SchedulingParentID
		session = *captured.Session
		session.SchedulingParentID = schedulingEdge
		result.ParentUUID = session.ParentUUID
	}
	if supportsSessionCapture(session) && !p.config.Reindex && !entry.pairRepair {
		result.Status, err = p.classifyCapturedSession(ctx, session, captured)
		if err != nil {
			return fail(err)
		}
		if !result.Decision.IsRefresh() || result.Decision.Reason == RefreshReasonPublicationCaptureMissing {
			// The pre-capture decision named why the worker was queued (a
			// forced run, a missing pair, an old schema or an adapter bump).
			// Only a source compare has no refresh reason yet; the captured
			// bytes now decide that one. A missing publication capture also
			// yields to newly proven source changes.
			if decision := p.classificationDecision(session, captured); decision.Lane != "" {
				result.Decision = decision
			}
		}
		if result.Decision.IsRefresh() && result.Status != DiffActive {
			// A refresh reason the worker was queued for still requires the
			// write even when the captured bytes compare equal: the pair or its
			// metadata is what the reason invalidated. source_compare and none
			// keep the classifier's verdict; activity keeps its own status.
			result.Status = result.Decision.Status()
		}
		if result.Status == DiffUnchanged {
			// Drain commits the parent and acknowledges the empty arena slot,
			// without inserting, rewriting metadata, or scheduling indexing.
			// A scoped run still refreshes commit detection from the capture
			// already in hand. The write is serialized with the other store
			// writes; the capture itself is not written out.
			if p.refreshesUnchangedCommits() {
				// Detect outside the write lane. Only the projection write,
				// if the commits changed, needs the lane.
				p.refreshCapturedUnchangedCommit(ctx, session, captured.Data, writeLane)
			}
			return workerResult{result: result}
		}
	}
	rawData, meta := captured.Data, captured.Metadata
	// Capture metadata warnings even if a later write fails. They are already
	// source-owned diagnostics; the audit stores only their reason codes.
	defer func() {
		for _, diagnostic := range meta.Diagnostics.Warnings {
			p.retainSessionDiagnostic(session.SessionID, diagnostic)
		}
	}()
	capturedSource := captured.capturedSource
	if meta.SessionID != session.SessionID {
		return fail(fmt.Errorf("capture session %s: source metadata identifies a different session; nothing was captured; restore the matching source and run peasant ingest", session.SessionID))
	}
	for _, diagnostic := range meta.Diagnostics.Warnings {
		if diagnostic.ErrorType == "sidecar_session_mismatch" {
			return fail(fmt.Errorf("capture session %s: Strike source sidecar identifies a different session; nothing was captured; correct the source identity and rerun peasant ingest", session.SessionID))
		}
	}
	var captureEvidence []byte
	if p.store == nil && supportsSessionCapture(session) {
		captureEvidence = fileCaptureEvidence(captured)
	}
	session.EventSeq = captured.EventSeq
	// A cursor is acquired evidence only when the materialization observed
	// one. An unobserved cursor stays nil, and nil preserves the stored value:
	// an unknown cursor never becomes an acquired zero.
	var acquiredEventSeq *int64
	if session.Harness == HarnessOpenCode && captured.EventSeqObserved {
		acquiredEventSeq = &captured.EventSeq
	}
	meta.ParentUUID = session.ParentUUID
	meta.Source.Format = session.SourceFormat
	adapterVersion := p.versionTargets()[session.Harness].AdapterVersion
	meta.AdapterVersion = &adapterVersion
	meta.DerivedAt = nil

	// Set ingested timestamp.
	ingested := time.Now().UnixMilli()
	meta.Timestamp.Ingested = &ingested

	// Read host slug from metadata (populated by adapter).
	if meta.HostSlug == "" {
		return fail(fmt.Errorf("empty hostSlug in metadata for %s", session.SessionID))
	}
	hostSlug := meta.HostSlug

	// Compute output paths. The stable owned location follows the operational
	// scheduling edge for Codex and OpenCode sessions: an admitted child with
	// no operational parent installs as a root instead of nesting blindly
	// under an absent logical parent. Every other harness keeps its existing
	// parent-nested location. A later move is handled by the relocation path
	// below, which never deletes the child-owned subtree.
	outputDir := string(p.config.OutputDir)
	parentID := ""
	if IndependentAdmissionHarness(session.Harness) {
		if session.SchedulingParentID != nil {
			parentID = string(*session.SchedulingParentID)
		}
	} else if session.ParentUUID != nil {
		parentID = string(*session.ParentUUID)
	}
	sessionDir := SessionDir(outputDir, string(hostSlug), string(session.SessionID), parentID)
	metaFilename := fmt.Sprintf("%s%s", session.SessionID, defaults.MetadataSuffix)

	// Determine transcript filename: {sessionId}--transcript.{ext}
	ext := string(session.SourceFormat)
	transcriptFilename := fmt.Sprintf("%s--transcript.%s", session.SessionID, ext)

	// Create a temp directory for atomic write.
	tmpSuffix, err := randomHex(defaults.TempSuffixLen)
	if err != nil {
		return fail(fmt.Errorf("generate temp suffix for %s: %w", session.SessionID, err))
	}
	// NOTE (M14): tmpDir is placed at {outputDir}/.tmp-{sessionId}-{random}.
	// cleanOrphans() scans {outputDir} for .tmp-* prefixed dirs. If tmpDir placement
	// changes, cleanOrphans() must be updated to match.
	// NOTE (M2): RFC Section 7.3 specifies temp dirs under {basePath}/{hostSlug}/.tmp-...,
	// but we place them at {basePath}/.tmp-... for simplicity. This is functionally equivalent
	// since both locations are on the same filesystem (same-device rename guarantee).
	tmpDir := fmt.Sprintf("%s/%s%s-%s", outputDir, defaults.TempDirPrefix, session.SessionID, tmpSuffix)

	// Create temp dir.
	if err := p.fs.MkdirAll(tmpDir, defaults.PrivateDirPerm); err != nil {
		return fail(fmt.Errorf("create temp dir for %s: %w", session.SessionID, err))
	}

	// Read transcript, optionally redact, and write to temp dir in one pass.
	// The redacted bytes are returned in workerResult.transcriptData so the
	// caller (StagingBuffer path) can hand them to the indexer without a
	// second disk read.
	//
	// For JSONL/JSON providers (Claude): redact produces the output bytes
	// directly; we write those bytes to disk. transcriptData = redacted bytes.
	// For directory-based providers (OpenCode): no single transcript file to
	// redact here; transcriptData = nil (indexer reads from outputTranscriptPath).
	tmpTranscriptPath := fmt.Sprintf("%s/%s", tmpDir, transcriptFilename)
	var transcriptData []byte

	sourceFingerprint := captured.SourceFingerprint
	if session.SourceFormat == SourceFormatJSONL {
		var diagnostics []DiagnosticEntry
		var filterErr error
		rawData, diagnostics, filterErr = filterOversizedJSONLRecords(ctx, rawData, session.SourcePath.String(), productionJSONLRecordLimit(p.maxJSONLRecordBytes))
		if filterErr != nil {
			result.Error = errors.Join(filterErr, p.fs.RemoveAll(tmpDir))
			return workerResult{result: result}
		}
		if len(diagnostics) > 0 {
			meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, diagnostics...)
			partial := true
			meta.Diagnostics.Partial = &partial
		}
	}

	// Redact in-place: produce output bytes once, write once, keep for caller.
	writeData := rawData
	if p.redactor != nil {
		switch session.SourceFormat {
		case SourceFormatJSONL:
			redacted, redactErr := redact.RedactJSONLBytes(p.redactor, rawData, redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, defaults.RedactScannerMaxLineBytes))
			if redactErr != nil {
				result.Error = errors.Join(
					fmt.Errorf("redact transcript for %s: %w", session.SessionID, redactErr),
					p.fs.RemoveAll(tmpDir),
				)
				return workerResult{result: result}
			}
			writeData = redacted
		case SourceFormatJSON:
			writeData = redact.RedactJSONDocBytes(p.redactor, rawData)
		}
	}
	// For JSONL/JSON providers, keep the redacted bytes for the indexer.
	switch session.SourceFormat {
	case SourceFormatJSONL, SourceFormatJSON:
		transcriptData = writeData
	}

	// A transcript whose installed bytes already equal the captured ones is
	// kept in place: it is not written again, not renamed over, and its index
	// input proof stays. The comparison reads the installed file and trusts no
	// recorded hash, so a torn pair compares unequal and is replaced in full.
	// Only a session whose saved pair already lives in this directory has an
	// installed transcript to compare: a new or relocated session pays no
	// probe.
	var kept keptFiles
	stagedTranscriptPath := tmpTranscriptPath
	installedHere := metadataPath != "" && filepath.Clean(filepath.Dir(metadataPath)) == filepath.Clean(sessionDir)
	if installedTranscript := filepath.Join(sessionDir, transcriptFilename); installedHere && p.installedFileEquals(installedTranscript, writeData) {
		kept.transcript = true
		kept.keep(transcriptFilename)
		stagedTranscriptPath = installedTranscript
	} else if err := p.fs.WriteFile(tmpTranscriptPath, writeData, defaults.PrivateFilePerm); err != nil {
		result.Error = errors.Join(
			fmt.Errorf("write transcript for %s: %w", session.SessionID, err),
			p.fs.RemoveAll(tmpDir),
		)
		return workerResult{result: result}
	}

	// Copy debug files if present.
	if len(session.DebugPaths) > 0 {
		debugDir := fmt.Sprintf("%s/%s", tmpDir, defaults.DirDebug.String())
		if err := p.fs.MkdirAll(debugDir, defaults.PrivateDirPerm); err != nil {
			result.Error = errors.Join(
				fmt.Errorf("create debug dir for %s: %w", session.SessionID, err),
				p.fs.RemoveAll(tmpDir),
			)
			return workerResult{result: result}
		}
		for _, dp := range session.DebugPaths {
			dstPath := fmt.Sprintf("%s/%s", debugDir, filepath.Base(string(dp)))
			if err := p.fs.CopyFile(string(dp), dstPath, defaults.PrivateFilePerm); err != nil {
				meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
					ErrorType:   "copy_failed",
					Location:    string(dp),
					Message:     fmt.Sprintf("failed to copy debug file: %v", err),
					Remediation: "Check that the source debug file exists and is readable.",
				})
				partial := true
				meta.Diagnostics.Partial = &partial
			}
		}
	}

	// Commit detection: populate GitContext.Commits before metadata serialization.
	// Non-fatal: errors are recorded as diagnostic warnings so the audit trail
	// reflects git failures without blocking session ingestion.
	commitCaptureComplete := false
	if p.gitAnalyzer != nil {
		// Resolve repo path: prefer Worktree (linked-worktree repos), fall back to
		// Project.FilePath (standard repos, which is the common case). Both point
		// to a valid git working directory for the session.
		repoPath := ""
		if meta.Git.Worktree != nil && *meta.Git.Worktree != "" {
			repoPath = *meta.Git.Worktree
		} else if meta.Project.FilePath != "" {
			repoPath = meta.Project.FilePath
		}

		if repoPath != "" && meta.Timestamp.End != 0 {
			reader := p.commitTranscriptReader
			// File origins use the provider transcript. The capture already
			// holds its bytes, so command validation parses those instead of
			// reading the source again. Current SQLite uses only the
			// deterministic managed projection already written in the private
			// temporary directory. The shipped legacy SQLite path remains
			// timestamp-only. DB/WAL/SHM paths never reach parsing.
			transcriptPath := ""
			if session.TranscriptOrigin == TranscriptOriginFile {
				transcriptPath = session.SourcePath.String()
				if captured.Data != nil {
					reader = capturedTranscriptReader{data: captured.Data}
				}
			} else if session.TranscriptOrigin == TranscriptOriginOpenCodeCurrentSQLite {
				transcriptPath = stagedTranscriptPath
			}
			_, diags := p.detectSessionCommitsAcrossLanes(ctx, meta, repoPath, transcriptPath, reader, true)
			commitCaptureComplete = len(diags) == 0
		}
		// Sessions with End == 0 are active (still running). Commit detection is
		// skipped silently — this is expected, not an error condition.
	}

	// REDACT metadata before writing to disk.
	if p.redactor != nil {
		meta = p.redactor.RedactMetadata(meta)
		// The host slug is a LOCATOR, not content, so it survives redaction here.
		//
		// sessionDir above was built from the pre-redaction slug, and the directory
		// has already been created under it. Redaction rewrites meta.HostSlug -
		// entropy detection replaces the whole slug of a repository with no origin
		// remote, because its 8-hex segment is HMAC-derived and looks like a secret
		// - so the database row and the metadata file would record a slug that no
		// directory on disk uses. Push resolves the metadata path FROM that stored
		// slug, so it would look for a directory that was never written and fail
		// with "metadata file missing or unreadable" on every attempt, forever.
		// Restoring it keeps the three records of one location identical.
		//
		// This does NOT weaken the wire: push re-redacts metadata immediately
		// before upload, so the slug is redacted on the way out while the local
		// copy stays resolvable. That split is the deferred-redaction design, and
		// it is the reason this line is not the bug it can look like - do not
		// "fix" it by letting the redacted value stand.
		meta.HostSlug = hostSlug
	}

	// Compute ContentHash from the final transcript bytes (post-redaction if redacted).
	meta.ContentHash = schema.ComputeTranscriptHash(writeData)

	// Set RedactionInfo based on whether the redactor ran on transcript bytes.
	if p.redactor != nil {
		now := time.Now().UnixMilli()
		meta.Redaction = RedactionInfo{
			Applied:             true,
			Level:               p.redactor.Level(),
			RuleSetVersion:      p.redactor.RuleSetVersion(),
			RedactedAtMs:        &now,
			ContentHashAtRedact: meta.ContentHash,
		}
	} else {
		meta.Redaction = RedactionInfo{Applied: false}
	}

	// Preserve Timestamp.Ingested and matching Redaction.RedactedAtMs by value
	// across unchanged-transcript managed-generation adapter refreshes so
	// validated settle matches the active generation regardless of
	// DisableRefreshSkips.
	if kept.transcript && existingMeta != nil && p.isManagedGenerationAdapterRefresh(session, result.Decision) {
		if existingMeta.Timestamp.Ingested != nil {
			v := *existingMeta.Timestamp.Ingested
			meta.Timestamp.Ingested = &v
		}
		if p.redactor != nil &&
			existingMeta.Redaction.Applied &&
			existingMeta.Redaction.Level == p.redactor.Level() &&
			existingMeta.Redaction.RuleSetVersion == p.redactor.RuleSetVersion() &&
			existingMeta.Redaction.ContentHashAtRedact == meta.ContentHash &&
			existingMeta.Redaction.RedactedAtMs != nil {
			v := *existingMeta.Redaction.RedactedAtMs
			meta.Redaction.RedactedAtMs = &v
		}
	} else if kept.transcript && p.config.Force {
		stored := existingMeta
		if stored == nil {
			stored = p.storedMetadataForDecision(ctx, session)
		}
		if readAgainWithoutChange(session, stored, meta) {
			meta.Timestamp.Ingested = stored.Timestamp.Ingested
			meta.Redaction.RedactedAtMs = stored.Redaction.RedactedAtMs
		}
	}

	// DerivedAt is absent on the saved pair: the database is the source of
	// truth for it, and the file is stored input the parsers read. Compute
	// MetadataHash after every content-bearing field is set.
	meta.DerivedAt = nil
	meta.MetadataHash = schema.ComputeMetadataHash(meta)

	metaJSON, marshalErr := json.Marshal(meta)
	if marshalErr != nil {
		return fail(errors.Join(marshalErr, p.fs.RemoveAll(tmpDir)))
	}
	// The worker already hashed the transcript into meta.ContentHash and
	// encoded meta as metaJSON; the artifact reuses both without a second hash
	// or a copy. The transcript slice is the one just written and then handed
	// to the index arena.
	artifact, captureErr := newIngestArtifact(meta, metaJSON, writeData)
	if captureErr != nil {
		return fail(errors.Join(captureErr, p.fs.RemoveAll(tmpDir)))
	}
	// The file-only source-capture marker is written beside the metadata in a
	// database-free harvest, so a later file-only run can tell the source was
	// already read. With a store the database holds the fingerprint and no
	// marker is written; the install prunes any stale one.
	if len(captureEvidence) > 0 {
		digest := sha256.Sum256(metaJSON)
		marker := append(append([]byte(nil), captureEvidence...), digest[:]...)
		if err := p.fs.WriteFile(filepath.Join(tmpDir, fileCaptureEvidenceName(session.SessionID)), marker, defaults.PrivateFilePerm); err != nil {
			return fail(errors.Join(fmt.Errorf("write source-capture marker for %s: %w", session.SessionID, err), p.fs.RemoveAll(tmpDir)))
		}
	}
	// Write metadata into the temporary directory so it installs LAST, then
	// install the pair by rename with no sync and no lock: the database
	// transaction the drain runs is the durability point, and a torn or mixed
	// pair is refused on the next read by its hash.
	if err := p.fs.WriteFile(filepath.Join(tmpDir, metaFilename), metaJSON, defaults.PrivateFilePerm); err != nil {
		return fail(errors.Join(fmt.Errorf("write metadata for %s: %w", session.SessionID, err), p.fs.RemoveAll(tmpDir)))
	}
	if installedHere {
		debugChanged, debugErr := p.debugArtifactsChanged(sessionDir, tmpDir)
		if debugErr != nil {
			return fail(errors.Join(fmt.Errorf("compare debug artifacts for %s: %w", session.SessionID, debugErr), p.fs.RemoveAll(tmpDir)))
		}
		kept.debugChanged = debugChanged
	}
	if err := p.replaceSessionDir(ctx, tmpDir, sessionDir, string(session.SessionID), metaFilename, kept, writeLane); err != nil {
		return fail(errors.Join(err, p.fs.RemoveAll(tmpDir)))
	}
	if cleanupErr := p.fs.RemoveAll(tmpDir); cleanupErr != nil {
		p.reportSessionDiagnostic(session.SessionID, DiagnosticEntry{ErrorType: "artifact_cleanup", Location: tmpDir, Message: cleanupErr.Error(), Remediation: "Inspect the retained temporary extraction directory; the saved session was installed."})
	}
	// The session's project identity may have changed since it was last saved,
	// which moves its pair to a new directory. Clear the previous location so a
	// session never claims two projects; its child subtree moves with it.
	if metadataPath != "" {
		oldDir := filepath.Dir(metadataPath)
		if filepath.Clean(oldDir) != filepath.Clean(sessionDir) {
			if relocateErr := p.removeRelocatedSession(oldDir, string(session.SessionID)); relocateErr != nil {
				p.reportSessionDiagnostic(session.SessionID, DiagnosticEntry{ErrorType: "artifact_relocation", Location: oldDir, Message: relocateErr.Error(), Remediation: "Remove the session's previous project directory by hand; its current pair is saved under its new project."})
			}
		}
	}

	result.OutputPath = sessionDir

	var startMs int64
	if meta.Timestamp.Start > 0 {
		startMs = meta.Timestamp.Start
	}
	outputTranscriptPath := fmt.Sprintf("%s/%s--transcript.%s", sessionDir, session.SessionID, ext)
	if session.Harness != HarnessOpenCode || session.TranscriptOrigin != TranscriptOriginFile {
		// File indexers already receive the exact managed bytes via the arena.
		// Only OpenCode's directory indexer needs the detached extraction tree.
		capturedSource = nil
	}
	// Event cursor evidence is supplied only by a materialization path that
	// proves acquisition; discovery's optional clock hint is not a success stamp.
	var origin *sessionorigin.Origin
	if session.Origin != "" {
		value := session.Origin
		origin = &value
	}

	// A pair left by a failed first mirror is still first-stored evidence. The
	// marker beside it says this session has never had a database row, so the
	// next successful mirror may claim it instead of treating the saved pair as
	// an old installation.
	savedPairExisted := metadataPath != "" && !p.pendingClaimMarkerPresent(metadataPath)
	proofKept := kept.transcript && !kept.debugChanged
	return workerResult{
		transcriptKept:           proofKept,
		managedGenerationRefresh: proofKept && p.managedGenerationRefreshLane(session, result.Decision),
		commitCaptureComplete:    commitCaptureComplete,
		savedPairExisted:         savedPairExisted,
		result:                   result,
		capturedSource:           capturedSource,
		cwdProvenance:            publicationCWDProvenance(meta, session),
		eventSeq:                 session.EventSeq,
		acquiredEventSeq:         acquiredEventSeq,
		origin:                   origin,
		meta:                     meta,
		sourceFingerprint:        sourceFingerprint,
		fileCaptureEvidence:      captureEvidence,
		transcriptData:           transcriptData,
		outputTranscriptPath:     outputTranscriptPath,
		artifact:                 artifact,
		// Carried from the DISCOVERED session, which is the only place it exists.
		// The index step's session is rebuilt from this result and its source path
		// is replaced with the written copy's, so a directory-based harness has no
		// way to recover its provider root once this is dropped.
		originalRoot:     session.OriginalRoot,
		transcriptOrigin: session.TranscriptOrigin,
		startMs:          startMs,
		metaFilename:     metaFilename,
		sessionDir:       sessionDir,
	}
}

// indexTargetSession is the session handed to an indexer at the INDEX stage.
//
// Its source path is the written copy rather than the provider original, so a
// file-source indexer reads what Peasant stored. Its OriginalRoot is left ALONE:
// a directory-source indexer resolves its tree from that root, and overwriting or
// dropping it leaves the indexer deriving a root from the output tree, where it
// finds nothing and reports no error.
func indexTargetSession(im indexedMeta) DiscoveredSession {
	indexed := im.session
	indexed.SourcePath = ResolvedPath(im.outputTranscriptPath)
	return indexed
}

// indexWithSourceKind runs an indexer over the source its own contract declares.
//
// The choice used to be made by asking whether in-memory bytes happened to be
// available. That is a question about the caller, not the indexer, and it silently
// mismatched the one harness whose entries are not in its transcript file: bytes
// were always available for it, so the bytes path was always taken, and its
// indexer discarded them and read a provider tree instead. Dispatching on the
// declared kind means the argument an indexer is handed is the argument it uses.
//
// An indexer that declares NOTHING is refused rather than assumed to be a file
// source, because assuming reproduces that same defect for the next harness that
// forgets. Every arm here either indexes from a declared source or returns an
// error; none of them guesses.
func indexWithSourceKind(
	ctx context.Context,
	indexer TranscriptIndexer,
	session DiscoveredSession,
	transcriptData []byte,
) (indexformat.Result, error) {
	readFile := func() (indexformat.Result, error) {
		if strict, ok := indexer.(AuthoritativeTranscriptIndexer); ok {
			capture, err := strict.IndexTranscriptForCapture(ctx, session)
			return indexformat.V1{Entries: capture.Entries}, err
		}
		if versioned, ok := indexer.(VersionedTranscriptIndexer); ok {
			return versioned.IndexTranscriptResult(ctx, session)
		}
		entries, err := indexer.IndexTranscript(ctx, session)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			return nil, &unverifiedEmptyIndexError{session: session}
		}
		return indexformat.V1{Entries: entries}, nil
	}
	readBytes := func() (indexformat.Result, error) {
		if strict, ok := indexer.(AuthoritativeTranscriptIndexer); ok {
			capture, err := strict.IndexTranscriptBytesForCapture(ctx, session, transcriptData)
			return indexformat.V1{Entries: capture.Entries}, err
		}
		if versioned, ok := indexer.(VersionedTranscriptIndexer); ok {
			return versioned.IndexTranscriptBytesResult(ctx, session, transcriptData)
		}
		entries, err := indexer.IndexTranscriptBytes(ctx, session, transcriptData)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			return nil, &unverifiedEmptyIndexError{session: session}
		}
		return indexformat.V1{Entries: entries}, nil
	}
	sourceKind := indexer.SourceKind()
	if resolver, ok := indexer.(SessionTranscriptSourceResolver); ok {
		sourceKind = resolver.TranscriptSourceKindFor(session)
	}
	switch sourceKind {
	case TranscriptSourceDirectory:
		// No single file holds this harness's entries, so there is nothing to pass
		// in memory and nothing to save by trying.
		if session.OriginalRoot == "" {
			return nil, fmt.Errorf(
				"ingest: cannot index session %q: its harness stores entries under a provider root, and this run has no root for it.\n"+
					"What went wrong: %s keeps its messages in a directory tree rather than in the transcript file, so indexing needs that directory. This run never had it - either the harness is not enabled in your configuration, so discovery never resolved its root, or the session was reached by a path that does not carry one.\n"+
					"Where: ingest.indexWithSourceKind, for harness %s.\n"+
					"When: at the INDEX stage, after the transcript copy was already written.\n"+
					"Means: this session imported but has no indexed entries, so it is empty in the viewer, in search, in metrics, and in anything published. Other sessions in this run are unaffected.\n"+
					"Fix: enable %s in your configuration (sources.%s.enabled: true) and re-run, so discovery resolves its storage root. If you are pointing at sessions with --source-harness and --source-path, name %s and give the path to its storage directory rather than to a single file.",
				session.SessionID, session.Harness, session.Harness, session.Harness, session.Harness, session.Harness)
		}
		return readFile()
	case TranscriptSourceFile:
		if transcriptData != nil {
			return readBytes()
		}
		return readFile()
	case TranscriptSourceKindUnknown:
		return nil, fmt.Errorf(
			"ingest: cannot index session %q: its indexer did not declare where its entries come from.\n"+
				"What went wrong: the indexer returned the zero TranscriptSourceKind, which is an absent declaration rather than a choice.\n"+
				"Where: ingest.indexWithSourceKind, for harness %s.\n"+
				"When: at the INDEX stage, after the transcript copy was already written.\n"+
				"Means: no entries were indexed for this session, and the run says so instead of guessing. Guessing is what "+
				"this dispatch exists to stop: assuming a file source for a harness whose entries live in a provider tree "+
				"hands the indexer bytes it must discard, and the session is then stored empty - invisible in the viewer, "+
				"in search, in metrics, and in anything published - while the import reports success.\n"+
				"Fix: return TranscriptSourceFile or TranscriptSourceDirectory from this indexer's SourceKind method.",
			session.SessionID, session.Harness)
	}
	// The unhandled-kind arm. It is NOT covered by the dispatch corpus and cannot
	// be: the corpus's spelling table is exhaustive over AllTranscriptSourceKinds
	// by construction and its loader rejects any other value, so no row can reach
	// here while that guard holds. Said plainly so this does not read as an arm
	// somebody forgot to test - it is reachable only by adding a kind to the enum
	// without adding an arm, which is the case it exists for.
	return nil, fmt.Errorf(
		"ingest: cannot index session %q: its indexer reported the unhandled source kind %q.\n"+
			"What went wrong: a transcript source kind was added without teaching the dispatch what to do with it.\n"+
			"Where: ingest.indexWithSourceKind, for harness %s.\n"+
			"When: at the INDEX stage.\n"+
			"Means: no entries were indexed for this session; the run fails loudly rather than storing an empty transcript.\n"+
			"Fix: add a case for the new kind in indexWithSourceKind.",
		session.SessionID, sourceKind, session.Harness)
}

// sessionFromWorkerResult reconstructs the DiscoveredSession carried by a workerResult.
// The session fields needed downstream (SessionID, Harness, ParentUUID, SourceFormat,
// SourcePath) are preserved on result and meta; we recover them here.
// workerMetadataJSON returns the metadata bytes the index path uses directly
// instead of reading the metadata file back: the bytes the worker committed
// when it published a pair this run, or the exact bytes a stored fallback
// already validated when it committed nothing.
func workerMetadataJSON(wr *workerResult) []byte {
	if len(wr.retainedMetadataJSON) != 0 {
		return wr.retainedMetadataJSON
	}
	if wr.artifact != nil {
		return wr.artifact.MetadataJSON
	}
	return nil
}

func sessionFromWorkerResult(wr workerResult) DiscoveredSession {
	var parentUUID *SessionID
	if wr.result.ParentUUID != nil {
		pid := *wr.result.ParentUUID
		parentUUID = &pid
	}
	var sourceFormat SourceFormat
	var sourcePath ResolvedPath
	if wr.meta != nil {
		sourceFormat = SourceFormat(wr.meta.Source.Format)
		if wr.meta.Source.FilePath != "" {
			sourcePath = ResolvedPath(wr.meta.Source.FilePath)
		}
	}
	return DiscoveredSession{
		ContentOmitted: captureContentOmitted(wr.meta),
		EventSeq:       wr.eventSeq,
		SessionID:      wr.result.SessionID,
		Harness:        wr.result.Harness,
		ParentUUID:     parentUUID,
		// The operational edge travels with the result so downstream stages
		// never re-derive scheduling from the logical evidence.
		SchedulingParentID: wr.schedulingParentID,
		SourceFormat:       sourceFormat,
		SourcePath:         sourcePath,
		// Without this a directory-based harness indexes nothing on the drain-loop
		// pass: the caller replaces SourcePath with the written copy's path, and a
		// root derived from that points into the output tree. The stale-index sweep
		// then recovers the session later in the same run, so the cost is a wasted
		// pass and a misleading skipped row rather than an empty session - measured,
		// after an earlier comment here claimed otherwise.
		OriginalRoot:     wr.originalRoot,
		TranscriptOrigin: wr.transcriptOrigin,
	}
}

// moveSessionFiles leaves children at their stored locations until they are
// individually repaired. Only named session artifacts and its debug directory
// belong to this session; unrelated destination members are never replaced.
func (p *Pipeline) moveSessionFiles(src, dst, sessionID string) error {
	if err := p.fs.MkdirAll(dst, defaults.PrivateDirPerm); err != nil {
		return err
	}
	var paths []string
	if err := p.fs.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == src {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		// filepath.Rel yields native separators from the real filesystem
		// (backslash on Windows) but forward slashes from the MemFS test
		// double used throughout this package's tests. Normalize once for the
		// "under debug/" prefix comparisons so both inputs match a hardcoded
		// forward-slash literal; the un-normalized rel is still what gets
		// appended to paths and joined below, since filepath.Join/Clean accept
		// either separator and rewrite to native on every platform.
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != defaults.DirDebug.String() && !strings.HasPrefix(relSlash, defaults.DirDebug.String()+"/") {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(rel, sessionID+"--") || strings.HasPrefix(relSlash, defaults.DirDebug.String()+"/") {
			paths = append(paths, rel)
		}
		return nil
	}); err != nil {
		return err
	}
	// Check all collisions before moving any files.
	for _, rel := range paths {
		if _, err := p.fs.Stat(filepath.Join(dst, rel)); err == nil {
			oldData, err := p.fs.ReadFile(filepath.Join(src, rel))
			if err != nil {
				return err
			}
			newData, err := p.fs.ReadFile(filepath.Join(dst, rel))
			if err != nil {
				return err
			}
			if !bytes.Equal(oldData, newData) {
				return fmt.Errorf("repair artifacts: destination file %s conflicts with stored session %s; prior files retained; reconcile the duplicate file and retry ingest", filepath.Join(dst, rel), sessionID)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, rel := range paths {
		target := filepath.Join(dst, rel)
		if err := p.fs.MkdirAll(filepath.Dir(target), defaults.PrivateDirPerm); err != nil {
			return err
		}
		if err := p.fs.Rename(filepath.Join(src, rel), target); err != nil {
			return err
		}
	}
	return nil
}

// cleanOrphans removes .tmp-* directories from the output dir root.
// COUPLING (M14): This scan location must match the tmpDir placement in processSession().
// Currently both use outputDir as the parent. Changing one without the other will
// leave orphans or delete valid directories.
func (p *Pipeline) cleanOrphans() {
	outputDir := string(p.config.OutputDir)
	entries, err := p.fs.ReadDir(outputDir)
	if err != nil {
		return // output dir may not exist yet
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), defaults.TempDirPrefix) {
			orphanPath := fmt.Sprintf("%s/%s", outputDir, entry.Name())
			_ = p.fs.RemoveAll(orphanPath) // best-effort: cleanOrphans is advisory; Temporal retries will supersede orphans
		}
	}
}

func (p *Pipeline) runStreamedDownstream(ctx context.Context, indexedCh <-chan indexedMeta, prog *ProgressState, total int, logPrefix string, writeLane *storeWriteLane) (result streamedDownstreamResult) {
	result.Days = make(map[string]bool)
	if p.hasStoredMetricRefresh() {
		// Persistent maintenance runs once over stored pages after all index
		// writers finish, avoiding a second capture of newly indexed sessions.
		for im := range indexedCh {
			if im.startMs > 0 {
				result.Days[time.UnixMilli(im.startMs).UTC().Format("2006-01-02")] = true
			}
		}
		return result
	}
	var computeDuration time.Duration
	var annotateDuration time.Duration
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageCompute, Total: total})
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageAnnotate, Total: total})
	defer func() {
		result.ComputeDuration = computeDuration
		result.AnnotateDuration = annotateDuration
	}()

	profiled, useProfile := p.classifier.(ProfiledSessionClassifier)
	buffered, useBuffered := p.classifier.(BufferedSessionClassifier)
	var bufferedPending []SessionAnnotationBatch
	bufferedPendingWrites := 0
	// The lane's idle-wait fallback: a batch flushes when it is full, or
	// when the configured interval passes on the lane's idle wait. The timer
	// is armed on admission and observed only in the receive wait below, so
	// a filling batch never flushes early and a slow input cannot leave the
	// writer waiting on a batch that never fills.
	flushInterval := p.writeConfig().FlushInterval()
	var flushTimer *time.Timer
	var flushTimerC <-chan time.Time
	stopFlushTimer := func() {
		if flushTimer == nil {
			return
		}
		if !flushTimer.Stop() {
			select {
			case <-flushTimer.C:
			default:
			}
		}
		flushTimer = nil
		flushTimerC = nil
	}
	armFlushTimer := func() {
		if !useBuffered || len(bufferedPending) == 0 || flushTimer != nil {
			return
		}
		flushTimer = time.NewTimer(flushInterval)
		flushTimerC = flushTimer.C
	}
	recordAnnotationResult := func(batchResult SessionAnnotationBatchResult, outcome AnnotationSessionOutcome) {
		p.recordAnnotationOutcome(ctx, outcome)
		if batchResult.Err != nil {
			slog.Warn(logPrefix+": annotate indexed session",
				"session_id", batchResult.SessionID,
				"error", batchResult.Err,
				"what", "failed to annotate a session after its metrics step finished",
				"why", "the classifier or annotation store returned an error for this session",
				"user_impact", "this session may lack quality annotations in the web UI until ingest is run again",
				"how_to_fix", "re-run peasant harvest index --all; if the error repeats, inspect the named session and database")
		}
		result.AnnotateDone++
		emitAdvance(prog, StageAnnotate, 1, total)
	}
	flushBuffered := func() {
		if len(bufferedPending) == 0 {
			return
		}
		stopFlushTimer()
		annotateStarted := time.Now()
		var flushed []SessionAnnotationBatchResult
		p.runStoreWrite(writeLane, StageAnnotate, func() {
			flushed = buffered.FlushAnnotationBatches(ctx, bufferedPending, p.config.IndexProfiler)
		})
		annotateDuration += time.Since(annotateStarted)
		if len(flushed) > len(bufferedPending) {
			flushed = flushed[:len(bufferedPending)]
		}
		for i, batchResult := range flushed {
			recordAnnotationResult(batchResult, flushedAnnotationOutcome(bufferedPending[i], batchResult))
		}
		if len(flushed) < len(bufferedPending) {
			for _, batch := range bufferedPending[len(flushed):] {
				missing := SessionAnnotationBatchResult{
					SessionID: batch.SessionID,
					Err:       fmt.Errorf("%s: annotation batch flush returned %d result(s) for %d session batch(es)", logPrefix, len(flushed), len(bufferedPending)),
				}
				recordAnnotationResult(missing, flushedAnnotationOutcome(batch, missing))
			}
		}
		bufferedPending = bufferedPending[:0]
		bufferedPendingWrites = 0
	}
	defer stopFlushTimer()
	processBatch := func(batch []indexedMeta) bool {
		if len(batch) == 0 || ctx.Err() != nil {
			return false
		}
		ids := make([]SessionID, 0, len(batch))
		for _, im := range batch {
			ids = append(ids, im.session.SessionID)
			if im.startMs > 0 {
				day := time.Unix(im.startMs/1000, 0).UTC().Format("2006-01-02")
				result.Days[day] = true
			}
		}
		if p.analyzer != nil {
			computeStarted := time.Now()
			var n int
			var err error
			p.runStoreWrite(writeLane, StageCompute, func() {
				n, ids, err = p.computeReadyMetrics(ctx, ids)
			})
			computeDuration += time.Since(computeStarted)
			if err != nil {
				slog.Warn(logPrefix+": compute metrics for indexed sessions",
					"session_count", len(ids),
					"error", err,
					"what", "failed to compute metrics after indexed sessions became ready",
					"why", "the metrics engine or metrics store returned an error for this session batch",
					"user_impact", "these sessions can be indexed but may not show fresh metrics or quality annotations until ingest is run again",
					"how_to_fix", "re-run peasant harvest index --all; if the error repeats, inspect the named session and database")
			}
			result.Computed += n
		}
		result.ComputeDone += len(batch)
		emitAdvance(prog, StageCompute, len(batch), total)

		if p.classifier != nil {
			p.config.IndexProfiler.RecordAnnotationCandidates(len(ids))
			if ctx.Err() != nil {
				return false
			}
			if useBuffered {
				profiler := p.config.IndexProfiler
				for _, sid := range ids {
					if ctx.Err() != nil {
						return false
					}
					annotateStarted := time.Now()
					batch, err := buffered.PrepareAnnotations(ctx, sid, profiler)
					annotateDuration += time.Since(annotateStarted)
					if err != nil {
						recordAnnotationResult(SessionAnnotationBatchResult{SessionID: sid, Err: err}, AnnotationSessionPreparationFailed)
						continue
					}
					if batch.SessionID == "" {
						batch.SessionID = sid
					}
					if outcome, done := preparedAnnotationOutcome(batch); done {
						recordAnnotationResult(SessionAnnotationBatchResult{SessionID: batch.SessionID}, outcome)
						continue
					}
					bufferedPending = append(bufferedPending, batch)
					bufferedPendingWrites += len(batch.Writes)
					if len(bufferedPending) >= annotationFlushSessionLimit || bufferedPendingWrites >= annotationFlushWriteLimit {
						flushBuffered()
					} else {
						armFlushTimer()
					}
				}
				return true
			}
			for _, sid := range ids {
				if ctx.Err() != nil {
					return false
				}
				annotateStarted := time.Now()
				var err error
				p.runStoreWrite(writeLane, StageAnnotate, func() {
					if useProfile && p.config.IndexProfiler != nil {
						err = profiled.AnnotateWithProfile(ctx, sid, p.config.IndexProfiler)
					} else {
						err = p.classifier.Annotate(ctx, sid)
					}
				})
				annotateDuration += time.Since(annotateStarted)
				p.recordAnnotationOutcome(ctx, unbufferedAnnotationOutcome(err))
				if err != nil {
					slog.Warn(logPrefix+": annotate indexed session",
						"session_id", sid,
						"error", err,
						"what", "failed to annotate a session after its metrics step finished",
						"why", "the classifier or annotation store returned an error for this session",
						"user_impact", "this session may lack quality annotations in the web UI until ingest is run again",
						"how_to_fix", "re-run peasant harvest index --all; if the error repeats, inspect the named session and database")
				}
				result.AnnotateDone++
				emitAdvance(prog, StageAnnotate, 1, total)
			}
		}
		return true
	}

	// The compute/annotate grouping below is not a write budget (see the const
	// declaration), so it keeps its own bound rather than the write caps.
	pending := make([]indexedMeta, 0, downstreamIndexBatchLimit)

receiveLoop:
	for {
		var im indexedMeta
		select {
		case next, ok := <-indexedCh:
			if !ok {
				break receiveLoop
			}
			im = next
		case <-flushTimerC:
			flushTimer = nil
			flushTimerC = nil
			flushBuffered()
			continue
		}
		pending = append(pending, im)
	drainReady:
		for len(pending) < downstreamIndexBatchLimit {
			select {
			case next, ok := <-indexedCh:
				if !ok {
					break drainReady
				}
				pending = append(pending, next)
			default:
				break drainReady
			}
		}
		if !processBatch(pending) {
			return
		}
		pending = pending[:0]
	}
	flushBuffered()
	return
}

// indexComputeAndFinalize runs the shared INDEX, COMPUTE, CLEANUP, REPORT, and AUDIT
// stages for both normal ingest and reindex pipelines.
//
// Parameters:
//   - indexSessions: sessions to index (from EXTRACT+WRITE or reindex scan)
//   - sessionResults: per-session outcomes from upstream processing
//   - storeErr: non-nil if DB insert failed in an earlier stage
//   - start: pipeline start time (for Duration and AUDIT)
//   - priorIndexLogEntries: pre-existing index log entries from caller (e.g. fallback entries from reindex); may be nil
//   - outcome: IndexOutcomeIndexed (normal ingest) or IndexOutcomeReindexed (reindex)
//   - logPrefix: "pipeline" or "reindex" for structured log messages
func (p *Pipeline) indexComputeAndFinalize(
	ctx context.Context,
	indexSessions []indexedMeta,
	priorIndexed []indexedMeta,
	sessionResults []SessionResult,
	storeErr error,
	start time.Time,
	priorIndexLogEntries []IndexLogEntry,
	outcome IndexOutcome,
	logPrefix string,
	priorDownstream *streamedDownstreamResult,
	refusedKinds []RecordKindRefusal,
) (*PipelineResult, error) {
	prog := p.config.Progress
	sessionResults = p.appendUnroutedRepairFailures(sessionResults)

	// INDEX session_entries (best-effort, non-fatal).
	// successfullyIndexed tracks successfully stored index results. Persistent
	// downstream maintenance also checks sessions from earlier invocations.
	indexed := 0
	successfullyIndexed := make([]SessionID, 0, len(priorIndexed)+len(indexSessions))
	remainingSuccessfullyIndexed := make([]SessionID, 0, len(indexSessions))
	var retainedUnknown []RetainedUnknownKindCount
	for _, im := range priorIndexed {
		if im.indexed {
			retainedUnknown = append(retainedUnknown, im.retainedUnknown...)
			indexed++
			successfullyIndexed = append(successfullyIndexed, im.session.SessionID)
		}
	}
	// priorDone is the count of sessions already processed by indexLoop() goroutine.
	// KindStart for StageIndex was emitted before the goroutines launched; we must NOT
	// re-emit KindStart here (it resets Done to 0, wiping goroutine progress).
	// Instead, if there are additional stale sessions, update the total via KindAdvance.
	priorDone := len(priorIndexed)
	indexLogEntries := append([]IndexLogEntry(nil), priorIndexLogEntries...)
	if len(indexSessions) > 0 {
		emitAdvance(prog, StageIndex, 0, priorDone+len(indexSessions))
	}
	if p.indexers != nil && p.metricsStore != nil {
		indexProfileStart := time.Now()
		// Streamed work has already completed; its index log carries the
		// bytes actually parsed. Unknown prior sizes make the total unknown.
		sizes := make(map[SessionID]int64, len(indexSessions))
		var totalBytes, priorBytes int64
		logger := p.progressLogger
		if logger == nil {
			logger = slog.Default()
		}
		known := prog != nil && indexProgressLogsPaired(logger, len(priorIndexLogEntries), priorDone)
		if known {
			for _, log := range priorIndexLogEntries {
				if log.Bytes == nil || *log.Bytes <= 0 || *log.Bytes > int64(^uint64(0)>>1)-priorBytes {
					known = false
					break
				}
				priorBytes += *log.Bytes
			}
		}
		if known {
			totalBytes = priorBytes
			for _, im := range indexSessions {
				if im.session.Harness == HarnessOpenCode && im.session.TranscriptOrigin == TranscriptOriginFile && im.session.OriginalRoot != "" {
					totalBytes = 0
					break
				}
				size := p.indexProfileBytes(im)
				if size <= 0 || size > int64(^uint64(0)>>1)-totalBytes {
					totalBytes = 0
					break
				}
				sizes[im.session.SessionID] = size
				totalBytes += size
			}
		}
		emitProgress(prog, ProgressEvent{Kind: KindAdvance, Stage: StageIndex, BytesTotal: totalBytes, BytesDelta: priorBytes})
		batchIndexed, batchLogs, batchRefused := p.indexBatch(ctx, indexSessions, outcome, logPrefix, func(im indexedMeta) {
			emitProgress(prog, ProgressEvent{Kind: KindAdvance, Stage: StageIndex, Delta: 1, Total: priorDone + len(indexSessions), BytesDelta: sizes[im.session.SessionID]})
		})
		refusedKinds = append(refusedKinds, batchRefused...)
		for i, result := range batchIndexed {
			if result.indexed {
				retainedUnknown = append(retainedUnknown, result.retainedUnknown...)
				indexed++
				successfullyIndexed = append(successfullyIndexed, result.session.SessionID)
				remainingSuccessfullyIndexed = append(remainingSuccessfullyIndexed, result.session.SessionID)
			}
			if batchLogs[i].SessionID != "" {
				indexLogEntries = append(indexLogEntries, batchLogs[i])
			}
		}
		p.recordIndexProfileStage(StageIndex, indexProfileStart, len(batchIndexed), len(indexSessions))
	}
	// A stored-content repair counts as indexed work once per session; a
	// session that was also indexed by the ordinary path is not counted twice.
	if len(p.contentRecoveries) > 0 {
		counted := make(map[SessionID]bool, len(successfullyIndexed))
		for _, sid := range successfullyIndexed {
			counted[sid] = true
		}
		for sid := range p.contentRecoveries {
			if !counted[sid] {
				indexed++
			}
		}
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageIndex, Done: indexed, Total: len(priorIndexed) + len(indexSessions)})
	p.reportUnrecoveredContent(ctx)

	// Persist index_log entries (best-effort).
	indexLogProfileStart := time.Now()
	indexLogStored := len(indexLogEntries) == 0 || p.indexLogger != nil
	if p.indexLogger != nil {
		for _, entry := range indexLogEntries {
			if err := p.indexLogger.LogIndexEntry(ctx, entry); err != nil {
				indexLogStored = false
				slog.Warn(logPrefix+": log index entry", "session_id", entry.SessionID, "error", err)
			}
		}
	}
	p.recordIndexProfileStage(StageIndexLog, indexLogProfileStart, len(indexLogEntries), len(indexLogEntries))

	// COMPUTE metrics + insights (best-effort, non-fatal).
	// Persistent stores inspect bounded pages even when no session needed indexing.
	computed := 0
	computeAlreadyDone := 0
	annotateAlreadyDone := 0
	streamedComputeDuration := time.Duration(0)
	streamedAnnotateDuration := time.Duration(0)
	streamedDaySet := make(map[string]bool)
	if priorDownstream != nil {
		computed = priorDownstream.Computed
		computeAlreadyDone = priorDownstream.ComputeDone
		annotateAlreadyDone = priorDownstream.AnnotateDone
		streamedComputeDuration = priorDownstream.ComputeDuration
		streamedAnnotateDuration = priorDownstream.AnnotateDuration
		for day := range priorDownstream.Days {
			streamedDaySet[day] = true
		}
	}
	computeProfileStart := time.Now()
	storedRefresh := p.hasStoredMetricRefresh()
	var storedChecked, storedAnnotated int
	var refreshedDays map[string]bool
	var readyForAnnotations []SessionID
	if priorDownstream == nil {
		emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageCompute, Total: len(successfullyIndexed)})
	} else if len(indexSessions) > 0 {
		emitAdvance(prog, StageCompute, 0, computeAlreadyDone+len(indexSessions))
	}
	if storedRefresh {
		var n int
		n, storedChecked, storedAnnotated, refreshedDays = p.refreshStoredMetrics(ctx)
		computed += n
	}
	hasComputeWork := len(indexSessions) > 0 || len(priorIndexed) > 0 || len(refreshedDays) > 0
	if p.analyzer != nil && hasComputeWork {
		computeTargets := successfullyIndexed
		if priorDownstream != nil {
			computeTargets = remainingSuccessfullyIndexed
		}
		if !storedRefresh && len(computeTargets) > 0 {
			n, ready, err := p.computeReadyMetrics(ctx, computeTargets)
			readyForAnnotations = ready
			if err != nil {
				slog.Warn(logPrefix+": compute metrics", "error", err)
			}
			computed += n
		}

		// Compute insights (daily summaries) for affected days.
		// Derive days from both drain-loop indexed and stale-session indexed metas
		// so this works even when p.store is nil (e.g. WithIndexers+WithAnalyzer only).
		daySet := make(map[string]bool)
		for day := range refreshedDays {
			daySet[day] = true
		}
		for _, im := range priorIndexed {
			if priorDownstream != nil && im.indexed {
				continue
			}
			if im.startMs > 0 {
				day := time.Unix(im.startMs/1000, 0).UTC().Format("2006-01-02")
				daySet[day] = true
			}
		}
		for day := range streamedDaySet {
			daySet[day] = true
		}
		for _, im := range indexSessions {
			if im.startMs > 0 {
				day := time.Unix(im.startMs/1000, 0).UTC().Format("2006-01-02")
				daySet[day] = true
			}
		}
		if len(daySet) > 0 {
			days := make([]string, 0, len(daySet))
			for d := range daySet {
				days = append(days, d)
			}
			if err := p.analyzer.ComputeInsights(ctx, days); err != nil {
				slog.Warn(logPrefix+": compute insights", "error", err)
			}
		}
	}
	computeDoneTotal := len(successfullyIndexed)
	if priorDownstream != nil {
		computeDoneTotal = computeAlreadyDone + len(indexSessions)
	}
	if storedRefresh {
		computeDoneTotal = storedChecked
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageCompute, Done: computeDoneTotal, Total: computeDoneTotal})
	p.config.IndexProfiler.RecordStage(StageCompute, streamedComputeDuration+time.Since(computeProfileStart), computeDoneTotal, computeDoneTotal)

	// ANNOTATE sessions (best-effort, non-fatal).
	annotateProfileStart := time.Now()
	annotateDoneTotal := annotateAlreadyDone
	annotateTotal := len(successfullyIndexed)
	if priorDownstream != nil {
		annotateTotal = annotateAlreadyDone + len(indexSessions)
	}
	if priorDownstream == nil {
		emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageAnnotate, Total: len(successfullyIndexed)})
	} else if annotateTotal > annotateAlreadyDone {
		emitAdvance(prog, StageAnnotate, 0, annotateTotal)
	}
	if !storedRefresh && p.classifier != nil && len(successfullyIndexed) > 0 {
		annotateTargets := successfullyIndexed
		if priorDownstream != nil {
			annotateTargets = remainingSuccessfullyIndexed
		}
		if p.analyzer != nil {
			annotateTargets = readyForAnnotations
		}
		if len(annotateTargets) > 0 {
			annotateProg := prog
			if priorDownstream != nil {
				annotateProg = nil
			}
			if err := p.stageAnnotate(ctx, annotateTargets, annotateProg); err != nil {
				slog.Warn(logPrefix+": annotate sessions", "error", err)
			}
			if priorDownstream != nil {
				for range annotateTargets {
					annotateDoneTotal++
					emitAdvance(prog, StageAnnotate, 1, annotateTotal)
				}
			}
		}
	}
	if priorDownstream == nil {
		annotateDoneTotal = len(successfullyIndexed)
	} else if p.classifier == nil {
		annotateDoneTotal = annotateTotal
	}
	if storedRefresh {
		annotateDoneTotal = storedAnnotated
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageAnnotate, Done: annotateDoneTotal, Total: annotateDoneTotal})
	p.config.IndexProfiler.RecordStage(StageAnnotate, streamedAnnotateDuration+time.Since(annotateProfileStart), annotateDoneTotal, annotateDoneTotal)

	// Every step that handles sessions is behind the run here.
	cutShort := ctx.Err() != nil

	// CLEANUP orphan .tmp-* directories.
	cleanupProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageCleanup})
	p.cleanOrphans()
	// Clean up orphan project rows (projects with no remaining sessions).
	// Best-effort: non-fatal; projects from deleted/pruned sessions are removed
	// so that daily_summary_by_project and the session viewer remain consistent.
	p.cleanupOrphanProjects(ctx, logPrefix)
	// Collect unreferenced image files once, after the last activation of the
	// run. A run that never reaches this stage leaves them for the next one.
	p.collectUnreferencedImages(ctx, logPrefix)
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageCleanup})
	p.recordIndexProfileStage(StageCleanup, cleanupProfileStart, 1, 1)

	// REPORT.
	reportProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageReport})
	pipelineResult := &PipelineResult{
		Sessions:             sessionResults,
		Duration:             time.Since(start),
		IndexLog:             indexLogEntries,
		DiscoveryDiagnostics: p.discoveryDiagnostics,
		ScopeReport:          p.scopeReport,
		CutShort:             cutShort,
	}
	pipelineResult.Summary.StoreError = storeErr
	pipelineResult.Summary.Indexed = indexed
	pipelineResult.Summary.Computed = computed
	pipelineResult.Summary.HarvesterVersions = maps.Clone(p.versionTargets())
	pipelineResult.Summary.MetadataVersion = int(CurrentSchemaVersion)
	pipelineResult.Summary.ReminedEvidenceRecords = p.reminedEvidence
	pipelineResult.Summary.OriginResolve = p.originResolve
	pipelineResult.Summary.OriginResolveError = p.originResolveErr
	if p.contentCaptureStoppedOnBudget {
		pipelineResult.Summary.ContentCaptureRemaining = p.contentCaptureRemaining
	}
	pipelineResult.Summary.RebuiltFromFiles = p.rebuiltFromFiles
	pipelineResult.Summary.RebuildSkipped = p.rebuildStale
	pipelineResult.Summary.RefusedRecordKinds = AggregateRecordKindRefusals(refusedKinds)
	pipelineResult.Summary.RetainedUnknownKinds = aggregateRetainedUnknownCounts(retainedUnknown)
	pipelineResult.IndexCoverage = p.resolveIndexCoverage(ctx, indexLogEntries, logPrefix)
	p.markStored(sessionResults, indexLogEntries)
	for _, sr := range sessionResults {
		if sr.Failure() != nil {
			pipelineResult.Summary.Errors++
			continue
		}
		if sr.ExcludedBySelection {
			pipelineResult.Summary.ExcludedBySelection++
			continue
		}
		switch sr.Status {
		case DiffNew:
			pipelineResult.Summary.New++
		case DiffUpdated:
			pipelineResult.Summary.Updated++
		case DiffUnchanged:
			pipelineResult.Summary.Unchanged++
		case DiffActive:
			pipelineResult.Summary.Active++
		}
	}

	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageReport, Done: len(pipelineResult.Sessions), Total: len(pipelineResult.Sessions)})
	p.recordIndexProfileStage(StageReport, reportProfileStart, len(pipelineResult.Sessions), len(pipelineResult.Sessions))

	// AUDIT — write ingest_log entry (best-effort, non-fatal). The run row,
	// its stage rows and the stage retention commit in one transaction; the
	// outcome rows follow in bounded batches.
	auditProfileStart := time.Now()
	auditAt := auditProfileStart.UnixMilli()
	outcomes := p.runOutcomes(sessionResults, indexLogEntries, auditAt)
	census := refreshCensus(outcomes, indexLogEntries)
	pipelineResult.Census = &census
	if p.writeLaneStats != nil {
		lane := p.writeLaneStats.Snapshot()
		pipelineResult.WriteLane = &lane
	}
	p.auditWritten = true
	if p.logger != nil {
		finishedAt := time.Now().UnixMilli()
		logEntry := IngestLogEntry{
			Outcomes:        outcomes,
			Stages:          p.profileStages(),
			StartedAt:       start.UnixMilli(),
			FinishedAt:      &finishedAt,
			SessionsNew:     pipelineResult.Summary.New,
			SessionsUpdated: pipelineResult.Summary.Updated,
			// The stored log keeps its meaning: excluded sessions stay in
			// unchanged so a run's stored counts add up to its session total.
			SessionsUnchanged: pipelineResult.Summary.Unchanged + pipelineResult.Summary.ExcludedBySelection,
			SessionsError:     pipelineResult.Summary.Errors,
			IndexedCount:      pipelineResult.Summary.Indexed,
			ComputedCount:     pipelineResult.Summary.Computed,
			SourcePath:        collectSourcePaths(p.config.Sources),
		}
		if err := p.logger.LogIngestRun(ctx, logEntry); err != nil {
			slog.Warn(logPrefix+": log ingest run", "error", err)
		} else {
			pipelineResult.CensusStored = indexLogStored
		}
	}
	p.recordIndexProfileStage(StageAudit, auditProfileStart, 1, 1)

	// CLAIM — assign local ownership of the sessions this run wrote. Local,
	// best-effort, and never fatal: the artifacts are already stored and a
	// later claim can retry.
	p.claimRunSessions(ctx, logPrefix, sessionResults)

	return pipelineResult, nil
}

// makeIndexLogEntry creates an IndexLogEntry from an indexedMeta with the given outcome.
func (p *Pipeline) makeIndexLogEntry(im indexedMeta, outcome IndexOutcome, entriesCount int, startMs int64, reason *string, errMsg *string) IndexLogEntry {
	finishedAt := time.Now().UnixMilli()
	var sourcePath *string
	if sp := string(im.session.SourcePath); sp != "" {
		sourcePath = &sp
	}
	var originalRoot *string
	if or := string(im.session.OriginalRoot); or != "" {
		originalRoot = &or
	}
	target := p.sessionVersionTarget(im.session)
	var indexVersion *int
	if declared := target.IndexVersion; declared > 0 {
		indexVersion = &declared
	}
	return IndexLogEntry{
		SessionID:      im.session.SessionID,
		Harness:        im.session.Harness,
		Outcome:        outcome,
		IndexerVersion: target.IndexerVersion,
		IndexVersion:   indexVersion,
		EntriesCount:   entriesCount,
		SourcePath:     sourcePath,
		OriginalRoot:   originalRoot,
		Reason:         reason,
		StartedAt:      startMs,
		FinishedAt:     &finishedAt,
		ErrorMessage:   errMsg,
	}
}

// sessionMetadataResult holds the parsed output of readSessionMetadata.
type sessionMetadataResult struct {
	session            DiscoveredSession
	startMs            int64
	transcriptPath     string
	originalSourcePath string // Source.FilePath from metadata (may be empty)
	refreshMetadata    bool   // Historical schema requires native evidence.
}

// readSessionMetadata reads and parses a metadata JSON file for a session in
// the given host directory, reconstructing a DiscoveredSession. Missing metadata
// or transcript returns nil. Incompatible versions and non-missing I/O failures
// return errors; corrupt historic content can use validated stored recovery.
//
// The logPrefix parameter is used for structured log messages on parse errors.
func (p *Pipeline) readSessionMetadata(hostDir string, sid SessionID, logPrefix string) (*sessionMetadataResult, error) {
	metaFilename := fmt.Sprintf("%s%s", sid, defaults.MetadataSuffix)
	metaPath := fmt.Sprintf("%s/%s/%s", hostDir, sid, metaFilename)
	data, err := p.fs.ReadFile(metaPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		readErr := managedInputIOError(p.managedRelativePath(metaPath), err)
		p.reportMetadataRefusal(string(sid), readErr)
		slog.Warn(logPrefix+": managed metadata unreadable", "session_id", sid, "error", readErr)
		return nil, readErr
	}

	// Name the file the way every other reporter names it: relative to the
	// managed output directory. Diagnostics collapse by whole-value equality,
	// so an absolute spelling here is the one difference that turns a single
	// refusal, refused again by the index selection, into two warnings.
	meta, err := decodeManagedMetadata(data, p.managedRelativePath(metaPath))
	if err != nil {
		if isMetadataCompatibilityError(err) {
			p.reportMetadataRefusal(string(sid), err)
			slog.Warn(logPrefix+": incompatible metadata", "session_id", sid, "error", err)
			return nil, err
		}
		// Historic corrupt content can recover through the validated managed
		// envelope and compatible DB state. It is not a compatibility refusal.
		slog.Warn(logPrefix+": corrupt metadata; attempting stored recovery", "session_id", sid, "error", err)
		return nil, nil
	}

	// Determine SourceFormat from metadata.
	sourceFormat := meta.Source.Format
	if sourceFormat == "" {
		return nil, nil
	}

	// Build transcript path from output dir.
	transcriptPath := fmt.Sprintf("%s/%s/%s--transcript.%s",
		hostDir, sid, sid, string(sourceFormat))

	// Verify transcript exists.
	if _, err := p.fs.Stat(transcriptPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		readErr := managedInputIOError(transcriptPath, err)
		p.reportMetadataRefusal(string(sid), readErr)
		slog.Warn(logPrefix+": managed transcript unreadable", "session_id", sid, "error", readErr)
		return nil, readErr
	}

	// Look up OriginalRoot from config source paths for this provider,
	// matching the recorded source path when multiple roots are configured.
	var originalRoot ResolvedPath
	if cfg, ok := p.config.Sources[Harness(meta.ModelHarness)]; ok && len(cfg.Paths) > 0 {
		if meta.Source.FilePath != "" {
			if matched, found := enumeratedSourceRoot(cfg, ResolvedPath(meta.Source.FilePath)); found {
				originalRoot = matched
			}
		}
		if originalRoot == "" {
			originalRoot = cfg.Paths[0]
		}
	}

	ds := DiscoveredSession{
		ContentOmitted: captureContentOmitted(meta),
		SessionID:      sid,
		Harness:        Harness(meta.ModelHarness),
		SourcePath:     ResolvedPath(transcriptPath),
		SourceFormat:   sourceFormat,
		OriginalRoot:   originalRoot,
	}
	if ds.Harness == HarnessOpenCode && sourceFormat == SourceFormatJSON && !p.config.DryRun {
		transcriptData, readErr := p.fs.ReadFile(transcriptPath)
		if readErr != nil {
			if errors.Is(readErr, fs.ErrNotExist) {
				return nil, nil
			}
			readErr = managedInputIOError(transcriptPath, readErr)
			p.reportMetadataRefusal(string(sid), readErr)
			slog.Warn(logPrefix+": managed transcript unreadable", "session_id", sid, "error", readErr)
			return nil, readErr
		}
		recognition, recognitionErr := captureOpenCodeProjectionRecognition(transcriptData, sid)
		if recognitionErr != nil {
			p.reportMetadataRefusal(string(sid), recognitionErr)
			slog.Warn(logPrefix+": managed OpenCode projection is corrupt", "session_id", sid, "transcript_path", transcriptPath, "error", recognitionErr, "impact", "recovery stopped before legacy fallback so existing index state is not replaced with an empty corpus", "fix", "re-run harvest to regenerate the managed transcript")
			return nil, recognitionErr
		}
		ds.TranscriptOrigin = recognition.origin
		ds.openCodeRecognition = recognition
	}
	if meta.ParentUUID != nil {
		ds.ParentUUID = meta.ParentUUID
	}

	refreshMetadata := metadataNeedsNativeRefresh(meta.SchemaVersion)
	if refreshMetadata && meta.AdapterVersion != nil {
		target := p.versionTargets()[meta.ModelHarness].AdapterVersion
		if *meta.AdapterVersion > target {
			// The same file, spelled the way every other reporter spells it, so
			// this refusal collapses with the same refusal from another path.
			adapterErr := &AdapterVersionError{Path: p.managedRelativePath(metaPath), Version: *meta.AdapterVersion, Target: target}
			p.reportMetadataRefusal(string(sid), adapterErr)
			slog.Warn(logPrefix+": retaining newer adapter output", "session_id", sid, "error", adapterErr)
			refreshMetadata = false
		}
	}
	return &sessionMetadataResult{
		session:            ds,
		startMs:            meta.Timestamp.Start,
		transcriptPath:     transcriptPath,
		originalSourcePath: meta.Source.FilePath,
		refreshMetadata:    refreshMetadata,
	}, nil
}

// reconstructFromMetadata attempts to reconstruct a DiscoveredSession from
// peasant-sync metadata for a session that needs re-indexing (stale index_version).
// Returns the reconstructed session, the start timestamp, and the transcript path.
// Missing input returns (nil, 0, "", nil). Unreadable metadata returns an error
// that prohibits fallback reconstruction from native source information.
//
// The database location is authoritative: when it records the session, only
// that directory is read, and a missing metadata file there is missing input,
// not a reason to search the tree. The full directory scan runs only when the
// database has no location for the session (e.g. pre-DB ingestion data) or the
// lookup itself failed.
func (p *Pipeline) reconstructFromMetadata(ctx context.Context, sid SessionID) (*DiscoveredSession, int64, string, error) {
	return p.reconstructFromMetadataIn(ctx, sid, nil)
}

// reconstructFromMetadataIn is reconstructFromMetadata answering stored
// location reads from snap when it holds the session. It writes no shared
// pipeline state, so maintenance passes call it from parallel workers.
func (p *Pipeline) reconstructFromMetadataIn(ctx context.Context, sid SessionID, snap locationSnapshot) (*DiscoveredSession, int64, string, error) {
	if err := p.checkStoredMetadataCompatibilityIn(ctx, sid, nil, snap); err != nil {
		return nil, 0, "", err
	}
	outputDir := string(p.config.OutputDir)

	// Fast path: query DB for the session's host_slug and parent_id.
	if p.metricsStore != nil {
		hostSlug, parentID, lookupErr := p.storedLocation(ctx, sid, snap)
		if lookupErr != nil {
			slog.Warn("pipeline: lookup session location", "session_id", sid, "error", lookupErr)
			// Fall through to full scan below.
		} else if hostSlug != "" {
			hostDir := fmt.Sprintf("%s/%s", outputDir, hostSlug)
			if parentID == "" {
				// Flat layout: {hostSlug}/{sid}/
				result, err := p.readSessionMetadata(hostDir, sid, "pipeline")
				if err != nil {
					return nil, 0, "", err
				}
				if result != nil {
					return &result.session, result.startMs, result.transcriptPath, nil
				}
			} else {
				// Nested subagent layout: {hostSlug}/{parentID}/subagents/{sid}/
				subDir := fmt.Sprintf("%s/%s/%s", hostDir, parentID, defaults.DirSubagents.String())
				result, err := p.readSessionMetadata(subDir, sid, "pipeline")
				if err != nil {
					return nil, 0, "", err
				}
				if result != nil {
					return &result.session, result.startMs, result.transcriptPath, nil
				}
			}
			// The recorded location is authoritative: its metadata file is
			// missing, so there is nothing to reconstruct from.
			return nil, 0, "", nil
		}
	}

	// Slow path: scan all host directories (used when session is not in the DB).
	entries, err := p.fs.ReadDir(outputDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, "", nil
		}
		return nil, 0, "", managedInputIOError(outputDir, err)
	}

	for _, hostEntry := range entries {
		if !hostEntry.IsDir() || strings.HasPrefix(hostEntry.Name(), defaults.TempDirPrefix) {
			continue
		}
		hostDir := fmt.Sprintf("%s/%s", outputDir, hostEntry.Name())

		// Check flat layout first: {hostSlug}/{sid}/{metaFilename}
		result, err := p.readSessionMetadata(hostDir, sid, "pipeline")
		if err != nil {
			return nil, 0, "", err
		}
		if result != nil {
			return &result.session, result.startMs, result.transcriptPath, nil
		}

		// Check nested subagent layout: {hostSlug}/{parentID}/subagents/{sid}/{metaFilename}
		sessionEntries, readErr := p.fs.ReadDir(hostDir)
		if readErr != nil {
			if errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			return nil, 0, "", managedInputIOError(hostDir, readErr)
		}
		for _, sessionEntry := range sessionEntries {
			if !sessionEntry.IsDir() {
				continue
			}
			subHostDir := fmt.Sprintf("%s/%s/%s", hostDir, sessionEntry.Name(), defaults.DirSubagents.String())
			result, err := p.readSessionMetadata(subHostDir, sid, "pipeline")
			if err != nil {
				return nil, 0, "", err
			}
			if result != nil {
				return &result.session, result.startMs, result.transcriptPath, nil
			}
		}
	}

	return nil, 0, "", nil
}

// reconstructFromSourceInfo builds a DiscoveredSession from the DB's source_path
// and source_format columns. This is a fallback for sessions (e.g. subagents) that
// were indexed from the original source but don't have peasant-sync metadata.
//
// The third return value is the peasant-sync output transcript path (not the raw
// source_path). It requires knowing the host_slug, which is looked up from the DB
// via LookupSessionLocation. A nil session with no error means no source locator
// was stored. Lookup and validation failures return an error: they do not prove
// that the native source is unavailable.
func (p *Pipeline) reconstructFromSourceInfo(ctx context.Context, sid SessionID) (*DiscoveredSession, int64, string, error) {
	if p.metricsStore == nil {
		return nil, 0, "", nil
	}
	if err := p.checkStoredMetadataVersion(ctx, sid); err != nil {
		return nil, 0, "", err
	}
	sourcePath, sourceFormat, providerStr, err := p.metricsStore.LookupSourceInfo(ctx, sid)
	if err != nil {
		return nil, 0, "", fmt.Errorf("reconstruct stored source locator for session %s: source-info lookup failed: %w; native availability was not tested; restore database access and retry harvest", sid, err)
	}
	if sourcePath == "" {
		return nil, 0, "", nil
	}

	provider := Harness(providerStr)
	if !provider.IsKnown() {
		return nil, 0, "", fmt.Errorf("reconstruct stored source locator for session %s: unknown provider %q; native availability was not tested; repair the stored provider and retry harvest", sid, providerStr)
	}

	resolvedSrc, err := NewResolvedPath(sourcePath)
	if err != nil {
		return nil, 0, "", fmt.Errorf("reconstruct stored source locator for session %s: source path refused: %w; native availability was not tested; repair the stored locator and retry harvest", sid, err)
	}

	// Look up host_slug and parent_id to construct the peasant-sync output transcript path.
	hostSlug, parentID, lookupErr := p.metricsStore.LookupSessionLocation(ctx, sid)
	if lookupErr != nil {
		return nil, 0, "", fmt.Errorf("reconstruct stored source locator for session %s: location lookup failed: %w; native availability was not tested; restore database access and retry harvest", sid, lookupErr)
	}
	if hostSlug == "" {
		return nil, 0, "", fmt.Errorf("reconstruct stored source locator for session %s: stored host location is missing; native availability was not tested; repair the stored location and retry harvest", sid)
	}

	outputDir := string(p.config.OutputDir)
	var outputTranscriptPath string
	if parentID != "" {
		// Subagent layout: {outputDir}/{hostSlug}/{parentID}/subagents/{sid}/{sid}--transcript.{ext}
		outputTranscriptPath = fmt.Sprintf("%s/%s/%s/%s/%s/%s--transcript.%s",
			outputDir, hostSlug, parentID, defaults.DirSubagents.String(), sid, sid, string(sourceFormat))
	} else {
		// Flat layout: {outputDir}/{hostSlug}/{sid}/{sid}--transcript.{ext}
		outputTranscriptPath = fmt.Sprintf("%s/%s/%s/%s--transcript.%s",
			outputDir, hostSlug, sid, sid, string(sourceFormat))
	}
	transcriptOrigin := TranscriptOriginFile
	if provider == HarnessOpenCode && sourceFormat == SourceFormatJSON {
		if transcriptData, readErr := p.fs.ReadFile(outputTranscriptPath); readErr == nil {
			origin, recognitionErr := recognizeManagedOpenCodeProjection(transcriptData, sid)
			if recognitionErr != nil {
				slog.Warn("reconstructFromSourceInfo: managed OpenCode projection is corrupt", "session_id", sid, "transcript_path", outputTranscriptPath, "error", recognitionErr, "impact", "recovery stopped before legacy fallback so existing index state is not replaced with an empty corpus", "fix", "re-run harvest to regenerate the managed transcript")
				return nil, 0, "", recognitionErr
			}
			transcriptOrigin = origin
		} else if !errors.Is(readErr, fs.ErrNotExist) {
			slog.Warn("reconstructFromSourceInfo: managed transcript unreadable", "session_id", sid,
				"error", managedInputIOError(outputTranscriptPath, readErr))
			return nil, 0, "", managedInputIOError(outputTranscriptPath, readErr)
		}
	}

	session := &DiscoveredSession{
		SessionID:        sid,
		SourcePath:       resolvedSrc,
		SourceFormat:     sourceFormat,
		Harness:          provider,
		TranscriptOrigin: transcriptOrigin,
	}
	// The database records the parent for a subagent. Carrying it keeps the
	// parent-before-child ordering correct for a session reconstructed without
	// discovery, including a pair repair.
	if parentID != "" {
		parent := SessionID(parentID)
		session.ParentUUID = &parent
	}
	// A session whose metadata file is present is reconstructed by
	// reconstructFromMetadata; this fallback runs only for a session with no
	// metadata file. The database-to-file metadata rebuild is dropped: a lost
	// metadata beside an intact transcript is reported by `harvest index`, not
	// silently rebuilt here, so the pair is left for that command to name.
	return session, 0, outputTranscriptPath, nil
}

// runReindex implements the --reindex pipeline mode.
// Instead of discovering from source providers, it scans the peasant-sync output
// directory to find existing sessions, then re-processes those with stale or
// missing index data.
//
// Steps:
//  1. Scan peasant-sync output to enumerate all existing sessions (by reading metadata JSONs)
//  2. Filter to targeted sessions:
//     - Default: stale producer or missing/changed captured input
//     - With --force: all sessions matching the explicit harness/session/since filters
//  3. For each targeted session:
//     a. Index readable v9/v10 metadata from stored input without adapter refresh
//     b. For older metadata, try EXTRACT+WRITE from the original source; if missing,
//     warn and fall back to INDEX+COMPUTE from the existing transcript
//     c. Run INDEX+COMPUTE
//  4. Write index_log entries, populate PipelineResult.IndexLog
func (p *Pipeline) runReindex(ctx context.Context, start time.Time) (*PipelineResult, error) {
	prog := p.config.Progress

	// `--all` clears the session filters: it rebuilds every saved pair and is
	// the rebuild entry point, so it is never scoped. A scope that reaches this
	// path is refused rather than silently dropped, so a run that named
	// sessions is never answered with a full rebuild.
	if p.config.RebuildAll {
		if p.config.Scope != nil {
			return nil, fmt.Errorf("ingest: `harvest index --all` rebuilds every saved pair and cannot be combined with a session scope; where: ingest.Pipeline.runReindex in internal/ingest/pipeline.go; when: starting a rebuild that also named sessions; impact: no saved pair was read and no store row was written; fix: drop --all to process the named sessions, or drop --session to rebuild every saved pair")
		}
		p.config.AllowedSessionIDs = nil
		p.config.Since = nil
	}

	// A session-scoped index run resolves its cohort before any stage, so the
	// content pass and every store-wide pass below see the same upkeep set and a
	// selection no saved pair can serve is refused with nothing recorded.
	var scoped *scopedIndexScan
	if p.config.Scope != nil {
		found, err := p.scanScopedManagedSessions(ctx)
		if err != nil {
			return nil, err
		}
		scoped = found
		p.scopeReport = &found.report
		p.applyScopeReport(found.report)
	}

	// harvest index runs the content pass to the end with no budget.
	contentProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageContent})
	backfilled, _, contentRemaining, err := p.backfillIncompleteContent(ctx, 0)
	if err != nil {
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageContent, Err: err})
		return nil, fmt.Errorf("reindex content recovery: %w", err)
	}
	p.contentRecoveries = backfilled
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageContent, Done: len(backfilled), Total: len(backfilled) + contentRemaining})
	p.recordIndexProfileStage(StageContent, contentProfileStart, len(backfilled), len(backfilled)+contentRemaining)

	// Stage 1: DISCOVER — scan peasant-sync output.
	discoverProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageDiscover})
	// Content recovery repairs the stored capture only. Every scanned target,
	// recovered or not, still receives the adapter/indexer evaluation below.
	// A session-scoped run already resolved its pairs from the recorded
	// locations; the whole-tree reader never runs for it.
	var scanned []reindexTarget
	if scoped != nil {
		scanned = scoped.targets
	} else {
		scanned = p.scanPeasantSyncSessions(ctx)
	}
	if err := ctx.Err(); err != nil {
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDiscover, Err: err})
		return nil, fmt.Errorf("pipeline reindex discovery: %w", err)
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDiscover, Done: len(scanned), Total: len(scanned)})
	p.recordIndexProfileStage(StageDiscover, discoverProfileStart, len(scanned), len(scanned))

	// Stage RECONCILE — record the database rows for saved pairs the database
	// does not yet identify: a session whose row is absent, or present without a
	// recorded artifact hash (a logs-only or legacy session). This is the
	// rebuild the ordinary harvest no longer does; a present pair whose recorded
	// hash disagrees is left for the crash-row-3 report, never overwritten. Its
	// cost is proportional to the scanned tree, so the user sees it as a stage.
	reconcileProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageReconcile, Total: len(scanned)})
	p.reconcileScannedPairs(ctx, scanned)
	if err := ctx.Err(); err != nil {
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageReconcile, Err: err})
		return nil, fmt.Errorf("pipeline reindex discovery: %w", err)
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageReconcile, Done: len(scanned), Total: len(scanned)})
	p.recordIndexProfileStage(StageReconcile, reconcileProfileStart, len(scanned), len(scanned))
	// Stored sessions whose saved pair is missing or damaged cannot be found by
	// the tree scan: the metadata locator is what is gone. They are enumerated
	// from the database and appended as native re-ingest targets, so
	// `harvest index` repairs them instead of reporting a command to run. The
	// enumeration reads the stale-index and repair predicates, which the scoped
	// run has already narrowed to its upkeep set.
	repairs := p.pairRepairTargets(ctx, scanned)
	if scoped != nil {
		// A stored session whose saved pair is gone is unreadable for this run:
		// its transcript is kept and its store-side upkeep runs, but the pair is
		// not rebuilt from native input.
		kept := repairs[:0]
		for _, target := range repairs {
			if scoped.unreadable[target.session.SessionID] {
				continue
			}
			kept = append(kept, target)
		}
		repairs = kept
	}
	scanned = append(scanned, repairs...)
	prepareProfileStart := time.Now()
	p.recordIndexProfileStage(StagePrepare, prepareProfileStart, len(scanned), len(scanned))

	// Stage 2: DIFF — filter to targeted sessions.
	diffProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageDiff, Total: len(scanned)})
	diffDone := 0
	cancelDiff := func(err error) (*PipelineResult, error) {
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDiff, Done: diffDone, Total: len(scanned), Err: err})
		p.recordIndexProfileStage(StageDiff, diffProfileStart, diffDone, len(scanned))
		return nil, fmt.Errorf("pipeline reindex diff: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return cancelDiff(err)
	}
	var targeted []reindexTarget
	for _, target := range scanned {
		if err := ctx.Err(); err != nil {
			return cancelDiff(err)
		}
		var needsWork bool
		if p.config.DryRun {
			// Plan from recorded SQL evidence without reading full transcripts.
			needsWork = target.pairRepair || p.dryRunIndexNeedsWork(ctx, target) || p.adapterTargetNeedsWork(ctx, target)
		} else {
			// A pair-repair target has no usable pair, so the stored-index
			// selection cannot apply: its repair is the work.
			needsWork = target.pairRepair || p.adapterTargetNeedsWork(ctx, target) || p.indexTargetNeedsWork(ctx, target)
		}
		// A target whose evaluation was interrupted was not classified, so it
		// does not count as diff work this stage completed.
		if err := ctx.Err(); err != nil {
			return cancelDiff(err)
		}
		if needsWork {
			targeted = append(targeted, target)
		}
		diffDone++
		emitAdvance(prog, StageDiff, 1, len(scanned))
	}
	if err := ctx.Err(); err != nil {
		return cancelDiff(err)
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDiff, Done: len(scanned), Total: len(scanned)})
	p.recordIndexProfileStage(StageDiff, diffProfileStart, len(targeted), len(scanned))

	// Stage 3: FILTER — explicit session and age constraints apply to both stale
	// and forced work. Saved discovery selection is not an access boundary over
	// already-stored sessions and is deliberately not applied here. Only the
	// session half is tested here: the harness half was already decided upstream,
	// by pairRepairTargets in Stage 1 for a repair and by the Stage 2 inventory
	// for the rest, and a repair target may legitimately carry no named harness,
	// so testing it strictly again would drop repairs this run selected.
	filterProfileStart := time.Now()
	filterTotal := len(targeted)
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageFilter, Total: filterTotal})
	filtered := targeted[:0]
	for _, target := range targeted {
		allowed := p.includesSession(target.session.SessionID)
		// Stored metadata records the native session start. The managed file's
		// mtime is publication time, so it cannot establish a session's age.
		if allowed {
			allowed = p.withinRunAge(target.startMs)
		}
		if allowed {
			if err := p.checkStoredMetadataVersion(ctx, target.session.SessionID); err != nil {
				// The refusal is a run diagnostic, not a structured log line the
				// interactive renderer would have to suppress.
				p.reportMetadataRefusal(string(target.session.SessionID), err)
				allowed = false
			}
		}
		if allowed {
			filtered = append(filtered, target)
		}
		emitAdvance(prog, StageFilter, 1, filterTotal)
	}
	targeted = filtered
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageFilter, Done: filterTotal, Total: filterTotal})
	p.recordIndexProfileStage(StageFilter, filterProfileStart, len(targeted), filterTotal)

	if p.config.DryRun {
		result := &PipelineResult{
			Duration:                          time.Since(start),
			Summary:                           PipelineSummary{HarvesterVersions: maps.Clone(p.versionTargets()), MetadataVersion: int(CurrentSchemaVersion)},
			ScopeReport:                       p.scopeReport,
			CensusForecastNeedsReindexRouting: true,
		}
		for _, t := range targeted {
			result.Sessions = append(result.Sessions, SessionResult{
				SessionID: t.session.SessionID,
				Harness:   t.session.Harness,
				Status:    DiffUpdated, // reindex treats all targeted sessions as "updated"
			})
			result.Summary.Updated++
		}
		return result, nil
	}

	// Stage 4: EXTRACT+WRITE — separate into extractable (source exists) vs fallback (source missing).
	if p.store != nil {
		ids := make([]SessionID, 0, len(targeted))
		for _, target := range targeted {
			ids = append(ids, target.session.SessionID)
		}
		locations, err := p.store.BulkLookupSessionLocations(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("reindex: load stored session locations before extraction: %w; no sessions were rewritten; repair database access and retry", err)
		}
		p.locationCache = locations
	}
	var fallbackTargets []reindexTarget // sessions where source is missing → INDEX+COMPUTE only

	// Build maps for parent-before-child ordering (same pattern as normal pipeline).
	entryByID := make(map[SessionID]DiffEntry, len(targeted))
	childrenOf := make(map[SessionID][]SessionID, len(targeted))
	inBatch := make(map[SessionID]bool, len(targeted))
	// Reuse canonical discovery facts (notably Cursor workspace and SQLite
	// source kind) instead of reconstructing them from a managed sidecar.
	sourceSessions := make(map[SessionID]DiscoveredSession)
	// The rebuild reconciles the rollout catalog from discovery while retaining
	// rows that no complete root walk can establish as absent.
	rolloutEnumeration := RolloutEnumeration{Status: RolloutEnumerationNotWalked}
	for harness, config := range p.config.Sources {
		if !config.Enabled {
			// A source this run leaves out is not part of the walk: nothing was
			// enumerated and nothing may be replaced. That is not a refusal, even
			// when an adapter for it is registered.
			continue
		}
		factory, ok := p.adapters[harness]
		if !ok {
			if harness == HarnessCodex && p.config.RebuildAll {
				// An enabled Codex source the run has no adapter for cannot be
				// enumerated at all, so the catalog cannot be rebuilt from it.
				rolloutEnumeration = RolloutEnumeration{Status: RolloutEnumerationPartial}
			}
			continue
		}
		adapter := factory(p.fs, p.git, p.salt)
		// The full walk keeps the Codex rollout catalog current for every
		// discovery it runs. A reindex scans the same sources for canonical
		// facts, so it must attach the same writer: otherwise a database that
		// is only ever maintained through `harvest index` never gains the
		// catalog, and the stored-id duplicate lookup that reads it stays
		// blind. The rebuild reconciles the catalog itself, so it does not
		// attach the maintenance writer.
		if catalog, ok := p.store.(CodexRolloutCatalogStore); ok && !p.config.DryRun && !p.config.RebuildAll {
			AttachCodexRolloutCatalog(adapter, catalog)
		}
		sessions, err := adapter.Discover(ctx, config)
		if err != nil {
			slog.Warn("reindex: source discovery unavailable", "harness", harness, "error", err)
			if harness == HarnessCodex && p.config.RebuildAll {
				rolloutEnumeration = RolloutEnumeration{Status: RolloutEnumerationPartial}
			}
			continue
		}
		for _, session := range sessions {
			sourceSessions[session.SessionID] = session
		}
		if harness == HarnessCodex && p.config.RebuildAll {
			rolloutEnumeration = rolloutEnumerationOf(adapter)
		}
	}
	if p.config.RebuildAll {
		if err := p.rebuildIndexDerivedLookups(ctx, rolloutEnumeration); err != nil {
			return nil, err
		}
	}

	for _, t := range targeted {
		if t.pairRepair {
			// Native re-ingestion is the repair: prefer the session as
			// discovery saw it, and fall back to the stored source locator
			// when discovery did not offer it. A source that is gone is
			// reported, not silently dropped. A forced run counts that as a
			// failed session instead of indexing the damaged pair.
			if !p.routePairRepair(ctx, t, sourceSessions, entryByID, inBatch, p.pairRepairInScope(t.session, t.startMs)) && !p.config.Force {
				fallbackTargets = append(fallbackTargets, t)
			}
			continue
		}
		// A targeted session whose scanned pair is damaged cannot be indexed
		// from stored input, whatever maintenance path would otherwise run:
		// the repair is checked before the stored/adapter split. Only
		// selected sessions are checked, so no tree is walked and no pair is
		// read for work this run does not owe.
		if p.pairNeedsRepair(ctx, t.session.SessionID) {
			if !p.routePairRepair(ctx, t, sourceSessions, entryByID, inBatch, p.pairRepairInScope(t.session, t.startMs)) && !p.config.Force {
				fallbackTargets = append(fallbackTargets, t)
			}
			continue
		}
		if !t.refreshMetadata && !p.adapterTargetNeedsWork(ctx, t) {
			// harvest index --force is an explicit manual refresh: use a usable
			// native capture when the recorded source is still there, and
			// otherwise warn once and index from the stored input, keeping the
			// old artifact and adapter stamp. Routine version-driven indexing
			// stays stored-first and never reacquires native input here.
			// A native refresh needs the session as discovery saw it (workspace,
			// worktree, commit context); a locator rebuilt from the stored
			// sidecar alone would degrade attribution. Only a session this run
			// discovered is refreshed natively.
			if p.config.Force {
				discovered, found := sourceSessions[t.session.SessionID]
				if found && p.forcedNativeRefreshUsable(ctx, t, discovered) {
					entryByID[discovered.SessionID] = DiffEntry{Session: discovered, Status: DiffUpdated}
					inBatch[discovered.SessionID] = true
					continue
				}
				if !found {
					p.reportSessionDiagnostic(t.session.SessionID, DiagnosticEntry{
						ErrorType: "native_refresh_unavailable", Location: fmt.Sprintf("%s session %s forced refresh", t.session.Harness, t.session.SessionID),
						Message:     fmt.Sprintf("forced refresh of session %s: native discovery did not offer the session (recorded source %q), so the stored input was indexed instead; the previous artifact and adapter stamp were preserved", t.session.SessionID, t.originalSourcePath),
						Remediation: "Enable the harness source in the configuration and restore the original source, then rerun harvest index --force to refresh from native input.",
					})
				}
			}
			fallbackTargets = append(fallbackTargets, t)
			continue
		}
		// Preserve the existing historical-schema fallback report when native
		// refresh is required and its source is already known to be unavailable.
		if t.refreshMetadata {
			sourceExists := false
			if t.originalSourcePath != "" {
				_, err := p.fs.Stat(t.originalSourcePath)
				sourceExists = err == nil
			}
			if !sourceExists {
				fallbackTargets = append(fallbackTargets, t)
				continue
			}
		}
		sourceSession := p.nativeSessionForTarget(t, p.adapterTargetMetadata(ctx, t))
		entryByID[sourceSession.SessionID] = DiffEntry{Session: sourceSession, Status: DiffUpdated, retainedOnly: true}
		inBatch[sourceSession.SessionID] = true
	}

	// Derive the operational scheduling edge for the maintenance batch. The
	// logical ParentUUID is retained; missing, unselected, and cyclic parents
	// yield no edge so every admitted entry stays drainable.
	{
		batch := make([]DiffEntry, 0, len(entryByID))
		for _, e := range entryByID {
			batch = append(batch, e)
		}
		batch = ApplySchedulingParents(batch, p.storedParentSet(ctx, batch))
		for _, e := range batch {
			entryByID[e.Session.SessionID] = e
		}
	}

	// Identify root vs child entries for the extract batch using only the
	// operational edge. A parent outside the batch is committed for staging
	// order before the workers start, so a child whose parent is already
	// stored can be drained; without it the child's committed pair waits
	// forever on a parent that never drains.
	var rootEntries []DiffEntry
	externalParents := make(map[SessionID]struct{})
	for _, e := range entryByID {
		if parent := OperationalParentID(e.Session); parent != nil {
			if inBatch[*parent] {
				childrenOf[*parent] = append(childrenOf[*parent], e.Session.SessionID)
				continue // child: will be processed by its root's goroutine
			}
		}
		if e.Session.ParentUUID != nil {
			if _, ok := inBatch[*e.Session.ParentUUID]; !ok {
				externalParents[*e.Session.ParentUUID] = struct{}{}
			}
		}
		rootEntries = append(rootEntries, e)
	}

	// Parallel EXTRACT+WRITE via runParallel + StagingBuffer.
	var sessionResults []SessionResult
	var indexSessions []indexedMeta
	var indexLogEntries []IndexLogEntry
	var drainIndexed []indexedMeta
	var drainIndexLogEntries []IndexLogEntry
	var drainRefusedKinds []RecordKindRefusal
	extractTotal := len(entryByID) // all extractable sessions (roots + children)

	emitProgress(prog, ProgressEvent{Kind: KindCandidates, Stage: StageExtract, Total: extractTotal + len(fallbackTargets)})
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageExtract, Total: extractTotal + len(fallbackTargets)})
	var extractDoneAtomic atomic.Int64
	workers := parallelWorkers(p.config)

	if len(rootEntries) > 0 {
		staging := NewStagingBuffer(extractTotal+1, p.stagingArenaSize())
		for parentID := range externalParents {
			// The parent is outside this batch; DB insertion already stored it,
			// so staging commits it for ordering only.
			staging.Commit(parentID)
		}

		// workersDone is closed once runParallel returns, so the drain loop
		// wakes on the producers finishing instead of polling for them.
		reindexWorkersDone := make(chan struct{})
		// Reserve every possible per-session reconciliation failure, as in Run.
		reindexErrChSize := extractTotal + 1
		if reindexErrChSize < 16 {
			reindexErrChSize = 16
		}
		reindexErrCh := make(chan error, reindexErrChSize)
		reindexQueueSize := workers * 2
		if reindexQueueSize < 1 {
			reindexQueueSize = 1
		}
		reindexIndexCh := make(chan streamedIndexWork, reindexQueueSize)
		reindexIndexDoneCh := make(chan DrainBatch, reindexErrChSize)
		reindexDownstreamCh := make(chan indexedMeta, reindexQueueSize)
		reindexWriteLane := newStoreWriteLane(reindexQueueSize)
		var reindexDownstream streamedDownstreamResult

		var reindexWg sync.WaitGroup

		// Stage 4a (reindex): EXTRACT+WRITE workers goroutine.
		reindexWg.Add(1)
		go func() {
			defer reindexWg.Done()
			extractProfileStart := time.Now()
			runParallel(ctx.Err, rootEntries, workers, func(entry DiffEntry) workerResult {
				wr := p.processSession(ctx, entry, reindexWriteLane)
				wr.schedulingParentID = OperationalParentID(entry.Session)
				wr.schedulingResolved = true
				extractDoneAtomic.Add(1)
				emitAdvance(prog, StageExtract, 1, extractTotal+len(fallbackTargets))
				staging.Add(ctx, wr)
				// BFS over subtree: process children inline (same goroutine → no directory races).
				queue := childrenOf[entry.Session.SessionID]
				for len(queue) > 0 {
					childID := queue[0]
					queue = queue[1:]
					childEntry := entryByID[childID]
					cwr := p.processSession(ctx, childEntry, reindexWriteLane)
					cwr.schedulingParentID = OperationalParentID(childEntry.Session)
					cwr.schedulingResolved = true
					extractDoneAtomic.Add(1)
					emitAdvance(prog, StageExtract, 1, extractTotal+len(fallbackTargets))
					staging.Add(ctx, cwr)
					queue = append(queue, childrenOf[childID]...)
				}
				// Release heap transcript bytes — arena already has the copy.
				wr.transcriptData = nil
				return wr
			})
			close(reindexWorkersDone)
			p.recordIndexProfileStage(StageExtract, extractProfileStart, int(extractDoneAtomic.Load()), extractTotal+len(fallbackTargets))
		}()

		// Stage 4b (reindex): Consumer goroutine — DB INSERT + INDEX coordination.
		// Uses the same drainLoop/indexLoop goroutine pattern as Run() for correctness:
		// Commit-before-Ack ordering, no runtime.Gosched() spin, proper error propagation.
		emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageDBInsert, Total: extractTotal})
		reindexWg.Add(1)
		go func() {
			defer reindexWg.Done()
			dbInsertProfileStart := time.Now()
			defer close(reindexIndexCh)
			reindexDrainResults := p.drainLoop(ctx, staging, reindexWorkersDone, reindexIndexCh, reindexIndexDoneCh, reindexErrCh, prog, extractTotal, reindexWriteLane)
			sessionResults = append(sessionResults, reindexDrainResults...)
			emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDBInsert, Done: len(reindexDrainResults), Total: extractTotal})
			p.recordIndexProfileStage(StageDBInsert, dbInsertProfileStart, len(reindexDrainResults), extractTotal)
		}()

		// Stage INDEX goroutine (reindex).
		emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageIndex, Total: extractTotal})
		reindexWg.Add(1)
		go func() {
			defer reindexWg.Done()
			defer close(reindexDownstreamCh)
			indexProfileStart := time.Now()
			drainIndexed, drainIndexLogEntries, drainRefusedKinds = p.indexLoop(ctx, reindexIndexCh, reindexIndexDoneCh, prog, IndexOutcomeReindexed, "reindex", reindexDownstreamCh, reindexWriteLane)
			p.recordIndexProfileStage(StageIndex, indexProfileStart, len(drainIndexed), extractTotal)
		}()

		reindexWg.Add(1)
		go func() {
			defer reindexWg.Done()
			reindexDownstream = p.runStreamedDownstream(ctx, reindexDownstreamCh, prog, extractTotal, "reindex", reindexWriteLane)
		}()

		// Wait for all reindex goroutines to complete.
		reindexWg.Wait()
		reindexWriteLane.close()
		close(reindexErrCh)

		// Collect first store error (best-effort: pipeline continues on DB failure).
		var storeErr error
		for err := range reindexErrCh {
			if storeErr == nil {
				storeErr = err
			}
		}

		// Stored sessions need no EXTRACT+WRITE. Warn only when required native
		// refresh was unavailable, not for ordinary compatible metadata reuse.
		fallbackExtractProfileStart := time.Now()
		for _, t := range fallbackTargets {
			if t.refreshMetadata {
				indexLogEntries = append(indexLogEntries, p.reindexFallbackLog(t))
			}

			indexSessions = append(indexSessions, p.prepareReindexFallback(ctx, t))

			sessionResults = append(sessionResults, SessionResult{
				SessionID: t.session.SessionID,
				Harness:   t.session.Harness,
				Status:    DiffUpdated,
			})
			extractDoneAtomic.Add(1)
			emitAdvance(prog, StageExtract, 1, extractTotal+len(fallbackTargets))
		}
		emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageExtract, Done: int(extractDoneAtomic.Load()), Total: extractTotal + len(fallbackTargets)})
		p.recordIndexProfileStage(StageExtract, fallbackExtractProfileStart, len(fallbackTargets), len(fallbackTargets))

		// Stages 5-9: INDEX, COMPUTE, CLEANUP, REPORT, AUDIT (shared with Run).
		return p.indexComputeAndFinalize(ctx, indexSessions, drainIndexed, sessionResults, storeErr, start, append(append(indexLogEntries, drainIndexLogEntries...), p.contentRecoveryLogEntries()...), IndexOutcomeReindexed, "reindex", &reindexDownstream, drainRefusedKinds)
	}

	// No extractable sessions — all are fallback. Process fallback sessions directly.
	extractProfileStart := time.Now()
	for _, t := range fallbackTargets {
		if t.refreshMetadata {
			indexLogEntries = append(indexLogEntries, p.reindexFallbackLog(t))
		}

		indexSessions = append(indexSessions, p.prepareReindexFallback(ctx, t))

		sessionResults = append(sessionResults, SessionResult{
			SessionID: t.session.SessionID,
			Harness:   t.session.Harness,
			Status:    DiffUpdated,
		})
		extractDoneAtomic.Add(1)
		emitAdvance(prog, StageExtract, 1, len(fallbackTargets))
	}
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageExtract, Done: int(extractDoneAtomic.Load()), Total: len(fallbackTargets)})
	p.recordIndexProfileStage(StageExtract, extractProfileStart, int(extractDoneAtomic.Load()), len(fallbackTargets))

	// DB INSERT — no extractable sessions means no store entries.
	dbInsertProfileStart := time.Now()
	emitProgress(prog, ProgressEvent{Kind: KindStart, Stage: StageDBInsert, Total: 0})
	emitProgress(prog, ProgressEvent{Kind: KindEnd, Stage: StageDBInsert, Done: 0, Total: 0})
	p.recordIndexProfileStage(StageDBInsert, dbInsertProfileStart, 0, 0)
	var storeErr error

	// Steps 3e-end: INDEX, COMPUTE, CLEANUP, REPORT, AUDIT (shared with Run).
	return p.indexComputeAndFinalize(ctx, indexSessions, drainIndexed, sessionResults, storeErr, start, append(append(indexLogEntries, drainIndexLogEntries...), p.contentRecoveryLogEntries()...), IndexOutcomeReindexed, "reindex", nil, nil)
}

// forcedNativeRefreshUsable decides whether harvest index --force re-reads a
// discovered native source or indexes the stored input. Force is an
// explicit manual refresh, so the native source is captured when the stored
// input cannot settle the session: the source shows change evidence against
// the stored capture (a newer clock, a moved locator, a changed parent, an
// advanced cursor), or the stored input is a directory tree, which has no
// byte proof against the publication capture and so cannot bind publication
// when indexed on its own. A file source that shows no change is what the
// stored artifact already consumed; re-reading it is the original-source
// I/O the stored-first rule exists to avoid, so the stored input is
// indexed with no native read. A stored artifact produced by a newer adapter
// than this build is never replaced from native input: the newer producer's
// evidence is kept and its stored input is indexed as it is.
func (p *Pipeline) forcedNativeRefreshUsable(ctx context.Context, target reindexTarget, discovered DiscoveredSession) bool {
	metadata := p.adapterTargetMetadata(ctx, target)
	if metadata == nil {
		return false
	}
	if metadata.AdapterVersion != nil && *metadata.AdapterVersion > p.versionTargets()[target.session.Harness].AdapterVersion {
		return false
	}
	return p.nativeInputChanged(discovered, metadata) || p.retainedInputKind(target) == TranscriptSourceDirectory
}

// retainedInputKind reports the source kind the target's indexer reads for
// its stored input, or the zero kind when no indexer is registered.
func (p *Pipeline) retainedInputKind(target reindexTarget) TranscriptSourceKind {
	indexer, ok := p.indexers[target.session.Harness]
	if !ok {
		return TranscriptSourceKind(0)
	}
	im := indexedMeta{session: target.session, startMs: target.startMs, outputTranscriptPath: target.transcriptPath}
	if resolver, ok := indexer.(SessionTranscriptSourceResolver); ok {
		return resolver.TranscriptSourceKindFor(indexTargetSession(im))
	}
	return indexer.SourceKind()
}

// reindexTarget represents a session found in the peasant-sync output directory
// that is a candidate for re-indexing.
type reindexTarget struct {
	session            DiscoveredSession
	startMs            int64
	transcriptPath     string // path to the peasant-sync transcript on disk
	originalSourcePath string // path to the original source file (may not exist)
	refreshMetadata    bool   // historical metadata requires native extraction
	// pairRepair marks a stored session whose saved pair is missing or damaged:
	// the tree scan cannot find it, and it is re-ingested from its native
	// source without requiring --force.
	pairRepair bool
}

// repairMetadataPath names the metadata half of the target's saved pair. It is
// carried into the repair entry so the native write path stops at the owned
// locator instead of walking the tree.
func (t reindexTarget) repairMetadataPath() string {
	if t.transcriptPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(t.transcriptPath), string(t.session.SessionID)+defaults.MetadataSuffix)
}

// routePairRepair sends one stored session whose pair needs repair to native
// re-ingestion. The session as discovery saw it is preferred (workspace,
// worktree, commit context); the stored source locator is the fallback. It
// reports and returns false when no source is reachable.
//
// inScope is the run's explicit-filter verdict for this target, computed by each
// caller from pairRepairInScope: the tolerant harness test, the session filter,
// and the --since window. It is a parameter rather than an assumption because
// the filters are applied by the caller's stage, not here.
func (p *Pipeline) routePairRepair(ctx context.Context, target reindexTarget, sourceSessions map[SessionID]DiscoveredSession, entryByID map[SessionID]DiffEntry, inBatch map[SessionID]bool, inScope bool) bool {
	sid := target.session.SessionID
	if discovered, found := sourceSessions[sid]; found {
		entryByID[sid] = DiffEntry{Session: discovered, Status: DiffUpdated, pairRepair: true, repairMetadataPath: target.repairMetadataPath()}
		inBatch[sid] = true
		return true
	}
	if target.originalSourcePath != "" {
		if _, statErr := p.fs.Stat(target.originalSourcePath); statErr == nil {
			session := p.nativeSessionForTarget(target, nil)
			entryByID[sid] = DiffEntry{Session: session, Status: DiffUpdated, pairRepair: true, repairMetadataPath: target.repairMetadataPath()}
			inBatch[sid] = true
			return true
		}
	}
	if path := target.repairMetadataPath(); path != "" && p.savedPairIsAhead(ctx, sid, path, nil) {
		entryByID[sid] = finishSavedPairEntry(p.nativeSessionForTarget(target, nil), path)
		inBatch[sid] = true
		return true
	}
	p.reportPairRepairUnavailable(ctx, sid, target.originalSourcePath, nil, nil)
	// Returning false leaves the session out of the extract batch. A forced
	// run still has to count that unrouted repair; the caller must not also
	// index the stored pair, which is missing or damaged by definition. The
	// repair is this run's failure only when the run's own filters cover it.
	p.noteUnroutedForcedRepair(sid, target.session.Harness, target.originalSourcePath, inScope)
	return false
}

func (p *Pipeline) reindexFallbackLog(target reindexTarget) IndexLogEntry {
	slog.Warn("reindex: original source missing, falling back to INDEX+COMPUTE",
		"session_id", target.session.SessionID,
		"harness", target.session.Harness,
		"expected_path", target.originalSourcePath,
		"stage", "EXTRACT+WRITE",
		"impact", "metadata not refreshed, indexing from existing peasant-sync transcript",
		"fix", "ensure harness data exists at configured source path",
	)
	reason := "original source missing; falling back to existing peasant-sync transcript"
	return p.makeIndexLogEntry(indexedMeta{
		session: target.session, startMs: target.startMs, outputTranscriptPath: target.transcriptPath,
	}, IndexOutcomeFallback, 0, time.Now().UnixMilli(), &reason, nil)
}

// randomHex returns n random bytes encoded as a hex string.
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// redactTranscript applies p.redactor.RedactJSON to every JSON value in the transcript
// file at path, rewriting the file in place. p.redactor must be non-nil.
//
// For JSONL (SourceFormatJSONL): each line is independently decoded with UseNumber()
// and re-encoded. Unparseable lines are passed through unchanged so a single bad
// line does not corrupt the file.
//
// For JSON (SourceFormatJSON): the entire document is decoded with UseNumber() and
// re-encoded. If the document cannot be decoded, the file is left unchanged.
//
// UseNumber() prevents float64 precision loss for JSON integers > 2^53 (e.g.
// large Unix timestamps in milliseconds used by some transcript formats).
func (p *Pipeline) redactTranscript(path string, format SourceFormat) error {
	data, err := p.fs.ReadFile(path)
	if err != nil {
		return fmt.Errorf("redactTranscript read %s: %w", path, err)
	}

	var out []byte
	switch format {
	case SourceFormatJSONL:
		var redactErr error
		out, redactErr = redact.RedactJSONLBytes(p.redactor, data, redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, defaults.RedactScannerMaxLineBytes))
		if redactErr != nil {
			return fmt.Errorf("redactTranscript JSONL %s: %w", path, redactErr)
		}
	case SourceFormatJSON:
		out = redact.RedactJSONDocBytes(p.redactor, data)
	default:
		return nil // unknown format: leave unchanged
	}

	if err := p.fs.WriteFile(path, out, defaults.PrivateFilePerm); err != nil {
		return fmt.Errorf("redactTranscript write %s: %w", path, err)
	}
	return nil
}

// stageAnnotate is the ANNOTATE stage: runs classifiers over session entries and
// persists results via AnnotationStore. Best-effort: per-session errors are logged
// and skipped, never fatal.
func (p *Pipeline) stageAnnotate(ctx context.Context, sessionIDs []SessionID, prog *ProgressState) error {
	if p.classifier == nil {
		return nil
	}
	if buffered, ok := p.classifier.(BufferedSessionClassifier); ok {
		return p.stageAnnotateBuffered(ctx, sessionIDs, prog, buffered)
	}
	workers := parallelWorkers(p.config)
	total := len(sessionIDs)
	p.config.IndexProfiler.RecordAnnotationCandidates(total)
	profiled, useProfile := p.classifier.(ProfiledSessionClassifier)
	profiler := p.config.IndexProfiler

	var wg sync.WaitGroup
	ch := make(chan SessionID, workers)

	// Spawn worker pool.
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for sid := range ch {
				var err error
				if useProfile && profiler != nil {
					err = profiled.AnnotateWithProfile(ctx, sid, profiler)
				} else {
					err = p.classifier.Annotate(ctx, sid)
				}
				p.recordAnnotationOutcome(ctx, unbufferedAnnotationOutcome(err))
				if err != nil {
					slog.Warn("pipeline: annotate session",
						"session_id", sid,
						"error", err,
						"what", "classifier failed to annotate session entries",
						"why", "classifier error, missing session_entries rows, or annotation persistence failure",
						"user_impact", "session annotations may be incomplete or recomputed on the next index run",
						"how_to_fix", "re-run peasant harvest index --force --session "+string(sid))
				}
				emitAdvance(prog, StageAnnotate, 1, total)
			}
		}()
	}

	// Feed sessions into the channel.
	for _, sid := range sessionIDs {
		ch <- sid
	}
	close(ch)
	wg.Wait()
	return nil
}

func (p *Pipeline) stageAnnotateBuffered(ctx context.Context, sessionIDs []SessionID, prog *ProgressState, classifier BufferedSessionClassifier) error {
	workers := parallelWorkers(p.config)
	total := len(sessionIDs)
	if total == 0 {
		return nil
	}
	profiler := p.config.IndexProfiler
	profiler.RecordAnnotationCandidates(total)

	sessions := make(chan SessionID, workers)
	batches := make(chan SessionAnnotationBatch, workers)
	results := make(chan SessionAnnotationBatchResult, total)

	var resultWG sync.WaitGroup
	resultWG.Add(1)
	go func() {
		defer resultWG.Done()
		for result := range results {
			if result.Err != nil {
				slog.Warn("pipeline: annotate session",
					"session_id", result.SessionID,
					"error", result.Err,
					"what", "classifier failed to annotate session entries",
					"why", "classifier error, missing session_entries rows, or annotation persistence failure",
					"user_impact", "session annotations may be incomplete or recomputed on the next index run",
					"how_to_fix", "re-run peasant harvest index --force --session "+string(result.SessionID))
			}
			emitAdvance(prog, StageAnnotate, 1, total)
		}
	}()

	var prepareWG sync.WaitGroup
	for range workers {
		prepareWG.Add(1)
		go func() {
			defer prepareWG.Done()
			for sid := range sessions {
				batch, err := classifier.PrepareAnnotations(ctx, sid, profiler)
				if err != nil {
					p.recordAnnotationOutcome(ctx, AnnotationSessionPreparationFailed)
					results <- SessionAnnotationBatchResult{SessionID: sid, Err: err}
					continue
				}
				if batch.SessionID == "" {
					batch.SessionID = sid
				}
				if outcome, done := preparedAnnotationOutcome(batch); done {
					p.recordAnnotationOutcome(ctx, outcome)
					results <- SessionAnnotationBatchResult{SessionID: batch.SessionID}
					continue
				}
				batches <- batch
			}
		}()
	}

	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		// The periodic flush at the configured interval: progress stays
		// visible on small or slow batches, bounded by batch size and by
		// this interval. Same knob as the lane's idle-wait fallback above.
		ticker := time.NewTicker(p.writeConfig().FlushInterval())
		defer ticker.Stop()
		var pending []SessionAnnotationBatch
		pendingWrites := 0
		flush := func() {
			if len(pending) == 0 {
				return
			}
			flushed := classifier.FlushAnnotationBatches(ctx, pending, profiler)
			if len(flushed) > len(pending) {
				flushed = flushed[:len(pending)]
			}
			for i, result := range flushed {
				p.recordAnnotationOutcome(ctx, flushedAnnotationOutcome(pending[i], result))
				results <- result
			}
			if len(flushed) < len(pending) {
				for _, batch := range pending[len(flushed):] {
					missing := SessionAnnotationBatchResult{
						SessionID: batch.SessionID,
						Err:       fmt.Errorf("pipeline: annotation batch flush returned %d result(s) for %d session batch(es)", len(flushed), len(pending)),
					}
					p.recordAnnotationOutcome(ctx, flushedAnnotationOutcome(batch, missing))
					results <- missing
				}
			}
			pending = pending[:0]
			pendingWrites = 0
		}
		for {
			select {
			case batch, ok := <-batches:
				if !ok {
					flush()
					return
				}
				pending = append(pending, batch)
				pendingWrites += len(batch.Writes)
				if len(pending) >= annotationFlushSessionLimit || pendingWrites >= annotationFlushWriteLimit {
					flush()
				}
			case <-ticker.C:
				flush()
			}
		}
	}()

	for _, sid := range sessionIDs {
		sessions <- sid
	}
	close(sessions)
	prepareWG.Wait()
	close(batches)
	writerWG.Wait()
	close(results)
	resultWG.Wait()
	return nil
}

func (p *Pipeline) debugArtifactsChanged(sessionDir, tmpDir string) (bool, error) {
	debugDir := defaults.DirDebug.String()
	installedDir := filepath.Join(sessionDir, debugDir)
	stagedDir := filepath.Join(tmpDir, debugDir)

	installedEntries, err := p.fs.ReadDir(installedDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	stagedEntries, err := p.fs.ReadDir(stagedDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	installedFiles := make(map[string]struct{}, len(installedEntries))
	for _, entry := range installedEntries {
		if entry.IsDir() {
			return true, nil
		}
		installedFiles[entry.Name()] = struct{}{}
	}
	stagedCount := 0
	for _, entry := range stagedEntries {
		if entry.IsDir() {
			return true, nil
		}
		stagedCount++
		if _, ok := installedFiles[entry.Name()]; !ok {
			return true, nil
		}
		stagedBytes, err := p.fs.ReadFile(filepath.Join(stagedDir, entry.Name()))
		if err != nil {
			return false, err
		}
		if !p.installedFileEquals(filepath.Join(installedDir, entry.Name()), stagedBytes) {
			return true, nil
		}
	}
	return len(installedFiles) != stagedCount, nil
}
