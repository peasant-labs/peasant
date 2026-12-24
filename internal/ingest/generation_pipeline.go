package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/peasant-labs/peasant/internal/attachments"
	"github.com/peasant-labs/peasant/internal/indexformat"
)

// generationIdentity assigns the installed identity of one managed
// generation candidate. Production mints a fresh opaque single-component
// identity per attempt so a failing capture never reuses a committed name; a
// deterministic caller injects a stable source through WithGenerationID.
func (p *Pipeline) generationIdentity(session DiscoveredSession) string {
	if p.generationIDs != nil {
		return p.generationIDs(session)
	}
	ref, err := randomOpaqueRef("g")
	if err != nil {
		// randomOpaqueRef only fails when the operating-system entropy source
		// fails; an empty identity is then refused by every consumer rather
		// than activating a generation under a reused name.
		return ""
	}
	return ref
}

// buildGenerationCandidate builds one session's managed generation through the
// harness indexer's own GenerationBuilder. Dispatch is a capability assertion,
// never a concrete-type switch: an indexer that does not implement the builder
// returns false and the caller keeps the stored parse path, so a
// deliberately non-authoritative wrapper never gains a builder surface it did
// not declare. Activation happens after the parse, in the write path, so no
// format target is enabled here.
func (p *Pipeline) buildGenerationCandidate(ctx context.Context, input *CapturedIndexInput, indexer TranscriptIndexer) (GenerationCandidate, bool, error) {
	builder, ok := indexer.(GenerationBuilder)
	if !ok {
		return GenerationCandidate{}, false, nil
	}
	buildInput := p.generationBuildInput(input)
	if input != nil {
		buildInput.GenerationID = p.generationIdentity(input.session)
	}
	candidate, err := builder.BuildGeneration(ctx, buildInput)
	return candidate, true, err
}

// generationBuildInput wires the per-attempt dependencies one builder consumes.
// It is built per attempt, so no access object is shared between attempts and
// no builder reaches back into pipeline state. The recorded metadata is the
// committed artifact's own agreement; the captured transcript is normalized to
// a non-nil empty slice for a file-sourced attempt, so a captured empty
// transcript stays distinguishable from an attempt that captured nothing.
// GenerationID is left empty here because BuildGenerationMetadata ignores it;
// buildGenerationCandidate mints it for BuildGeneration.
func (p *Pipeline) generationBuildInput(input *CapturedIndexInput) GenerationBuildInput {
	buildInput := GenerationBuildInput{Allocator: RandomRefAllocator{}}
	if input == nil {
		return buildInput
	}
	session := input.session
	buildInput.Session = session
	buildInput.RecordedMetadata = input.metadata
	buildInput.CapturedTranscript = input.transcript
	if buildInput.CapturedTranscript == nil && input.kind == TranscriptSourceFile {
		buildInput.CapturedTranscript = []byte{}
	}
	buildInput.Prior = generationPriorAccess{p: p, session: session}
	if input.openCodeSnapshot == nil {
		input.openCodeSnapshot = &memoizedOpenCodeSnapshotAccess{
			base: openCodeSnapshotAccess{p: p, session: session},
		}
	}
	buildInput.OpenCode = input.openCodeSnapshot
	return buildInput
}

// priorReader returns the store-backed prior inventory, or nil when the
// configured store cannot answer it. A store without it produces no
// managed-generation candidate work rather than guessing an empty prior.
func (p *Pipeline) priorReader() GenerationPriorReader {
	if p.metricsStore == nil {
		return nil
	}
	reader, _ := p.metricsStore.(GenerationPriorReader)
	return reader
}

// storedCaptureAuthorityReader returns the store-backed stored-capture
// authority reader, or nil when the configured store cannot answer it. A store
// without it bridges nothing and keeps the existing empty-prior behavior.
func (p *Pipeline) storedCaptureAuthorityReader() NativePriorCaptureAuthorityReader {
	if p.metricsStore == nil {
		return nil
	}
	reader, _ := p.metricsStore.(NativePriorCaptureAuthorityReader)
	return reader
}

// generationPriorAccess is the per-attempt GenerationPriorSource. It applies
// the mode and capability gates so a builder consumes evidence without knowing
// the store: a nil reader yields no evidence, and an operator-initiated rebuild
// (force/reindex) suppresses the stored-capture authority bridge exactly as the
// content writer's guard is suppressed, because that rebuild deliberately
// replaces full read authority with a preview.
type generationPriorAccess struct {
	p       *Pipeline
	session DiscoveredSession
}

func (a generationPriorAccess) ReadGenerationPrior(ctx context.Context) (*GenerationPrior, error) {
	reader := a.p.priorReader()
	if reader == nil {
		return nil, nil
	}
	prior, err := reader.ReadGenerationPrior(ctx, a.session.SessionID)
	if err != nil {
		return nil, fmt.Errorf("load prior evidence for session %s: %w; no candidate was produced and the last good generation stays active", a.session.SessionID, err)
	}
	return prior, nil
}

func (a generationPriorAccess) ReadStoredCaptureAuthority(ctx context.Context) (*StoredCaptureAuthority, error) {
	if a.p.config.Force || a.p.config.Reindex {
		return nil, nil
	}
	reader := a.p.storedCaptureAuthorityReader()
	if reader == nil {
		return nil, nil
	}
	authority, err := reader.ReadStoredCaptureAuthority(ctx, a.session.SessionID)
	if err != nil {
		return nil, fmt.Errorf("load stored capture authority for session %s: %w; no candidate was produced and the last good generation stays active", a.session.SessionID, err)
	}
	return authority, nil
}

// openCodeProvenanceSnapshotter is the narrow capability openCodeSnapshotAccess
// needs from the registered OpenCode adapter. Using an interface instead of a
// concrete *OpenCodeAdapter assertion lets adapter wrappers
// (ChangeScopeWithholder, counting test doubles) preserve snapshot access.
type openCodeProvenanceSnapshotter interface {
	SnapshotOpenCodeProvenance(ctx context.Context, dbPath string, sessionID string, opts OpenCodeSnapshotOptions) (OpenCodeHistorySnapshot, error)
}

var _ openCodeProvenanceSnapshotter = (*OpenCodeAdapter)(nil)

// openCodeSnapshotAccess is the per-attempt OpenCodeSourceAccess. It performs no
// I/O until Snapshot is called and issues SELECTs only. A missing adapter, a
// non-OpenCode adapter, or an empty locator refuses instead of reading an
// unrelated path; the builder owns the sanitizing boundary that turns any such
// failure into the fixed-shape refusal.
type openCodeSnapshotAccess struct {
	p       *Pipeline
	session DiscoveredSession
}

func (a openCodeSnapshotAccess) Snapshot(ctx context.Context, locator string) (OpenCodeHistorySnapshot, error) {
	factory, ok := a.p.adapters[HarnessOpenCode]
	if !ok {
		return OpenCodeHistorySnapshot{}, fmt.Errorf("snapshot recorded OpenCode source for session %s: no OpenCode adapter is registered; the stored generation is unchanged; register the adapter before refreshing", a.session.SessionID)
	}
	adapter, ok := factory(a.p.fs, a.p.git, a.p.salt).(openCodeProvenanceSnapshotter)
	if !ok {
		return OpenCodeHistorySnapshot{}, fmt.Errorf("snapshot recorded OpenCode source for session %s: the registered adapter is not an OpenCode adapter; the stored generation is unchanged", a.session.SessionID)
	}
	if locator == "" {
		return OpenCodeHistorySnapshot{}, fmt.Errorf("snapshot recorded OpenCode source for session %s: the committed metadata records no source locator; the stored generation is unchanged; restore the recorded source and retry", a.session.SessionID)
	}
	return adapter.SnapshotOpenCodeProvenance(ctx, locator, a.session.SessionID.String(), OpenCodeSnapshotOptions{})
}

// memoizedOpenCodeSnapshotAccess caches one successful OpenCodeHistorySnapshot
// for the lifetime of a single CapturedIndexInput so validateRefresh and any
// fallback BuildGeneration read the native SQLite database at most once and
// observe identical bytes. Errors and cancellations are never cached.
// It is only used sequentially by the single goroutine executing parseIndexMeta.
type memoizedOpenCodeSnapshotAccess struct {
	base    OpenCodeSourceAccess
	loaded  bool
	locator string
	snap    OpenCodeHistorySnapshot
}

var _ OpenCodeSourceAccess = (*memoizedOpenCodeSnapshotAccess)(nil)

func (a *memoizedOpenCodeSnapshotAccess) Snapshot(ctx context.Context, locator string) (OpenCodeHistorySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return OpenCodeHistorySnapshot{}, err
	}
	if a.loaded && a.locator == locator {
		return a.snap, nil
	}
	snap, err := a.base.Snapshot(ctx, locator)
	if err != nil {
		return OpenCodeHistorySnapshot{}, err
	}
	a.loaded = true
	a.locator = locator
	a.snap = snap
	return snap, nil
}

// managedActivationCapture builds the publication-capture agreement a managed
// generation activation records for one session, or nil when this run cannot
// certify one.
//
// The snapshot is the session's RECORDED managed metadata: that is the evidence
// the ordinary write path publishes, and it is the metadata the installed
// generation indexes. A generation's own projection metadata is derived from it
// and may omit the local project, host and content identity the capture
// contract requires, so it is not the snapshot.
//
// The provenance kind comes from the one rule the stored write path uses, and
// the pipeline is what certifies it: the store records exactly what is supplied
// here and never derives a kind of its own. The whole agreement is then judged by
// the ONE capture rule the store enforces (ValidatePublicationCaptureSnapshot)
// before it is offered, so a recorded metadata snapshot that cannot be certified
// -- a missing or mismatched identity, a schema this build does not currently
// certify, or a missing integrity or content digest -- is not certified: the
// activation records no capture and leaves the stored provenance exactly as it
// was. Only a snapshot that passes the store's own-validity rule is ever
// supplied, so the activation is never refused for an uncertifiable snapshot; a
// capture that disagrees with the STORED session is still refused by the store,
// because only the store can compare it against the stored row.
func managedActivationCapture(input *CapturedIndexInput, session DiscoveredSession, completeness indexformat.GenerationCompleteness) *PublicationCaptureWrite {
	if input == nil || input.metadata == nil {
		return nil
	}
	if completeness != indexformat.GenerationCompletenessComplete {
		return nil
	}
	meta := *input.metadata
	if meta.SessionID != session.SessionID || meta.ModelHarness != session.Harness {
		return nil
	}
	kind := publicationCWDProvenance(&meta, session)
	if err := ValidatePublicationCaptureSnapshot(&meta, kind); err != nil {
		return nil
	}
	return &PublicationCaptureWrite{Metadata: meta, CWDProvenance: kind}
}

// preparedGeneration is one managed-generation candidate whose activation envelope is
// final: its adapter stamp, capture assessment, expected state and prior
// evidence are resolved. staged is the store's inert prepared-files handle
// when the store implements GenerationStager and preparation succeeded;
// it becomes activatable only through the guarded activation below.
type preparedGeneration struct {
	result       indexParseResult
	activation   GenerationActivation
	staged       GenerationStaged
	entriesCount int
	candidates   []RetainedUnknownKindCount
}

// generationCommit carries either one prepared candidate or the refusal
// outcome that replaces it. A refusal is fully reported during preparation, so
// the serial loop records it without touching the store again.
type generationCommit struct {
	prepared preparedGeneration
	ready    bool
	im       indexedMeta
	logEntry IndexLogEntry
	profile  IndexProfileSession
}

// generationUnsupportedError is the single refusal for a store that
// cannot activate a managed generation.
func generationUnsupportedError(logPrefix string, sessionID SessionID) error {
	return fmt.Errorf("%s: session %s produced a managed generation but the store cannot activate one; the stored generation and producer stamps are unchanged; configure a store that supports managed-generation activation", logPrefix, sessionID)
}

// refuseGeneration reports one refused managed generation with the
// refusal, warning and log entry every generation refusal path shares.
func (p *Pipeline) refuseGeneration(result indexParseResult, entriesCount int, logPrefix string, err error) (indexedMeta, IndexLogEntry, IndexProfileSession) {
	im := result.im
	p.reportIndexRefusal(im.session.SessionID, err)
	slog.Warn(logPrefix+": store managed generation", "session_id", im.session.SessionID, "error", err)
	errMsg := err.Error()
	logEntry := p.makeIndexLogEntry(im, IndexOutcomeError, entriesCount, result.startedAt, nil, &errMsg)
	return indexedMeta{session: im.session, startMs: im.startMs}, logEntry, p.makeIndexProfileSession(result, logEntry, 0)
}

// prepareGenerationResult resolves one managed-generation candidate into its final
// activation envelope. It performs no file staging and no store transaction,
// so callers may prepare candidates concurrently. A refused candidate returns
// the same refusal outcome the serial activation would report.
func (p *Pipeline) prepareGenerationResult(result indexParseResult, outcome IndexOutcome, logPrefix string) generationCommit {
	im := result.im
	candidate := result.generationCandidate
	entriesCount := len(candidate.Result.Generation.Main.Entries)
	if _, ok := p.metricsStore.(GenerationActivator); !ok || result.input == nil {
		refused, logEntry, profile := p.refuseGeneration(result, entriesCount, logPrefix, generationUnsupportedError(logPrefix, im.session.SessionID))
		return generationCommit{im: refused, logEntry: logEntry, profile: profile}
	}
	nowMs := time.Now().UnixMilli()
	var artifactIdentity *string
	if result.input.expected != nil && result.input.expected.ArtifactHash == nil {
		identity := result.input.artifactHash
		artifactIdentity = &identity
	}
	target := p.versionTargets()[im.session.Harness]
	generation := candidate.Result
	// Record the adapter revision that actually produced this generation. The
	// activation stamps it on the session row, so a later run sees the session
	// at target and leaves it alone instead of re-extracting it forever.
	if generation.Generation.Metadata.AdapterVersion == nil && target.AdapterVersion > 0 {
		version := target.AdapterVersion
		generation.Generation.Metadata.AdapterVersion = &version
	}
	// Native partitions are the selected history, not every source node seen by
	// replay. The one capture assessment owns the mapping from validated
	// evidence and parser coverage to the store write; managed completeness is
	// carrier-independent and never depends on retained carrier count. Counts
	// stay candidates until the store outcome confirms CommittedNow.
	// Validate Main + Earlier as one set via AssessCapture, then publish
	// accounting only after the atomic generation write succeeds.
	sourceOmitted := result.input.session.ContentOmitted || outputRecordsItsOmissions(generation)
	unaccounted := result.input.session.ContentOmitted && !outputRecordsItsOmissions(generation)
	assessment, err := AssessCapture(CaptureFacts{
		Harness: im.session.Harness, Result: generation,
		Policy: CaptureFreshCandidate, Authoritative: true,
		SourceOmitted: sourceOmitted, Unaccounted: unaccounted,
	})
	if err != nil {
		refused, logEntry, profile := p.refuseGeneration(result, entriesCount, logPrefix, err)
		return generationCommit{im: refused, logEntry: logEntry, profile: profile}
	}
	capture, err := assessment.ContentCapture(contentAuthorityFor(result), im.session.TranscriptOrigin, nowMs)
	if err != nil {
		refused, logEntry, profile := p.refuseGeneration(result, entriesCount, logPrefix, fmt.Errorf("%s: session %s assessment refused the store write; the stored index was preserved: %w", logPrefix, im.session.SessionID, err))
		return generationCommit{im: refused, logEntry: logEntry, profile: profile}
	}
	candidates := assessment.CandidateCounts()
	// Operator-initiated generation rebuilds opt out of the last-good refusal on
	// the same principle as entry rebuilds; ordinary activations stay guarded.
	explicit := p.config.Force || p.config.Reindex || outcome == IndexOutcomeReindexed
	activation := GenerationActivation{
		Generation:       generation,
		Blobs:            candidate.Blobs,
		PriorEvidence:    candidate.PriorEvidence,
		IndexerVersion:   target.IndexerVersion,
		IndexedAtMs:      nowMs,
		ExpectedState:    result.input.expected,
		ContentCapture:   capture,
		CaptureRevision:  im.captureRevision,
		IndexedInputHash: &result.input.inputHash,
		ArtifactIdentity: artifactIdentity,
		ExplicitRebuild:  explicit,
		IncompleteSettle: candidate.IncompleteSettle,
		Capture:          managedActivationCapture(result.input, im.session, generation.Generation.Completeness),
	}
	return generationCommit{
		prepared: preparedGeneration{result: result, activation: activation, entriesCount: entriesCount, candidates: candidates},
		ready:    true,
	}
}

// activateGenerationResult stages and activates one validated managed
// generation through the store's activation. It is the inline path for stores
// without pre-staging support; stores that implement GenerationStager
// stage their files in the parallel pass, so the serialized commit below pays
// only for the database transaction.
func (p *Pipeline) activateGenerationResult(ctx context.Context, result indexParseResult, outcome IndexOutcome, logPrefix string, writeLane *storeWriteLane) (indexedMeta, IndexLogEntry, IndexProfileSession) {
	commit := p.prepareAndStageGeneration(ctx, result, outcome, logPrefix, p.generationStager())
	if !commit.ready {
		return commit.im, commit.logEntry, commit.profile
	}
	return p.commitGenerationResult(ctx, commit.prepared, outcome, logPrefix, writeLane)
}

// generationStager returns the store's optional pre-staging support.
func (p *Pipeline) generationStager() GenerationStager {
	stager, _ := p.metricsStore.(GenerationStager)
	return stager
}

// prepareAndStageGeneration prepares one candidate and, when the store
// supports it, writes its files ahead of the serial commit. Preparation is
// best-effort and records nothing activatable: a failure is not reported here
// because the serial activation then stages inline and owns the authoritative
// refusal or repair outcome.
func (p *Pipeline) prepareAndStageGeneration(ctx context.Context, result indexParseResult, outcome IndexOutcome, logPrefix string, stager GenerationStager) generationCommit {
	ctx = WithWriteAdvisoryReporter(ctx, p.reportWriteDiagnostic)
	commit := p.prepareGenerationResult(result, outcome, logPrefix)
	if !commit.ready || stager == nil {
		return commit
	}
	if staged, err := stager.StageGenerationCandidate(ctx, commit.prepared.activation); err == nil {
		commit.prepared.staged = staged
	}
	return commit
}

// generationCommitJob carries one prepared (or refused) candidate from a
// staging worker to the serial commit consumer.
type generationCommitJob struct {
	position int
	commit   generationCommit
}

// stageAndCommitGenerations prepares and stages every managed-generation candidate
// in parallel, then commits each candidate through the serialized store writer
// lane as soon as its own staging completes. Committing as results arrive
// keeps a slow candidate from delaying the commits (and progress) of the
// others: the batch finishes when its slowest staging plus the commits behind
// it finish, instead of when the sum of staging and commits does. onCommit
// runs once per candidate, in completion order, on the calling goroutine.
func (p *Pipeline) stageAndCommitGenerations(
	ctx context.Context,
	results []indexParseResult,
	positions []int,
	outcome IndexOutcome,
	logPrefix string,
	writeLane *storeWriteLane,
	onCommit func(position int, indexed indexedMeta, logEntry IndexLogEntry, profile IndexProfileSession),
) {
	if len(positions) == 0 {
		return
	}
	if stager, ok := p.metricsStore.(GenerationBatchStager); ok {
		if activator, ok := p.metricsStore.(GenerationBatchActivator); ok {
			p.stageAndCommitNativeBatches(ctx, results, positions, outcome, logPrefix, writeLane, onCommit, stager, activator)
			return
		}
	}
	stager := p.generationStager()
	workers := 1
	if stager != nil {
		workers = min(len(positions), parallelWorkers(p.config))
	}
	jobs := make(chan generationCommitJob, workers)

	// Producers: prepare and stage candidates with bounded parallelism, then
	// hand each one to the commit consumer in completion order.
	var producers sync.WaitGroup
	producers.Add(1)
	go func() {
		defer producers.Done()
		defer close(jobs)
		sem := make(chan struct{}, workers)
		var staging sync.WaitGroup
		for i := range positions {
			sem <- struct{}{}
			staging.Add(1)
			go func(i int) {
				defer staging.Done()
				defer func() { <-sem }()
				jobs <- generationCommitJob{
					position: positions[i],
					commit:   p.prepareAndStageGeneration(ctx, results[positions[i]], outcome, logPrefix, stager),
				}
			}(i)
		}
		staging.Wait()
	}()

	// Consumer: commit each candidate as it arrives. runStoreWrite serializes
	// the commits through the writer lane; staging continues meanwhile.
	for job := range jobs {
		commit := job.commit
		var indexed indexedMeta
		var logEntry IndexLogEntry
		var profile IndexProfileSession
		if commit.ready {
			indexed, logEntry, profile = p.commitGenerationResult(ctx, commit.prepared, outcome, logPrefix, writeLane)
		} else {
			indexed, logEntry, profile = commit.im, commit.logEntry, commit.profile
		}
		if onCommit != nil {
			onCommit(job.position, indexed, logEntry, profile)
		}
	}
	producers.Wait()
}

// commitGenerationResult commits one prepared managed-generation candidate. The
// current-input check runs first, so a refused candidate's prepared files are
// dropped with no activation intent ever written. When the store prepared the
// files, the activation installs them, so the writer lane pays only for the
// intent, rename and database transaction.
func (p *Pipeline) commitGenerationResult(ctx context.Context, prepared preparedGeneration, outcome IndexOutcome, logPrefix string, writeLane *storeWriteLane) (indexedMeta, IndexLogEntry, IndexProfileSession) {
	ctx = WithWriteAdvisoryReporter(ctx, p.reportWriteDiagnostic)
	result := prepared.result
	im := result.im
	entriesCount := prepared.entriesCount
	fail := func(err error) (indexedMeta, IndexLogEntry, IndexProfileSession) {
		return p.refuseGeneration(result, entriesCount, logPrefix, err)
	}
	activator, ok := p.metricsStore.(GenerationActivator)
	if !ok || result.input == nil {
		return fail(generationUnsupportedError(logPrefix, im.session.SessionID))
	}
	var activationOutcome ActivationOutcome
	var activationErr error
	p.runStoreWrite(writeLane, StageIndex, func() {
		activationErr = p.withCurrentIndexInput(ctx, result.input, func() error {
			var err error
			if staged := prepared.staged; staged != nil {
				if preparedActivator, ok := p.metricsStore.(GenerationPreparedActivator); ok {
					p.config.IndexProfiler.RecordActivationSize(1)
					activationOutcome, err = preparedActivator.ActivateStagedGenerationCandidate(ctx, prepared.activation, staged)
					return err
				}
			}
			p.config.IndexProfiler.RecordActivationSize(1)
			activationOutcome, err = activator.ActivateGenerationCandidate(ctx, prepared.activation)
			return err
		})
	})
	return p.finishGenerationResult(ctx, prepared, outcome, logPrefix, activationOutcome, activationErr)
}

// activationInstallsImages reports whether this activation outcome is the
// read authority. Held, skipped, and rejected attempts are not, so they must
// not write attachment rows.
func activationInstallsImages(disposition ActivationDisposition) bool {
	return disposition == ActivationCommittedNow || disposition == ActivationAlreadyCommitted
}

// sessionImageReplacer installs one accepted session's image set. A store that
// cannot do this is not given image rows.
type sessionImageReplacer interface {
	ReplaceSessionImages(ctx context.Context, sessionID string, pending []attachments.Pending) error
}

// unreferencedImageCollector removes image files no attachment row references.
type unreferencedImageCollector interface {
	CollectUnreferencedImages(ctx context.Context) error
}

// collectUnreferencedImages runs the image collection once per run, from the
// cleanup stage. Installing a session's images does not collect, so the cost
// is one directory listing per run instead of one per session. It is
// best-effort: a failed or skipped collection removes nothing, and the next
// run collects the same files.
func (p *Pipeline) collectUnreferencedImages(ctx context.Context, logPrefix string) {
	collector, ok := p.store.(unreferencedImageCollector)
	if !ok || p.config.DryRun || ctx.Err() != nil {
		return
	}
	if err := collector.CollectUnreferencedImages(ctx); err != nil {
		slog.Warn(logPrefix+": collect unreferenced images", "error", err)
	}
}

// commitStagedImages installs the parse-time image batch. The caller decides
// whether the attempt was accepted. This function does not consult activation
// outcome itself.
func (p *Pipeline) commitStagedImages(ctx context.Context, result indexParseResult) error {
	if result.images == nil {
		return nil
	}
	pending := result.images.snapshot()
	assignImagePartitions(result.generationCandidate, pending)
	replacer, ok := p.store.(sessionImageReplacer)
	if !ok {
		if len(pending) == 0 {
			return nil
		}
		return fmt.Errorf("ingest: session %s staged %d images but the store cannot install attachment rows; no image row was written; configure a store that installs session images and retry", result.im.session.SessionID, len(pending))
	}
	if err := replacer.ReplaceSessionImages(ctx, string(result.im.session.SessionID), pending); err != nil {
		return fmt.Errorf("ingest: install images for session %s: %w", result.im.session.SessionID, err)
	}
	return nil
}

// latestAttemptHeldReason is the durable free-text reason a kept latest attempt
// records. The index_log outcome stays the existing skipped value: the write
// held the latest attempt beside the active authority instead of advancing it,
// and the cause line names why and what the user can do about it.
const latestAttemptHeldReason = "latest attempt kept as an incomplete preview; the last-good generation stays the read authority; re-index the complete source to publish"

// finishGenerationResult is shared by single and batched activation so
// refusal, retained accounting, skip, and post-commit sweep have one owner.
func (p *Pipeline) finishGenerationResult(ctx context.Context, prepared preparedGeneration, outcome IndexOutcome, logPrefix string, activationOutcome ActivationOutcome, activationErr error) (indexedMeta, IndexLogEntry, IndexProfileSession) {
	result := prepared.result
	im := result.im
	entriesCount := prepared.entriesCount
	candidates := prepared.candidates
	fail := func(err error) (indexedMeta, IndexLogEntry, IndexProfileSession) {
		return p.refuseGeneration(result, entriesCount, logPrefix, err)
	}
	if activationErr != nil {
		var repairPending *GenerationRepairPendingError
		if errors.As(activationErr, &repairPending) {
			// Post-commit repair failure: authority already committed, never
			// rollback. CommittedNow counts once, AlreadyCommitted zero.
			// Report repair pending honestly, not as a capture refusal, and
			// never report duplicate successful retained occurrences.
			if activationInstallsImages(activationOutcome.Disposition) {
				// The generation is already the read authority. Install its
				// images even when a later repair is still pending. A held or
				// skipped attempt never reaches this disposition.
				if err := p.commitStagedImages(ctx, prepared.result); err != nil {
					slog.Warn(logPrefix+": managed generation committed but its images were not stored", "session_id", im.session.SessionID, "error", err)
				}
			}
			if activationOutcome.Disposition == ActivationCommittedNow {
				slog.Warn(logPrefix+": managed generation committed with pending repair", "session_id", im.session.SessionID, "candidate", activationOutcome.CandidateID, "error", activationErr)
				logEntry := p.makeIndexLogEntry(im, outcome, entriesCount, result.startedAt, nil, nil)
				profile := p.makeIndexProfileSession(result, logEntry, 0)
				return indexedMeta{session: im.session, startMs: im.startMs, indexed: true, retainedUnknown: candidates}, logEntry, profile
			}
			if activationOutcome.Disposition == ActivationAlreadyCommitted {
				slog.Warn(logPrefix+": already-committed managed generation repair pending", "session_id", im.session.SessionID, "candidate", activationOutcome.CandidateID, "error", activationErr)
				logEntry := p.makeIndexLogEntry(im, outcome, entriesCount, result.startedAt, nil, nil)
				profile := p.makeIndexProfileSession(result, logEntry, 0)
				return indexedMeta{session: im.session, startMs: im.startMs, indexed: true}, logEntry, profile
			}
		}
		refused, logEntry, profile := fail(fmt.Errorf("%s: activate managed generation for session %s: %w; the stored generation and producer stamps are unchanged", logPrefix, im.session.SessionID, activationErr))
		logEntry.StoreErr = activationErr
		return refused, logEntry, profile
	}
	// Per-invocation counting, never crash-global exactly-once: only
	// CommittedNow counts once. AlreadyCommitted is an idempotent repair with
	// zero new counts, not a failed capture. NotCommitted carries no counts
	// by construction (activationErr would be non-nil above).
	//
	// The commit is durable in both committing dispositions (or was already
	// durable for the idempotent retry), so the per-session sweep runs for
	// either: the superseded rows and orphans the staging flagged are
	// deleted and the flag is cleared. A sweep failure never fails the
	// session; the next harvest recovers it.
	if activationInstallsImages(activationOutcome.Disposition) {
		p.sweepCommittedSession(ctx, im.session.SessionID, logPrefix)
		// The generation is the read authority. Install its images now. Held,
		// skipped, and rejected dispositions are not installing dispositions,
		// so they leave this batch unwritten and create no attachment rows.
		if err := p.commitStagedImages(ctx, prepared.result); err != nil {
			slog.Warn(logPrefix+": managed generation committed but its images were not stored", "session_id", im.session.SessionID, "error", err)
			errMsg := err.Error()
			logEntry := p.makeIndexLogEntry(im, IndexOutcomeError, entriesCount, result.startedAt, nil, &errMsg)
			logEntry.StoreErr = err
			profile := p.makeIndexProfileSession(result, logEntry, 0)
			return indexedMeta{session: im.session, startMs: im.startMs, indexed: true}, logEntry, profile
		}
	}
	var committed []RetainedUnknownKindCount
	if activationOutcome.Disposition == ActivationCommittedNow {
		committed = candidates
	}
	if activationOutcome.Disposition == ActivationLatestAttemptPreview {
		// The write kept the candidate as the latest attempt and left the active
		// authority untouched. This is a DEDICATED branch, never the skip mapping:
		// the skip branch reports the parsed entry count and returns indexed=true,
		// which would claim parser work and a committed install that did not
		// happen. The durable log carries the existing skipped outcome with the
		// held reason, a literal zero entry count, and indexed=false so the
		// pipeline summary counts no indexed session. The sweep does not run: the
		// active authority did not move.
		reason := latestAttemptHeldReason
		logEntry := p.makeIndexLogEntry(im, IndexOutcomeSkipped, 0, result.startedAt, &reason, nil)
		profile := p.makeIndexProfileSession(result, logEntry, 0)
		return indexedMeta{session: im.session, startMs: im.startMs, indexed: false}, logEntry, profile
	}
	if activationOutcome.Disposition == ActivationSkipped {
		// An identical refresh: the projection is unchanged, so the
		// bookkeeping advanced and nothing else did. The outcome reports
		// skipped with the fixed reason; per-invocation counts stay zero.
		reason := "projection unchanged"
		logEntry := p.makeIndexLogEntry(im, IndexOutcomeSkipped, entriesCount, result.startedAt, &reason, nil)
		profile := p.makeIndexProfileSession(result, logEntry, 0)
		return indexedMeta{session: im.session, startMs: im.startMs, indexed: true}, logEntry, profile
	}
	logEntry := p.makeIndexLogEntry(im, outcome, entriesCount, result.startedAt, nil, nil)
	profile := p.makeIndexProfileSession(result, logEntry, 0)
	return indexedMeta{session: im.session, startMs: im.startMs, indexed: true, retainedUnknown: committed}, logEntry, profile
}
