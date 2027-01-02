package setup

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testkit/teadrive"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/theme"
	"github.com/peasant-labs/schema/route"
)

//go:embed testdata/journeys.yaml
var journeysData []byte

var testLoginURL = "https://api.village.example.org" + route.VillageCliLogin.Pattern() + "?port=17249&state=demo-state-0000-0000-0000-0000"

// outcome is how one of setup's outside calls ends in a journey. The empty
// value is a call that works.
type outcome string

const (
	callWaits   outcome = "waits"
	callFails   outcome = "fails"
	loginDenied outcome = "refused"
	// loginAlready is a login saved on this computer since setup opened.
	loginAlready outcome = "already"
	// serverRunning is a browser page served before setup began, and
	// serverStops one whose server is stopped from elsewhere.
	serverRunning outcome = "running"
	serverStops   outcome = "stops"
	scanEmpty     outcome = "empty"
	scanOne       outcome = "one"
	// importMore brings more sessions than were chosen, and importPartly fewer.
	importMore   outcome = "more"
	importPartly outcome = "partly"
	// importFull stores some sessions and then meets a full disk. importNoRoom
	// can't even make its folder.
	importFull   outcome = "full"
	importNoRoom outcome = "no-room"
	// importInterrupted is a stopped import that fails in its own words, as a
	// database read does.
	importInterrupted outcome = "interrupted"
	// importWasDone is an import whose last session was in when the stop landed.
	importWasDone outcome = "was-done"
)

// journey is one way through setup. Its outside world is a few words: what the
// browser, the login, the scan and the import do.
type journey struct {
	Name     string   `yaml:"name"`
	Sizes    []string `yaml:"sizes"`
	Config   string   `yaml:"config"`
	LoggedIn bool     `yaml:"loggedIn"`
	// ReadOnlyFolder is a configuration folder nothing can be written in.
	ReadOnlyFolder bool    `yaml:"readOnlyFolder"`
	Browser        outcome `yaml:"browser"`
	Login          outcome `yaml:"login"`
	Scan           outcome `yaml:"scan"`
	// ScanAgain is every scan after the first, when it goes another way.
	ScanAgain outcome `yaml:"scanAgain"`
	// ScanEnds is how a scan that waits ends, after FoundAfter presses.
	ScanEnds outcome  `yaml:"scanEnds"`
	Import   outcome  `yaml:"import"`
	Press    []string `yaml:"press"`
	// ClaudeAbsent is a computer without Claude Code's folder.
	ClaudeAbsent bool `yaml:"claudeAbsent"`
	// Absent are the harnesses this computer doesn't have.
	Absent []defaults.Harness `yaml:"absent"`
	// Finds keeps only one harness's sessions.
	Finds defaults.Harness `yaml:"finds"`
	// Gone are project folders that are no longer on this computer.
	Gone []string `yaml:"gone"`
	// The counts below are presses: after so many, the login is saved by
	// someone else, a scan that waits ends, and the window shrinks to 52x16.
	ConnectsAfter int `yaml:"connectsAfter"`
	FoundAfter    int `yaml:"foundAfter"`
	ShrinkAfter   int `yaml:"shrinkAfter"`
	// Later is how long nothing happens after the last press.
	Later time.Duration `yaml:"later"`
	// Hurried is how many of the last presses come at once, before a person can
	// have read what the one before them brought.
	Hurried int `yaml:"hurried"`
	// Meanwhile is written to the configuration file before the last press.
	Meanwhile  string   `yaml:"meanwhile"`
	WantShown  []string `yaml:"wantShown"`
	WantHidden []string `yaml:"wantHidden"`
	// WantUnbroken is shown whole on one row, so it can be copied.
	WantUnbroken string   `yaml:"wantUnbroken"`
	WantAdmitted []string `yaml:"wantAdmitted"`
	WantSaved    *bool    `yaml:"wantSaved"`
	// WantInFile and WantNotInFile are text of the configuration file at the end.
	WantInFile    []string `yaml:"wantInFile"`
	WantNotInFile []string `yaml:"wantNotInFile"`
	WantLeft      bool     `yaml:"wantLeft"`
	WantNext      string   `yaml:"wantNext"`
	// WantNothingToReport is an import whose warnings are not printed later.
	WantNothingToReport bool `yaml:"wantNothingToReport"`
	WantScans           int  `yaml:"wantScans"`
	WantImports         int  `yaml:"wantImports"`
}

const readingTime = 2 * time.Second

// world is a program and what it did outside itself.
type world struct {
	*teadrive.Driver
	t       *testing.T
	p       *Program
	scans   int
	imports int
	// connected is read by the program and set by its login.
	connected atomic.Bool
	retention *int
	now       time.Time
}

// press sends one entry of a journey, after the time a person takes to read
// what is on screen.
func (w *world) press(entry string) {
	w.t.Helper()
	w.now = w.now.Add(readingTime)
	w.hurry(entry)
}

// hurry sends one entry at the moment of the last one.
func (w *world) hurry(entry string) {
	w.t.Helper()
	for _, press := range presses(entry) {
		w.send(press)
	}
}

func (w *world) send(msg tea.Msg) {
	w.t.Helper()
	if err := w.Send(msg); err != nil {
		w.t.Fatal(err)
	}
}

// progressAt is a pipeline partway through its work.
type progressAt map[ingest.Stage]ingest.StageProgress

func (p progressAt) Snapshot() map[ingest.Stage]ingest.StageProgress { return p }
func (p progressAt) Reset()                                          {}

var halfway = progressAt{
	ingest.StageDiscover: {Started: true, Ended: true, Done: 12, Total: 12},
	ingest.StageDiff:     {Started: true, Ended: true, Done: 12, Total: 12},
	ingest.StageFilter:   {Started: true, Ended: true, Done: 12, Total: 12},
	ingest.StageExtract:  {Started: true, Done: 7, Total: 12, BytesDone: 41 << 20, BytesTotal: 70 << 20},
}

// bodies previews a row as its own ID.
type bodies struct{}

func (bodies) Body(id string) (kit.PreviewBody, error) { return rowBody(id), nil }

type rowBody string

func (b rowBody) Render(int) string { return "preview of " + string(b) }

// found is what a scan of the journey's computer ends with.
func (j journey) found(t *testing.T) Found {
	t.Helper()
	found := testFound(t)
	found.Inventory = discovery.ProviderInventory{
		defaults.HarnessClaudeCode: {}, defaults.HarnessCodex: {},
		defaults.HarnessCursor: {State: discovery.DiscoveryFailed}, defaults.HarnessOpenCode: {State: discovery.DiscoveryUnavailable},
	}
	for _, harness := range j.Absent {
		found.Inventory[harness] = discovery.ProviderDiscovery{Absent: true}
	}
	found.Preview = func(kickstart.ListingPreviewContextSource) kit.BodySource { return bodies{} }
	if j.Finds != "" {
		found.Listings = slices.DeleteFunc(found.Listings, func(listing onboarding.SessionListing) bool {
			return defaults.Harness(listing.Harness) != j.Finds
		})
	}
	return found
}

// scanned is what a scan with this outcome answers.
func (j journey) scanned(t *testing.T, ends outcome) (Found, error) {
	t.Helper()
	found := j.found(t)
	switch ends {
	case scanEmpty:
		found.Listings = nil
	case scanOne:
		found.Listings = found.Listings[:1]
	case callFails:
		return Found{}, errors.New("the index of codex can't be read")
	}
	return found, nil
}

func newWorld(t *testing.T, test journey) (*world, Source) {
	t.Helper()
	source, retention := testSource(t, test.Config)
	if test.ReadOnlyFolder {
		if os.Geteuid() == 0 {
			t.Skip("root writes in a read-only folder")
		}
		folder := filepath.Dir(source.ConfigPath)
		if err := os.Chmod(folder, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	}
	source.ClaudeInstalled = func() bool { return !test.ClaudeAbsent }
	source.Paths = plainPaths(test.Gone)
	w := &world{t: t, retention: retention, now: time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)}
	w.connected.Store(test.LoggedIn)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w.p = New(Deps{
		Theme: theme.New(theme.ModeDark), Context: ctx, Source: source, Connected: w.connected.Load, LoginWait: auth.LoginWaitWords(),
		Animation: animation.IngestAnimation(),
		Clock:     kickstart.ClockFunc(func() time.Time { return w.now }),
		Tick:      func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		Browser: func(context.Context) (Page, error) {
			switch test.Browser {
			case callFails:
				return Page{}, errors.New("port 8690 is taken by another program")
			case serverStops:
				ended := make(chan struct{})
				close(ended)
				return Page{URL: "http://localhost:8690/kickstart", Ours: true, Ended: ended}, nil
			case serverRunning:
				return Page{URL: "http://localhost:8690/kickstart"}, nil
			}
			return Page{URL: "http://localhost:8690/kickstart", Ours: true}, nil
		},
		Login: func(ctx context.Context, onURL func(string)) (string, error) {
			onURL(testLoginURL)
			switch test.Login {
			case callWaits:
				return "", w.Park(ctx)
			case loginDenied:
				return "", &auth.LoginError{Failure: auth.LoginFailureDenied, LogPath: "/state/peasant/logs/login--error--2026-12-23T14-00-00.log"}
			case loginAlready:
				w.connected.Store(true)
				return "", errors.New("already logged in as wren (use 'peasant village logout' first)")
			}
			w.connected.Store(true)
			return "wren", nil
		},
		Scan: func(ctx context.Context, progress discovery.ScanProgress) (Found, error) {
			w.scans++
			ends := test.Scan
			if w.scans > 1 && test.ScanAgain != "" {
				ends = test.ScanAgain
			}
			if ends == callWaits {
				progress.SetProgress(3, 12)
				return Found{}, w.Park(ctx)
			}
			return test.scanned(t, ends)
		},
		Import: func(listings []onboarding.SessionListing) (kickstart.IngestFunc, kickstart.ProgressSource) {
			return func(ctx context.Context) (*ftue.IngestResult, error) {
				w.imports++
				switch test.Import {
				case callWaits:
					return nil, w.Park(ctx)
				case callFails:
					return nil, errors.New("another harvest is running")
				case importInterrupted:
					_ = w.Park(ctx)
					return nil, errors.New("read the stored sessions: interrupted (9)")
				case importWasDone:
					_ = w.Park(ctx)
					return &ftue.IngestResult{New: len(listings)}, nil
				case importMore:
					return &ftue.IngestResult{New: len(listings) + 2}, nil
				case importFull:
					return &ftue.IngestResult{New: 10, Errors: 16, DiskFull: true}, nil
				case importNoRoom:
					return nil, fmt.Errorf("pipeline failed: pipeline start: %w", &fs.PathError{Op: "mkdir", Path: "/data/peasant/peasant-sync", Err: syscall.ENOSPC})
				case importPartly:
					return &ftue.IngestResult{New: 10, Errors: 2, Diagnostics: []ingest.DiagnosticEntry{{}}}, nil
				}
				return &ftue.IngestResult{New: len(listings)}, nil
			}, halfway
		},
	})
	// The spinner's ticks are timers. Nothing here needs them.
	w.p.spinning = true
	w.Driver = teadrive.New(w.p)
	return w, source
}

// dense drops every space, so words read the same wherever a row breaks.
func dense(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, text)
}

func TestJourneys(t *testing.T) {
	var fixture struct {
		RequiredNames []string  `yaml:"requiredNames"`
		Cases         []journey `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(journeysData, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		sizes := test.Sizes
		if len(sizes) == 0 {
			// The smallest window setup takes, a usual one, and a big one.
			sizes = []string{fmt.Sprintf("%dx%d", MinWidth, MinHeight), "80x24", "120x40"}
		}
		for _, size := range sizes {
			t.Run(test.Name+"/"+size, func(t *testing.T) {
				var width, height int
				if _, err := fmt.Sscanf(size, "%dx%d", &width, &height); err != nil {
					t.Fatal(err)
				}
				w, source := newWorld(t, test)
				w.send(tea.WindowSizeMsg{Width: width, Height: height})
				for i, entry := range test.Press {
					if i == len(test.Press)-1 && test.Meanwhile != "" {
						if err := os.WriteFile(source.ConfigPath, []byte(test.Meanwhile), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					if i < len(test.Press)-test.Hurried {
						w.press(entry)
					} else {
						w.hurry(entry)
					}
					switch i + 1 {
					case test.ConnectsAfter:
						w.connected.Store(true)
					case test.FoundAfter:
						found, err := test.scanned(t, test.ScanEnds)
						w.send(scanDoneMsg{epoch: w.p.scanEpoch, found: found, err: err})
					case test.ShrinkAfter:
						width, height = 52, 16
						w.send(tea.WindowSizeMsg{Width: width, Height: height})
					}
				}
				w.now = w.now.Add(test.Later)
				if w.p.importing {
					w.p.observe(w.now.Add(12 * time.Second))
				}
				w.check(test, source, width, height)
			})
		}
	}
}

func (w *world) check(test journey, source Source, width, height int) {
	t := w.t
	t.Helper()
	view := ansi.Strip(w.p.render())
	rows := strings.Split(view, "\n")
	if len(rows) != height {
		t.Errorf("%d rows, want %d\n%s", len(rows), height, view)
	}
	for _, row := range rows {
		if got := ansi.StringWidth(row); got != width {
			t.Errorf("a row is %d wide, want %d: %q", got, width, row)
		}
	}
	for _, want := range test.WantShown {
		if !strings.Contains(dense(view), dense(want)) {
			t.Errorf("not on screen: %q\n%s", want, view)
		}
	}
	for _, hidden := range test.WantHidden {
		if strings.Contains(dense(view), dense(hidden)) {
			t.Errorf("still on screen: %q\n%s", hidden, view)
		}
	}
	if test.WantUnbroken != "" && !strings.Contains(view, test.WantUnbroken) {
		t.Errorf("not whole on one row: %q\n%s", test.WantUnbroken, view)
	}
	if test.WantSaved != nil {
		if _, err := os.Stat(source.ConfigPath); (err == nil) != *test.WantSaved {
			t.Errorf("configuration file: %v, want it written: %v", err, *test.WantSaved)
		}
	}
	if len(test.WantInFile)+len(test.WantNotInFile) > 0 {
		saved, err := os.ReadFile(source.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range test.WantInFile {
			if !strings.Contains(string(saved), want) {
				t.Errorf("the configuration file does not hold %q:\n%s", want, saved)
			}
		}
		for _, hidden := range test.WantNotInFile {
			if strings.Contains(string(saved), hidden) {
				t.Errorf("the configuration file holds %q:\n%s", hidden, saved)
			}
		}
	}
	if test.WantAdmitted != nil {
		if got := admitted(t, source, testFound(t)); strings.Join(got, " ") != strings.Join(test.WantAdmitted, " ") {
			t.Errorf("sessions the saved choice takes in = %v, want %v", got, test.WantAdmitted)
		}
	}
	if w.Left != test.WantLeft {
		t.Errorf("left = %v, want %v\n%s", w.Left, test.WantLeft, view)
	}
	if got := string(w.p.Outcome().Next); got != test.WantNext {
		t.Errorf("next command = %q, want %q", got, test.WantNext)
	}
	if test.WantNothingToReport && w.p.Outcome().Result != nil {
		t.Errorf("an import's result is left to report: %+v", w.p.Outcome().Result)
	}
	if test.WantScans != 0 && w.scans != test.WantScans {
		t.Errorf("scans = %d, want %d", w.scans, test.WantScans)
	}
	if w.imports != test.WantImports {
		t.Errorf("imports = %d, want %d", w.imports, test.WantImports)
	}
}

// at returns a program after some presses, with nothing running.
func at(t *testing.T, test journey) *world {
	t.Helper()
	w, _ := newWorld(t, test)
	w.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	for _, entry := range test.Press {
		w.press(entry)
	}
	return w
}

var (
	toReview = []string{"down", "enter", "enter", "down", "down", "enter"}
	toList   = []string{"down", "enter", "enter", "down", "down", "enter", "enter", "down", "enter"}
)

// TestEnterTwiceSavesOnce presses enter again before the save answers.
func TestEnterTwiceSavesOnce(t *testing.T) {
	w := at(t, journey{Press: append(slices.Clone(toList), "shift+g", "down", "down")})
	if first := w.p.update(keyNames["enter"]); first == nil || !w.p.saving {
		t.Fatal("enter on the import row did not start a save")
	}
	if second := w.p.update(keyNames["enter"]); second != nil {
		t.Error("a second enter started something while the save was still running")
	}
}

// TestASaveAnswersTheLeavingQuestion asks to leave while a save is running.
func TestASaveAnswersTheLeavingQuestion(t *testing.T) {
	w := at(t, journey{Press: toReview})
	save := w.p.update(keyNames["enter"])
	w.p.update(keyNames["ctrl+c"])
	if !w.p.leaving {
		t.Fatal("ctrl+c during a save did not ask first")
	}
	w.send(save())
	if w.p.leaving || w.p.screen != screenSessions {
		t.Errorf("leaving = %v on screen %d; the steps are saved, so there is nothing to ask", w.p.leaving, w.p.screen)
	}
}

// TestASaveWritesWhatTheReviewShowed ends the scan between the enter that saves
// and the save itself. The review showed Claude Code's period, so it is written.
func TestASaveWritesWhatTheReviewShowed(t *testing.T) {
	test := journey{Scan: callWaits, Finds: defaults.HarnessCodex, Press: toReview}
	w := at(t, test)
	save := w.p.update(keyNames["enter"])
	w.p.update(scanDoneMsg{epoch: w.p.scanEpoch, found: test.found(t)})
	w.send(save())
	if *w.retention != onboarding.NeverExpireDays {
		t.Errorf("Claude Code's period = %d, want the %d the review showed", *w.retention, onboarding.NeverExpireDays)
	}
}

// TestALateLayoutLeavesTheLastPageAlone skips before the found sessions are
// laid out.
func TestALateLayoutLeavesTheLastPageAlone(t *testing.T) {
	w := at(t, journey{Press: append(slices.Clone(toReview), "enter", "down", "down", "enter", "down")})
	before := w.p.cursor
	w.send(choiceMsg{epoch: w.p.scanEpoch, choice: w.p.choice})
	if w.p.screen != screenDone || w.p.cursor != before {
		t.Errorf("the cursor moved from row %d to %d", before, w.p.cursor)
	}
}
