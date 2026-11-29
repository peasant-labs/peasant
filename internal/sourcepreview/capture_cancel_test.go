package sourcepreview

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testkit/testwait"
	"github.com/peasant-labs/schema"
)

type heldRangeFS struct {
	*ingest.OSFileSystem
	reached chan struct{}
	release chan struct{}
}

var _ ingest.FileSystem = (*heldRangeFS)(nil)
var _ ingest.RangeReadableFileSystem = (*heldRangeFS)(nil)

func (fs *heldRangeFS) ReadFileRange(path string, offset, length int64) ([]byte, error) {
	close(fs.reached)
	<-fs.release
	return fs.OSFileSystem.ReadFileRange(path, offset, length)
}

type countingIndexer struct {
	ingest.TranscriptIndexer
	calls atomic.Int32
}

var _ ingest.TranscriptIndexer = (*countingIndexer)(nil)

func (i *countingIndexer) IndexTranscriptBytes(context.Context, ingest.DiscoveredSession, []byte) ([]schema.SessionEntry, error) {
	i.calls.Add(1)
	return nil, nil
}

func TestCanceledRangeReadDoesNotParse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"user\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fs := &heldRangeFS{OSFileSystem: &ingest.OSFileSystem{}, reached: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	defer release.Do(func() { close(fs.release) })
	indexer := &countingIndexer{}
	capture := &Capture{
		reader:  &Reader{fs: fs},
		session: ingest.DiscoveredSession{SourcePath: ingest.ResolvedPath(path), TranscriptOrigin: ingest.TranscriptOriginFile},
		opts:    CaptureOptions{FirstReadBytes: 1024},
		slicer:  ingest.NewFileTranscriptSlicer(fs),
		ranged:  fs,
		indexer: indexer,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	wait := testwait.Context(t)
	go func() {
		_, err := capture.stepFileRanged(ctx)
		result <- err
	}()
	select {
	case <-fs.reached:
	case <-wait.Done():
		t.Fatal("range read did not start")
	}
	cancel()
	release.Do(func() { close(fs.release) })
	select {
	case err := <-result:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("read after cancellation returned %v, want closed", err)
		}
	case <-wait.Done():
		t.Fatal("range read did not finish")
	}
	if indexer.calls.Load() != 0 || len(capture.loaded) != 0 {
		t.Fatal("a cancelled range read was retained or parsed")
	}
}

func TestCloseWaitsForClearAfterWatcherClose(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	lines := strings.Join([]string{
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"one"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"reply one"}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a1","timestamp":"2026-01-01T00:00:02Z","message":{"role":"user","content":"two"}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"2026-01-01T00:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"reply two"}]}}`,
		`{"type":"user","uuid":"u3","parentUuid":"a2","timestamp":"2026-01-01T00:00:04Z","message":{"role":"user","content":"three"}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"u3","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"reply three"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	listing := onboarding.SessionListing{
		SessionID: "11111111-2222-4333-8444-555555555555",
		Harness:   string(ingest.HarnessClaudeCode),
		Source: onboarding.SessionSource{
			Path:   path,
			Root:   dir,
			Origin: onboarding.SessionSourceOriginFile,
		},
	}
	ownerCtx, ownerCancel := context.WithCancel(context.Background())
	defer ownerCancel()
	reader := NewReader(&ingest.OSFileSystem{}, []onboarding.SessionListing{listing})
	capture, page, err := reader.Open(ownerCtx, listing.SessionID, CaptureOptions{FirstReadBytes: 600, SliceReadBytes: 200})
	if err != nil {
		t.Fatalf("open capture: %v", err)
	}
	defer capture.Close()
	if page.Continuation != ContinuationMore {
		t.Fatalf("continuation = %s, want %s", page.Continuation, ContinuationMore)
	}
	if capture.RetainedBytes() <= 0 {
		t.Fatalf("retained bytes = %d, want > 0", capture.RetainedBytes())
	}

	waiting := make(chan struct{}, 2)
	capture.onCloseLock = func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}

	wait := testwait.Context(t)
	capture.mu.Lock()
	var unlockOnce sync.Once
	unlock := func() { unlockOnce.Do(capture.mu.Unlock) }
	defer unlock()

	// Cancel the owner context so the AfterFunc watcher runs Close, wins the
	// closed swap, cancels capture.ctx, and blocks on capture.mu before clearing.
	ownerCancel()
	select {
	case <-capture.ctx.Done():
	case <-wait.Done():
		t.Fatal("watcher Close did not cancel capture.ctx")
	}
	testwait.Receive(t, waiting, "watcher Close to reach capture.mu.Lock")
	if capture.RetainedBytes() == 0 {
		t.Fatal("capture cleared while capture.mu was held")
	}

	// Start a second, direct Close while the watcher Close is blocked on mu.
	directDone := make(chan struct{})
	var retainedAtReturn atomic.Int64
	go func() {
		capture.Close()
		retainedAtReturn.Store(capture.RetainedBytes())
		close(directDone)
	}()

	// Wait until the direct Close reaches capture.mu.Lock, or fails by returning early.
	select {
	case <-directDone:
		t.Fatalf("direct Close returned before clear while capture.mu was held (retained=%d)", retainedAtReturn.Load())
	case <-waiting:
	case <-wait.Done():
		t.Fatal("direct Close did not reach capture.mu.Lock")
	}

	// Direct Close must remain blocked on capture.mu until the clear runs.
	select {
	case <-directDone:
		t.Fatalf("direct Close returned while capture.mu was still held (retained=%d)", retainedAtReturn.Load())
	default:
	}

	unlock()
	select {
	case <-directDone:
	case <-wait.Done():
		t.Fatal("direct Close did not finish after releasing capture.mu")
	}
	if got := retainedAtReturn.Load(); got != 0 {
		t.Fatalf("RetainedBytes when direct Close returned = %d, want 0", got)
	}
	if got := capture.RetainedBytes(); got != 0 {
		t.Fatalf("RetainedBytes after Close = %d, want 0", got)
	}
}
