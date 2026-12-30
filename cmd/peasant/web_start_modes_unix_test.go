//go:build unix

package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testkit/executable"
	"github.com/peasant-labs/peasant/internal/testkit/testwait"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/web_start_modes.yaml
var webStartModesYAML []byte

type webStartModeCase struct {
	Name        string   `yaml:"name"`
	Args        []string `yaml:"args"`
	OpenerFails bool     `yaml:"openerFails"`
	Configured  bool     `yaml:"configured"`
	Spare       bool     `yaml:"spareConnection"`
	Held        bool     `yaml:"held"`
	Stop        string   `yaml:"stop"`
	Opens       bool     `yaml:"opens"`
	Want        []string `yaml:"want"`
}

// lockedBuffer collects a child's output while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// browserStandIn puts an opener first on env's PATH and returns the file it
// records addresses in. Both launcher names are covered, so no case can reach
// a real browser.
func browserStandIn(t *testing.T, env []string, fails bool) ([]string, string) {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "opened")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$1\" >> '%s'\n", record)
	mode := os.FileMode(0o755)
	path := dir + string(os.PathListSeparator) + envValue(env, "PATH")
	if fails {
		// Nothing on PATH can open an address.
		script, path = "", dir
	}
	if script != "" {
		for _, name := range []string{"open", "xdg-open"} {
			if err := executable.Write(filepath.Join(dir, name), []byte(script), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "PATH=") && !strings.HasPrefix(kv, "BROWSER=") {
			out = append(out, kv)
		}
	}
	return append(out, "PATH="+path), record
}

// eventually polls until ok, and fails the test with what at the deadline.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(matrixReadyTimeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(matrixPollInterval)
	}
}

// TestWebStartModes runs the real binary the way a person does: it holds the
// terminal until it is stopped, or returns with --background, and in both
// modes the PID file names the server and goes away with it.
func TestWebStartModes(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string           `yaml:"requiredNames"`
		Cases         []webStartModeCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(webStartModesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	bin := buildPeasantMatrixBinary(t)
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) { runWebStartMode(t, bin, tc) })
	}
}

func runWebStartMode(t *testing.T, bin string, tc webStartModeCase) {
	port := freeTCPPort(t)
	url := dashboardBaseURL(port)
	env, opened := browserStandIn(t, isolatedXDGEnv(t), tc.OpenerFails)
	if tc.Configured {
		settings := filepath.Join(envValue(env, defaults.EnvXDGConfigHome.String()), "peasant", "config.yaml")
		if err := os.MkdirAll(filepath.Dir(settings), defaults.PublicDirPerm); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settings, []byte("redaction:\n  level: standard\n"), defaults.PublicFilePerm); err != nil {
			t.Fatal(err)
		}
	}
	pidFile := filepath.Join(envValue(env, defaults.EnvXDGStateHome.String()), "peasant", filepath.Base(pidFilePath(port)))
	stop := func() ([]byte, error) {
		cmd := exec.Command(bin, "web", "stop", "--port", strconv.Itoa(port))
		cmd.Env = env
		return cmd.CombinedOutput()
	}

	var out lockedBuffer
	cmd := exec.Command(bin, append([]string{"web", "start", "--port", strconv.Itoa(port)}, tc.Args...)...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		if t.Failed() {
			_, _ = stop()
			_ = cmd.Process.Kill()
			t.Logf("output:\n%s", out.String())
		}
	})

	pollCapabilities(t, fmt.Sprintf("http://127.0.0.1:%d", port))
	if !tc.Held {
		if err := testwait.Receive(t, exited, "the background start to return"); err != nil {
			t.Fatalf("background start: %v", err)
		}
	}
	eventually(t, "the PID file", func() bool { _, err := os.Stat(pidFile); return err == nil })
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	if isServer := string(data) == strconv.Itoa(cmd.Process.Pid); isServer != tc.Held {
		t.Errorf("PID file names %s and the command was PID %d; the command is the server = %v, want %v", data, cmd.Process.Pid, isServer, tc.Held)
	}
	if tc.Held {
		eventually(t, "the way to stop it", func() bool { return strings.Contains(out.String(), "press ctrl+c to stop") })
	}
	if tc.Opens {
		eventually(t, "the browser opener", func() bool { _, err := os.Stat(opened); return err == nil })
	}

	if tc.Spare {
		spare, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		defer spare.Close()
	}

	switch tc.Stop {
	case "interrupt", "terminate", "hangup":
		signal := map[string]os.Signal{"interrupt": os.Interrupt, "terminate": syscall.SIGTERM, "hangup": syscall.SIGHUP}[tc.Stop]
		if err := cmd.Process.Signal(signal); err != nil {
			t.Fatal(err)
		}
	case "command":
		if output, err := stop(); err != nil {
			t.Fatalf("web stop: %v (output: %s)", err, output)
		}
	default:
		t.Fatalf("web_start_modes.yaml: case %q stops by %q", tc.Name, tc.Stop)
	}
	if tc.Held {
		if err := testwait.Receive(t, exited, "the server to end"); err != nil {
			t.Errorf("the stopped server exited with %v, want 0", err)
		}
	}
	if !waitPortClosed(port) {
		t.Errorf("port %d still answers after the stop", port)
	}
	eventually(t, "the PID file to go", func() bool { _, err := os.Stat(pidFile); return os.IsNotExist(err) })

	got, _ := os.ReadFile(opened)
	want := ""
	if tc.Opens {
		want = url + "\n"
	}
	if string(got) != want {
		t.Errorf("addresses opened = %q, want %q", got, want)
	}
	text := out.String()
	replace := strings.NewReplacer("{url}", url, "{port}", strconv.Itoa(port))
	for _, fragment := range tc.Want {
		if fragment = replace.Replace(fragment); !strings.Contains(text, fragment) {
			t.Errorf("output misses %q:\n%s", fragment, text)
		}
	}
	if strings.Contains(text, "\x1b[") || strings.Contains(text, "path=/api") {
		t.Errorf("output holds escape codes or a request log line:\n%s", text)
	}
}
