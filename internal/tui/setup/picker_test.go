package setup

import (
	"context"
	_ "embed"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

//go:embed testdata/picker.yaml
var pickerData []byte

// keyNames are the keys a fixture can press by name. Any other entry is typed.
var keyNames = map[string]tea.KeyPressMsg{
	"enter": {Code: tea.KeyEnter}, "tab": {Code: tea.KeyTab}, "esc": {Code: tea.KeyEscape}, "backspace": {Code: tea.KeyBackspace},
	"up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown}, "left": {Code: tea.KeyLeft}, "right": {Code: tea.KeyRight},
	"shift+b": {Code: 'b', ShiftedCode: 'B', Text: "B", Mod: tea.ModShift},
	"shift+g": {Code: 'g', ShiftedCode: 'G', Text: "G", Mod: tea.ModShift},
	"ctrl+c":  {Code: 'c', Mod: tea.ModCtrl}, "ctrl+o": {Code: 'o', Mod: tea.ModCtrl}, "ctrl+p": {Code: 'p', Mod: tea.ModCtrl},
}

func presses(entry string) []tea.KeyPressMsg {
	if press, ok := keyNames[entry]; ok {
		return []tea.KeyPressMsg{press}
	}
	var out []tea.KeyPressMsg
	for _, r := range entry {
		out = append(out, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return out
}

func TestPicker(t *testing.T) {
	t.Setenv("HOME", "/home/wren") // Where the fixture's sessions ran.
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name        string   `yaml:"name"`
			Saved       string   `yaml:"saved"`
			Gone        []string `yaml:"gone"`
			Height      int      `yaml:"height"`
			Press       []string `yaml:"press"`
			WantCursor  string   `yaml:"wantCursor"`
			WantChosen  *int     `yaml:"wantChosen"`
			WantLeftOut []string `yaml:"wantLeftOut"`
			WantShown   []string `yaml:"wantShown"`
			WantHidden  []string `yaml:"wantHidden"`
			WantStart   bool     `yaml:"wantStart"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(pickerData, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			saved := test.Saved
			if saved == "" {
				saved = "version: 1\n"
			}
			source, _ := testSource(t, saved)
			source.Paths = plainPaths(test.Gone)
			picked, err := openChoice(context.Background(), source, testFound(t))
			if err != nil {
				t.Fatal(err)
			}
			p := newPicker(theme.New(theme.ModeDark), picked.forest)
			height := test.Height
			if height == 0 {
				height = 40
			}
			p.SetSize(72, height)
			p.Focus()
			for _, entry := range test.Press {
				for _, press := range presses(entry) {
					p.Update(press)
				}
			}
			view := ansi.Strip(p.View())
			lines := strings.Split(view, "\n")
			if len(lines) > height {
				t.Errorf("view has %d rows, more than its %d", len(lines), height)
			}
			for _, line := range lines {
				if width := ansi.StringWidth(line); width > 72 {
					t.Errorf("row is %d wide: %q", width, line)
				}
			}
			if test.WantCursor != "" {
				label := p.byID[p.cursor].Label
				if p.cursor == importRow {
					label = "import"
				}
				if label != test.WantCursor {
					t.Errorf("cursor on %q, want %q", label, test.WantCursor)
				}
			}
			if test.WantChosen != nil && len(p.ids()) != *test.WantChosen {
				t.Errorf("chosen = %d %v, want %d", len(p.ids()), p.ids(), *test.WantChosen)
			}
			for _, id := range test.WantLeftOut {
				if slices.Contains(p.ids(), id) {
					t.Errorf("%s is still chosen", id)
				}
			}
			for _, want := range test.WantShown {
				if !strings.Contains(view, want) {
					t.Errorf("not on screen: %q\n%s", want, view)
				}
			}
			for _, hidden := range test.WantHidden {
				if strings.Contains(view, hidden) {
					t.Errorf("still on screen: %q\n%s", hidden, view)
				}
			}
			if p.start != test.WantStart {
				t.Errorf("start = %v, want %v", p.start, test.WantStart)
			}
		})
	}
}

// TestATitleStaysOnItsRow lists a session whose title breaks its line and
// carries an escape code. Harnesses write titles; setup only shows them.
func TestATitleStaysOnItsRow(t *testing.T) {
	p := newPicker(theme.New(theme.ModeDark), onboarding.Forest{Nodes: []onboarding.Node{
		{ID: "a", Kind: onboarding.NodeKindSession, Harness: defaults.HarnessOpenCode, Label: "Fix the\nbuild\x1b[2J now"},
	}})
	p.SetSize(72, 20)
	if view := ansi.Strip(p.View()); !strings.Contains(view, "Fix the build now") {
		t.Errorf("the title is not on one row:\n%s", view)
	}
	if strings.Contains(p.View(), "\x1b[2J") {
		t.Error("a title's escape code reaches the terminal")
	}
}

// TestTheCursorRowIsShaded reads the ground of the cursor's row and of the row
// under it.
func TestTheCursorRowIsShaded(t *testing.T) {
	for _, mode := range []theme.Mode{theme.ModeDark, theme.ModeLight} {
		th := theme.New(mode)
		p := newPicker(th, onboarding.Forest{Nodes: []onboarding.Node{
			{ID: "a", Kind: onboarding.NodeKindSession, Harness: defaults.HarnessCodex, Label: "one"},
			{ID: "b", Kind: onboarding.NodeKindSession, Harness: defaults.HarnessCodex, Label: "two"},
		}})
		p.SetSize(72, 20)
		// A padding cell of a shaded row, exactly as the terminal gets it.
		ground := strings.TrimSuffix(th.Styles().SurfaceHover.Render(" "), " \x1b[m")
		for _, line := range strings.Split(p.View(), "\n") {
			if strings.Contains(line, "one") && !strings.Contains(line, ground) {
				t.Errorf("%s: the cursor's row is not shaded: %q", mode, line)
			}
			if strings.Contains(line, "two") && strings.Contains(line, ground) {
				t.Errorf("%s: another row is shaded: %q", mode, line)
			}
		}
	}
}
