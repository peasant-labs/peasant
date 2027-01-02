package setup

import (
	"context"
	_ "embed"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/settings"
)

//go:embed testdata/saved_names.yaml
var savedNamesData []byte

// TestSavedNamesSurviveNewLabels proves that a saved choice does not depend on
// the project name a list draws, in setup and in the terminal settings.
func TestSavedNamesSurviveNewLabels(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Projects []struct {
				Session     string `yaml:"session"`
				ProjectName string `yaml:"projectName"`
				GitRemote   string `yaml:"gitRemote"`
				WorkingDir  string `yaml:"workingDir"`
				SavedName   string `yaml:"savedName"`
				Label       string `yaml:"label"`
				LeftOut     bool   `yaml:"leftOut"`
			} `yaml:"projects"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(savedNamesData, &fixture); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.FromSlash("/home/wren"))
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			ctx := context.Background()
			var found Found
			var want []config.ProjectSelection
			var sessions, labels []string
			for _, project := range test.Projects {
				found.Listings = append(found.Listings, onboarding.SessionListing{
					Harness: defaults.HarnessClaudeCode.String(), SessionID: project.Session, Branch: "main", Title: "a session",
					ProjectName: project.ProjectName, GitRemote: project.GitRemote, WorkingDir: project.WorkingDir,
				})
				labels = append(labels, project.Label)
				if project.LeftOut {
					continue
				}
				want = append(want, config.ProjectSelection{
					Name: project.SavedName, GitRemote: project.GitRemote, ClonePaths: []string{project.WorkingDir},
				})
				sessions = append(sessions, project.Session)
			}
			saved := func(cfg *config.Config) []config.ProjectSelection {
				return cfg.Selection.Harnesses[defaults.HarnessClaudeCode.String()].Projects
			}
			same := func(got []config.ProjectSelection) bool {
				key := func(p config.ProjectSelection) string { return fmt.Sprint(p.Name, "|", p.GitRemote, "|", p.ClonePaths) }
				var a, b []string
				for _, p := range got {
					a = append(a, key(p))
				}
				for _, p := range want {
					b = append(b, key(p))
				}
				slices.Sort(a)
				slices.Sort(b)
				return slices.Equal(a, b)
			}

			// The choice as an earlier version wrote it.
			cfg := config.BaseConfig()
			cfg.Selection.Mode = config.SelectionModeSelected
			cfg.Selection.Harnesses = map[string]config.SelectionHarnessConfig{defaults.HarnessClaudeCode.String(): {Projects: slices.Clone(want)}}
			source, _ := testSource(t, "version: 1\n")
			if err := config.SaveAtomic(source.ConfigPath, cfg); err != nil {
				t.Fatal(err)
			}
			picked, err := openChoice(ctx, source, found)
			if err != nil {
				t.Fatal(err)
			}
			selected := onboarding.SelectedSessionIDs(picked.forest)
			slices.Sort(selected)
			if got := selected; !slices.Equal(got, sessions) {
				t.Errorf("the saved choice opens with %v, want %v", got, sessions)
			}
			var drawn []string
			for _, node := range picked.forest.Nodes {
				if node.Kind == onboarding.NodeKindProject {
					drawn = append(drawn, node.Label)
				}
			}
			if !slices.Equal(drawn, labels) {
				t.Errorf("drawn names = %q, want %q", drawn, labels)
			}
			if _, err := picked.save(ctx, sessions, nil); err != nil {
				t.Fatal(err)
			}
			again, err := source.Load()
			if err != nil {
				t.Fatal(err)
			}
			if got := saved(again); !same(got) {
				t.Errorf("setup saved %+v, want %+v", got, want)
			}

			roots, err := kickstart.NewScannerTreeSource(found.Listings,
				kickstart.WithPathIdentityResolver(source.Paths), kickstart.WithRepositoryIdentityResolver(source.Repositories)).Load(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, root := range roots {
				if chosen(root, sessions) {
					check(root)
				}
			}
			if got := settings.FromTreeNodes(roots).Harnesses[defaults.HarnessClaudeCode.String()].Projects; !same(got) {
				t.Errorf("terminal settings would save %+v, want %+v", got, want)
			}
		})
	}
}

// chosen reports whether a project holds one of the chosen sessions.
func chosen(node *kit.TreeNode, sessions []string) bool {
	return slices.Contains(sessions, node.ID) ||
		slices.ContainsFunc(node.Children, func(child *kit.TreeNode) bool { return chosen(child, sessions) })
}

func check(node *kit.TreeNode) {
	node.State = kit.Checked
	for _, child := range node.Children {
		check(child)
	}
}
