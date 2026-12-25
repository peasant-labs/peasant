package ask_test

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/lines.yaml
var linesYAML []byte

// TestLine reads one answer from a pipe and checks what is left in it.
func TestLine(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Input    string `yaml:"input"`
			WantLine string `yaml:"wantLine"`
			WantEOF  bool   `yaml:"wantEOF"`
			WantLeft string `yaml:"wantLeft"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(linesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			in, typed, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if _, err := typed.WriteString(c.Input); err != nil {
				t.Fatal(err)
			}
			if err := typed.Close(); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			line, err := ask.Line(t.Context(), in, &out, "sure? ", "nothing was changed")
			if line != c.WantLine || errors.Is(err, io.EOF) != c.WantEOF || (err != nil && !c.WantEOF) {
				t.Errorf("Line = %q, %v, want %q, closed %v", line, err, c.WantLine, c.WantEOF)
			}
			if out.String() != "sure? " {
				t.Errorf("written = %q, want only the question", out.String())
			}
			if left, err := io.ReadAll(in); err != nil || string(left) != c.WantLeft {
				t.Errorf("left in the input = %q, %v, want %q", left, err, c.WantLeft)
			}
		})
	}
}

// TestLineAfterCancel asks on a context the command already cancelled.
func TestLineAfterCancel(t *testing.T) {
	t.Parallel()
	in, typed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer typed.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	_, err = ask.Line(ctx, in, &out, "sure? ", "nothing was changed")
	var interrupted *ask.InterruptedError
	if !errors.As(err, &interrupted) || interrupted.Signal != os.Interrupt {
		t.Errorf("Line = %v, want it interrupted", err)
	}
	if want := "sure? \nstopped. nothing was changed.\n"; out.String() != want {
		t.Errorf("written = %q, want %q", out.String(), want)
	}
}

// TestLineAfterDeadline keeps a run that ran out of time apart from a person
// who stopped it.
func TestLineAfterDeadline(t *testing.T) {
	t.Parallel()
	in, typed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer typed.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	var out bytes.Buffer
	_, err = ask.Line(ctx, in, &out, "sure? ", "nothing was changed")
	var interrupted *ask.InterruptedError
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &interrupted) {
		t.Errorf("Line = %v, want the deadline", err)
	}
	if out.String() != "sure? \n" {
		t.Errorf("written = %q, want the question's line ended", out.String())
	}
}
