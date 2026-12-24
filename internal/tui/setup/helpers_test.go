package setup

import (
	"context"
	_ "embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testutil"
)

// sessionsData is the invented computer every test here lists.
//
//go:embed testdata/sessions.yaml
var sessionsData []byte

func testFound(t testing.TB) Found {
	t.Helper()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string                    `yaml:"name"`
			Listing onboarding.SessionListing `yaml:"listing"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(sessionsData, &fixture); err != nil {
		t.Fatal(err)
	}
	var found Found
	for _, session := range fixture.Cases {
		session.Listing.SessionID = session.Name
		found.Listings = append(found.Listings, session.Listing)
	}
	return found
}

// plainPaths takes a folder's own spelling as its identity, so no test reads
// this computer's folders. The folders it lists are gone.
type plainPaths []string

func (p plainPaths) Resolve(dir string) (ingest.ClonePath, error) {
	if slices.Contains(p, dir) {
		return "", fmt.Errorf("resolve %s: %w", dir, fs.ErrNotExist)
	}
	return ingest.ClonePath(filepath.Clean(dir)), nil
}

type plainRepositories struct{}

func (plainRepositories) ResolveRepositoryIdentity(_ context.Context, dir ingest.ClonePath) (ingest.RepositoryIdentity, error) {
	return ingest.RepositoryIdentity{
		CohortKey:    ingest.RepositoryCohortKey(dir.String()),
		GitDirectory: ingest.RepositoryPath(filepath.Join(dir.String(), ".git")),
	}, nil
}
