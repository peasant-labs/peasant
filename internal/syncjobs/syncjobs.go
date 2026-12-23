// Package syncjobs knows the publishes and privacy checks that run in this
// server now, how far each one is, and how to stop one. Jobs live in memory and
// end with the server; what a finished publish did is in the store.
package syncjobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/peasant-labs/schema"
)

var (
	// ErrStopped is the answer to work that asks to go on after its job was
	// stopped.
	ErrStopped = errors.New("stopped on this computer")
	// ErrPushRunning refuses a push that names a session already publishing.
	ErrPushRunning = errors.New("a session of this push is already being published")
	// ErrNotFound is a stop for a session nothing runs for.
	ErrNotFound = errors.New("nothing is running for this session")
	// ErrClosed refuses a push on a server that is shutting down.
	ErrClosed = errors.New("the peasant server is shutting down")
)

// Registry is the running jobs of one server.
type Registry struct {
	mu     sync.Mutex
	jobs   []*Job // oldest first
	closed bool

	abandoned context.Context
	abandon   context.CancelFunc
}

func NewRegistry() *Registry {
	ctx, cancel := context.WithCancel(context.Background())
	return &Registry{abandoned: ctx, abandon: cancel}
}

// Detach returns ctx without its end, so the work of a publish goes on when the
// page that asked for it goes. It ends when the registry is abandoned. The
// release function frees it.
func (r *Registry) Detach(ctx context.Context) (context.Context, context.CancelFunc) {
	if r == nil {
		return ctx, func() {}
	}
	detached, cancel := context.WithCancel(context.WithoutCancel(ctx))
	unhook := context.AfterFunc(r.abandoned, cancel)
	return detached, func() { unhook(); cancel() }
}

// Close stops every job, as Stop does, and refuses new ones. It does not wait.
func (r *Registry) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for _, job := range slices.Clone(r.jobs) {
		job.stop()
	}
}

// Abandon ends also the work that Close left to finish, such as a publish that
// waits for Village's answer.
func (r *Registry) Abandon() {
	if r == nil {
		return
	}
	r.Close()
	r.abandon()
}

// Push is the jobs of one publish, one per session. A nil Push is a run nobody
// lists or stops, such as a push from the terminal.
type Push struct {
	registry *Registry
	jobs     map[string]*Job
}

// StartPush lists every named session as waiting. When one of them is already
// being published nothing starts, and the error is ErrPushRunning.
func (r *Registry) StartPush(sessionIDs []string, collectives *schema.SyncPushCollectives) (*Push, error) {
	if r == nil {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrClosed
	}
	for _, job := range r.jobs {
		if !job.checks() && slices.Contains(sessionIDs, job.sessionID) {
			return nil, fmt.Errorf("%w: %s", ErrPushRunning, job.sessionID)
		}
	}
	if collectives != nil && len(collectives.Add) == 0 && len(collectives.Remove) == 0 {
		collectives = nil
	}
	push := &Push{registry: r, jobs: make(map[string]*Job, len(sessionIDs))}
	for _, id := range sessionIDs {
		if push.jobs[id] == nil {
			push.jobs[id] = r.add(id, schema.SyncJobStepWaiting, collectives)
		}
	}
	return push, nil
}

// StartCheck lists a privacy check of one session.
func (r *Registry) StartCheck(sessionID string) *Job {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	job := r.add(sessionID, schema.SyncJobStepChecking, nil)
	if r.closed {
		job.stop()
	}
	return job
}

func (r *Registry) add(sessionID string, step schema.SyncJobStep, collectives *schema.SyncPushCollectives) *Job {
	job := &Job{registry: r, sessionID: sessionID, step: step, collectives: collectives, ended: make(chan struct{})}
	r.jobs = append(r.jobs, job)
	return job
}

// List is every running job, oldest first, one row per session. A publish is
// listed instead of a check of the same session.
func (r *Registry) List() schema.SyncJobsResponse {
	response := schema.SyncJobsResponse{Jobs: []schema.SyncJob{}}
	if r == nil {
		return response
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := map[string]int{}
	for _, job := range r.jobs {
		at, listed := rows[job.sessionID]
		switch {
		case !listed:
			rows[job.sessionID] = len(response.Jobs)
			response.Jobs = append(response.Jobs, job.row())
		case !job.checks():
			response.Jobs[at] = job.row()
		}
	}
	return response
}

// Stop stops what runs for the session and returns when it has ended. Work that
// has not sent everything ends at once and sends nothing more. After that, the
// answer in flight is waited for and saved, and no further step starts.
func (r *Registry) Stop(ctx context.Context, sessionID string) error {
	if r == nil {
		return ErrNotFound
	}
	r.mu.Lock()
	var stopped []*Job
	for _, job := range slices.Clone(r.jobs) {
		if job.sessionID == sessionID {
			stopped = append(stopped, job)
			job.stop()
		}
	}
	r.mu.Unlock()
	if len(stopped) == 0 {
		return ErrNotFound
	}
	for _, job := range stopped {
		select {
		case <-job.ended:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Session is the job of one session of the publish, or nil when it has none.
func (p *Push) Session(id string) *Job {
	if p == nil {
		return nil
	}
	return p.jobs[id]
}

// End ends every job of the publish that has not ended yet.
func (p *Push) End() {
	if p == nil {
		return
	}
	for _, job := range p.jobs {
		job.End()
	}
}

// Job is the running work of one session. The registry's lock guards it, so a
// stop and the last bytes of an upload have an order: either the stop comes
// first and those bytes never leave, or they are gone and the stop waits for
// Village's answer. Every method accepts a nil Job and then allows everything.
type Job struct {
	registry    *Registry
	sessionID   string
	step        schema.SyncJobStep
	bytes       *schema.SyncJobBytes
	collectives *schema.SyncPushCollectives

	ended chan struct{}

	stopped bool
	// interrupted is that the work must not wait for anything any more, and
	// interrupt is how it learns that. A stop interrupts all work but the wait
	// for an answer of Village.
	interrupted bool
	interrupt   context.CancelCauseFunc
	// arrived is that one try sent what makes Village publish. Village may hold
	// the content from then on, whether or not it answered.
	arrived bool
	// sharing is that the collective steps started.
	sharing bool
}

func (j *Job) checks() bool { return j.step == schema.SyncJobStepChecking }

func (j *Job) row() schema.SyncJob {
	row := schema.SyncJob{SessionID: j.sessionID, Step: j.step, Collectives: j.collectives}
	if j.bytes != nil {
		bytes := *j.bytes
		row.Bytes = &bytes
	}
	return row
}

// stop runs under the registry's lock.
func (j *Job) stop() {
	j.stopped = true
	switch j.step {
	case schema.SyncJobStepConfirming:
		return
	case schema.SyncJobStepSharing:
		if !j.sharing {
			j.end()
		}
		return
	}
	j.interrupted = true
	if j.interrupt != nil {
		j.interrupt(ErrStopped)
	}
	if !j.arrived {
		j.end()
	}
}

// end runs under the registry's lock.
func (j *Job) end() {
	select {
	case <-j.ended:
		return
	default:
	}
	j.registry.jobs = slices.DeleteFunc(j.registry.jobs, func(other *Job) bool { return other == j })
	close(j.ended)
}

// goOn moves the job unless it was stopped or has ended.
func (j *Job) goOn(move func()) error {
	if j == nil {
		return nil
	}
	j.registry.mu.Lock()
	defer j.registry.mu.Unlock()
	if j.stopped {
		return ErrStopped
	}
	move()
	return nil
}

// Bind returns parent, canceled also when the job is stopped before everything
// was sent. The release function frees it.
func (j *Job) Bind(parent context.Context) (context.Context, context.CancelFunc) {
	if j == nil {
		return parent, func() {}
	}
	ctx, cancel := context.WithCancelCause(parent)
	j.registry.mu.Lock()
	defer j.registry.mu.Unlock()
	j.interrupt = cancel
	if j.interrupted {
		cancel(ErrStopped)
	}
	return ctx, func() { cancel(nil) }
}

// Prepare says the session's turn came.
func (j *Job) Prepare() error {
	return j.goOn(func() { j.step = schema.SyncJobStepPreparing })
}

// UploadStarts says the sending of total bytes starts from zero, in parts of
// part bytes, or as one request when part is zero.
func (j *Job) UploadStarts(total, part int64) error {
	return j.goOn(func() {
		j.step = schema.SyncJobStepUploading
		j.bytes = nil
		if total > 0 {
			j.bytes = &schema.SyncJobBytes{Total: total, Part: part}
		}
	})
}

// UploadSends asks to send the bytes up to done. The bytes leave only when it
// returns nil.
func (j *Job) UploadSends(done int64) error {
	return j.goOn(func() {
		if j.bytes != nil {
			j.bytes.Done = min(done, j.bytes.Total)
		}
	})
}

// UploadPublishes asks to send what makes Village publish. Village may hold the
// content from then on.
func (j *Job) UploadPublishes() error {
	return j.goOn(func() { j.step, j.bytes, j.arrived = schema.SyncJobStepConfirming, nil, true })
}

// UploadRests says a try failed and the next one waits for its turn. Only the
// kept bytes still count.
func (j *Job) UploadRests(kept int64) error {
	return j.goOn(func() {
		j.step = schema.SyncJobStepUploading
		if kept == 0 || j.bytes == nil {
			j.bytes = nil
			return
		}
		j.bytes.Done = min(kept, j.bytes.Total)
	})
}

// Settle says the session's content is dealt with, and whether Village holds it. A
// publish that changes no collective ends here. When the content did not get
// there, the collective steps still have their turn, so the job waits for it.
func (j *Job) Settle(online bool) {
	if j == nil {
		return
	}
	j.registry.mu.Lock()
	defer j.registry.mu.Unlock()
	if j.stopped || j.collectives == nil {
		j.end()
		return
	}
	j.step, j.bytes = schema.SyncJobStepWaiting, nil
	if online {
		j.step = schema.SyncJobStepSharing
	}
}

// Share says the collective steps start.
func (j *Job) Share() error {
	return j.goOn(func() {
		j.step, j.bytes, j.sharing = schema.SyncJobStepSharing, nil, true
	})
}

// Next asks to run one more collective step.
func (j *Job) Next() error { return j.goOn(func() {}) }

// Cover says how many of a check's bytes its finished passes covered.
func (j *Job) Cover(done, total int64) {
	_ = j.goOn(func() {
		if total > 0 {
			j.bytes = &schema.SyncJobBytes{Done: min(done, total), Total: total}
		}
	})
}

// End takes the job off the list.
func (j *Job) End() {
	if j == nil {
		return
	}
	j.registry.mu.Lock()
	defer j.registry.mu.Unlock()
	j.end()
}

// Stopped reports whether somebody stopped the job.
func (j *Job) Stopped() bool {
	if j == nil {
		return false
	}
	j.registry.mu.Lock()
	defer j.registry.mu.Unlock()
	return j.stopped
}

// Arrived reports whether one try sent what makes Village publish, so Village
// may hold the content even without an answer.
func (j *Job) Arrived() bool {
	if j == nil {
		return false
	}
	j.registry.mu.Lock()
	defer j.registry.mu.Unlock()
	return j.arrived
}
