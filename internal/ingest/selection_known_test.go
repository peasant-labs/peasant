package ingest_test

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/selection_known.yaml
var selectionKnownData []byte

// gitAnswers is what Git says about the one folder a case asks for.
type gitAnswers struct {
	repository string
	unreadable bool
	remotes    []string
	history    ingest.RepositoryHistory
	asked      int
}

func (g *gitAnswers) ResolveRepositoryIdentity(context.Context, ingest.ClonePath) (ingest.RepositoryIdentity, error) {
	g.asked++
	if g.unreadable {
		return ingest.RepositoryIdentity{GitDirectory: "/.git"}, errors.New("git: unsafe repository")
	}
	if g.repository == "" {
		return ingest.RepositoryIdentity{}, errors.New("git: not a repository")
	}
	return ingest.RepositoryIdentity{CohortKey: ingest.RepositoryCohortKey(g.repository), GitDirectory: "/.git"}, nil
}

func (g *gitAnswers) Remotes(context.Context, ingest.ClonePath) ([]string, error) {
	return g.remotes, nil
}

func (g *gitAnswers) History(context.Context, ingest.ClonePath) (ingest.RepositoryHistory, error) {
	return g.history, nil
}

func (g *gitAnswers) HasCommit(context.Context, ingest.ClonePath, string) bool { return true }

// The cases set the process's logger, so they do not run beside other tests.
func TestSelectionOfFoldersNoRuleNames(t *testing.T) {
	var fixture struct {
		Known         []ingest.KnownProject          `yaml:"known"`
		Missing       map[string]ingest.KnownProject `yaml:"missing"`
		RequiredNames []string                       `yaml:"requiredNames"`
		Cases         []struct {
			Name        string   `yaml:"name"`
			Harness     string   `yaml:"harness"`
			Folder      string   `yaml:"folder"`
			Git         string   `yaml:"git"`
			Unreadable  bool     `yaml:"unreadable"`
			Remote      string   `yaml:"remote"`
			Remotes     []string `yaml:"remotes"`
			FirstCommit string   `yaml:"firstCommit"`
			Shallow     bool     `yaml:"shallow"`
			Began       string   `yaml:"began"`
			Started     string   `yaml:"started"`
			Branch      *string  `yaml:"branch"`
			Gone        string   `yaml:"gone"`
			Unsaved     bool     `yaml:"unsaved"`
			Empty       bool     `yaml:"empty"`
			NewProjects bool     `yaml:"newProjects"`
			NewBranches bool     `yaml:"newBranches"`
			Want        bool     `yaml:"want"`
			Why         string   `yaml:"why"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(selectionKnownData, &fixture); err != nil {
		t.Fatal(err)
	}
	saved := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	when := map[string]time.Time{"": saved.Add(time.Hour), "before": saved.Add(-time.Hour), "unknown": {}}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			below := func(project ingest.KnownProject) ingest.KnownProject {
				paths := make([]string, len(project.ClonePaths))
				for index, folder := range project.ClonePaths {
					paths[index] = root + folder
				}
				project.ClonePaths = paths
				return project
			}
			var logged bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			defer slog.SetDefault(before)

			git := &gitAnswers{repository: test.Git, unreadable: test.Unreadable}
			builder := ingest.NewSelectionMatcherBuilder()
			known := &ingest.KnownProjects{At: saved}
			if !test.Empty {
				for _, project := range fixture.Known {
					project = below(project)
					for _, folder := range project.ClonePaths {
						if err := os.MkdirAll(folder, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					known.Projects = append(known.Projects, project)
				}
				builder.AddProjectWithClonePaths("claude-code", "", "ledger", []string{root + "/work/ledger"}, "main")
				builder.AddProjectWithClonePaths("claude-code", "", "rented", []string{root + "/work/rented"})
				builder.AddBranchExclusion("claude-code", root+"/work/ledger-old", "draft")
			}
			if test.Gone != "" {
				known.Projects = append(known.Projects, below(fixture.Missing[test.Gone]))
			}
			if test.Folder != "" {
				made := root + test.Folder
				if test.Git != "" {
					made += "/.git"
				}
				if err := os.MkdirAll(made, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			known.Refresh(t.Context(), &gitAnswers{})
			if !test.Unsaved {
				builder.SetKnownProjects(known)
			}
			matcher := builder.Build()
			if test.NewProjects {
				matcher = matcher.ImportingNewProjects()
			}
			for _, remote := range test.Remotes {
				if strings.HasPrefix(remote, "/") {
					remote = root + remote
				}
				git.remotes = append(git.remotes, remote)
			}
			git.history = ingest.RepositoryHistory{FirstCommits: []string{"f5e5"}, Began: when[test.Began], Shallow: test.Shallow}
			if test.FirstCommit != "" {
				git.history.FirstCommits = []string{test.FirstCommit}
			}
			candidate := ingest.DiscoveryCandidate{
				Harness: ingest.HarnessClaudeCode, GitRemote: test.Remote, Branch: "main", SessionID: "s", Started: when[test.Started],
				RemoteMultiplicity: ingest.DiscoveryIdentityUnique, NameMultiplicity: ingest.DiscoveryIdentityUnique,
			}
			if test.Folder != "" {
				candidate.ClonePath = ingest.ClonePath(root + test.Folder)
			}
			if test.Harness != "" {
				candidate.Harness = ingest.Harness(test.Harness)
			}
			if test.Branch != nil {
				candidate.Branch = *test.Branch
			}
			candidate.Repository = matcher.Repository(t.Context(), git, candidate.ClonePath, test.NewBranches)
			matcher = matcher.TakingIn(matcher.NewProjects(t.Context(), git, []ingest.DiscoveryCandidate{candidate}))
			if got := matcher.MatchDiscoveryCandidate(candidate, test.NewBranches) == ingest.BranchMatchYes; got != test.Want {
				t.Errorf("imported = %v, want %v (repository %q)", got, test.Want, candidate.Repository)
			}
			if got := logged.String(); test.Why == "" && got != "" || !strings.Contains(got, test.Why) {
				t.Errorf("logged %q, want %q", got, test.Why)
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
