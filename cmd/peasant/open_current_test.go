package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/testutil/harnesshome"
)

//go:embed testdata/open-current.yaml
var openCurrentYAML []byte

// openCurrentLiteral marks an environment value that is not a session name.
const openCurrentLiteral = "="

type openCurrentCase struct {
	Name     string `yaml:"name"`
	Sessions []struct {
		Name       string         `yaml:"name"`
		Harness    ingest.Harness `yaml:"harness"`
		Folder     string         `yaml:"folder"`
		MinutesAgo int            `yaml:"minutes_ago"`
		Parent     string         `yaml:"parent"`
	} `yaml:"sessions"`
	In           string            `yaml:"in"`
	Environment  map[string]string `yaml:"environment"`
	Arguments    []string          `yaml:"arguments"`
	Indexed      []string          `yaml:"indexed"`
	Want         string            `yaml:"want"`
	Line         string            `yaml:"line"`
	LineContains string            `yaml:"line_contains"`
}

func openCurrentID(harness ingest.Harness, name string) string {
	switch {
	case name == "":
		return ""
	case harness == ingest.HarnessOpenCode:
		return "ses_" + name
	default:
		return uuid.NewSHA1(uuid.NameSpaceURL, []byte(string(harness)+"/"+name)).String()
	}
}

// TestOpenCurrentSession runs `peasant open` without an id through the
// production harvest, store and output path for every fixture case.
func TestOpenCurrentSession(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string          `yaml:"requiredNames"`
		Cases         []openCurrentCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(openCurrentYAML, &fixture); err != nil {
		t.Fatalf("decode the open-current fixture: %v", err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			if (tc.Want == "") == (tc.Line == "" && tc.LineContains == "") {
				t.Fatal("a case names either the session that opens or the failure line")
			}
			runOpenCurrentCase(t, tc)
		})
	}
}

func runOpenCurrentCase(t *testing.T, tc openCurrentCase) {
	world := newOpenWorld(t, openOutputCase{Prompt: "unused", Transcript: "valid", Config: "valid", Server: openServerRunning, Dashboard: openDashboardFake})
	// The shared world records one session of its own. This test writes them all.
	if err := os.RemoveAll(filepath.Join(world.root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	folders := map[string]string{"repo": world.repo}
	for _, name := range []string{"plain", "elsewhere"} {
		folders[name] = filepath.Join(world.root, name)
		if err := os.MkdirAll(folders[name], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	folders["worktree"] = filepath.Join(world.root, "worktree")
	if out, err := exec.Command("git", "-C", world.repo, "worktree", "add", "-q", "-b", "side", folders["worktree"]).CombinedOutput(); err != nil {
		t.Fatalf("add the worktree: %v\n%s", err, out)
	}

	home := filepath.Join(world.root, "home")
	var sources strings.Builder
	for harness := range ingest.DefaultAdapterRegistry {
		fmt.Fprintf(&sources, "  %s:\n    enabled: true\n    paths: [%s]\n", harness, harnesshome.Root(home, harness))
	}
	world.configPath = writeCfg(t, world.configDir(), "config.yaml", "version: 1\nsources:\n"+sources.String()+"output:\n  basePath: "+world.outputDir()+"\n")

	ids := make(map[string]string, len(tc.Sessions))
	for _, session := range tc.Sessions {
		ids[session.Name] = openCurrentID(session.Harness, session.Name)
		if err := harnesshome.Write(home, harnesshome.Session{
			Harness: session.Harness, ID: ids[session.Name], Parent: openCurrentID(session.Harness, session.Parent),
			Folder: folders[session.Folder], Prompt: "Work on " + session.Name, Activity: time.Now().Add(-time.Duration(session.MinutesAgo) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	world.servedID = ids[tc.Want]
	world.folder = folders[tc.In]
	world.environment = make(map[string]string, len(tc.Environment))
	for variable, value := range tc.Environment {
		literal, isLiteral := strings.CutPrefix(value, openCurrentLiteral)
		if !isLiteral {
			literal = ids[value]
		}
		world.environment[variable] = literal
	}

	args := []string{openCommandName, "--port", strconv.Itoa(world.port)}
	hook := false
	for _, argument := range tc.Arguments {
		for name, id := range ids {
			argument = strings.ReplaceAll(argument, "{id:"+name+"}", id)
		}
		hook = hook || argument == "--hook"
		args = append(args, argument)
	}
	stdout, stderr, err := world.execute(t, buildOpenCommand(world.dependencies(t)), args...)

	db := world.store(t)
	rows, listErr := db.ListSessionsFiltered(context.Background(), store.SessionListFilter{})
	if listErr != nil {
		t.Fatal(listErr)
	}
	var indexed, wantIndexed []string
	for _, row := range rows {
		indexed = append(indexed, row.SessionID)
		if published, err := db.HasPublication(context.Background(), row.SessionID); err != nil || published {
			t.Errorf("open published session %s (%v)", row.SessionID, err)
		}
	}
	for _, name := range tc.Indexed {
		wantIndexed = append(wantIndexed, ids[name])
	}
	slices.Sort(indexed)
	slices.Sort(wantIndexed)
	if !slices.Equal(indexed, wantIndexed) {
		t.Errorf("the store holds %v, want %v (%v)", indexed, wantIndexed, tc.Indexed)
	}

	opened := world.openedURLs()
	if tc.Want == "" {
		if exitCodeFor(err) == 0 || stdout != "" || len(opened) != 0 {
			t.Errorf("a failed open must exit non-zero, print nothing on stdout and open nothing: err=%v stdout=%q opened=%q", err, stdout, opened)
		}
		line := strings.TrimSuffix(stderr, "\n")
		if strings.Contains(line, "\n") {
			t.Errorf("a failure is one line, got %q", stderr)
		}
		want := strings.NewReplacer("{peasant}", world.commandPrefix(), "{folder}", world.folder).Replace(tc.Line)
		if tc.Line != "" && line != want {
			t.Errorf("line =\n%s\nwant\n%s", line, want)
		}
		if !strings.Contains(line, tc.LineContains) {
			t.Errorf("line %q does not name %q", line, tc.LineContains)
		}
		return
	}
	if err != nil || stderr != "" {
		t.Fatalf("open failed: %v; stderr=%q", err, stderr)
	}
	if hook {
		var response hookStop
		if err := json.Unmarshal([]byte(stdout), &response); err != nil || response.Continue {
			t.Fatalf("hook response = %q (%v)", stdout, err)
		}
		stdout = response.StopReason
	}
	if len(opened) != 1 {
		t.Fatalf("opened %q, want one address", opened)
	}
	address, parseErr := url.Parse(opened[0])
	if parseErr != nil || filepath.Base(address.Path) != ids[tc.Want] {
		t.Errorf("opened %q, want session %s (%s)", opened[0], tc.Want, ids[tc.Want])
	}
	if want := fmt.Sprintf("peasant: opened \"Work on %s\" · not published\n%s", tc.Want, opened[0]); strings.TrimSuffix(stdout, "\n") != want {
		t.Errorf("printed %q, want %q", stdout, want)
	}
}
