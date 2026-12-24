package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testkit/teadrive"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
)

//go:embed testdata/kickstart_setup.yaml
var kickstartSetupYAML []byte

type kickstartSetupSession struct {
	ID     string `yaml:"id"`
	Branch string `yaml:"branch"`
	Title  string `yaml:"title"`
}

type kickstartSetupCase struct {
	Name           string   `yaml:"name"`
	Press          []string `yaml:"press"`
	WantBeforeLast []string `yaml:"wantBeforeLast"`
	WantOpened     bool     `yaml:"wantOpened"`
	WantStored     int      `yaml:"wantStored"`
	WantSaved      bool     `yaml:"wantSaved"`
	WantNext       []string `yaml:"wantNext"`
}

type nextArgsCase struct {
	Name  string              `yaml:"name"`
	Next  onboarding.NextStep `yaml:"next"`
	Port  int                 `yaml:"port"`
	Flags []string            `yaml:"flags"`
	Want  []string            `yaml:"want"`
}

type kickstartSetupDocument struct {
	RequiredNames []string                `yaml:"requiredNames"`
	Sessions      []kickstartSetupSession `yaml:"sessions"`
	Cases         []kickstartSetupCase    `yaml:"cases"`
	TakenPort     struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string   `yaml:"name"`
			Answer   string   `yaml:"answer"`
			Flags    []string `yaml:"flags"`
			WantUsed bool     `yaml:"wantUsed"`
		} `yaml:"cases"`
	} `yaml:"takenPort"`
	NextArgs struct {
		RequiredNames []string       `yaml:"requiredNames"`
		Cases         []nextArgsCase `yaml:"cases"`
	} `yaml:"nextArgs"`
}

func loadKickstartSetupDocument(t *testing.T) kickstartSetupDocument {
	t.Helper()
	var document kickstartSetupDocument
	if err := testutil.DecodeNamedFixtureYAML(kickstartSetupYAML, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

// claudeLine is one line of a Claude Code transcript.
type claudeLine struct {
	Type      string        `json:"type"`
	Message   claudeMessage `json:"message"`
	UUID      string        `json:"uuid"`
	SessionID string        `json:"sessionId"`
	Cwd       string        `json:"cwd"`
	GitBranch string        `json:"gitBranch"`
	UserType  string        `json:"userType"`
	Version   string        `json:"version"`
	Timestamp time.Time     `json:"timestamp"`
}

type claudeMessage struct {
	Role    string `json:"role"`
	ID      string `json:"id,omitempty"`
	Type    string `json:"type,omitempty"`
	Model   string `json:"model,omitempty"`
	Content string `json:"content"`
}

// writeClaudeSession writes one finished two-turn session into home.
func writeClaudeSession(t *testing.T, home string, session kickstartSetupSession) {
	t.Helper()
	project := filepath.Join(home, "code", "billing-api")
	dir := filepath.Join(home, ".claude", "projects", "billing-api")
	for _, folder := range []string{project, dir} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	finished := time.Date(2026, time.January, 5, 9, 0, 0, 0, time.UTC)
	var lines []byte
	for i, message := range []claudeMessage{
		{Role: "user", Content: session.Title},
		{Role: "assistant", ID: "msg_" + session.ID, Type: "message", Model: "claude-opus-5-5", Content: "Done."},
	} {
		line, err := json.Marshal(claudeLine{
			Type: message.Role, Message: message, UUID: fmt.Sprintf("%s-%d", session.ID, i), SessionID: session.ID,
			Cwd: project, GitBranch: session.Branch, UserType: "external", Version: "2.1.0",
			Timestamp: finished.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, line...), '\n')
	}
	path := filepath.Join(dir, session.ID+".jsonl")
	if err := os.WriteFile(path, lines, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, finished, finished); err != nil {
		t.Fatal(err)
	}
}

var setupKeys = map[string]tea.KeyPressMsg{
	"enter": {Code: tea.KeyEnter},
	"down":  {Code: tea.KeyDown},
	"q":     {Code: 'q', Text: "q"},
}

// TestKickstartSetupFromTheRealCommand runs `peasant kickstart` with the setup
// it ships. Only the terminal, the browser and the command run afterwards are
// stand-ins.
func TestKickstartSetupFromTheRealCommand(t *testing.T) {
	document := loadKickstartSetupDocument(t)
	for _, test := range document.Cases {
		t.Run(test.Name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			for _, session := range document.Sessions {
				writeClaudeSession(t, home, session)
			}
			port := freeTCPPort(t)
			page := dashboardBaseURL(port) + setupPagePath
			var opened, next []string
			now := time.Now()
			stand := kickstartSetupDeps{
				clock:       kickstart.ClockFunc(func() time.Time { return now }),
				openBrowser: func(url string) error { opened = append(opened, url); return nil },
				runNext: func(_ *cobra.Command, args []string) error {
					if _, served := api.ServedLoopbackAddr(port); served {
						t.Error("setup's server still answers when the next command starts")
					}
					next = args
					return nil
				},
				runModel: func(model tea.Model) error {
					setup := teadrive.New(model)
					words := func() string { return strings.Join(strings.Fields(ansi.Strip(setup.Model.View().Content)), " ") }
					send := func(message tea.Msg) {
						t.Helper()
						if err := setup.Send(message); err != nil {
							t.Fatal(err)
						}
					}
					send(tea.WindowSizeMsg{Width: 120, Height: 40})
					for i, name := range test.Press {
						if i == len(test.Press)-1 {
							shown := words()
							for _, want := range test.WantBeforeLast {
								if !strings.Contains(shown, want) {
									t.Errorf("not on screen before the last key: %q\n%s", want, shown)
								}
							}
						}
						// A person reads what is on screen before the next key.
						now = now.Add(time.Minute)
						key, ok := setupKeys[name]
						if !ok {
							t.Fatalf("the fixture presses an unknown key %q", name)
						}
						if i == 0 && test.WantOpened {
							// Setup watches its server from here on.
							if err := setup.SendUntil(key, func(tea.Model) bool { return strings.Contains(words(), "setup is open") }); err != nil {
								t.Fatal(err)
							}
							continue
						}
						send(key)
					}
					if test.WantOpened {
						response, err := http.Get(page)
						if err != nil {
							t.Fatalf("the setup page does not answer while setup is open: %v", err)
						}
						response.Body.Close()
						if response.StatusCode != http.StatusOK {
							t.Errorf("the setup page answers %s", response.Status)
						}
					}
					return nil
				},
			}
			deps := defaultKickstartCommandDeps()
			deps.runSetup = func(cmd *cobra.Command, configPath string, port int) error {
				return runKickstartSetupWith(cmd, configPath, port, stand)
			}
			if out, err := executeWithDataDir(t, buildKickstartCommand(deps), home, []string{"--port", strconv.Itoa(port)}); err != nil {
				t.Fatalf("peasant kickstart: %v\n%s", err, out)
			}

			var wantOpened []string
			if test.WantOpened {
				wantOpened = []string{page}
			}
			if !slices.Equal(opened, wantOpened) {
				t.Errorf("browser opened %v, want %v", opened, wantOpened)
			}
			if _, served := api.ServedLoopbackAddr(port); served {
				t.Error("setup's server still answers after setup ended")
			}
			if _, err := os.Stat(defaults.ResolveConfigFilePathWith(home).String()); (err == nil) != test.WantSaved {
				t.Errorf("configuration file: %v, want it written: %v", err, test.WantSaved)
			}
			if len(next) < len(test.WantNext) || !slices.Equal(next[:len(test.WantNext)], test.WantNext) || (test.WantNext == nil) != (next == nil) {
				t.Errorf("next command = %v, want %v", next, test.WantNext)
			}
			db, err := openPreparedStore(t, defaults.ResolveDBFilePathWith(home).String())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			stored, err := db.AllIngestedSessions(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(stored) != test.WantStored {
				t.Errorf("stored sessions = %d, want %d", len(stored), test.WantStored)
			}
		})
	}
}

// TestKickstartIsTheTerminalSetup holds the shipped command to the new setup.
func TestKickstartIsTheTerminalSetup(t *testing.T) {
	cmd := newTestRoot()
	cmd.AddCommand(BuildKickstartCommand())
	dir := t.TempDir()
	cmd.SetArgs([]string{"--data-dir", dir, "--config-dir", dir, "--state-dir", dir, "kickstart"})
	cmd.SilenceErrors = true
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("without a terminal kickstart said %v, want it to ask for one", err)
	}
}

func TestNextCommandArgs(t *testing.T) {
	document := loadKickstartSetupDocument(t)
	names := make([]string, 0, len(document.NextArgs.Cases))
	for _, test := range document.NextArgs.Cases {
		names = append(names, test.Name)
		t.Run(test.Name, func(t *testing.T) {
			var got []string
			child := &cobra.Command{Use: "kickstart", Run: func(cmd *cobra.Command, _ []string) {
				got = nextCommandArgs(cmd, test.Next, test.Port)
			}}
			root := newTestRoot()
			root.AddCommand(child)
			root.SetArgs(append([]string{"kickstart"}, test.Flags...))
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, test.Want) {
				t.Errorf("args = %v, want %v", got, test.Want)
			}
		})
	}
	manifest := testutil.RequiredNamesManifest{RequiredNames: document.NextArgs.RequiredNames}
	if err := testutil.ValidateRequiredNames(manifest, names, "next command"); err != nil {
		t.Fatal(err)
	}
}

// TestSetupServerLeavesOthersAlone covers a port something else already serves.
func TestSetupServerLeavesOthersAlone(t *testing.T) {
	document := loadKickstartSetupDocument(t)
	names := make([]string, 0, len(document.TakenPort.Cases))
	for _, test := range document.TakenPort.Cases {
		names = append(names, test.Name)
		t.Run(test.Name, func(t *testing.T) {
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, test.Answer)
			}))
			defer other.Close()
			address, err := url.Parse(other.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(address.Port())
			if err != nil {
				t.Fatal(err)
			}
			opened := 0
			server := &setupServer{cmd: kickstartWithFlags(t, test.Flags), port: port, openBrowser: func(string) error { opened++; return nil }}
			page, err := server.open(t.Context())
			server.stop()
			if used := err == nil && opened == 1; used != test.WantUsed {
				t.Errorf("used = %v (opened %d, error %v), want %v", used, opened, err, test.WantUsed)
			}
			opened = 0
			ran := false
			if err := runNextStep(server.cmd, onboarding.NextStepWebStart, server, kickstartSetupDeps{
				openBrowser: server.openBrowser,
				runNext:     func(*cobra.Command, []string) error { ran = true; return nil },
			}); err != nil {
				t.Fatal(err)
			}
			if (opened == 1) != test.WantUsed || ran == test.WantUsed {
				t.Errorf("open your sessions: opened %d pages, started a server = %v; want the running one used = %v", opened, ran, test.WantUsed)
			}
			if page.Ours {
				t.Error("setup says it started a server that was already there")
			}
			if _, served := api.ServedLoopbackAddr(port); !served {
				t.Error("a server setup did not start was stopped")
			}
		})
	}
	manifest := testutil.RequiredNamesManifest{RequiredNames: document.TakenPort.RequiredNames}
	if err := testutil.ValidateRequiredNames(manifest, names, "taken port"); err != nil {
		t.Fatal(err)
	}
}

// kickstartWithFlags is the kickstart command after its flags were read.
func kickstartWithFlags(t *testing.T, flags []string) *cobra.Command {
	t.Helper()
	root := newTestRoot()
	cmd := BuildKickstartCommand()
	root.AddCommand(cmd)
	cmd.SetContext(t.Context())
	if err := cmd.ParseFlags(flags); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// TestHeldOutputWaitsForTheScreen writes while the page is up and after it.
func TestHeldOutputWaitsForTheScreen(t *testing.T) {
	var terminal strings.Builder
	held := &heldOutput{to: &terminal}
	fmt.Fprint(held, "a warning. ")
	if terminal.Len() != 0 {
		t.Errorf("written over the page: %q", terminal.String())
	}
	held.release()
	fmt.Fprint(held, "after.")
	if got := terminal.String(); got != "a warning. after." {
		t.Errorf("after setup = %q", got)
	}
}

// TestTheNextCommandKeepsItsExitCode runs this test binary as the next command.
func TestTheNextCommandKeepsItsExitCode(t *testing.T) {
	const asChild = "PEASANT_TEST_EXIT_NOTHING_ATTEMPTED"
	if os.Getenv(asChild) != "" {
		os.Exit(defaults.ExitNothingAttempted.Int())
	}
	t.Setenv(asChild, "1")
	err := runPeasant(&cobra.Command{}, []string{"-test.run=^" + t.Name() + "$"})
	if got := exitCodeFor(err); got != defaults.ExitNothingAttempted {
		t.Errorf("exit code = %d (%v), want %d", got, err, defaults.ExitNothingAttempted)
	}
}
