//go:build unix

package proc

import (
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// TestOwnSessionLeavesTheTerminalsSession keeps a browser this process started
// out of reach of the ctrl+c that stops this process.
func TestOwnSessionLeavesTheTerminalsSession(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("cat")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	OwnSession(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = cmd.Wait() })
	if session, err := unix.Getsid(cmd.Process.Pid); err != nil || session != cmd.Process.Pid {
		t.Fatalf("session = (%d, %v), want its own, %d", session, err, cmd.Process.Pid)
	}
}
