//go:build unix

package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/open_store_behind.yaml
var openStoreBehindYAML []byte

// TestOpenOverAStoreThatIsBehind runs the real `peasant open` over a store that
// needs an upgrade, and types nothing. A command that waits for an answer is
// stopped by the time limit.
func TestOpenOverAStoreThatIsBehind(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name         string            `yaml:"name"`
			Store        string            `yaml:"store"`
			Terminal     bool              `yaml:"terminal"`
			Hook         bool              `yaml:"hook"`
			WantLine     string            `yaml:"wantLine"`
			WantStart    string            `yaml:"wantStart"`
			WantExit     defaults.ExitCode `yaml:"wantExit"`
			WantUpgraded bool              `yaml:"wantUpgraded"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(openStoreBehindYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if (c.WantLine == "") == (c.WantStart == "") {
				t.Fatal("a case names the whole line or its start, and not both")
			}
			dir := t.TempDir()
			dbPath := seedPolicyStore(t, dir, c.Store)
			before := policyFileHash(t, dbPath)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			args := []string{"open", "--session", openTestSessionID, "--port", "1"}
			if c.Hook {
				args = append(args, "--hook")
			}
			child := peasantChild(t, ctx, dir, args...)
			var output bytes.Buffer
			child.Stdout, child.Stderr = &output, &output
			shown := func() string { return output.String() }
			if c.Terminal {
				master, terminal := openTestTerminal(t)
				setTestTerminalSize(t, terminal, 24, 200)
				child.Stdin, child.Stdout, child.Stderr = terminal, terminal, terminal
				child.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
				drained := make(chan error, 1)
				go func() { _, err := io.Copy(&output, master); drained <- err }()
				shown = func() string {
					_ = terminal.Close()
					if err := <-drained; err != nil && !errors.Is(err, syscall.EIO) {
						t.Fatal(err)
					}
					return strings.ReplaceAll(output.String(), "\r\n", "\n")
				}
			}
			runErr := child.Run()
			got := shown()
			if ctx.Err() != nil {
				t.Fatalf("open waited, with this on screen: %q", got)
			}
			if exit := child.ProcessState.ExitCode(); exit != c.WantExit.Int() {
				t.Errorf("exit status = %d (%v), want %d", exit, runErr, c.WantExit)
			}
			line, ended := strings.CutSuffix(got, "\n")
			if !ended || strings.Contains(line, "\n") {
				t.Errorf("output = %q, want one line", got)
			}
			if c.Hook {
				var response hookStop
				if err := json.Unmarshal([]byte(line), &response); err != nil || response.Continue {
					t.Fatalf("hook response = %q, %v, want continue false", line, err)
				}
				line = response.StopReason
			}
			prefix := clicommand.Prefix(clicommand.Binding{ConfigPath: filepath.Join(dir, "peasant.yaml"), ConfigDir: dir, DataDir: dir, StateDir: dir})
			if want := strings.ReplaceAll(c.WantLine, "{peasant}", prefix); want != "" && line != want {
				t.Errorf("line =\n%s\nwant\n%s", line, want)
			}
			if !strings.HasPrefix(line, c.WantStart) {
				t.Errorf("line = %q, want it to start with %q", line, c.WantStart)
			}
			plan, err := store.PlanUpgrade(dbPath)
			if err != nil || (len(plan.Steps) == 0) != c.WantUpgraded {
				t.Errorf("steps left = %d, %v, want upgraded %v", len(plan.Steps), err, c.WantUpgraded)
			}
			if !c.WantUpgraded && policyFileHash(t, dbPath) != before {
				t.Error("open changed the store")
			}
		})
	}
}
