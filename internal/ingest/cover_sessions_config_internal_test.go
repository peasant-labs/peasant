package ingest

import (
	"context"
	_ "embed"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/cover_sessions_config.yaml
var coverSessionsConfigYAML []byte

func TestCoverSessionsIsTheOnlyNarrowing(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string `yaml:"name"`
			Scope     bool   `yaml:"scope"`
			Allowlist bool   `yaml:"allowlist"`
			Reindex   bool   `yaml:"reindex"`
			Refused   bool   `yaml:"refused"`
		} `yaml:"cases"`
	}
	if err := yaml.Unmarshal(coverSessionsConfigYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, c := range fixture.Cases {
		present[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			cfg := PipelineConfig{Reindex: c.Reindex, CoverSessions: func(context.Context, []DiscoveredSession) (map[SessionID]bool, error) {
				return nil, nil
			}}
			if c.Scope {
				scope, err := NewSessionScope([]SessionID{"11111111-1111-4111-8111-111111111111"}, RelatedInclude)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Scope = &scope
			}
			if c.Allowlist {
				cfg.AllowedSessionIDs = map[SessionID]bool{}
			}
			if err := cfg.validateScope(); (err != nil) != c.Refused {
				t.Fatalf("refused = %v, want refused %t", err, c.Refused)
			}
		})
	}
	for _, name := range fixture.RequiredNames {
		if !present[name] {
			t.Fatalf("the fixture is missing case %q", name)
		}
	}
}
