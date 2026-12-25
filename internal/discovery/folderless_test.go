package discovery_test

import (
	"context"
	_ "embed"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/folderless.yaml
var folderlessData []byte

type folderlessCase struct {
	Name         string                                   `yaml:"name"`
	Gone         []string                                 `yaml:"gone"`
	Listings     []discovery.SessionListing               `yaml:"listings"`
	Saved        map[string]config.SelectionHarnessConfig `yaml:"saved"`
	Chosen       []string                                 `yaml:"chosen"`
	WantRows     []string                                 `yaml:"wantRows"`
	WantSaved    map[string]config.SelectionHarnessConfig `yaml:"wantSaved"`
	WantImported []string                                 `yaml:"wantImported"`
}

// foldersWithout resolves every clean path except the ones it lists.
type foldersWithout []string

func (f foldersWithout) Resolve(dir string) (ingest.ClonePath, error) {
	if slices.Contains(f, dir) {
		return "", fmt.Errorf("resolve %s: %w", dir, fs.ErrNotExist)
	}
	return preResolvedPathResolver{}.Resolve(dir)
}

func TestSessionsWithoutAFolderAreListedAndSavedByID(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string         `yaml:"requiredNames"`
		Cases         []folderlessCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(folderlessData, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			prepared := discovery.PrepareSessionListingsWith(context.Background(), test.Listings, foldersWithout(test.Gone), failingRepositoryResolver{})
			forest := discovery.BuildForest(prepared, nil, nil)
			var rows []string
			for _, node := range forest.Nodes {
				rows = append(rows, node.Kind.String()+" "+node.Label)
			}
			if !slices.Equal(rows, test.WantRows) {
				t.Fatalf("rows = %q, want %q", rows, test.WantRows)
			}
			if test.Chosen == nil {
				return
			}

			before := config.SelectionConfig{Mode: config.SelectionModeSelected, Harnesses: test.Saved}
			restored, residual, err := onboarding.RestoreSelection(forest, before)
			if err != nil {
				t.Fatal(err)
			}
			value, err := onboarding.SelectionIDsValue(test.Chosen)
			if err != nil {
				t.Fatal(err)
			}
			cfg, answers := config.BaseConfig(), onboarding.Answers{onboarding.FieldSelection: value}
			cfg.Selection = before
			if err := onboarding.BuildModel(onboarding.Options{Scope: onboarding.ScopeSelection}).ApplyAnswers(cfg, answers, onboarding.WriteContext{
				Config: cfg, Forest: restored, Residual: residual, Answers: answers,
			}); err != nil {
				t.Fatal(err)
			}
			if test.WantSaved != nil && !reflect.DeepEqual(cfg.Selection.Harnesses, test.WantSaved) {
				t.Errorf("saved = %+v, want %+v", cfg.Selection.Harnesses, test.WantSaved)
			}

			// The saved choice opens again as it was made, and every import asks
			// the same matcher about the same sessions.
			reopened, _, err := onboarding.RestoreSelection(forest, cfg.Selection)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(slices.Values(onboarding.SelectedSessionIDs(reopened))); !slices.Equal(got, test.WantImported) {
				t.Errorf("chosen when the list opens again = %v, want %v", got, test.WantImported)
			}
			matcher := cfg.SelectionMatcher()
			var imported []string
			for _, row := range prepared {
				if matcher.MatchDiscoveryCandidate(row.Candidate, cfg.Selection.AutoIngestNewBranches) == ingest.BranchMatchYes {
					imported = append(imported, row.Listing.SessionID)
				}
			}
			slices.Sort(imported)
			if !slices.Equal(imported, test.WantImported) {
				t.Errorf("imported = %v, want %v", imported, test.WantImported)
			}
		})
	}
}
