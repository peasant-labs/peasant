package setup

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/choice.yaml
var choiceData []byte

func TestChoice(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name             string   `yaml:"name"`
			Config           string   `yaml:"config"`
			Meanwhile        string   `yaml:"meanwhile"`
			Gone             []string `yaml:"gone"`
			WantChosen       []string `yaml:"wantChosen"`
			Choose           []string `yaml:"choose"`
			WantAdmitted     []string `yaml:"wantAdmitted"`
			WantRefusedFirst bool     `yaml:"wantRefusedFirst"`
			WantError        string   `yaml:"wantError"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(choiceData, &fixture); err != nil {
		t.Fatal(err)
	}
	found := testFound(t)
	var all []string
	for _, listing := range found.Listings {
		all = append(all, listing.SessionID)
	}
	sessions := func(names []string) []string {
		if slices.Equal(names, []string{"all"}) {
			names = all
		}
		out := slices.Clone(names)
		slices.Sort(out)
		return out
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			ctx := context.Background()
			source, _ := testSource(t, test.Config)
			source.Paths = plainPaths(test.Gone)
			picked, err := openChoice(ctx, source, found)
			if err != nil {
				t.Fatal(err)
			}
			if got := sessions(onboarding.SelectedSessionIDs(picked.forest)); !slices.Equal(got, sessions(test.WantChosen)) {
				t.Errorf("chosen when the list opens = %v, want %v", got, sessions(test.WantChosen))
			}
			if test.Meanwhile != "" {
				if err := os.WriteFile(source.ConfigPath, []byte(test.Meanwhile), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err = picked.save(ctx, sessions(test.Choose), nil)
			if test.WantRefusedFirst {
				if !errors.Is(err, errConfigMoved) {
					t.Fatalf("first save = %v, want %v", err, errConfigMoved)
				}
				_, err = picked.save(ctx, sessions(test.Choose), nil)
			}
			if test.WantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.WantError) {
					t.Fatalf("save = %v, want %q", err, test.WantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := admitted(t, source, found); !slices.Equal(got, sessions(test.WantAdmitted)) {
				t.Errorf("sessions the saved choice takes in = %v, want %v", got, sessions(test.WantAdmitted))
			}
		})
	}
}

// admitted lists the sessions the saved configuration takes in, by the matcher
// every import uses.
func admitted(t *testing.T, source Source, found Found) []string {
	t.Helper()
	saved, err := source.Load()
	if err != nil {
		t.Fatal(err)
	}
	matcher := config.CompileSelectionMatcher(saved.Selection)
	var ids []string
	for _, row := range onboarding.PrepareSessionListings(found.Listings, source.Paths) {
		if matcher.MatchDiscoveryCandidate(row.Candidate, saved.Selection.AutoIngestNewBranches) == ingest.BranchMatchYes {
			ids = append(ids, row.Listing.SessionID)
		}
	}
	slices.Sort(ids)
	return ids
}
