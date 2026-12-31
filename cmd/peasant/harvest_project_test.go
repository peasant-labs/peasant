package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/harvest_project.yaml
var harvestProjectYAML []byte

type harvestProjectFixture struct {
	RequiredNames    []string `yaml:"requiredNames"`
	RequiredSessions []string `yaml:"requiredSessions"`
	RequiredStored   []string `yaml:"requiredStoredNames"`
	Repositories     []struct {
		Folder string `yaml:"folder"`
		Remote string `yaml:"remote"`
		// Tracks is the remote the checked-out branch follows instead of origin.
		Tracks string `yaml:"tracks"`
		// Commits is a file the repository holds.
		Commits string `yaml:"commits"`
		Bare    bool   `yaml:"bare"`
	} `yaml:"repositories"`
	Worktrees []struct {
		Folder string `yaml:"folder"`
		Of     string `yaml:"of"`
	} `yaml:"worktrees"`
	Folders []string `yaml:"folders"`
	Links   []struct {
		Folder string `yaml:"folder"`
		To     string `yaml:"to"`
	} `yaml:"links"`
	Files []string `yaml:"files"`
	// Recordings are the lines of a session file, by how it was recorded.
	Recordings  map[harvestProjectRecording]string `yaml:"recordings"`
	Sessions    []harvestProjectSession            `yaml:"sessions"`
	StoredCases []harvestProjectStoredCase         `yaml:"storedCases"`
	Cases       []harvestProjectCase               `yaml:"cases"`
}

type harvestProjectRecording string

type harvestProjectSession struct {
	Name    string           `yaml:"name"`
	ID      string           `yaml:"id"`
	Harness defaults.Harness `yaml:"harness"`
	Folder  string           `yaml:"folder"`
	Parent  string           `yaml:"parent"`
	Remote  string           `yaml:"remote"`
}

type harvestProjectCase struct {
	Name        string   `yaml:"name"`
	In          string   `yaml:"in"`
	Selected    string   `yaml:"selected"`
	Args        []string `yaml:"args"`
	Harvests    []string `yaml:"harvests"`
	Prints      []string `yaml:"prints"`
	NeverPrints []string `yaml:"neverPrints"`
	Refuses     string   `yaml:"refuses"`
}

type harvestProjectStoredCase struct {
	Name        string   `yaml:"name"`
	Removes     []string `yaml:"removes"`
	SourcesGone bool     `yaml:"sourcesGone"`
	// Renames is a repository that gets another remote, and Moves the sessions
	// that are stored under it then.
	Renames string `yaml:"renames"`
	// Selected is the one session a selection saved after that harvest keeps.
	Selected string   `yaml:"selected"`
	Moves    []string `yaml:"moves"`
	Project  string   `yaml:"project"`
	Args     []string `yaml:"args"`
	Reports  []string `yaml:"reports"`
	Prints   string   `yaml:"prints"`
	// LeftOut are the sessions the run can't place, Folders the deleted folders
	// a JSON result names for them, and Says what a person reads. NotNamed are
	// the ones no shown command harvests.
	LeftOut  []string `yaml:"leftOut"`
	Folders  []string `yaml:"folders"`
	NotNamed []string `yaml:"notNamed"`
	Says     string   `yaml:"says"`
}

func loadHarvestProjectFixture(t *testing.T) harvestProjectFixture {
	t.Helper()
	var fixture harvestProjectFixture
	if err := testutil.DecodeNamedFixtureYAML(harvestProjectYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	present := make(map[string]bool, len(fixture.Sessions))
	for _, session := range fixture.Sessions {
		present[session.Name] = true
	}
	if err := testutil.RequireFixtureNames("harvest project fixture", "session", fixture.RequiredSessions, present); err != nil {
		t.Fatal(err)
	}
	stored := make(map[string]bool, len(fixture.StoredCases))
	for _, c := range fixture.StoredCases {
		stored[c.Name] = true
	}
	if err := testutil.RequireFixtureNames("harvest project fixture", "stored case", fixture.RequiredStored, stored); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f harvestProjectFixture) id(t *testing.T, name string) string {
	t.Helper()
	for _, session := range f.Sessions {
		if session.Name == name {
			return session.ID
		}
	}
	t.Fatalf("the fixture has no session %q", name)
	return ""
}

func (f harvestProjectFixture) ids(t *testing.T, names []string) []string {
	t.Helper()
	ids := make([]string, 0, len(names))
	for _, name := range names {
		ids = append(ids, f.id(t, name))
	}
	slices.Sort(ids)
	return ids
}

// harvestProjectHome is one person's computer: their folders, what two harnesses
// recorded in them, and a Peasant that is set up to read both.
type harvestProjectHome struct {
	home, claude, codex string
	// sources is the file of each session, by session id.
	sources map[string]string
	// dir holds Peasant's own data and config.
	dir, config string
}

func newHarvestProjectHome(t *testing.T, fixture harvestProjectFixture) harvestProjectHome {
	t.Helper()
	home := t.TempDir()
	at := func(folder string) string { return filepath.Join(home, filepath.FromSlash(folder)) }
	mkdir := func(folder string) {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := func(folder string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=Example", "-c", "user.email=person@example.test", "-C", folder}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, repository := range fixture.Repositories {
		mkdir(at(repository.Folder))
		if repository.Bare {
			git(at(repository.Folder), "init", "--quiet", "--bare")
			// A worktree needs a commit, and a bare repository has no index to make one from.
			tree := git(at(repository.Folder), "hash-object", "-t", "tree", "-w", "--stdin")
			git(at(repository.Folder), "update-ref", "HEAD", git(at(repository.Folder), "commit-tree", "-m", "start", tree))
			continue
		}
		git(at(repository.Folder), "init", "--quiet")
		if repository.Remote != "" {
			git(at(repository.Folder), "remote", "add", "origin", repository.Remote)
		}
		if repository.Commits != "" {
			file := filepath.Join(at(repository.Folder), filepath.FromSlash(repository.Commits))
			mkdir(filepath.Dir(file))
			if err := os.WriteFile(file, []byte("synthetic\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			git(at(repository.Folder), "add", "--", repository.Commits)
		}
		git(at(repository.Folder), "commit", "--quiet", "--allow-empty", "-m", "start")
		if repository.Tracks != "" {
			branch := git(at(repository.Folder), "branch", "--show-current")
			git(at(repository.Folder), "remote", "add", "fork", repository.Tracks)
			git(at(repository.Folder), "update-ref", "refs/remotes/fork/"+branch, "HEAD")
			git(at(repository.Folder), "branch", "--quiet", "--set-upstream-to=fork/"+branch)
		}
	}
	for _, worktree := range fixture.Worktrees {
		mkdir(filepath.Dir(at(worktree.Folder)))
		git(at(worktree.Of), "worktree", "add", "--quiet", at(worktree.Folder))
	}
	for _, folder := range fixture.Folders {
		mkdir(at(folder))
	}
	for _, link := range fixture.Links {
		if err := os.Symlink(at(link.To), at(link.Folder)); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range fixture.Files {
		if err := os.WriteFile(at(file), []byte("synthetic\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sources := t.TempDir()
	h := harvestProjectHome{home: home, claude: filepath.Join(sources, "claude-files"), codex: filepath.Join(sources, "codex-files"), sources: map[string]string{}}
	for _, session := range fixture.Sessions {
		h.sources[session.ID] = h.record(t, fixture, session)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return h
}

// install gives the computer a Peasant that holds nothing yet. selected names
// the one session the saved selection keeps, or none for no selection.
func (h harvestProjectHome) install(t *testing.T, fixture harvestProjectFixture, selected string) harvestProjectHome {
	t.Helper()
	h.dir = t.TempDir()
	h.config = filepath.Join(h.dir, string(defaults.Config.FileName))
	h.configure(t, fixture, selected)
	return h
}

func (h harvestProjectHome) configure(t *testing.T, fixture harvestProjectFixture, selected string) {
	t.Helper()
	cfg := config.BaseConfig()
	cfg.Output.BasePath = filepath.Join(h.dir, "managed")
	for _, harness := range defaults.AllHarnesses {
		if provider, ok := cfg.Sources.Provider(harness); ok {
			provider.Enabled, provider.Paths = false, nil
		}
	}
	cfg.Sources.ClaudeCode.Enabled, cfg.Sources.ClaudeCode.Paths = true, []string{h.claude}
	cfg.Sources.Codex.Enabled, cfg.Sources.Codex.Paths = true, []string{h.codex}
	if selected != "" {
		cfg.Selection = config.SelectionConfig{Mode: config.SelectionModeSelected, Harnesses: map[string]config.SelectionHarnessConfig{
			defaults.HarnessClaudeCode.String(): {Sessions: []string{fixture.id(t, selected)}},
		}}
	}
	if err := config.SaveAtomic(h.config, cfg); err != nil {
		t.Fatal(err)
	}
}

// record writes the session's file the way its harness does. The fixture holds
// the lines; a subagent file sits beside the transcript of the session that
// started it.
func (h harvestProjectHome) record(t *testing.T, fixture harvestProjectFixture, session harvestProjectSession) string {
	t.Helper()
	var path string
	recording := harvestProjectRecording(session.Harness)
	switch {
	case session.Harness == defaults.HarnessCodex:
		path = filepath.Join(h.codex, "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+session.ID+".jsonl")
		if session.Remote != "" {
			recording += "-with-remote"
		}
	case session.Harness == defaults.HarnessClaudeCode && session.Parent == "":
		path = filepath.Join(h.claude, "-synthetic-"+session.Name, session.ID+".jsonl")
	case session.Harness == defaults.HarnessClaudeCode:
		path = filepath.Join(filepath.Dir(h.sources[session.Parent]), session.Parent, "subagents", session.ID+".jsonl")
		recording += "-subagent"
	}
	lines, ok := fixture.Recordings[recording]
	if !ok {
		t.Fatalf("the fixture has no recording %q for session %s of %q", recording, session.Name, session.Harness)
	}
	folder, err := json.Marshal(filepath.Join(h.home, filepath.FromSlash(session.Folder)))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.NewReplacer(
		"{id}", session.ID,
		"{agent}", strings.TrimPrefix(session.ID, defaults.ClaudeSubagentPrefix),
		"{parent}", session.Parent,
		"{remote}", session.Remote,
		`"{folder}"`, string(folder),
	).Replace(lines)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	return path
}

func (h harvestProjectHome) harvest(args ...string) (stdout, stderr string, err error) {
	root := buildRootCommand()
	var out, diagnostics bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&diagnostics)
	root.SetArgs(append([]string{"--config", h.config, "--data-dir", h.dir, "--config-dir", h.dir, "--state-dir", h.dir, "harvest"}, args...))
	err = root.Execute()
	return out.String(), diagnostics.String(), err
}

// rows is one text line per stored session, by id. It is empty without a store.
func (h harvestProjectHome) rows(t *testing.T) map[string]string {
	t.Helper()
	rows := map[string]string{}
	h.sql(t, sqlite.OpenReadOnly, "SELECT * FROM sessions", func(stmt *sqlite.Stmt) error {
		var line strings.Builder
		for column := range stmt.ColumnCount() {
			fmt.Fprintf(&line, "%s=%s\n", stmt.ColumnName(column), stmt.ColumnText(column))
		}
		rows[stmt.GetText("session_id")] = line.String()
		return nil
	})
	return rows
}

// projects is the project and the remote each session is stored under, by id.
func (h harvestProjectHome) projects(t *testing.T) map[string]string {
	t.Helper()
	projects := map[string]string{}
	h.sql(t, sqlite.OpenReadOnly, "SELECT s.session_id, s.project_hash, h.git_remote FROM sessions s JOIN host_slugs h ON h.opaque_id = s.opaque_host_id", func(stmt *sqlite.Stmt) error {
		projects[stmt.ColumnText(0)] = stmt.ColumnText(1) + " " + stmt.ColumnText(2)
		return nil
	})
	return projects
}

// changeSources repeats the lines of every session file, as a session that
// goes on adds lines to it, and gives the file a newer time.
func (h harvestProjectHome) changeSources(t *testing.T, fixture harvestProjectFixture) {
	t.Helper()
	for _, session := range fixture.Sessions {
		path := h.sources[session.ID]
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitAfter(strings.TrimSpace(string(body))+"\n", "\n")
		body = append(body, lines[len(lines)-2]...)
		later := time.Now().Add(time.Hour)
		if err := errors.Join(os.WriteFile(path, body, 0o600), os.Chtimes(path, later, later)); err != nil {
			t.Fatal(err)
		}
	}
}

func (h harvestProjectHome) sql(t *testing.T, mode sqlite.OpenFlags, query string, each func(*sqlite.Stmt) error) {
	t.Helper()
	path := string(defaults.ResolveDBFilePathWith(h.dir))
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return
	}
	conn, err := sqlite.OpenConn(path, mode)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{ResultFunc: each}); err != nil {
		t.Fatal(err)
	}
}

// It changes the working folder and the home folder, so it is not parallel.
func TestHarvestProject(t *testing.T) {
	fixture := loadHarvestProjectFixture(t)
	home := newHarvestProjectHome(t, fixture)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			computer := home.install(t, fixture, c.Selected)
			if c.In != "" {
				t.Chdir(filepath.Join(computer.home, filepath.FromSlash(c.In)))
			}
			args := make([]string, len(c.Args))
			for i, arg := range c.Args {
				args[i] = strings.ReplaceAll(arg, "{home}", computer.home)
			}
			stdout, stderr, err := computer.harvest(args...)
			if c.Refuses != "" {
				var usage *clicontract.UsageError
				if !errors.As(err, &usage) || usage.Error() != c.Refuses {
					t.Fatalf("got error %v, want the usage error %q", err, c.Refuses)
				}
			} else if err != nil {
				t.Fatalf("harvest: %v\n%s%s", err, stdout, stderr)
			}
			if got, want := slices.Sorted(maps.Keys(computer.rows(t))), fixture.ids(t, c.Harvests); !slices.Equal(got, want) {
				t.Errorf("stored sessions\n got %v\nwant %v\n%s%s", got, want, stdout, stderr)
			}
			printed := stdout + stderr
			for _, want := range c.Prints {
				if !strings.Contains(printed, want) {
					t.Errorf("the output lacks %q:\n%s", want, printed)
				}
			}
			for _, never := range c.NeverPrints {
				if strings.Contains(printed, never) {
					t.Errorf("the output has %q:\n%s", never, printed)
				}
			}
		})
	}
}

// TestHarvestProjectReadsTheStore covers a project whose folders are gone, where
// only the store still knows which project a session belongs to.
func TestHarvestProjectReadsTheStore(t *testing.T) {
	fixture := loadHarvestProjectFixture(t)
	for _, c := range fixture.StoredCases {
		t.Run(c.Name, func(t *testing.T) {
			computer := newHarvestProjectHome(t, fixture).install(t, fixture, "")
			if stdout, stderr, err := computer.harvest(); err != nil {
				t.Fatalf("harvest everything: %v\n%s%s", err, stdout, stderr)
			}
			for _, folder := range c.Removes {
				if err := os.RemoveAll(filepath.Join(computer.home, filepath.FromSlash(folder))); err != nil {
					t.Fatal(err)
				}
			}
			if c.Renames != "" {
				folder := filepath.Join(computer.home, filepath.FromSlash(c.Renames))
				if out, err := exec.Command("git", "-C", folder, "remote", "set-url", "origin", "https://github.com/example/renamed.git").CombinedOutput(); err != nil {
					t.Fatalf("rename the remote: %v\n%s", err, out)
				}
			}
			if c.Selected != "" {
				computer.configure(t, fixture, c.Selected)
			}
			moves := fixture.ids(t, c.Moves)
			projects := computer.projects(t)
			if len(projects) != len(fixture.Sessions) {
				t.Fatalf("%d sessions are stored, want %d", len(projects), len(fixture.Sessions))
			}
			args := []string{"--json"}
			for _, arg := range append([]string{"--project", c.Project}, c.Args...) {
				args = append(args, strings.ReplaceAll(arg, "{home}", computer.home))
			}
			if c.SourcesGone {
				for _, path := range computer.sources {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}
			for run := 1; run <= 2; run++ {
				if !c.SourcesGone {
					computer.changeSources(t, fixture)
				}
				stdout, stderr, err := computer.harvest(args...)
				if err != nil {
					t.Fatalf("harvest %d of the project: %v\n%s%s", run, err, stdout, stderr)
				}
				if got, want := reportedSessions(t, stdout), fixture.ids(t, c.Reports); !slices.Equal(got, want) {
					t.Errorf("harvest %d reported sessions\n got %v\nwant %v", run, got, want)
				}
				if sessions, folders := leftOutOfProject(t, stdout, computer.home); sessions != len(c.LeftOut) || !slices.Equal(folders, c.Folders) {
					t.Errorf("harvest %d left out %d sessions of %q, want %d of %q", run, sessions, folders, len(c.LeftOut), c.Folders)
				}
				if stderr != c.Prints {
					t.Errorf("harvest %d printed %q, want %q", run, stderr, c.Prints)
				}
				for id, project := range computer.projects(t) {
					if moved := project != projects[id]; moved != slices.Contains(moves, id) {
						t.Errorf("harvest %d moved session %s: %t, from %q to %q", run, id, moved, projects[id], project)
					}
				}
			}

			// What a person reads, and what each command in it then harvests.
			stdout, stderr, err := computer.harvest(slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "--json" })...)
			if err != nil {
				t.Fatalf("harvest the project without --json: %v\n%s%s", err, stdout, stderr)
			}
			verbose, details, err := computer.harvest(append(slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "--json" }), "--verbose")...)
			if err != nil {
				t.Fatalf("harvest the project with --verbose: %v\n%s%s", err, verbose, details)
			}
			for name, text := range map[string]string{"the report": stdout, "the full report": details} {
				if c.Says == "" && strings.Contains(text, "left out, because Peasant") || !strings.Contains(text, c.Says) {
					t.Errorf("%s says\n%s\nwant in it\n%s", name, text, c.Says)
				}
			}
			var harvested []string
			for line := range strings.Lines(c.Says) {
				command, named := strings.CutPrefix(line, "  peasant harvest ")
				if !named {
					continue
				}
				stdout, stderr, err := computer.harvest(append(shellWords(t, computer.home, command), "--json")...)
				if err != nil {
					t.Fatalf("run %q: %v\n%s%s", line, err, stdout, stderr)
				}
				sessions := reportedSessions(t, stdout)
				if len(sessions) == 0 {
					t.Errorf("%q harvests nothing", line)
				}
				harvested = append(harvested, sessions...)
			}
			slices.Sort(harvested)
			want := slices.DeleteFunc(fixture.ids(t, c.LeftOut), func(id string) bool { return slices.Contains(fixture.ids(t, c.NotNamed), id) })
			if !slices.Equal(harvested, want) {
				t.Errorf("the named commands harvest\n got %v\nwant %v", harvested, want)
			}
		})
	}
}

// leftOutOfProject is what the --json result of a harvest says it left out, with
// the folders below the home folder.
func leftOutOfProject(t *testing.T, stdout, home string) (int, []string) {
	t.Helper()
	var result struct {
		LeftOut struct {
			Sessions int      `json:"sessions"`
			Folders  []string `json:"folders"`
		} `json:"leftOutOfProject"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode the result: %v\n%s", err, stdout)
	}
	var folders []string
	for _, folder := range result.LeftOut.Folders {
		name, err := filepath.Rel(home, folder)
		if err != nil {
			t.Fatal(err)
		}
		folders = append(folders, filepath.ToSlash(name))
	}
	return result.LeftOut.Sessions, folders
}

// shellWords are the arguments a shell passes on for a command line.
func shellWords(t *testing.T, home, line string) []string {
	t.Helper()
	command := exec.Command("sh", "-c", "printf '%s\\0' "+line)
	command.Env = append(os.Environ(), "HOME="+home)
	out, err := command.Output()
	if err != nil {
		t.Fatalf("read the command %q in a shell: %v", line, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// reportedSessions are the ids in the --json result of a harvest, in order.
func reportedSessions(t *testing.T, stdout string) []string {
	t.Helper()
	var result struct {
		Sessions []struct {
			SessionID string `json:"sessionId"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode the result: %v\n%s", err, stdout)
	}
	ids := make([]string, 0, len(result.Sessions))
	for _, session := range result.Sessions {
		ids = append(ids, session.SessionID)
	}
	slices.Sort(ids)
	return ids
}

// TestHarvestProjectLeavesOtherProjectsAlone stores every project, makes every
// stored index one revision old, and takes away the other projects' files. A
// harvest of one project then refreshes that project and changes, reports and
// warns about nothing else.
func TestHarvestProjectLeavesOtherProjectsAlone(t *testing.T) {
	fixture := loadHarvestProjectFixture(t)
	computer := newHarvestProjectHome(t, fixture).install(t, fixture, "")
	if stdout, stderr, err := computer.harvest(); err != nil {
		t.Fatalf("harvest everything: %v\n%s%s", err, stdout, stderr)
	}
	index := slices.IndexFunc(fixture.Cases, func(c harvestProjectCase) bool { return c.Name == "the-project-folder" })
	project := fixture.ids(t, fixture.Cases[index].Harvests)
	computer.sql(t, sqlite.OpenReadWrite, "UPDATE sessions SET index_version = index_version - 1", nil)
	for id, path := range computer.sources {
		if !slices.Contains(project, id) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := computer.rows(t)

	stdout, stderr, err := computer.harvest("--project", filepath.Join(computer.home, "code", "recipes"), "--json")
	if err != nil {
		t.Fatalf("harvest the project: %v\n%s%s", err, stdout, stderr)
	}
	var result struct {
		Diagnostics []ingest.DiagnosticEntry `json:"diagnostics"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode the result: %v\n%s", err, stdout)
	}
	if reported := reportedSessions(t, stdout); !slices.Equal(reported, project) {
		t.Errorf("reported sessions\n got %v\nwant %v", reported, project)
	}
	if len(result.Diagnostics) != 0 || stderr != "" {
		t.Errorf("the run warned: %+v\n%s", result.Diagnostics, stderr)
	}
	after := computer.rows(t)
	if len(after) != len(fixture.Sessions) {
		t.Errorf("%d sessions are stored, want all %d", len(after), len(fixture.Sessions))
	}
	for id, row := range before {
		if slices.Contains(project, id) == (row == after[id]) {
			t.Errorf("session %s: in the project %t, row before\n%s\nafter\n%s", id, slices.Contains(project, id), row, after[id])
		}
	}
}
