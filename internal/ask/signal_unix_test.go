//go:build unix

package ask_test

import (
	_ "embed"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/signals.yaml
var signalsYAML []byte

// TestLineStoppedBySignal stops a waiting question, and then types a line. That
// line belongs to whatever reads next, so it has to be in the input whole.
func TestLineStoppedBySignal(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string         `yaml:"name"`
			Signal syscall.Signal `yaml:"signal"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(signalsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	// The process stays alive if a signal arrives after the question is over.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(guard)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			in, typed, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			defer typed.Close()
			out := &questionWriter{asked: make(chan struct{})}
			done := make(chan error, 1)
			go func() {
				_, err := ask.Line(t.Context(), in, out, "sure? ", "nothing was changed")
				done <- err
			}()
			<-out.asked
			if err := syscall.Kill(os.Getpid(), c.Signal); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				var interrupted *ask.InterruptedError
				if !errors.As(err, &interrupted) || interrupted.Signal != c.Signal {
					t.Fatalf("Line = %v, want it stopped by %v", err, c.Signal)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the signal did not end the question")
			}
			if want := "sure? \nstopped. nothing was changed.\n"; out.text.String() != want {
				t.Errorf("written = %q, want %q", out.text.String(), want)
			}
			const next = "ls\n"
			if _, err := typed.WriteString(next); err != nil {
				t.Fatal(err)
			}
			// A read left behind would take the line in this time.
			time.Sleep(150 * time.Millisecond)
			if err := typed.Close(); err != nil {
				t.Fatal(err)
			}
			if left, err := io.ReadAll(in); err != nil || string(left) != next {
				t.Errorf("left in the input = %q, %v, want %q", left, err, next)
			}
		})
	}
}

// questionWriter says when the question is on screen.
type questionWriter struct {
	text  strings.Builder
	asked chan struct{}
	once  bool
}

func (w *questionWriter) Write(p []byte) (int, error) {
	n, err := w.text.Write(p)
	if !w.once {
		w.once = true
		close(w.asked)
	}
	return n, err
}
