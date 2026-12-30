package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/spf13/cobra"
)

// webStartScreen is what `peasant web start` shows the person who ran it.
type webStartScreen struct {
	out io.Writer
	// openBrowser opens the app's address. A failure never ends the server: the
	// address is on the screen.
	openBrowser func(url string) error
	noBrowser   bool
	// configPath is the settings file setup writes. The app opens on setup
	// until it exists.
	configPath string
}

// opensOnSetup reports whether the app sends the browser to setup. It asks what
// the app's first-run redirect asks the server: whether the settings file exists.
func (s webStartScreen) opensOnSetup() bool {
	_, err := os.Stat(s.configPath)
	return errors.Is(err, os.ErrNotExist)
}

// started prints the address, opens the browser unless it was turned off, and
// says how to stop the server.
func (s webStartScreen) started(url string) {
	style := newCLIStyle(s.out)
	fmt.Fprintf(s.out, "%s peasant is running at %s\n", style.done("✓"), style.link(url))
	opened := "it"
	if s.opensOnSetup() {
		opened = "setup"
	}
	switch {
	case s.noBrowser:
		fmt.Fprintln(s.out, "  not opened (--no-browser). paste the link above in your browser.")
	default:
		if err := s.openBrowser(url); err != nil {
			fmt.Fprintln(s.out, "  the browser did not open. paste the link above in your browser.")
		} else {
			// An opener can report success and still show nothing.
			fmt.Fprintf(s.out, "  opened %s in your browser. nothing opened? paste the link above.\n", opened)
		}
	}
	fmt.Fprintf(s.out, "\npress %s to stop\n", style.strong("ctrl+c"))
}

// runWebStart runs the server in this process until ctrl+c, a termination
// signal, or `peasant web stop`. The PID file it writes is what `web stop`
// finds a server by when its shutdown route does not answer.
func runWebStart(cmd *cobra.Command, opts webServeOptions, screen webStartScreen) error {
	stops := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// Closing the terminal window is a stop too, unless nohup asked otherwise.
	if !signal.Ignored(syscall.SIGHUP) {
		stops = append(stops, syscall.SIGHUP)
	}
	ctx, stopSignals := signal.NotifyContext(cmd.Context(), stops...)
	defer stopSignals()
	// The first ctrl+c stops the server and waits for its work to end. Letting
	// go of the signals then means a second one ends the process at once.
	context.AfterFunc(ctx, stopSignals)

	pid := os.Getpid()
	opts.listening = func() {
		if _, err := writeWebPIDFile(opts.port, pid); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v; `%s` may not find this server, so stop it with ctrl+c\n", err, webStopCommand(opts.port))
		}
		screen.started(dashboardBaseURL(opts.port))
	}
	defer removeWebPIDFile(opts.port, pid)
	if err := runWebForeground(ctx, cmd, opts); err != nil {
		return err
	}
	fmt.Fprintln(screen.out, "\npeasant stopped")
	return nil
}

// webStopCommand is the command that stops the server on port.
func webStopCommand(port int) string {
	if port == defaults.DefaultPort {
		return "peasant web stop"
	}
	return "peasant web stop --port " + strconv.Itoa(port)
}

// writeWebPIDFile records pid as the server on port.
func writeWebPIDFile(port, pid int) (string, error) {
	path := pidFilePath(port)
	if err := os.MkdirAll(filepath.Dir(path), defaults.PublicDirPerm); err != nil {
		return "", fmt.Errorf("failed to create state dir: %w", err)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), defaults.PublicFilePerm); err != nil {
		return "", fmt.Errorf("failed to write PID file: %w", err)
	}
	return path, nil
}

// removeWebPIDFile removes port's PID file when it still names pid. A server
// that took the port after this one wrote its own, and that one stays.
func removeWebPIDFile(port, pid int) {
	path := pidFilePath(port)
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != strconv.Itoa(pid) {
		return
	}
	_ = os.Remove(path)
}
