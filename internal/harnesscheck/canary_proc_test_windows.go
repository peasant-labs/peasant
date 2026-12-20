//go:build windows

package harnesscheck

import "testing"

func assertChildProcessGone(t *testing.T, _ string) {
	t.Helper()
	t.Skip("process group termination is unix-only")
}
