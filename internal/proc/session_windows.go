//go:build windows

package proc

import "os/exec"

// OwnSession does nothing on Windows: a program with a window is not attached
// to the console, so the console's ctrl+c does not reach it.
func OwnSession(*exec.Cmd) {}
