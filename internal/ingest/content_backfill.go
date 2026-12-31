package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/schema"
)

// contentBackfillPageSize is how many incomplete-content targets one store
// page returns. The recovery pass walks by exclusive keyset cursor, so this is
// a per-page bound on a single listing round trip, not a cap on the work a run
// can do: the next page resumes after the last identity of this one.
const contentBackfillPageSize = 100

// ContentCaptureResult is one stored-content capture, as the adapter that
// parsed it reports it. The adapter declares its own completeness: Complete is
// false whenever the adapter knows that rows were filtered or omitted, so a
// partial recovery can never be stored as a verified complete capture.
type ContentCaptureResult struct {
	Entries   []schema.SessionEntry
	Authority ContentSourceAuthority
	// Complete reports that the entries are the whole session, as parsed.
	Complete bool
	// InputHash is the index input digest over the stored bytes actually
	// parsed, so a later run can tell whether the same input was consumed.
	InputHash string
	// InputBytes is how many source bytes this capture read. The one-time
	// content pass charges it against the run's budget, so a read that then
	// fails still charges what it consumed.
	InputBytes int64
}

// StoredContentCapturer is implemented by an indexer whose stored capture
// can tell that rows were filtered or omitted before it parsed them. It is the
// producer of ContentCaptureResult: the adapter, not the store, declares
// completeness. Indexers without it are captured through the strict parser,
// which refuses anything it cannot certify, so their result is complete.
type StoredContentCapturer interface {
	CaptureStoredContent(context.Context, DiscoveredSession) (ContentCaptureResult, error)
}

// UnrepresentedRecordError means a well-formed source record of a kind this
// build does not represent. It is distinct from a malformed record: the
// strict parser refuses to certify the transcript, but the tolerant
// projection can still store the represented entries as an incomplete
// capture so previews are not empty.
type UnrepresentedRecordError struct {
	Harness Harness
	Kind    string
}

func (e *UnrepresentedRecordError) Error() string {
	return fmt.Sprintf("unrepresented %s record %q; this build does not represent it, so the transcript cannot be certified complete", e.Harness, e.Kind)
}

// StoredContentIncompleteError means the stored input is insufficient for
// a verified complete capture. No row was written: the stored capture stays
// incomplete and the session stays eligible for a native refresh.
type StoredContentIncompleteError struct {
	SessionID SessionID
	Harness   Harness
}

func (e *StoredContentIncompleteError) Error() string {
	return fmt.Sprintf("content recovery %s: the stored %s input omits rows the adapter filtered or could not read, so it cannot certify a complete capture; nothing was written and the stored capture stays incomplete; regenerate harvest from the complete native source", e.SessionID, e.Harness)
}

// ContentShapeMismatchError means the stored content parsed to a different
// canonical shape than the stored projection. Content-only recovery never
// replaces projection rows; a forced index run replaces them through the
// ordinary captured-input parse and conditional write.
type ContentShapeMismatchError struct {
	SessionID SessionID
}

func (e *ContentShapeMismatchError) Error() string {
	return fmt.Sprintf("content recovery %s: stored content does not match the stored projection shape; content-only recovery changed nothing; the ordinary index run replaces the entries with annotation remapping once the session is selected, and harvest index --force selects it explicitly", e.SessionID)
}

func (e *ContentShapeMismatchError) Unwrap() error { return ContentBackfillShapeMismatch }

// TornRetainedPairError means a stored pair's bytes no longer hash to the
// identity the row recorded: a torn or mixed pair left by a power loss between
// the file write and a later change, or a hand edit. The content stage reports
// it as damaged and preserves the database copy instead of re-capturing corrupt
// bytes, exactly as the rebuild pass does on the reindex path.
type TornRetainedPairError struct {
	SessionID SessionID
}

func (e *TornRetainedPairError) Error() string {
	return fmt.Sprintf("content recovery %s: the saved pair no longer matches its stored identity; the database copy is preserved and the saved copy is reported as damaged", e.SessionID)
}

// backfillIncompleteContent traverses by key, not by offset or a repeated first
// page: a broken first snapshot cannot starve later recoverable sessions.
//
// Recovery obeys the same eligibility boundary as ordinary index maintenance:
// the explicit harness, session and age filters decide scope BEFORE any read
// or write, and a session whose stored producer or index format is newer than
// this build is refused before recovery, never downgraded. Out-of-scope rows
// receive no read, no write and no diagnostic.
func (p *Pipeline) backfillIncompleteContent(ctx context.Context, budgetBytes int64) (recovered map[SessionID]contentRecovery, stoppedOnBudget bool, remaining int, retErr error) {
	recovered = make(map[SessionID]contentRecovery)
	store, ok := p.metricsStore.(ContentBackfillTargetStore)
	if !ok || p.config.DryRun {
		return recovered, false, 0, nil
	}
	reader, ok := p.metricsStore.(SessionIndexStateReader)
	if !ok {
		p.reportDiagnostic(DiagnosticEntry{
			ErrorType: "content_recovery_unavailable", Location: "stored-content recovery",
			Message:     "the configured store cannot read stored producer state, so stored-content recovery was not attempted; stored entries and producer evidence were preserved",
			Remediation: "Use a store that reports index state (SessionIndexStateReader) and retry harvest.",
		})
		return recovered, false, 0, nil
	}
	var charged int64
	var after SessionID
	for {
		if err := ctx.Err(); err != nil {
			return recovered, stoppedOnBudget, remaining, err
		}
		targets, err := store.ListContentCaptureIncompleteSessionsAfter(ctx, after, contentBackfillPageSize, p.runStoreScope())
		if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
			return recovered, stoppedOnBudget, remaining, cancelErr
		}
		if err != nil {
			return recovered, stoppedOnBudget, remaining, err
		}
		if len(targets) == 0 {
			return recovered, stoppedOnBudget, remaining, nil
		}
		for _, target := range targets {
			if err := ctx.Err(); err != nil {
				return recovered, stoppedOnBudget, remaining, err
			}
			id := target.SessionID
			after = id
			scope := reindexTarget{session: DiscoveredSession{SessionID: id, Harness: target.Harness}, startMs: target.StartMs}
			if !p.includesIndexTarget(scope) {
				continue
			}
			// Stop once the run has charged its budget, but process one session
			// larger than the whole budget if nothing has been charged yet, so a
			// single large session cannot stall the pass forever. A budget of 0
			// is unbounded (peasant harvest index runs to the end).
			if budgetBytes > 0 && charged >= budgetBytes && len(recovered) > 0 {
				stoppedOnBudget = true
				// Report the backlog this run leaves so the stage ends short
				// (Done < Total) and content_remaining names what the next run
				// will take. The sessions just recovered are already complete and
				// drop out of the incomplete listing, so the count is the work
				// still owed. It reads only that listing, never a transcript, so
				// reporting the backlog costs nothing the budget was protecting.
				remaining, err = p.countIncompleteContentWork(ctx, store)
				if err != nil {
					return recovered, stoppedOnBudget, 0, err
				}
				return recovered, stoppedOnBudget, remaining, nil
			}
			// The same stored-metadata compatibility check the index selection
			// applies, reported the same way: EVERY failure of it goes to the
			// refusal funnel, not just the newer-schema one. A check that fails
			// per row (an unreadable project identifier, say) refuses this
			// session here and again at selection, and the two entries collapse
			// to one only because both are built by the funnel. The session is
			// refused before any stored read, store write or index-log entry.
			if err := p.checkStoredMetadataVersion(ctx, id); err != nil {
				p.reportMetadataRefusal(string(id), err)
				continue
			}
			state, err := reader.ReadIndexState(ctx, id)
			if err == nil && state == nil {
				err = fmt.Errorf("content recovery %s: the store lists the session as a recovery target but reports no index state for it", id)
			}
			if err == nil {
				err = p.checkIndexProducer(state)
			}
			if err != nil {
				if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
					return recovered, stoppedOnBudget, remaining, cancelErr
				}
				p.reportSessionDiagnostic(id, DiagnosticEntry{
					ErrorType: "content_recovery_refused", Location: fmt.Sprintf("session %s stored-content recovery", id),
					Message:     err.Error() + "; recovery was refused before any stored read or store write, so the stored entries and producer evidence were preserved",
					Remediation: "Use a Peasant build whose indexer is at least the stored producer revision and supports the stored index format, then retry harvest.",
				})
				continue
			}
			// A refusal this build already recorded against the producer it would
			// use again is settled: recovery would read the file, parse it
			// strictly, be refused the same way, and warn the user about a
			// condition they cannot act on until Peasant is upgraded. The index
			// path still evaluates the session, so changed bytes are still seen.
			if permanentRefusalIsSettled(state, p.versionTargets()[state.Harness]) {
				continue
			}
			// Stored-content recovery only writes format-1 (strictIndexFormat)
			// entries. A session whose stored representation is a newer format
			// (such as a format-2 managed generation) is maintained by the
			// managed-generation path and can never be replaced by format-1
			// output; skip it quietly without logging a refused recovery.
			if state.IndexVersion != nil && *state.IndexVersion > strictIndexFormat {
				continue
			}
			recovery, err := p.backfillContentSession(ctx, store, id, state)
			if err != nil {
				if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
					return recovered, stoppedOnBudget, remaining, cancelErr
				}
				if errors.Is(err, errOnlyOriginal) {
					continue
				}
				if isMetadataCompatibilityError(err) {
					p.reportMetadataRefusal(string(id), err)
					continue
				}
				var mismatch *ContentShapeMismatchError
				if p.config.Force && errors.As(err, &mismatch) {
					// The forced run replaces this projection through the ordinary
					// captured-input parse in the same invocation; a content-only
					// refusal is not something the user must act on here.
					p.log().Debug("content backfill deferred to forced index replacement", "session_id", id)
					continue
				}
				var incomplete *StoredContentIncompleteError
				if errors.As(err, &incomplete) && state.IndexerVersion < p.versionTargets()[state.Harness].IndexerVersion {
					// Content-only recovery refuses to certify this input, but the
					// session's producer is stale, so the index stage of this same
					// run replaces it. "The capture stays incomplete" would be false
					// by the end of the run; if that stage fails, it reports why.
					p.log().Debug("content backfill deferred to stale producer index", "session_id", id)
					continue
				}
				var torn *TornRetainedPairError
				if errors.As(err, &torn) {
					// The saved pair no longer matches the row. Report it in the
					// one damaged-pair text every reader prints and preserve the
					// database copy; the user re-saves it with harvest --force.
					p.reportDamagedPair(id, state)
					continue
				}
				if cause, ok := sourceUnavailableCause(err); ok {
					if !p.settleUnavailableSource(ctx, id, SourceLaneStoredContent, cause, nil, StageContent) {
						// Only the diagnostic settles. Recovery already ran,
						// so repaired bytes are still seen.
						continue
					}
				}
				p.log().Warn("content backfill failed; existing canonical state unchanged", "session_id", id, "error", err)
				// Preserving the prior content is only a promise the database can
				// keep once an index has finished. Before that the reader gets
				// nothing, so the text says so instead of offering a copy.
				preserved := "the prior content and producer evidence were preserved; nothing is served from the database for this session yet; ordinary supported indexing remains eligible"
				if state.Completed() {
					preserved = "the prior content and producer evidence were preserved; the stored copy keeps serving meanwhile; ordinary supported indexing remains eligible"
				}
				// The index stage of this run can still complete the session, so
				// reportUnrecoveredContent decides after it.
				p.unrecoveredContent = append(p.unrecoveredContent, sessionDiagnostic{sessionID: id, diagnostic: DiagnosticEntry{
					ErrorType: "content_recovery_unavailable", Location: fmt.Sprintf("session %s stored-content recovery", id),
					Message:     err.Error() + "; " + preserved,
					Remediation: "Restore the stored transcript or native source and retry harvest; inspect the recovery error before forcing replacement.",
				}})
				continue
			}
			recovered[id] = recovery
			charged += recovery.charged
		}
	}
}

// reportUnrecoveredContent reports the sessions stored-content recovery could
// not complete, once the index stage of the same run is over. A session that
// stage completed is no longer listed as incomplete: nothing is wrong with it,
// so it is not reported. When the list cannot be read, every one is reported.
func (p *Pipeline) reportUnrecoveredContent(ctx context.Context) {
	held := p.unrecoveredContent
	p.unrecoveredContent = nil
	if len(held) == 0 {
		return
	}
	ids := make([]SessionID, len(held))
	for i, entry := range held {
		ids[i] = entry.sessionID
	}
	incomplete := make(map[SessionID]bool, len(held))
	var err error
	if store, ok := p.metricsStore.(ContentBackfillTargetStore); !ok {
		err = errors.New("the store does not list incomplete sessions")
	} else {
		for page := range slices.Chunk(ids, contentBackfillPageSize) {
			var targets []ContentCaptureIncompleteSession
			if targets, err = store.ListContentCaptureIncompleteSessionsAfter(ctx, "", len(page), StoredSessions(page)); err != nil {
				break
			}
			for _, target := range targets {
				incomplete[target.SessionID] = true
			}
		}
	}
	if err != nil {
		p.log().Warn("content backfill: reporting every unrecovered session, because the sessions still incomplete could not be listed", "error", err)
	}
	for _, entry := range held {
		if err != nil || incomplete[entry.sessionID] {
			p.reportSessionDiagnostic(entry.sessionID, entry.diagnostic)
		}
	}
}

// countIncompleteContentWork counts the in-scope sessions still awaiting a
// content capture. It is called after the budget stops the pass, so the
// sessions this run recovered are already complete and no longer listed; the
// count is the backlog the next run will take. A harness the run's filters
// exclude is not counted, matching what the pass would have processed. It reads
// only the incomplete-session listing, never a transcript.
func (p *Pipeline) countIncompleteContentWork(ctx context.Context, store ContentBackfillTargetStore) (int, error) {
	count := 0
	var after SessionID
	for {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		targets, err := store.ListContentCaptureIncompleteSessionsAfter(ctx, after, contentBackfillPageSize, p.runStoreScope())
		if cancelErr := pipelineCancellation(ctx, err); cancelErr != nil {
			return count, cancelErr
		}
		if err != nil {
			return count, err
		}
		if len(targets) == 0 {
			return count, nil
		}
		for _, target := range targets {
			after = target.SessionID
			scope := reindexTarget{session: DiscoveredSession{SessionID: target.SessionID, Harness: target.Harness}, startMs: target.StartMs}
			if p.includesIndexTarget(scope) {
				count++
			}
		}
	}
}

func (p *Pipeline) backfillContentSession(ctx context.Context, store ContentBackfillTargetStore, id SessionID, state *SessionIndexState) (contentRecovery, error) {
	host, parent, err := store.LookupSessionLocation(ctx, id)
	if err != nil {
		return contentRecovery{}, err
	}
	dir := filepath.Join(p.config.OutputDir.String(), host)
	if parent != "" {
		dir = filepath.Join(dir, parent, "subagents")
	}
	// An existing metadata artifact is authoritative even when corrupt. Never
	// reinterpret its failure as permission to substitute current provider data.
	metaPath := filepath.Join(dir, id.String(), id.String()+"--metadata.json")
	var session DiscoveredSession
	authority := ContentSourcePeasantSnapshot
	if _, statErr := p.fs.Stat(metaPath); statErr == nil {
		retained, readErr := p.readSessionMetadata(dir, id, "content backfill")
		if readErr != nil {
			return contentRecovery{}, readErr
		}
		if retained == nil {
			return contentRecovery{}, fmt.Errorf("content backfill %s: stored metadata or transcript unreadable; restore the stored artifact or regenerate harvest; no provider substitution attempted", id)
		}
		session = retained.session
		if session.Harness == HarnessOpenCode && session.TranscriptOrigin == TranscriptOriginFile {
			// A legacy JSON session header is not a transcript snapshot. Refresh
			// from its recorded provider directory only when that source still
			// exists, and label the different authority explicitly.
			path, err := NewResolvedPath(retained.originalSourcePath)
			if err != nil {
				return contentRecovery{}, fmt.Errorf("content backfill %s: stored OpenCode header lacks its directory corpus; restore the original provider directory before retrying: %w", id, err)
			}
			if _, err := p.fs.Stat(path.String()); err != nil {
				return contentRecovery{}, fmt.Errorf("content backfill %s: stored OpenCode header lacks its directory corpus and provider source is inaccessible; restore the original directory before retrying: %w", id, err)
			}
			session.SourcePath = path
			authority = ContentSourceProviderSource
		}
	} else {
		if !os.IsNotExist(statErr) {
			return contentRecovery{}, fmt.Errorf("content backfill %s: stored metadata access failed: %w; restore access before retrying", id, statErr)
		}
		path, format, provider, lookupErr := store.LookupSourceInfo(ctx, id)
		if lookupErr != nil {
			return contentRecovery{}, lookupErr
		}
		harness, err := captureHarness(provider)
		if err != nil {
			return contentRecovery{}, err
		}
		// Without a stored artifact the only content input is the native
		// source. Substituting native data under a stored producer needs the
		// compatibility this build demands before any rewrite: a stored
		// adapter revision newer than this build refuses the read here, so the
		// newer producer is not downgraded and the original source is not
		// touched. The refusal is a compatibility error, reported once through
		// the same funnel as every other refusal of this session.
		if err := p.checkStoredRewriteVersion(ctx, id, harness); err != nil {
			return contentRecovery{}, err
		}
		if path == "" {
			return contentRecovery{}, fmt.Errorf("content backfill %s: neither stored artifact nor original source is available; restore harvest data before retrying", id)
		}
		resolved, err := NewResolvedPath(path)
		if err != nil {
			return contentRecovery{}, err
		}
		session = DiscoveredSession{SessionID: id, Harness: harness, SourcePath: resolved, SourceFormat: format}
		if parent != "" {
			if pid, pidErr := NewSessionID(parent); pidErr == nil && pid != id {
				session.ParentUUID = &pid
			}
		}
		authority = ContentSourceProviderSource
	}
	// A stored pair is the content source only while its bytes still hash to
	// the row that names it. Read the pair once and compare its identity to the
	// recorded hash: a torn or mixed pair, or a hand edit, is reported as damaged
	// and left for an explicit re-save rather than re-captured from corrupt
	// bytes. The database keeps serving the session only while an index has
	// completed. The provider-source path has no stored-pair identity to check,
	// so this guard is scoped to the snapshot authority.
	if authority == ContentSourcePeasantSnapshot && state.ArtifactHash != nil {
		pair, pairErr := ReadManagedPair(p.fs, p.config.OutputDir.String(), metaPath, id)
		if pairErr != nil || pair.ArtifactHash != *state.ArtifactHash {
			return contentRecovery{}, &TornRetainedPairError{SessionID: id}
		}
		if _, keep, keepErr := p.keepsOriginalOf(ctx, state, &pair.Metadata); keepErr != nil {
			return contentRecovery{}, keepErr
		} else if keep {
			return contentRecovery{}, errOnlyOriginal
		}
	}
	indexer, ok := p.indexers[session.Harness].(AuthoritativeTranscriptIndexer)
	if !ok {
		return contentRecovery{}, fmt.Errorf("content backfill %s: harness lacks authoritative parser; upgrade Peasant before retrying", id)
	}
	capture, err := p.captureStoredContent(ctx, indexer, session, authority)
	if err != nil {
		return contentRecovery{}, err
	}
	if !capture.Complete {
		return contentRecovery{}, &StoredContentIncompleteError{SessionID: id, Harness: session.Harness}
	}
	now := time.Now().UnixMilli()
	write := SessionEntryWrite{
		SessionID: id, Result: indexformat.V1{Entries: capture.Entries}, IndexVersion: strictIndexFormat,
		Mode: SessionEntryWriteContentBackfill, RequireFullContent: capture.Complete,
		// Content repair keeps the stored producer stamp and conditions the
		// write on the state read before parsing: a concurrent change refuses
		// this result instead of overwriting newer evidence.
		IndexerVersion: state.IndexerVersion,
		ExpectedState:  state,
		ContentCapture: SessionContentCaptureWrite{Status: ContentCaptureComplete, SourceAuthority: capture.Authority, TranscriptOrigin: session.TranscriptOrigin, CaptureFormat: ContentCaptureFormatFull, CapturedAtMs: now},
	}
	if state.IndexedAt != nil {
		write.IndexedAtMs = *state.IndexedAt
	}
	// Recovery never invents publication proof. The capture is bound to the
	// current metadata capture only when the index already is; otherwise the
	// ordinary index write binds it once its own pending-work check runs.
	if state.PublicationBound {
		write.CaptureRevision = state.PublicationCaptureRevision
	}
	// The input proof names the captured artifact and a positive producing
	// revision; a session without either keeps recovering its content but
	// cannot claim input identity until an ordinary index run establishes it.
	if state.ArtifactHash != nil && state.IndexerVersion >= 1 {
		write.IndexedInputHash = &capture.InputHash
	}
	results := store.IndexSessionEntryBatch(ctx, []SessionEntryWrite{write})
	if len(results) != 1 {
		return contentRecovery{}, fmt.Errorf("content backfill %s: store returned no atomic result; retry after checking database", id)
	}
	if errors.Is(results[0].Err, ContentBackfillShapeMismatch) {
		return contentRecovery{}, &ContentShapeMismatchError{SessionID: id}
	}
	if results[0].Err != nil {
		return contentRecovery{}, results[0].Err
	}
	if !results[0].Written {
		return contentRecovery{}, fmt.Errorf("content backfill %s: store did not confirm the atomic write; inspect database before retrying", id)
	}
	// The run-level recovery entry (contentRecoveryLogEntries) is the one
	// index-log row for this repair; it is persisted once by the finalize stage.
	return contentRecovery{session: session, entries: len(capture.Entries), recoveredAt: now, charged: capture.InputBytes}, nil
}

// captureStoredContent produces the ContentCaptureResult for one stored
// session. An indexer that knows about filtered or omitted rows reports its
// own completeness; every other strict parser either certifies the stored
// bytes or refuses them. InputHash is the index input digest over the bytes
// actually parsed, so an ordinary index run later recognizes the same input.
//
// The stored-batch route uses the same capture assessment as the ordinary
// path: validated omission stand-ins in the immutable stored stream are the
// omission evidence, not guessed original bytes. An invalid or unaccounted
// candidate refuses before any counting or persistence.
func (p *Pipeline) captureStoredContent(ctx context.Context, indexer AuthoritativeTranscriptIndexer, session DiscoveredSession, authority ContentSourceAuthority) (ContentCaptureResult, error) {
	if capturer, ok := indexer.(StoredContentCapturer); ok {
		capture, err := capturer.CaptureStoredContent(ctx, session)
		if err != nil {
			return ContentCaptureResult{}, err
		}
		unknown, err := retainedUnknownEntries(capture.Entries)
		if err != nil {
			return ContentCaptureResult{}, err
		}
		v1 := indexformat.V1{Entries: capture.Entries}
		if assessment, assessErr := AssessCapture(V1CaptureFacts(
			session.Harness, v1, true, session.ContentOmitted,
		)); assessErr != nil {
			return ContentCaptureResult{}, assessErr
		} else if assessment.Coverage() != CaptureCoverageFull || len(unknown) > 0 || outputRecordsItsOmissions(v1) {
			capture.Complete = false
		}
		capture.Authority = authority
		return capture, nil
	}
	if err := ctx.Err(); err != nil {
		return ContentCaptureResult{}, err
	}
	data, err := p.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return ContentCaptureResult{}, captureFailure(session, 0, err)
	}
	capture, err := indexer.IndexTranscriptBytesForCapture(ctx, session, data)
	if err != nil {
		return ContentCaptureResult{}, err
	}
	unknown, err := retainedUnknownEntries(capture.Entries)
	if err != nil {
		return ContentCaptureResult{}, err
	}
	v1 := indexformat.V1{Entries: capture.Entries}
	assessed, assessErr := AssessCapture(V1CaptureFacts(
		session.Harness, v1, true, session.ContentOmitted,
	))
	if assessErr != nil {
		return ContentCaptureResult{}, assessErr
	}
	complete := assessed.Coverage() == CaptureCoverageFull && len(unknown) == 0 && !outputRecordsItsOmissions(v1)
	return ContentCaptureResult{Entries: capture.Entries, Authority: authority, Complete: complete, InputHash: indexInputDigest(session, data, nil), InputBytes: int64(len(data))}, nil
}

func captureHarness(raw string) (Harness, error) {
	// The parser registry owns the supported capture inventory. Match its typed
	// keys at this raw-string boundary rather than maintaining a second menu.
	for harness := range NewIndexerRegistry(nil, IndexerRegistryOptions{}) {
		if harness.String() == raw {
			return harness, nil
		}
	}
	return "", fmt.Errorf("content capture: unsupported harness %q; select a supported source before retrying", raw)
}
