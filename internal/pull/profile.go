package pull

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/schema"
)

// This file instruments the pull pipeline for `peasant village pull
// --profile-output / --timing`. Recording is OFF unless the command placed a
// perf.Recorder in the context; every helper below resolves to the Nop recorder
// then, so the hot path pays an interface call and nothing more.
//
// The pull stages mirror the push stages: one span per design stage
// (LOCK, RECOVER, DIFF, DOWNLOAD, ANNOTATIONS, INSTALL, DB-TX, OBSERVE), a
// per-transcript container span carrying the transcript id as the safe subject,
// and the bulk stages (NEGOTIATE, LIST, SKIP-GATE) opened by the command driver.
// Durability barriers and content-hash passes are counted, not timed: the
// fsync count and the number of blob read+hash passes are the numbers the
// install-cost question turns on.

// safeSubjectID never carries a raw transcript identifier into a profile.
// Hashing preserves stable per-transcript grouping without exposing the id,
// mirroring the push pipeline's session subject policy (the shared JSON v1
// contract's subject-token rule).
func safeSubjectID(id schema.TranscriptID) string {
	return fmt.Sprintf("transcript:%x", sha256.Sum256([]byte(id.String())))
}

// TranscriptSpan opens the per-transcript container span as a child of the
// context's current parent (the command's pull.run span when profiling) and
// returns the span together with a context whose parent is that span, so every
// stage span opened below groups under one transcript. With recording off the
// context is returned unchanged. The transcript id is carried only as the
// hashed safe subject.
func TranscriptSpan(ctx context.Context, id schema.TranscriptID) (perf.Span, context.Context) {
	rec := perf.RecorderFromContext(ctx)
	if !rec.Enabled() {
		return perf.Nop{}.StartSpan(perf.StagePullTranscript, nil), ctx
	}
	span := rec.StartChildSpan(perf.StagePullTranscript, perf.ParentSpanFromContext(ctx), perf.Attributes{
		perf.AttrSafeSubjectID: safeSubjectID(id),
	})
	return span, perf.ContextWithParentSpan(ctx, span.ID())
}

// StageSpan opens one stage span as a child of the context's current parent and
// returns the span and a context re-rooted to the stage, so nested stage spans
// (INSTALL over RECOVER over DB-TX) keep their ancestry. With recording off the
// context is returned unchanged. Shared by the pipeline and the command's
// collective driver, so both record identically shaped spans.
func StageSpan(ctx context.Context, stage perf.StageID) (perf.Span, context.Context) {
	rec := perf.RecorderFromContext(ctx)
	if !rec.Enabled() {
		return perf.Nop{}.StartSpan(stage, nil), ctx
	}
	span := rec.StartChildSpan(stage, perf.ParentSpanFromContext(ctx), nil)
	return span, perf.ContextWithParentSpan(ctx, span.ID())
}

// countFsync records one durability barrier (an fsync) taken on the install
// path before the barrier is actually taken, so a failed barrier is still
// counted as attempted work. Windows directory syncs are no-ops (no portable
// directory flush), yet the barrier is still counted here: pull.fsyncs measures
// durability points the protocol took, counted-as-attempted on Windows.
func countFsync(ctx context.Context) {
	perf.RecorderFromContext(ctx).Count(perf.CounterPullFsyncs, 1, perf.UnitCount, nil)
}

// countBlobHash records one complete read+hash pass over transcript content of
// n bytes. The count of these passes — not their bytes alone — is what a
// repeated-digest question is answered from.
func countBlobHash(ctx context.Context, n int) {
	rec := perf.RecorderFromContext(ctx)
	rec.Count(perf.CounterPullBlobHashes, 1, perf.UnitCount, nil)
	rec.Count(perf.CounterPullBlobHashBytes, int64(n), perf.UnitBytes, nil)
}

// CountTranscripts records the typed outcome counts of a pull run. Exported
// because the command drivers classify the same three outcomes the pipeline
// reports: one helper keeps the counter names, units, and shapes in one place,
// so the drivers cannot drift from the pipeline's classification.
func CountTranscripts(ctx context.Context, pulled, upToDate, failed int64) {
	rec := perf.RecorderFromContext(ctx)
	rec.Count(perf.CounterPullTranscriptsPulled, pulled, perf.UnitCount, nil)
	rec.Count(perf.CounterPullTranscriptsUpToDate, upToDate, perf.UnitCount, nil)
	rec.Count(perf.CounterPullTranscriptsFailed, failed, perf.UnitCount, nil)
}

// SpanOutcome maps a stage's error to its recorded outcome. Shared by the
// pipeline and the command's collective driver, so both use one classification.
func SpanOutcome(err error) perf.Outcome {
	if err != nil {
		return perf.OutcomeFailed
	}
	return perf.OutcomeOK
}

// runStageResult runs a stage body that can either end the pull with a
// short-circuit result or fall through, under one stage span. A nil error with
// a nil result means fall-through and is recorded as OK.
func runStageResult(ctx context.Context, stage perf.StageID, body func(context.Context) (*PullResult, error)) (*PullResult, error) {
	span, spanCtx := StageSpan(ctx, stage)
	result, err := body(spanCtx)
	span.End(SpanOutcome(err), nil)
	return result, err
}
