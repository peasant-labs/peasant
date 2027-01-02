package ingest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// KnownProject is one project the person has seen on a list of sessions to
// import, whether they chose it or left it out.
type KnownProject struct {
	// Repository is the key all worktrees of the project share. It is empty for a
	// folder that is no Git repository.
	Repository RepositoryCohortKey
	GitRemote  string
	// ClonePaths are the folders its sessions worked in.
	ClonePaths []string
}

// knownProjects answers whether a folder belongs to a project that was on the
// list. A remote counts too: another clone of a project that was left out is not
// a new project.
type knownProjects struct {
	// saved is false while no list was saved. Nothing is new until then, because
	// nobody can tell which projects were left out on purpose.
	saved        bool
	repositories map[RepositoryCohortKey]bool
	remotes      map[string]bool
	folders      map[ClonePath]RepositoryCohortKey
}

// has reports whether the project was on the list, by its folder, its repository
// or its normalized remote. No remote is ever listed as "".
func (k knownProjects) has(folder ClonePath, repository RepositoryCohortKey, remote string) bool {
	_, listed := k.folders[folder]
	return listed || k.repositories[repository] || k.remotes[remote]
}

// SetKnownProjects records the projects of the last saved list. An empty list is
// an answer: nothing was found, so every project is new.
func (b *SelectionMatcherBuilder) SetKnownProjects(projects []KnownProject) *SelectionMatcherBuilder {
	known := knownProjects{
		saved:        true,
		repositories: map[RepositoryCohortKey]bool{},
		remotes:      map[string]bool{},
		folders:      map[ClonePath]RepositoryCohortKey{},
	}
	for _, project := range projects {
		if project.Repository != "" {
			known.repositories[project.Repository] = true
		}
		if remote := NormalizeRemoteForMatch(project.GitRemote); remote != "" {
			known.remotes[remote] = true
		}
		for _, raw := range project.ClonePaths {
			if folder, exact := exactClonePath(raw); exact {
				known.folders[folder] = project.Repository
			}
		}
	}
	b.known = known
	return b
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
		if _, err := os.Lstat(filepath.Join(folder, ".git")); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
		above := filepath.Dir(folder)
		if above == folder {
			return false
		}
		folder = above
	}
}

// Repository is the key of the project a discovered session worked in, or "" when
// it cannot be told or cannot change a decision. A folder of a known project needs
// no Git.
func (m SelectionMatcher) Repository(ctx context.Context, git RepositoryIdentityResolver, folder ClonePath, autoNewBranches bool) RepositoryCohortKey {
	decides := m.importNewProjects || autoNewBranches
	if folder == "" || !m.known.saved || !decides {
		return ""
	}
	if repository, listed := m.known.folders[folder]; listed {
		if repository == "" {
			return RepositoryCohortKey(folder)
		}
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
	remote := NormalizeRemoteForMatch(candidate.GitRemote)
	if m.known.has(candidate.ClonePath, candidate.Repository, remote) {
		return false
	}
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
