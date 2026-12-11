package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
)

// SourceAdapter abstracts provider-specific session discovery and metadata extraction.
// Implementations: ClaudeAdapter (S7), OpenCodeAdapter (S8).
type SourceAdapter interface {
	// Harness returns which provider this adapter handles.
	Harness() Harness
	// Discover finds all sessions under the configured source paths.
	Discover(ctx context.Context, cfg SourceConfig) ([]DiscoveredSession, error)
	// ExtractMetadata extracts UnifiedMetadata from a discovered session.
	ExtractMetadata(ctx context.Context, session DiscoveredSession) (*UnifiedMetadata, error)
}

// OutputPreservingDeclaration is an optional producer declaration. Absence
// means no declaration, not a negative declaration. The producer graph in
// #1033 supplies real declarations through this seam.
type OutputPreservingDeclaration interface {
	DeclaresOutputPreserving() bool
}

// ChangeScopeWithholder is an optional adapter declaration. A registered
// adapter declares the metadata-only change scope by default: its revision
// bump changes the metadata derived from an unchanged transcript, so the
// stored-metadata lane preserves every other stored output. An adapter that
// implements this interface and returns true withholds that declaration; it
// is then an undeclared producer, and every refresh decision sends its
// adapter-behind sessions to the full native step instead of the stored lane.
//
// No shipped adapter withholds its scope. The interface exists so a test or a
// measurement build can register one that does.
type ChangeScopeWithholder interface {
	WithholdsChangeScope() bool
}

// AdapterDeclaresChangeScope reports whether an adapter declares its
// output-preserving change scope. It is the one reading of the declaration:
// the refresh decision's evidence and the upgrade planner's declaration table
// both call it. It takes a constructed adapter rather than a factory, so each
// caller builds the adapter with the dependencies it already holds.
func AdapterDeclaresChangeScope(adapter SourceAdapter) bool {
	withholder, ok := adapter.(ChangeScopeWithholder)
	return !ok || !withholder.WithholdsChangeScope()
}

// ContentChangingDeclaration is an optional adapter declaration. A registered
// adapter declares the metadata-only change scope by default: its revision
// bump changes metadata derived from an unchanged transcript. An adapter that
// implements this interface and returns true declares that a revision bump
// changes the content it materializes, not only its metadata. A
// content-changing adapter bump cannot be repaired by the stored-metadata
// lane, so the declaration table records the content-shape scope and the
// refresh decision sends an adapter-behind session to the full native step.
type ContentChangingDeclaration interface {
	DeclaresContentChange() bool
}

// AdapterDeclaresContentChange reports whether an adapter declares that its
// revision changes materialized content. It is the one reading of the
// declaration: the refresh decision's evidence and the upgrade planner's
// declaration table both call it.
func AdapterDeclaresContentChange(adapter SourceAdapter) bool {
	declaration, ok := adapter.(ContentChangingDeclaration)
	return ok && declaration.DeclaresContentChange()
}

// DiscoveryProgress reports the number of source files enumerated and built
// by a Discover call. The total precedes every advance; an advance includes a
// source that disappeared or was rejected while it was being built. An adapter
// may call the reporter concurrently, but all calls must finish before Discover
// returns; callers may read or replace the reporter after that point.
type DiscoveryProgress interface {
	DiscoveryTotal(harness Harness, total int)
	DiscoveryAdvance(harness Harness, step DiscoveryStep)
}

// RequiredRereadsNotReported is the DiscoveryStep re-read count of an adapter
// that keeps no discovery evidence cache and so has no re-read count to report.
// Any negative count means the same.
const RequiredRereadsNotReported = -1

// DiscoveryStep is one advance of a Discover call's source count.
type DiscoveryStep struct {
	// Sources is how many sources finished with this step, including a source
	// that disappeared or was rejected while it was being built.
	Sources int
	// RequiredRereads is how many sources this Discover call has so far had to
	// read again because their cached discovery evidence could not be reused.
	// It is negative when the adapter does not report it. After Discover
	// returns, the adapter's DiscoveryStatistics is the authoritative count.
	RequiredRereads int
}

// RereadsReported reports whether the step carries a required re-read count.
func (s DiscoveryStep) RereadsReported() bool { return s.RequiredRereads >= 0 }

// DiscoveryProgressReporting is an optional adapter capability. Attaching a
// reporter does not change discovery results or require other adapters to report.
type DiscoveryProgressReporting interface {
	SetDiscoveryProgress(DiscoveryProgress)
}

// AttachDiscoveryProgress attaches a reporter to adapters that support it.
// Passing nil removes a reporter from a supporting adapter.
func AttachDiscoveryProgress(adapter SourceAdapter, progress DiscoveryProgress) {
	if capable, ok := adapter.(DiscoveryProgressReporting); ok {
		capable.SetDiscoveryProgress(progress)
	}
}

// discoveryProgressAttachment supplies the optional capability to adapters
// without changing their constructors or their Discover signatures.
type discoveryProgressAttachment struct{ progress DiscoveryProgress }

func (a *discoveryProgressAttachment) SetDiscoveryProgress(progress DiscoveryProgress) {
	a.progress = progress
}

func discoveryTotal(progress DiscoveryProgress, harness Harness, total int) {
	if progress != nil {
		progress.DiscoveryTotal(harness, total)
	}
}

// discoveryAdvance reports one finished source for an adapter that keeps no
// discovery evidence cache.
func discoveryAdvance(progress DiscoveryProgress, harness Harness) {
	discoveryAdvanceWithRereads(progress, harness, RequiredRereadsNotReported)
}

// discoveryAdvanceWithRereads reports one finished source together with the
// number of sources this Discover call has had to read again so far.
func discoveryAdvanceWithRereads(progress DiscoveryProgress, harness Harness, rereads int) {
	if progress != nil {
		progress.DiscoveryAdvance(harness, DiscoveryStep{Sources: 1, RequiredRereads: rereads})
	}
}

// TranscriptMaterializer converts a typed provider source into the managed
// transcript bytes Peasant stores. Most adapters ingest a transcript file
// directly and do not implement this interface. It exists for sources such as
// legacy OpenCode SQLite, where copying database bytes would not produce a
// transcript.
type TranscriptMaterializer interface {
	MaterializeTranscript(ctx context.Context, session DiscoveredSession) (MaterializedTranscript, error)
}

// TranscriptSourceFingerprintAppender allows a file-origin adapter whose
// materialized capture depends on non-transcript native sidecars (such as
// Antigravity CLI subagent descriptor JSON) to fold those sidecars into
// MaterializedTranscript.SourceFingerprint.
type TranscriptSourceFingerprintAppender interface {
	AppendSourceFingerprint(ctx context.Context, session DiscoveredSession, base []byte) ([]byte, error)
}

// MaterializedTranscript is one captured source view used for metadata,
// transcript persistence, and durable freshness evidence.
type MaterializedTranscript struct {
	capturedSource    *captureFileSystem
	Metadata          *UnifiedMetadata
	Data              []byte
	SourceFingerprint []byte
	EventSeq          int64
	// EventSeqObserved reports that EventSeq was read from the native source
	// during this materialization. A zero EventSeq without it is unknown, not
	// an acquired position.
	EventSeqObserved bool
	Session          *DiscoveredSession
}

func newMaterializedTranscript(metadata *UnifiedMetadata, data []byte, eventSeq int64) MaterializedTranscript {
	fingerprint := sha256.Sum256(data)
	return MaterializedTranscript{Metadata: metadata, Data: data, SourceFingerprint: fingerprint[:], EventSeq: eventSeq}
}

func newSQLiteMaterializedTranscript(metadata *UnifiedMetadata, data []byte, session DiscoveredSession, eventSeqObserved bool) (MaterializedTranscript, error) {
	// Only source-owned attributes participate, never discovery file/WAL clocks
	// or decision-time Git configuration. The latter has its own identity trigger.
	attrs := DiscoveredSession{ParentUUID: session.ParentUUID, CWD: session.CWD,
		OpenCodeModelVariant: session.OpenCodeModelVariant,
		Title:                session.Title, Agent: session.Agent, Version: session.Version,
		Slug: session.Slug, Cost: session.Cost, TokensIn: session.TokensIn,
		TokensOut: session.TokensOut, CreatedAt: session.CreatedAt, ModTime: session.ModTime,
		ProjectWorktree: session.ProjectWorktree, ProjectName: session.ProjectName, EventSeq: session.EventSeq}
	encoded, err := json.Marshal(attrs)
	if err != nil {
		return MaterializedTranscript{}, fmt.Errorf("fingerprint captured OpenCode attributes: %w; no state written; repair source attributes and retry", err)
	}
	hash := sha256.New()
	hash.Write(encoded)
	hash.Write([]byte{'\n'})
	hash.Write(data)
	return MaterializedTranscript{Metadata: metadata, Data: data, SourceFingerprint: hash.Sum(nil), EventSeq: session.EventSeq, EventSeqObserved: eventSeqObserved, Session: &session}, nil
}

// CursorMaterializedTranscript carries optional native progress actually acquired
// with the materialized input. Diagnostics are runtime warnings, not metadata.
type CursorMaterializedTranscript struct {
	Metadata    *UnifiedMetadata
	Transcript  []byte
	EventSeq    *int64
	Diagnostics []DiagnosticEntry
	// Session is the source view the materialization consumed and
	// SourceFingerprint the digest of that view: the same capture facts the
	// plain materialization reports, so a caller can carry either result
	// into the one capture path.
	Session           *DiscoveredSession
	SourceFingerprint []byte
}

// CursorTranscriptMaterializer is optional; callers without it preserve prior
// cursor evidence instead of treating discovery's earlier observation as read.
type CursorTranscriptMaterializer interface {
	MaterializeTranscriptWithCursor(context.Context, DiscoveredSession) (CursorMaterializedTranscript, error)
}

// DiscoveryStatistics is an optional capability. An adapter that can report
// what its last Discover actually did implements it; a caller that cares
// type-asserts for it, exactly as callers already do for ClaudeEvidenceCaching
// and for the session-location lookup. Discover's signature is shared by five
// adapters, four of which have no re-mine concept and nothing to report, so it
// is deliberately left alone.
type DiscoveryStatistics interface {
	// ReminedCount reports how many cached evidence records the MOST RECENT
	// Discover call on this adapter had to mine again. Zero means every cached
	// record was reusable.
	//
	// The scoping to the most recent call holds by caller discipline and not by
	// the interface: nothing here stops a caller from reading the count after a
	// second Discover has already overwritten it. Read it immediately after the
	// Discover whose work it is meant to describe.
	ReminedCount() int
}

// BoundedTranscriptMaterializer materializes a preview-only prefix of a session
// under a byte budget. The kickstart preview uses it so an especially long
// session cannot exhaust memory: the materializer probes the session's payload
// size first, materializes the whole session when it fits the budget, and
// otherwise stops after the budget is reached and reports the truncation. It is
// distinct from TranscriptMaterializer because ingest and harvest always
// materialize the whole session, never a bounded prefix.
type BoundedTranscriptMaterializer interface {
	MaterializeTranscriptBounded(ctx context.Context, session DiscoveredSession, budgetBytes int64) (*UnifiedMetadata, []byte, MaterializeTruncation, error)
}

// FirstPageTranscriptMaterializer materializes a small LEADING slice of a
// session under a byte budget, without first measuring the whole session. The
// kickstart preview uses it to paint turns while the full bounded read is still
// running: measuring an especially long session costs seconds on its own,
// because summing the payload length of rows held on overflow pages reads those
// pages, so a read that skips the measurement returns in a fraction of the time.
//
// It is distinct from BoundedTranscriptMaterializer for exactly that reason.
// The bounded read measures first so it can NAME what it left out; the
// first-page read cannot name anything and does not try. It reports only
// whether the session continues past the slice it returned, which is what a
// caller needs to decide whether a fuller read must follow.
type FirstPageTranscriptMaterializer interface {
	// MaterializeTranscriptFirstPage returns the managed bytes of the leading
	// slice, and reports whether the session holds more rows past it. A false
	// more means the slice IS the whole session.
	MaterializeTranscriptFirstPage(ctx context.Context, session DiscoveredSession, budgetBytes int64) (metadata *UnifiedMetadata, data []byte, more bool, err error)
}

// MaterializeTruncationUnit names what a bounded materialization counted toward
// its budget, so a truncation note can say "parts" for a legacy session and
// "messages" for a current one.
type MaterializeTruncationUnit uint8

const (
	// MaterializeUnitNone is the zero unit of an untruncated result.
	MaterializeUnitNone MaterializeTruncationUnit = iota
	// MaterializeUnitRows counts legacy source rows. A legacy session carries
	// payload in both its message and its part table, and a materialization
	// reads both, so its budget counts rows of either kind rather than parts
	// alone.
	MaterializeUnitRows
	// MaterializeUnitMessages counts current message rows.
	MaterializeUnitMessages
	// MaterializeUnitLines counts lines of a line-oriented transcript file,
	// which is what a file-origin slice reads and what its note counts.
	MaterializeUnitLines
)

// String renders the unit for a preview note.
func (u MaterializeTruncationUnit) String() string {
	switch u {
	case MaterializeUnitRows:
		return "rows"
	case MaterializeUnitMessages:
		return "messages"
	case MaterializeUnitLines:
		return "lines"
	default:
		return ""
	}
}

// MaterializeTruncation reports whether a bounded materialization stopped early
// and, when it did, how much of the session it left out. Truncated is false for
// a session that fit the budget, and the remaining fields are then zero. When
// Truncated is true, IncludedRows of TotalRows of the counted Unit were
// materialized, TotalBytes is the whole session's measured payload size, and
// BudgetBytes
// is the bound that stopped it. The preview renders these into a plain note; the
// full session still ingests normally.
type MaterializeTruncation struct {
	Truncated bool
	Unit      MaterializeTruncationUnit
	// BudgetBytes is the bound the read ran under. IncludedBytes is what the
	// read actually took, which can be less: a read that reserves part of its
	// budget for one kind of row stops the other kind short of the bound.
	// A note about what the reader SEES quotes IncludedBytes.
	BudgetBytes   int64
	IncludedBytes int64
	TotalBytes    int64
	IncludedRows  int64
	TotalRows     int64
}

// TranscriptOrigin identifies how a discovered session's managed transcript
// must be obtained. The zero value preserves the existing file-copy behavior.
type TranscriptOrigin uint8

const (
	TranscriptOriginFile TranscriptOrigin = iota
	TranscriptOriginOpenCodeLegacySQLite
	TranscriptOriginOpenCodeCurrentSQLite
)

// String names one transcript origin for diagnostics and reporting. An origin
// outside the closed set prints its numeric value rather than a name it does
// not have.
func (o TranscriptOrigin) String() string {
	switch o {
	case TranscriptOriginFile:
		return "file"
	case TranscriptOriginOpenCodeLegacySQLite:
		return "opencode-legacy-sqlite"
	case TranscriptOriginOpenCodeCurrentSQLite:
		return "opencode-current-sqlite"
	default:
		return fmt.Sprintf("transcript-origin-%d", uint8(o))
	}
}

// Validate rejects unknown origins at the pipeline trust boundary.
func (o TranscriptOrigin) Validate() error {
	switch o {
	case TranscriptOriginFile, TranscriptOriginOpenCodeLegacySQLite, TranscriptOriginOpenCodeCurrentSQLite:
		return nil
	default:
		return fmt.Errorf("transcript origin %d is outside the supported closed set", o)
	}
}

// SourceConfig holds per-provider discovery configuration.
type SourceConfig struct {
	Paths   []ResolvedPath
	Enabled bool
}

// DiscoveredSession represents a session found during discovery.
type DiscoveredSession struct {
	// openCodeRecognition is transient evidence from stored-session lookup.
	openCodeRecognition *openCodeProjectionRecognition
	// antigravitySubagentRole is transient sidecar evidence captured once before indexing.
	antigravitySubagentRole *string
	// ContentOmitted is carried from stored metadata when ingestion removed
	// source records. A filtered artifact cannot certify a complete capture.
	ContentOmitted bool
	SessionID      SessionID
	Harness        Harness
	SourcePath     ResolvedPath // Path to the main transcript file
	SourceFormat   SourceFormat // "jsonl" for Claude, "json" for OpenCode
	OriginalRoot   ResolvedPath // Harness root for multi-directory access (e.g. OpenCode message/part)
	ParentUUID     *SessionID   // nil for root sessions
	// SchedulingParentID is the local operational scheduling edge derived after
	// the admission decision. It names an available acyclic processing target:
	// a parent in the admitted cohort or one already committed to the store. It
	// is nil for dispatch roots (missing, unselected, unavailable, cyclic,
	// self, or failed parents). It is never serialized semantic provenance;
	// ParentUUID keeps the logical evidence.
	SchedulingParentID *SessionID     // nil for operational roots
	SubagentPaths      []ResolvedPath // Child session transcript paths
	DebugPaths         []ResolvedPath // Debug artifact paths
	ModTime            time.Time      // Changed time of the source: when its content last changed
	ActiveModTime      time.Time      // Source file/WAL mtime for the staleness (active) gate; zero falls back to ModTime
	ProjectName        string         // Human-readable project name (optional, populated during discovery when cheap to extract)
	// ProjectWorktree is the project's canonical root path, resolved from the
	// OpenCode project tables when present. It refines project naming and worktree
	// grouping without changing CWD, which stays the session's own directory. It
	// is empty when the project tables do not attribute the session.
	ProjectWorktree string
	Title           string // Session title (optional, populated when available without extra I/O)
	Branch          string // Git branch active when session ran (optional, from session data not current repo)
	// RecordedRemote is the git remote the harness's own recording names for the
	// session: Codex's session_meta repository_url, Strike's sidecar remote. It
	// is explicit evidence, so it wins over anything git answers (see
	// ResolveGitRemote), and the tree and the import filter read it before the
	// session is stored. It is empty for a harness whose recording names none.
	RecordedRemote string
	Agent          string // Agent label for a subagent session (optional; OpenCode records it on the session row, like a Claude teammate's agent type)
	// Slug is the harness-generated session name, used as the display-name
	// fallback when Title is empty. Version, TokensIn, TokensOut, and Cost carry
	// the session-level aggregates the harness records on the session row, so
	// metadata reports them without folding entries. They stay empty or zero when
	// the source does not expose them.
	Slug      string
	Version   string
	TokensIn  int
	TokensOut int
	Cost      float64
	// OpenCodeModelVariant is the optional native session fallback; message
	// observations take precedence when deriving metadata.
	OpenCodeModelVariant string
	// EventSeq is the session's newest event sequence, a monotonic per-session
	// counter that advances on every mutation, including an in-place rewrite that
	// moves no time column. Change detection re-ingests a session whose EventSeq
	// exceeds the last ingested value. It is zero when the source has no event
	// sequence to read.
	EventSeq          int64
	CWD               string            // Working directory when session ran (optional, for git resolution fallback)
	CreatedAt         time.Time         // Session creation time when known (zero means use ModTime)
	DiscoveryWarnings []DiagnosticEntry // Non-fatal relationship issues found before metadata extraction
	TranscriptOrigin  TranscriptOrigin  // Typed materialization contract; zero means copy SourcePath as a transcript file.
	// Origin is who drove the session, as the harness adapter's evidence decided
	// it. An adapter that mines no origin evidence leaves it empty, and the
	// consumer resolves that to the visible fail-safe value.
	Origin sessionorigin.Origin
	// Signal names which rule step decided Origin. It exists purely for
	// explanatory reporting (the origin audit harness); no storage layer
	// persists it and no other consumer reads it.
	Signal sessionorigin.Signal
}

// stalenessSourceTime returns the source time the staleness (active) gate reads.
// It is the file or WAL mtime when the adapter recorded one separately from the
// changed clock, and otherwise the ModTime. An OpenCode SQLite winner reports a
// changed clock in ModTime and the raw file/WAL mtime in ActiveModTime, so a
// session still being written classifies active on its file mtime even when its
// changed clock is older.
func (s DiscoveredSession) stalenessSourceTime() time.Time {
	if !s.ActiveModTime.IsZero() {
		return s.ActiveModTime
	}
	return s.ModTime
}

// AdapterFactory creates a SourceAdapter with injected dependencies.
// The salt parameter is used by adapters to compute salted project hashes via
// DeriveProjectIdentifiers. Stub adapters in tests may ignore it.
type AdapterFactory func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter

// DiscoveryDiagnostic reports one source location an adapter could not fully
// enumerate during discovery. Discovery stays non-fatal per location, so the
// run continues; this record makes the skipped location visible in the result
// rather than only in a log line.
type DiscoveryDiagnostic struct {
	Provider Harness
	Code     string
	Location string
	Summary  string
	Detail   string
}

// DiscoveryDiagnosticReporter is the optional capability an adapter implements
// to surface per-location discovery failures after Discover returns. The
// pipeline collects these into its result so a caller sees a database that was
// skipped, instead of a silently short session count.
type DiscoveryDiagnosticReporter interface {
	DiscoveryDiagnostics() []DiscoveryDiagnostic
}

// DefaultAdapterRegistry maps providers to their adapter factories.
var DefaultAdapterRegistry = map[Harness]AdapterFactory{
	HarnessPi: func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter { return NewPiAdapter(fs, git, s) },
	HarnessClaudeCode: func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter {
		return NewClaudeAdapter(fs, git, s)
	},
	HarnessOpenCode: func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter {
		return NewOpenCodeAdapter(fs, git, s)
	},
	HarnessCodex: func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter {
		return NewCodexAdapter(fs, git, s)
	},
	HarnessCursor: func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter {
		return NewCursorAdapter(fs, git, s)
	},
	HarnessStrike: func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter {
		return NewStrikeAdapter(fs, git, s)
	},
	HarnessAntigravityCLI: func(fs FileSystem, git GitResolver, s salt.Salt) SourceAdapter {
		return NewAntigravityCLIAdapter(fs, git, s)
	},
}

// HarvestableHarnesses returns the harnesses this build can harvest: the keys
// of DefaultAdapterRegistry, in the contract's known order. The registry is
// the owner. This function holds no list of its own.
func HarvestableHarnesses() []Harness {
	return defaults.InKnownOrder(slices.Collect(maps.Keys(DefaultAdapterRegistry)))
}
