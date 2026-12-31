package config_test

import (
	_ "embed"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/exact_text.yaml
var exactTextYAML []byte

//go:embed testdata/exact_text.manifest.yaml
var exactTextManifestYAML []byte

func TestAddExactText(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name    string   `yaml:"name"`
			Before  string   `yaml:"before"`
			Texts   []string `yaml:"texts"`
			Refused string   `yaml:"refused"`
			After   string   `yaml:"after"`
			Want    []string `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(exactTextYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(exactTextManifestYAML, "texts for every transcript")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.Before), 0o600); err != nil {
				t.Fatal(err)
			}
			add := func(text string) error {
				_, err := config.AddExactText(t.Context(), path, text, time.Now().Add(time.Second))
				return err
			}
			for _, text := range tc.Texts {
				if err := add(text); err != nil {
					t.Fatal(err)
				}
			}
			if tc.Refused != "" && add(tc.Refused) == nil {
				t.Errorf("%q was saved", tc.Refused)
			}
			after, _, cfg, err := config.ReadDocumentFile(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != tc.After {
				t.Errorf("the settings file is\n%s\nwant\n%s", after, tc.After)
			}
			var got []string
			for _, pattern := range cfg.Redaction.CustomPatterns {
				if text, ok := pattern.ExactText(); ok {
					got = append(got, text)
				}
			}
			if !slices.Equal(got, tc.Want) {
				t.Errorf("the settings hold the texts %q, want %q", got, tc.Want)
			}
		})
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "texts for every transcript"); err != nil {
		t.Fatal(err)
	}
}
