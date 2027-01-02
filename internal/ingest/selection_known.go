package ingest

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// KnownProjects is what a saved list of sessions leaves behind: when the list was
// made, and every project that was on it, chosen or left out.
type KnownProjects struct {
	At       time.Time      `yaml:"at"`
	Projects []KnownProject `yaml:"projects,omitempty"`
}

// KnownProject is one project that was on the list.
type KnownProject struct {
	// Repository is the key all worktrees of the project share. It is left out for a
	// folder outside Git, and for one that was gone.
	Repository RepositoryCohortKey `yaml:"repository,omitempty"`
	// GitRemotes lists every remote it was seen with. One that is a path names a
	// folder on this computer.
	GitRemotes []string `yaml:"gitRemotes,omitempty"`
	// FirstCommits names the commits its history starts from, which stay the same
	// when it is moved or cloned.
	FirstCommits []string `yaml:"firstCommits,omitempty"`
	// ClonePaths lists the folders its sessions worked in.
	ClonePaths []string `yaml:"clonePaths,omitempty"`
	// found is set when the last Refresh found it in one of its places.
	found bool
}

// Clone returns a copy that shares nothing. The copy of nil is nil.
func (k *KnownProjects) Clone() *KnownProjects {
	if k == nil {
		return nil
	}
	clone := &KnownProjects{At: k.At, Projects: slices.Clone(k.Projects)}
	for index := range clone.Projects {
		project := &clone.Projects[index]
		project.GitRemotes, project.FirstCommits = slices.Clone(project.GitRemotes), slices.Clone(project.FirstCommits)
		project.ClonePaths = slices.Clone(project.ClonePaths)
	}
	return clone
}

// Find returns the entry of a project: by its repository, else by a folder that no
// other repository has, or by a remote when it names no folder. It is nil when there
// is none.
func (k *KnownProjects) Find(project KnownProject) *KnownProject {
	at := -1
	if project.Repository != "" {
		at = slices.IndexFunc(k.Projects, func(entry KnownProject) bool { return entry.Repository == project.Repository })
	}
	if at < 0 {
		at = slices.IndexFunc(k.Projects, func(entry KnownProject) bool {
			if len(project.ClonePaths) == 0 {
				return slices.ContainsFunc(project.GitRemotes, entry.hasRemote)
			}
			another := project.Repository != "" && entry.Repository != ""
			return !another && slices.ContainsFunc(project.ClonePaths, func(folder string) bool { return slices.Contains(entry.ClonePaths, folder) })
		})
	}
	if at < 0 {
		return nil
	}
	return &k.Projects[at]
}

// Learn adds what is known of the same project from another look at it.
func (p *KnownProject) Learn(more KnownProject) {
	if p.Repository == "" {
		p.Repository = more.Repository
	}
	for _, remote := range more.GitRemotes {
		if SameRemote(remote) != "" && !p.hasRemote(remote) {
			p.GitRemotes = append(p.GitRemotes, remote)
		}
	}
	for _, commit := range more.FirstCommits {
		if !slices.Contains(p.FirstCommits, commit) {
			p.FirstCommits = append(p.FirstCommits, commit)
		}
	}
	for _, folder := range more.ClonePaths {
		if !slices.Contains(p.ClonePaths, folder) {
			p.ClonePaths = append(p.ClonePaths, folder)
		}
	}
	slices.Sort(p.ClonePaths)
}

func (p KnownProject) hasRemote(remote string) bool {
	same := SameRemote(remote)
	return slices.ContainsFunc(p.GitRemotes, func(listed string) bool { return SameRemote(listed) == same })
}

// places are the folders the project can be found in: where its sessions worked,
// and the main checkout of its repository.
func (p KnownProject) places() []string {
	if main := p.Repository.mainFolder(); main != "" {
		return append(slices.Clone(p.ClonePaths), main)
	}
	return p.ClonePaths
}

// complete reports whether the project will be recognized wherever it turns up.
// A folder outside Git never is: it has nothing but its place.
func (p KnownProject) complete() bool { return p.Repository != "" && len(p.FirstCommits) > 0 }

// RepositoryReader reads what identifies a repository besides its key.
type RepositoryReader interface {
	RepositoryIdentityResolver
	Remotes(ctx context.Context, dir ClonePath) ([]string, error)
	History(ctx context.Context, dir ClonePath) (RepositoryHistory, error)
	// HasCommit reports whether the repository at dir holds the commit.
	HasCommit(ctx context.Context, dir ClonePath, commit string) bool
}

// RepositoryHistory is how a repository's history starts. It has no first commit
// while nothing was committed. Shallow says that the commits it starts from here
// are not where it really starts.
type RepositoryHistory struct {
	FirstCommits []string
	Shallow      bool
}

// Refresh reads every known project that is in its place again, so that its
// identity is complete before its folder goes away. Every import and every list
// does it before it judges what is new: a project that was not found counts as gone.
func (k *KnownProjects) Refresh(ctx context.Context, git RepositoryReader) {
	for index := range k.Projects {
		k.Projects[index].refresh(ctx, git)
	}
}

func (p *KnownProject) refresh(ctx context.Context, git RepositoryReader) {
	p.found = false
	for _, place := range p.places() {
		folder := ClonePath(place)
		if info, err := os.Stat(place); err != nil || !info.IsDir() {
			continue
		}
		if p.complete() {
			// Another repository can be in its place now.
			if !git.HasCommit(ctx, folder, p.FirstCommits[0]) {
				continue
			}
		} else {
			identity, err := git.ResolveRepositoryIdentity(ctx, folder)
			key := RepositoryKey(folder, identity, err)
			if key == "" || p.Repository != "" && key != p.Repository {
				continue
			}
			if key.String() == place {
				p.found = true
				return
			}
			p.Learn(KnownProject{Repository: key})
			if history, err := git.History(ctx, folder); err == nil && !history.Shallow {
				p.Learn(KnownProject{FirstCommits: history.FirstCommits})
			}
		}
		if remotes, err := git.Remotes(ctx, folder); err == nil {
			p.Learn(KnownProject{GitRemotes: remotes})
		}
		p.found = true
		return
	}
}

// SameRemote is what two spellings of one remote share: the owner and the name,
// in lower case. The host is no part of it, because an SSH alias hides it. A
// remote that is a path is that folder.
func SameRemote(remote string) string {
	if path := localRemote(remote); path != "" {
		return path
	}
	normalized := strings.TrimSuffix(strings.ToLower(NormalizeRemoteForMatch(remote)), ".git")
	if _, path, hosted := strings.Cut(normalized, "/"); hosted {
		return path
	}
	return normalized
}

// localRemote is the folder a remote names, or "" when it is on another computer.
func localRemote(remote string) string {
	path := strings.TrimPrefix(remote, "file://")
	if !filepath.IsAbs(path) {
		return ""
	}
	return strings.TrimSuffix(PhysicalFolder(filepath.Clean(path)), string(filepath.Separator)+".git")
}

// WaitReason says why a project does not come in by itself. It is empty for one
// that is new.
type WaitReason string

const (
	waitNot         WaitReason = ""
	waitNamed       WaitReason = "a saved choice names it"
	waitListed      WaitReason = "it was on the list at the last save"
	waitUnreadable  WaitReason = "git cannot read its repository"
	waitNoStart     WaitReason = "nothing says when one of its sessions started"
	waitOlder       WaitReason = "one of its sessions is older than the last save of the list"
	waitSameHistory WaitReason = "it has the history of a project on the list"
	waitSameName    WaitReason = "a project that was left out has the same name, and nothing shows that this is another one"
)

func (r WaitReason) String() string { return string(r) }

// foundProject is a project as an import or a list finds it.
type foundProject struct {
	sessions   []DiscoveryCandidate
	repository RepositoryCohortKey
	remotes    []string
}

// NewProjects returns the projects among the sessions that are new, and
// logs why each of the others waits. The known projects have to be refreshed first.
func (m SelectionMatcher) NewProjects(ctx context.Context, git RepositoryReader, candidates []DiscoveryCandidate) map[RepositoryCohortKey]bool {
	if !m.importNewProjects || m.known == nil {
		return nil
	}
	projects := map[string]*foundProject{}
	for _, candidate := range candidates {
		if candidate.ClonePath == "" {
			continue
		}
		key := candidate.Repository.String()
		if key == "" {
			key = candidate.ClonePath.String()
		}
		project, seen := projects[key]
		if !seen {
			project = &foundProject{repository: candidate.Repository}
			projects[key] = project
		}
		project.sessions = append(project.sessions, candidate)
		if candidate.GitRemote != "" {
			project.remotes = append(project.remotes, candidate.GitRemote)
		}
	}
	fresh := map[RepositoryCohortKey]bool{}
	for _, project := range projects {
		switch reason := m.waits(ctx, git, project); reason {
		case waitNot:
			fresh[project.repository] = true
		case waitNamed, waitListed:
			// The person decided about it on the list.
		default:
			slog.Info("a project waits on the list without a tick", "folder", project.sessions[0].ClonePath, "why", reason)
		}
	}
	return fresh
}

// waits says why a project may be one that was on the list and not chosen. Those have
// to stay out, whatever became of their folder. One of which only the name is known
// holds back only what has that name: most computers have such projects, and holding
// back more would keep every new one out.
func (m SelectionMatcher) waits(ctx context.Context, git RepositoryReader, project *foundProject) WaitReason {
	listed := func() bool {
		return slices.ContainsFunc(m.known.Projects, func(known KnownProject) bool { return known.is(*project) })
	}
	folder := project.sessions[0].ClonePath
	switch {
	case project.repository == "":
		return waitUnreadable
	case slices.ContainsFunc(project.sessions, m.named):
		return waitNamed
	case listed():
		return waitListed
	}
	for _, session := range project.sessions {
		if session.Started.IsZero() {
			return waitNoStart
		}
		if session.Started.Before(m.known.At) {
			return waitOlder
		}
	}
	inGit := project.repository.String() != folder.String()
	var history RepositoryHistory
	if inGit {
		remotes, err := git.Remotes(ctx, folder)
		if err != nil {
			return waitUnreadable
		}
		if history, err = git.History(ctx, folder); err != nil {
			return waitUnreadable
		}
		if project.remotes = append(project.remotes, remotes...); listed() {
			return waitListed
		}
	}
	hosted := slices.ContainsFunc(project.remotes, func(remote string) bool { return localRemote(remote) == "" })
	names := project.names()
	for _, known := range m.known.Projects {
		shared := slices.ContainsFunc(history.FirstCommits, func(commit string) bool { return slices.Contains(known.FirstCommits, commit) })
		// With a remote of its own it is a fork at most, while the other one is there.
		if shared && !(hosted && known.found) {
			return waitSameHistory
		}
		// In Git, one that is there or was recorded is recognized by what it is.
		recognized := inGit && (known.found || known.complete() && !history.Shallow)
		if !recognized && m.leftOut(known) && slices.ContainsFunc(known.names(), func(name string) bool { return slices.Contains(names, name) }) {
			return waitSameName
		}
	}
	return waitNot
}

// is reports whether the project is the known one, by its repository, a remote or a
// folder. A folder below a known one belongs to it, up to the checkout: a
// repository inside another folder is a project of its own. Outside Git a folder
// above a known one belongs to it as well: the sessions seen so far were below.
func (p KnownProject) is(project foundProject) bool {
	if p.Repository != "" && p.Repository == project.repository {
		return true
	}
	places := p.places()
	for _, remote := range project.remotes {
		if p.hasRemote(remote) || slices.Contains(places, SameRemote(remote)) {
			return true
		}
	}
	for _, session := range project.sessions {
		outsideGit := p.Repository == "" && project.repository.String() == session.ClonePath.String()
		if outsideGit && slices.ContainsFunc(p.ClonePaths, func(place string) bool {
			return strings.HasPrefix(place, session.ClonePath.String()+string(filepath.Separator))
		}) {
			return true
		}
		for folder := session.ClonePath.String(); ; folder = filepath.Dir(folder) {
			if slices.Contains(places, folder) || slices.ContainsFunc(p.GitRemotes, func(listed string) bool { return localRemote(listed) == folder }) {
				return true
			}
			if hasGit(folder) || folder == filepath.Dir(folder) {
				break
			}
		}
	}
	return false
}

// names are the names the project can turn up under again: its folders, with the ones
// above that are gone as well, and its repository on the site it is hosted on.
func (p KnownProject) names() []string {
	var names []string
	for _, place := range p.places() {
		names = append(names, plainName(place))
		for above := NearestFolder(place); place != above && filepath.Dir(place) != above; {
			place = filepath.Dir(place)
			names = append(names, plainName(place))
		}
	}
	return append(names, remoteNames(p.GitRemotes)...)
}

// names are the names of the project's folder and of its remotes. Outside Git a
// session can have worked in a folder below it.
func (p foundProject) names() []string {
	names := remoteNames(p.remotes)
	if main := p.repository.mainFolder(); main != "" {
		names = append(names, plainName(main))
	}
	for _, session := range p.sessions {
		folder := session.ClonePath.String()
		if p.repository.String() == folder {
			names = append(names, plainName(folder), plainName(filepath.Dir(folder)))
			continue
		}
		for !hasGit(folder) && folder != filepath.Dir(folder) {
			folder = filepath.Dir(folder)
		}
		names = append(names, plainName(folder))
	}
	return names
}

func remoteNames(remotes []string) []string {
	var names []string
	for _, remote := range remotes {
		if same := SameRemote(remote); same != "" {
			names = append(names, plainName(same))
		}
	}
	return names
}

// plainName is the last part of a path in lower case, without what a second copy of a
// folder gets at its end: a number, "copy", or both.
func plainName(path string) string {
	name := strings.ToLower(filepath.Base(path))
	for {
		shorter := strings.TrimRight(name, " ._-()0123456789")
		if before, isCopy := strings.CutSuffix(shorter, "copy"); isCopy && strings.TrimRight(before, " ._-") != before {
			shorter = strings.TrimRight(before, " ._-")
		}
		if shorter == "" || shorter == name {
			return name
		}
		name = shorter
	}
}

// leftOut reports whether no saved rule names the known project.
func (m SelectionMatcher) leftOut(known KnownProject) bool {
	for _, harness := range m.harnesses {
		for _, rule := range harness.projects {
			if slices.ContainsFunc(known.ClonePaths, func(folder string) bool { return rule.matchesClonePath(ClonePath(folder)) }) ||
				slices.ContainsFunc(known.GitRemotes, func(remote string) bool { return rule.matchesRemote(NormalizeRemoteForMatch(remote)) }) {
				return false
			}
		}
	}
	return true
}

// named reports whether a saved rule of any harness names the session's project.
func (m SelectionMatcher) named(candidate DiscoveryCandidate) bool {
	remote := NormalizeRemoteForMatch(candidate.GitRemote)
	name := NormalizeProjectNameForMatch(candidate.ProjectName)
	for _, harness := range m.harnesses {
		if _, denied := harness.branchExclusions[candidate.ClonePath]; denied {
			return true
		}
		for _, project := range harness.projects {
			if project.matchesClonePath(candidate.ClonePath) || project.matchesRemote(remote) {
				return true
			}
			if !project.pathBound && project.matchesName(name) {
				return true
			}
		}
	}
	return false
}

// IsNewProject reports whether the candidate comes in because its project is new.
func (m SelectionMatcher) IsNewProject(candidate DiscoveryCandidate) bool {
	return candidate.Repository != "" && m.newProjects[candidate.Repository]
}

// SetKnownProjects records the last saved list. One without a project is an
// answer: nothing was found, so every project is new.
func (b *SelectionMatcherBuilder) SetKnownProjects(known *KnownProjects) *SelectionMatcherBuilder {
	b.known = known
	return b
}

func foldersOf(known *KnownProjects) map[ClonePath]RepositoryCohortKey {
	folders := map[ClonePath]RepositoryCohortKey{}
	if known != nil {
		for _, project := range known.Projects {
			for _, folder := range project.ClonePaths {
				folders[ClonePath(folder)] = project.Repository
			}
		}
	}
	return folders
}

// ImportingNewProjects returns the matcher that also takes in, at discovery, the
// sessions of a project that is new. It decides what is imported. Matching
// for a push, which reads the saved rules only, never takes them in.
func (m SelectionMatcher) ImportingNewProjects() SelectionMatcher {
	m.importNewProjects = true
	return m
}

// TakingIn returns the matcher that takes in the projects NewProjects found.
func (m SelectionMatcher) TakingIn(fresh map[RepositoryCohortKey]bool) SelectionMatcher {
	m.newProjects = fresh
	return m
}

// RepositoryKey is the key of the project a folder belongs to, from what Git
// answered for the folder. A folder outside Git is a project of its own, known by
// its path. It is "" when the folder is in a repository that Git could not read:
// then nobody can tell which project it is.
func RepositoryKey(folder ClonePath, identity RepositoryIdentity, err error) RepositoryCohortKey {
	switch {
	case err == nil && identity.CohortKey != "":
		return identity.CohortKey
	case folder == "" || identity.GitDirectory != "" || insideGitFolder(folder.String()):
		return ""
	}
	return RepositoryCohortKey(folder.String())
}

// insideGitFolder reports whether a folder, or one above it, has a .git. One that
// cannot be looked at counts as there.
func insideGitFolder(folder string) bool {
	for {
		if hasGit(folder) {
			return true
		}
		above := filepath.Dir(folder)
		if above == folder {
			return false
		}
		folder = above
	}
}

func hasGit(folder string) bool {
	_, err := os.Lstat(filepath.Join(folder, ".git"))
	return !errors.Is(err, fs.ErrNotExist)
}

// Repository is the key of the project a discovered session worked in, or "" when
// it cannot be told or cannot change a decision. A folder of a known project needs
// no Git.
func (m SelectionMatcher) Repository(ctx context.Context, git RepositoryIdentityResolver, folder ClonePath, autoNewBranches bool) RepositoryCohortKey {
	decides := m.importNewProjects || autoNewBranches
	if folder == "" || m.known == nil || !decides {
		return ""
	}
	if repository := m.knownFolders[folder]; repository != "" {
		return repository
	}
	if git == nil {
		return ""
	}
	identity, err := git.ResolveRepositoryIdentity(ctx, folder)
	return RepositoryKey(folder, identity, err)
}

// otherFolderOf lists the rules of the repository the candidate worked in, when
// none names its folder: a branch in another worktree of a chosen project is a
// branch of that project. A branch that was left out in any folder of the
// repository stays out in all the others.
func (m SelectionMatcher) otherFolderOf(harness harnessMatcher, candidate DiscoveryCandidate) []projectMatcher {
	branch := normalizeBranchForMatch(candidate.Branch)
	where := candidate.Repository
	if recorded := m.knownFolders[candidate.ClonePath]; recorded != "" {
		// Git can lose a worktree whose repository was moved.
		where = recorded
	}
	if where == "" || branch == "" {
		return nil
	}
	for folder, branches := range harness.branchExclusions {
		// A folder nobody knows any more can have been one of this repository.
		if repository, listed := m.knownFolders[folder]; branches[branch] && (!listed || repository == where) {
			return nil
		}
	}
	var rules []projectMatcher
	for _, project := range harness.projects {
		for folder := range project.clonePaths {
			if m.knownFolders[folder] == where {
				rules = append(rules, project)
				break
			}
		}
	}
	return rules
}

// RecordedFolder is the folder a session recorded, or "" when that is no exact
// absolute path.
func RecordedFolder(raw string) ClonePath {
	if !filepath.IsAbs(raw) {
		return ""
	}
	folder, _ := exactClonePath(filepath.Clean(raw))
	return folder
}
