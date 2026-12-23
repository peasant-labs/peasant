package onboarding_test

import (
	_ "embed"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/tui/settings"
)

//go:embed testdata/left_out.yaml
var leftOutData []byte

type leftOutCase struct {
	Name       string                 `yaml:"name"`
	AutoIngest bool                   `yaml:"autoIngest"`
	Saved      config.SelectionConfig `yaml:"saved"`
	Listed     []string               `yaml:"listed"`
	// WantOpened is what the list shows as chosen before the person changes it.
	WantOpened []string `yaml:"wantOpened"`
	Chosen     []string `yaml:"chosen"`
	// AutoIngestLater turns the setting on after the save.
	AutoIngestLater bool     `yaml:"autoIngestLater"`
	Later           []string `yaml:"later"`
	WantImported    []string `yaml:"wantImported"`
	WantPublishable []string `yaml:"wantPublishable"`
}

func leftOutListings(t *testing.T, sessions []string) []restorationListing {
	t.Helper()
	listings := make([]restorationListing, len(sessions))
	for i, session := range sessions {
		parts := strings.Split(session, "/")
		if len(parts) != 3 {
			t.Fatalf("session %q is not project/branch/id", session)
		}
		listings[i] = restorationListing{
			Harness: defaults.HarnessClaudeCode.String(), ProjectName: parts[0],
			WorkingDir: "/fixtures/" + parts[0], Branch: parts[1], SessionID: parts[2],
		}
	}
	return listings
}

func TestLeftOutSessionsStayOut(t *testing.T) {
	t.Parallel()
	var document struct {
		RequiredNames []string      `yaml:"requiredNames"`
		Cases         []leftOutCase `yaml:"cases"`
	}
	decodeFixture(t, "left_out.yaml", leftOutData, &document)
	names := make([]string, len(document.Cases))
	for i, test := range document.Cases {
		names[i] = test.Name
	}
	requireNames(t, document.RequiredNames, names)
	for _, test := range document.Cases {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			roots := loadForest(t, leftOutListings(t, test.Listed))
			forest := settings.SelectionForest(roots)
			_, residual, err := onboarding.RestoreSelection(forest, test.Saved)
			if err != nil {
				t.Fatal(err)
			}
			if test.WantOpened != nil {
				settings.PrepopulateSelection(roots, test.Saved)
				if got := checkedSessionIDs(roots); !slices.Equal(got, test.WantOpened) {
					t.Errorf("the list opens with %v chosen, want %v", got, test.WantOpened)
				}
			}
			saved, err := onboarding.DeriveSelection(forest, test.Chosen, test.AutoIngest, residual)
			if err != nil {
				t.Fatal(err)
			}
			if err := config.ValidateSelection(saved); err != nil {
				t.Fatalf("the saved choice is not valid: %v", err)
			}

			reopened := loadForest(t, leftOutListings(t, test.Listed))
			settings.PrepopulateSelection(reopened, saved)
			if got := checkedSessionIDs(reopened); !slices.Equal(got, test.Chosen) {
				t.Errorf("the list opens again with %v chosen, want %v", got, test.Chosen)
			}

			saved.AutoIngestNewBranches = saved.AutoIngestNewBranches || test.AutoIngestLater
			matcher := config.CompileSelectionMatcher(saved)
			var imported, publishable []string
			for _, listing := range leftOutListings(t, slices.Concat(test.Listed, test.Later)) {
				candidate := ingest.DiscoveryCandidate{
					Harness: ingest.Harness(listing.Harness), ProjectName: listing.ProjectName,
					ClonePath: ingest.ClonePath(listing.WorkingDir), Branch: listing.Branch, SessionID: ingest.SessionID(listing.SessionID),
					RemoteMultiplicity: ingest.DiscoveryIdentityUnique, NameMultiplicity: ingest.DiscoveryIdentityUnique,
				}
				if matcher.MatchDiscoveryCandidate(candidate, saved.AutoIngestNewBranches) == ingest.BranchMatchYes {
					imported = append(imported, listing.SessionID)
				}
				if matcher.MatchBranchCandidate(candidate) == ingest.BranchMatchYes {
					publishable = append(publishable, listing.SessionID)
				}
			}
			if !slices.Equal(imported, test.WantImported) {
				t.Errorf("imported = %v, want %v", imported, test.WantImported)
			}
			if !slices.Equal(publishable, test.WantPublishable) {
				t.Errorf("publishable = %v, want %v", publishable, test.WantPublishable)
			}
		})
	}
}
