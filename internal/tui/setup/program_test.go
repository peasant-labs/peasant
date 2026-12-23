package setup

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"strings"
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
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

//go:embed testdata/journeys.yaml
var journeysData []byte

const testLoginURL = "https://api.village.example.org/api/v1/auth/cli/login?port=17249&state=demo-state-0000-0000-0000-0000"

// journey is one way through setup. Its outside world is a few words: what the
// browser, the login, the scan and the import do.
type journey struct {
	Name     string   `yaml:"name"`
	Sizes    []string `yaml:"sizes"`
	Config   string   `yaml:"config"`
	LoggedIn bool     `yaml:"loggedIn"`
	Browser  string   `yaml:"browser"`
	Login    string   `yaml:"login"`
	Scan     string   `yaml:"scan"`
	Import   string   `yaml:"import"`
	Press    []string `yaml:"press"`
	// Meanwhile is written to the configuration file before the last press.
	Meanwhile    string   `yaml:"meanwhile"`
	WantShown    []string `yaml:"wantShown"`
	WantHidden   []string `yaml:"wantHidden"`
	WantAdmitted []string `yaml:"wantAdmitted"`
	WantSaved    *bool    `yaml:"wantSaved"`
	WantLeft     bool     `yaml:"wantLeft"`
	WantNext     string   `yaml:"wantNext"`
	WantScans    int      `yaml:"wantScans"`
	WantImports  int      `yaml:"wantImports"`
}

// world runs a program's commands. One that waits for something outside parks
// until its context ends, so a test never sleeps.
type world struct {
	t       *testing.T
	p       *Program
	results chan tea.Msg
	parked  chan context.Context
	waiting []context.Context
	left    bool
	scans   int
	imports int
}

func (w *world) park(ctx context.Context) error {
	w.parked <- ctx
	<-ctx.Done()
	return ctx.Err()
}

func (w *world) send(msg tea.Msg) {
	_, cmd := w.p.Update(msg)
	w.run(cmd)
}

func (w *world) run(cmds ...tea.Cmd) {
	pending := 0
	start := func(cmd tea.Cmd) {
		if cmd != nil {
			pending++
			go func() { w.results <- cmd() }()
		}
	}
	for _, cmd := range cmds {
		start(cmd)
	}
	for {
		var still []context.Context
		for _, ctx := range w.waiting {
			if ctx.Err() != nil {
				pending++
				continue
			}
			still = append(still, ctx)
		}
		w.waiting = still
		if pending == 0 {
			return
		}
		select {
		case ctx := <-w.parked:
			pending--
			w.waiting = append(w.waiting, ctx)
		case msg := <-w.results:
			pending--
			switch m := msg.(type) {
			case tea.BatchMsg:
				for _, cmd := range m {
					start(cmd)
				}
			case tea.QuitMsg:
				w.left = true
			default:
				// A blinking cursor asks for a new timer for ever.
				if m == nil || strings.HasPrefix(fmt.Sprintf("%T", m), "cursor.") {
					continue
				}
				_, cmd := w.p.Update(m)
				start(cmd)
			}
		case <-time.After(10 * time.Second):
			w.t.Fatal("setup is waiting for a command that never ends")
		}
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

func newWorld(t *testing.T, test journey) (*world, Source) {
	t.Helper()
	source, _ := testSource(t, test.Config)
	source.ClaudeInstalled = func() bool { return true }
	w := &world{t: t, results: make(chan tea.Msg, 64), parked: make(chan context.Context, 64)}
	now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w.p = New(Deps{
		Theme: theme.New(theme.ModeDark), Context: ctx, Source: source, Connected: test.LoggedIn, LoginWait: auth.LoginWaitWords(),
		Animation: animation.IngestAnimation(),
		Clock:     kickstart.ClockFunc(func() time.Time { return now }),
		Tick:      func(time.Duration, func(time.Time) tea.Msg) tea.Cmd { return nil },
		Browser: func(context.Context) (Page, error) {
			switch test.Browser {
			case "fails":
				return Page{}, errors.New("port 8690 is taken by another program")
			case "stops":
				ended := make(chan struct{})
				close(ended)
				return Page{URL: "http://localhost:8690/kickstart", Ours: true, Ended: ended}, nil
			case "running":
				return Page{URL: "http://localhost:8690/kickstart"}, nil
			}
			return Page{URL: "http://localhost:8690/kickstart", Ours: true}, nil
		},
		Login: func(ctx context.Context, onURL func(string)) (string, error) {
			onURL(testLoginURL)
			switch test.Login {
			case "waits":
				return "", w.park(ctx)
			case "refused":
				return "", &auth.LoginError{Failure: auth.LoginFailureDenied, LogPath: "/state/peasant/logs/login--error--2026-12-23T14-00-00.log"}
			}
			return "wren", nil
		},
		Scan: func(ctx context.Context, progress discovery.ScanProgress) (Found, error) {
			w.scans++
			found := testFound(t)
			found.Inventory = discovery.ProviderInventory{
				defaults.HarnessClaudeCode: {}, defaults.HarnessCodex: {},
				defaults.HarnessCursor: {State: discovery.DiscoveryFailed}, defaults.HarnessOpenCode: {State: discovery.DiscoveryUnavailable},
			}
			switch test.Scan {
			case "waits":
				progress.SetProgress(3, 12)
				return Found{}, w.park(ctx)
			case "empty":
				found.Listings = nil
			case "one":
				found.Listings = found.Listings[:1]
			case "fails":
				return Found{}, errors.New("the index of codex can't be read")
			}
			return found, nil
		},
		Import: func(listings []onboarding.SessionListing) (kickstart.IngestFunc, kickstart.ProgressSource) {
			return func(ctx context.Context) (*ftue.IngestResult, error) {
				w.imports++
				switch test.Import {
				case "waits":
					return nil, w.park(ctx)
				case "fails":
					return nil, errors.New("the disk is full")
				case "more":
					return &ftue.IngestResult{New: len(listings) + 2}, nil
				case "partly":
					return &ftue.IngestResult{New: 10, Errors: 2, Diagnostics: []ingest.DiagnosticEntry{{}}}, nil
				}
				return &ftue.IngestResult{New: len(listings)}, nil
			}, halfway
		},
	})
	// The spinner's ticks are timers. Nothing here needs them.
	w.p.spinning = true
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
					for _, press := range presses(entry) {
						w.send(press)
					}
				}
				if w.p.importing {
					w.p.observe(time.Date(2026, 12, 23, 14, 0, 12, 0, time.UTC))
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
	if test.WantSaved != nil {
		if _, err := os.Stat(source.ConfigPath); (err == nil) != *test.WantSaved {
			t.Errorf("configuration file: %v, want it written: %v", err, *test.WantSaved)
		}
	}
	if test.WantAdmitted != nil {
		if got := admitted(t, source, testFound(t)); strings.Join(got, " ") != strings.Join(test.WantAdmitted, " ") {
			t.Errorf("sessions the saved choice takes in = %v, want %v", got, test.WantAdmitted)
		}
	}
	if w.left != test.WantLeft {
		t.Errorf("left = %v, want %v\n%s", w.left, test.WantLeft, view)
	}
	if got := string(w.p.Outcome().Next); got != test.WantNext {
		t.Errorf("next command = %q, want %q", got, test.WantNext)
	}
	if test.WantScans != 0 && w.scans != test.WantScans {
		t.Errorf("scans = %d, want %d", w.scans, test.WantScans)
	}
	if w.imports != test.WantImports {
		t.Errorf("imports = %d, want %d", w.imports, test.WantImports)
	}
}
