package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// errProcessProbe means the platform probe could not tell what a PID is (ps
// failed, the process table could not be read). `web stop` then keeps the PID
// file: deleting it could orphan a server that is really running.
var errProcessProbe = errors.New("cannot inspect the process")

// isWebServerCommandLine reports whether args is the command line of a process
// that serves the app on port: `peasant web start` in someone's terminal, or
// the detached server `web start --background` forks (see webServerSpawn.args).
//
// The command's own definition parses it, so the flags, their order and the
// default port mean here what they meant to the process itself. A
// `web start --background` is not a server: it forks one and returns. The
// executable is checked separately (sameExecutablePath), so an unrelated
// program started with the same arguments is not a match.
func isWebServerCommandLine(args []string, port int) bool {
	if len(args) < 3 {
		return false
	}
	root := newRootCommand()
	root.AddCommand(BuildWebCommand())
	command, rest, err := root.Find(args[1:])
	if err != nil || command.CommandPath() != webStartCommandPath {
		return false
	}
	// An older build's server can carry a flag this build dropped. Its port is
	// what matters, and a flag that takes no value cannot hide it.
	command.FParseErrWhitelist.UnknownFlags = true
	if err := command.ParseFlags(rest); err != nil {
		return false
	}
	if background, err := command.Flags().GetBool("background"); err != nil || background {
		return false
	}
	served := command.Flags().Lookup("port")
	return served != nil && served.Value.String() == strconv.Itoa(port)
}

// webStartCommandPath is where the command tree holds `web start`.
const webStartCommandPath = "peasant web start"

// sameExecutablePath reports whether path is exactly the executable this
// process runs, after resolving symlinks. It is for probes that read the
// exact path (/proc/<pid>/exe): there a file-name match is not enough, since
// another program copied under the same name would pass. An upgrade replaces
// the file in place, so Linux's " (deleted)" suffix still names the same path.
func sameExecutablePath(path string) bool {
	self, err := os.Executable()
	path = strings.TrimSuffix(path, " (deleted)")
	if err != nil || !filepath.IsAbs(path) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(path, self)
	}
	return path == self
}
