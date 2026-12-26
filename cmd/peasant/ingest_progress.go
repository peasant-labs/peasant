package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/tui/harvestprogress"
	"github.com/peasant-labs/peasant/internal/tui/ingestprogress"
	"github.com/peasant-labs/peasant/internal/tui/theme"
	"golang.org/x/term"
)

// progressProgram hosts the inline harvest Bubble Tea program.
// It uses Bubble Tea's renderer instead of hand-rolled ANSI erase/redraw logic,
// so redraws are diffed and capped. In non-TTY environments (CI, pipes) it is a
// no-op; the existing printSummary output is unaffected.
//
// Usage:
//
//	progState := ingest.NewProgressState()
//	ctx, cancel := context.WithCancel(ctx)
//	r := newProgressProgram(os.Stderr, progState, nil, cancel)
//	go r.Run(ctx)       // cancellation stays mounted until operation returns
//	pipeline.Run(ctx)
//	r.Finish(ingestprogress.FinalMsg{Outcome: ingestprogress.FinalSucceeded})
//	r.Wait()            // blocks until renderer goroutine exits
//	r.Clear()           // erase progress lines before printing final summary
type progressProgram struct {
	w     io.Writer
	input io.Reader
	state *ingest.ProgressState
	anim  *animation.Animation
	isTTY bool
	// detailed draws every stage in place of the one bar.
	detailed bool
	// cfg names the theme, or leaves it to the terminal.
	cfg          *config.Config
	wg           sync.WaitGroup
	cancel       context.CancelFunc
	errMu        sync.Mutex
	err          error
	finish       chan ingestprogress.FinalMsg
	stopOnce     sync.Once
	programReady chan struct{}
	runDone      chan struct{}
	program      *tea.Program
}

type harvestPipeline interface {
	Run(context.Context) (*ingest.PipelineResult, error)
}

type harvestProgressProgram interface {
	Run(context.Context)
	Finish(ingestprogress.FinalMsg)
	Wait()
	Err() error
}

type harvestCompletionKind uint8

const (
	harvestCompletionSucceeded harvestCompletionKind = iota + 1
	harvestCompletionCanceled
	harvestCompletionFailed
)

type harvestExecution struct {
	kind   harvestCompletionKind
	result *ingest.PipelineResult
	runErr error
	ctxErr error
	// stoppedBy is the cause of the ended context, when one ended the run.
	stoppedBy error
	uiErr     error
	at        time.Time
	snapshot  map[ingest.Stage]ingest.StageProgress
}

func executeHarvest(ctx context.Context, pipeline harvestPipeline, progress *ingest.ProgressState, program harvestProgressProgram) harvestExecution {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return harvestExecution{kind: harvestCompletionCanceled, ctxErr: ctxErr, stoppedBy: context.Cause(ctx), at: time.Now(), snapshot: progress.Snapshot()}
	}
	// The caller starts the renderer before this call so pre-store work (the
	// upgrade pass, the store open) is already visible; this stage only runs the
	// pipeline and then finishes the renderer.
	result, runErr := pipeline.Run(ctx)
	completedAt := time.Now()
	ctxErr := ctx.Err()
	snapshot := progress.Snapshot()
	kind := harvestCompletionSucceeded
	finalOutcome := ingestprogress.FinalSucceeded
	if ctxErr != nil {
		kind = harvestCompletionCanceled
		finalOutcome = ingestprogress.FinalCanceled
	} else if runErr != nil {
		kind = harvestCompletionFailed
		finalOutcome = ingestprogress.FinalFailed
	}
	program.Finish(ingestprogress.FinalMsg{At: completedAt, Snapshot: snapshot, Outcome: finalOutcome})
	program.Wait()
	return harvestExecution{kind: kind, result: result, runErr: runErr, ctxErr: ctxErr, stoppedBy: context.Cause(ctx), uiErr: program.Err(), at: completedAt, snapshot: snapshot}
}

const progressProgramFPS = 24

// newProgressProgram creates a tick-based program that reads from state and writes to w.
// TTY detection is performed on w if it is an *os.File; otherwise rendering
// is disabled (no-op mode for pipes/CI).
func newProgressProgram(w io.Writer, state *ingest.ProgressState, anim *animation.Animation, cancel ...context.CancelFunc) *progressProgram {
	isTTY := false
	var input io.Reader
	if f, ok := w.(*os.File); ok {
		isTTY = term.IsTerminal(int(f.Fd()))
	}
	if isTTY && term.IsTerminal(int(os.Stdin.Fd())) {
		// Bubble Tea's renderer can ask the terminal about supported modes. Reading
		// stdin lets it consume those replies instead of leaking them back to the
		// shell after harvest exits. Ctrl+C cancels the pipeline from raw mode.
		input = os.Stdin
	}
	r := &progressProgram{
		w:            w,
		input:        input,
		state:        state,
		anim:         anim,
		isTTY:        isTTY,
		finish:       make(chan ingestprogress.FinalMsg, 1),
		programReady: make(chan struct{}),
		runDone:      make(chan struct{}),
	}
	if len(cancel) > 0 {
		r.cancel = cancel[0]
	}
	// Add before the caller launches go r.Run(ctx) so Wait() has no race window.
	r.wg.Add(1)
	return r
}

// Run starts a small Bubble Tea program that reads a snapshot from state at a
// capped frame rate. Call as a goroutine; wg.Add(1) is called by
// newProgressProgram so Wait() is safe to call immediately after go r.Run(ctx)
// without a startup race.
func (r *progressProgram) Run(ctx context.Context) {
	defer r.wg.Done()
	defer close(r.runDone)
	if ctx == nil {
		ctx = context.Background()
	}
	if !r.isTTY {
		// Operation cancellation is not renderer completion, even without a TTY.
		<-r.finish
		return
	}
	program := tea.NewProgram(
		r.themedModel(ctx, time.Now()),
		tea.WithOutput(r.w),
		tea.WithInput(r.input),
		tea.WithFPS(progressProgramFPS),
		tea.WithoutSignalHandler(),
	)
	r.program = program
	close(r.programReady)
	finished := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		operationDone := ctx.Done()
		for {
			select {
			case <-operationDone:
				program.Send(harvestprogress.CancelMsg{})
				operationDone = nil
			case final := <-r.finish:
				program.Send(final)
				return
			case <-finished:
				return
			}
		}
	}()
	_, err := program.Run()
	close(finished)
	<-watcherDone
	if err != nil {
		r.errMu.Lock()
		r.err = err
		r.errMu.Unlock()
		if r.cancel != nil {
			r.cancel()
		}
		fmt.Fprintf(r.w, "warning: harvest progress renderer failed: %v\n", err)
	}
}

// Write inserts a line above the live progress block. When no terminal
// renderer is mounted, the original writer keeps the plain streaming path.
// Send stops waiting when Bubble Tea exits, so a failed renderer cannot hold
// the harvest or its store lock.
func (r *progressProgram) Write(p []byte) (int, error) {
	if !r.isTTY {
		return r.w.Write(p)
	}
	select {
	case <-r.programReady:
		r.program.Send(tea.Printf("%s", string(p))())
	case <-r.runDone:
	}
	return len(p), nil
}

// themedModel is the model in the theme for this terminal. The terminal can be
// asked only when this program also reads its input.
func (r *progressProgram) themedModel(ctx context.Context, startedAt time.Time) tea.Model {
	asks := r.input != nil && !dumbTerminal()
	model := themedModel(r.cfg, asks, func(th theme.Theme) tea.Model { return r.newModel(ctx, startedAt, th) })
	if _, chosen := chosenTheme(r.cfg); chosen || asks {
		return model
	}
	return unaskedModel{model}
}

func (r *progressProgram) newModel(ctx context.Context, startedAt time.Time, th theme.Theme) harvestprogress.Model {
	return harvestprogress.New(harvestprogress.Options{Progress: r.state, Theme: th, Animation: r.anim, StartedAt: startedAt, Cancel: r.cancel, ContextErr: ctx.Err, Detailed: r.detailed})
}

// Finish publishes the command-owned final outcome. Cancellation alone must not
// unmount progress while the pipeline is still unwinding.
func (r *progressProgram) Finish(final ingestprogress.FinalMsg) {
	r.stopOnce.Do(func() { r.finish <- final })
}

// Wait blocks until Run has returned.
func (r *progressProgram) Wait() { r.wg.Wait() }

func (r *progressProgram) Err() error {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	return r.err
}

// IsTTY reports whether the renderer is writing to an interactive terminal.
// When false, rendering is a no-op and log suppression is not needed.
func (r *progressProgram) IsTTY() bool { return r.isTTY }

// Clear is retained for the command path. Bubble Tea clears the rendered block
// when the model returns a blank view during shutdown, so no extra ANSI erase is
// necessary here.
func (r *progressProgram) Clear() {}

var _ harvestPipeline = (*ingest.Pipeline)(nil)
var _ harvestProgressProgram = (*progressProgram)(nil)
var _ io.Writer = (*progressProgram)(nil)
