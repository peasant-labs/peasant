package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peasant-labs/schema"
)

const (
	sessionLockHelperEnv  = "PEASANT_SESSION_LOCK_HELPER"
	sessionLockRootEnv    = "PEASANT_SESSION_LOCK_ROOT"
	sessionLockIDEnv      = "PEASANT_SESSION_LOCK_ID"
	sessionLockReadyEnv   = "PEASANT_SESSION_LOCK_READY"
	sessionLockReleaseEnv = "PEASANT_SESSION_LOCK_RELEASE"
)

// TestSessionLockAcrossProcesses proves the per-session OS advisory lock
// serializes two REAL processes: a child holds the exclusive lock, the parent's
// exclusive acquisition is refused by context until the child releases, and the
// parent then acquires it. Cross-process safety is part of the reader protocol,
// not only a Go race test.
func TestSessionLockAcrossProcesses(t *testing.T) {
	if os.Getenv(sessionLockHelperEnv) == "1" {
		runSessionLockHelper(t)
		return
	}

	dir := t.TempDir()
	root := filepath.Join(dir, "artifacts")
	ready := filepath.Join(dir, "ready")
	releaseFile := filepath.Join(dir, "release")
	sid := "44444444-4444-4444-8444-444444444444"
	id, err := schema.NewSessionID(sid)
	if err != nil {
		t.Fatal(err)
	}
	locker, err := NewFileSessionLocker(root)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSessionLockAcrossProcesses$")
	cmd.Env = append(os.Environ(),
		sessionLockHelperEnv+"=1",
		sessionLockRootEnv+"="+root,
		sessionLockIDEnv+"="+sid,
		sessionLockReadyEnv+"="+ready,
		sessionLockReleaseEnv+"="+releaseFile,
	)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.WriteFile(releaseFile, []byte("release"), 0o600)
		_ = cmd.Wait()
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child process did not acquire the session lock")
		}
		time.Sleep(5 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if _, err := locker.LockExclusive(ctx, id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("parent acquired the lock the child held (err=%v); the OS lock is not cross-process", err)
	}

	if err := os.WriteFile(releaseFile, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child process: %v", err)
	}
	enter, cancelEnter := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelEnter()
	unlock, err := locker.LockExclusive(enter, id)
	if err != nil {
		t.Fatalf("parent could not acquire the lock after the child released it: %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
}

// TestSessionLockConcurrentFirstUse proves many lockers of one session that
// all open its lock file for the first time at the same moment each get the
// lock. That is the moment two harvests of one session race in production: the
// lock namespace and the lock file do not exist yet, so every opener can see
// "no such file or directory", first for the namespace and then, on macOS, for
// the file another opener is creating. Each round uses a fresh root so every
// round races the first use again.
func TestSessionLockConcurrentFirstUse(t *testing.T) {
	const (
		rounds  = 20
		lockers = 16
	)
	id, err := schema.NewSessionID("55555555-5555-4555-8555-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for round := range rounds {
		locker, err := NewFileSessionLocker(filepath.Join(dir, fmt.Sprint(round), "artifacts"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		start := make(chan struct{})
		errs := make(chan error, lockers)
		var wg sync.WaitGroup
		for n := range lockers {
			wg.Go(func() {
				<-start
				lock := locker.LockShared
				if n%2 == 1 {
					lock = locker.LockExclusive
				}
				release, err := lock(ctx, id)
				if err != nil {
					errs <- err
					return
				}
				errs <- release()
			})
		}
		close(start)
		wg.Wait()
		cancel()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: a first-use locker was refused: %v", round, err)
			}
		}
	}
}

// TestSessionLockRetriesLostCreationRace forces the not-exist failures a lost
// creation race produces, so the retry is proven on every platform and not
// only where the operating system reports the race. The worst case seen is one
// failure for the missing namespace followed by one for the lost creation; the
// lock must still be taken. An open that keeps reporting not-exist is refused
// after the bounded attempts instead of looping.
func TestSessionLockRetriesLostCreationRace(t *testing.T) {
	t.Cleanup(func() { sessionLockOpenSeam = nil })
	id, err := schema.NewSessionID("66666666-6666-4666-8666-666666666666")
	if err != nil {
		t.Fatal(err)
	}
	locker, err := NewFileSessionLocker(filepath.Join(t.TempDir(), "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	lost := &fs.PathError{Op: "openat", Path: "locks", Err: fs.ErrNotExist}

	sessionLockOpenSeam = func(attempt int) error {
		if attempt < 2 {
			return lost
		}
		return nil
	}
	release, err := locker.LockExclusive(t.Context(), id)
	if err != nil {
		t.Fatalf("a lost creation race after the namespace was created refused the lock: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}

	attempts := 0
	sessionLockOpenSeam = func(int) error {
		attempts++
		return lost
	}
	if _, err := locker.LockExclusive(t.Context(), id); err == nil || !strings.Contains(err.Error(), "open exclusive session lock") {
		t.Fatalf("an open that keeps reporting not-exist was not refused as an open failure: %v", err)
	}
	if attempts != sessionLockOpenAttempts {
		t.Fatalf("open attempts = %d, want the bound %d", attempts, sessionLockOpenAttempts)
	}
}

func runSessionLockHelper(t *testing.T) {
	locker, err := NewFileSessionLocker(os.Getenv(sessionLockRootEnv))
	if err != nil {
		t.Fatal(err)
	}
	id, err := schema.NewSessionID(os.Getenv(sessionLockIDEnv))
	if err != nil {
		t.Fatal(err)
	}
	release, err := locker.LockExclusive(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	if err := os.WriteFile(os.Getenv(sessionLockReadyEnv), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(os.Getenv(sessionLockReleaseEnv)); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("child timed out waiting for release")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
