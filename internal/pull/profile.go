package pull

import (
	"context"
	"fmt"

	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/store"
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

// startTranscriptSpan opens the per-transcript container span and returns the
// span together with a context whose parent is that span, so every stage span
// opened below groups under one transcript. With recording off the context is
// returned unchanged.
func startTranscriptSpan(ctx context.Context, id schema.TranscriptID) (perf.Span, context.Context) {
	rec := perf.RecorderFromContext(ctx)
	if !rec.Enabled() {
		return perf.Nop{}.StartSpan(perf.StagePullTranscript, nil), ctx
	}
	span := rec.StartSpan(perf.StagePullTranscript, perf.Attributes{
		perf.AttrSafeSubjectID: "transcript:" + id.String(),
	})
	return span, perf.ContextWithParentSpan(ctx, span.ID())
}

// startStageSpan opens one stage span as a child of the context's current
// parent and returns the span and a context re-rooted to the stage, so nested
// stage spans (INSTALL over RECOVER over DB-TX) keep their ancestry.
func startStageSpan(ctx context.Context, stage perf.StageID) (perf.Span, context.Context) {
	rec := perf.RecorderFromContext(ctx)
	if !rec.Enabled() {
		return perf.Nop{}.StartSpan(stage, nil), ctx
	}
	span := rec.StartChildSpan(stage, perf.ParentSpanFromContext(ctx), nil)
	return span, perf.ContextWithParentSpan(ctx, span.ID())
}

// countFsync records one durability barrier (an fsync) taken on the install
// path before the barrier is actually taken, so a failed barrier is still
// counted as attempted work.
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

// countTranscripts records the typed outcome counts of a bulk pull.
func countTranscripts(ctx context.Context, pulled, upToDate, failed int64) {
	rec := perf.RecorderFromContext(ctx)
	rec.Count(perf.CounterPullTranscriptsPulled, pulled, perf.UnitCount, nil)
	rec.Count(perf.CounterPullTranscriptsUpToDate, upToDate, perf.UnitCount, nil)
	rec.Count(perf.CounterPullTranscriptsFailed, failed, perf.UnitCount, nil)
}

// spanOutcome maps a stage's error to its recorded outcome.
func spanOutcome(err error) perf.Outcome {
	if err != nil {
		return perf.OutcomeFailed
	}
	return perf.OutcomeOK
}

// runStageResult runs a stage body that can either end the pull with a
// short-circuit result or fall through, under one stage span. A nil error with
// a nil result means fall-through and is recorded as OK.
func runStageResult(ctx context.Context, stage perf.StageID, body func(context.Context) (*PullResult, error)) (*PullResult, error) {
	span, spanCtx := startStageSpan(ctx, stage)
	result, err := body(spanCtx)
	span.End(spanOutcome(err), nil)
	return result, err
}

// syncBarrier takes one durability barrier on the install path and counts it
// before the barrier runs, so a failed barrier is still counted as work the
// pull attempted.
func (p *Pipeline) syncBarrier(ctx context.Context, path string) error {
	countFsync(ctx)
	return p.syncInstall(path)
}

// commitPullTx projects one pull commit through the store in the single
// CommitPull transaction, inside the DB-TX stage span. The error wrapping is
// the install recovery prose both callers already reported.
func (p *Pipeline) commitPullTx(ctx context.Context, commit store.PullCommit, action string) error {
	span, spanCtx := startStageSpan(ctx, perf.StagePullDBTx)
	err := p.store.CommitPull(spanCtx, commit)
	span.End(spanOutcome(err), nil)
	if err != nil {
		return installError(fmt.Errorf("%s: %w", action, err))
	}
	return nil
}
