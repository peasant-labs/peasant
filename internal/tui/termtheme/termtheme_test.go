package termtheme

import (
	"bytes"
	_ "embed"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

//go:embed testdata/answers.yaml
var answersYAML []byte

// recorder is the real program behind the question. It leaves on q.
type recorder struct {
	mode theme.Mode
	keys string
	size tea.WindowSizeMsg
}

func (r recorder) Init() tea.Cmd { return nil }
func (r recorder) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		r.size = msg
	case tea.KeyPressMsg:
		r.keys += msg.String()
		if action, ok := keymap.Match(keymap.Default(), msg, r); ok && action == keymap.ActionQuit {
			return r, tea.Quit
		}
	}
	return r, nil
}
func (r recorder) AvailableActions() []keymap.ActionID { return []keymap.ActionID{keymap.ActionQuit} }
func (r recorder) View() tea.View                      { return tea.NewView("the page") }

// asked is the terminal's side: it reports once that the question arrived.
type asked struct {
	mu      sync.Mutex
	written bytes.Buffer
	seen    chan struct{}
	once    sync.Once
}

func (a *asked) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.written.Write(p)
	if strings.Contains(a.written.String(), ansi.RequestBackgroundColor+ansi.RequestPrimaryDeviceAttributes) {
		a.once.Do(func() { close(a.seen) })
	}
	return len(p), nil
}

// TestAnswers runs a whole Bubble Tea program against each terminal, so the
// answer and the keys go through the parser they go through for a person.
func TestAnswers(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string   `yaml:"name"`
			Typed    string   `yaml:"typed"`
			Answer   []string `yaml:"answer"`
			Silent   bool     `yaml:"silent"`
			Later    string   `yaml:"later"`
			Want     string   `yaml:"want"`
			WantKeys string   `yaml:"wantKeys"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(answersYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if c.Silent != (len(c.Answer) == 0) {
				t.Fatal("a case answers or is silent, not both")
			}
			shown := make(chan struct{})
			// A terminal that answers must not be cut off by a slow test run.
			wait := time.Minute
			if c.Silent {
				wait = 20 * time.Millisecond
			}
			program := model{wait: wait, mode: theme.ModeDark, build: func(th theme.Theme) tea.Model {
				close(shown)
				return recorder{mode: th.Mode}
			}}
			keyboard, typing := io.Pipe()
			terminal := &asked{seen: make(chan struct{})}
			ctx := t.Context()
			running := tea.NewProgram(program, tea.WithContext(ctx), tea.WithInput(keyboard), tea.WithOutput(terminal),
				tea.WithWindowSize(80, 24), tea.WithoutSignalHandler())
			go func() {
				send := func(text string) {
					if text != "" {
						_, _ = io.WriteString(typing, text)
					}
				}
				send(c.Typed)
				wake(ctx.Done(), terminal.seen)
				for _, piece := range c.Answer {
					send(piece)
				}
				wake(ctx.Done(), shown)
				send(c.Later)
				send("q")
			}()
			final, err := running.Run()
			if err != nil {
				t.Fatal(err)
			}
			got, ok := Unwrap(final).(recorder)
			if !ok {
				t.Fatalf("final model is %T", Unwrap(final))
			}
			if got.mode.String() != c.Want || got.keys != c.WantKeys {
				t.Errorf("theme %q with keys %q, want %q with %q", got.mode, got.keys, c.Want, c.WantKeys)
			}
			if got.size.Width != 80 {
				t.Errorf("the page was never told its size: %+v", got.size)
			}
		})
	}
}

func wake(stop <-chan struct{}, ready <-chan struct{}) {
	select {
	case <-stop:
	case <-ready:
	}
}

// TestUnwrapBeforeAnAnswer covers a program that stopped while it waited.
func TestUnwrapBeforeAnAnswer(t *testing.T) {
	t.Parallel()
	final := Unwrap(Ask(func(th theme.Theme) tea.Model { return recorder{mode: th.Mode} }))
	if got, ok := final.(recorder); !ok || got.mode != theme.ModeDark {
		t.Errorf("Unwrap = %#v, want a dark page", final)
	}
	if got := Unwrap(recorder{keys: "q"}); got != tea.Model(recorder{keys: "q"}) {
		t.Errorf("Unwrap changed a model Ask did not make: %#v", got)
	}
}
