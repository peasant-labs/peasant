package main

import (
	_ "embed"
	"errors"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/autopublish"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testkit/testwait"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/push_picker_stop.yaml
var pushPickerStopYAML []byte

type pushPickerStopCase struct {
	Name       string   `yaml:"name"`
	Command    []string `yaml:"command"`
	Theme      string   `yaml:"theme"`
	Visibility string   `yaml:"visibility"`
	Rule       string   `yaml:"rule"`
	Steps      []struct {
		Wait string   `yaml:"wait"`
		Keys []string `yaml:"keys"`
	} `yaml:"steps"`
	Signal        string `yaml:"signal"`
	WantEnd       string `yaml:"wantEnd"`
	WantExit      int    `yaml:"wantExit"`
	WantPublished int    `yaml:"wantPublished"`
}

// TestPushPickerStopMounted runs the real command in a process of its own, so a
// real signal reaches it while its picker holds a real terminal. Publishing starts
// only after a person confirms. The settings editors end the same way.
func TestPushPickerStopMounted(t *testing.T) {
	requireMountedInterruptSupport(t)
	t.Parallel()
	signals := map[string]os.Signal{"interrupt": os.Interrupt, "terminate": syscall.SIGTERM, "hangup": syscall.SIGHUP}
	var fixture struct {
		RequiredNames []string             `yaml:"requiredNames"`
		Cases         []pushPickerStopCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(pushPickerStopYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			master, terminal := openTestTerminal(t)
			setTestTerminalSize(t, terminal, 40, 120)
			before, err := term.GetState(int(terminal.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			w := newSelectedWorld(t, selectedCase{ConfigVisibility: c.Visibility, Seeds: []selectedSeed{
				{ID: "0a0a0a0a-0000-4000-8000-00000000000a", Kind: "ready"},
				{ID: "0b0b0b0b-0000-4000-8000-00000000000b", Kind: "ready"},
			}})
			if c.Theme != "" {
				settings, err := os.ReadFile(w.cfgPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(w.cfgPath, append(settings, "display:\n  theme: "+c.Theme+"\n"...), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			writePickerRule(t, w, c.Rule)

			args := []string{"--data-dir", w.dir, "--config-dir", w.dir, "--state-dir", w.dir, "--config", w.cfgPath}
			for _, arg := range c.Command {
				args = append(args, strings.ReplaceAll(arg, "PORT", strconv.Itoa(freeTCPPort(t))))
			}
			child := exec.Command(os.Args[0], "-test.run=^TestHarvestInterruptProcess$")
			// Outside a repository the command has no pull request to ask about,
			// so every request it makes is part of publishing.
			child.Dir = w.dir
			child.Env = append(os.Environ(), "PEASANT_INTERRUPT_CHILD=1", "PEASANT_INTERRUPT_ARGS="+strings.Join(args, "\n"),
				"HOME="+w.dir, defaults.EnvXDGConfigHome.String()+"="+w.dir, defaults.EnvXDGDataHome.String()+"="+w.dir,
				defaults.EnvXDGStateHome.String()+"="+w.dir, "XDG_CACHE_HOME="+w.dir, "TERM=xterm-256color")
			child.SysProcAttr = interruptGroupAttr()
			child.Stdin, child.Stdout, child.Stderr = terminal, terminal, terminal
			screen := newSignalWriter("")
			copied := make(chan struct{})
			go func() { _, _ = io.Copy(screen, master); close(copied) }()
			t.Cleanup(func() { _ = terminal.Close(); _ = master.Close(); <-copied })
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- child.Wait(); close(done) }()
			t.Cleanup(func() { killInterruptGroup(child.Process.Pid); <-done })

			ctx := testwait.Context(t)
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			shown := func(text string) bool {
				raw := screen.String()
				return strings.Contains(raw, text) || strings.Contains(ansi.Strip(raw), text)
			}
			for _, step := range c.Steps {
				for !shown(step.Wait) {
					select {
					case err := <-done:
						t.Fatalf("the command ended before it showed %q: %v\n%s", step.Wait, err, ansi.Strip(screen.String()))
					case <-ctx.Done():
						t.Fatalf("the command never showed %q\n%s", step.Wait, ansi.Strip(screen.String()))
					case <-tick.C:
					}
				}
				for _, key := range step.Keys {
					switch key {
					case defaults.KeyEnter.String():
						key = "\r"
					case defaults.KeyDown.String():
						key = "\x1b[B"
					}
					if _, err := master.WriteString(key); err != nil {
						t.Fatal(err)
					}
				}
			}
			if c.Signal != "" {
				caught, ok := signals[c.Signal]
				if !ok {
					t.Fatalf("unknown signal %q", c.Signal)
				}
				if err := child.Process.Signal(caught); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err = <-done:
			case <-ctx.Done():
				t.Fatalf("the command did not end\n%s", ansi.Strip(screen.String()))
			}

			exit := 0
			var failed *exec.ExitError
			if errors.As(err, &failed) {
				exit = failed.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if c.WantEnd != "" {
				after, err := term.GetState(int(terminal.Fd()))
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Error("the terminal was not restored")
				}
			}
			// The end of the output can still be on its way from the terminal. Once
			// both ends are closed, all of it is here.
			_ = terminal.Close()
			<-copied
			output := strings.ReplaceAll(screen.String(), "\r\n", "\n")
			if exit != c.WantExit {
				t.Errorf("exit status = %d, want %d", exit, c.WantExit)
			}
			if !strings.HasSuffix(output, c.WantEnd) {
				t.Errorf("the output does not end with %q", c.WantEnd)
			}
			if c.WantEnd == "" && strings.Contains(output, "stopped.") {
				t.Error("a person's own answer reads as a stop from outside")
			}
			if got := len(w.village.Publishes()); got != c.WantPublished {
				t.Errorf("%d sessions were published, want %d", got, c.WantPublished)
			}
			if requests := w.village.Requests(); c.WantPublished == 0 && len(requests) > 0 {
				t.Errorf("a push nobody confirmed made requests: %v", requests)
			}
			if t.Failed() {
				t.Logf("screen:\n%s", ansi.Strip(output))
			}
		})
	}
}

// writePickerRule writes the rules file a case asks for: a rule that shares the
// repository's sessions with the first collective, whose name this computer
// knows (named) or not (unnamed), the same rule without an event (paused), or a
// file that can't be read as rules (broken).
func writePickerRule(t *testing.T, w *selectedWorld, kind string) {
	t.Helper()
	shared := selectedPushCollectives[0]
	rules := []autopublish.Rule{{
		ID: "tools", Kind: schema.AutoPublishRuleFolder, Match: autopublish.FolderMatch(w.repo),
		Events: schema.AllAutoPublishEvents[:1], Collectives: []schema.VillageUUID{shared.ID},
	}}
	path := autopublish.Path(defaults.ResolveConfigDirPathWith(w.dir))
	switch kind {
	case "":
		return
	case "broken":
		if err := os.WriteFile(path, []byte("version: 1\nautoPublish: soon\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	case "named", "unnamed", "paused":
		if kind == "paused" {
			rules[0].Events = []schema.AutoPublishEvent{}
		}
		if err := autopublish.Update(path, func([]autopublish.Rule) ([]autopublish.Rule, error) { return rules, nil }); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown rule %q", kind)
	}
	if kind != "named" {
		return
	}
	db, err := openPreparedStore(t, string(defaults.ResolveDBFilePathWith(w.dir)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	snapshot, err := auth.CaptureCredentials(t.Context(), w.dir)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := db.BeginCollectiveObservation(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.TrackCollectiveObservation(t.Context(), seen, schema.CollectiveObservation{
		ID: shared.ID, Name: shared.Name, ObservedAt: time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC),
		State:   schema.CollectiveObservationStateObserved,
		Reasons: []schema.CollectiveObservationReason{schema.CollectiveObservationReasonExplicit},
	}); err != nil {
		t.Fatal(err)
	}
}
