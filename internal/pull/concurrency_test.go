package pull_test

import (
	"bytes"
	_ "embed"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/pull"
)

//go:embed testdata/pull-concurrency.yaml
var pullConcurrencyFixtureYAML []byte

type pullConcurrencyCase struct {
	Name              string `yaml:"name"`
	Explicit          bool   `yaml:"explicit"`
	Value             int    `yaml:"value"`
	Want              int    `yaml:"want"`
	WantErrorContains string `yaml:"wantErrorContains"`
}

func loadPullConcurrencyCases(t *testing.T) []pullConcurrencyCase {
	t.Helper()
	d := yaml.NewDecoder(bytes.NewReader(pullConcurrencyFixtureYAML))
	d.KnownFields(true)
	var f struct {
		RequiredNames []string              `yaml:"requiredNames"`
		Cases         []pullConcurrencyCase `yaml:"cases"`
	}
	if err := d.Decode(&f); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range f.Cases {
		seen[c.Name] = true
	}
	for _, name := range f.RequiredNames {
		if !seen[name] {
			t.Fatalf("required case %q missing", name)
		}
	}
	return f.Cases
}

// TestResolvePullConcurrencyFixtures pins the bulk-pull parallelism bounds:
// an unset flag takes the default, the serial value and the maximum are
// accepted, and out-of-range values are refused naming the allowed range.
func TestResolvePullConcurrencyFixtures(t *testing.T) {
	t.Parallel()
	for _, c := range loadPullConcurrencyCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			got, err := pull.ResolvePullConcurrency(c.Explicit, c.Value)
			if c.WantErrorContains != "" {
				if err == nil {
					t.Fatalf("value %d: resolved to %d, want refusal", c.Value, got)
				}
				if !strings.Contains(err.Error(), c.WantErrorContains) {
					t.Errorf("value %d: refusal %q must contain %q (the allowed range)", c.Value, err, c.WantErrorContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("value %d: %v", c.Value, err)
			}
			if got != c.Want {
				t.Errorf("explicit=%v value=%d: resolved %d, want %d", c.Explicit, c.Value, got, c.Want)
			}
		})
	}
}
