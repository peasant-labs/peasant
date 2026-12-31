package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/autopublish"
	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const harvestProjectFlag = "project"

// folderFlag is a string flag whose help says that it takes a folder.
type folderFlag string

var _ pflag.Value = (*folderFlag)(nil)

func (f *folderFlag) Set(value string) error { *f = folderFlag(value); return nil }
func (f *folderFlag) String() string         { return string(*f) }
func (f *folderFlag) Type() string           { return "<folder>" }

// harvestProject is the project `peasant harvest --project` names by a folder.
//
// It follows the two identities the rest of Peasant uses. A repository with a
// remote is one project wherever it is cloned, because the stored project hash,
// which `peasant prune --project` deletes by, is made from the normalized
// remote. A folder is read as the auto-publish rules read it: a linked worktree
// belongs to its main repository, a repository inside another one is its own
// project, and a folder that is gone or outside git belongs to the folders
// above it.
type harvestProject struct {
	folder string
	// roots are the physical folders of the project: its repository root and,
	// for a linked worktree, the main one. Outside git it is the folder itself.
	roots []string
	// remote is the normalized remote, or "" for a project identified by path.
	remote string

	git autopublish.RepositoryGit
	// known is the store's own record of a session whose source has not changed.
	known     ingest.KnownSessionIndex
	staleness time.Duration
	// Sessions share folders and repositories, and each answer is a git process.
	repositories map[string]autopublish.Repository
	remotes      map[string][]string
}

// checkHarvestProjectFlags refuses the flags --project cannot be combined with.
func checkHarvestProjectFlags(cmd *cobra.Command, flags *harvestFlags) error {
	switch {
	case !cmd.Flags().Changed(harvestProjectFlag):
		return nil
	case strings.TrimSpace(flags.project) == "":
		return clicontract.NewUsageError("--project needs a folder. Use . for the folder you're in.")
	case len(flags.sessionIDs) > 0:
		return clicontract.NewUsageError("Use --project or --session, not both. --session already names the sessions to harvest.")
	case flags.all:
		return clicontract.NewUsageError("Use --project or --all, not both. --all harvests every project.")
	}
	return nil
}

func newHarvestProject(ctx context.Context, git autopublish.RepositoryGit, raw string) (*harvestProject, error) {
	folder, err := harvestProjectFolder(raw)
	if err != nil {
		return nil, err
	}
	project := &harvestProject{folder: folder, git: git, repositories: map[string]autopublish.Repository{}, remotes: map[string][]string{}}
	repo, err := autopublish.Resolve(ctx, git, folder, true)
	if err != nil {
		// Gone, or not in a repository: the folder is all there is to go by.
		project.roots = []string{physicalFolder(folder)}
		return project, nil
	}
	project.roots = repositoryRoots(repo)
	project.remote = projectRemote(repo.Remote)
	return project, nil
}

// harvestProjectFolder is the absolute folder the flag names. A folder that is
// gone is accepted: its sessions are still in the harnesses' own files.
func harvestProjectFolder(raw string) (string, error) {
	folder := raw
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		expanded, err := ingest.NewResolvedPath(raw)
		if err != nil {
			return "", err
		}
		folder = expanded.String()
	}
	folder, err := filepath.Abs(folder)
	if err != nil {
		return "", fmt.Errorf("resolve --project %q: %w", raw, err)
	}
	info, err := os.Stat(folder)
	if err == nil && !info.IsDir() {
		return "", clicontract.NewUsageError(fmt.Sprintf("%s is a file. --project needs a folder.", homeRelative(folder)))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read the --project folder: %w", err)
	}
	return folder, nil
}

// cover names the sessions of the project. A subagent session goes with the
// session that started it, whichever folder it worked in, when that one was
// found too.
func (p *harvestProject) cover(ctx context.Context, sessions []ingest.DiscoveredSession) (map[ingest.SessionID]bool, error) {
	byID := make(map[ingest.SessionID]ingest.DiscoveredSession, len(sessions))
	for _, session := range sessions {
		byID[session.SessionID] = session
	}
	covered := make(map[ingest.SessionID]bool)
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !covered[session.SessionID] && p.holds(ctx, startingSession(session, byID)) {
			covered[session.SessionID] = true
		}
	}
	return covered, nil
}

// startingSession follows the parents of a session as far as they were found.
func startingSession(session ingest.DiscoveredSession, byID map[ingest.SessionID]ingest.DiscoveredSession) ingest.DiscoveredSession {
	seen := map[ingest.SessionID]bool{session.SessionID: true}
	for session.ParentUUID != nil {
		parent, found := byID[*session.ParentUUID]
		if !found || seen[parent.SessionID] {
			break
		}
		seen[parent.SessionID] = true
		session = parent
	}
	return session
}

// holds reports whether the session was recorded in the project.
func (p *harvestProject) holds(ctx context.Context, session ingest.DiscoveredSession) bool {
	folder, remote := ingest.SessionProjectDirectory(session), session.RecordedRemote
	if p.known != nil {
		if stored, ok := p.known.Reusable(session, p.staleness); ok {
			if folder == "" {
				folder = stored.WorkingDirectory()
			}
			if remote == "" {
				remote = stored.GitRemote
			}
		}
	}
	repo := p.repository(ctx, folder)
	for _, root := range repositoryRoots(repo) {
		if slices.ContainsFunc(p.roots, func(own string) bool { return sameFolder(own, root) }) {
			return true
		}
	}
	if repo.Gone != "" {
		gone := physicalFolder(repo.Gone)
		if slices.ContainsFunc(p.roots, func(own string) bool { return pathInsideRoot(own, gone) }) {
			return true
		}
	}
	if p.remote == "" {
		return false
	}
	if repo.Root == "" {
		return projectRemote(remote) == p.remote
	}
	return slices.Contains(p.repositoryRemotes(ctx, repo.Root), p.remote)
}

func (p *harvestProject) repository(ctx context.Context, folder string) autopublish.Repository {
	repo, found := p.repositories[folder]
	if !found {
		repo = autopublish.SessionRepository(ctx, p.git, folder, "", false)
		p.repositories[folder] = repo
	}
	return repo
}

// repositoryRemotes are the normalized remotes of the repository at root.
func (p *harvestProject) repositoryRemotes(ctx context.Context, root string) []string {
	remotes, found := p.remotes[root]
	if !found {
		if repo, err := autopublish.Resolve(ctx, p.git, root, true); err == nil {
			remotes = []string{projectRemote(repo.Remote), projectRemote(repo.Origin)}
		}
		p.remotes[root] = remotes
	}
	return remotes
}

// nothingFound says that the project has no session on this computer.
func (p *harvestProject) nothingFound() string {
	return fmt.Sprintf("No sessions found for %s.", homeRelative(p.folder))
}

// projectRemote is the form of a remote the project hash is made from, or ""
// for one that names no project.
func projectRemote(remote string) string {
	normalized, err := ingest.NormalizeRemoteURL(remote)
	if err != nil {
		return ""
	}
	return normalized
}

func repositoryRoots(repo autopublish.Repository) []string {
	var roots []string
	for _, root := range []string{repo.Root, repo.MainRoot} {
		if root != "" {
			roots = append(roots, physicalFolder(root))
		}
	}
	return roots
}

func sameFolder(a, b string) bool {
	return pathInsideRoot(a, b) && pathInsideRoot(b, a)
}

// physicalFolder resolves the symbolic links of a folder. For one that is gone
// it resolves the part that is still there, so /tmp/gone and /private/tmp/gone
// stay one folder.
func physicalFolder(folder string) string {
	folder = filepath.Clean(folder)
	for existing := folder; ; existing = filepath.Dir(existing) {
		if physical, err := filepath.EvalSymlinks(existing); err == nil {
			rest, err := filepath.Rel(existing, folder)
			if err != nil {
				return folder
			}
			return filepath.Join(physical, rest)
		}
		if existing == filepath.Dir(existing) {
			return folder
		}
	}
}

// homeRelative writes a path the way a person does, from ~ when it is at home.
func homeRelative(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || !pathInsideRoot(home, path) {
		return path
	}
	rest, err := filepath.Rel(home, path)
	if err != nil {
		return path
	}
	if rest == "." {
		return "~"
	}
	return filepath.Join("~", rest)
}

// harvestProjectArgs are the flags that make a named command cover the same
// sessions as this --project run, or "" for a run without --project.
func harvestProjectArgs(flags *harvestFlags) string {
	if flags.project == "" {
		return ""
	}
	args := " --" + harvestProjectFlag + " " + shellWord(flags.project)
	if flags.sourceHarness != "" {
		args += " --harness " + shellWord(flags.sourceHarness)
	}
	return args
}

// shellWord quotes a word only when a shell would read it as something else.
func shellWord(word string) string {
	if strings.IndexFunc(word, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-", r)
	}) < 0 {
		return word
	}
	return clicommand.ShellQuote(word)
}
