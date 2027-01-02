package api

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testkit/testwait"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/kickstart_commit.yaml
var kickstartCommitYAML []byte

// settingsSectionsManifest is the settings page's section manifest, where the
// finish menu's automatic-publishing link must land.
const settingsSectionsManifest = "../../web/src/app/testdata/settings-sections.yaml"

// TestKickstartCommit runs the commit fixture against the mounted server: the
// save, its refusal with rows, the import that follows, and what each tab hears.
func TestKickstartCommit(t *testing.T) {
	runKickstartScript(t, kickstartCommitYAML)
}

//go:embed testdata/kickstart_ticked_import.yaml
var kickstartTickedImportYAML []byte

// TestKickstartImportsOnlyWhatIsTicked runs the selection page's save over real
// project folders: after it, the local store holds what was ticked and nothing
// else, whichever way the ticks came to be.
func TestKickstartImportsOnlyWhatIsTicked(t *testing.T) {
	runKickstartScript(t, kickstartTickedImportYAML)
}

//go:embed testdata/kickstart_new_projects.yaml
var kickstartNewProjectsYAML []byte

// TestKickstartImportsNewProjects runs the box beside the list, and the branches
// of other worktrees, through the save and the imports that come after it.
func TestKickstartImportsNewProjects(t *testing.T) {
	runKickstartScript(t, kickstartNewProjectsYAML)
}

// kickstartIngestCheck is what a case requires of the imports the server ran.
type kickstartIngestCheck struct {
	// Runs waits until this many imports have started.
	Runs int `yaml:"runs"`
	// Finished waits until this many imports have ended.
	Finished int `yaml:"finished"`
	// None requires that no import has started.
	None bool `yaml:"none"`
	// SelectionMode and Sessions are the live saved selection the last started
	// import saw when it began.
	SelectionMode string   `yaml:"selectionMode"`
	Sessions      []string `yaml:"sessions"`
	// Present and Absent name sessions the local store must and must not hold.
	Present []string `yaml:"present"`
	Absent  []string `yaml:"absent"`
}

// kickstartRetentionCheck is what a case requires of the Claude retention writes.
type kickstartRetentionCheck struct {
	// Calls are the periods written, in order.
	Calls []int `yaml:"calls"`
	// SawSavedFile requires the configuration to be saved when each was written.
	SawSavedFile bool `yaml:"sawSavedFile"`
}

// kickstartEditConfig replaces one piece of text in the configuration file.
type kickstartEditConfig struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

type kickstartIngestRun struct {
	selection config.SelectionConfig
}

type kickstartRetentionCall struct {
	days int
	file string
}

// kickstartCommitWorld is what the commit fixtures add to a world: recordings
// for the import to read, a hold on the import, and a record of what it saw.
type kickstartCommitWorld struct {
	mu         sync.Mutex
	dir        string
	recordings string
	output     string
	homes      testXDGHomes
	real       bool
	// computer is set when the case has recordings in real project folders.
	computer  bool
	gate      chan struct{}
	started   []kickstartIngestRun
	finished  int
	retention []kickstartRetentionCall
	// retentionFails is the text a retention write fails with; empty succeeds.
	retentionFails string
	wake           chan struct{}
	// violation is the first way an import broke the case's boundary. The import
	// runs on the server's goroutine, where a test cannot fail, so it records the
	// breach and the case fails from its next wait or, at the latest, at its end.
	violation string
	// broken is closed when violation is first set, so a step that waits on an
	// event stops waiting for one an import that was refused will never publish.
	broken    chan struct{}
	nextSteps []onboarding.NextStep
	sync      *syncHandler
}

func (c *kickstartCommitWorld) prepare(t *testing.T, dir string, homes testXDGHomes, spec kickstartSpec) {
	t.Helper()
	// Rules name folders by their physical path, and a temporary folder can be a link.
	if physical, err := filepath.EvalSymlinks(dir); err == nil {
		dir = physical
	}
	c.dir, c.homes = dir, homes
	c.recordings = filepath.Join(dir, "recordings")
	c.output = filepath.Join(dir, "managed")
	c.wake = make(chan struct{})
	c.broken = make(chan struct{})
	c.retentionFails = spec.RetentionFails
	for _, step := range spec.NextSteps {
		c.nextSteps = append(c.nextSteps, onboarding.NextStep(step))
	}
	t.Cleanup(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.violation != "" {
			t.Errorf("an import broke the case's boundary: %s", c.violation)
		}
	})
	if spec.HoldIngest {
		c.gate = make(chan struct{}, 16)
		// A held import must not outlive the case.
		t.Cleanup(func() {
			for range 16 {
				select {
				case c.gate <- struct{}{}:
				default:
				}
			}
		})
	}
	if spec.Computer != nil {
		c.real, c.computer = true, true
		c.record(t, spec.Computer)
	}
	if len(spec.Recordings) == 0 {
		return
	}
	c.real = true
	project := filepath.Join(c.recordings, "-workspace")
	cwd := filepath.Join(dir, "cwd")
	for _, path := range []string{project, cwd} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range spec.Recordings {
		// writeClaudeSession backdates the recording by two hours. A recording
		// modified moments ago is still being written, so the import counts it as
		// active and leaves it out of the new and updated counts the finish panel
		// reports.
		writeClaudeSession(t, filepath.Join(project, id+".jsonl"), id, cwd, "main")
	}
}

// record writes a recording for each session id in its project folder, which it
// makes a Git checkout the first time it is named.
func (c *kickstartCommitWorld) record(t *testing.T, projects map[string][]string) {
	t.Helper()
	for folder, ids := range projects {
		cwd := filepath.Join(c.dir, folder)
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(cwd, ".git")); errors.Is(err, os.ErrNotExist) {
			initSelectionRepo(t, cwd, "https://example.test/acme/"+filepath.Base(folder)+".git", "main")
		}
		c.write(t, folder, "main", ids)
	}
}

// kickstartBranch is a new branch of a project and its recordings. In is the
// worktree folder it is checked out in, or empty for the project's own folder.
type kickstartBranch struct {
	Of       string   `yaml:"of"`
	In       string   `yaml:"in"`
	Branch   string   `yaml:"branch"`
	Sessions []string `yaml:"sessions"`
	// Writes is the branch the recordings name, when it is not the one checked out.
	Writes string `yaml:"writes"`
}

func (c *kickstartCommitWorld) recordBranch(t *testing.T, added kickstartBranch) {
	t.Helper()
	folder, args := added.In, []string{"worktree", "add", "-q", "-b", added.Branch, filepath.Join(c.dir, added.In)}
	if folder == "" {
		folder, args = added.Of, []string{"checkout", "-q", "-b", added.Branch}
	}
	checkout := exec.Command("git", args...)
	checkout.Dir = filepath.Join(c.dir, added.Of)
	if out, err := checkout.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	if added.Writes != "" {
		added.Branch = added.Writes
	}
	c.write(t, folder, added.Branch, added.Sessions)
}

func (c *kickstartCommitWorld) recordPlain(t *testing.T, folders map[string][]string) {
	t.Helper()
	for folder, ids := range folders {
		c.write(t, folder, "", ids)
	}
}

func (c *kickstartCommitWorld) shell(t *testing.T, commands string) {
	t.Helper()
	run := exec.Command("sh", "-e", "-c", commands)
	run.Dir = c.dir
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", commands, err, out)
	}
}

// write adds a recording for each session id that worked in the folder.
func (c *kickstartCommitWorld) write(t *testing.T, folder, branch string, ids []string) {
	t.Helper()
	cwd := filepath.Join(c.dir, folder)
	recordings := filepath.Join(c.recordings, "-"+strings.ReplaceAll(folder, "/", "-"))
	for _, path := range []string{recordings, cwd} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		path := filepath.Join(recordings, id+".jsonl")
		writeClaudeSession(t, path, id, cwd, branch)
		// It starts when the case records it: before a save or after it.
		startNow(t, path)
	}
}

// openStore opens the local store the import writes.
func (c *kickstartCommitWorld) openStore(options ...store.OpenOption) (*store.Store, error) {
	managed, err := store.ManagedGenerationOptions(c.output)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(c.homes.dbPath()), 0o700); err != nil {
		return nil, err
	}
	return store.Open(c.homes.dbPath(), append(managed, options...)...)
}

// stored reads the sessions the local store holds, as the server's own store does.
func (c *kickstartCommitWorld) stored(ctx context.Context) ([]store.IngestedSessionRow, error) {
	db, err := c.openStore()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return db.AllIngestedSessions(ctx)
}

// harvest imports each session alone, with the pipeline and the scope of
// `peasant harvest --session`. It changes no configuration.
func (w *kickstartWorld) harvest(index int, ids []string) {
	w.t.Helper()
	for _, id := range ids {
		built, err := w.saving.sync.newIngestPipeline(ingest.NewProgressState(), &ingestSessionScope{id: ingest.SessionID(id), harness: ingest.HarnessClaudeCode})
		if err != nil {
			w.fail(index, "build the harvest of session %s: %v", id, err)
		}
		_, err = built.pipeline.Run(w.t.Context())
		built.release()
		if err != nil {
			w.fail(index, "harvest session %s: %v", id, err)
		}
	}
}

// tuneEnv replaces the parts of the session environment a case varies.
func (c *kickstartCommitWorld) tuneEnv(env *kickstartEnv) {
	if c.nextSteps != nil {
		steps := append([]onboarding.NextStep(nil), c.nextSteps...)
		env.nextSteps = func() []onboarding.NextStep { return steps }
	}
}

// fill replaces the case's placeholders in a document: {dir}, {recordings}, and
// {sources}, a sources block that turns every harness off except Claude Code,
// read from the recordings directory.
func (c *kickstartCommitWorld) fill(text string) string {
	sources := "sources:\n  " + ingest.HarnessClaudeCode.String() + ":\n    enabled: true\n    paths: [" + c.recordings + "]\n"
	var others []string
	for harness := range ingest.DefaultAdapterRegistry {
		if harness != ingest.HarnessClaudeCode {
			others = append(others, harness.String())
		}
	}
	slices.Sort(others)
	for _, harness := range others {
		sources += "  " + harness + ":\n    enabled: false\n    paths: []\n"
	}
	return strings.NewReplacer("{sources}\n", sources, "{sources}", sources, "{recordings}", c.recordings, "{dir}", c.dir).Replace(text)
}

// serverConfig is the configuration the server starts with. A computer's server
// starts with the case's file, so that an import before any save reads only the
// case's own recordings.
func (c *kickstartCommitWorld) serverConfig(t *testing.T, file string) *config.Config {
	t.Helper()
	cfg := config.BaseConfig()
	if c.computer {
		parsed, err := config.Parse([]byte(file))
		if err != nil {
			t.Fatalf("parse the case's configuration: %v", err)
		}
		cfg = parsed
	}
	cfg.Output.BasePath = c.output
	return cfg
}

func (c *kickstartCommitWorld) changed() {
	close(c.wake)
	c.wake = make(chan struct{})
}

// tuneSync replaces how the server runs an import. A world with recordings runs
// the real pipeline over them; any other world finishes the import at once, so
// no case reads the developer's own sessions. Both record what the import saw
// and wait on the hold.
func (c *kickstartCommitWorld) tuneSync(sh *syncHandler) {
	c.sync = sh
	real := sh.runIngestPipeline
	sh.ingestRun = func(progress *ingest.ProgressState) {
		cfg := sh.currentConfig()
		c.mu.Lock()
		c.started = append(c.started, kickstartIngestRun{selection: cfg.Selection})
		c.changed()
		c.mu.Unlock()
		if c.gate != nil {
			<-c.gate
		}
		if c.real && c.guardSources(cfg) {
			real(progress)
		} else {
			sh.mu.Lock()
			sh.ingestStatus = "done"
			sh.ingestResult = &ingest.PipelineResult{}
			sh.mu.Unlock()
		}
		c.mu.Lock()
		c.finished++
		c.changed()
		c.mu.Unlock()
	}
}

// guardSources reports whether the import may run: it may not when it would read
// outside the case directory. It records the breach for the case to fail on and
// never panics, because it runs on the server's goroutine.
func (c *kickstartCommitWorld) guardSources(cfg *config.Config) bool {
	for harness := range ingest.DefaultAdapterRegistry {
		provider, ok := cfg.Sources.Provider(harness)
		if !ok || !provider.Enabled {
			continue
		}
		for _, path := range provider.Paths {
			if !strings.HasPrefix(path, c.dir) {
				c.mu.Lock()
				if c.violation == "" {
					c.violation = "the import would read " + path + ", outside the case directory " + c.dir + "; name {sources} in the case's configuration"
					close(c.broken)
				}
				c.changed()
				c.mu.Unlock()
				return false
			}
		}
	}
	return true
}

// writeRetention records each Claude retention write and the configuration at
// that moment, and writes nothing.
func (c *kickstartCommitWorld) writeRetention(configPath string) func(int) error {
	return func(days int) error {
		file, _ := os.ReadFile(configPath)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.retention = append(c.retention, kickstartRetentionCall{days: days, file: string(file)})
		if c.retentionFails != "" {
			return errors.New(c.retentionFails)
		}
		return nil
	}
}

// breached fails the step when an import broke the case's boundary.
func (w *kickstartWorld) breached(index int) {
	w.t.Helper()
	w.saving.mu.Lock()
	violation := w.saving.violation
	w.saving.mu.Unlock()
	w.fail(index, "an import broke the case's boundary: %s", violation)
}

func (w *kickstartWorld) releaseIngest() {
	if w.saving.gate == nil {
		w.t.Fatalf("case %q: releaseIngest needs holdIngest in the world", w.name)
	}
	w.saving.gate <- struct{}{}
}

// waitFor waits until the commit world's counters satisfy ready.
func (w *kickstartWorld) waitFor(index int, what string, ready func() bool) {
	w.t.Helper()
	ctx := testwait.Context(w.t)
	for {
		w.saving.mu.Lock()
		ok := ready()
		wake := w.saving.wake
		w.saving.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-wake:
		case <-w.saving.broken:
			w.breached(index)
		case <-ctx.Done():
			w.fail(index, "waited for %s and it did not happen", what)
		}
	}
}

func (w *kickstartWorld) ingestCheck(index int, check kickstartIngestCheck) {
	w.t.Helper()
	if check.Runs > 0 {
		w.waitFor(index, "an import to start", func() bool { return len(w.saving.started) >= check.Runs })
	}
	if check.Finished > 0 {
		w.waitFor(index, "an import to end", func() bool { return w.saving.finished >= check.Finished })
	}
	w.saving.mu.Lock()
	started := append([]kickstartIngestRun(nil), w.saving.started...)
	w.saving.mu.Unlock()
	if check.None && len(started) != 0 {
		w.fail(index, "%d imports started, want none", len(started))
	}
	if check.Runs > 0 && len(started) != check.Runs {
		w.fail(index, "%d imports started, want %d", len(started), check.Runs)
	}
	if check.SelectionMode != "" || check.Sessions != nil {
		if len(started) == 0 {
			w.fail(index, "no import started, so none saw a selection")
		}
		saw := started[len(started)-1].selection
		if check.SelectionMode != "" && string(saw.Mode) != check.SelectionMode {
			w.fail(index, "the last import began with selection mode %q, want %q", saw.Mode, check.SelectionMode)
		}
		if check.Sessions != nil {
			got := append([]string(nil), saw.Harnesses[ingest.HarnessClaudeCode.String()].Sessions...)
			want := append([]string(nil), check.Sessions...)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				w.fail(index, "the last import began with sessions %v, want %v", got, want)
			}
		}
	}
	if len(check.Present) > 0 || len(check.Absent) > 0 {
		w.storeCheck(index, check)
	}
}

// storeCheck reads the local store the import wrote.
func (w *kickstartWorld) storeCheck(index int, check kickstartIngestCheck) {
	w.t.Helper()
	cfg := w.server.live.load()
	db, err := w.saving.openStore(store.WithWriteConfig(cfg.Write))
	if err != nil {
		w.fail(index, "open the local store: %v", err)
	}
	defer db.Close()
	for _, id := range check.Present {
		if row, err := db.SessionByID(context.Background(), id); err != nil || row == nil {
			w.fail(index, "the store should hold session %s: row=%v err=%v", id, row, err)
		}
	}
	for _, id := range check.Absent {
		if row, err := db.SessionByID(context.Background(), id); err != nil || row != nil {
			w.fail(index, "the store should not hold session %s: row=%v err=%v", id, row, err)
		}
	}
}

func (w *kickstartWorld) retentionCheck(index int, check kickstartRetentionCheck) {
	w.t.Helper()
	w.saving.mu.Lock()
	calls := append([]kickstartRetentionCall(nil), w.saving.retention...)
	w.saving.mu.Unlock()
	var days []int
	for _, call := range calls {
		days = append(days, call.days)
		if check.SawSavedFile && call.file == w.configBytes {
			w.fail(index, "retention %d was written before the configuration was saved", call.days)
		}
	}
	if !slices.Equal(days, check.Calls) {
		w.fail(index, "retention writes = %v, want %v", days, check.Calls)
	}
}

func (w *kickstartWorld) settingsSectionCheck(index int, id string) {
	w.t.Helper()
	data, err := os.ReadFile(settingsSectionsManifest)
	if err != nil {
		w.fail(index, "read the settings sections manifest: %v", err)
	}
	var manifest struct {
		Sections []struct {
			ID string `yaml:"id"`
		} `yaml:"sections"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		w.fail(index, "decode the settings sections manifest: %v", err)
	}
	for _, section := range manifest.Sections {
		if section.ID == id {
			return
		}
	}
	w.fail(index, "the settings page has no section %q", id)
}

func (w *kickstartWorld) configHas(index int, parts []string) {
	w.t.Helper()
	data, err := os.ReadFile(w.configPath)
	if err != nil {
		w.fail(index, "read the configuration file: %v", err)
	}
	for _, part := range parts {
		if !strings.Contains(string(data), part) {
			w.fail(index, "the configuration file should contain %q:\n%s", part, data)
		}
	}
}

func (w *kickstartWorld) writeConfig(index int, content string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(w.configPath), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		w.fail(index, "create the configuration directory: %v", err)
	}
	if err := os.WriteFile(w.configPath, []byte(w.saving.fill(content)), 0o600); err != nil {
		w.fail(index, "write the configuration file: %v", err)
	}
}

func (w *kickstartWorld) editConfig(index int, edit kickstartEditConfig) {
	w.t.Helper()
	data, err := os.ReadFile(w.configPath)
	if err != nil {
		w.fail(index, "read the configuration file: %v", err)
	}
	if !strings.Contains(string(data), edit.From) {
		w.fail(index, "the configuration file has no %q to change:\n%s", edit.From, data)
	}
	edited := strings.Replace(string(data), edit.From, edit.To, 1)
	if err := os.WriteFile(w.configPath, []byte(edited), 0o600); err != nil {
		w.fail(index, "write the configuration file: %v", err)
	}
}

type blockingSnapshotSource struct {
	inner   kickstartSnapshotSource
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

var _ kickstartSnapshotSource = (*blockingSnapshotSource)(nil)

func (b *blockingSnapshotSource) snapshotEvents(sessionID string) []schema.LocalKickstartEvent {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.inner.snapshotEvents(sessionID)
}

// TestKickstartSubscribeScanFirstOrder forces a scan broadcast to reach a newly
// subscribed kickstart client before its subscribe snapshot arrives, proving
// the scan-before-session ordering is handled deterministically.
func TestKickstartSubscribeScanFirstOrder(t *testing.T) {
	var sets kickstartListingSets
	if err := yaml.Unmarshal(kickstartListingsYAML, &sets); err != nil {
		t.Fatalf("decode the kickstart listing sets: %v", err)
	}
	w := newKickstartWorld(t, kickstartCase{
		Name:  "scan-first-on-subscribe",
		World: kickstartSpec{Listings: "two-projects", Gate: true},
	}, sets)
	blocker := &blockingSnapshotSource{
		inner:   w.server.kickstart,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	w.server.hub.kickstartMu.Lock()
	w.server.hub.kickstart = blocker
	w.server.hub.kickstartMu.Unlock()

	opened, err := w.server.kickstart.open(t.Context(), onboarding.ScopeFull)
	if err != nil {
		t.Fatalf("open kickstart session: %v", err)
	}
	w.vars["full"] = opened.ID
	w.run(1, kickstartStep{WS: &kickstartWSStep{Client: "tab", Subscribe: true}})
	testwait.Receive(t, blocker.entered, "kickstart snapshot entered")

	// With tab subscribed and its snapshot held, release the scan so scan
	// progress broadcasts arrive on tab before the session snapshot.
	w.gate <- struct{}{}
	w.await(2, kickstartEventSpec{
		Kind:    "session",
		Session: "{full}",
	})
	tab := w.clients["tab"]
	testwait.Until(t, "tab receives pre-snapshot scan event", func() bool {
		return len(tab.events) > 0
	})
	close(blocker.release)

	w.wsRead(3, kickstartWSRead{
		Client: "tab",
		Skip:   []kickstartEventSpec{{Kind: "scan", Session: "{full}"}},
		Events: []kickstartEventSpec{{Kind: "session", Session: "{full}"}},
	})
}

// startNow dates a recording writeClaudeSession wrote to this moment. The time of the
// file stays two hours back, so the session does not count as active.
func startNow(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.ReplaceAll(body, []byte("2026-01-01T00:00:0"), []byte(time.Now().UTC().Format("2006-01-02T15:04:05.000000")))
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
}
