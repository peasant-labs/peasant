package main

import (
	_ "embed"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/cli/migrate_search_consolidation.yaml
var migrateSearchConsolidationYAML []byte

//go:embed testdata/cli/migrate_search_consolidation.manifest.yaml
var migrateSearchConsolidationManifestYAML []byte

type migrateSearchConsolidationCase struct {
	Name                    string   `yaml:"name"`
	SecondPass              bool     `yaml:"secondPass"`
	JSON                    bool     `yaml:"json"`
	WantSearchConsolidated  bool     `yaml:"wantSearchConsolidated"`
	WantSearchConsolidation string   `yaml:"wantSearchConsolidation"`
	TextContains            []string `yaml:"textContains"`
	TextExcludes            []string `yaml:"textExcludes"`
}

func loadMigrateSearchConsolidationFixtures(t *testing.T) []migrateSearchConsolidationCase {
	t.Helper()
	var fixture struct {
		Cases []migrateSearchConsolidationCase `yaml:"cases"`
	}
	if err := yaml.Unmarshal(migrateSearchConsolidationYAML, &fixture); err != nil {
		t.Fatalf("decode migrate_search_consolidation.yaml: %v", err)
	}
	var manifest struct {
		RequiredNames []string `yaml:"requiredNames"`
	}
	if err := yaml.Unmarshal(migrateSearchConsolidationManifestYAML, &manifest); err != nil {
		t.Fatalf("decode migrate_search_consolidation.manifest.yaml: %v", err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, c := range fixture.Cases {
		if c.Name == "" || present[c.Name] {
			t.Fatalf("migrate_search_consolidation fixture has blank or duplicate name: %q", c.Name)
		}
		present[c.Name] = true
	}
	if err := testutil.RequireFixtureNames("migrate_search_consolidation", "case", manifest.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// TestMigrateCmdSearchConsolidationPostV76 proves the production `peasant
// migrate --confirm` command path on a post-v76 store reports that search is
// already consolidated and never asks the user to re-run, in both text and JSON
// and across both the initial conversion pass and a subsequent 0-session pass.
func TestMigrateCmdSearchConsolidationPostV76(t *testing.T) {
	for _, c := range loadMigrateSearchConsolidationFixtures(t) {
		t.Run(c.Name, func(t *testing.T) {
			dir := t.TempDir()
			ownedRoot := filepath.Join(dir, "sync")
			seedMigrateCmdStore(t, dir, ownedRoot)
			if c.SecondPass {
				if _, _, err := executeMigrateCmd(t, dir, ownedRoot, []string{"--confirm"}); err != nil {
					t.Fatalf("first migrate --confirm: %v", err)
				}
			}
			args := []string{"--confirm"}
			if c.JSON {
				args = append(args, "--json")
			}
			out, _, err := executeMigrateCmd(t, dir, ownedRoot, args)
			if err != nil {
				t.Fatalf("migrate %v: %v\n%s", args, err, out)
			}
			for _, want := range c.TextContains {
				if !strings.Contains(out, want) {
					t.Errorf("output misses %q:\n%s", want, out)
				}
			}
			for _, forbid := range c.TextExcludes {
				if strings.Contains(out, forbid) {
					t.Errorf("output unexpectedly contains %q:\n%s", forbid, out)
				}
			}
			if c.JSON {
				var decoded struct {
					SearchConsolidated  bool   `json:"search_consolidated"`
					SearchConsolidation string `json:"search_consolidation"`
				}
				if err := json.Unmarshal([]byte(out), &decoded); err != nil {
					t.Fatalf("decode migrate JSON: %v\n%s", err, out)
				}
				if decoded.SearchConsolidated != c.WantSearchConsolidated {
					t.Errorf("search_consolidated = %v, want %v", decoded.SearchConsolidated, c.WantSearchConsolidated)
				}
				if decoded.SearchConsolidation != c.WantSearchConsolidation {
					t.Errorf("search_consolidation = %q, want %q", decoded.SearchConsolidation, c.WantSearchConsolidation)
				}
			}
		})
	}
}
