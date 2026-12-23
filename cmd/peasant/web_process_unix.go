//go:build unix && !linux

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// isPeasantWebServer asks ps for the process's executable and command line
// (macOS and the BSDs have no /proc). -ww stops ps truncating the line to the
// terminal width. ps exits 1 with no output when the PID does not exist; that
// is not a match. Any other failure is a probe error.
func isPeasantWebServer(pid, port int) (bool, error) {
	// comm and args are read separately: comm is the executable path, which
	// may contain spaces, so it cannot be split off a joined line.
	comm, err := exec.Command("ps", "-ww", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(strings.TrimSpace(string(comm))) == 0 {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w %d: %v", errProcessProbe, pid, err)
	}
	args, err := exec.Command("ps", "-ww", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	if errors.As(err, &exitErr) && len(strings.TrimSpace(string(args))) == 0 {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w %d: %v", errProcessProbe, pid, err)
	}
	// args repeats argv[0] and the arguments; the server's own arguments
	// contain no spaces.
	executable := strings.TrimSpace(string(comm))
	path := executable
	if !filepath.IsAbs(path) {
		// ps gives the name as it was typed, so `peasant web start` in a
		// terminal reads "peasant". lsof names the file itself.
		if path, err = processExecutable(pid); err != nil {
			return false, err
		}
	}
	if !sameExecutablePath(path) {
		return false, nil
	}
	line := strings.TrimSpace(string(args))
	if !strings.HasPrefix(line, executable+" ") {
		return false, nil
	}
	argv := append([]string{executable}, strings.Fields(strings.TrimPrefix(line, executable+" "))...)
	return isWebServerCommandLine(argv, port), nil
}

// processExecutable asks lsof which file pid runs. The first "txt" file is the
// program; the libraries follow it. An empty answer is a process that is gone.
func processExecutable(pid int) (string, error) {
	out, err := exec.Command("lsof", "-n", "-P", "-a", "-p", strconv.Itoa(pid), "-d", "txt", "-Fn").Output()
	for line := range strings.Lines(string(out)) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "n"); ok {
			return name, nil
		}
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return "", fmt.Errorf("%w %d: %v", errProcessProbe, pid, err)
	}
	return "", nil
}

// processGone reports whether the PID no longer names a live process. EPERM
// means the process exists but belongs to another user.
func processGone(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false, err
	}
	return false, nil
}
