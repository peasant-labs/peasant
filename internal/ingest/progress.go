package ingest

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// Stage identifies a pipeline stage for progress reporting.
type Stage string

const (
	// StageRecover covers the one-time pass that finishes writes an earlier
	// build left half-applied in the retained state directory. It runs before
	// the store opens and before every other stage. It is displayed but stays
	// unstarted on a store that carries no such state, which is every store
	// written by this build.
	StageRecover Stage = "RECOVER"
	// StageReconcile covers the reconciliation of the stored tree, which runs
	// before discovery: it visits every stored session's committed metadata and
	// repairs the ones whose stored pair and mirrored record disagree. It is a
	// displayed stage because that walk is proportional to the whole retained
	// tree, so on a large tree it is the first thing the user waits for.
	StageReconcile Stage = "RECONCILE"
	StageDiscover  Stage = "DISCOVER"
	StageDiff      Stage = "DIFF"
	StageFilter    Stage = "FILTER"
	StageExtract   Stage = "EXTRACT+WRITE"
	StageDBInsert  Stage = "DB INSERT"
	// StageContent covers the one-time full-content capture: the bounded pass
	// that stores the whole text of sessions whose stored capture is still a
	// preview. It runs after DB INSERT and before INDEX, and on an ordinary
	// harvest it stops on a byte budget, continuing on the next run.
	StageContent  Stage = "CONTENT"
	StageIndex    Stage = "INDEX"
	StageCompute  Stage = "COMPUTE"
	StageAnnotate Stage = "ANNOTATE"
	StageCleanup  Stage = "CLEANUP"
	StageReport   Stage = "REPORT"
)

// StageOrder is the canonical display order of pipeline stages.
var StageOrder = []Stage{
	StageRecover,
	StageReconcile,
	StageDiscover,
	StageDiff,
	StageFilter,
	StageExtract,
	StageDBInsert,
	StageContent,
	StageIndex,
	StageCompute,
	StageAnnotate,
	StageCleanup,
	StageReport,
}

func (s Stage) String() string { return string(s) }

// NewStage validates a raw stage name at a write boundary. It refuses a name
// this build does not define, so a stored stage row always names a real stage.
func NewStage(raw string) (Stage, error) {
	stage := Stage(raw)
	if stage == StageRecover || slices.Contains(IndexProfileStageOrder, stage) {
		return stage, nil
	}
	return "", fmt.Errorf("ingest: validate pipeline stage %q before storing a run profile: this build defines no such stage; no stage row was written; use one of the stages in ingest.IndexProfileStageOrder", raw)
}

// EventKind classifies a ProgressEvent.
type EventKind int

const (
	// KindStart marks the beginning of a stage. Total is the expected item count
	// (0 if unknown at start time).
	KindStart EventKind = iota
	// KindAdvance marks incremental progress within a stage. Delta is the
	// number of items completed since the previous advance; the store adds it
	// to the stage's cumulative Done.
	KindAdvance
	// KindEnd marks the completion of a stage. Done equals Total on success;
	// Err is non-nil if the stage finished with a fatal error.
	KindEnd
	// KindCandidates records the extract work list before extraction begins.
	// Total is a candidate count, not a count of confirmed refreshes; zero is
	// a known empty list. It is not a total of all later index maintenance.
	KindCandidates
)

// ProgressEvent carries a single progress update from the pipeline.
type ProgressEvent struct {
	Kind  EventKind
	Stage Stage
	// Total is the expected number of items for this stage.
	// For KindStart it is the initial estimate; for KindEnd it is the final count.
	// 0 means unknown / not applicable.
	Total int
	// Delta is the number of items completed since the previous advance. The
	// store adds it to the stage's cumulative Done; it is never assigned, so
	// the count cannot move backwards when workers finish out of order. It
	// applies to KindAdvance only.
	Delta int
	// Done is the cumulative count. KindEnd assigns it as the authoritative
	// final value (the full count on success, the reached count on error).
	// KindAdvance ignores it; a KindAdvance caller adds through Delta instead.
	Done int
	// BytesTotal is known only when every item has a measured size.
	// BytesDelta adds the size of a completed item on KindAdvance.
	BytesTotal int64
	BytesDelta int64
	// Err is non-nil only on KindEnd when the stage encountered a fatal error.
	Err error
	// Session is the session an advance of the reading stage finished.
	Session SessionID
	// reads is the grouped work list the reading stage starts with, if any.
	reads *readPlan
}

// StageProgress holds the mutable state for a single pipeline stage.
type StageProgress struct {
	Total           int
	Done            int
	BytesTotal      int64
	BytesDone       int64
	Started         bool
	Ended           bool
	HasErr          bool
	CandidateCount  int  `json:"-"`
	CandidatesKnown bool `json:"-"`
}

// WriteLaneProgress is a point-in-time view of the instrumented writer lane.
// Elapsed starts at the pipeline run's start and Busy includes its active job.
type WriteLaneProgress struct {
	Queued  int
	Busy    time.Duration
	Elapsed time.Duration
}

// ProgressState is a concurrent-safe aggregation of per-stage progress.
// The pipeline writes via Update; the renderer reads via Snapshot at its own
// tick rate, coalescing any number of intermediate events with zero drops.
type ProgressState struct {
	mu     sync.RWMutex
	stages map[Stage]*StageProgress
	// waiting is why the run has not started yet, such as waiting for
	// another harvest's lock; empty when the run is not waiting.
	waiting string
	lane    *writeLaneRecorder
	// groups is how the caller wants reads grouped; reads is the current run's
	// sessions in those groups, once it has found them.
	groups *ReadGroups
	reads  *readPlan
}

func (ps *ProgressState) setWriteLane(lane *writeLaneRecorder) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.lane = lane
}

// WriteLaneSnapshot returns false until this run has an instrumented lane.
// A missing recorder is unknown, not an idle lane.
func (ps *ProgressState) WriteLaneSnapshot() (WriteLaneProgress, bool) {
	ps.mu.RLock()
	lane := ps.lane
	ps.mu.RUnlock()
	if lane == nil {
		return WriteLaneProgress{}, false
	}
	return lane.progressAt(time.Now()), true
}

// SetWaiting records why the run is waiting before its first stage; an empty
// reason clears it. Safe for concurrent callers.
func (ps *ProgressState) SetWaiting(reason string) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.waiting = reason
}

// Waiting returns the reason the run is waiting, or "" when it is not.
func (ps *ProgressState) Waiting() string {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.waiting
}

// NewProgressState creates a ProgressState pre-populated with all pipeline stages.
func NewProgressState() *ProgressState {
	ps := &ProgressState{stages: make(map[Stage]*StageProgress, len(StageOrder))}
	for _, s := range StageOrder {
		ps.stages[s] = &StageProgress{}
	}
	return ps
}

// Update applies a ProgressEvent to the state. Safe for concurrent callers.
func (ps *ProgressState) Update(ev ProgressEvent) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	sp, ok := ps.stages[ev.Stage]
	if !ok {
		return
	}
	switch ev.Kind {
	case KindCandidates:
		if ev.Stage == StageExtract && ev.Total >= 0 {
			sp.CandidateCount = ev.Total
			sp.CandidatesKnown = true
		}
	case KindStart:
		if ev.Stage == StageExtract {
			ps.reads = ev.reads
		}
		sp.Total = ev.Total
		sp.Done = 0
		sp.BytesTotal = ev.BytesTotal
		sp.BytesDone = 0
		sp.Started = true
		sp.Ended = false
		sp.HasErr = false
	case KindAdvance:
		sp.Started = true
		if ev.BytesTotal > 0 && sp.BytesTotal == 0 {
			sp.BytesTotal = ev.BytesTotal
		}
		// The store owns the cumulative count: a worker adds the items it
		// finished, so completion order cannot move Done backwards.
		if ev.Delta > 0 {
			sp.Done += ev.Delta
		}
		if ev.Stage == StageExtract {
			ps.reads.advance(ev.Session, ev.Delta)
		}
		if sp.BytesTotal > 0 && ev.BytesDelta > 0 {
			sp.BytesDone += min(ev.BytesDelta, sp.BytesTotal-sp.BytesDone)
		}
		if ev.Total > sp.Total {
			sp.Total = ev.Total
		}
	case KindEnd:
		sp.Started = true
		sp.Done = ev.Done
		if ev.Total > 0 {
			sp.Total = ev.Total
		}
		sp.Ended = true
		sp.HasErr = ev.Err != nil
	}
}

// Reset clears every stage for a new local-ingest attempt while preserving the
// same concurrent-safe pull source. It never replaces the ProgressState pointer
// held by pipeline and renderer, so retry wiring cannot accidentally observe a
// stale source from the prior attempt.
func (ps *ProgressState) Reset() {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for _, stage := range StageOrder {
		ps.stages[stage] = &StageProgress{}
	}
	ps.waiting = ""
	ps.lane = nil
	ps.reads = nil
}

// Snapshot returns a point-in-time copy of all stage progress. Safe for concurrent callers.
func (ps *ProgressState) Snapshot() map[Stage]StageProgress {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.snapshotLocked()
}

func (ps *ProgressState) snapshotLocked() map[Stage]StageProgress {
	snap := make(map[Stage]StageProgress, len(ps.stages))
	for k, v := range ps.stages {
		snap[k] = *v
	}
	return snap
}

// emitProgress applies a ProgressEvent to ps. If ps is nil, it is a no-op.
func emitProgress(ps *ProgressState, ev ProgressEvent) {
	if ps == nil {
		return
	}
	ps.Update(ev)
}

// emitAdvance reports that delta items finished in stage. The store adds delta
// to the stage's cumulative Done, so workers that finish out of order can never
// move the count backwards. total raises the stage's expected count when it is
// larger than the recorded one; 0 leaves it unchanged. Call sites read as
// additions and cannot pass an absolute count by mistake.
func emitAdvance(ps *ProgressState, stage Stage, delta, total int) {
	if ps == nil {
		return
	}
	ps.Update(ProgressEvent{Kind: KindAdvance, Stage: stage, Delta: delta, Total: total})
}

// pipelineDiscoveryProgress accumulates source-file counts across the adapters
// that can report them. Discovery visits adapters sequentially; each newly
// enumerated harness raises the known total without restarting the stage or
// discarding earlier advances.
type pipelineDiscoveryProgress struct {
	mu       sync.Mutex
	state    *ProgressState
	done     int
	total    int
	reported bool
}

var _ DiscoveryProgress = (*pipelineDiscoveryProgress)(nil)

func (p *pipelineDiscoveryProgress) DiscoveryTotal(_ Harness, total int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.total += total
	if !p.reported {
		// The stage began before enumeration, with no known total. Its first
		// source count starts the measured work before any source advances.
		p.reported = true
		emitProgress(p.state, ProgressEvent{Kind: KindStart, Stage: StageDiscover, Total: p.total})
		return
	}
	emitAdvance(p.state, StageDiscover, 0, p.total)
}

// DiscoveryAdvance counts finished sources. The harvest display shows source
// counts only, so the step's re-read count is not used here.
func (p *pipelineDiscoveryProgress) DiscoveryAdvance(_ Harness, step DiscoveryStep) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done += step.Sources
	emitAdvance(p.state, StageDiscover, step.Sources, p.total)
}
