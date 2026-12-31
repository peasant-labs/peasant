package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/stored_project.yaml
var storedProjectYAML []byte

// storedProjectSessionsPerFolder is enough for a stopped harvest to leave some
// sessions of every folder done and some not.
const storedProjectSessionsPerFolder = 4

// stoppingFileSystem ends a harvest after it installed a number of saved
// metadata files, before the store has recorded the last of them.
type stoppingFileSystem struct {
	*ingest.OSFileSystem
	left atomic.Int32
	stop context.CancelFunc
}

func (f *stoppingFileSystem) Rename(from, to string) error {
	err := f.OSFileSystem.Rename(from, to)
	if strings.HasSuffix(to, "--metadata.json") && f.left.Add(-1) == 0 {
		f.stop()
	}
	return err
}

type storedProjectWorld struct {
	source, output, database string
	// folders is where the sessions of each folder name ran.
	folders map[string]string
	// older harvests as the build before this one, and force as --force does.
	older, force bool
}

// storedProjectSession is the session of a folder with a number, and
// storedProjectFolder the folder of a session.
func storedProjectSession(folder string, number int) ingest.SessionID {
	return ingest.SessionID(fmt.Sprintf("%08d-0000-4000-8000-%012d", slices.Index(storedProjectFolders(), folder)+1, number))
}

func storedProjectFolder(id ingest.SessionID) string {
	for _, folder := range storedProjectFolders() {
		for number := range storedProjectSessionsPerFolder {
			if storedProjectSession(folder, number) == id {
				return folder
			}
		}
	}
	return ""
}

// storedProjectFolders are a checkout, a linked worktree of it and a repository
// that has no remote.
func storedProjectFolders() []string { return []string{"checkout", "worktree", "unshared"} }

func TestStoredProjectOfAFolderThatIsGone(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Original      string   `yaml:"original"`
		Replacement   string   `yaml:"replacement"`
		Cases         []struct {
			Name    string   `yaml:"name"`
			Upgrade bool     `yaml:"upgrade"`
			Force   bool     `yaml:"force"`
			Steps   []string `yaml:"steps"`
			Moved   []string `yaml:"moved"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(storedProjectYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			world := newStoredProjectWorld(t, fixture.Original)
			world.older = c.Upgrade
			world.harvest(t, false)
			before := world.locations(t)
			for id, location := range before {
				want := fixture.Original
				if storedProjectFolder(id) == "unshared" {
					want = ""
				}
				if got := storedRemote(location); got != want {
					t.Fatalf("%s was first stored with remote %q, want %q", id, got, want)
				}
			}
			world.older, world.force = false, c.Force
			for number, step := range c.Steps {
				switch step {
				case "delete-folders":
					for _, folder := range []string{"worktree", "unshared"} {
						if err := os.RemoveAll(world.folders[folder]); err != nil {
							t.Fatal(err)
						}
					}
				case "change-sources":
					world.changeSources(t, number)
				case "new-remote":
					mustGitCmd(t, world.folders["checkout"], "git", "remote", "set-url", "origin", fixture.Replacement)
				case "lose-saved-files":
					world.loseSavedFiles(t)
				case "harvest":
					world.harvest(t, false)
				case "stopped-harvest":
					world.stoppedHarvest(t)
				default:
					t.Fatalf("unknown step %q", step)
				}
			}
			after := world.locations(t)
			for id, was := range before {
				now := after[id]
				if slices.Contains(c.Moved, storedProjectFolder(id)) {
					if storedRemote(now) != fixture.Replacement || now.ProjectHash == was.ProjectHash {
						t.Errorf("%s is stored with remote %q, want the new %q", id, storedRemote(now), fixture.Replacement)
					}
					continue
				}
				if storedRemote(now) != storedRemote(was) || now.ProjectHash != was.ProjectHash || now.HostSlug != was.HostSlug {
					t.Errorf("%s moved from %q (%s) to %q (%s)", id, storedRemote(was), was.HostSlug, storedRemote(now), now.HostSlug)
				}
			}
		})
	}
}

// newStoredProjectWorld makes a checkout, a linked worktree of it and a
// repository with no remote, and writes the transcripts of sessions that ran in
// each.
func newStoredProjectWorld(t *testing.T, remote string) *storedProjectWorld {
	t.Helper()
	root := t.TempDir()
	world := &storedProjectWorld{
		source: filepath.Join(root, "source"), output: filepath.Join(root, "output"), database: filepath.Join(root, "peasant.db"),
		folders: map[string]string{
			"checkout": filepath.Join(root, "checkout"),
			"worktree": filepath.Join(root, "worktree"),
			"unshared": filepath.Join(root, "unshared"),
		},
	}
	for _, folder := range []string{"checkout", "unshared"} {
		path := world.folders[folder]
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		mustGitCmd(t, path, "git", "init", "-q", "-b", "main")
		mustGitCmd(t, path, "git", "-c", "user.email="+testutil.TestEmail, "-c", "user.name=Test User", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "initial")
	}
	mustGitCmd(t, world.folders["checkout"], "git", "remote", "add", "origin", remote)
	mustGitCmd(t, world.folders["checkout"], "git", "worktree", "add", "-q", "-b", "feature", world.folders["worktree"])
	if err := os.MkdirAll(filepath.Join(world.source, "-workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, folder := range storedProjectFolders() {
		for number := range storedProjectSessionsPerFolder {
			world.append(t, folder, number, 0)
		}
	}
	return world
}

// append writes one exchange to a transcript. The files are older than a
// session that is still running, and each round is newer than the last.
func (w *storedProjectWorld) append(t *testing.T, folder string, number, round int) {
	t.Helper()
	id := storedProjectSession(folder, number).String()
	path := filepath.Join(w.source, "-workspace", id+".jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	for _, role := range []string{"user", "assistant"} {
		line, err := json.Marshal(storedProjectLine{
			Type: role, SessionID: id, UUID: fmt.Sprintf("%s-%d-%s", id, round, role), Timestamp: at, CWD: w.folders[folder],
			Message: storedProjectMessage{Role: role, Content: fmt.Sprintf("synthetic %s text %d", role, round)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

type storedProjectLine struct {
	Type      string               `json:"type"`
	SessionID string               `json:"sessionId"`
	UUID      string               `json:"uuid"`
	Timestamp string               `json:"timestamp"`
	CWD       string               `json:"cwd"`
	Message   storedProjectMessage `json:"message"`
}

type storedProjectMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (w *storedProjectWorld) changeSources(t *testing.T, round int) {
	t.Helper()
	for _, folder := range storedProjectFolders() {
		for number := range storedProjectSessionsPerFolder {
			w.append(t, folder, number, round+1)
		}
	}
}

// loseSavedFiles removes every second saved transcript, as a harvest that was
// stopped between two files does.
func (w *storedProjectWorld) loseSavedFiles(t *testing.T) {
	t.Helper()
	saved, err := filepath.Glob(filepath.Join(w.output, "*", "*", "*--transcript.jsonl"))
	if err != nil || len(saved) == 0 {
		t.Fatalf("no saved transcripts: %v", err)
	}
	for i := 0; i < len(saved); i += 2 {
		if err := os.Remove(saved[i]); err != nil {
			t.Fatal(err)
		}
	}
}

// stoppedHarvest leaves what a harvest that was killed leaves: saved files that
// the store has no record of.
func (w *storedProjectWorld) stoppedHarvest(t *testing.T) {
	t.Helper()
	recorded, err := os.ReadFile(w.database)
	if err != nil {
		t.Fatal(err)
	}
	w.harvest(t, true)
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(w.database + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(w.database, recorded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *storedProjectWorld) harvest(t *testing.T, stopped bool) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	files := &stoppingFileSystem{OSFileSystem: &ingest.OSFileSystem{}, stop: stop}
	if stopped {
		files.left.Store(storedProjectSessionsPerFolder)
	}
	db := openEvidenceStore(t, w.database)
	versions := maps.Clone(ingest.HarvesterVersionRegistry)
	if w.older {
		target := versions[ingest.HarnessClaudeCode]
		target.AdapterVersion--
		target.IndexerVersion--
		versions[ingest.HarnessClaudeCode] = target
	}
	pipeline, err := newTestPipeline(files, &ingest.ExecGitResolver{}, ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
		Sources: map[ingest.Harness]ingest.SourceConfig{
			ingest.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(w.source)}},
		},
		OutputDir: ingest.ResolvedPath(w.output), Parallelism: 2, Force: w.force,
	}, ingest.WithHarvesterVersions(versions), ingest.WithStore(db), ingest.WithMetricsStore(db), ingest.WithIndexers(ingest.NewIndexerRegistry(files, ingest.IndexerRegistryOptions{})))
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(ctx)
	switch {
	case stopped && ctx.Err() == nil:
		t.Fatal("the harvest ended before it could be stopped")
	case !stopped && (err != nil || result.Summary.Errors != 0 || result.Summary.StoreError != nil):
		t.Fatalf("harvest: error=%v result=%+v", err, result)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func (w *storedProjectWorld) locations(t *testing.T) map[ingest.SessionID]ingest.SessionLocation {
	t.Helper()
	var ids []ingest.SessionID
	for _, folder := range storedProjectFolders() {
		for number := range storedProjectSessionsPerFolder {
			ids = append(ids, storedProjectSession(folder, number))
		}
	}
	db := openEvidenceStore(t, w.database)
	locations, err := db.BulkLookupSessionLocations(t.Context(), ids)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if len(locations) != len(ids) {
		t.Fatalf("%d sessions are stored, want %d", len(locations), len(ids))
	}
	return locations
}

func storedRemote(location ingest.SessionLocation) string {
	if location.GitRemote == nil {
		return ""
	}
	return *location.GitRemote
}
