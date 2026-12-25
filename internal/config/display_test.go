package config_test

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

//go:embed testdata/theme_validity.yaml
var themeValidityFixtureData []byte

type themeValidityDocument struct {
	ExpectedCaseCount int                 `yaml:"expectedCaseCount"`
	Cases             []themeValidityCase `yaml:"cases"`
}

type themeValidityCase struct {
	Name  string `yaml:"name"`
	Theme string `yaml:"theme"`
	Want  bool   `yaml:"want"`
}

// loadThemeValidityFixture decodes and validates testdata/theme_validity.yaml,
// mirroring the embed+KnownFields+single-document+declared-count idiom
// level_phrases_test.go establishes in this same package.
func loadThemeValidityFixture(data []byte) (themeValidityDocument, error) {
	var doc themeValidityDocument
	if err := testutil.DecodeFixtureYAML(data, &doc); err != nil {
		return doc, fmt.Errorf("decode testdata/theme_validity.yaml: %w", err)
	}
	if doc.ExpectedCaseCount != len(doc.Cases) || len(doc.Cases) == 0 {
		return doc, fmt.Errorf(
			"testdata/theme_validity.yaml: expectedCaseCount=%d but found %d cases (and must be non-zero)",
			doc.ExpectedCaseCount, len(doc.Cases))
	}
	seen := map[string]bool{}
	for _, c := range doc.Cases {
		if c.Name == "" || seen[c.Name] {
			return doc, fmt.Errorf("testdata/theme_validity.yaml: case name %q is missing or duplicated", c.Name)
		}
		seen[c.Name] = true
	}
	return doc, nil
}

func TestTheme_IsValid(t *testing.T) {
	t.Parallel()
	doc, err := loadThemeValidityFixture(themeValidityFixtureData)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			th := config.Theme(c.Theme)
			if got := th.IsValid(); got != c.Want {
				t.Errorf("Theme(%q).IsValid() = %v, want %v", c.Theme, got, c.Want)
			}
		})
	}
}

//go:embed testdata/theme_saves.yaml
var themeSavesYAML []byte

// TestSavingAnotherSettingKeepsTheTheme checks that a save neither adds nor
// changes a theme. A theme in the file has to mean a person picked it, because
// it wins over what the terminal says.
func TestSavingAnotherSettingKeepsTheTheme(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string `yaml:"name"`
			File      string `yaml:"file"`
			Want      string `yaml:"want"`
			WantError string `yaml:"wantError"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(themeSavesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Parse([]byte(c.File))
			if c.WantError != "" {
				if err == nil || !strings.Contains(err.Error(), c.WantError) {
					t.Fatalf("Parse error = %v, want %q", err, c.WantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			cfg.Push.License = config.LicenseCCBY
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := config.SaveAtomic(path, cfg); err != nil {
				t.Fatalf("SaveAtomic: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var saved struct {
				Display map[string]string `yaml:"display"`
			}
			if err := yaml.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			theme, written := saved.Display["theme"]
			if theme != c.Want || written != (c.Want != "") || (c.Want == "" && saved.Display != nil) {
				t.Errorf("the saved display section is %v, want theme %q", saved.Display, c.Want)
			}
		})
	}
}

func TestParse_AcceptsExplicitLightTheme(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte("version: 1\ndisplay:\n  theme: light\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Display.Theme != config.ThemeLight {
		t.Fatalf("Display.Theme = %q, want %q", cfg.Display.Theme, config.ThemeLight)
	}
}

// TestSaveAtomic_DisplayTheme_RoundTrip proves the setting survives a real
// write-then-read cycle through the same SaveAtomic + Parse path
// `peasant kickstart` and any future TUI settings screen use, not just an
// in-memory struct comparison.
func TestSaveAtomic_DisplayTheme_RoundTrip(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := config.BaseConfig()
	cfg.Display.Theme = config.ThemeLight

	if err := config.SaveAtomic(path, cfg); err != nil {
		t.Fatalf("SaveAtomic: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	loaded, err := config.Parse(data)
	if err != nil {
		t.Fatalf("parse saved config: %v", err)
	}
	if loaded.Display.Theme != config.ThemeLight {
		t.Fatalf("round-tripped Display.Theme = %q, want %q", loaded.Display.Theme, config.ThemeLight)
	}
}

// TestModeFromConfig_AgreesWithConfigTheme is the cross-package agreement
// theme.ModeFromConfig's doc comment promises: every valid config.Theme
// round-trips through theme.ModeFromConfig to the theme.Mode of the same
// name, and an invalid one is rejected the same way config.Theme.IsValid
// already rejects it - the two enums cannot silently drift apart at their
// string boundary.
func TestModeFromConfig_AgreesWithConfigTheme(t *testing.T) {
	t.Parallel()
	for _, configTheme := range []config.Theme{config.ThemeDark, config.ThemeLight} {
		mode, err := theme.ModeFromConfig(configTheme.String())
		if err != nil {
			t.Fatalf("theme.ModeFromConfig(%q): %v", configTheme, err)
		}
		if mode.String() != configTheme.String() {
			t.Fatalf("theme.ModeFromConfig(%q) = %q, want the same name", configTheme, mode)
		}
		if !mode.IsValid() {
			t.Fatalf("theme.ModeFromConfig(%q) returned an invalid Mode %q", configTheme, mode)
		}
	}
	if _, err := theme.ModeFromConfig("solarized"); err == nil {
		t.Fatal("theme.ModeFromConfig(\"solarized\") did not error for a value config.Theme.IsValid also rejects")
	}
}
