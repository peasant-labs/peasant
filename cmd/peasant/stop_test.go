package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/stop.yaml
var stopYAML []byte

// TestStoppedCommands runs the real command line on a context a signal has
// already ended, so nothing starts and no browser opens. The signal itself, and
// a stop halfway, are covered on a terminal by TestHarvestInterruptMounted.
func TestStoppedCommands(t *testing.T) {
	t.Parallel()
	signals := map[string]os.Signal{"interrupt": os.Interrupt, "terminate": syscall.SIGTERM}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string            `yaml:"name"`
			Args     []string          `yaml:"args"`
			Signal   string            `yaml:"signal"`
			Want     string            `yaml:"want"`
			WantExit defaults.ExitCode `yaml:"wantExit"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(stopYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			signal, ok := signals[c.Signal]
			if !ok {
				t.Fatalf("unknown signal %q", c.Signal)
			}
			ctx, stop := context.WithCancelCause(t.Context())
			stop(&ask.InterruptedError{Signal: signal})
			out, err := runRootIn(ctx, t.TempDir(), c.Args...)
			if out != c.Want {
				t.Errorf("output = %q, want %q", out, c.Want)
			}
			if got := exitCodeFor(err); got != c.WantExit {
				t.Errorf("exit status = %d (%v), want %d", got, err, c.WantExit)
			}
		})
	}
}

// TestLogoutTwice logs out with no login saved. That is what the person wanted,
// so it is not a failure.
func TestLogoutTwice(t *testing.T) {
	t.Parallel()
	out, err := runRootIn(t.Context(), t.TempDir(), "village", "logout")
	if err != nil || out != "you are already logged out.\n" {
		t.Errorf("output = %q, %v", out, err)
	}
}

// runRootIn runs the real command line with every directory under dir.
func runRootIn(ctx context.Context, dir string, args ...string) (string, error) {
	var out bytes.Buffer
	root := buildRootCommand()
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--data-dir", dir, "--config-dir", dir, "--state-dir", dir}, args...))
	err := root.ExecuteContext(ctx)
	return out.String(), err
}

// TestStoppedWithoutASignal covers a stop whose reason is not a signal.
func TestStoppedWithoutASignal(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := stopped(&out, context.Canceled, "nothing was changed")
	var interrupted *ask.InterruptedError
	if !errors.As(err, &interrupted) || interrupted.Signal != os.Interrupt {
		t.Errorf("stopped = %v, want it to read as ctrl+c", err)
	}
}
