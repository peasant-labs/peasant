package main

import (
	_ "embed"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

//go:embed testdata/terminal_theme.yaml
var terminalThemeYAML []byte

type themeRecorder struct {
	tea.Model
	mode theme.Mode
}

// TestThemedModel covers the choice every program on the terminal goes through.
// What a terminal answers is covered by the termtheme package.
func TestThemedModel(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Config   string `yaml:"config"`
			Terminal bool   `yaml:"terminal"`
			Want     string `yaml:"want"`
			WantAsks bool   `yaml:"wantAsks"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(terminalThemeYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Parse([]byte(c.Config))
			if err != nil {
				t.Fatal(err)
			}
			started := themedModel(cfg, c.Terminal, func(th theme.Theme) tea.Model { return themeRecorder{mode: th.Mode} })
			got, ok := started.(themeRecorder)
			if ok == c.WantAsks || got.mode.String() != c.Want {
				t.Errorf("started %#v, want theme %q, or a question: %v", started, c.Want, c.WantAsks)
			}
		})
	}
}
