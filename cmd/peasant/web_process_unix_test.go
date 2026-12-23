//go:build unix

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/peasant-labs/peasant/internal/testkit/executable"
)

const (
	typedServerChildEnv   = "PEASANT_TEST_TYPED_SERVER_CHILD"
	typedServerChildValue = "echo-until-stdin-closes"
)

// The child stands in for a running server: it echoes its input until the parent
// closes it, before TestMain or flag parsing can reject its command line.
func init() {
	if os.Getenv(typedServerChildEnv) == typedServerChildValue {
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	}
}

// TestServerTypedByNameIsRecognized starts this executable the way a shell
// does, with the typed name as its first argument instead of a path. `web stop`
// must know such a server by the file it runs, and must not take another
// program that borrows the name and arguments for one.
func TestServerTypedByNameIsRecognized(t *testing.T) {
	t.Parallel()
	const port = 18693
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "peasant")
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := executable.Write(other, program, 0o700); err != nil {
		t.Fatal(err)
	}
	argv := []string{"peasant", "web", "start", "--port", strconv.Itoa(port)}
	start := func(path string) int {
		cmd := &exec.Cmd{Path: path, Args: argv, Env: append(os.Environ(), typedServerChildEnv+"="+typedServerChildValue)}
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = input.Close(); _ = cmd.Wait() })
		// Start returns while the exec is still under way, and Linux shows an
		// empty command line until it is done. An echo proves the child runs.
		if _, err := input.Write([]byte{'.'}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(output, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		return cmd.Process.Pid
	}

	if ok, err := isPeasantWebServer(start(self), port); err != nil || !ok {
		t.Errorf("server typed by name = (%v, %v), want recognized", ok, err)
	}
	if ok, err := isPeasantWebServer(start(other), port); err != nil || ok {
		t.Errorf("another program named peasant = (%v, %v), want refused", ok, err)
	}
}
