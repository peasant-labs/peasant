//go:build unix

package main

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"testing"
)

const (
	typedServerChildEnv   = "PEASANT_TEST_TYPED_SERVER_CHILD"
	typedServerChildValue = "hold-until-stdin-closes"
)

// The child stands in for a running server: it holds its command line until the
// parent closes its input, before TestMain or flag parsing can reject it.
func init() {
	if os.Getenv(typedServerChildEnv) == typedServerChildValue {
		_, _ = io.Copy(io.Discard, os.Stdin)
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
	other, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"peasant", "web", "start", "--port", strconv.Itoa(port)}
	start := func(path string, args []string) int {
		cmd := &exec.Cmd{Path: path, Args: args, Env: append(os.Environ(), typedServerChildEnv+"="+typedServerChildValue)}
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = input.Close(); _ = cmd.Wait() })
		return cmd.Process.Pid
	}

	if ok, err := isPeasantWebServer(start(self, argv), port); err != nil || !ok {
		t.Errorf("server typed by name = (%v, %v), want recognized", ok, err)
	}
	// cat waits on its input under any name, as long as it gets no arguments.
	if ok, err := isPeasantWebServer(start(other, []string{"peasant"}), port); err != nil || ok {
		t.Errorf("another program named peasant = (%v, %v), want refused", ok, err)
	}
}
