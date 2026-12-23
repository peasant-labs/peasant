//go:build windows

package harnesscheck

import (
	"os/exec"
	"time"
)

func configureCanaryProcess(command *exec.Cmd) {
	command.WaitDelay = 2 * time.Second
}
