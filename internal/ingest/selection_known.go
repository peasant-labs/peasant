package ingest

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// KnownProject is one project the person has seen on a list of sessions to
// import, whether they chose it or left it out.
type KnownProject struct {
	// Repository is the key all worktrees of the project share. It is empty for a
	// folder that is no Git repository, and for one that was gone.
	Repository RepositoryCohortKey
	// GitRemotes are all the remotes it was seen with.
	GitRemotes []string
	// FirstCommits identify a repository without a remote wherever it is moved.
	FirstCommits []string
	// ClonePaths are the folders its sessions worked in, as they were recorded and
	// as they resolved.
	ClonePaths []string
	// Sessions are the sessions that name no folder.
	Sessions []string
	// UnreadFolders held transcripts that could not be read, so their sessions were
	// not on the list. Nobody was asked about them.
	UnreadFolders []string
}

// knownProjects answers whether a session belongs to a project that was on the
// list, whatever that project's folder looks like now. When it cannot be told, the
// answer is yes: the session is then shown without a tick and not imported.
type knownProjects struct {
	// saved is false while no list was saved. Nothing is new until then, because
	// nobody can tell which projects were left out on purpose.
	saved        bool
	repositories map[RepositoryCohortKey]bool
	remotes      map[string]bool
	firstCommits map[string]bool
	sessions     map[SessionID]bool
	unread       []string
	folders      map[ClonePath]RepositoryCohortKey
	// placeless are the folders nobody knows a repository of, each with whether a
	// remote is known for it.
	placeless map[ClonePath]bool
}

// SameRemote is what two spellings of one remote share: the owner and the name,
// in lower case. The host is no part of it, because an SSH alias hides it. A
// project of the same owner and name on another host counts as the same one.
func SameRemote(remote string) string {
	normalized := strings.TrimSuffix(strings.ToLower(NormalizeRemoteForMatch(remote)), ".git")
	if _, path, hosted := strings.Cut(normalized, "/"); hosted {
		return path
	}
	return normalized
}

// SetKnownProjects records the projects of the last saved list. An empty list is
// an answer: nothing was found, so every project is new.
func (b *SelectionMatcherBuilder) SetKnownProjects(projects []KnownProject) *SelectionMatcherBuilder {
	known := knownProjects{
		saved:        true,
		repositories: map[RepositoryCohortKey]bool{},
		remotes:      map[string]bool{},
		firstCommits: map[string]bool{},
		sessions:     map[SessionID]bool{},
		folders:      map[ClonePath]RepositoryCohortKey{},
		placeless:    map[ClonePath]bool{},
	}
	for _, project := range projects {
		if project.Repository != "" {
			known.repositories[project.Repository] = true
		}
		for _, raw := range project.GitRemotes {
			if remote := SameRemote(raw); remote != "" {
				known.remotes[remote] = true
			}
		}
		for _, commit := range project.FirstCommits {
			known.firstCommits[commit] = true
		}
		for _, session := range project.Sessions {
			known.sessions[SessionID(session)] = true
		}
		known.unread = append(known.unread, project.UnreadFolders...)
		for _, raw := range project.ClonePaths {
			folder, exact := exactClonePath(raw)
			if !exact {
				continue
			}
			known.folders[folder] = project.Repository
			if project.Repository == "" {
				known.placeless[folder] = len(project.GitRemotes) > 0
			}
		}
	}
	b.known = known
	return b
}

// holds reports whether the session belongs to a project that was on the list.
func (k knownProjects) holds(candidate DiscoveryCandidate) bool {
	_, recorded := k.folders[candidate.RecordedDir]
	sameRepository := k.repositories[candidate.Repository] || k.remotes[SameRemote(candidate.GitRemote)]
	if recorded || sameRepository || k.sessions[candidate.SessionID] {
		return true
	}
	if slices.ContainsFunc(candidate.FirstCommits, func(commit string) bool { return k.firstCommits[commit] }) {
		return true
	}
	if slices.ContainsFunc(k.unread, func(folder string) bool { return within(candidate.Source, folder) }) {
		return true
	}
	// A folder below a known one belongs to it, up to the checkout the session
	// worked in: a repository inside another folder is a project of its own.
	checkout := ""
	for folder := candidate.ClonePath.String(); ; folder = filepath.Dir(folder) {
		if _, listed := k.folders[ClonePath(folder)]; listed {
			return true
		}
		if hasGit(folder) {
			checkout = folder
			break
		}
		if folder == filepath.Dir(folder) {
			break
		}
	}
	if checkout == "" {
		// Outside Git nothing says where a project begins, so the folder above a known
		// one may be the same project.
		checkout = candidate.ClonePath.String()
	}
	// A folder that was gone can have been part of this repository, or a worktree of
	// it in another place. Nothing tells but where it was and how it was called.
	repository := candidate.Repository.mainFolder()
	name := strings.ToLower(filepath.Base(repository))
	for folder, hasRemote := range k.placeless {
		if within(folder.String(), checkout) || within(folder.String(), repository) {
			return true
		}
		if repository != "" && !hasRemote && namedAfter(strings.ToLower(folder.String()), name) {
			return true
		}
	}
	return false
}

// within reports whether folder is root or lies below it.
func within(folder, root string) bool {
	return root != "" && (folder == root || strings.HasPrefix(folder, strings.TrimSuffix(root, "/")+"/"))
}

// namedAfter reports whether a folder's path names the repository, the way
// worktrees are called: ledger-fix, or ledger/fix.
func namedAfter(folder, repository string) bool {
	return strings.HasPrefix(filepath.Base(folder), repository) || slices.Contains(strings.Split(folder, "/"), repository)
}

// NeedsFirstCommits reports whether the start of a repository's history can decide
// that it is not new.
func (m SelectionMatcher) NeedsFirstCommits() bool {
	return m.importNewProjects && len(m.known.firstCommits) > 0
}

// Learning returns the matcher that also knows what the known projects among the
// sessions have become: the repository a folder is in now, a remote that was added
// or changed. Another worktree or clone of them is then known too.
func (m SelectionMatcher) Learning(candidates []DiscoveryCandidate) SelectionMatcher {
	if !m.importNewProjects || !m.known.saved {
		return m
	}
	known := m.known
	known.repositories, known.remotes, known.firstCommits = maps.Clone(known.repositories), maps.Clone(known.remotes), maps.Clone(known.firstCommits)
	type place struct {
		folder, recorded ClonePath
		repository       RepositoryCohortKey
		remote           string
	}
	waiting := map[place]DiscoveryCandidate{}
	for _, candidate := range candidates {
		if candidate.Repository == "" {
			continue
		}
		at := place{folder: candidate.ClonePath, recorded: candidate.RecordedDir, repository: candidate.Repository, remote: candidate.GitRemote}
		if _, seen := waiting[at]; !seen || known.holds(candidate) {
			waiting[at] = candidate
		}
	}
	for learned := true; learned; {
		learned = false
		for at, candidate := range waiting {
			if !known.holds(candidate) {
				continue
			}
			delete(waiting, at)
			learned = true
			known.repositories[candidate.Repository] = true
			if remote := SameRemote(candidate.GitRemote); remote != "" {
				known.remotes[remote] = true
			}
			for _, commit := range candidate.FirstCommits {
				known.firstCommits[commit] = true
			}
		}
	}
	m.known = known
	return m
}

// ImportingNewProjects returns the matcher that also takes in, at discovery, the
// sessions of a project that no saved rule names and that was not on the last
// saved list. It decides what is imported. Matching for a push, which reads the
// saved rules only, never takes them in.
func (m SelectionMatcher) ImportingNewProjects() SelectionMatcher {
	m.importNewProjects = true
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
	if folder == "" || !m.known.saved || !decides {
		return ""
	}
	if repository := m.known.folders[folder]; repository != "" {
		return repository
	}
	if git == nil {
		return ""
	}
	identity, err := git.ResolveRepositoryIdentity(ctx, folder)
	return RepositoryKey(folder, identity, err)
}

// IsNewProject reports whether the candidate's project comes in because it is
// new: no rule of any harness names it, and it was not on the last saved list.
func (m SelectionMatcher) IsNewProject(candidate DiscoveryCandidate) bool {
	if !m.importNewProjects || !m.known.saved {
		return false
	}
	if candidate.Repository == "" || candidate.ClonePath == "" {
		return false
	}
	if m.known.holds(candidate) {
		return false
	}
	remote := NormalizeRemoteForMatch(candidate.GitRemote)
	name := NormalizeProjectNameForMatch(candidate.ProjectName)
	for _, harness := range m.harnesses {
		if _, denied := harness.branchExclusions[candidate.ClonePath]; denied {
			return false
		}
		for _, project := range harness.projects {
			if project.matchesClonePath(candidate.ClonePath) || project.matchesRemote(remote) {
				return false
			}
			if !project.pathBound && project.matchesName(name) {
				return false
			}
		}
	}
	return true
}

// otherFolderOf lists the rules of the repository the candidate worked in, when
// none names its folder: a branch in another worktree of a chosen project is a
// branch of that project. A branch that was left out in any folder of the
// repository stays out in all the others.
func (m SelectionMatcher) otherFolderOf(harness harnessMatcher, candidate DiscoveryCandidate) []projectMatcher {
	branch := normalizeBranchForMatch(candidate.Branch)
	if candidate.Repository == "" || branch == "" {
		return nil
	}
	for folder, branches := range harness.branchExclusions {
		// A folder nobody knows any more can have been one of this repository.
		if repository, listed := m.known.folders[folder]; branches[branch] && (!listed || repository == candidate.Repository) {
			return nil
		}
	}
	var rules []projectMatcher
	for _, project := range harness.projects {
		for folder := range project.clonePaths {
			if m.known.folders[folder] == candidate.Repository {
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

// FirstCommitReader fills in the first commits of repositories without a remote,
// asking Git once for each.
type FirstCommitReader struct {
	git  FirstCommitResolver
	read map[RepositoryCohortKey]history
}

// history is what Git answered: unreadable is not the same as having no commit.
type history struct {
	commits  []string
	readable bool
}

// NewFirstCommitReader reads through git when it can answer, and never otherwise.
func NewFirstCommitReader(git RepositoryIdentityResolver) *FirstCommitReader {
	resolver, _ := git.(FirstCommitResolver)
	return &FirstCommitReader{git: resolver, read: map[RepositoryCohortKey]history{}}
}

// Read sets the candidate's first commits. When Git cannot read the history of its
// repository, nobody can tell which project it is, so its Repository is cleared.
func (r *FirstCommitReader) Read(ctx context.Context, candidate *DiscoveryCandidate) {
	repository := candidate.Repository
	if r.git == nil || candidate.GitRemote != "" || repository == "" || repository.String() == candidate.ClonePath.String() {
		return
	}
	answer, asked := r.read[repository]
	if !asked {
		commits, err := r.git.FirstCommits(ctx, candidate.ClonePath)
		answer = history{commits: commits, readable: err == nil}
		r.read[repository] = answer
	}
	candidate.FirstCommits = answer.commits
	if !answer.readable {
		candidate.Repository = ""
	}
}
