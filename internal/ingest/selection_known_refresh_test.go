package ingest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// countingGit counts what Git is asked about the known projects.
type countingGit struct {
	ExecGitResolver
	asked atomic.Int64
}

func (g *countingGit) ResolveRepositoryIdentity(ctx context.Context, dir ClonePath) (RepositoryIdentity, error) {
	g.asked.Add(1)
	return g.ExecGitResolver.ResolveRepositoryIdentity(ctx, dir)
}

func (g *countingGit) Remotes(ctx context.Context, dir ClonePath) ([]string, error) {
	g.asked.Add(1)
	return g.ExecGitResolver.Remotes(ctx, dir)
}

func (g *countingGit) History(ctx context.Context, dir ClonePath) (RepositoryHistory, error) {
	g.asked.Add(1)
	return g.ExecGitResolver.History(ctx, dir)
}

func (g *countingGit) HasCommit(ctx context.Context, dir ClonePath, commit string) bool {
	g.asked.Add(1)
	return g.ExecGitResolver.HasCommit(ctx, dir, commit)
}

func knownRepository(t testing.TB, folder, remote string) KnownProject {
	t.Helper()
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"}, {"remote", "add", "origin", remote},
		{"-c", "user.email=a@example.test", "-c", "user.name=a", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", folder},
	} {
		run := exec.Command("git", args...)
		run.Dir = folder
		if out, err := run.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return KnownProject{ClonePaths: []string{folder}}
}

// An import does not ask Git about a repository again until its configuration changed.
func TestRefreshReadsARepositoryAgainWhenItsConfigurationChanged(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "app")
	known := KnownProjects{Projects: []KnownProject{knownRepository(t, folder, "https://example.test/acme/app.git"), {ClonePaths: []string{t.TempDir()}}}}
	git := &countingGit{}
	known.Refresh(t.Context(), git)
	app := &known.Projects[0]
	recorded := app.found && app.complete() && len(app.GitRemotes) == 1
	if !recorded || !known.Projects[1].found {
		t.Fatalf("after the first refresh: %+v", known.Projects)
	}
	first := git.asked.Load()
	known.Refresh(t.Context(), git)
	if asked := git.asked.Load() - first; asked != 0 || !app.found || !known.Projects[1].found {
		t.Fatalf("Git was asked %d times although nothing changed; found %v", asked, app.found)
	}
	set := exec.Command("git", "-C", folder, "remote", "set-url", "origin", "https://example.test/acme/renamed.git")
	if out, err := set.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(folder, ".git", "config"), later, later); err != nil {
		t.Fatal(err)
	}
	known.Refresh(t.Context(), git)
	if want := []string{"https://example.test/acme/app.git", "https://example.test/acme/renamed.git"}; !slices.Equal(app.GitRemotes, want) {
		t.Errorf("remotes = %v, want %v", app.GitRemotes, want)
	}
}

// A drive that does not answer costs one wait, and hides no other project.
func TestProjectsOnADriveThatDoesNotAnswerAreLeftOutOfTheLook(t *testing.T) {
	projects := make([]KnownProject, 20)
	for index := range projects {
		projects[index].ClonePaths = []string{fmt.Sprint(index)}
	}
	const here = 3
	near := projects[here].ClonePaths[0]
	answer := make(chan struct{})
	defer close(answer)
	sights := lookAtAll(projects, func(p KnownProject) knownSight {
		if p.ClonePaths[0] != near {
			<-answer
		}
		return knownSight{settled: true}
	}, 50*time.Millisecond)
	if len(sights) != 1 || sights[here] == nil {
		t.Errorf("answered: %v, want only project %d", sights, here)
	}
}

func BenchmarkRefresh150KnownProjects(b *testing.B) {
	root := b.TempDir()
	known := KnownProjects{}
	for index := range 150 {
		known.Projects = append(known.Projects, knownRepository(b, filepath.Join(root, fmt.Sprintf("app%d", index)), fmt.Sprintf("https://example.test/acme/app%d.git", index)))
	}
	git := &ExecGitResolver{}
	start := time.Now()
	known.Refresh(b.Context(), git)
	b.ReportMetric(float64(time.Since(start).Milliseconds()), "first-ms")
	for b.Loop() {
		known.Refresh(b.Context(), git)
	}
}
