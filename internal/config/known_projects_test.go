package config_test

import (
	_ "embed"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/known_projects.yaml
var knownProjectsData []byte

func TestKnownProjectsRoundTrip(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string `yaml:"name"`
			Selection string `yaml:"selection"`
			Known     *int   `yaml:"known"`
			Error     string `yaml:"error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(knownProjectsData, &fixture); err != nil {
		t.Fatal(err)
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.VolumeName(here) + filepath.FromSlash("/work/")
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			cfg, err := config.Parse([]byte("version: 1\nselection: " + strings.ReplaceAll(test.Selection, "{work}", work) + "\n"))
			if test.Error != "" {
				if err == nil || !strings.Contains(err.Error(), test.Error) {
					t.Fatalf("error = %v, want %q", err, test.Error)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			written, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			again, err := config.Parse(written)
			if err != nil {
				t.Fatal(err)
			}
			for when, read := range map[string]*config.Config{"read": cfg, "read back": again} {
				known := read.Selection.KnownProjects
				if (known == nil) != (test.Known == nil) || known != nil && len(known.Projects) != *test.Known {
					t.Errorf("%s: known = %v, want %v", when, known, test.Known)
				}
			}
		})
	}
}
