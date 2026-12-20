//go:build unix

package harnesscheck

import (
	"os/exec"
	"syscall"
	"time"
)

// configureCanaryProcess runs the canary script in its own process group and
// cancels the whole group, so npm/node/harness children stop with the script
// and cannot keep spending model calls or holding the output pipe.
func configureCanaryProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		return syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	}
	command.WaitDelay = 2 * time.Second
}
