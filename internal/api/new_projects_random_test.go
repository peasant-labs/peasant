package api

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	// kind is what a person would call a normal new project, and seen is set when it
	// was on a saved list or judged by an import.
	kind string
	seen bool
	// names are the folders the list showed it in, and recorded is set once an import
	// read its repository in one of them. What was never recorded is known by its names.
	names    map[string]bool
	recorded bool
	// main is the folder of a repository that was only seen in a removed worktree.
	main string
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
	// file is the configuration file, and cfg what a running server holds of it.
	file string
	cfg  *config.Config
	log  []string
	// date is when the next commit is made, or empty for now.
	date string
	// counts are the normal new projects by what the first import did with them.
	counts *newProjectCounts
	// rootOf is the folder of a session's project, or of the copy it worked in.
	rootOf map[ingest.SessionID]string
	// named counts the names given so far.
	named int
}

// newProjectCounts says how often a normal new project came in by itself.
type newProjectCounts struct {
	mu      sync.Mutex
	in, all map[string]int
	// limit holds the left-out projects that came in because only other names of them
	// were known.
	limit map[string]bool
}

func (n *newProjectCounts) add(kind string, in bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.all[kind]++
	if in {
		n.in[kind]++
	}
}

// TestWhatWasLeftOutStaysOutWhateverHappensToItsFolder creates, leaves out, moves,
// clones, deletes and restores projects at random, and imports after every step. No
// session of a list that was not chosen may come in, and none of a project that was
// left out. The seeds are fixed, so a failure repeats.
func TestWhatWasLeftOutStaysOutWhateverHappensToItsFolder(t *testing.T) {
	t.Parallel()
	counts := &newProjectCounts{in: map[string]int{}, all: map[string]int{}, limit: map[string]bool{}}
	t.Cleanup(func() {
		t.Logf("came in by themselves: %v of %v; left out, never recorded, and back under another name: %d", counts.in, counts.all, len(counts.limit))
		for _, kind := range []string{hostedNew, hostedOld, withoutRemote, outsideGit} {
			if 2*counts.in[kind] <= counts.all[kind] {
				t.Errorf("%d of %d normal new projects came in: %s", counts.in[kind], counts.all[kind], kind)
			}
		}
	})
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
				file: filepath.Join(root, "config.yaml"), counts: counts, rootOf: map[ingest.SessionID]string{},
			}
			c.create()
			c.create()
			for range 2 + c.random.IntN(2) {
				c.longGone()
			}
			c.seenInWorktree()
			c.save()
			for range 25 {
				c.step()
				if c.random.IntN(3) > 0 {
					c.importAll()
				}
			}
			c.importAll()
		})
	}
}

// The kinds of a normal new project.
const (
	hostedNew     = "a repository with a remote and a new history"
	hostedOld     = "a clone of an existing repository"
	withoutRemote = "a repository without a remote"
	outsideGit    = "a folder outside git"
)

func (c *restlessComputer) step() {
	moves := []func(){c.create, c.create, c.create, c.save, c.work, c.move, c.addWorktree, c.dropWorktree, c.clone, c.copy, c.changeRemote, c.putAway, c.putBack}
	moves[c.random.IntN(len(moves))]()
}

func (c *restlessComputer) note(format string, args ...any) {
	c.log = append(c.log, fmt.Sprintf(format, args...))
}

func (c *restlessComputer) git(dir string, args ...string) {
	c.t.Helper()
	run := exec.Command("git", append([]string{"-c", "user.email=a@example.test", "-c", "user.name=a", "-c", "commit.gpgsign=false"}, args...)...)
	run.Dir = dir
	if c.date != "" {
		run.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+c.date)
	}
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
	p := &restlessProject{name: c.newName(), kind: outsideGit}
	folder := filepath.Join(c.root, p.name)
	c.must(os.MkdirAll(folder, 0o700))
	if kind := c.random.IntN(7); kind < 6 {
		p.git, p.kind = true, []string{hostedNew, hostedOld, withoutRemote}[kind%3]
		if c.date = ""; p.kind == hostedOld {
			c.date = "2020-01-01T00:00:00Z"
		}
		c.git(folder, "init", "-q", "-b", "main")
		c.git(folder, "commit", "-q", "--allow-empty", "-m", p.name)
		if p.kind != withoutRemote {
			p.remote = "https://example.test/acme/" + p.name + ".git"
			c.git(folder, "remote", "add", "origin", p.remote)
		}
	}
	p.folders = []string{folder}
	c.projects = append(c.projects, p)
	c.note("create %s, %s", p.name, p.kind)
	c.record(p, folder)
}

// newName is a folder name nothing else has, also without a number at its end.
func (c *restlessComputer) newName() string {
	c.named++
	return "site" + string(rune('a'+c.named/26)) + string(rune('a'+c.named%26)) + "x"
}

// another is a place for a project that is moved or copied: in another folder under
// its own name, with what a second copy gets at its end, or under a new name.
func (c *restlessComputer) another(name string) string {
	above := filepath.Join(c.root, c.newName())
	c.must(os.MkdirAll(above, 0o700))
	names := []string{name, strings.ToUpper(name), name + " copy", name + "-2", c.newName(), c.newName()}
	return filepath.Join(above, names[c.random.IntN(len(names))])
}

// longGone is a project whose folder was deleted before the first save.
func (c *restlessComputer) longGone() {
	p := &restlessProject{name: c.newName(), seen: true, git: c.random.IntN(2) == 0}
	folder := filepath.Join(c.root, p.name)
	c.must(os.MkdirAll(folder, 0o700))
	if p.git {
		c.git(folder, "init", "-q", "-b", "main")
		c.git(folder, "commit", "-q", "--allow-empty", "-m", p.name)
	}
	p.folders = []string{folder}
	c.projects = append(c.projects, p)
	c.note("long gone %s git=%v", p.name, p.git)
	c.record(p, folder)
	p.away = filepath.Join(c.root, "deleted", p.name)
	c.must(os.MkdirAll(filepath.Dir(p.away), 0o700))
	c.must(os.Rename(folder, p.away))
}

// commonFolders are names many projects have a folder of. Outside Git, where a session
// says no more than its folder, two projects can share one.
var commonFolders = []string{"src", "docs", "web", "tools", "data"}

// seenInWorktree is a repository that is there, and whose only session worked in a
// worktree that was removed before the first save: beside it, in it, or in a folder for
// worktrees, which stays.
func (c *restlessComputer) seenInWorktree() {
	p := &restlessProject{name: c.newName(), seen: true, git: true}
	p.main = filepath.Join(c.root, p.name)
	p.folders = []string{p.main}
	c.must(os.MkdirAll(p.main, 0o700))
	c.git(p.main, "init", "-q", "-b", "main")
	c.git(p.main, "commit", "-q", "--allow-empty", "-m", p.name)
	trees := []string{
		p.main + "-fix", p.main + "-worktrees/fix", p.main + ".worktrees/fix",
		filepath.Join(c.root, "worktrees", p.name, "fix"), filepath.Join(c.root, ".worktrees", p.name+"-fix"),
		filepath.Join(p.main, "trees", "fix"), filepath.Join(p.main, ".claude", "worktrees", "fix"),
	}
	tree := trees[c.random.IntN(len(trees))]
	c.git(p.main, "worktree", "add", "-q", "--detach", tree)
	c.projects = append(c.projects, p)
	c.note("%s, seen only in a worktree that is removed", p.name)
	c.record(p, tree)
	c.git(p.main, "worktree", "remove", "--force", tree)
	c.must(os.MkdirAll(filepath.Dir(tree), 0o700))
}

// record adds a session that works in the folder, or in one below it.
func (c *restlessComputer) record(p *restlessProject, folder string) {
	root := filepath.Base(folder)
	if c.random.IntN(3) == 0 {
		folder = filepath.Join(folder, commonFolders[c.random.IntN(len(commonFolders))])
		c.must(os.MkdirAll(folder, 0o700))
	}
	id := ingest.SessionID(fmt.Sprintf("%08d-0000-4000-8000-000000000000", len(c.sessions)))
	branch := ""
	if p.git {
		branch = "main"
	}
	c.sessions = append(c.sessions, ingest.DiscoveredSession{
		SessionID: id, Harness: ingest.HarnessClaudeCode, CWD: folder, Branch: branch,
		CreatedAt: time.Now(), ProjectName: p.name, SourcePath: ingest.ResolvedPath(filepath.Join(c.root, "recordings", id.String()+".jsonl")),
	})
	c.of[id], c.rootOf[id] = p, root
	c.note("  session %s in %s", id[:8], strings.TrimPrefix(folder, c.root))
}

func (c *restlessComputer) work() {
	if p := c.pick(here); p != nil {
		c.record(p, p.folders[c.random.IntN(len(p.folders))])
	}
}

func (c *restlessComputer) move() {
	if p := c.pick(here); p != nil {
		to := c.another(p.name)
		c.must(os.Rename(p.folders[0], to))
		p.folders[0] = to
		c.note("move %s to %s", p.name, strings.TrimPrefix(to, c.root))
		c.record(p, to)
	}
}

// copy copies the whole folder, as a file manager does.
func (c *restlessComputer) copy() {
	if p := c.pick(here); p != nil {
		to := c.another(p.name)
		c.must(os.CopyFS(to, os.DirFS(p.folders[0])))
		c.note("copy %s to %s", p.name, strings.TrimPrefix(to, c.root))
		c.record(p, to)
	}
}

func (c *restlessComputer) addWorktree() {
	if p := c.pick(hereGit); p != nil {
		name := c.newName()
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

// clone makes another clone. Its remote is the folder it was cloned from, none, another
// one, or the remote of the project, spelled in some way.
func (c *restlessComputer) clone() {
	p := c.pick(hereGit)
	if p == nil {
		return
	}
	folder := c.another(p.name)
	c.git(c.root, "clone", "-q", p.folders[0], folder)
	// The last one is the same project, renamed on its site, or a fork of it.
	remotes := []string{p.folders[0], "", "https://example.test/acme/" + c.newName() + ".git"}
	if p.remote != "" {
		name := strings.TrimSuffix(filepath.Base(p.remote), ".git")
		remotes = append(remotes, p.remote, "git@work:acme/"+name+".git", "ssh://git@Example.test/Acme/"+strings.ToUpper(name))
	}
	remote := remotes[c.random.IntN(len(remotes))]
	if remote == "" {
		c.git(folder, "remote", "remove", "origin")
	} else {
		c.git(folder, "remote", "set-url", "origin", remote)
	}
	c.note("clone %s as %s with remote %q", p.name, strings.TrimPrefix(folder, c.root), strings.TrimPrefix(remote, c.root))
	c.record(p, folder)
}

// changeRemote renames the project on the site it is hosted on.
func (c *restlessComputer) changeRemote() {
	if p := c.pick(func(p *restlessProject) bool { return hereGit(p) && p.remote != "" }); p != nil {
		p.remote = fmt.Sprintf("https://example.test/acme/%s-renamed%d.git", p.name, len(c.log))
		c.git(p.folders[0], "remote", "set-url", "origin", p.remote)
		c.note("remote of %s is %s", p.name, p.remote)
	}
}

func (c *restlessComputer) putAway() {
	if p := c.pick(func(p *restlessProject) bool { return here(p) && len(p.folders) == 1 }); p != nil {
		p.away = filepath.Join(c.root, "away", fmt.Sprint(len(c.log)))
		c.must(os.MkdirAll(filepath.Dir(p.away), 0o700))
		c.must(os.Rename(p.folders[0], p.away))
		c.note("put %s away", p.name)
	}
}

func (c *restlessComputer) putBack() {
	if p := c.pick(func(p *restlessProject) bool { return p.away != "" }); p != nil {
		if c.random.IntN(2) == 0 {
			p.folders[0] = c.another(p.name)
		}
		c.must(os.Rename(p.away, p.folders[0]))
		p.away = ""
		c.note("put %s back as %s", p.name, strings.TrimPrefix(p.folders[0], c.root))
		c.record(p, p.folders[0])
	}
}

// save opens the list, leaves a random part of it out, and saves it with the box
// ticked.
func (c *restlessComputer) save() {
	ctx, git := c.t.Context(), &ingest.ExecGitResolver{}
	// The list is opened on the file, with what the imports recorded in it.
	_, _, saved, err := config.ReadDocumentFile(ctx, c.file)
	c.must(err)
	c.cfg = saved
	listings := make([]onboarding.SessionListing, len(c.sessions))
	for index, s := range c.sessions {
		listings[index] = onboarding.SessionListing{
			Harness: s.Harness.String(), SessionID: s.SessionID.String(), ProjectName: s.ProjectName, WorkingDir: s.CWD,
			GitRemote: ingest.SessionRemoteFor(ctx, git, s, ingest.KnownSession{}, false),
			Branch:    ingest.SessionBranchFor(ctx, git, s, ingest.KnownSession{}, false), Source: discovery.ListingSource(s), Started: s.CreatedAt,
		}
	}
	paths := ingest.NewPhysicalPathResolver()
	forest := discovery.BuildForest(discovery.PrepareSessionListingsWith(ctx, listings, paths, git), nil, nil)
	restored, err := onboarding.RestoreSaved(forest, c.cfg.Selection, c.cfg.Selection, onboarding.NewProjects(ctx, forest, c.cfg, git), nil, paths)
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
		p.seen = true
		c.list(p)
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
	c.must(config.SaveAtomic(c.file, c.cfg))
	// Git counts in seconds. What is committed next is newer than this save.
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	c.note("save %d of %d", len(ids), len(c.sessions))
}

// list notes the folders a saved list showed the project in.
func (c *restlessComputer) list(p *restlessProject) {
	if p.names == nil {
		p.names = map[string]bool{}
	}
	for _, session := range c.sessions {
		if c.of[session.SessionID] == p {
			p.names[withoutCopy(filepath.Base(session.CWD))] = true
		}
	}
}

func withoutCopy(name string) string {
	return strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(name), " copy"), "-2")
}

// noteRecorded notes the projects an import has read while they were in a folder the
// list showed them in.
func (c *restlessComputer) noteRecorded(known *config.KnownProjects) {
	for _, session := range c.sessions {
		p := c.of[session.SessionID]
		if p.names == nil || p.recorded {
			continue
		}
		p.recorded = slices.ContainsFunc(known.Projects, func(entry config.KnownProject) bool {
			return len(entry.FirstCommits) > 0 && (slices.Contains(entry.ClonePaths, session.CWD) || slices.Contains(entry.ClonePaths, p.main))
		})
	}
}

// onlyOtherNamesAreKnown is the limit the documentation names: nothing of the left-out
// project was ever recorded but the names of its folders, and this one has another.
func (c *restlessComputer) onlyOtherNamesAreKnown(id ingest.SessionID) bool {
	p := c.of[id]
	return !c.leftOut[id] && !p.recorded && !p.names[withoutCopy(c.rootOf[id])]
}

func (c *restlessComputer) importAll() {
	c.t.Helper()
	git := &ingest.ExecGitResolver{}
	refreshed, err := onboarding.RefreshKnownProjects(c.t.Context(), c.cfg, c.file, git, true)
	c.must(err)
	filter, _ := selectionfilter.New(refreshed, git, ingest.NewPhysicalPathResolver())
	c.must(filter.Prepare(c.t.Context(), c.sessions))
	c.note("import")
	c.noteRecorded(refreshed.Selection.KnownProjects)
	in := map[*restlessProject]bool{}
	for _, session := range c.sessions {
		if !filter.Match(session) {
			continue
		}
		p := c.of[session.SessionID]
		in[p] = true
		if p.leftOut && c.onlyOtherNamesAreKnown(session.SessionID) {
			c.counts.mu.Lock()
			c.counts.limit[c.root+p.name] = true
			c.counts.mu.Unlock()
			continue
		}
		if c.leftOut[session.SessionID] || p.leftOut {
			c.t.Fatalf("session %s of %s was imported (on the list without a tick: %v, its project left out: %v)\n%s",
				session.SessionID[:8], p.name, c.leftOut[session.SessionID], p.leftOut, strings.Join(c.log, "\n"))
		}
	}
	for _, p := range c.projects {
		if !p.seen && p.away == "" {
			p.seen = true
			c.counts.add(p.kind, in[p])
		}
	}
}
