package config_test

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/patterns_kept.yaml
var patternsKeptYAML []byte

// TestWorkingSettingsKeepTheirPatterns pins what the refusals of a misspelled
// setting and of a second document leave alone.
func TestWorkingSettingsKeepTheirPatterns(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Document string `yaml:"document"`
			Level    string `yaml:"level"`
			Patterns int    `yaml:"patterns"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(patternsKeptYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Parse([]byte(tc.Document))
			if err != nil {
				t.Fatal(err)
			}
			if string(cfg.Redaction.Level) != tc.Level || len(cfg.Redaction.CustomPatterns) != tc.Patterns {
				t.Errorf("redaction = %+v, want level %s and %d patterns", cfg.Redaction, tc.Level, tc.Patterns)
			}
		})
	}
}

//go:embed testdata/old_settings_errors.yaml
var oldSettingsErrorsYAML []byte

// TestOldSettingsErrorsNameTheirFile loads a config.yaml that does not exist
// beside a broken config.toml. The error is about the file that does exist, and
// it does not quote it.
func TestOldSettingsErrorsNameTheirFile(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Hidden        string   `yaml:"hidden"`
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Document string `yaml:"document"`
			Error    string `yaml:"error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(oldSettingsErrorsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(tc.Document, fixture.Hidden) {
				t.Fatal("a case holds the hidden words")
			}
			dir := t.TempDir()
			old := filepath.Join(dir, "config.toml")
			if err := os.WriteFile(old, []byte(tc.Document), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := config.Load(filepath.Join(dir, "config.yaml"), &ingest.OSFileSystem{}, nil)
			var about *config.FileError
			if !errors.As(err, &about) || about.Path != old || err.Error() != tc.Error {
				t.Fatalf("error = %v, want %q about %s", err, tc.Error, old)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "config.yaml")); !os.IsNotExist(statErr) {
				t.Error("a failed conversion wrote config.yaml")
			}
		})
	}
}
