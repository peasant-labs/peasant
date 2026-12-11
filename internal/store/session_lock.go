package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/peasant-labs/schema"
)

// SessionLocker acquires ONE per-session OS advisory lock from the shared
// owned-artifact lock namespace. Readers take the shared lock and hold it for
// the entire snapshot callback; activation and cleanup take the exclusive lock.
// The lock is process-wide and cross-process: the same underlying file
// description semantics that serialize two Peasant processes serialize two
// goroutines that open the file independently.
type SessionLocker interface {
	// LockShared waits for a shared session lock and returns its release.
	LockShared(context.Context, schema.SessionID) (func() error, error)
	// LockExclusive waits for an exclusive session lock and returns its release.
	LockExclusive(context.Context, schema.SessionID) (func() error, error)
}

// fileSessionLocker is the production lock implementation. Its lock directory
// is root-confined through os.Root: the file is derived from the validated
// session identifier alone, so no captured path can escape the namespace. No
// diagnostic exposes a private filesystem path.
type fileSessionLocker struct {
	root string
}

// NewFileSessionLocker opens the per-session lock namespace rooted at root.
// root is the same owned-artifact root the generation files live under. The
// lock directory itself is created on the first lock, so a run that takes no
// session lock leaves no extra directory in the owned-artifact tree a reader or
// publisher walks.
func NewFileSessionLocker(root string) (SessionLocker, error) {
	if root == "" {
		return nil, fmt.Errorf("store: session lock root is empty in NewFileSessionLocker; readers and activation cannot serialize; configure the owned-artifact root")
	}
	osRoot, err := os.OpenRoot(root)
	if err != nil {
		// The root may not exist yet; create it on the host then confine.
		if mkErr := os.MkdirAll(root, 0o700); mkErr != nil {
			return nil, fmt.Errorf("store: create owned-artifact root in NewFileSessionLocker: %s; no lock was taken; fix filesystem access and retry", sanitizeFSError(mkErr))
		}
		osRoot, err = os.OpenRoot(root)
		if err != nil {
			return nil, fmt.Errorf("store: open owned-artifact root in NewFileSessionLocker: %s; no lock was taken; fix filesystem access and retry", sanitizeFSError(err))
		}
	}
	defer osRoot.Close()
	return &fileSessionLocker{root: root}, nil
}

func (l *fileSessionLocker) LockShared(ctx context.Context, id schema.SessionID) (func() error, error) {
	return l.lock(ctx, id, lockShared, "shared")
}

func (l *fileSessionLocker) LockExclusive(ctx context.Context, id schema.SessionID) (func() error, error) {
	return l.lock(ctx, id, lockExclusive, "exclusive")
}

func (l *fileSessionLocker) lock(ctx context.Context, id schema.SessionID, mode int, label string) (func() error, error) {
	if _, err := schema.NewSessionID(string(id)); err != nil {
		return nil, fmt.Errorf("store: %s session lock in fileSessionLocker for invalid session: %w; no lock was taken; supply a canonical session identifier", label, err)
	}
	if !filepath.IsLocal(string(id)) {
		return nil, fmt.Errorf("store: %s session lock in fileSessionLocker for unconfined session; no lock was taken; supply a canonical session identifier", label)
	}
	osRoot, err := os.OpenRoot(l.root)
	if err != nil {
		return nil, fmt.Errorf("store: open owned-artifact root in fileSessionLocker for %s lock: %s; no lock was taken; fix filesystem access and retry", label, sanitizeFSError(err))
	}
	// The lock file lives at the confined relative path locks/<session>.lock.
	// os.Root refuses a namespace escape before the file is created.
	file, err := openSessionLockFile(osRoot, filepath.Join("locks", string(id)+".lock"))
	_ = osRoot.Close()
	if err != nil {
		return nil, fmt.Errorf("store: open %s session lock in fileSessionLocker: %s; no lock was taken; fix filesystem access and retry", label, sanitizeFSError(err))
	}
	if err := acquireFlock(ctx, file.Fd(), mode); err != nil {
		_ = file.Close()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("store: acquire %s session lock in fileSessionLocker for session %s: %w; no lock was taken; retry with a live context after the holder releases", label, id, err)
		}
		return nil, fmt.Errorf("store: acquire %s session lock in fileSessionLocker for session %s: %s; no lock was taken; fix filesystem access and retry", label, id, sanitizeFSError(err))
	}
	release := func() error {
		if err := flockRelease(file.Fd()); err != nil {
			_ = file.Close()
			return fmt.Errorf("store: release %s session lock in fileSessionLocker for session %s: %s; the lock was not released and the file description remains open; retry the release after fixing filesystem access", label, id, sanitizeFSError(err))
		}
		if err := file.Close(); err != nil {
			return fmt.Errorf("store: close %s session lock in fileSessionLocker for session %s: %s; the advisory lock was released but the file description may leak; retry the release after fixing filesystem access", label, id, sanitizeFSError(err))
		}
		return nil
	}
	return release, nil
}

// sessionLockOpenAttempts bounds the confined create-or-open of one lock file.
// An O_CREATE open reports "no such file or directory" for two transient
// reasons, and each needs one more attempt:
//
//   - the lock namespace directory does not exist yet (first use), and
//   - on macOS, another opener created the same new lock file at the same
//     moment: an openat with O_CREATE relative to a directory descriptor, as
//     os.Root issues it, can fail with ENOENT for the opener that lost the
//     creation instead of opening the file the winner made.
//
// Three attempts cover both in sequence, and three is the most seen with 32
// first-use openers of one session. The bound of eight is deliberate headroom
// over that; it only stops an open that keeps reporting not-exist from looping
// forever.
const sessionLockOpenAttempts = 8

// sessionLockOpenSeam is the nil production hook a test sets to stand in for
// the confined open on one attempt. A non-nil error replaces that attempt's
// open result, so a lost creation race can be forced on every platform.
var sessionLockOpenSeam func(attempt int) error

// openSessionLockFile creates or opens the confined lock file rel under root.
// The lock namespace is created on first use, so no run pays for a directory
// it never locks. A not-exist failure creates the namespace under confinement
// and retries the same confined open; any other error stays a refusal.
func openSessionLockFile(root *os.Root, rel string) (*os.File, error) {
	var err error
	for attempt := range sessionLockOpenAttempts {
		err = nil
		if sessionLockOpenSeam != nil {
			err = sessionLockOpenSeam(attempt)
		}
		if err == nil {
			var file *os.File
			if file, err = root.OpenFile(rel, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
				return file, nil
			}
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if mkErr := root.MkdirAll(filepath.Dir(rel), 0o700); mkErr != nil {
			return nil, mkErr
		}
	}
	return nil, err
}

// acquireFlock retries a non-blocking flock so a cancelled context is honored
// instead of blocking forever on a held exclusive lock.
func acquireFlock(ctx context.Context, fd uintptr, mode int) error {
	for {
		err := flockAcquire(fd, mode)
		if err == nil {
			return nil
		}
		if !flockWouldBlock(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}
