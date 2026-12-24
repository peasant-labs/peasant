package ingest

import (
	_ "embed"
	"encoding/json"
	"maps"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/recorded_call_outcomes.yaml
var recordedCallOutcomesYAML []byte

type recordedCallOutcomesFixture struct {
	Required []string `yaml:"required_names"`
	Codex    []struct {
		Name    string          `yaml:"name"`
		Records []string        `yaml:"records"`
		Want    map[string]bool `yaml:"want"`
	} `yaml:"codex"`
	OpenCode []struct {
		Name     string `yaml:"name"`
		Tool     string `yaml:"tool"`
		Status   string `yaml:"status"`
		Metadata string `yaml:"metadata"`
		Failed   bool   `yaml:"failed"`
	} `yaml:"opencode"`
}

// TestRecordedCallOutcomes proves which source fields mark a call as failed,
// and that anything else marks nothing.
func TestRecordedCallOutcomes(t *testing.T) {
	t.Parallel()
	var fixture recordedCallOutcomesFixture
	if err := yaml.Unmarshal(recordedCallOutcomesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	present := map[string]bool{}
	for _, c := range fixture.Codex {
		present[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			outcomes := codexCallOutcomes{}
			for _, record := range c.Records {
				outcomes.observe([]byte(record))
			}
			if !maps.Equal(outcomes, c.Want) {
				t.Errorf("outcomes = %v, want %v", outcomes, c.Want)
			}
		})
	}
	for _, c := range fixture.OpenCode {
		present[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			if got := openCodeToolFailed(c.Tool, c.Status, json.RawMessage(c.Metadata)); got != c.Failed {
				t.Errorf("failed = %t, want %t", got, c.Failed)
			}
		})
	}
	for _, name := range fixture.Required {
		if !present[name] {
			t.Errorf("the fixture lost its required case %q", name)
		}
	}
	if len(fixture.Required) != len(present) {
		t.Errorf("%d cases are present but %d are required; add each case to required_names", len(present), len(fixture.Required))
	}
}
