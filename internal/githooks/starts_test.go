package githooks_test

import (
	_ "embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/githooks"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/starts.yaml
var startsYAML []byte

// startsHook is the pre-push hook a case begins with, startsStep what then
// happens to it, and startsAnswer the start a case expects.
type (
	startsHook   string
	startsStep   string
	startsAnswer string
)

const (
	startsHookAbsent    startsHook = "none"
	startsHookPlain     startsHook = "plain"
	startsHookRule      startsHook = "rule"
	startsHookUnstarted startsHook = "plain-no-start"
	startsHookByHand    startsHook = "by-hand"

	startsStepInstall       startsStep = "install"
	startsStepInstallLonger startsStep = "install-longer"
	startsStepInstallRule   startsStep = "install-rule"
	startsStepUninstall     startsStep = "uninstall"
	startsStepRun           startsStep = "run"

	startsAnswerKept startsAnswer = "kept"
	startsAnswerNow  startsAnswer = "now"
)

// writeHookWithoutStart writes the plain pre-push hook with no start in its
// command, or the by-hand section in a file Peasant did not write.
func writeHookWithoutStart(t *testing.T, repo, path string, byHand bool) {
	t.Helper()
	render := githooks.Script
	if byHand {
		render = githooks.ManualSnippet
	}
	content, err := render(githooks.EventPrePush, repo, path, githooks.Binding{})
	if err != nil {
		t.Fatal(err)
	}
	if byHand {
		content = "#!/bin/sh\n" + content
	}
	if strings.Contains(content, githooks.StartedSinceFlag) {
		t.Fatalf("the hook already names a start:\n%s", content)
	}
	// not executed: the test reads and rewrites the hook.
	// ast-grep-ignore: no-unsafe-executable-write -- hook content fixture.
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestStartHooks runs testdata/starts.yaml: the start a hook installed without
// a rule carries through installs, removals, and the first run of a hook whose
// command names none.
func TestStartHooks(t *testing.T) {
	t.Parallel()
	var f struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string       `yaml:"name"`
			Hook    startsHook   `yaml:"hook"`
			Started time.Time    `yaml:"started"`
			Steps   []startsStep `yaml:"steps"`
			Want    startsAnswer `yaml:"want"`
			Answer  startsAnswer `yaml:"answer"`
			Error   string       `yaml:"error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(startsYAML, &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			repo := disposableRepo(t)
			path := hookPath(t, repo, "pre-push")
			lifecycle := githooks.New(githooks.NewExecGit())
			install := func(binding githooks.Binding) {
				t.Helper()
				report, err := lifecycle.Install(t.Context(), githooks.Request{Dir: repo, Events: []githooks.Event{githooks.EventPrePush}, Binding: binding})
				if err != nil || report.Blocked() {
					t.Fatalf("install: %+v, %v", report, err)
				}
			}
			switch c.Hook {
			case startsHookAbsent:
			case startsHookPlain:
				install(githooks.Binding{StartedSince: c.Started})
			case startsHookRule:
				install(githooks.Binding{RequireAutoPublishRule: true})
			case startsHookUnstarted, startsHookByHand:
				writeHookWithoutStart(t, repo, path, c.Hook == startsHookByHand)
			default:
				t.Fatalf("unknown hook %q", c.Hook)
			}

			before := time.Now().Truncate(time.Millisecond)
			var answer time.Time
			var runErr error
			for _, step := range c.Steps {
				switch step {
				case startsStepInstall:
					install(githooks.Binding{})
				case startsStepInstallLonger:
					install(githooks.Binding{Timeout: 5 * time.Minute})
				case startsStepInstallRule:
					install(githooks.Binding{RequireAutoPublishRule: true})
				case startsStepUninstall:
					if report, err := lifecycle.Uninstall(t.Context(), githooks.Request{Dir: repo}); err != nil || report.Blocked() {
						t.Fatalf("uninstall: %+v, %v", report, err)
					}
				case startsStepRun:
					answer, runErr = lifecycle.StartHooks(t.Context(), repo, time.Now())
				default:
					t.Fatalf("unknown step %q", step)
				}
			}
			if c.Error != "" {
				if runErr == nil || !strings.Contains(runErr.Error(), c.Error) || !strings.Contains(runErr.Error(), path) {
					t.Fatalf("run = %v; want an error naming %s and %q", runErr, path, c.Error)
				}
			} else if runErr != nil {
				t.Fatal(runErr)
			}

			check := func(what string, want startsAnswer, got time.Time) {
				t.Helper()
				switch want {
				case startsAnswerNow:
					if got.Before(before) || got.After(time.Now()) {
						t.Errorf("%s = %v; want the time of the step, %v", what, got, before)
					}
				case startsAnswerKept:
					if !got.Equal(c.Started) {
						t.Errorf("%s = %v; want %v", what, got, c.Started)
					}
				default:
					if !got.IsZero() {
						t.Errorf("%s = %v; want none", what, got)
					}
				}
			}
			slots, err := lifecycle.UploadSlots(t.Context(), repo)
			if err != nil {
				t.Fatal(err)
			}
			var started time.Time
			for _, slot := range slots {
				started = slot.StartedSince
			}
			check("the hook's start", c.Want, started)
			check("the run's answer", c.Answer, answer)
			content, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if len(content) > 0 {
				assertShellParses(t, "pre-push", string(content))
				if c.Hook != startsHookByHand && (!githooks.IsManaged(content) || githooks.EmbeddedCommand(content) == "") {
					t.Errorf("the hook is no longer one Peasant manages:\n%s", content)
				}
			}
		})
	}
}

// TestAHookThatCannotBeStartedStopsItsRun pins the first run of a hook with no
// start in a folder that cannot be written: the run gets an error, so it sends
// nothing, and the hook is unchanged.
func TestAHookThatCannotBeStartedStopsItsRun(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	repo := disposableRepo(t)
	path := hookPath(t, repo, "pre-push")
	writeHookWithoutStart(t, repo, path, false)
	before := readFile(t, path)
	if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })
	if start, err := githooks.New(githooks.NewExecGit()).StartHooks(t.Context(), repo, time.Now()); err == nil || !start.IsZero() {
		t.Fatalf("StartHooks() = %v, %v; want an error and no start", start, err)
	}
	if after := readFile(t, path); after != before {
		t.Fatalf("the hook changed:\n%s", after)
	}
}
