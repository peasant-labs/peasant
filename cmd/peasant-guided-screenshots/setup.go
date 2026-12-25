//go:build guided_screenshots

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testkit/teadrive"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/setup"
	"github.com/peasant-labs/schema/route"
)

// setupOutcome is how one of setup's outside calls ends in a capture. The
// empty value is a call that works.
type setupOutcome string

const (
	setupWorks setupOutcome = ""
	setupWaits setupOutcome = "waits"
	setupFails setupOutcome = "fails"
	// setupEmpty is a scan that finds no sessions.
	setupEmpty setupOutcome = "empty"
	// setupLate is a scan that ends after the state's last press.
	setupLate setupOutcome = "after-the-keys"
)

func (o setupOutcome) valid() bool {
	switch o {
	case setupWorks, setupWaits, setupFails, setupEmpty, setupLate:
		return true
	default:
		return false
	}
}

type setupStateFixture struct {
	Key    string       `yaml:"key"`
	Login  setupOutcome `yaml:"login"`
	Scan   setupOutcome `yaml:"scan"`
	Import setupOutcome `yaml:"import"`
	// Gone are the sessions' project folders that are no longer on this computer.
	Gone  []string `yaml:"gone"`
	Press []string `yaml:"press"`
	// Later is how long nothing happens after the last press.
	Later        time.Duration `yaml:"later"`
	WantContains []string      `yaml:"wantContains"`
	WantAbsent   []string      `yaml:"wantAbsent"`
}

// setupFixture is the terminal setup's sheets. Every state is captured in both
// themes and at both sizes, so the fixture names states and not captures. The
// sessions are the selection sheet's.
type setupFixture struct {
	RequiredStates []string            `yaml:"requiredStates"`
	States         []setupStateFixture `yaml:"states"`
}

func validateSetupFixture(fixture setupFixture) error {
	present := make(map[string]bool, len(fixture.States))
	for _, state := range fixture.States {
		named := state.Key != "" && !present[state.Key]
		outcomes := state.Login.valid() && state.Scan.valid() && state.Import.valid()
		if !named || !outcomes || !nonEmptyStrings(state.WantContains) {
			return fmt.Errorf("screenshot fixture has an unnamed, duplicate, or invalid setup state %q", state.Key)
		}
		present[state.Key] = true
	}
	return requireNames("setup state", fixture.RequiredStates, present)
}

func renderSetupSheet(directory string, sheet sheetFixture, fixture setupFixture, selection selectionFixture) (string, []sheetRow, error) {
	var rows []string
	var metadata []sheetRow
	for index, state := range fixture.States {
		pair := make([]terminalCapture, 0, 2)
		for _, size := range []viewportFixture{{Width: 80, Height: 24}, {Width: 120, Height: 40}} {
			name := fmt.Sprintf("setup-%s-%s-%dx%d", state.Key, sheet.Theme, size.Width, size.Height)
			view, err := renderSetupCapture(filepath.Join(directory, name), index, state, sheet.Theme, size, selection)
			if err != nil {
				return "", nil, fmt.Errorf("render setup capture %q: %w", name, err)
			}
			if err := validateTerminalCapture(name, view, size.Width, size.Height, state.WantContains, state.WantAbsent); err != nil {
				return "", nil, err
			}
			pair = append(pair, terminalCapture{name: name, view: view})
		}
		row := joinCapturePair(pair[0], pair[1])
		rows = append(rows, row)
		metadata = append(metadata, sheetRow{label: fmt.Sprintf("setup state %q (%s)", state.Key, sheet.Theme), lines: strings.Count(row, "\n") + 1})
	}
	return renderContactSheet(sheet.Title, rows), metadata, nil
}

// renderSetupCapture mounts the terminal setup, presses the state's keys and
// returns what is on screen. Everything outside the program is synthetic.
func renderSetupCapture(directory string, index int, state setupStateFixture, mode captureTheme, size viewportFixture, selection selectionFixture) (string, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listings, err := listingsWithHarnessTranscripts(directory, index, selection)
	if err != nil {
		return "", err
	}
	var driver *teadrive.Driver
	th := captureThemeValue(mode)
	configPath := filepath.Join(directory, "config.yaml")
	now := timeDateForCapture()
	ticked := false
	scanning, endScan := context.WithCancel(ctx)
	defer endScan()

	program := setup.New(setup.Deps{
		Theme: th, Context: ctx, LoginWait: auth.LoginWaitWords(),
		Animation: animation.IngestAnimation(),
		Clock:     kickstart.ClockFunc(func() time.Time { return now }),
		Tick: func(_ time.Duration, message func(time.Time) tea.Msg) tea.Cmd {
			if ticked {
				return nil
			}
			ticked = true
			return func() tea.Msg { return message(now.Add(12 * time.Second)) }
		},
		Source: setup.Source{
			ConfigPath: configPath,
			Load: func() (*config.Config, error) {
				return config.Load(configPath, &ingest.OSFileSystem{}, &ingest.ExecGitResolver{})
			},
			RetentionNow:    func() (int, bool) { return 0, false },
			Retention:       func(int) error { return nil },
			ClaudeInstalled: func() bool { return true },
			Stored:          func(context.Context) ([]store.IngestedSessionRow, error) { return nil, nil },
			Paths:           captureGonePaths(state.Gone),
			Repositories:    newCaptureRepositoryResolver(selection.Repositories),
		},
		Browser: func(context.Context) (setup.Page, error) {
			return setup.Page{URL: "http://localhost:8690/kickstart", Ours: true}, nil
		},
		Login: func(_ context.Context, onURL func(string)) (string, error) {
			onURL("https://api.village.example.org" + route.VillageCliLogin.Pattern() + "?port=17249&state=demo-state-0000-0000-0000-0000")
			switch state.Login {
			case setupWaits:
				return "", driver.Park(ctx)
			case setupFails:
				return "", &auth.LoginError{Failure: auth.LoginFailureDenied, LogPath: "/home/wren/.local/state/peasant/logs/login--error--2026-01-01T00-00-00.log"}
			}
			return "wren", nil
		},
		Scan: func(_ context.Context, progress discovery.ScanProgress) (setup.Found, error) {
			found := setup.Found{
				Listings: listings, Subagents: captureSubagentRelation(selection),
				Inventory: discovery.ProviderInventory{
					defaults.HarnessClaudeCode: {}, defaults.HarnessPi: {},
					defaults.HarnessCursor: {State: discovery.DiscoveryFailed},
				},
			}
			switch state.Scan {
			case setupWaits:
				progress.SetProgress(3, 9)
				return setup.Found{}, driver.Park(ctx)
			case setupLate:
				progress.SetProgress(3, 9)
				_ = driver.Park(scanning)
			case setupFails:
				return setup.Found{}, errors.New("the index of codex can't be read")
			case setupEmpty:
				found.Listings = nil
				found.Inventory = discovery.ProviderInventory{defaults.HarnessClaudeCode: {}, defaults.HarnessCodex: {Absent: true}}
			}
			turns := kickstart.NewSourceTurns(&ingest.OSFileSystem{}, listings)
			found.Preview = func(contexts kickstart.ListingPreviewContextSource) kit.BodySource {
				return kickstart.NewListingPreview(th, listings, storedThenHarnessTurns(selection.Transcripts, turns),
					kickstart.WithListingPreviewContextSource(contexts), kickstart.WithDiscoveryInventory(found.Inventory),
					kickstart.WithPreviewClock(captureClock))
			}
			return found, nil
		},
		Import: func(listings []onboarding.SessionListing) (kickstart.IngestFunc, kickstart.ProgressSource) {
			return func(context.Context) (*ftue.IngestResult, error) {
				switch state.Import {
				case setupWaits:
					return nil, driver.Park(ctx)
				case setupFails:
					return &ftue.IngestResult{New: 10, Errors: 16, DiskFull: true}, nil
				}
				// The scan's listings hold one session the list never offers.
				return &ftue.IngestResult{New: len(listings)}, nil
			}, setupImportHalfway
		},
	})
	driver = teadrive.New(program)
	if err := driver.Send(tea.WindowSizeMsg{Width: size.Width, Height: size.Height}); err != nil {
		return "", err
	}
	for _, entry := range state.Press {
		// A person reads what is on screen before the next key.
		now = now.Add(2 * time.Second)
		for _, press := range setupPresses(entry) {
			if err := driver.Send(press); err != nil {
				return "", err
			}
		}
	}
	endScan()
	now = now.Add(state.Later)
	// Any message lets the driver run what the end of the scan brings.
	if err := driver.Send(tea.WindowSizeMsg{Width: size.Width, Height: size.Height}); err != nil {
		return "", err
	}
	return program.View().Content, nil
}

// captureGonePaths resolves every folder but the ones it names.
type captureGonePaths []string

func (gone captureGonePaths) Resolve(dir string) (ingest.ClonePath, error) {
	if slices.Contains(gone, dir) {
		return "", fmt.Errorf("resolve %q: %w", dir, fs.ErrNotExist)
	}
	return capturePathResolver{}.Resolve(dir)
}

// setupPresses reads one press of the fixture: a named key, or text typed one
// letter at a time.
func setupPresses(entry string) []tea.KeyPressMsg {
	switch defaults.Key(entry) {
	case defaults.KeyEnter:
		return []tea.KeyPressMsg{{Code: tea.KeyEnter}}
	case defaults.KeyDown:
		return []tea.KeyPressMsg{{Code: tea.KeyDown}}
	}
	var out []tea.KeyPressMsg
	for _, letter := range entry {
		out = append(out, tea.KeyPressMsg{Code: letter, Text: string(letter)})
	}
	return out
}

type setupImportProgress map[ingest.Stage]ingest.StageProgress

func (p setupImportProgress) Snapshot() map[ingest.Stage]ingest.StageProgress { return p }
func (p setupImportProgress) Reset()                                          {}

var setupImportHalfway = setupImportProgress{
	ingest.StageDiscover: {Started: true, Ended: true, Done: 9, Total: 9},
	ingest.StageDiff:     {Started: true, Ended: true, Done: 9, Total: 9},
	ingest.StageFilter:   {Started: true, Ended: true, Done: 9, Total: 9},
	ingest.StageExtract:  {Started: true, Done: 5, Total: 9, BytesDone: 41 << 20, BytesTotal: 70 << 20},
}
