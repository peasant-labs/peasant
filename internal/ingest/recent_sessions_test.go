package ingest_test

import (
	"context"
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/testutil/harnesshome"
)

//go:embed testdata/recent_sessions.yaml
var recentSessionsYAML []byte

const recentSessionsWantNone = "none"

type recentSessionsFixture struct {
	RequiredNames []string             `yaml:"requiredNames"`
	Cases         []recentSessionsCase `yaml:"cases"`
}

type recentSessionsEntry struct {
	Name       string            `yaml:"name"`
	Harness    ingest.Harness    `yaml:"harness"`
	Folder     string            `yaml:"folder"`
	MinutesAgo int               `yaml:"minutes_ago"`
	Parent     string            `yaml:"parent"`
	Shape      harnesshome.Shape `yaml:"shape"`
}

type recentSessionsCase struct {
	Name     string                `yaml:"name"`
	Sessions []recentSessionsEntry `yaml:"sessions"`
	In       string                `yaml:"in"`
	Named    struct {
		Harness ingest.Harness `yaml:"harness"`
		Session string         `yaml:"session"`
	} `yaml:"named"`
	Disabled []ingest.Harness `yaml:"disabled"`
	Want     string           `yaml:"want"`
}

// recentSessionID turns a fixture name into an id of the shape the harness uses.
func recentSessionID(harness ingest.Harness, name string) string {
	switch {
	case name == "":
		return ""
	case strings.HasPrefix(name, "agent-"):
		return name
	case harness == ingest.HarnessOpenCode:
		return "ses_" + strings.ReplaceAll(name, "-", "")
	default:
		return uuid.NewSHA1(uuid.NameSpaceURL, []byte(string(harness)+"/"+name)).String()
	}
}

// recentSessionFolders builds the folders the fixture names.
func recentSessionFolders(t *testing.T) map[string]string {
	t.Helper()
	root := t.TempDir()
	folders := map[string]string{
		"repo": filepath.Join(root, "repo"), "repo-sub": filepath.Join(root, "repo", "sub"),
		"worktree": filepath.Join(root, "worktree"), "gone": filepath.Join(root, "gone"),
		"inner": filepath.Join(root, "repo", "vendor", "inner"), "plain": filepath.Join(root, "plain"),
		"elsewhere": filepath.Join(root, "elsewhere"), "link": filepath.Join(root, "link"),
		"dotted": filepath.Join(root, "my.site"), "spaced": filepath.Join(root, "my notes"), "underscored": filepath.Join(root, "_work"),
		"hidden": filepath.Join(root, ".config", "app"), "double-underscored": filepath.Join(root, "a__b"),
	}
	for _, name := range []string{"repo-sub", "inner", "plain", "elsewhere", "dotted", "spaced", "underscored", "hidden", "double-underscored"} {
		if err := os.MkdirAll(folders[name], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := func(folder string, args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", folders[folder], "-c", "user.name=Test User", "-c", "user.email=" + testutil.TestEmail, "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, name := range []string{"repo", "inner"} {
		git(name, "init", "-q")
		git(name, "commit", "-q", "--allow-empty", "-m", "base")
	}
	for _, name := range []string{"worktree", "gone"} {
		git("repo", "worktree", "add", "-q", "-b", name, folders[name])
	}
	if err := os.RemoveAll(folders["gone"]); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(folders["plain"], folders["link"]); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}
	return folders
}

func TestRecentSessionFinder(t *testing.T) {
	t.Parallel()
	var fixture recentSessionsFixture
	if err := testutil.DecodeNamedFixtureYAML(recentSessionsYAML, &fixture); err != nil {
		t.Fatalf("decode the recent sessions fixture: %v", err)
	}
	folders := recentSessionFolders(t)
	now := time.Now()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			for _, session := range tc.Sessions {
				folder, ok := folders[session.Folder]
				if !ok {
					t.Fatalf("unknown folder %q", session.Folder)
				}
				if err := harnesshome.Write(home, harnesshome.Session{
					Harness: session.Harness, ID: recentSessionID(session.Harness, session.Name), Parent: recentSessionID(session.Harness, session.Parent),
					Folder: folder, Prompt: session.Name, Shape: session.Shape, Activity: now.Add(-time.Duration(session.MinutesAgo) * time.Minute),
				}); err != nil {
					t.Fatal(err)
				}
			}
			sources := make(map[ingest.Harness]ingest.SourceConfig)
			for harness := range ingest.DefaultAdapterRegistry {
				sources[harness] = ingest.SourceConfig{
					Enabled: !slices.Contains(tc.Disabled, harness),
					Paths:   []ingest.ResolvedPath{ingest.ResolvedPath(harnesshome.Root(home, harness))},
				}
			}
			finder := ingest.NewRecentSessionFinder(&ingest.OSFileSystem{}, &ingest.ExecGitResolver{}, ingest.DefaultAdapterRegistry, sources)

			var got ingest.RecentSession
			var found bool
			if tc.In != "" {
				var err error
				if got, found, err = finder.NewestInFolder(context.Background(), folders[tc.In]); err != nil {
					t.Fatalf("a harness could not be read: %v", err)
				}
			} else {
				got, found = finder.MainSession(context.Background(), tc.Named.Harness, ingest.SessionID(recentSessionID(tc.Named.Harness, tc.Named.Session)))
			}
			if tc.Want == recentSessionsWantNone {
				if found {
					t.Fatalf("found %+v, want no session", got)
				}
				return
			}
			index := slices.IndexFunc(tc.Sessions, func(entry recentSessionsEntry) bool {
				return entry.Name == tc.Want
			})
			if index < 0 {
				t.Fatalf("want names no session of the case: %q", tc.Want)
			}
			want := tc.Sessions[index]
			if !found || got.Harness != want.Harness || got.ID.String() != recentSessionID(want.Harness, want.Name) {
				t.Fatalf("found %v %+v, want %s", found, got, tc.Want)
			}
			if _, err := os.Stat(got.Path.String()); err != nil {
				t.Errorf("the found session's source is not on disk: %v", err)
			}
		})
	}
}
