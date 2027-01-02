package api

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/selectionfilter"
)

// restlessProject is a project that changes its place, its remote and its folders
// while sessions work in it. It is the same project all the time.
type restlessProject struct {
	name    string
	git     bool
	remote  string
	folders []string
	away    string
	// leftOut is set when the project was on a saved list with nothing chosen.
	leftOut bool
	// chosen is set when a saved list had something of it chosen. A choice stays while
	// the folder is away, so a save then leaves nothing of the project out.
	chosen bool
	// moved and renamed say what changed since the last save. A project with a remote
	// that was renamed on its site is known by its folder until the next save, and one
	// that was moved by its remote, so only one of them happens between two saves.
	moved, renamed bool
}

// restlessComputer does what people do to their project folders, and keeps count of
// what a saved list promised.
type restlessComputer struct {
	t        *testing.T
	random   *rand.Rand
	root     string
	projects []*restlessProject
	sessions []ingest.DiscoveredSession
	of       map[ingest.SessionID]*restlessProject
	// leftOut are the sessions that were on the last saved list and not chosen.
	leftOut map[ingest.SessionID]bool
	cfg     *config.Config
	log     []string
	// imported counts the sessions that came in for being in a new project.
	imported int
}

// TestWhatWasLeftOutStaysOutWhateverHappensToItsFolder creates, leaves out, moves,
// clones, deletes and restores projects at random, and imports after every step. No
// session of a list that was not chosen may come in, and none of a project that was
// left out. The seeds are fixed, so a failure repeats.
func TestWhatWasLeftOutStaysOutWhateverHappensToItsFolder(t *testing.T) {
	t.Parallel()
	for seed := range uint64(8) {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			c := &restlessComputer{
				t: t, random: rand.New(rand.NewPCG(seed, 7)), root: root,
				of: map[ingest.SessionID]*restlessProject{}, leftOut: map[ingest.SessionID]bool{}, cfg: config.BaseConfig(),
			}
			c.create()
			c.create()
			c.save()
			for range 20 {
				c.step()
				c.importAll()
			}
			if c.imported == 0 {
				t.Errorf("no new project came in, so nothing was tested\n%s", strings.Join(c.log, "\n"))
			}
		})
	}
}

func (c *restlessComputer) step() {
	moves := []func(){c.create, c.create, c.save, c.work, c.move, c.addWorktree, c.dropWorktree, c.clone, c.changeRemote, c.putAway, c.putBack, c.putBack}
	moves[c.random.IntN(len(moves))]()
}

func (c *restlessComputer) note(format string, args ...any) {
	c.log = append(c.log, fmt.Sprintf(format, args...))
}

func (c *restlessComputer) git(dir string, args ...string) {
	c.t.Helper()
	run := exec.Command("git", append([]string{"-c", "user.email=a@example.test", "-c", "user.name=a", "-c", "commit.gpgsign=false"}, args...)...)
	run.Dir = dir
	if out, err := run.CombinedOutput(); err != nil {
		c.t.Fatalf("git %v: %v\n%s\n%s", args, err, out, strings.Join(c.log, "\n"))
	}
}

func (c *restlessComputer) must(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatalf("%v\n%s", err, strings.Join(c.log, "\n"))
	}
}

// pick returns a random project that fits, or nil.
func (c *restlessComputer) pick(fits func(*restlessProject) bool) *restlessProject {
	var some []*restlessProject
	for _, project := range c.projects {
		if fits(project) {
			some = append(some, project)
		}
	}
	if len(some) == 0 {
		return nil
	}
	return some[c.random.IntN(len(some))]
}

func here(p *restlessProject) bool    { return p.away == "" }
func hereGit(p *restlessProject) bool { return p.away == "" && p.git }

func (c *restlessComputer) create() {
	// No name is the start of another: the name of a folder that is gone counts.
	p := &restlessProject{name: fmt.Sprintf("p%02dx", len(c.projects)), git: c.random.IntN(4) > 0}
	folder := filepath.Join(c.root, p.name)
	c.must(os.MkdirAll(folder, 0o700))
	if p.git {
		c.git(folder, "init", "-q", "-b", "main")
		c.git(folder, "commit", "-q", "--allow-empty", "-m", p.name)
		if c.random.IntN(2) == 0 {
			p.remote = "https://example.test/acme/" + p.name + ".git"
			c.git(folder, "remote", "add", "origin", p.remote)
		}
	}
	p.folders = []string{folder}
	c.projects = append(c.projects, p)
	c.note("create %s git=%v remote=%q", p.name, p.git, p.remote)
	c.record(p, folder)
}

// record adds a session that works in the folder, or in one below it.
func (c *restlessComputer) record(p *restlessProject, folder string) {
	if c.random.IntN(3) == 0 {
		folder = filepath.Join(folder, "part")
		c.must(os.MkdirAll(folder, 0o700))
	}
	id := ingest.SessionID(fmt.Sprintf("%08d-0000-4000-8000-000000000000", len(c.sessions)))
	branch := ""
	if p.git {
		branch = "main"
	}
	c.sessions = append(c.sessions, ingest.DiscoveredSession{
		SessionID: id, Harness: ingest.HarnessClaudeCode, CWD: folder, Branch: branch,
		ProjectName: p.name, SourcePath: ingest.ResolvedPath(filepath.Join(c.root, "recordings", id.String()+".jsonl")),
	})
	c.of[id] = p
	c.note("  session %s in %s", id[:8], strings.TrimPrefix(folder, c.root))
}

func (c *restlessComputer) work() {
	if p := c.pick(here); p != nil {
		c.record(p, p.folders[c.random.IntN(len(p.folders))])
	}
}

func (c *restlessComputer) move() {
	// A folder outside Git is known by its path alone, and so is a repository whose
	// worktrees would be left behind.
	if p := c.pick(func(p *restlessProject) bool { return hereGit(p) && len(p.folders) == 1 && !p.renamed }); p != nil {
		to := filepath.Join(c.root, fmt.Sprintf("moved%d-%s", len(c.log), p.name))
		c.must(os.Rename(p.folders[0], to))
		p.folders[0], p.moved = to, true
		c.note("move %s to %s", p.name, filepath.Base(to))
		c.record(p, to)
	}
}

func (c *restlessComputer) addWorktree() {
	if p := c.pick(hereGit); p != nil {
		name := fmt.Sprintf("%s-fix%d", filepath.Base(p.folders[0]), len(c.log))
		folder := filepath.Join(c.root, name)
		c.git(p.folders[0], "worktree", "add", "-q", "--detach", folder)
		p.folders = append(p.folders, folder)
		c.note("worktree %s", name)
		c.record(p, folder)
	}
}

func (c *restlessComputer) dropWorktree() {
	if p := c.pick(func(p *restlessProject) bool { return hereGit(p) && len(p.folders) > 1 }); p != nil {
		last := p.folders[len(p.folders)-1]
		c.must(os.RemoveAll(last))
		p.folders = p.folders[:len(p.folders)-1]
		c.note("delete %s", filepath.Base(last))
	}
}

// clone makes another clone whose remote is spelled in another way.
func (c *restlessComputer) clone() {
	p := c.pick(func(p *restlessProject) bool { return hereGit(p) })
	if p == nil {
		return
	}
	folder := filepath.Join(c.root, fmt.Sprintf("clone%d", len(c.log)))
	c.git(c.root, "clone", "-q", p.folders[0], folder)
	c.git(folder, "remote", "remove", "origin")
	if p.remote != "" {
		name := strings.TrimSuffix(filepath.Base(p.remote), ".git")
		spellings := []string{p.remote, "git@work:acme/" + name + ".git", "ssh://git@Example.test/Acme/" + strings.ToUpper(name)}
		c.git(folder, "remote", "add", "origin", spellings[c.random.IntN(len(spellings))])
	}
	c.note("clone %s as %s", p.name, filepath.Base(folder))
	c.record(p, folder)
}

// changeRemote renames the project on the site it is hosted on.
func (c *restlessComputer) changeRemote() {
	if p := c.pick(func(p *restlessProject) bool { return hereGit(p) && p.remote != "" && !p.moved }); p != nil {
		p.renamed = true
		p.remote = fmt.Sprintf("https://example.test/acme/%s-renamed%d.git", p.name, len(c.log))
		c.git(p.folders[0], "remote", "set-url", "origin", p.remote)
		c.note("remote of %s is %s", p.name, p.remote)
	}
}

func (c *restlessComputer) putAway() {
	if p := c.pick(func(p *restlessProject) bool { return here(p) && len(p.folders) == 1 && !p.renamed }); p != nil {
		p.away = filepath.Join(c.root, "away", fmt.Sprint(len(c.log)))
		c.must(os.MkdirAll(filepath.Dir(p.away), 0o700))
		c.must(os.Rename(p.folders[0], p.away))
		c.note("put %s away", p.name)
	}
}

func (c *restlessComputer) putBack() {
	if p := c.pick(func(p *restlessProject) bool { return p.away != "" }); p != nil {
		c.must(os.Rename(p.away, p.folders[0]))
		p.away = ""
		c.note("put %s back", p.name)
		c.record(p, p.folders[0])
	}
}

// save opens the list, leaves a random part of it out, and saves it with the box
// ticked.
func (c *restlessComputer) save() {
	ctx, git := c.t.Context(), &ingest.ExecGitResolver{}
	listings := make([]onboarding.SessionListing, len(c.sessions))
	for index, s := range c.sessions {
		listings[index] = onboarding.SessionListing{
			Harness: s.Harness.String(), SessionID: s.SessionID.String(), ProjectName: s.ProjectName, WorkingDir: s.CWD,
			GitRemote: ingest.SessionRemoteFor(ctx, git, s, ingest.KnownSession{}, false),
			Branch:    ingest.SessionBranchFor(ctx, git, s, ingest.KnownSession{}, false), Source: discovery.ListingSource(s),
		}
	}
	paths := ingest.NewPhysicalPathResolver()
	forest := discovery.BuildForest(discovery.PrepareSessionListingsWith(ctx, listings, paths, git), nil, nil)
	restored, err := onboarding.RestoreSaved(forest, c.cfg.Selection, c.cfg.Selection, c.cfg.Daemon.ImportsNewProjects(), nil, paths)
	c.must(err)

	chosen := map[*restlessProject]bool{}
	for _, p := range c.projects {
		chosen[p] = !p.leftOut && c.random.IntN(2) == 0
		p.leftOut = !chosen[p]
	}
	var ids []string
	c.leftOut = map[ingest.SessionID]bool{}
	for _, node := range restored.Forest.Nodes {
		if node.Kind != onboarding.NodeKindSession {
			continue
		}
		id := ingest.SessionID(node.SessionID)
		if chosen[c.of[id]] && node.Candidate.ClonePath != "" && c.random.IntN(5) > 0 {
			ids = append(ids, node.ID)
		} else if p := c.of[id]; !p.chosen || p.away == "" {
			c.leftOut[id] = true
		}
	}
	// A project that only has sessions without a tick was left out as well.
	for _, p := range c.projects {
		p.moved, p.renamed = false, false
		if p.chosen && p.away != "" {
			p.leftOut = false
			continue
		}
		p.chosen = slices.ContainsFunc(ids, func(id string) bool { return c.of[ingest.SessionID(id)] == p })
		p.leftOut = !p.chosen
	}
	value, err := onboarding.SelectionIDsValue(ids)
	c.must(err)
	answers := onboarding.Answers{onboarding.FieldSelection: value, onboarding.FieldNewProjects: onboarding.BoolValue(true)}
	working := *c.cfg
	working.Selection = restored.Selection
	model := onboarding.BuildModel(onboarding.Options{Scope: onboarding.ScopeSelection})
	c.must(model.ApplyAnswers(&working, answers, onboarding.WriteContext{Answers: answers, Forest: restored.Forest, Residual: restored.Residual, ListsProjects: true, ScanState: onboarding.ScanDone}))
	c.must(config.ValidateSelection(working.Selection))
	c.cfg = &working
	c.note("save %d of %d", len(ids), len(c.sessions))
}

func (c *restlessComputer) importAll() {
	c.t.Helper()
	filter, _ := selectionfilter.New(c.cfg, &ingest.ExecGitResolver{}, ingest.NewPhysicalPathResolver())
	c.must(filter.Prepare(c.t.Context(), c.sessions))
	listed := map[ingest.SessionID]bool{}
	for id := range c.leftOut {
		listed[id] = true
	}
	for _, session := range c.sessions {
		if !filter.Match(session) {
			continue
		}
		p := c.of[session.SessionID]
		if c.leftOut[session.SessionID] || p.leftOut {
			c.t.Fatalf("session %s of %s was imported (on the list without a tick: %v, its project left out: %v)\n%s",
				session.SessionID[:8], p.name, c.leftOut[session.SessionID], p.leftOut, strings.Join(c.log, "\n"))
		}
		if !listed[session.SessionID] {
			c.imported++
		}
	}
}
