package push

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// shellQuote delegates to the shared command renderer so every command Peasant
// prints for a user to paste follows the same quoting rules.
func shellQuote(value string) string { return clicommand.ShellQuote(value) }

// AnnotationPushSummary is the aggregate outcome of a single annotation push run.
type AnnotationPushSummary struct {
	// Total is the number of CANDIDATE annotations considered for push (after the
	// system-type filter and the user's label/session selection), on both the
	// dry-run and live paths. The number actually uploaded is Total - Skipped.
	Total int
	// Created is the count of annotations uploaded for the first time.
	Created int
	// Updated is the count of annotations updated (server already had them).
	Updated int
	// Skipped is the count of annotations skipped: the client-side skip-gate
	// (hash already in the server manifest) plus any server-side deduplication.
	Skipped int
	// Retracted is the count of retractions sent (locally-superseded annotations
	// and older forms of the active ones, such as unredacted text, that
	// the server still holds). Each instructs the village to drop its stale copy.
	Retracted int
	// Errors is the count of annotations that failed.
	Errors int
	// FailedSessions are the sessions of the annotations Errors counts.
	FailedSessions map[string]bool
	// SkipReason is non-empty when the entire annotation push was skipped
	// (e.g., village server does not support annotation push). When set,
	// the per-item counters (Created, Updated, etc.) are zero.
	SkipReason string
	// Unpublishable lists the stored annotations that cannot be put on the wire
	// in their current state, and are therefore left behind rather than sent.
	//
	// They are reported instead of aborting the run because the state is not
	// transient: an annotation whose stored target does not satisfy its own
	// target arm fails validation identically on every future attempt. Failing
	// the whole push on one of them walls the user out of publishing anything,
	// on every commit, forever — while the rest of the corpus is perfectly
	// publishable. Each carries the recovery for its own case.
	Unpublishable []UnpublishableAnnotation
	// Lost lists the annotations of people that were not sent because their
	// message is no longer in the transcript.
	Lost []LostAnnotation
}

// LostAnnotation names an annotation whose message is no longer in the
// transcript of its session.
type LostAnnotation struct {
	ID        string
	SessionID string
}

// UnpublishableAnnotation is one stored annotation that cannot be rendered onto
// the wire, with everything a user needs to find and clear it.
type UnpublishableAnnotation struct {
	// ID is the store identifier of the annotation.
	ID string
	// AnnotatorName is who created it. It is the ONE key
	// 'peasant annotate prune' takes, so a recovery that does not name it is
	// not a recovery.
	AnnotatorName string
	// TypeID is the annotation type, so a user can tell a computed label from
	// one of their own.
	TypeID string
	// TargetKind is the target arm the annotation claims.
	TargetKind schema.TargetKind
	// SessionID is the session it targets when its target arm carries one. It is
	// empty for target kinds without session context and when a legacy re-index
	// removed the entry-target child row.
	SessionID string
	// Reason is the validation failure, in the wire contract's own words.
	Reason string
	// commandPrefix is `peasant` plus any explicitly-bound global path
	// overrides. The CLI fills it before rendering recovery; empty uses the
	// ordinary `peasant` command for non-CLI callers and tests.
	commandPrefix string
}

// WithCommandPrefix returns a copy whose recovery commands retain the caller's
// explicitly-bound config/data/state paths. The prefix is presentation context,
// not annotation data, so it remains outside exported serialization surfaces.
func (u UnpublishableAnnotation) WithCommandPrefix(prefix string) UnpublishableAnnotation {
	u.commandPrefix = prefix
	return u
}

// Recovery names the existing command that can clear this annotation and states
// its collateral. Re-ingest is deliberately not offered: it can preserve valid
// entry targets during a re-index, but it cannot infer or repair a stored target
// that has already failed wire validation.
func (u UnpublishableAnnotation) Recovery() string {
	prefix := u.commandPrefix
	if prefix == "" {
		prefix = "peasant"
	}
	if u.SessionID != "" {
		dryRun := fmt.Sprintf("%s annotate prune %s --session %s --dry-run", prefix, shellQuote(u.AnnotatorName), shellQuote(u.SessionID))
		prune := fmt.Sprintf("%s annotate prune %s --session %s", prefix, shellQuote(u.AnnotatorName), shellQuote(u.SessionID))
		list := fmt.Sprintf("%s annotate list %s", prefix, shellQuote(u.SessionID))
		return fmt.Sprintf(
			"re-ingesting cannot reconstruct a missing annotation target. Preview how many rows the smallest available cleanup would remove with '%s', and inspect that session's current annotations with '%s'. If you are prepared to recreate every annotation by %q on session %s, run '%s'. This removes all of those rows, not only %s",
			dryRun, list, u.AnnotatorName, u.SessionID, prune, u.ID)
	}
	return fmt.Sprintf(
		"re-ingesting cannot repair this stored annotation's wire validation failure, and the malformed row has no session scope available for cleanup. The existing cleanup is annotator-wide: first preview how many rows it would remove with '%s annotate prune %s --dry-run'; only if you are prepared to recreate every annotation by %q, run '%s annotate prune %s'. The annotation to clear is %s",
		prefix, shellQuote(u.AnnotatorName), u.AnnotatorName, prefix, shellQuote(u.AnnotatorName), u.ID)
}

// sessionScopeType is the automatic annotation that holds the folder a session
// worked in. Peasant keeps it on this computer and never sends it, whoever made
// it. A copy an older version published is retracted.
const sessionScopeType = "metadata.session_scope"

// annotationBatchSize is the maximum number of annotations per HTTP request.
// Village bulk-upserts each bounded request. 500 items per batch limits payload
// and timeout pressure while preserving that batched server path.
const annotationBatchSize = 500

// AnnotationSelection narrows the set of annotations pushed to the village.
//
// It is the load-bearing wire for the share wizard's label-selection step:
// when the user excludes some labels (annotations), only the chosen ones are
// published. An empty selection (both maps empty) means "push everything"
// (the historical all-or-nothing behaviour).
//
// An annotation matches the selection when its store ID is in IDs OR its
// content hash is in ContentHashes. Matching on either key keeps the web
// (which knows annotation IDs from GET /api/v1/annotations) and the CLI
// (which can pass either) interchangeable.
type AnnotationSelection struct {
	// IDs is the set of annotation store IDs to include. Matched against
	// AnnotationPushRow.ID.
	IDs map[string]bool
	// ContentHashes is the set of pre-computed content hashes to include.
	// Matched against AnnotationPushRow.ContentHash (when present) and the
	// freshly computed hashes of the stored text and of its redacted form.
	ContentHashes map[string]bool
	// SessionIDs, when non-nil, additionally restricts annotations to those
	// whose target session is in this set — the branch-aware session selection
	// applied to the annotation path (so a narrowed `selection` narrows
	// annotations too, not just sessions). nil = no session filter. Annotations
	// not tied to a session are not excluded by this gate on its own; an active
	// repository scope still applies its independent attribution rule, and
	// SessionsOnly withholds them.
	SessionIDs map[string]bool
	// RepositoryProjectHashes, when non-empty, is the set of canonical project
	// identities a repository-scoped push covers. It closes the one hole the
	// session gate leaves: an annotation with no target session is attributable
	// to no session, so a push scoped to one repository has no basis to publish
	// it — unless the annotation targets a project in this set, which does prove
	// it belongs to the repository the user consented to. Empty means no
	// repository scope, and the pre-existing session-gate behaviour is unchanged.
	RepositoryProjectHashes map[string]bool
	// SessionsOnly makes SessionIDs the whole scope: an annotation is published
	// only when its target names one of those sessions. A push of sessions the
	// user chose one by one needs it, because an annotation with no target
	// session, such as a project label or a review of another annotation, can
	// describe sessions outside that choice.
	SessionsOnly bool
	// LeftOutSessionIDs are the sessions a run left out because their
	// transcripts were deleted from Village. Their annotations stay here too.
	LeftOutSessionIDs map[string]bool
}

// WithoutLeftOut keeps back the annotations of the sessions the run left out
// because their transcripts were deleted.
func (s AnnotationSelection) WithoutLeftOut(result *PushResult) AnnotationSelection {
	if result == nil {
		return s
	}
	left := map[string]bool{}
	for _, session := range result.Sessions {
		if session.LeftOut != "" {
			left[session.SessionID] = true
		}
	}
	if len(left) > 0 {
		s.LeftOutSessionIDs = left
	}
	return s
}

// leftOut reports whether the row's target names a left-out session.
func (s AnnotationSelection) leftOut(row ingest.AnnotationPushRow) bool {
	if row.AssociationSessionID != nil && s.LeftOutSessionIDs[string(*row.AssociationSessionID)] {
		return true
	}
	return row.SessionID != nil && s.LeftOutSessionIDs[*row.SessionID]
}

// WithinPublishedSessions narrows the selection to the sessions a run left on
// the village: uploaded, or already there unchanged. A session that failed or
// was held back has nothing on the village to annotate, and an annotation that
// names no session is withheld. The label keys (IDs, content hashes) are kept,
// and a session outside the selection's own SessionIDs stays outside.
func (s AnnotationSelection) WithinPublishedSessions(result *PushResult) AnnotationSelection {
	sessions := map[string]bool{}
	if result != nil {
		for _, session := range result.Sessions {
			switch session.Status {
			case PushStatusNew, PushStatusUpdated, PushStatusSkipped:
				if s.SessionIDs == nil || s.SessionIDs[session.SessionID] {
					sessions[session.SessionID] = true
				}
			}
		}
	}
	return AnnotationSelection{IDs: s.IDs, ContentHashes: s.ContentHashes, SessionIDs: sessions, SessionsOnly: true}
}

// annotationReader is the selection as the store applies it while it reads the
// active and retired annotations of one push.
type annotationReader struct {
	AnnotationSelection
	redactor *annotationRedactor
	// kept holds the hash of the form to send of every active annotation in
	// the session scope, also of those the label selection leaves out. No
	// retraction may name one of them.
	kept map[string]bool
	// sessions are those with an annotation in scope.
	sessions map[string]bool
	// configFile holds the person's patterns.
	configFile string
	// account is the one the push publishes to, as the record names it.
	account string
	// err is the first annotation that could not be redacted.
	err error
}

var _ ingest.AnnotationReadSelection = (*annotationReader)(nil)

func (r *annotationReader) IncludesAnnotation(row ingest.AnnotationPushRow) bool {
	if !r.sessionMatches(row) {
		return false
	}
	if row.TypeID != sessionScopeType && !isShelved(row) {
		r.sessions[annotationRowSession(row)] = true
	}
	if r.IsEmpty() {
		// Everything in scope is included. The push redacts it after the read,
		// so the store's snapshot is not held open meanwhile.
		return true
	}
	item, err := annotationRowToPushItem(row)
	if err != nil {
		return r.storedLabelMatches(row)
	}
	stored := item.ComputeContentHash()
	if row.TypeID == sessionScopeType {
		return r.labelMatches(row, stored, stored)
	}
	sent, err := r.redact(row, item)
	if err != nil {
		return false
	}
	return r.labelMatches(row, stored, sent.ContentHash)
}

func (r *annotationReader) IncludesLost(row ingest.AnnotationPushRow) bool {
	return r.IncludesAnnotation(row)
}

func (r *annotationReader) IncludesRetraction(row ingest.AnnotationPushRow) bool {
	return r.sessionMatches(row)
}

// redact returns the form of an active annotation to send, and keeps its hash
// from being retracted.
func (r *annotationReader) redact(row ingest.AnnotationPushRow, item schema.AnnotationPushItem) (schema.AnnotationPushItem, error) {
	sent, err := r.redactor.redact(item, row.PermissibleValues)
	if err != nil {
		err = annotationNotRedacted(row, r.configFile, err)
		if r.err == nil {
			r.err = err
		}
		return schema.AnnotationPushItem{}, err
	}
	r.kept[sent.ContentHash] = true
	return sent, nil
}

// IsEmpty reports whether the LABEL selection (IDs/hashes) imposes no filter.
// The session-ID gate is independent and checked separately.
func (s AnnotationSelection) IsEmpty() bool {
	return len(s.IDs) == 0 && len(s.ContentHashes) == 0
}

// labelMatches applies the annotation ID / content-hash filter (empty = all).
//
// A caller may know a label by the hash of its stored text or by the hash of
// the redacted form it was published as, so both select it.
func (s AnnotationSelection) labelMatches(row ingest.AnnotationPushRow, storedHash, sentHash string) bool {
	if s.IsEmpty() {
		return true
	}
	if row.ID != "" && s.IDs[row.ID] {
		return true
	}
	if s.ContentHashes[storedHash] || s.ContentHashes[sentHash] {
		return true
	}
	if row.ContentHash != nil && s.ContentHashes[*row.ContentHash] {
		return true
	}
	return false
}

// storedLabelMatches applies only the label keys available when a malformed row
// cannot be converted far enough to compute a fresh content hash. Without this
// gate, asking to push one annotation also reports every unrelated malformed row
// in the store, outside the user's explicit label selection.
func (s AnnotationSelection) storedLabelMatches(row ingest.AnnotationPushRow) bool {
	if s.IsEmpty() {
		return true
	}
	if row.ID != "" && s.IDs[row.ID] {
		return true
	}
	return row.ContentHash != nil && s.ContentHashes[*row.ContentHash]
}

// attributionRequired reports whether a row with no target session must prove
// it belongs to the scope: under a repository scope, or when SessionIDs is the
// whole scope, where nothing can prove it.
func (s AnnotationSelection) attributionRequired() bool {
	return len(s.RepositoryProjectHashes) > 0 || s.SessionsOnly
}

// sessionMatches applies the selected-session gate and, independently, the
// repository-attribution gate. A nil SessionIDs set imposes no session filter,
// but non-empty RepositoryProjectHashes or SessionsOnly still fail closed.
//
// A row with no target session is not session-scoped. Without a repository scope
// it passes, as it always has. With one it must instead prove it belongs to that
// repository by targeting one of its project identities; anything Peasant cannot
// attribute is withheld, because a per-repository hook publishing unattributable
// annotations would carry content the user's consent never covered. SessionsOnly
// withholds it the same way, with no project identity to prove it by.
func (s AnnotationSelection) sessionMatches(row ingest.AnnotationPushRow) bool {
	if s.leftOut(row) {
		return false
	}
	attributed := s.attributionRequired()
	if s.SessionIDs == nil && !attributed {
		return true
	}

	switch row.TargetKind {
	case schema.TargetAssociation:
		if s.SessionIDs != nil {
			return row.AssociationSessionID != nil && s.SessionIDs[string(*row.AssociationSessionID)]
		}
	case schema.TargetSession, schema.TargetEntry:
		if s.SessionIDs != nil {
			return row.SessionID != nil && s.SessionIDs[*row.SessionID]
		}
	case schema.TargetProject:
		// Only a repository scope names projects a row can prove it belongs
		// to; under SessionsOnly the set is empty, so every project row is
		// withheld.
		if attributed {
			return row.ProjectHash != nil && s.RepositoryProjectHashes[*row.ProjectHash]
		}
		return true
	}

	// Selection-only behavior historically admits targets without session
	// context. A repository scope or SessionsOnly cannot: no field on this row
	// proves ownership.
	return !attributed
}

// PushAnnotations sends all system-origin annotations to the village.
//
// Equivalent to PushAnnotationsSelected with an empty selection (push
// everything) at the default concurrency. It has no production caller: every
// publishing path passes the selection it is scoped to.
func PushAnnotations(
	ctx context.Context,
	client *village.VillageClient,
	store ingest.AnnotationQueryStore,
	redaction AnnotationRedaction,
	dryRun bool,
) (*AnnotationPushSummary, error) {
	return PushAnnotationsSelected(ctx, client, store, redaction, AnnotationSelection{}, dryRun, DefaultConcurrency)
}

// PushAnnotationsSelected sends the selected system-origin annotations to the village.
//
// Behavior:
//   - Queries all non-superseded annotations; filters to system type_ids only
//     (the village rejects unknown type_ids); never sends metadata.session_scope,
//     which stays on this computer; drops annotations the selection
//     excludes; leaves the rule-based annotations on the village as they are
//     while defaults.AutomaticAnnotations is off; redacts the text of the rest with the engine the transcripts
//     use, and computes each ContentHash (SHA3-256 of canonical JSON) over the
//     redacted form. When one cannot be redacted, nothing is sent.
//   - dryRun: redacts too, so it fails where a real push would, and returns the
//     candidate count with NO HTTP calls (no manifest, no skip-gate, no upload).
//   - Otherwise: fetches the server annotation manifest once and
//     SKIPS any local annotation whose hash the village already holds. FAIL-SAFE:
//     if the manifest cannot be fetched (transport error OR non-2xx, including a
//     404 from a village that predates the endpoint), the skip-gate is disabled
//     and ALL annotations are pushed — never skip on an unknown server set.
//   - Computes retractions as (server manifest) ∩ (hashes of locally
//     superseded annotations, of those whose message is gone, and of the older
//     forms of the active ones); sends
//     them via the additive Retractions field so the village drops copies this
//     machine retired or replaced. An older form is the unredacted text, which
//     Peasant published before it redacted annotations, or a form redacted with other
//     patterns, which redaction.Sent remembers. Structurally cannot retract
//     another machine's annotation (only hashes of OUR annotations that the
//     server holds are emitted). Two machines can hold annotations with one
//     redacted form, so that form is retracted only when this one sent it.
//   - POSTs in batches of annotationBatchSize; the first batch is synchronous
//     (so a 404 short-circuits cleanly and carries the retractions), the rest run
//     bounded-parallel at `concurrency`.
//
// Returns a summary and any fatal error. Partial failures (per-item server
// errors) are reflected in AnnotationPushSummary.Errors, not the error return.
func PushAnnotationsSelected(
	ctx context.Context,
	client *village.VillageClient,
	store ingest.AnnotationQueryStore,
	redaction AnnotationRedaction,
	selection AnnotationSelection,
	dryRun bool,
	concurrency int,
) (result *AnnotationPushSummary, resultErr error) {
	rec := perf.RecorderFromContext(ctx)
	span := rec.StartChildSpan(perf.StagePushAnnotationsPublish, perf.ParentSpanFromContext(ctx), nil)
	ctx = perf.ContextWithParentSpan(ctx, span.ID())
	defer func() {
		outcome := perf.OutcomeOK
		if resultErr != nil || (result != nil && (result.Errors > 0 || len(result.Unpublishable) > 0)) {
			outcome = perf.OutcomeFailed
			rec.Error(perf.StagePushAnnotationsPublish, fmt.Errorf("annotation publication was incomplete; inspect command diagnostics and repair failed annotations before retrying"), nil)
		} else if dryRun || (result != nil && (result.SkipReason != "" || result.Created+result.Updated+result.Retracted == 0)) {
			outcome = perf.OutcomeSkipped
		}
		span.End(outcome, nil)
	}()
	rec.Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
	if redaction.Redactor == nil || redaction.Sent.path == "" {
		return nil, errors.New("push.PushAnnotationsSelected: the caller gave no redactor or no record")
	}
	redactor := &annotationRedactor{engine: redaction.Redactor}
	reader := &annotationReader{
		AnnotationSelection: selection, redactor: redactor, configFile: redaction.ConfigFile, account: redaction.Sent.account,
		kept: map[string]bool{}, sessions: map[string]bool{},
	}
	// unsent narrows to the sessions of what is left to send.
	unsent := reader.sessions
	defer func() {
		if resultErr != nil {
			resultErr = &AnnotationPushError{Sessions: unsent, err: resultErr}
		}
	}()
	snapshot, err := store.ReadAnnotationPushSnapshot(ctx, reader, !dryRun)
	if err != nil {
		return nil, fmt.Errorf("read selected annotation snapshot: %w", err)
	}
	if reader.err != nil {
		return nil, reader.err
	}
	rows := snapshot.Annotations
	items := make([]schema.AnnotationPushItem, 0, len(rows))
	published := make([]publishedAnnotation, 0, len(rows))
	var unpublishable []UnpublishableAnnotation
	var withheld []string                  // hashes of annotations that stay on this computer
	var shelved []ingest.AnnotationPushRow // rule-based annotations while they are off
	for _, row := range rows {
		// Apply the repository/session boundary before validation. A malformed
		// annotation that cannot be attributed to this repository is outside a
		// repository-scoped hook's consent just like any other annotation; it must
		// not leak into that hook's report merely because validation happens before
		// content hashing.
		if !selection.sessionMatches(row) {
			continue
		}
		if isShelved(row) {
			shelved = append(shelved, row)
			continue
		}
		item, err := annotationRowToPushItem(row)
		if row.TypeID == sessionScopeType {
			if err == nil {
				withheld = append(withheld, item.ComputeContentHash())
			}
			continue
		}
		if err != nil {
			// A row that cannot be rendered onto the wire is left behind and
			// reported, not turned into a fatal error. Its state is permanent —
			// the same row fails the same way on every attempt — so aborting
			// here stops the user publishing ANY annotation, in ANY repository,
			// on every push, until they find and delete it unaided.
			if selection.storedLabelMatches(row) {
				unpublishable = append(unpublishable, describeUnpublishable(row, err))
			}
			continue
		}
		sent, err := reader.redact(row, item)
		if err != nil {
			return nil, err
		}
		stored := item.ComputeContentHash()
		// Honour the user's label selection: skip excluded annotations.
		if !selection.labelMatches(row, stored, sent.ContentHash) {
			continue
		}
		items = append(items, sent)
		published = append(published, publishedAnnotation{row: row, item: item, stored: stored, sent: sent.ContentHash})
	}

	summary := &AnnotationPushSummary{Total: len(items), Unpublishable: unpublishable}

	if dryRun {
		if len(snapshot.Lost) > 0 {
			record, err := redaction.Sent.read()
			if err != nil {
				return nil, err
			}
			summary.Lost = newlyLost(snapshot.Lost, record)
		}
		// Dry-run: no HTTP calls. Report what would be uploaded (pre-skip-gate,
		// since the gate requires a manifest fetch).
		return summary, nil
	}

	// The retraction source is the locally-superseded annotations. Queried up
	// front (cheap local DB read) so that when there is neither anything to push
	// NOR anything locally retired, we make NO network call at all.
	superseded := snapshot.Retractions
	// Retraction mutates the village just as publication does. Keep it inside the
	// same selected-session/repository boundary rather than retracting annotations
	// from unrelated repositories during a repository-scoped hook run.
	eligibleSuperseded := superseded[:0]
	for _, row := range superseded {
		if !selection.sessionMatches(row) {
			continue
		}
		if isShelved(row) {
			shelved = append(shelved, row)
			continue
		}
		eligibleSuperseded = append(eligibleSuperseded, row)
	}
	superseded = eligibleSuperseded
	if len(items) == 0 && len(superseded) == 0 && len(withheld) == 0 && len(shelved) == 0 && len(snapshot.Lost) == 0 {
		return summary, nil
	}

	record, err := redaction.Sent.load()
	if err != nil {
		return nil, err
	}
	summary.Lost = newlyLost(snapshot.Lost, record)
	defer func() {
		if resultErr == nil && !redaction.LostUnseen {
			redaction.Sent.sayLost(summary.Lost, record)
		}
	}()

	// Server-authoritative skip-gate: fetch the manifest once. On any
	// failure, manifestOK is false ⇒ push everything (fail-safe).
	manifest, manifestOK := resolveManifestSet(ctx, client)

	replacements, replaced, err := replaceShelved(shelved, reader, record, manifest)
	if err != nil {
		return nil, err
	}
	items, published = append(items, replacements...), append(published, replaced...)
	summary.Total = len(items)

	// Before anything is sent, remember the forms a later push cannot compute
	// again, so it can still find and replace them.
	// A lost one is taken back like a retired one: village would show it on
	// whatever message has its number now.
	retired := retiredAnnotations(slices.Concat(superseded, snapshot.Lost))
	added := recordSent(published, record, manifest)
	if manifestOK {
		found, err := findOlderCopies(ctx, published, retired, record, manifest, reader)
		if err != nil {
			return nil, err
		}
		// A finished search is not repeated, so what it found is written first:
		// a write that stops in between must not lose a copy for good.
		added = append(added, found.copies...)
		added = append(added, found.searched...)
	}
	if err := redaction.Sent.add(added); err != nil {
		return nil, err
	}

	// Skip annotations the server already holds; the remainder is pushed.
	// summary.Total stays the CANDIDATE count (set above) on both the dry-run and
	// live paths — the post-skip-gate remainder is derivable as Total - Skipped.
	toSend := items
	if manifestOK {
		toSend = make([]schema.AnnotationPushItem, 0, len(items))
		for _, it := range items {
			if manifest[it.ContentHash] {
				summary.Skipped++ // client-side skip: already on the server
				continue
			}
			toSend = append(toSend, it)
		}
	}

	// Retractions are the manifest intersected with the hashes of retired
	// annotations, of annotations that are no longer published, and of older
	// forms of the active ones. Without the manifest a retired annotation is
	// left alone (fail-safe: never delete on an unknown server set). An older
	// form of an annotation this push sends is retracted all the same, because
	// the unredacted text must not stay beside its replacement. Village ignores
	// a hash it does not hold.
	retract := &retractions{kept: reader.kept, manifest: manifest}
	sending := make(map[string]bool, len(toSend))
	for _, item := range toSend {
		sending[item.ContentHash] = true
	}
	// An older form leaves in the request that carries its replacement, which
	// Village applies as one, so a failed request leaves the old one in place.
	replaces := map[string][]string{}
	for _, annotation := range published {
		older := retract.accept(append([]string{annotation.stored}, record.hashes[annotation.row.ID]...)...)
		if sending[annotation.sent] {
			replaces[annotation.sent] = append(replaces[annotation.sent], older...)
		} else {
			retract.hashes = append(retract.hashes, older...)
		}
	}
	if manifestOK {
		retract.add(withheld...)
		for _, old := range retired {
			retract.add(old.forms...)
			retract.add(record.hashes[old.row.ID]...)
		}
	}
	// Nothing to upload and nothing to retract ⇒ done (no POST at all). This is
	// the no-change steady-state path: 0 annotations sent.
	if len(toSend) == 0 && len(retract.hashes) == 0 {
		return summary, nil
	}

	// The session of each hash in the requests, to say whose annotations failed.
	sessions := map[string]string{}
	for _, annotation := range published {
		session := annotationRowSession(annotation.row)
		sessions[annotation.sent] = session
		for _, hash := range replaces[annotation.sent] {
			sessions[hash] = session
		}
	}
	if len(toSend) > 0 {
		unsent = map[string]bool{}
		for _, item := range toSend {
			unsent[sessions[item.ContentHash]] = true
		}
	}
	return sendAnnotationBatches(ctx, client, summary, toSend, replaces, retract.hashes, sessions, concurrency)
}

// resolveManifestSet fetches the village annotation manifest and returns its hash
// set plus an ok flag. ok is false on ANY fetch failure — the two distinct paths
// are (1) a transport/unreachable error (statusCode 0) and (2) a non-2xx status
// (including a 404 from a village that predates the endpoint). Both disable the
// skip-gate so the caller pushes everything (fail-safe); they are logged
// distinctly for diagnosis but never cause a skip on an unknown server set.
func resolveManifestSet(ctx context.Context, client *village.VillageClient) (set map[string]bool, ok bool) {
	manifest, statusCode, err := client.GetAnnotationManifest(ctx)
	if err != nil {
		if statusCode == 0 {
			slog.Warn("annotation manifest unreachable — pushing all (fail-safe)", "error", err)
		} else {
			slog.Warn("annotation manifest fetch failed — pushing all (fail-safe)", "status", statusCode, "error", err)
		}
		return nil, false
	}
	set = make(map[string]bool, len(manifest.Hashes))
	for _, h := range manifest.Hashes {
		set[h] = true
	}
	return set, true
}

// describeUnpublishable turns a row that failed wire rendering into the report a
// user can act on: which annotation, whose it is, what it targets, and why the
// contract refused it.
func describeUnpublishable(row ingest.AnnotationPushRow, err error) UnpublishableAnnotation {
	sessionID := ""
	if row.SessionID != nil {
		sessionID = *row.SessionID
	} else if row.AssociationSessionID != nil {
		sessionID = string(*row.AssociationSessionID)
	}
	return UnpublishableAnnotation{
		ID:            row.ID,
		AnnotatorName: row.AnnotatorName,
		TypeID:        row.TypeID,
		TargetKind:    row.TargetKind,
		SessionID:     sessionID,
		Reason:        err.Error(),
	}
}

// publishedAnnotation is one annotation a push covers: its stored form, the hash
// of that form and the hash of the form to send. The hashes are equal when
// redaction changes nothing.
type publishedAnnotation struct {
	row          ingest.AnnotationPushRow
	item         schema.AnnotationPushItem
	stored, sent string
}

// retiredAnnotation is one this computer superseded or retired, or whose turn is gone.
type retiredAnnotation struct {
	row ingest.AnnotationPushRow
	// item is nil when the row cannot be rendered.
	item *schema.AnnotationPushItem
	// forms are the hashes it can be published under.
	forms []string
}

// retiredAnnotations renders the retired rows. A row whose turn is gone is
// rendered with the last turn it had. A legacy row that cannot be rendered
// still has its persisted content hash, the identity of a form that was
// published.
func retiredAnnotations(rows []ingest.AnnotationPushRow) []*retiredAnnotation {
	retired := make([]*retiredAnnotation, 0, len(rows))
	for _, row := range rows {
		old := &retiredAnnotation{row: row}
		if row.ContentHash != nil && *row.ContentHash != "" {
			old.forms = append(old.forms, *row.ContentHash)
		}
		item, err := annotationRowToPushItem(row)
		if err == nil {
			old.item = &item
			old.forms = append(old.forms, item.ComputeContentHash())
		} else if len(old.forms) == 0 {
			slog.Warn("annotation retraction skipped: the superseded annotation cannot be rendered and has no stored content hash",
				"annotation_id", row.ID, "annotator", row.AnnotatorName, "error", err)
		}
		retired = append(retired, old)
	}
	return retired
}

// isShelved reports whether row is a rule-based annotation while those are off.
func isShelved(row ingest.AnnotationPushRow) bool {
	return !defaults.AutomaticAnnotations && defaults.IsAutomaticAnnotation(row.TypeID, row.AnnotatorName, row.AnnotatorKind)
}

// replaceShelved keeps the rule-based annotations on Village as they are while
// they are off: it adds none and removes none, also when the local copy was
// superseded, retired or lost its turn. It returns only those that Village
// holds in a form redaction changes, to be replaced. Without the manifest it
// cannot tell which Village holds, so it returns none.
func replaceShelved(rows []ingest.AnnotationPushRow, reader *annotationReader, record sentRecord, manifest map[string]bool) (items []schema.AnnotationPushItem, published []publishedAnnotation, err error) {
	for _, row := range rows {
		item, err := annotationRowToPushItem(row)
		if err != nil {
			continue
		}
		stored := item.ComputeContentHash()
		older := append([]string{stored}, record.hashes[row.ID]...)
		if !slices.ContainsFunc(older, func(hash string) bool { return manifest[hash] }) {
			continue
		}
		sent, err := reader.redact(row, item)
		if err != nil {
			return nil, nil, err
		}
		// The search for older copies must not take these for unknown ones.
		for _, hash := range older {
			record.known[hash] = true
		}
		if slices.ContainsFunc(older, func(hash string) bool { return hash != sent.ContentHash && manifest[hash] }) {
			items = append(items, sent)
			published = append(published, publishedAnnotation{row: row, item: item, stored: stored, sent: sent.ContentHash})
		}
	}
	return items, published, nil
}

// newlyLost names the lost annotations that no push has named since they were
// lost.
func newlyLost(rows []ingest.AnnotationPushRow, record sentRecord) []LostAnnotation {
	var lost []LostAnnotation
	for _, row := range rows {
		if !record.saidLost(row.ID) {
			lost = append(lost, LostAnnotation{ID: row.ID, SessionID: annotationRowSession(row)})
		}
	}
	return lost
}

// recordSent adds to record the forms of this push that a later one could not
// compute again, and returns them for the record on disk.
//
// A redacted form of a person's or an agent's annotation that Village holds
// already is not recorded: another computer may have sent it for an annotation
// of its own that redacts to the same text, and a record allows a retraction.
func recordSent(published []publishedAnnotation, record sentRecord, manifest map[string]bool) []sentAnnotation {
	var added []sentAnnotation
	for _, annotation := range published {
		id := annotation.row.ID
		if record.saidLost(id) {
			added = append(added, sentAnnotation{AnnotationID: id, FoundAgain: record.said[id]})
		}
		if slices.Contains(record.hashes[id], annotation.sent) {
			continue
		}
		if annotation.sent == annotation.stored {
			// The stored form can be computed again, unless a re-index moves
			// the annotation to another turn. Then only the record finds it.
			if annotation.item.EntryTarget == nil {
				continue
			}
		} else if manifest[annotation.sent] && annotation.row.AnnotatorKind != schema.AnnotatorRule {
			continue
		}
		record.hashes[id] = append(record.hashes[id], annotation.sent)
		added = append(added, sentAnnotation{AnnotationID: id, ContentHash: annotation.sent})
	}
	return added
}

// olderCopies is what findOlderCopies adds to the record on disk.
type olderCopies struct {
	copies   []sentAnnotation
	searched []sentAnnotation
}

// findOlderCopies looks for published forms that neither the store nor the
// record names, and adds them to record or to the forms of a retired
// annotation. It works only while Village holds a hash this push cannot
// account for. There are three kinds:
//
//   - the redacted form of a retired rule-based annotation whose record was
//     lost. For a person's or an agent's annotation it would be a guess:
//     another computer can have one with the same redacted text
//   - the unredacted copy on another turn, for each annotation once
//   - the copy on the turn the annotation was made on, once, when redaction
//     leaves its text as it is. Versions before this one did not record it
func findOlderCopies(ctx context.Context, published []publishedAnnotation, retired []*retiredAnnotation, record sentRecord, manifest map[string]bool, reader *annotationReader) (olderCopies, error) {
	unexplained := maps.Clone(manifest)
	explain := func(hashes ...string) {
		for _, hash := range hashes {
			delete(unexplained, hash)
		}
	}
	for hash := range reader.kept {
		explain(hash)
	}
	for hash := range record.known {
		explain(hash)
	}
	for _, annotation := range published {
		explain(annotation.stored)
		explain(record.hashes[annotation.row.ID]...)
	}
	for _, old := range retired {
		explain(old.forms...)
		explain(record.hashes[old.row.ID]...)
	}
	var searches []*turnSearch
	search := func(row ingest.AnnotationPushRow, item schema.AnnotationPushItem, redacted bool) {
		if item.EntryTarget == nil {
			return
		}
		if redacted {
			if !record.searched[row.ID] {
				searches = append(searches, &turnSearch{annotationID: row.ID, item: item})
			}
			return
		}
		madeOn := madeOnTurn(row)
		if madeOn != nil && !record.searchedFirst[row.ID] && !madeOn(item.EntryTarget.EntryIndex) {
			searches = append(searches, &turnSearch{annotationID: row.ID, item: item, madeOn: madeOn})
		}
	}
	for _, annotation := range published {
		search(annotation.row, annotation.item, annotation.sent != annotation.stored)
	}
	for _, old := range retired {
		if len(unexplained) == 0 {
			break
		}
		if old.item == nil {
			continue
		}
		sent, err := reader.redactor.redact(*old.item, old.row.PermissibleValues)
		if err != nil {
			return olderCopies{}, annotationNotRedacted(old.row, reader.configFile, err)
		}
		if old.row.AnnotatorKind == schema.AnnotatorRule {
			old.forms = append(old.forms, sent.ContentHash)
			explain(sent.ContentHash)
		}
		search(old.row, *old.item, sent.ContentHash != old.item.ComputeContentHash())
	}
	if len(unexplained) == 0 {
		return olderCopies{}, nil
	}
	if err := searchTurns(ctx, searches, slices.Collect(maps.Keys(unexplained))); err != nil {
		return olderCopies{}, err
	}
	var found olderCopies
	for _, search := range searches {
		id := search.annotationID
		for _, hash := range search.copies {
			record.hashes[id] = append(record.hashes[id], hash)
			found.copies = append(found.copies, sentAnnotation{AnnotationID: id, ContentHash: hash})
		}
		if search.complete {
			account := reader.account
			if search.madeOn != nil {
				account += firstTurn
			}
			found.searched = append(found.searched, sentAnnotation{AnnotationID: id, SearchedFor: account})
		}
	}
	return found, nil
}

// retractions decides which hashes one push asks Village to drop.
type retractions struct {
	// hashes are the retractions no annotation of this push replaces.
	hashes []string
	seen   map[string]bool
	kept   map[string]bool
	// manifest is nil when Village's set is unknown.
	manifest map[string]bool
}

// accept returns, once each, the hashes that Village holds and that no active
// annotation is published under. Two annotations can have the same redacted
// form, so retiring one must not remove the other.
func (r *retractions) accept(hashes ...string) []string {
	var accepted []string
	for _, hash := range hashes {
		if r.kept[hash] || r.seen[hash] || (r.manifest != nil && !r.manifest[hash]) {
			continue
		}
		if r.seen == nil {
			r.seen = map[string]bool{}
		}
		r.seen[hash] = true
		accepted = append(accepted, hash)
	}
	return accepted
}

func (r *retractions) add(hashes ...string) {
	r.hashes = append(r.hashes, r.accept(hashes...)...)
}

// sendAnnotationBatches POSTs toSend in batches of annotationBatchSize, carrying
// retractions on the first request, and each hash of replaces in the request
// that holds its replacement. The first batch is sent synchronously so a
// 404 (village without annotation push) short-circuits gracefully; the remaining
// batches run bounded-parallel at `concurrency`. Per-batch timing is recorded
// (Nop unless --timing is on). Counters are aggregated under a mutex.
func sendAnnotationBatches(
	ctx context.Context,
	client *village.VillageClient,
	summary *AnnotationPushSummary,
	toSend []schema.AnnotationPushItem,
	replaces map[string][]string,
	retractions []string,
	sessions map[string]string,
	concurrency int,
) (*AnnotationPushSummary, error) {
	if concurrency < 1 {
		concurrency = 1
	}
	rec := perf.RecorderFromContext(ctx)

	// Partition the items into batch slices. When there are no items but there
	// ARE retractions, a single retraction-only batch carries them.
	var batches [][]schema.AnnotationPushItem
	for start := 0; start < len(toSend); start += annotationBatchSize {
		end := min(start+annotationBatchSize, len(toSend))
		batches = append(batches, toSend[start:end])
	}
	if len(batches) == 0 {
		batches = append(batches, []schema.AnnotationPushItem{}) // retraction-only request
	}

	summary.FailedSessions = map[string]bool{}
	var mu sync.Mutex
	accumulate := func(resp *schema.AnnotationPushResponse) {
		if resp == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		summary.Created += resp.Created
		summary.Updated += resp.Updated
		summary.Skipped += resp.Skipped
		summary.Errors += resp.Errors
		for _, result := range resp.Results {
			if session := sessions[result.ContentHash]; session != "" && result.Status == schema.PushStatusError {
				summary.FailedSessions[session] = true
			}
		}
	}

	// sendBatch issues one request. retract holds the retractions nothing
	// replaces, and is non-nil only for the first batch.
	sendBatch := func(ctx context.Context, items []schema.AnnotationPushItem, retract []string) (statusCode int, err error) {
		// Two annotations can have one redacted form, and so one hash here.
		seen := make(map[string]bool, len(items))
		for _, item := range items {
			if !seen[item.ContentHash] {
				seen[item.ContentHash] = true
				retract = append(retract, replaces[item.ContentHash]...)
			}
		}
		req := schema.AnnotationPushRequest{Annotations: items, Retractions: retract}
		batchStart := time.Now()
		resp, statusCode, err := client.UploadAnnotations(ctx, req)
		rec.RecordPhase(perf.PhaseAnnotation, time.Since(batchStart))
		if err != nil {
			return statusCode, err
		}
		accumulate(resp)
		// Count retractions only after their request succeeded; setting this
		// before transmission reported remote deletions that may never have
		// reached the village when the request failed or timed out.
		mu.Lock()
		summary.Retracted += len(retract)
		mu.Unlock()
		return statusCode, nil
	}

	// First batch synchronously (carries retractions; lets a 404 short-circuit).
	if statusCode, err := sendBatch(ctx, batches[0], retractions); err != nil {
		if statusCode == http.StatusNotFound {
			summary.SkipReason = "the peasant online server does not support annotation push (requires v1.1.5+)"
			return summary, nil
		}
		return summary, fmt.Errorf("upload annotations (batch 0): %w", err)
	}
	// Remaining batches bounded-parallel at `concurrency`.
	if len(batches) > 1 {
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(concurrency)
		for i := 1; i < len(batches); i++ {
			batchItems := batches[i]
			idx := i
			g.Go(func() error {
				if _, err := sendBatch(gctx, batchItems, nil); err != nil {
					return fmt.Errorf("upload annotations (batch %d): %w", idx, err)
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return summary, err
		}
	}

	return summary, nil
}

// annotationRowToPushItem converts an AnnotationPushRow from the store into
// a schema.AnnotationPushItem with the text as it is stored. It must not be sent
// before annotationRedactor.redact has replaced that text and set ContentHash.
func annotationRowToPushItem(row ingest.AnnotationPushRow) (schema.AnnotationPushItem, error) {
	item := schema.AnnotationPushItem{
		TargetKind:    row.TargetKind,
		TypeID:        row.TypeID,
		Value:         row.Value,
		IsPrimary:     row.IsPrimary,
		Confidence:    row.Confidence,
		Reason:        row.Reason,
		AnnotatorName: row.AnnotatorName,
		Provenance:    row.Provenance,
	}

	// Set target-specific fields based on TargetKind.
	switch row.TargetKind {
	case schema.TargetSession:
		item.SessionID = row.SessionID
	case schema.TargetEntry:
		if row.EntryIndex != nil && row.EntryEndIndex != nil {
			item.EntryTarget = &schema.AnnotationEntryTarget{
				EntryIndex: *row.EntryIndex,
				EndIndex:   *row.EntryEndIndex,
			}
			if row.SessionID != nil {
				item.EntryTarget.SessionID = *row.SessionID
			}
		}
	case schema.TargetAnnotation:
		item.AnnotationID = row.AnnotationID
	case schema.TargetProject:
		if row.ProjectHash != nil {
			projectHash, err := schema.NewProjectHash(*row.ProjectHash)
			if err != nil {
				return schema.AnnotationPushItem{}, fmt.Errorf("prepare project annotation %q for publish: stored project hash is invalid: %w; the annotation cannot be published until its project identity is repaired or the stale annotation is removed", row.ID, err)
			}
			item.ProjectHash = &projectHash
		}
	case schema.TargetAssociation:
		item.TargetAssociationID = row.TargetAssociationID
	}
	if err := item.Validate(); err != nil {
		return schema.AnnotationPushItem{}, fmt.Errorf("prepare annotation %q for publish: schema target validation failed before network transmission: %w", row.ID, err)
	}

	return item, nil
}
