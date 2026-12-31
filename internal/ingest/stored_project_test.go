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
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/stored_project.yaml
var storedProjectYAML []byte

//go:embed testdata/stored_project_moved.yaml
var storedProjectMovedYAML []byte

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
	// openCode is a folder of OpenCode's own data, harvested too when set.
	openCode string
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
			Dropped []string `yaml:"dropped"`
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
				case "remove-remote":
					mustGitCmd(t, world.folders["checkout"], "git", "remote", "remove", "origin")
				case "lock-folder", "unlock-folder":
					mode := os.FileMode(0)
					if step == "unlock-folder" {
						mode = 0o755
					}
					if err := os.Chmod(world.folders["checkout"], mode); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(world.folders["checkout"], 0o755) })
				case "rename-recorded-folder":
					world.renameRecordedFolder(t, "worktree")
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
				if slices.Contains(c.Dropped, storedProjectFolder(id)) {
					if storedRemote(now) != "" || now.ProjectHash == was.ProjectHash {
						t.Errorf("%s is still stored with remote %q and its earlier project", id, storedRemote(now))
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

// renameRecordedFolder makes the transcripts of a folder name another one that is
// not there.
func (w *storedProjectWorld) renameRecordedFolder(t *testing.T, folder string) {
	t.Helper()
	for number := range storedProjectSessionsPerFolder {
		path := filepath.Join(w.source, "-workspace", storedProjectSession(folder, number).String()+".jsonl")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := strings.ReplaceAll(string(data), w.folders[folder], w.folders[folder]+"-elsewhere")
		if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
			t.Fatal(err)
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
	sources := map[ingest.Harness]ingest.SourceConfig{
		ingest.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(w.source)}},
	}
	if w.openCode != "" {
		sources[ingest.HarnessOpenCode] = ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(w.openCode)}}
	}
	pipeline, err := newTestPipeline(files, &ingest.ExecGitResolver{}, ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
		Sources:   sources,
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

// TestStoredProjectOfAMovedOpenCodeProject harvests a session of a deleted
// worktree. OpenCode's own tables name the folder of its project, and can name
// another one later.
func TestStoredProjectOfAMovedOpenCodeProject(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Original      string   `yaml:"original"`
		Cases         []struct {
			Name   string `yaml:"name"`
			Now    string `yaml:"now"`
			Remote string `yaml:"remote"`
			Keeps  bool   `yaml:"keeps"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(storedProjectMovedYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	const session = "ses_3cd91f52effeXd3QAJ54jOyzP1"
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			world := newStoredProjectWorld(t, fixture.Original)
			// The store names a folder by its physical path.
			root, err := filepath.EvalSymlinks(filepath.Dir(world.output))
			if err != nil {
				t.Fatal(err)
			}
			world.openCode = filepath.Join(root, "harness-data")
			if err := os.MkdirAll(world.openCode, 0o700); err != nil {
				t.Fatal(err)
			}
			database := filepath.Join(world.openCode, "opencode.db")
			checkout := filepath.Join(root, "checkout")
			buildOpenCodeProjectAttributionDatabase(t, database, session, filepath.Join(root, "worktree"), checkout, "app")
			world.harvest(t, false)
			before := world.location(t, session)
			if storedRemote(before) != fixture.Original {
				t.Fatalf("the session was first stored with remote %q, want %q", storedRemote(before), fixture.Original)
			}

			if err := os.RemoveAll(world.folders["worktree"]); err != nil {
				t.Fatal(err)
			}
			now := filepath.Join(root, c.Now)
			if now != checkout {
				if err := os.Rename(checkout, now); err != nil {
					t.Fatal(err)
				}
				if c.Remote == "" {
					mustGitCmd(t, now, "git", "remote", "remove", "origin")
				} else {
					mustGitCmd(t, now, "git", "remote", "set-url", "origin", c.Remote)
				}
			}
			conn, err := sqlite.OpenConn(database, sqlite.OpenReadWrite)
			if err != nil {
				t.Fatal(err)
			}
			err = sqlitex.Execute(conn, `UPDATE project SET worktree = ?, name = 'app now'`, &sqlitex.ExecOptions{Args: []any{now}})
			if err := errors.Join(err, conn.Close()); err != nil {
				t.Fatal(err)
			}
			world.force = true
			for range 2 {
				world.harvest(t, false)
				after := world.location(t, session)
				if keeps := storedRemote(after) == fixture.Original && after.ProjectHash == before.ProjectHash; keeps != c.Keeps {
					t.Errorf("the session kept its remote and project: %t, want %t (%q, %s)", keeps, c.Keeps, storedRemote(after), after.HostSlug)
				}
				saved := world.savedMetadata(t, session, after)
				if saved.Project.FilePath != now {
					t.Errorf("the project folder is %q, want the one OpenCode names now, %q", saved.Project.FilePath, now)
				}
			}
		})
	}
}

func (w *storedProjectWorld) location(t *testing.T, id ingest.SessionID) ingest.SessionLocation {
	t.Helper()
	db := openEvidenceStore(t, w.database)
	found, err := db.BulkLookupSessionLocations(t.Context(), []ingest.SessionID{id})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	location, stored := found[id]
	if !stored {
		t.Fatalf("session %s is not stored", id)
	}
	return location
}

func (w *storedProjectWorld) savedMetadata(t *testing.T, id ingest.SessionID, location ingest.SessionLocation) ingest.UnifiedMetadata {
	t.Helper()
	data, err := os.ReadFile(ingest.SessionMetadataPath(w.output, string(location.HostSlug), id.String(), ""))
	if err != nil {
		t.Fatal(err)
	}
	var metadata ingest.UnifiedMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	return metadata
}

func storedRemote(location ingest.SessionLocation) string {
	if location.GitRemote == nil {
		return ""
	}
	return *location.GitRemote
}
