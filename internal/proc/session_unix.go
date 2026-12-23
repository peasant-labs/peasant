//go:build unix

package proc

import (
	"os/exec"
	"syscall"
)

// OwnSession starts cmd in a session of its own, so a ctrl+c or a closed window
// in this process's terminal does not reach it.
func OwnSession(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}
