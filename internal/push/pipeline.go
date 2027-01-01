// Package push implements the peasant push pipeline: reading sessions from the local
// store, mapping metadata to the village schema, and uploading via concurrent
// multipart form requests.
package push

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/syncjobs"
	"github.com/peasant-labs/peasant/internal/title"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// DefaultConcurrency is the default maximum number of parallel uploads.
const DefaultConcurrency = 5

// connectionAbortThreshold is the number of consecutive connection errors that
// trigger a pipeline abort.
const connectionAbortThreshold = 3

// localPersistenceBudget bounds the local SQLite writes that record work the
// village has already accepted. It is generous compared with a row update and
// exists only so a database another process is holding cannot stall git.
const localPersistenceBudget = 10 * time.Second

// persistenceContext returns the context for local bookkeeping about work that
// already happened.
//
// It is deliberately NOT derived from the upload budget. --timeout bounds how
// long peasant waits on the NETWORK; a transcript the village has already
// accepted is on the village whether or not the budget survived the response,
// and the row that records it has to be written regardless. Sharing the budget
// made the ordinary "headers arrive, body stalls" failure — a proxy, a load
// balancer, a VPN — upload the transcript, lose the terminal receipt write to
// the same deadline, and then re-send the identical full transcript on every
// subsequent commit, forever.
func persistenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), localPersistenceBudget)
}

// recorder resolves the profile recorder for this run: the injected
// PipelineConfig.Recorder when set, otherwise the recorder threaded through
// the run context (Nop when profiling is off, so instrumentation calls stay
// cheap and the disabled path is byte-identical). It never returns nil.
func (p *Pipeline) recorder(ctx context.Context) perf.Recorder {
	if p.runCfg.Recorder != nil {
		return p.runCfg.Recorder
	}
	return perf.RecorderFromContext(ctx)
}

// safeSubjectID never carries raw caller-controlled identifiers into a profile.
// Hashing preserves stable grouping without exposing path-like session IDs.
func safeSubjectID(sessionID string) string {
	return fmt.Sprintf("session:%x", sha256.Sum256([]byte(sessionID)))
}

// outcomeForStatus maps a per-session push status to the profile outcome
// vocabulary: new/updated uploads are ok, explicit skips are skipped, and
// errors are failed. Profiling never changes the status itself.
func outcomeForStatus(s PushStatus) perf.Outcome {
	switch s {
	case PushStatusNew, PushStatusUpdated:
		return perf.OutcomeOK
	case PushStatusSkipped, PushStatusHeld:
		return perf.OutcomeSkipped
	default:
		return perf.OutcomeFailed
	}
}

// Pipeline orchestrates pushing local sessions to the Peasant village.
//
// It reads sessions from a PipelineStore, maps their metadata, reads transcript
// files via the injected FileSystem, and uploads via the injected Publisher.
// Publication input comes from the store, never from source or sidecar files.
type Pipeline struct {
	store        PipelineStore
	transport    Transport
	creds        *auth.Credentials
	cfg          *config.Config
	fs           ingest.FileSystem
	runCfg       PipelineConfig
	redactor     ingest.TextRedactor // safety-net redaction applied before upload
	stderr       io.Writer           // destination for non-fatal warnings and notices
	titles       title.Pipeline
	observations *actionObservations
	// jobs is nil when nobody follows the run, such as a push from the terminal.
	jobs *syncjobs.Push
}

// Publisher is the authoritative Village publication surface required by the
// push pipeline. Legacy multipart publishing is intentionally not part of this
// contract, so an unusable fallback cannot be wired into NewPipeline.
type Publisher interface {
	PublishAuthoritative(context.Context, schema.AuthoritativePublishRequest, io.Reader, string) (schema.AuthoritativePublishResponse, int, error)
	UpdateOwner(context.Context, schema.TranscriptID, schema.OwnerTranscriptUpdateRequest) (schema.OwnerTranscriptUpdateResponse, int, error)
}

// PipelineStore is the complete local persistence surface required by the push
// pipeline.
type PipelineStore interface {
	CandidateStore
	InsertPushLog(context.Context, ingest.PushLogEntry) error
	SessionsWithoutMetrics(context.Context) ([]ingest.HeldSession, error)
	ingest.PublicationInputReader
	ingest.FullSessionEntryReader
	ListEntries(context.Context, ingest.SessionID) ([]schema.SessionEntry, error)
	Publication(context.Context, string, string, schema.ProjectHash, string) (*store.PublicationRecord, error)
	SavePublication(context.Context, store.PublicationRecord) error
	RecordPublicationAttempt(context.Context, store.PublicationAttemptDiagnostic) error
	PublishedToVillage(context.Context, string, string, string) (bool, error)
	LatestSessionPublicationAttempt(context.Context, string, string, string) (*store.PublicationAttemptDiagnostic, error)
	SessionPublications(context.Context, string, string, []string) (map[string]store.PublicationRecord, error)
	SyncParentIdentities(context.Context, []ingest.PushSessionRow) ([]store.ParentIdentityRow, error)
}

// NewPipeline creates a push Pipeline with the given dependencies.
//
//   - store: candidate queries, publication receipt persistence, and audit writes
//   - transport: authoritative publication, owner update, and contract negotiation
//   - creds: authenticated credentials (API key, village URL)
//   - cfg: loaded application config (push method, visibility, output base path)
//   - fs: file system for reading metadata and transcript files
//   - runCfg: runtime flags from the CLI (dry-run, force, provider filter, etc.)
//   - redactor: safety-net redactor applied before upload; REQUIRED, see below
//   - stderr: writer for non-fatal warnings (pass os.Stderr in production)
//
// redactor must not be nil. The safety-net redaction it performs at upload
// time (step 1b of pushSession) is the last enforcement point before a
// session's metadata and entries leave the machine, so a Pipeline built
// without one would publish raw, un-redacted content. NewPipeline is the
// single production constructor, so refusing a nil redactor here — rather
// than letting the pipeline silently skip re-redaction — is the one place
// that can guarantee every caller gets it.
//
// When profiling, cfg.Redaction.CustomPatterns must describe the injected
// engine's configured custom patterns. Production callers construct the engine
// from this same config. Aggregate reports combine rules with the same ID;
// profiling withholds counts when their configured categories conflict.
func NewPipeline(
	store PipelineStore,
	transport Transport,
	creds *auth.Credentials,
	cfg *config.Config,
	fs ingest.FileSystem,
	runCfg PipelineConfig,
	redactor ingest.TextRedactor,
	stderr io.Writer,
	options ...PipelineOption,
) (*Pipeline, error) {
	if redactor == nil {
		return nil, fmt.Errorf(
			"what: NewPipeline was called with a nil redactor\n" +
				"why: the push pipeline's safety-net redaction (step 1b of pushSession) is the last enforcement point before session metadata and transcript entries leave this machine; a Pipeline without a redactor would publish that content un-redacted\n" +
				"where: internal/push.NewPipeline\n" +
				"when: constructing the push Pipeline, before any session is read or uploaded\n" +
				"means: no Pipeline was created and no push can proceed\n" +
				"fix: construct a real redact.Redactor (e.g. via redact.NewRedactor with the configured redaction level) and pass it to NewPipeline; production call sites (cmd_push.go, kickstart_journey.go, sync_handler.go) already do this",
		)
	}
	titles, err := title.Default()
	if err != nil {
		slog.Error("initialize canonical title pipeline for publication", "error", err)
	}
	pipeline := &Pipeline{
		store:     store,
		transport: transport,
		creds:     creds,
		cfg:       cfg,
		fs:        fs,
		runCfg:    runCfg,
		redactor:  redactor,
		stderr:    stderr,
		titles:    titles,
	}
	for _, option := range options {
		option(pipeline)
	}
	return pipeline, nil
}

// Run executes the push pipeline and returns the aggregate result.
//
// Behavior:
//   - "individual" push method without --source-harness returns an error.
//   - Sessions without metrics are held back; a notice is printed to stderr.
//   - With --dry-run: store queries and the reads that decide what would be sent
//     run, but no uploads, publication receipts, push_log writes, or local
//     publication-cursor updates occur.
//   - A session whose transcript this account deleted from Village is left out,
//     unless NamedSessionIDs names it (see onlineCheck).
//   - With --force: AllPushableSessions is called (all sessions, regardless of pushed_at).
//   - Uploads, and dry-run scans, are concurrent (bounded by PipelineConfig.Concurrency
//     or DefaultConcurrency); dry-run results keep the candidate order.
//   - 3 consecutive connection errors abort the pipeline.
//   - Receipt persistence failures become per-session errors; InsertPushLog
//     failures are logged to stderr rather than returned.
func (p *Pipeline) Run(ctx context.Context) (result *PushResult, err error) {
	startedAt := time.Now().UnixMilli()

	// Profile recorder for this run: the injected PipelineConfig.Recorder when
	// set, otherwise the context recorder (Nop when profiling is off). The
	// resolved recorder is threaded back into ctx so every downstream helper
	// (candidate query, negotiate, per-session work, annotations when driven
	// through the same context) records against one collector without
	// signature changes. Recording against Nop is cheap and changes no
	// behavior, so the disabled path stays byte-identical.
	rec := p.recorder(ctx)
	ctx = perf.ContextWithRecorder(ctx, rec)
	p, finishRedactionProfile := profileRedactionRun(ctx, p)
	defer finishRedactionProfile()
	// The CLI owns push.run around both transcript and annotation stages.
	// Pipeline instrumentation must not add a second run duration.
	var tracker ConcurrencyTracker
	var selected int
	defer func() {
		p.countRunTotals(rec, result, selected)
		rec.Count(perf.CounterPushConcurrencyHighWater, int64(tracker.HighWater()), perf.UnitCount, nil)
	}()

	// 1. Resolve effective visibility + content license (both uniform for the
	// run). They are what a first publish opens at; an update keeps what the
	// village holds unless the caller asked for a change (see pushSession).
	visibility := p.resolveVisibility()
	license := p.resolveLicense()
	// An explicit change also moves published transcripts, so one this version
	// would downgrade is refused before anything is read or sent.
	if p.changesVisibility() {
		if refusal := config.VisibilityChangeRefusal(p.runCfg.Visibility); refusal != nil {
			return nil, fmt.Errorf("refuse the requested visibility change before any upload: %w", refusal)
		}
	}

	// 2. Guard: individual mode is not yet implemented.
	if p.cfg.Push.Method == config.PushMethodIndividual && p.runCfg.SourceProvider == "" {
		rec.Error(perf.StagePushRun, fmt.Errorf("individual push method needs a session picker"), nil)
		return nil, fmt.Errorf(
			"push.method is set to %q in your config, which requires an interactive session "+
				"picker (not yet implemented). To push now, either run 'peasant kickstart' to "+
				"change your push method, or use --source-harness to filter by provider",
			config.PushMethodIndividual)
	}

	// 3. Query sessions from store.
	sessions, baseCount, err := p.getTargetSessions(ctx, perf.ParentSpanFromContext(ctx))
	if err != nil {
		rec.Error(perf.StagePushDiscovery, fmt.Errorf("candidate database query failed; check local storage before retrying"), nil)
		return nil, fmt.Errorf("get target sessions: %w", err)
	}
	rec.Count(perf.CounterPushSessionsSelected, int64(len(sessions)), perf.UnitCount, nil)
	selected = len(sessions)

	// 4. Warn about held-back sessions (missing metrics), for this push's scope
	// only. A hook fires on every commit in ONE repository; listing another
	// repository's session identifiers there is both noise and disclosure.
	p.noticeHeld(ctx)

	// 5. Handle empty-result states.
	if len(sessions) == 0 {
		code, reason := p.emptyReason(ctx, baseCount)
		return &PushResult{BaseCandidateCount: baseCount, EmptyCode: code, EmptyReason: reason}, nil
	}

	result = &PushResult{BaseCandidateCount: baseCount}
	defer func() { settleUnanswered(result) }()

	concurrency := p.runCfg.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}

	// 6. Dry-run: a scan exercising the SAME pushSession pre-flight as the
	// real path (read → guards → map → client-side validate), diverging only at the
	// side-effecting upload + persistence, which pushSession skips when DryRun is
	// set. No village negotiation (no HTTP), so the forecast emits the CLI's own
	// contract version; no audit log. The scan runs through the same bounded
	// worker pool as uploads, and each result lands in its input slot so the
	// forecast keeps the candidate order whatever order the workers finish in.
	// The upload high-water counter stays at zero: a scan uploads nothing.
	if stopBeforeRemoteNegotiation(p.runCfg.DryRun) {
		online, err := checkOnline(ctx, p.store, p.transport, p.creds, p.runCfg.NamedSessionIDs, sessions)
		if err != nil {
			return result, err
		}
		var leftOut []SessionPushResult
		sessions, leftOut = online.leaveOut(sessions)
		scanned := make([]SessionPushResult, len(sessions))
		var g errgroup.Group
		g.SetLimit(concurrency)
		for i, sess := range sessions {
			g.Go(func() error {
				// The offline scan passes an explicitly UNKNOWN support value: it
				// derives local requirements but performs no negotiation, so it can
				// neither refuse for an unqueried receiver nor authorize an upload.
				scanned[i] = p.pushSession(ctx, sess, visibility, license, defaults.PublishSchemaVersion, RemoteCapabilitySupport{}, online, perf.ParentSpanFromContext(ctx))
				return nil // errors are collected in the session results
			})
		}
		_ = g.Wait()
		for _, sr := range append(scanned, leftOut...) {
			result.Sessions = append(result.Sessions, sr)
			result.countStatus(sr.Status)
		}
		return result, nil // no audit log for dry-run
	}
	// Validate a coherent database capture before the first remote negotiation.
	// Each session captures again immediately before constructing its publication.
	outcome, err := p.preflight(ctx, sessions, rec)
	result.Sessions = append(result.Sessions, outcome.refused...)
	for _, refused := range outcome.refused {
		result.countStatus(refused.Status)
	}
	if err != nil {
		return result, err
	}
	if len(outcome.valid) == 0 {
		// Nothing is left to publish, so the village is never contacted: a run
		// that refused every candidate must not open a connection to negotiate
		// a contract for zero uploads.
		return result, nil
	}
	sessions = outcome.valid
	if p.observations != nil {
		var scopeErr error
		if p.observations.ready {
			scopeErr = p.observations.current(ctx, func() error { return nil })
		} else {
			scopeErr = p.observations.capture(ctx, p.creds)
		}
		if scopeErr != nil {
			return result, stoppedUnanswered(ctx, scopeErr)
		}
	}

	// 6a. Leave out the sessions whose transcripts this account deleted. It comes
	// after the account check, because the receipts it reads are this account's.
	online, err := checkOnline(ctx, p.store, p.transport, p.creds, p.runCfg.NamedSessionIDs, sessions)
	if err != nil {
		return result, err
	}
	sessions, leftOut := online.leaveOut(sessions)
	result.Sessions = append(result.Sessions, leftOut...)
	for _, session := range leftOut {
		result.countStatus(session.Status)
	}
	if len(sessions) == 0 {
		return result, nil // nothing is left to send, so there is no contract to agree on
	}

	// 6b. Version-negotiation preflight: query the village's accepted
	// contract window and freshly fetch its capability advertisement, then
	// decide the emit version. Aborts the whole push on an upgrade-CLI or
	// non-downgradable mismatch; downgrade-emits (with a one-line warning) when
	// the CLI is ahead. Skipped above for dry-run (no HTTP). The fresh
	// advertisement is what every session in this run is checked against; a
	// cached scan result is never consulted.
	emit, support, err := p.negotiate(ctx)
	if err != nil {
		return result, err
	}

	// 7. Concurrent uploads via errgroup, smallest first when a budget applies.
	sessions = orderForBudget(ctx, sessions)

	var (
		mu         sync.Mutex
		connErrors int   // rolling count of consecutive connection errors
		abortErr   error // non-nil when pipeline should abort further goroutines
	)

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)

	for _, sess := range sessions {
		sess := sess // capture for goroutine
		g.Go(func() error {
			// Check if pipeline has already been aborted.
			mu.Lock()
			if abortErr != nil {
				mu.Unlock()
				return nil // skip quietly; aborting
			}
			mu.Unlock()

			if rec.Enabled() {
				tracker.Enter()
			}
			sr := p.pushFollowedSession(gctx, sess, visibility, license, emit, support, online, perf.ParentSpanFromContext(gctx))
			if rec.Enabled() {
				tracker.Exit()
			}

			mu.Lock()
			defer mu.Unlock()
			result.Sessions = append(result.Sessions, sr)
			result.countStatus(sr.Status)

			if sr.Status == PushStatusError && isConnectionError(sr.Error) {
				connErrors++
				if connErrors >= connectionAbortThreshold {
					abortErr = fmt.Errorf(
						"aborting: %d connection failures to %s — check your network or peasant online URL",
						connErrors, p.creds.VillageURL)
				}
			} else if sr.Status != PushStatusError {
				// Reset rolling count on any successful (or non-error) result.
				connErrors = 0
			}

			return nil // errors are collected in result.Sessions, not returned via errgroup
		})
	}
	_ = g.Wait()

	if abortErr != nil {
		rec.Error(perf.StagePushRun, fmt.Errorf("push stopped after repeated connection failures; check network access before retrying"), nil)
		return result, abortErr
	}
	if result.Skipped > 0 && result.New == 0 && result.Updated == 0 && result.Errors == 0 && result.Held == 0 {
		if p.runCfg.Repository != nil {
			result.EmptyCode, result.EmptyReason = p.emptyReason(ctx, baseCount)
		} else {
			result.EmptyCode = clicontract.EmptyNothingChanged
			result.EmptyReason = "All selected sessions already pushed with unchanged content and publication settings."
		}
	}

	// 8. Write audit log entry. Like receipt persistence this records work that
	// already happened, so it runs on its own context rather than the upload budget.
	auditCtx, cancelAudit := persistenceContext(ctx)
	defer cancelAudit()
	finishedAt := time.Now().UnixMilli()
	if err := p.store.InsertPushLog(auditCtx, ingest.PushLogEntry{
		StartedAt:       startedAt,
		FinishedAt:      &finishedAt,
		VillageURL:      p.creds.VillageURL,
		SessionsPushed:  result.New,
		SessionsUpdated: result.Updated,
		SessionsSkipped: result.Skipped,
		SessionsFailed:  result.Errors,
		UserID:          p.creds.UserID,
		Username:        p.creds.Username,
	}); err != nil {
		// The write no longer inherits the upload budget, so a failure here is a
		// real one rather than the SQLite "interrupted" a cancelled run used to
		// produce, and is reported as itself.
		fmt.Fprintf(p.stderr, "warning: audit log: %v\n", err)
	}

	return result, nil
}

// countRunTotals records the run-level session outcome counters once per run
// from the aggregate PushResult: published (new + updated), failed, and
// skipped. Per-session outcomes already ride on their push.session spans; the
// counters give the reduced profile its deterministic totals. Counts run
// against the (possibly Nop) recorder, so the disabled path is unchanged.
func (p *Pipeline) countRunTotals(rec perf.Recorder, result *PushResult, selected int) {
	if result == nil {
		return
	}
	published := result.New + result.Updated
	if p.runCfg.DryRun {
		published = 0 // Forecasts are not remote publications.
	}
	rec.Count(perf.CounterPushSessionsPublished, int64(published), perf.UnitCount, nil)
	rec.Count(perf.CounterPushSessionsFailed, int64(result.Errors), perf.UnitCount, nil)
	// Selected sessions not reached after a fail-closed preflight or connection
	// abort were skipped, not published. Do not alter the historical PushResult.
	skipped := result.Skipped + max(0, selected-len(result.Sessions))
	rec.Count(perf.CounterPushSessionsSkipped, int64(skipped), perf.UnitCount, nil)
}

// resolveVisibility returns the visibility this run publishes a first
// publication at, and the one an explicit visibility change moves an update to.
//
// It defers to the shared resolver rather than repeating the precedence, so the
// value the pipeline acts on can never differ from the value the command
// disclosed to the user. An update the caller did not ask to change keeps the
// audience the transcript has on the village instead.
func (p *Pipeline) resolveVisibility() schema.Visibility {
	return config.EffectiveVisibility(p.runCfg.Visibility, p.cfg).Effective
}

// resolveLicense returns the effective content license for this run, the
// LicenseChoice the consent screens restate. An unset license returns "" so
// MapMetadata omits the field and the village stores NULL. An update sends it
// only when the caller asked for a license change.
func (p *Pipeline) resolveLicense() schema.License {
	return NewLicenseChoice(p.runCfg, p.cfg).License
}

// changesVisibility reports whether the caller asked for a visibility change,
// which is what lets an update move a published transcript. The request names
// its own value; a change flag without one would silently mean the configured
// default, which is exactly what an update must not apply.
func (p *Pipeline) changesVisibility() bool {
	return p.runCfg.ChangeVisibility && p.runCfg.Visibility != ""
}

// changesLicense is changesVisibility for the content license.
func (p *Pipeline) changesLicense() bool {
	return NewLicenseChoice(p.runCfg, p.cfg).Explicit
}

// getTargetSessions determines which sessions to push based on flags and config.
//
// It delegates the base candidate query to the shared QueryPushCandidates helper
// (the SAME helper the interactive wizard uses), then applies the wizard
// whitelist and the branch-aware selection filter. cfg.Push.Sources is threaded
// into the query so the by-source method behaves identically on both paths.
// The returned baseCount is the number of candidates from QueryPushCandidates
// BEFORE any selection filtering — surfaced so callers can tell "selection
// excluded everything" from "nothing to push" without a second query.
func (p *Pipeline) getTargetSessions(ctx context.Context, parentSpanID string) (kept []ingest.PushSessionRow, baseCount int, err error) {
	rec := p.recorder(ctx)
	discoverySpan := rec.StartChildSpan(perf.StagePushDiscovery, parentSpanID, nil)
	base, err := QueryPushCandidates(ctx, p.store, PushCandidateQuery{
		Force:          p.runCfg.Force,
		SourceProvider: p.runCfg.SourceProvider,
		Method:         p.cfg.Push.Method,
		Sources:        p.cfg.Push.Sources,
	})
	if err != nil {
		discoverySpan.End(perf.OutcomeFailed, nil)
		return nil, 0, err
	}
	discoverySpan.End(perf.OutcomeOK, nil)
	baseCount = len(base)

	selectionSpan := rec.StartChildSpan(perf.StagePushSelection, parentSpanID, nil)
	kept, withheld := NarrowCandidates(base, p.runCfg)
	kept = p.dropInheritedWithUnreadyRoot(ctx, kept)
	p.noticeWithheld(withheld)
	selectionSpan.End(perf.OutcomeOK, nil)
	return kept, baseCount, nil
}

// orderForBudget puts the cheapest sessions first when the run is working
// against a deadline, and leaves the order alone otherwise.
//
// A fixed budget spent on one oversized transcript buys nothing: the upload is
// cut off, nothing is recorded, and the next commit spends the whole budget on
// exactly the same session. Sending the small ones first means a bounded run
// always converts its budget into recorded progress, and the large session is
// then the only one left — which is the state that tells the user plainly that
// it needs a manual run or a bigger budget.
//
// Token total is the proxy for upload size: it is already on the row (no extra
// I/O) and it tracks the transcript content that dominates the request body.
// Without a deadline the order is untouched, so an ordinary push behaves exactly
// as it did.
func orderForBudget(ctx context.Context, sessions []ingest.PushSessionRow) []ingest.PushSessionRow {
	if _, bounded := ctx.Deadline(); !bounded || len(sessions) < 2 {
		return sessions
	}
	ordered := append([]ingest.PushSessionRow(nil), sessions...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].TokensTotal != ordered[j].TokensTotal {
			return ordered[i].TokensTotal < ordered[j].TokensTotal
		}
		return ordered[i].SessionID < ordered[j].SessionID
	})
	return ordered
}

// NarrowCandidates narrows push candidates the way a run does, in the run's
// order: to the wizard's choice, to the sessions the auto-publish rules
// pinned, to the saved selection, then to the repository scope. Everything
// that describes a run before it starts (the rules' plan and the redaction
// record) narrows through it, so it describes what the run sends. withheld
// are the sessions the selection kept out, within the repository scope: a
// hook firing in one repository must not report branch conflicts belonging
// to another one on every commit.
func NarrowCandidates(sessions []ingest.PushSessionRow, runCfg PipelineConfig) (kept, withheld []ingest.PushSessionRow) {
	if runCfg.FilterSessionIDs != nil {
		chosen := make(map[string]bool, len(runCfg.FilterSessionIDs))
		for _, id := range runCfg.FilterSessionIDs {
			chosen[id] = true
		}
		sessions = keepSessions(sessions, chosen)
	}
	if runCfg.PinnedSessionIDs != nil {
		sessions = keepSessions(sessions, runCfg.PinnedSessionIDs)
	}
	kept, withheld = ApplySelection(sessions, runCfg.inheritingSelection())
	kept = ApplyRepositoryScope(kept, runCfg.Repository)
	return dropInheritedWithoutRoot(kept, runCfg), ApplyRepositoryScope(withheld, runCfg.Repository)
}

// dropInheritedWithoutRoot removes each session admitted only by its root's
// selection when the root itself is not among the sessions kept: a subagent
// session inherits the selection of a parent the run sends, never of one it
// leaves out.
func dropInheritedWithoutRoot(kept []ingest.PushSessionRow, runCfg PipelineConfig) []ingest.PushSessionRow {
	if len(runCfg.InheritSelection) == 0 {
		return kept
	}
	present := make(map[string]bool, len(kept))
	for _, session := range kept {
		present[session.SessionID] = true
	}
	out := make([]ingest.PushSessionRow, 0, len(kept))
	for _, session := range kept {
		if root, inherited := runCfg.SelectionInheritedFrom(session.SessionID); inherited && !present[root] {
			continue
		}
		out = append(out, session)
	}
	return out
}

// dropInheritedWithUnreadyRoot removes each session admitted only by its
// root's selection when the root is not ready to publish. The root's readiness
// is the same check its own upload makes; it is read once per root.
func (p *Pipeline) dropInheritedWithUnreadyRoot(ctx context.Context, kept []ingest.PushSessionRow) []ingest.PushSessionRow {
	if len(p.runCfg.InheritSelection) == 0 {
		return kept
	}
	rows := make(map[string]ingest.PushSessionRow, len(kept))
	for _, session := range kept {
		rows[session.SessionID] = session
	}
	ready := map[string]bool{}
	out := make([]ingest.PushSessionRow, 0, len(kept))
	for _, session := range kept {
		root, inherited := p.runCfg.SelectionInheritedFrom(session.SessionID)
		if !inherited {
			out = append(out, session)
			continue
		}
		rootReady, known := ready[root]
		if !known {
			input, _, err := p.readPublicationInput(ctx, rows[root])
			rootReady = err == nil && ValidatePublicationInput(input) == nil
			ready[root] = rootReady
		}
		if rootReady {
			out = append(out, session)
		}
	}
	return out
}

// keepSessions returns the sessions keep names, in order, in a new slice.
func keepSessions(sessions []ingest.PushSessionRow, keep map[string]bool) []ingest.PushSessionRow {
	out := make([]ingest.PushSessionRow, 0, len(sessions))
	for _, session := range sessions {
		if keep[session.SessionID] {
			out = append(out, session)
		}
	}
	return out
}

// ApplyRepositoryScope narrows sessions to the canonical project identities one
// repository admits. A nil scope applies no filter.
func ApplyRepositoryScope(sessions []ingest.PushSessionRow, scope *RepositoryScope) []ingest.PushSessionRow {
	if scope == nil {
		return sessions
	}
	kept := make([]ingest.PushSessionRow, 0, len(sessions))
	for _, session := range sessions {
		if scope.Admits(session.ProjectHash) {
			kept = append(kept, session)
		}
	}
	return kept
}

// ApplySelection partitions sessions using command-prepared branch-aware
// decisions. A nil selection applies no filter (all sessions kept). Sessions
// withheld due to a multi-project branch conflict (AND-strict) are returned
// separately so callers surface them rather than silently dropping them. This
// is the single shared selection filter used by BOTH the pipeline and the CLI
// consent listing, so the dry-run, consent, and real-push sets are identical
// by construction.
func ApplySelection(sessions []ingest.PushSessionRow, sel *SessionSelection) (kept, withheld []ingest.PushSessionRow) {
	if sel == nil {
		return sessions, nil
	}
	for _, s := range sessions {
		switch sel.Decision(ingest.SessionID(s.SessionID)) {
		case ingest.BranchMatchYes:
			kept = append(kept, s)
		case ingest.BranchMatchWithheldConflict:
			withheld = append(withheld, s)
		case ingest.BranchMatchNo:
			// Not in this selection — dropped (not surfaced).
		}
	}
	return kept, withheld
}

// emptyReason explains a push that had nothing to send, in the terms of whatever
// actually made it empty.
//
// A repository scope answers for itself on EVERY path, not only when the base
// query happened to be empty. How many candidates OTHER projects had says
// nothing about this repository, yet it used to decide the wording: on a machine
// with any other pending work at all — the normal state with more than one
// repository — a scope with 150 recorded, already-pushed sessions was told its
// candidates were "all recorded for other projects", that 'peasant ingest' would
// make its sessions "recorded", and that it could push without --repository,
// which is the containment the flag exists to provide. The three states a scope
// can actually be in are read off the scope's own recorded sessions instead.
//
// The code beside the reason is the same answer in the closed set a --json
// document carries, so a program can branch on it without reading the prose.
func (p *Pipeline) emptyReason(ctx context.Context, baseCount int) (clicontract.EmptyCode, string) {
	if p.runCfg.Repository != nil {
		all, allErr := p.allPushable(ctx)
		return p.scopedEmptyReason(all, allErr, baseCount)
	}
	// A selection that removed every candidate is its own answer. Saying
	// "already pushed, use --force" there would be the opposite of the truth and
	// would point at a flag that cannot widen a selection.
	if p.runCfg.Selection != nil && baseCount > 0 {
		return clicontract.EmptyFiltersExcludedAll, p.renderEmpty(
			"No sessions match the configured selection. Widen the selection in your config (or run 'peasant kickstart') to include the projects and branches you want pushed.",
			fmt.Sprintf("%d candidate session(s) were eligible before it. --force re-pushes already-pushed sessions; it cannot widen a selection.", baseCount))
	}
	all, allErr := p.allPushable(ctx)
	if allErr != nil || len(all) == 0 {
		return clicontract.EmptyStoreHasNoSessions, "Nothing to push. Run 'peasant ingest' first to import your sessions."
	}
	return clicontract.EmptyNothingChanged, "All sessions already pushed. Use --force to re-push."
}

// allPushable reads every session that could ever be pushed, reporting a read
// failure once rather than silently treating it as an empty store.
func (p *Pipeline) allPushable(ctx context.Context) ([]ingest.PushSessionRow, error) {
	all, err := p.store.AllPushableSessions(ctx)
	p.recorder(ctx).Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
	if err != nil {
		fmt.Fprintf(p.stderr, "warning: check total sessions: %v\n", err)
	}
	return all, err
}

// renderEmpty joins the one-line answer with the fuller explanation, or returns
// the one line alone under --quiet.
//
// A hook runs with --quiet, where the empty-state line is the ENTIRE output of
// every commit and every push. The full explanation embeds the resolved scope,
// and with it every directory that scope admits: on a monorepo that measured
// 4,585 bytes per commit. The summary line is complete on its own — it names the
// scope, what was found, and the next command — so nothing actionable is lost.
func (p *Pipeline) renderEmpty(summary string, detail ...string) string {
	if p.runCfg.Quiet {
		return summary
	}
	lines := make([]string, 0, len(detail)+1)
	lines = append(lines, summary)
	for _, line := range detail {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// scopedEmptyReason explains a repository-scoped push that sent nothing, in
// terms of that scope's OWN recorded sessions.
//
// It distinguishes the three states honestly, because the remedy differs in
// each: nothing recorded here (ingest), recorded but excluded by another
// narrowing (widen that narrowing), and recorded and already published (--force,
// or new work). None of them is ever answered by dropping the scope.
//
// A read failure carries no code: none of the closed set is true of it, and
// the reason says the cause could not be determined.
func (p *Pipeline) scopedEmptyReason(all []ingest.PushSessionRow, allErr error, baseCount int) (clicontract.EmptyCode, string) {
	scope := p.runCfg.Repository
	if allErr != nil {
		return "", p.renderEmpty(
			fmt.Sprintf(
				"Nothing was pushed for scope %s: the indexed sessions could not be read to say why. Check the analytics store, then re-run '%s'.",
				scope.Summary(), p.manualPushCommand("--dry-run")),
			"Scope: "+scope.Describe(),
			"No session was eligible, and the indexed sessions could not be read to say why. --force re-pushes already-pushed sessions; it cannot widen a repository scope.")
	}
	// The one cause of a thin or empty scope that no amount of ordinary
	// ingesting fixes. It is stated in the SUMMARY line rather than the detail
	// because a hook runs with --quiet, where the summary is the only line
	// printed — the state it diagnoses used to be invisible to exactly the user
	// living in it, who then saw the same unchanged line on every commit forever.
	stale := p.staleIdentityNote(all)
	recorded := ApplyRepositoryScope(all, scope)
	if len(recorded) == 0 {
		// The prose is the scope's, but the code names the cause: a store
		// with no session at all has nothing for any filter to exclude, and
		// the same store reports the same code without --repository.
		code := clicontract.EmptyFiltersExcludedAll
		if len(all) == 0 {
			code = clicontract.EmptyStoreHasNoSessions
		}
		return code, p.renderEmpty(
			joinSentences(
				fmt.Sprintf("No sessions are indexed for scope %s.", scope.Summary()),
				stale,
				p.noRecordedSessionsPrecondition(scope.Root)),
			"Scope: "+scope.Describe(),
			"Nothing was eligible and nothing was withheld — this scope has no indexed sessions at all, so --force has nothing to re-push.",
			priorCandidateNote(baseCount))
	}
	// The selection is applied on top, so a scope that IS populated but whose
	// sessions the configured selection removes is reported as the selection's
	// doing rather than as an empty repository.
	selected, _ := ApplySelection(recorded, p.runCfg.Selection)
	if len(selected) == 0 {
		return clicontract.EmptyFiltersExcludedAll, p.renderEmpty(
			joinSentences(
				fmt.Sprintf(
					"No sessions match the configured selection inside scope %s: %d session(s) are recorded for this repository and the selection excluded every one of them. Widen the selection in your config (or run 'peasant kickstart').",
					scope.Summary(), len(recorded)),
				stale),
			"Scope: "+scope.Describe(),
			"--force re-pushes already-pushed sessions; it cannot widen a selection, and it cannot widen a repository scope.",
			priorCandidateNote(baseCount))
	}
	if p.runCfg.UnknownFolder > 0 && p.runCfg.StartedBefore == 0 {
		return clicontract.EmptyFiltersExcludedAll, p.renderEmpty(
			joinSentences(
				fmt.Sprintf(
					"No new sessions to push for scope %s. %d session(s) here have no known folder, and automatic publishing leaves those out. To publish one of them, choose it with '%s'.",
					scope.Summary(), p.runCfg.UnknownFolder, p.manualPushCommand("")),
				stale),
			"Scope: "+scope.Describe(),
			priorCandidateNote(baseCount))
	}
	if p.runCfg.StartedBefore > 0 {
		return clicontract.EmptyFiltersExcludedAll, p.renderEmpty(
			joinSentences(
				fmt.Sprintf(
					"No new sessions to push for scope %s. Automatic publishing sends the sessions you start after you turn it on: %d here began before that, or have no recorded start. To publish one of them, choose it with '%s'.",
					scope.Summary(), p.runCfg.StartedBefore, p.manualPushCommand("")),
				stale),
			"Scope: "+scope.Describe(),
			priorCandidateNote(baseCount))
	}
	return clicontract.EmptyNothingChanged, p.renderEmpty(
		joinSentences(
			fmt.Sprintf(
				"No new sessions to push for scope %s: %d session(s) are recorded for it and none changed since they were published. Re-push them with '%s'.",
				scope.Summary(), len(selected), p.manualPushCommand("--force")),
			stale),
		"Scope: "+scope.Describe(),
		fmt.Sprintf(
			"%d session(s) are recorded for it and none were eligible for this run: they have already been pushed and are unchanged since, or a provider filter excluded them. No other project was considered.",
			len(selected)),
		fmt.Sprintf(
			"New work here becomes pushable once an agent session is recorded in %s and '%s' has imported it; ingest reads every configured source wherever it is run from, so there is nothing to re-run until there is new work.",
			scope.Root, p.ingestCommand("")),
		priorCandidateNote(baseCount))
}

// manualPushCommand renders a scoped recovery from the typed command binding,
// retaining bound state directories while dropping hook-only flags.
func (p *Pipeline) manualPushCommand(extraFlag string) string {
	root := ""
	if p.runCfg.Repository != nil {
		root = p.runCfg.Repository.Root
	}
	command := clicommand.ManualPush(root, p.runCfg.CommandBinding)
	if extraFlag != "" {
		command += " " + extraFlag
	}
	return command
}

// noRecordedSessionsPrecondition states what actually has to become true before
// a scope with nothing in it can push anything.
//
// It used to say "run 'peasant ingest' inside <root>". That is not a remedy:
// ingest is not directory-scoped — it discovers every configured harness source
// on the machine regardless of the working directory — so running it there
// changes nothing, and the identical line prints on the next push, forever. What
// is missing is not a command but recorded work carrying this repository's
// identity.
func (p *Pipeline) noRecordedSessionsPrecondition(root string) string {
	return fmt.Sprintf(
		"'%s' will not change this on its own: it imports every configured source no matter which directory it runs from, and this scope is empty because no imported session carries this repository's identity yet. "+
			"A session gets that identity by being recorded while an agent works in %s (or in a clone of the same origin remote); run that ingest command after the work exists, then push again.",
		p.ingestCommand(""), root)
}

// staleIdentityNote reports work recorded inside this repository that the scope
// cannot reach, and names the ONE command that recovers it without collateral.
//
// It is printed only against evidence: a directory that still exists inside
// this worktree, whose sessions carry an identity the scope does not admit.
// Both halves matter.
//
// Without the existence half, the advice destroys data. When a repository has
// been MOVED, the recorded working directory is gone; a re-ingest re-derives
// the identity from that dead path, and the sessions become unreachable from
// every scope with nothing to re-run. The note used to print on all three
// scoped-empty branches unconditionally, including the routine already-pushed
// one a hooked repository reaches on every single commit.
//
// Without the session half there is nothing to recover, so there is nothing to
// say — and naming a concrete session is what makes the scoped command
// runnable. The scoped form is the one recommended: the unscoped
// 'peasant ingest --force' re-ingests every project on the machine and clears
// every already-published marker, after which the next push re-uploads the
// user's whole corpus — under a hook, on every commit.
func (p *Pipeline) staleIdentityNote(all []ingest.PushSessionRow) string {
	for _, unadmitted := range p.runCfg.Repository.Unadmitted() {
		count, example := 0, ""
		for _, session := range all {
			if session.ProjectHash == string(unadmitted.Hash) {
				count++
				if example == "" || session.SessionID < example {
					example = session.SessionID
				}
			}
		}
		if count == 0 {
			continue
		}
		return fmt.Sprintf(
			"%d session(s) recorded in %s carry a project identity this scope does not admit, so they are not reachable here; "+
				"re-derive those alone with '%s' — NOT the unscoped '%s', "+
				"which re-ingests every project on this machine and clears every already-published marker, so the next push re-uploads all of them.",
			count, unadmitted.Directory,
			p.ingestCommand("--force --session "+shellQuote(example)),
			p.ingestCommand("--force"))
	}
	return ""
}

// ingestCommand renders ingest in the same config/data/state context as push.
func (p *Pipeline) ingestCommand(flags string) string {
	prefix := clicommand.Prefix(p.runCfg.CommandBinding)
	command := prefix + " ingest"
	if flags != "" {
		command += " " + flags
	}
	return command
}

// joinSentences joins the parts of a one-line answer, dropping the empty ones.
// The stale-identity diagnosis is absent whenever there is no evidence for it,
// and an empty middle must not leave a double space in the line a hook prints.
func joinSentences(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " ")
}

// priorCandidateNote states how many sessions this run had before the scope
// narrowed it, and claims nothing about whose they are. Asserting they were "all
// recorded for other projects" was false whenever a selection, not the scope,
// was what removed them.
func priorCandidateNote(baseCount int) string {
	if baseCount == 0 {
		return ""
	}
	return fmt.Sprintf("%d session(s) were eligible for this run before this scope narrowed it.", baseCount)
}

// noticeHeld reports the sessions that cannot be pushed until their metrics are
// computed. Repository-scoped runs omit sessions outside that repository;
// ordinary unscoped pushes retain the complete notice.
//
// The unscoped form printed other repositories' session identifiers on every
// commit a hook fired on, including under --quiet. Its sibling withheld notice
// was already moved behind the same narrowing.
func (p *Pipeline) noticeHeld(ctx context.Context) {
	held, heldErr := p.store.SessionsWithoutMetrics(ctx)
	p.recorder(ctx).Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
	if heldErr != nil {
		fmt.Fprintf(p.stderr, "warning: check held sessions: %v\n", heldErr)
	}
	scoped := held
	if p.runCfg.Repository != nil {
		scoped = make([]ingest.HeldSession, 0, len(held))
		for _, session := range held {
			if p.runCfg.Repository.Admits(session.ProjectHash) {
				scoped = append(scoped, session)
			}
		}
	}
	if len(scoped) == 0 {
		return
	}
	fmt.Fprintf(p.stderr,
		"notice: %d session(s) held back (missing metrics — run 'peasant ingest' to complete):\n",
		len(scoped))
	for _, session := range scoped {
		fmt.Fprintf(p.stderr, "  held %s\n", session.SessionID)
	}
}

// noticeWithheld emits a non-fatal notice for sessions withheld from the push
// due to a multi-project branch-selection conflict. No interactive override is
// currently offered, so the pipeline flags these sessions rather than silently
// including or dropping them.
func (p *Pipeline) noticeWithheld(withheld []ingest.PushSessionRow) {
	if len(withheld) == 0 {
		return
	}
	fmt.Fprintf(p.stderr, "note: %d session(s) withheld from push (conflicting branch selection)\n", len(withheld))
	if p.runCfg.Verbose {
		for _, s := range withheld {
			fmt.Fprintf(p.stderr, "  withheld: %s/%s  (conflicting branch selection)\n", s.HostSlug, s.SessionID)
		}
	}
}

// errStoppedBeforePublished is the failure of a session stopped before Village was
// asked to publish it. Parts that already arrived are not a transcript.
var errStoppedBeforePublished = fmt.Errorf("%w before it was published, so nothing new is online", syncjobs.ErrStopped)

// pushFollowedSession is pushSession under the session's job. A stop that comes
// before everything was sent is the session's own failure, whatever error the
// step it interrupted returned.
func (p *Pipeline) pushFollowedSession(
	ctx context.Context,
	sess ingest.PushSessionRow,
	visibility schema.Visibility,
	license schema.License,
	emit schema.PushContractVersion,
	support RemoteCapabilitySupport,
	check *onlineCheck,
	parentSpanID string,
) (result SessionPushResult) {
	job := p.jobs.Session(sess.SessionID)
	if job == nil {
		return p.pushSession(ctx, sess, visibility, license, emit, support, check, parentSpanID)
	}
	defer func() {
		switch result.Status {
		case PushStatusNew, PushStatusUpdated, PushStatusSkipped:
			job.Settle(true)
		default:
			job.Settle(false)
		}
	}()
	ctx, release := job.Bind(ctx)
	defer release()
	if job.Prepare() != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: errStoppedBeforePublished}
	}
	result = p.pushSession(village.ContextWithUploadProgress(ctx, job), sess, visibility, license, emit, support, check, parentSpanID)
	if result.Status == PushStatusError && stoppedBeforePublished(job) {
		result.Error = errStoppedBeforePublished
	}
	return result
}

func stoppedBeforePublished(job *syncjobs.Job) bool { return job.Stopped() && !job.Arrived() }

// pushSession publishes one coherent database capture without source file access.
func (p *Pipeline) pushSession(
	ctx context.Context,
	sess ingest.PushSessionRow,
	visibility schema.Visibility,
	license schema.License,
	emit schema.PushContractVersion,
	support RemoteCapabilitySupport,
	check *onlineCheck,
	parentSpanID string,
) (sr SessionPushResult) {
	// Profile spans for this session. The session span is the parent for every
	// per-session stage; its safe subject is the sanitized session token (never
	// raw paths, remotes, or transcript text). The deferred End maps the
	// returned status to the profile outcome vocabulary, so profiling can never
	// mark a failed push successful: Error always ends failed.
	rec := p.recorder(ctx)
	var subjectAttrs perf.Attributes
	if rec.Enabled() {
		subjectAttrs = perf.Attributes{perf.AttrSafeSubjectID: safeSubjectID(sess.SessionID)}
	}
	sessionSpan := rec.StartChildSpan(perf.StagePushSession, parentSpanID, subjectAttrs)
	if rec.Enabled() {
		ctx = perf.ContextWithRecorder(ctx, sessionRecorder{Recorder: rec, subject: subjectAttrs[perf.AttrSafeSubjectID]})
		ctx = perf.ContextWithParentSpan(ctx, sessionSpan.ID())
		p = profileRedactionSession(ctx, p)
	}
	defer func() {
		sessionSpan.End(outcomeForStatus(sr.Status), nil)
	}()

	online := check.state(sess.SessionID)
	stage := startProfileStage(rec, sessionSpan.ID(), subjectAttrs, perf.StagePushSessionLoad)
	defer func() { stage.finish(sr.Error) }()
	// mayBeOnline is that Village may hold what this call sent.
	mayBeOnline := false
	defer func() { sr.MayBeOnline = mayBeOnline && sr.Status == PushStatusError }()
	// A pass over a large session takes a while and cannot be interrupted, so an
	// ended run or a stopped session is noticed between the passes.
	ended := func() bool { return ctx.Err() != nil }
	endedResult := func() SessionPushResult {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("prepare the session for publication: %w; nothing was sent", ctx.Err())}
	}
	input, detail, err := p.readPublicationInput(ctx, sess)
	rec.Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
	if err == nil {
		err = ValidatePublicationInput(input)
	}
	if reason, _ := NotReadyReasonOf(err); reason == NotReadyNoModelReply {
		// Re-indexing alone cannot clear it; a later model reply in the session
		// can. So the refusal names no ingest to retry.
		err = fmt.Errorf("%w; after run-level capability negotiation and before redaction, content construction, or upload; the ordinary local run audit still records this failed session", err)
	} else if err != nil {
		err = fmt.Errorf("%w; after run-level capability negotiation and before redaction, content construction, or upload; the ordinary local run audit still records this failed session; retry normal ingest in this command context: %s", err, p.ingestCommand("--session "+shellQuote(sess.SessionID)))
	}
	if err != nil {
		return SessionPushResult{
			SessionID: sess.SessionID,
			HostSlug:  sess.HostSlug,
			Status:    PushStatusError,
			Error:     err,
		}
	}
	meta := input.Metadata

	// 1b. Safety-net redaction: re-redact metadata before upload.
	// This catches sessions ingested before redaction was added or with minimal level.
	// p.redactor is guaranteed non-nil: NewPipeline refuses to construct a
	// Pipeline without one.
	//
	// Coarse redaction stages share the recorder with combined redaction metrics.
	stage.next(perf.StagePushSessionRedact)
	redactStart := time.Now()
	redacted := p.redactor.RedactMetadata(&meta)
	rec.RecordPhase(perf.PhaseRedact, time.Since(redactStart))
	meta = *redacted
	if ended() {
		return endedResult()
	}

	stage.next(perf.StagePushSessionLoad)

	metrics := input.Quality
	entries := input.Entries
	// 3b. Redact them ONCE, here, before anything can attach them to a request.
	//
	// The entries are the transcript's text: contentPreview, toolInput and
	// toolOutput are what was recorded. They reach the wire TWICE - through the
	// transcript part below, and through PublishRequest.Entries in the metadata
	// part - and only the transcript part was ever redacted, so a publish carried
	// the recorded text verbatim in the part beside it. Redacting at the point
	// they are READ rather than at each point they are USED is what makes that
	// unrepeatable: a consumer added later cannot get the unredacted ones,
	// because after this line they do not exist.
	//
	// Like the coherent bundle read, redaction fails closed. A
	// redaction that cannot be completed must stop the session, not publish what
	// it failed to redact.
	//
	// WHY THIS STAYS, even though both published parts now redact themselves as
	// assembled documents and so cover the entries twice over.
	//
	// It defends what document-level redaction cannot: a consumer of `entries`
	// that is not one of those parts, or a part somebody forgets to redact. Both
	// observed leaks were exactly that - transcript text reaching the wire
	// through a route whose author was not thinking about redaction. Document
	// redaction fixes a route once it exists; this makes the unredacted values
	// unavailable to write the route with in the first place.
	//
	// The guarantee is scoped to THIS FUNCTION after this rebind: `entries` is
	// re-bound here, so nothing below can reach the unredacted slice. It is not a
	// module-wide property and an earlier version of this comment implied it was.
	//
	// No measurement is quoted here on purpose. This comment used to say deleting
	// the call was green across the whole module. That was true when measured and
	// FALSE by the end of the same round, because the fail-closed guard added
	// afterwards reads this call - and the sentence went stale in the exact way
	// the sentences this work spent two rounds correcting did. The decision is
	// durable; a measurement of the suite at one moment is not, so the suite is
	// where it now lives: suppressing this call fails
	// TestPipeline_RedactionFailureStopsTheSessionInsteadOfPublishing, which
	// re-runs on every change instead of aging in a comment.
	stage.next(perf.StagePushSessionRedact)
	entries, entriesErr := RedactEntries(p.redactor, entries)
	if entriesErr != nil {
		return SessionPushResult{
			SessionID: sess.SessionID,
			HostSlug:  sess.HostSlug,
			Status:    PushStatusError,
			Error:     entriesErr,
		}
	}
	if ended() {
		return endedResult()
	}

	stage.next(perf.StagePushPayloadBuild)

	// The committed input already pairs current metadata with its hydrated
	// detail. Apply publication consent without re-reading the active generation.
	content, err := BuildPublishTranscriptContent(detail, &meta, entries, emit, p.cfg.Push.Fields, input.SessionOrigin, input.UnreadParts)
	if err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("build structured content: %w: %w", ErrInvalidPublishBody, err)}
	}
	if ended() {
		return endedResult()
	}

	// 4c. An update sends no license unless the caller asked for one. Village
	// then keeps the license the transcript has; a configured default is a
	// choice for new publications, not an instruction to relicense published
	// ones. Before the upload, a local receipt is the only evidence that the
	// session was published. The exact receipt (this village account, the
	// session's current project identity) is what the skip rule compares. The
	// question "published before?" follows the village's own key instead, the
	// account and the session under any project identity, because a harvest
	// can re-attribute a session to a new project while the village keeps the
	// same transcript. A receipt from another village or account does not
	// count: there this upload is a first publication.
	projectHash, hashErr := schema.NewProjectHash(string(input.ReceiptProjectHash))
	if hashErr != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("publish authoritative session: local project identity is invalid: %w", hashErr)}
	}
	previous, err := p.store.Publication(ctx, p.creds.VillageURL, p.creds.UserID, projectHash, sess.SessionID)
	if err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("compare authoritative publication receipt before upload: %w", err)}
	}
	publishedBefore := previous != nil
	if !publishedBefore {
		if publishedBefore, err = p.store.PublishedToVillage(ctx, p.creds.VillageURL, p.creds.UserID, sess.SessionID); err != nil {
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("compare authoritative publication receipt before upload: %w", err)}
		}
	}
	if online.republish {
		// The transcript the receipt names was deleted, so this is a first
		// publication again. It opens private and without a license: only what
		// the person asked of this run widens it, never a default or a rule
		// they set up for other sessions, and never what the old one had.
		previous, publishedBefore = nil, false
		if !p.changesVisibility() {
			visibility = schema.VisibilityPrivate
		}
		if !p.changesLicense() {
			license = ""
		}
	}
	if publishedBefore && !p.changesLicense() {
		license = ""
	}

	// 5. Map metadata to publishRequest JSON.
	publishJSON, err := MapMetadata(MapOptions{
		Meta:          &meta,
		Metrics:       metrics,
		Entries:       entries,
		Associations:  input.Associations,
		License:       license,
		Fields:        p.cfg.Push.Fields.Resolve(),
		TitlePipeline: p.titles,
		// The metadata part is redacted as an assembled DOCUMENT, the way the
		// transcript part always has been. Per-source redaction historically
		// missed user-derived quality fields attached from the store. MapMetadata
		// first canonicalizes the title, then applies whole-document rules to it
		// and every other assembled field.
		Redactor: p.redactor,
	})
	if err != nil {
		return SessionPushResult{
			SessionID: sess.SessionID,
			HostSlug:  sess.HostSlug,
			Status:    PushStatusError,
			Error:     fmt.Errorf("map metadata: %w", err),
		}
	}
	if ended() {
		return endedResult()
	}

	// 4b. Client-side schema pre-flight. Validate the mapped
	// PublishRequest body against the SAME generated publish-request schema the
	// village vendors + enforces, so a body missing the required model object /
	// model.harness / model.model is rejected HERE — before any upload — with an
	// actionable error, rather than incurring a doomed round-trip that the village
	// answers with a 422. The village remains the authority; this is pre-flight.
	// (Single current contract version; the multi-version compatibility matrix is
	// contract.) This is part of the shared pre-flight both real-push and --dry-run
	// run, so a dry-run surfaces the same rejection.

	// Build human-readable title for this session (needed by both the dry-run
	// forecast and the real result).
	title := fmt.Sprintf("%s — %s (%s)",
		meta.Project.Name,
		string(meta.ModelHarness),
		time.UnixMilli(meta.Timestamp.Start).UTC().Format("2006-01-02"),
	)
	// Derive the receiver capabilities this durable payload requires BEFORE
	// anything can be uploaded. The scan is local (no network) and validates the
	// exact content that will be uploaded; it neither consults nor caches any
	// receiver's support, so it can never refuse for a receiver it did not query.
	scan, err := ScanPublication(content)
	if err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("session %s: %w: %w", sess.SessionID, ErrInvalidPublishBody, err)}
	}
	if ended() {
		return endedResult()
	}
	transcriptBytes, err := marshalBuiltTranscriptContent(content, p.redactor)
	if err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("build structured content: %w", err)}
	}
	if ended() {
		return endedResult()
	}
	request, err := buildAuthoritativeRequest(publishJSON, transcriptBytes)
	if err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf("session %s: %w: %w", sess.SessionID, ErrInvalidPublishBody, err)}
	}

	// 5. DRY-RUN DIVERGENCE. Everything above — read metadata, the metadata/model
	// guards, redaction, mapping, the client-side schema validation, and the
	// local capability scan — is the SAME code path the real push runs; --dry-run
	// forecasts the outcome WITHOUT performing the side effects (no content
	// upload, receipt persistence, or audit log) and WITHOUT negotiating with any
	// receiver. It reports the derived requirements, not a receiver's answer.
	// The forecast status mirrors the real classify: a previously-pushed session
	// would be an update, otherwise a new upload.
	//
	// The comparison with the receipt is local, so the forecast makes it too: a
	// session the village already holds unchanged is forecast as skipped, the
	// status the real run gives it, rather than as an update it would not send.
	//
	// A session the real run would ask UpdateHold about is asked here too,
	// through the same updateHeldReason, so the forecast holds what the real
	// run holds. The question is a read; nothing is written.
	if p.runCfg.DryRun {
		status := PushStatusNew
		if sess.PushedAt != nil && !online.republish {
			status = PushStatusUpdated
		}
		held := false
		if !p.runCfg.Force && sess.PushedAt != nil && previous != nil {
			if operation, opErr := schema.CanonicalizePublishRequest(request); opErr == nil {
				if fingerprint, fpErr := schema.FingerprintPublishOperation(operation); fpErr == nil {
					held = alreadyHeld(previous.Receipt, operation, fingerprint)
				}
			}
		}
		if held && !p.changesVisibility() {
			status = PushStatusSkipped
		}
		if online.unknown != nil && status != PushStatusSkipped {
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: &unansweredError{cause: online.unknown}}
		}
		if reason := p.updateHeldReason(ctx, sess.SessionID, held, publishedBefore); reason != "" {
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusHeld, HeldReason: reason}
		}
		added := 0
		if status == PushStatusUpdated {
			added = p.addedMessages(ctx, sess.SessionID)
		}
		return SessionPushResult{
			SessionID:            sess.SessionID,
			HostSlug:             sess.HostSlug,
			Title:                title,
			Status:               status,
			RequiredCapabilities: scan.Required,
			UnreadParts:          input.UnreadParts,
			Republished:          online.republish,
			AddedMessages:        added,
		}
	}
	// The freshly fetched receiver must advertise every token this payload
	// requires. There is no stripping fallback: a payload carrying graph
	// evidence is either uploaded whole to a capable receiver or refused whole.
	missingCapabilities := support.Shortfall(scan.Required)
	if len(missingCapabilities) > 0 {
		return SessionPushResult{
			SessionID:            sess.SessionID,
			HostSlug:             sess.HostSlug,
			Status:               PushStatusError,
			RequiredCapabilities: scan.Required,
			Error: fmt.Errorf(
				"enriched transcript push refused\n  what: session %s carries capability-bearing source evidence that the receiver may discard\n  why: %s\n  where: push.Pipeline.pushSession\n  when: after local canonical content construction and validation, and before serialization or upload\n  meaning: no transcript bytes or metadata were sent, because silently removing the evidence would lose recorded attribution; missing tokens: %q\n  fix: %s",
				sess.SessionID, support.UnsupportedReason(), missingCapabilities, capabilityRefusalRecovery(support),
			),
		}
	}

	// 6. Build the versioned, structured content body: a
	// TranscriptContent envelope wrapping the SessionDetailPayload produced by
	// the same builder the local dashboard uses.
	//
	// Content comes from the indexed entries rather than from a raw provider
	// file, so no provider JSONL is re-read here. Those entries AS STORED are not
	// redacted - no supported level redacts before indexing, whatever this comment
	// used to claim - so they are indexed from the bytes as recorded. The entries
	// reaching this line are the ones step 3b already redacted.
	//
	// Content IS redacted on the way out now, at the effective level, through the
	// shared fail-closed redactJSONDocumentWithInputCap helper. It invokes the same RedactJSON
	// rules as `peasant redact` while preserving decode and encode errors instead
	// of passing the original document through. Redacting the serialized document
	// here a second time is a no-op on the entry text and covers the rest of the
	// envelope.
	//
	// It used to be published as recorded, and the reason recorded here was TRUE:
	// content redaction did replace a whole fenced code block with a single
	// placeholder. I deleted that claim on a measurement that counted rules and
	// missed both that ten more are appended elsewhere and that the masking was
	// not a rule at all - it was step 1 of RedactText. The behaviour was real at
	// Standard, the only offered level.
	//
	// What was wrong was the conclusion, not the observation. The masking was an
	// inverted gate - the unoffered Maximum preserved structure while the offered
	// levels destroyed it - and fixing that in the redaction module is what makes redacting
	// content on this path safe. Matched tokens are replaced; blocks survive.
	//
	// Metadata redaction at step 1b and the village's server-side secret scan
	// remain, and are no longer the only things protecting a publish.
	// Raw project, path, branch, and remote fields are consent-gated before this
	// document is assembled; redaction is defense in depth, not a consent gate.

	// 7. Upload via Publisher interface. The uploaded body is the structured
	// TranscriptContent envelope (JSON), named "--content.json" to distinguish
	// it from the legacy raw "--transcript.{jsonl,json}" body.
	//
	// When --timing is on, attach a per-upload UploadTrace to the context so the
	// Publisher's httptrace hooks split this request into setup/server time; the
	// populated sample is recorded after the call. When off, uploadCtx == ctx and
	// trace == nil (no instrumentation cost).
	uploadCtx := ctx
	var trace *perf.UploadTrace
	if rec.Enabled() {
		uploadCtx, trace = perf.ContextWithUploadTrace(ctx)
	}
	transcriptFilename := sess.SessionID + "--content.json"
	client := p.transport
	ledger := p.store
	operation, err := schema.CanonicalizePublishRequest(request)
	if err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: fmt.Errorf("canonicalize authoritative publication operation: %w", err)}
	}
	expectedFingerprint, err := schema.FingerprintPublishOperation(operation)
	if err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: fmt.Errorf("fingerprint authoritative publication operation: %w", err)}
	}
	// The village already holds this operation's result. An explicit
	// visibility change then needs no upload: the owner update below applies
	// it, and is sent whatever the local receipt says, because the owner may
	// have changed the transcript on the village since. An explicit license is
	// part of the operation, so a held operation already carries it.
	held := !p.runCfg.Force && sess.PushedAt != nil && previous != nil && alreadyHeld(previous.Receipt, operation, expectedFingerprint)
	if held && !p.changesVisibility() {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusSkipped}
	}
	if online.unknown != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: &unansweredError{cause: online.unknown}}
	}
	// An update is asked about here, where the run knows it is one and has
	// sent nothing yet, so a run asks once per session it updates and never
	// for a session it skips as unchanged.
	if reason := p.updateHeldReason(ctx, sess.SessionID, held, publishedBefore); reason != "" {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusHeld, HeldReason: reason}
	}
	// The first question covered the whole run and may be long past. This one is
	// small and comes right before the upload, so what the person deleted since
	// stays deleted. Village offers no way to refuse an update to a transcript
	// that is gone, so a deletion during this one upload is found only by its
	// answer, below.
	if !held && !online.republish {
		switch now := check.recheck(ctx, sess.SessionID); {
		case now.leftOut != "":
			return leftOutResult(sess, now)
		case now.unknown != nil:
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: &unansweredError{cause: now.unknown}}
		}
	}
	var (
		receipt    schema.AuthoritativePublishResponse
		statusCode int
		added      int
	)
	if publishedBefore && !held {
		// The receipt of this update replaces what the count is made from.
		added = p.addedMessages(ctx, sess.SessionID)
	}
	operationID := actionOperationID()
	if err := p.observations.current(ctx, func() error { return nil }); err != nil {
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: err}
	}
	if held {
		receipt, statusCode = previous.Receipt, http.StatusOK
		receipt.Created = false
	} else {
		stage.next(perf.StagePushPublish)
		receipt, statusCode, err = client.PublishAuthoritative(uploadCtx, request, bytes.NewReader(transcriptBytes), transcriptFilename)
		mayBeOnline = err == nil || village.PublishUnsettled(err)
		if trace != nil {
			rec.RecordUpload(trace.Sample(sess.SessionID))
		}
		if err != nil && stoppedBeforePublished(p.jobs.Session(sess.SessionID)) {
			// Nothing was asked of Village, so there is no failed attempt to
			// record.
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: errStoppedBeforePublished}
		}
		if err != nil {
			diagnosticCtx, cancelDiagnostic := persistenceContext(ctx)
			defer cancelDiagnostic()
			_ = ledger.RecordPublicationAttempt(diagnosticCtx, store.PublicationAttemptDiagnostic{VillageOrigin: p.creds.VillageURL, OwnerUserID: p.creds.UserID, SessionID: sess.SessionID, ProjectHash: projectHash, Stage: store.PublicationAttemptStagePublish, Message: err.Error()})
			err = p.observations.failed(diagnosticCtx, schema.CollectiveOperationPublish, nil, nil, operationID, err)
			// Distinguish a transport failure (statusCode 0 / connection error) from
			// a village rejection (non-2xx status) so the error-summary table groups
			// them correctly. Both sentinels preserve the underlying message via %w,
			// so the connection-abort heuristic (isConnectionError) still matches.
			sentinel := ErrVillageRejected
			if statusCode == 0 || isConnectionError(err) {
				sentinel = ErrNetwork
			}
			return SessionPushResult{
				SessionID: sess.SessionID,
				HostSlug:  sess.HostSlug,
				Title:     title,
				Status:    PushStatusError,
				Error:     fmt.Errorf("upload: %w: %w", sentinel, err),
			}
		}
		stage.next(perf.StagePushReceiptPersist)
		if receipt.ContentHash != request.ContentHash || receipt.RequestOperationFingerprint != expectedFingerprint {
			err = fmt.Errorf("authoritative receipt mismatch: peasant online returned content hash %s and operation fingerprint %s, expected %s and %s from the exact request; local applied state was not changed", receipt.ContentHash, receipt.RequestOperationFingerprint, request.ContentHash, expectedFingerprint)
			diagnosticCtx, cancelDiagnostic := persistenceContext(ctx)
			defer cancelDiagnostic()
			_ = ledger.RecordPublicationAttempt(diagnosticCtx, store.PublicationAttemptDiagnostic{VillageOrigin: p.creds.VillageURL, OwnerUserID: p.creds.UserID, SessionID: sess.SessionID, ProjectHash: projectHash, Stage: store.PublicationAttemptStageValidate, Message: err.Error()})
			err = p.observations.failed(diagnosticCtx, schema.CollectiveOperationPublish, nil, nil, operationID, err)
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: err}
		}
		persistCtx, cancel := persistenceContext(ctx)
		err = p.observations.published(persistCtx, receipt, operationID)
		cancel()
		if err != nil {
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: err}
		}
	}
	// A first publish opens at the requested visibility. An update keeps the
	// audience the transcript has on the village, which its owner may have
	// shared with collectives there, unless the caller asked for a visibility
	// change. The village's own answer says which of the two this upload was;
	// an upload it answered as an update can still be finishing a first
	// publish an earlier attempt started (unfinishedFirstPublish).
	firstPublish := receipt.Created
	republished := online.republish
	if receipt.Created && publishedBefore {
		// An update made a new transcript: the old one was deleted during the
		// upload. Nobody but the person gets to read it, and no rule shares it.
		republished = true
		if !p.changesVisibility() {
			visibility = schema.VisibilityPrivate
		}
	}
	if !firstPublish && !publishedBefore && !p.changesVisibility() && schema.Visibility(receipt.Visibility) == schema.VisibilityPrivate {
		firstPublish, err = p.unfinishedFirstPublish(ctx, sess.SessionID)
		if err != nil {
			return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: fmt.Errorf("publication content succeeded but its earlier attempts could not be read, so its visibility was not converged and no local terminal receipt was advanced; retry this session: %w", err)}
		}
	}
	if (firstPublish || p.changesVisibility()) && (visibility == schema.VisibilityPrivate || visibility == schema.VisibilityPublic) {
		desired := schema.TranscriptUpdateVisibility(visibility)
		if held || schema.Visibility(receipt.Visibility) != visibility {
			if err := p.observations.current(ctx, func() error { return nil }); err != nil {
				return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: fmt.Errorf("content remains on peasant online but the selected account changed before visibility convergence; no further visibility change was sent; inspect peasant online and retry explicitly with the original account: %w", err)}
			}
			stage.next(perf.StagePushVisibilityUpdate)
			updated, updateStatus, updateErr := client.UpdateOwner(uploadCtx, receipt.TranscriptID, schema.OwnerTranscriptUpdateRequest{Visibility: &desired})
			if updateErr != nil {
				primary := fmt.Errorf("publication content succeeded but visibility convergence failed; the remote resource remains at its authoritative access state and no local terminal receipt was advanced; retry this session to apply the requested visibility: %w", updateErr)
				if held {
					primary = newReadersError(receipt.TranscriptURL, updateStatus, updateErr)
				}
				diagnosticCtx, cancelDiagnostic := persistenceContext(ctx)
				defer cancelDiagnostic()
				_ = ledger.RecordPublicationAttempt(diagnosticCtx, store.PublicationAttemptDiagnostic{VillageOrigin: p.creds.VillageURL, OwnerUserID: p.creds.UserID, SessionID: sess.SessionID, ProjectHash: projectHash, Stage: store.PublicationAttemptStageVisibility, Message: primary.Error()})
				primary = p.observations.failed(diagnosticCtx, schema.CollectiveOperationPublish, &receipt.TranscriptID, nil, operationID, primary)
				return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: primary}
			}
			if schema.Visibility(updated.Visibility) != visibility || updated.TranscriptID != receipt.TranscriptID || updated.TranscriptURL != receipt.TranscriptURL {
				primary := fmt.Errorf("owner update returned inconsistent authoritative identity or access state; local applied state was not changed; retry this session after verifying peasant online health")
				if held {
					primary = newReadersError(receipt.TranscriptURL, updateStatus, nil)
				}
				diagnosticCtx, cancelDiagnostic := persistenceContext(ctx)
				defer cancelDiagnostic()
				_ = ledger.RecordPublicationAttempt(diagnosticCtx, store.PublicationAttemptDiagnostic{VillageOrigin: p.creds.VillageURL, OwnerUserID: p.creds.UserID, SessionID: sess.SessionID, ProjectHash: projectHash, Stage: store.PublicationAttemptStageVisibility, Message: primary.Error()})
				primary = p.observations.failed(diagnosticCtx, schema.CollectiveOperationPublish, &receipt.TranscriptID, nil, operationID, primary)
				return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: primary}
			}
			receipt.Visibility = visibility
			receipt.Applied.NormalizedValues.Visibility = visibility
			receipt.UpdatedAt = updated.UpdatedAt
			stage.next(perf.StagePushReceiptPersist)
		}
	}

	// 8. Persist the authoritative terminal receipt and advance the local
	// publication cursor with its applied license (empty means NULL).
	//
	// The upload above has already been accepted, so this write runs on a
	// context of its own: losing it to the upload budget is what made a
	// successfully-uploaded transcript re-upload on every commit.
	persistCtx, cancelPersist := persistenceContext(ctx)
	defer cancelPersist()
	if err := p.observations.current(persistCtx, func() error {
		return ledger.SavePublication(persistCtx, store.PublicationRecord{VillageOrigin: p.creds.VillageURL, OwnerUserID: p.creds.UserID, SessionID: sess.SessionID, ProjectHash: projectHash, Receipt: receipt})
	}); err != nil {
		primary := fmt.Errorf("Peasant online accepted the publication but the terminal receipt could not be persisted; local applied state remains non-current and this session's publication cursor was not advanced; retry this session to converge without replaying other successes: %w", err)
		diagnosticCtx, cancelDiagnostic := persistenceContext(ctx)
		defer cancelDiagnostic()
		_ = ledger.RecordPublicationAttempt(diagnosticCtx, store.PublicationAttemptDiagnostic{VillageOrigin: p.creds.VillageURL, OwnerUserID: p.creds.UserID, SessionID: sess.SessionID, ProjectHash: projectHash, Stage: store.PublicationAttemptStagePersistence, Message: primary.Error()})
		return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Title: title, Status: PushStatusError, Error: primary}
	}
	// 9. Classify result: 200 = updated existing, 201 = new upload.
	status := PushStatusNew
	if statusCode == 200 {
		status = PushStatusUpdated
	}
	if receipt.Created || previous != nil && receipt.TranscriptID != previous.Receipt.TranscriptID {
		// The old transcript was deleted, so this is a whole new one.
		added = 0
	}

	return SessionPushResult{
		SessionID:            sess.SessionID,
		HostSlug:             sess.HostSlug,
		Title:                title,
		Status:               status,
		RequiredCapabilities: scan.Required,
		UnreadParts:          input.UnreadParts,
		Republished:          republished,
		AddedMessages:        added,
	}
}

// addedMessages counts the messages an update of the session adds.
func (p *Pipeline) addedMessages(ctx context.Context, sessionID string) int {
	reader, ok := p.store.(AddedMessagesReader)
	if !ok {
		return 0
	}
	return new(AddedMessages).Count(ctx, reader, p.creds, p.cfg.Output.BasePath, []string{sessionID})[sessionID]
}

// updateHeldReason is the one place a run decides whether to hold an update:
// a session it would send again (not already held unchanged) that was
// published before is asked about through the run's UpdateHold. The real run
// and the dry-run forecast both call it, so they hold the same sessions. It
// returns "" when the update goes ahead.
func (p *Pipeline) updateHeldReason(ctx context.Context, sessionID string, held, publishedBefore bool) string {
	if held || !publishedBefore || p.runCfg.UpdateHold == nil {
		return ""
	}
	return p.runCfg.UpdateHold(ctx, sessionID)
}

// alreadyHeld reports whether the village already holds what this operation
// would leave it holding, so uploading it again would change nothing.
// Visibility takes no part: an update leaves the audience alone, and a
// receipt whose visibility differs from the configured default is no reason
// to upload. An explicit visibility change on a held operation is sent as an
// owner update alone.
//
// An operation that sends no license keeps the one the village holds. That
// leaves the village exactly where the recorded operation left it when that
// operation set the license the receipt reports, so the same operation with
// that license counts as a match too. Without it every transcript first
// published with a license would upload once more for nothing.
func alreadyHeld(receipt schema.AuthoritativePublishResponse, operation schema.CanonicalPublishOperation, fingerprint schema.PublishRequestFingerprint) bool {
	if receipt.Validate() != nil || receipt.ContentHash != operation.ContentHash {
		return false
	}
	if receipt.RequestOperationFingerprint == fingerprint {
		return true
	}
	if operation.License.Kind != schema.PublishOperationPreserve || receipt.Applied.License == nil {
		return false
	}
	licensed := operation
	licensed.License = schema.PublishLicenseOperation{Kind: schema.PublishOperationReplace, License: receipt.Applied.License}
	recorded, err := schema.FingerprintPublishOperation(licensed)
	return err == nil && recorded == receipt.RequestOperationFingerprint
}

// unfinishedFirstPublish reports whether an upload the village answered as an
// update finishes a first publish an earlier attempt started. The village
// created the transcript on that attempt, so it no longer says created. What
// says so here is that this village account holds no receipt for the session,
// while its latest attempt to publish it failed before the receipt: the upload
// failed or its answer was lost, the answer did not match the request, or the
// owner visibility update failed. A latest attempt that failed at the receipt
// save does not count: by then the village had applied every change the
// attempt owed, so the visibility it holds now is the owner's. The caller asks
// only while the village still holds the transcript at the private visibility
// new content lands at, so an owner who shared or widened it since keeps that
// choice. Like the receipt read, the attempt is found by the village's key,
// under any project identity.
//
// The read runs on a context of its own, like the receipt write: the upload
// already happened, and losing this read to the upload budget would send the
// same content again on the next run.
func (p *Pipeline) unfinishedFirstPublish(ctx context.Context, sessionID string) (bool, error) {
	readCtx, cancel := persistenceContext(ctx)
	defer cancel()
	attempt, err := p.store.LatestSessionPublicationAttempt(readCtx, p.creds.VillageURL, p.creds.UserID, sessionID)
	if err != nil {
		return false, err
	}
	return attempt != nil && attempt.Stage != store.PublicationAttemptStagePersistence, nil
}

// preflightOutcome separates the candidates a run may still publish from the
// ones it has already refused. Both halves are reported: a refused candidate is
// a result the user has to see, not a silent omission.
type preflightOutcome struct {
	valid   []ingest.PushSessionRow
	refused []SessionPushResult
}

// preflight verifies a coherent database capture for every selected candidate
// before the first remote negotiation, and collects the refusals instead of
// ending the run on the first one.
//
// One unpublishable session used to abort the whole batch: a per-commit hook
// with a single un-ingested session stopped publishing every healthy session
// behind it, for as long as that session stayed un-ingested. Cancellation and
// run-wide store failures still stop the run, because they are facts about the
// database rather than verdicts about one session: isRunWide is the one
// classifier that decides which a failure is.
func (p *Pipeline) preflight(ctx context.Context, sessions []ingest.PushSessionRow, rec perf.Recorder) (preflightOutcome, error) {
	var out preflightOutcome
	for _, sess := range sessions {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		var attrs perf.Attributes
		if rec.Enabled() {
			attrs = perf.Attributes{perf.AttrSafeSubjectID: safeSubjectID(sess.SessionID)}
		}
		load := rec.StartChildSpan(perf.StagePushSessionLoad, perf.ParentSpanFromContext(ctx), attrs)
		input, _, readErr := p.readPublicationInput(ctx, sess)
		if readErr == nil {
			readErr = ValidatePublicationInput(input)
		}
		rec.Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
		if readErr == nil {
			load.End(perf.OutcomeOK, nil)
			out.valid = append(out.valid, sess)
			continue
		}
		load.End(perf.OutcomeFailed, nil)
		rec.Error(perf.StagePushSessionLoad, fmt.Errorf("transcript entry preflight read failed; repair the local store before retrying"), attrs)
		if isRunWide(readErr) {
			return out, readErr
		}
		out.refused = append(out.refused, entryReadFailure(sess, readErr, entryReadPreflight))
	}
	return out, nil
}

type entryReadStage uint8

const (
	entryReadPreflight entryReadStage = iota
	entryReadPostNegotiation
)

func entryReadFailure(sess ingest.PushSessionRow, err error, stage entryReadStage) SessionPushResult {
	when := "before remote capability negotiation, redaction, content construction, or upload"
	meaning := "no transcript bytes or metadata were uploaded, and no publication receipt, attempt, or run audit was persisted"
	if stage == entryReadPostNegotiation {
		when = "after run-level capability negotiation and before redaction, content construction, or upload"
		meaning = "no transcript bytes or metadata were uploaded, and no publication receipt or attempt was persisted; the ordinary local run audit still records this failed session"
	}
	return SessionPushResult{SessionID: sess.SessionID, HostSlug: sess.HostSlug, Status: PushStatusError, Error: fmt.Errorf(
		"transcript entry read failed\n  what: session %s entries could not be read\n  why: the local store returned: %w\n  where: push.Pipeline transcript read\n  when: %s\n  meaning: %s\n  fix: verify the local database is readable, re-index the session if needed, and retry the push", sess.SessionID, err, when, meaning)}
}

func promoteAuthoritativePublishFields(document map[string]json.RawMessage) error {
	for _, change := range []struct{ object, oldName, newName string }{
		{object: "identity", oldName: "parentUuid", newName: "parentSessionId"},
		{object: "model", oldName: "version", newName: "harnessVersion"},
	} {
		raw, ok := document[change.object]
		if !ok {
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			return fmt.Errorf("decode %s object: %w", change.object, err)
		}
		if value, present := object[change.oldName]; present {
			object[change.newName] = value
			delete(object, change.oldName)
		}
		encoded, err := json.Marshal(object)
		if err != nil {
			return fmt.Errorf("encode %s object: %w", change.object, err)
		}
		document[change.object] = encoded
	}

	// The authoritative contract requires a nonempty project display name, while
	// raw project names remain opt-in through PushFieldVisibility. When the raw
	// basename was withheld, derive a stable label only from the already-published
	// per-installation salted hash. This preserves project grouping without
	// bypassing the user's identity-field choice.
	rawProject, ok := document["project"]
	if !ok {
		return nil
	}
	var project map[string]json.RawMessage
	if err := json.Unmarshal(rawProject, &project); err != nil {
		return fmt.Errorf("decode project object: %w", err)
	}
	var name string
	if rawName, present := project["name"]; present {
		if err := json.Unmarshal(rawName, &name); err != nil {
			return fmt.Errorf("decode project name: %w", err)
		}
	}
	if strings.TrimSpace(name) != "" {
		return nil
	}
	var hash string
	if rawHash, present := project["hash"]; present {
		if err := json.Unmarshal(rawHash, &hash); err != nil {
			return fmt.Errorf("decode project hash: %w", err)
		}
	}
	if hash == "" {
		return nil
	}
	encodedName, err := json.Marshal(privacySafeProjectLabel(hash))
	if err != nil {
		return fmt.Errorf("encode privacy-safe project name: %w", err)
	}
	project["name"] = encodedName
	encoded, err := json.Marshal(project)
	if err != nil {
		return fmt.Errorf("encode project object: %w", err)
	}
	document["project"] = encoded
	return nil
}

// filterByProvider returns only the sessions whose ModelHarness equals provider.
func filterByProvider(sessions []ingest.PushSessionRow, provider string) []ingest.PushSessionRow {
	var out []ingest.PushSessionRow
	for _, s := range sessions {
		if s.ModelHarness == provider {
			out = append(out, s)
		}
	}
	return out
}

// isConnectionError reports whether err indicates a network-level connection failure.
// Used to trigger the connection-abort heuristic after connectionAbortThreshold failures.
func isConnectionError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "no such host") ||
		strings.Contains(msg, "network is unreachable") ||
		strings.Contains(msg, "i/o timeout")
}
