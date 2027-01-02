package ingest_test

import (
	"context"
	_ "embed"
	"errors"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/selection_known.yaml
var selectionKnownData []byte

// gitAnswers answers every folder with one identity, and counts the questions.
type gitAnswers struct {
	repository string
	unreadable bool
	asked      int
}

func (g *gitAnswers) ResolveRepositoryIdentity(context.Context, ingest.ClonePath) (ingest.RepositoryIdentity, error) {
	g.asked++
	if g.unreadable {
		return ingest.RepositoryIdentity{GitDirectory: "/work/broken/.git"}, errors.New("the worktree is damaged")
	}
	if g.repository == "" {
		return ingest.RepositoryIdentity{}, errors.New("not a git repository")
	}
	return ingest.RepositoryIdentity{CohortKey: ingest.RepositoryCohortKey(g.repository), GitDirectory: "/.git"}, nil
}

func TestSelectionOfFoldersNoRuleNames(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name        string `yaml:"name"`
			Harness     string `yaml:"harness"`
			Folder      string `yaml:"folder"`
			Git         string `yaml:"git"`
			Unreadable  bool   `yaml:"unreadable"`
			Remote      string `yaml:"remote"`
			Branch      string `yaml:"branch"`
			Recorded    string `yaml:"recorded"`
			FirstCommit string `yaml:"firstCommit"`
			Source      string `yaml:"source"`
			Session     string `yaml:"session"`
			Unsaved     bool   `yaml:"unsaved"`
			Empty       bool   `yaml:"empty"`
			NewProjects bool   `yaml:"newProjects"`
			NewBranches bool   `yaml:"newBranches"`
			Want        bool   `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(selectionKnownData, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			builder := ingest.NewSelectionMatcherBuilder()
			switch {
			case test.Empty:
				builder.SetKnownProjects(nil)
			case !test.Unsaved:
				builder.SetKnownProjects([]ingest.KnownProject{
					{Repository: "repo:ledger", ClonePaths: []string{"/work/ledger", "/work/ledger-old"}},
					{Repository: "repo:beta", GitRemotes: []string{"https://example.test/acme/beta"}, ClonePaths: []string{"/work/beta"}},
					{ClonePaths: []string{"/work/papers"}},
					{ClonePaths: []string{"/work/atlas-fix"}},
					{GitRemotes: []string{"https://example.test/acme/tools"}, ClonePaths: []string{"/srv/host/tools"}},
					{FirstCommits: []string{"c0ffee"}},
					{Sessions: []string{"known"}},
					{UnreadFolders: []string{"/recordings/shut"}},
				})
			}
			if !test.Empty {
				builder.AddProjectWithClonePaths("claude-code", "", "ledger", []string{"/work/ledger"}, "main")
				builder.AddBranchExclusion("claude-code", "/work/ledger-old", "draft")
			}
			matcher := builder.Build()
			if test.NewProjects {
				matcher = matcher.ImportingNewProjects()
			}
			harness := ingest.HarnessClaudeCode
			if test.Harness != "" {
				harness = ingest.Harness(test.Harness)
			}
			candidate := ingest.DiscoveryCandidate{
				Harness: harness, GitRemote: test.Remote, ClonePath: ingest.ClonePath(test.Folder), Branch: test.Branch, SessionID: "s",
				RecordedDir: ingest.ClonePath(test.Recorded), Source: test.Source,
				RemoteMultiplicity: ingest.DiscoveryIdentityUnique, NameMultiplicity: ingest.DiscoveryIdentityUnique,
			}
			if test.Session != "" {
				candidate.SessionID = ingest.SessionID(test.Session)
			}
			if test.FirstCommit != "" {
				candidate.FirstCommits = []string{test.FirstCommit}
			}
			git := &gitAnswers{repository: test.Git, unreadable: test.Unreadable}
			candidate.Repository = matcher.Repository(t.Context(), git, candidate.ClonePath, test.NewBranches)
			if got := matcher.MatchDiscoveryCandidate(candidate, test.NewBranches) == ingest.BranchMatchYes; got != test.Want {
				t.Errorf("imported = %v, want %v (repository %q)", got, test.Want, candidate.Repository)
			}
			// A push reads the rules alone, and no rule names these folders.
			if matcher.MatchBranchCandidate(candidate) == ingest.BranchMatchYes {
				t.Error("a push would publish it")
			}
			if (test.Unsaved || !test.NewProjects && !test.NewBranches) && git.asked > 0 {
				t.Errorf("Git was asked %d times for an answer that changes nothing", git.asked)
			}
		})
	}
}
