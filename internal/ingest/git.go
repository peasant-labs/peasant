package ingest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/proc"
)

// GitResolver resolves git metadata from a directory.
type GitResolver interface {
	RemoteURL(ctx context.Context, dir string) (string, error)
	Branch(ctx context.Context, dir string) (string, error)
	Worktree(ctx context.Context, dir string) (string, error)
	TrackingBranch(ctx context.Context, dir string) (string, error)
	UserEmail(ctx context.Context) (string, error)
	// WalkUpRemoteURL walks parent directories from dir until it finds one
	// with a git remote, without ever leaving the repository dir belongs to.
	// Returns (remoteURL, resolvedDir, nil) on success.
	// Returns ("", "", nil) if no remote is found before the walk reaches that
	// repository's top level, or the filesystem root when dir is in no
	// repository at all.
	WalkUpRemoteURL(ctx context.Context, dir string) (remoteURL string, resolvedDir string, err error)
}

// RecordedBranchRemoteResolver resolves the upstream configured for a branch
// recorded by a transcript. Git configuration does not retain historical
// values, so production resolution uses the branch's current configuration.
type RecordedBranchRemoteResolver interface {
	RemoteURLForBranch(ctx context.Context, dir, branch string) (remoteURL, trackingBranch string, err error)
	OriginRemoteURL(ctx context.Context, dir string) (string, error)
}

var _ RecordedBranchRemoteResolver = (*ExecGitResolver)(nil)

// RepositoryIdentityResolver resolves a physical worktree path to its logical
// repository cohort and physical Git directory. Callers retain the original
// ClonePath for matching, persistence, publishing, and destructive operations.
// Once Git's physical common directory is known, later topology failures return
// it alongside the error so callers can fall back to that physical cohort.
type RepositoryIdentityResolver interface {
	ResolveRepositoryIdentity(ctx context.Context, dir ClonePath) (RepositoryIdentity, error)
}

// ExecGitResolver shells out to git using exec.Command (argument-list form, NEVER sh -c).
// The private identity dependencies keep the recursive topology algorithm
// deterministic under tests without creating a second production resolver.
type ExecGitResolver struct {
	identityRunGit       func(ctx context.Context, args ...string) (string, error)
	identityPathResolver PathIdentityResolver
}

var _ GitResolver = (*ExecGitResolver)(nil)
var _ RepositoryIdentityResolver = (*ExecGitResolver)(nil)

// NewGitRepositoryIdentityResolver returns the production Git topology
// resolver.
func NewGitRepositoryIdentityResolver() RepositoryIdentityResolver {
	return &ExecGitResolver{}
}

const maximumRepositoryIdentityDepth = 32

// ResolveRepositoryIdentity asks Git for the repository topology rooted at dir.
// Ordinary linked worktrees share a cohort through their physical common Git
// directory. A declared submodule derives its cohort recursively from the
// direct superproject cohort and its normalized relative path, so equal
// submodules beneath linked superproject worktrees group without remote-based
// inference. Git owns interpretation of .git directories, gitdir files,
// relative pointers, bare repositories, and separate-git-dir layouts.
func (g *ExecGitResolver) ResolveRepositoryIdentity(ctx context.Context, dir ClonePath) (RepositoryIdentity, error) {
	if dir == "" {
		return RepositoryIdentity{}, newRepositoryIdentityError(
			dir,
			"starting repository topology resolution",
			"the physical worktree path is empty",
			"this worktree cannot be grouped with related worktrees",
			"resolve the project directory to a ClonePath before asking for its repository identity",
			nil,
		)
	}
	return g.resolveRepositoryIdentity(ctx, dir, 0, make(map[ClonePath]struct{}))
}

func (g *ExecGitResolver) resolveRepositoryIdentity(
	ctx context.Context,
	dir ClonePath,
	depth int,
	seen map[ClonePath]struct{},
) (RepositoryIdentity, error) {
	if depth >= maximumRepositoryIdentityDepth {
		return RepositoryIdentity{}, newRepositoryIdentityError(
			dir,
			"walking direct superproject repositories",
			fmt.Sprintf("the repository topology exceeds the supported depth of %d", maximumRepositoryIdentityDepth),
			"Peasant cannot prove a stable repository cohort for this checkout",
			"remove the topology cycle or reduce the nested submodule depth, then retry",
			nil,
		)
	}

	physicalDir, err := g.resolveIdentityPath(dir.String())
	if err != nil {
		return RepositoryIdentity{}, newRepositoryIdentityError(
			dir,
			"normalizing the repository worktree",
			"physical path resolution failed",
			"Peasant cannot inspect the repository topology safely",
			"restore access to the worktree and retry",
			err,
		)
	}
	commonDir, err := g.runIdentityGit(ctx, "git", "-C", physicalDir.String(), "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return RepositoryIdentity{}, newRepositoryIdentityError(
			dir,
			"reading Git's common directory",
			"git rev-parse --git-common-dir failed",
			"this worktree will use an exact-path fail-safe instead of repository grouping",
			"verify that the directory is an accessible Git worktree and retry",
			err,
		)
	}
	physicalCommonDir, err := g.resolveIdentityPath(commonDir)
	if err != nil {
		return RepositoryIdentity{}, newRepositoryIdentityError(
			dir,
			"normalizing Git's common directory",
			fmt.Sprintf("the reported Git directory %q could not be resolved physically", commonDir),
			"this worktree will use an exact-path fail-safe instead of repository grouping",
			"restore access to the Git directory and retry",
			err,
		)
	}
	gitDirectory := RepositoryPath(physicalCommonDir.String())

	superproject, err := g.runIdentityGit(ctx, "git", "-C", physicalDir.String(), "rev-parse", "--show-superproject-working-tree")
	if err != nil {
		return RepositoryIdentity{GitDirectory: gitDirectory}, newRepositoryIdentityError(
			dir,
			"checking for a direct superproject",
			"git rev-parse --show-superproject-working-tree failed",
			"Peasant cannot determine whether this checkout is an ordinary repository or a submodule",
			"repair the Git worktree metadata and retry",
			err,
		)
	}
	if superproject == "" {
		return RepositoryIdentity{
			CohortKey:    ordinaryRepositoryCohortKey(gitDirectory),
			GitDirectory: gitDirectory,
		}, nil
	}

	currentTop, err := g.resolvePhysicalTopLevel(ctx, physicalDir)
	if err != nil {
		return RepositoryIdentity{GitDirectory: gitDirectory}, err
	}
	if _, repeated := seen[currentTop]; repeated {
		return RepositoryIdentity{GitDirectory: gitDirectory}, newRepositoryIdentityError(
			dir,
			"walking direct superproject repositories",
			fmt.Sprintf("the physical repository top level %q repeats in its own superproject chain", currentTop),
			"Peasant detected an invalid or cyclic repository topology",
			"repair the submodule worktree links and retry",
			nil,
		)
	}
	nextSeen := make(map[ClonePath]struct{}, len(seen)+1)
	for repositoryTop := range seen {
		nextSeen[repositoryTop] = struct{}{}
	}
	nextSeen[currentTop] = struct{}{}

	physicalSuperproject, err := g.resolveIdentityPath(superproject)
	if err != nil {
		return RepositoryIdentity{GitDirectory: gitDirectory}, newRepositoryIdentityError(
			dir,
			"normalizing the direct superproject worktree",
			fmt.Sprintf("Git reported an inaccessible superproject worktree %q", superproject),
			"Peasant cannot verify the declared submodule relationship",
			"restore the direct superproject worktree and retry",
			err,
		)
	}
	superprojectTop, err := g.resolvePhysicalTopLevel(ctx, physicalSuperproject)
	if err != nil {
		return RepositoryIdentity{GitDirectory: gitDirectory}, err
	}
	relativePath, err := directSubmodulePath(superprojectTop, currentTop)
	if err != nil {
		return RepositoryIdentity{GitDirectory: gitDirectory}, newRepositoryIdentityError(
			dir,
			"checking submodule containment",
			err.Error(),
			"the reported child repository is not a valid direct descendant of its superproject",
			"repair the submodule checkout location and retry",
			err,
		)
	}
	if err := g.verifyDirectSubmoduleDeclaration(ctx, superprojectTop, relativePath); err != nil {
		return RepositoryIdentity{GitDirectory: gitDirectory}, newRepositoryIdentityError(
			dir,
			"verifying the direct .gitmodules declaration",
			err.Error(),
			"Peasant will not group a nested repository as a submodule without direct declaration evidence",
			"restore the matching submodule path in the direct superproject .gitmodules file and retry",
			err,
		)
	}
	parentIdentity, err := g.resolveRepositoryIdentity(ctx, superprojectTop, depth+1, nextSeen)
	if err != nil {
		return RepositoryIdentity{GitDirectory: gitDirectory}, newRepositoryIdentityError(
			dir,
			"resolving the direct superproject cohort",
			"the parent repository identity could not be resolved",
			"Peasant cannot derive this submodule cohort safely",
			"repair the reported parent topology and retry",
			err,
		)
	}
	if parentIdentity.CohortKey == "" {
		return RepositoryIdentity{GitDirectory: gitDirectory}, newRepositoryIdentityError(
			dir,
			"deriving the submodule cohort key",
			"the direct superproject returned an empty cohort key",
			"Peasant cannot derive this submodule cohort safely",
			"repair the reported parent topology and retry",
			nil,
		)
	}
	return RepositoryIdentity{
		CohortKey:    submoduleRepositoryCohortKey(parentIdentity.CohortKey, relativePath),
		GitDirectory: gitDirectory,
	}, nil
}

func (g *ExecGitResolver) resolvePhysicalTopLevel(ctx context.Context, dir ClonePath) (ClonePath, error) {
	top, err := g.runIdentityGit(ctx, "git", "-C", dir.String(), "rev-parse", "--path-format=absolute", "--show-toplevel")
	if err != nil {
		return "", newRepositoryIdentityError(
			dir,
			"reading the canonical repository top level",
			"git rev-parse --show-toplevel failed",
			"Peasant cannot verify repository containment or direct submodule declarations",
			"verify that the directory is an accessible non-bare worktree and retry",
			err,
		)
	}
	physicalTop, err := g.resolveIdentityPath(top)
	if err != nil {
		return "", newRepositoryIdentityError(
			dir,
			"normalizing the canonical repository top level",
			fmt.Sprintf("Git reported an inaccessible top level %q", top),
			"Peasant cannot verify repository containment or direct submodule declarations",
			"restore access to the repository top level and retry",
			err,
		)
	}
	return physicalTop, nil
}

func directSubmodulePath(superprojectTop, childTop ClonePath) (string, error) {
	relative, err := filepath.Rel(superprojectTop.String(), childTop.String())
	if err != nil {
		return "", fmt.Errorf("calculate child path relative to superproject %q: %w", superprojectTop, err)
	}
	relative = filepath.Clean(relative)
	if relative == "." || relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("child top level %q is not contained beneath direct superproject %q", childTop, superprojectTop)
	}
	return filepath.ToSlash(relative), nil
}

func (g *ExecGitResolver) verifyDirectSubmoduleDeclaration(ctx context.Context, superprojectTop ClonePath, relativePath string) error {
	modulesPath := filepath.Join(superprojectTop.String(), ".gitmodules")
	output, err := g.runIdentityGit(
		ctx,
		"git",
		"-C",
		superprojectTop.String(),
		"config",
		"--file",
		modulesPath,
		"--get-regexp",
		`^submodule\..*\.path$`,
	)
	if err != nil {
		return fmt.Errorf("read direct submodule paths from %q through git config: %w", modulesPath, err)
	}
	for _, line := range strings.Split(output, "\n") {
		separator := strings.IndexAny(line, " \t")
		if separator < 0 {
			continue
		}
		declared := filepath.ToSlash(filepath.Clean(strings.TrimSpace(line[separator+1:])))
		if declared == relativePath {
			return nil
		}
	}
	return fmt.Errorf("relative child path %q is not declared directly in %q", relativePath, modulesPath)
}

func (g *ExecGitResolver) runIdentityGit(ctx context.Context, args ...string) (string, error) {
	if g != nil && g.identityRunGit != nil {
		return g.identityRunGit(ctx, args...)
	}
	if len(args) == 0 {
		return "", fmt.Errorf("run repository identity Git command: no executable was provided")
	}
	return runGit(ctx, args[0], args[1:]...)
}

func (g *ExecGitResolver) resolveIdentityPath(raw string) (ClonePath, error) {
	if g != nil && g.identityPathResolver != nil {
		return g.identityPathResolver.Resolve(raw)
	}
	return NewPhysicalPathResolver().Resolve(raw)
}

func ordinaryRepositoryCohortKey(gitDirectory RepositoryPath) RepositoryCohortKey {
	return RepositoryCohortKey("repo:" + lengthPrefixedRepositoryComponent(gitDirectory.String()))
}

func submoduleRepositoryCohortKey(superproject RepositoryCohortKey, relativePath string) RepositoryCohortKey {
	return RepositoryCohortKey(
		"submodule:" +
			lengthPrefixedRepositoryComponent(superproject.String()) +
			lengthPrefixedRepositoryComponent(relativePath),
	)
}

// mainFolder is the folder of the repository's main checkout, or "" when the key
// does not name an ordinary repository.
func (k RepositoryCohortKey) mainFolder() string {
	sized, ordinary := strings.CutPrefix(k.String(), "repo:")
	_, gitDirectory, named := strings.Cut(sized, ":")
	if !ordinary || !named {
		return ""
	}
	if folder, main := strings.CutSuffix(gitDirectory, "/.git"); main {
		return folder
	}
	return strings.TrimSuffix(gitDirectory, ".git")
}

var _ RepositoryReader = (*ExecGitResolver)(nil)

// Remotes lists the address of every remote of the repository, also one that is a
// folder on this computer, which is then absolute.
func (g *ExecGitResolver) Remotes(ctx context.Context, dir ClonePath) ([]string, error) {
	out, err := runGit(ctx, "git", "-C", dir.String(), "config", "--get-regexp", `^remote\..*\.url$`)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var remotes []string
	for _, line := range strings.Split(out, "\n") {
		_, remote, _ := strings.Cut(line, " ")
		if strings.HasPrefix(remote, ".") {
			top, err := runGit(ctx, "git", "-C", dir.String(), "rev-parse", "--show-toplevel")
			if err != nil {
				return nil, err
			}
			remote = filepath.Join(top, remote)
		}
		remotes = append(remotes, remote)
	}
	return remotes, nil
}

// HasCommit reports whether the repository at dir holds the commit.
func (g *ExecGitResolver) HasCommit(ctx context.Context, dir ClonePath, commit string) bool {
	_, err := runGit(ctx, "git", "-C", dir.String(), "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

// History reads where the history of the checked-out commit starts.
func (g *ExecGitResolver) History(ctx context.Context, dir ClonePath) (RepositoryHistory, error) {
	answer, err := runGit(ctx, "git", "-C", dir.String(), "rev-parse", "--is-shallow-repository")
	if err != nil {
		return RepositoryHistory{}, err
	}
	shallow, err := strconv.ParseBool(answer)
	if err != nil {
		return RepositoryHistory{}, fmt.Errorf("read whether the repository is shallow: %w", err)
	}
	history := RepositoryHistory{Shallow: shallow}
	if _, err := runGit(ctx, "git", "-C", dir.String(), "rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
		return history, ctx.Err()
	}
	out, err := runGit(ctx, "git", "-C", dir.String(), "log", "--max-parents=0", "--format=%H %ct", "HEAD")
	if err != nil {
		return RepositoryHistory{}, err
	}
	for _, line := range strings.Split(out, "\n") {
		commit, written, _ := strings.Cut(line, " ")
		seconds, err := strconv.ParseInt(written, 10, 64)
		if err != nil {
			return RepositoryHistory{}, fmt.Errorf("read when commit %s was made: %w", commit, err)
		}
		history.FirstCommits = append(history.FirstCommits, commit)
		if began := time.Unix(seconds, 0); history.Began.IsZero() || began.Before(history.Began) {
			history.Began = began
		}
	}
	return history, nil
}

func lengthPrefixedRepositoryComponent(value string) string {
	return strconv.Itoa(len(value)) + ":" + value
}

func newRepositoryIdentityError(
	dir ClonePath,
	operation string,
	reason string,
	meaning string,
	fix string,
	cause error,
) error {
	message := fmt.Sprintf(
		"resolve repository identity for %q: what: Peasant could not resolve a safe repository identity; why: %s; where: ExecGitResolver.ResolveRepositoryIdentity in internal/ingest/git.go; when: %s; meaning: %s; fix: %s",
		dir,
		reason,
		operation,
		meaning,
		fix,
	)
	if cause == nil {
		return fmt.Errorf("%s", message)
	}
	return fmt.Errorf("%s: %w", message, cause)
}

// TrackedFolder reports whether a repository has, or ever had, files in a folder.
// A submodule is one entry of its repository and not a folder of it.
func (g *ExecGitResolver) TrackedFolder(ctx context.Context, root, folder string) bool {
	rest, err := filepath.Rel(root, folder)
	if err != nil {
		return false
	}
	rest = filepath.ToSlash(rest)
	names, err := runGit(ctx, "git", "--literal-pathspecs", "-C", root, "log", "--all", "-1", "--format=", "--name-only", "-z", "--", rest)
	return err == nil && slices.ContainsFunc(strings.Split(names, "\x00"), func(name string) bool {
		return strings.HasPrefix(strings.TrimSpace(name), rest+"/")
	})
}

// ResolveRepositoryRoot returns Git's canonical worktree root for dir.
func (g *ExecGitResolver) ResolveRepositoryRoot(ctx context.Context, dir string) (string, error) {
	root, err := runGit(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.Clean(root), nil
}

func (g *ExecGitResolver) RemoteURL(ctx context.Context, dir string) (string, error) {
	branch, branchErr := g.Branch(ctx, dir)
	if branchErr == nil && NamedBranch(branch) != "" {
		if remote, _, err := g.RemoteURLForBranch(ctx, dir, branch); err == nil && remote != "" {
			return remote, nil
		}
	}
	return g.OriginRemoteURL(ctx, dir)
}

// OriginRemoteURL resolves only origin, without consulting checkout tracking.
func (g *ExecGitResolver) OriginRemoteURL(ctx context.Context, dir string) (string, error) {
	remote, err := runGit(ctx, "git", "-C", dir, "remote", "get-url", "origin")
	if err != nil || !isUsableRemoteURL(remote) {
		return "", err
	}
	return remote, nil
}

// RemoteURLForBranch returns the current configured upstream for branch. A
// local-only upstream is not a publishable repository identity.
func (g *ExecGitResolver) RemoteURLForBranch(ctx context.Context, dir, branch string) (string, string, error) {
	if _, err := runGit(ctx, "git", "check-ref-format", "--branch", branch); err != nil {
		return "", "", err
	}
	format := "%(upstream:remotename)%00%(upstream:short)"
	out, err := runGit(ctx, "git", "-C", dir, "for-each-ref", "--format="+format, "refs/heads/"+branch)
	if err != nil || out == "" {
		return "", "", err
	}
	parts := strings.SplitN(out, "\x00", 2)
	if len(parts) != 2 || parts[0] == "" || parts[0] == "." || parts[1] == "" {
		return "", "", nil
	}
	remote, err := runGit(ctx, "git", "-C", dir, "remote", "get-url", parts[0])
	if err != nil || !isUsableRemoteURL(remote) {
		return "", "", err
	}
	return remote, parts[1], nil
}

func isUsableRemoteURL(remote string) bool {
	_, err := NormalizeRemoteURL(remote)
	return err == nil
}

// ResolveGitRemote is the one rule for which git remote a session belongs to,
// for the extractors that store it and for the tree and the import filter that
// show and judge it before it is stored (SessionRemoteFor). Explicit provider
// evidence wins (a Codex session_meta repository_url, a Strike sidecar remote);
// otherwise a recorded branch uses its current upstream configuration, followed
// by the origin only; a session with no recorded branch (or only a detached
// HEAD) uses the checkout's upstream. A parent directory's repository is never
// adopted: dir answers for itself, and a directory git cannot place has no
// remote. An empty dir asks git nothing, so a caller with no project directory
// never reaches the process's own repository. Callers retain path identity when
// this returns an empty remote.
func ResolveGitRemote(ctx context.Context, git GitResolver, dir, recordedBranch, explicitRemote string) (remoteURL, trackingBranch string) {
	return resolveGitRemote(ctx, git, dir, recordedBranch, explicitRemote, true)
}

// ResolveGitRemoteURL is ResolveGitRemote for a caller that needs the remote
// alone, so it does not ask git for the checkout's tracking branch.
func ResolveGitRemoteURL(ctx context.Context, git GitResolver, dir, recordedBranch, explicitRemote string) string {
	remoteURL, _ := resolveGitRemote(ctx, git, dir, recordedBranch, explicitRemote, false)
	return remoteURL
}

func resolveGitRemote(ctx context.Context, git GitResolver, dir, recordedBranch, explicitRemote string, wantTracking bool) (remoteURL, trackingBranch string) {
	if explicitRemote != "" {
		return explicitRemote, ""
	}
	if git == nil || dir == "" {
		return "", ""
	}
	if recordedBranch = NamedBranch(recordedBranch); recordedBranch != "" {
		if resolver, ok := git.(RecordedBranchRemoteResolver); ok {
			if remote, tracking, err := resolver.RemoteURLForBranch(ctx, dir, recordedBranch); err == nil && remote != "" {
				return remote, tracking
			}
			remote, _ := resolver.OriginRemoteURL(ctx, dir)
			return remote, ""
		}
		// Legacy resolvers expose only origin through RemoteURL.
		remote, _ := git.RemoteURL(ctx, dir)
		return remote, ""
	}
	remote, _ := git.RemoteURL(ctx, dir)
	if !wantTracking {
		return remote, ""
	}
	tracking, _ := git.TrackingBranch(ctx, dir)
	return remote, tracking
}

// detachedHeadToken is what git reports as the checked-out branch when no branch
// is checked out: `git rev-parse --abbrev-ref HEAD` prints HEAD, and a harness
// that records the branch it saw records the same word.
const detachedHeadToken = "HEAD"

// NamedBranch returns branch, or "" when branch is not the name of a branch. A
// detached checkout is on no branch, so git's word for it is not a name a
// selection can save or a rule can match. Every place that takes a branch from
// git, from a recording or from the store reads it through this function.
func NamedBranch(branch string) string {
	if branch == detachedHeadToken {
		return ""
	}
	return branch
}

// ResolveGitBranch is the branch an extractor stores for one session. The
// branch the session recorded wins: it names where the work happened and it does
// not change when the checkout later moves. Only a session that recorded no
// branch is attributed to the branch checked out in dir now, and an empty result
// means neither source knew, or the checkout is detached. Git is not asked when
// a branch was recorded (even a detached HEAD, which says the session ran on no
// branch), when git is nil, or when dir is empty.
//
// SessionBranchFor decides the same question for the tree and the import filter
// and ends here for a session with nothing recorded and nothing stored, so the
// extractors and the tree place one session on one branch.
func ResolveGitBranch(ctx context.Context, git GitResolver, dir, recordedBranch string) string {
	if recordedBranch != "" {
		return NamedBranch(recordedBranch)
	}
	if git == nil || dir == "" {
		return ""
	}
	checkedOut, err := git.Branch(ctx, dir)
	if err != nil {
		return ""
	}
	return NamedBranch(checkedOut)
}

func (g *ExecGitResolver) Branch(ctx context.Context, dir string) (string, error) {
	return runGit(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD")
}

// listWorktrees returns the top level of every worktree of the repository dir is
// in. The first is always the main worktree. A worktree whose directory was
// deleted stays listed until Git prunes it.
func listWorktrees(ctx context.Context, dir string) ([]string, error) {
	out, err := runGit(ctx, "git", "-C", dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	// Each block starts with "worktree {path}".
	var worktrees []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "worktree ") {
			// Trim only the line terminator: a path may legitimately contain
			// leading or trailing spaces, which TrimSpace would corrupt.
			worktrees = append(worktrees, strings.TrimRight(strings.TrimPrefix(line, "worktree "), "\r\n"))
		}
	}
	return worktrees, nil
}

func (g *ExecGitResolver) Worktree(ctx context.Context, dir string) (string, error) {
	worktrees, err := listWorktrees(ctx, dir)
	if err != nil {
		return "", err
	}

	if len(worktrees) <= 1 {
		// Only one worktree (main) or none — not a linked worktree.
		return "", nil
	}

	// Resolve dir to absolute path for comparison.
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", nil
	}

	// Compare the cleaned forms directly. filepath.Rel compares path elements
	// case-insensitively on Windows and normalizes separators on every platform,
	// so the native form of git's path is enough for the common case.
	for _, wt := range worktrees[1:] { // skip main worktree (index 0)
		cleanWt := filepath.Clean(wt)
		if isWithinWorktree(absDir, cleanWt) {
			return cleanWt, nil
		}
	}

	// git reports a worktree's top level in its own resolved form, which need
	// not be the string the caller walked down from. On Windows that realpath
	// can differ from filepath.Abs across a junction, in case, or in the short
	// (8.3) name form; on macOS /var is a symlink to /private/var. Resolve both
	// sides before comparing so a subdirectory still binds to its worktree.
	canonicalDir := canonicalWorktreePath(absDir)
	for _, wt := range worktrees[1:] {
		cleanWt := filepath.Clean(wt)
		if isWithinWorktree(canonicalDir, canonicalWorktreePath(cleanWt)) {
			return cleanWt, nil
		}
	}

	// dir is in the main worktree or not in any — return empty.
	return "", nil
}

// isWithinWorktree reports whether child is parent or a descendant of it. It
// compares with filepath.Rel, which normalizes separators and, on Windows,
// compares path elements case-insensitively.
func isWithinWorktree(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// canonicalWorktreePath returns the form of p used to compare a directory with a
// worktree top level. It resolves symlinks and junctions when p exists, because
// git reports a worktree's top level in its realpath form; otherwise it falls
// back to the cleaned absolute path.
func canonicalWorktreePath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

func (g *ExecGitResolver) TrackingBranch(ctx context.Context, dir string) (string, error) {
	return runGit(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "@{upstream}")
}

func (g *ExecGitResolver) UserEmail(ctx context.Context) (string, error) {
	return runGit(ctx, "git", "config", "--global", "user.email")
}

// WalkUpRemoteURL walks parent directories from dir until it finds one with a git remote.
// Returns (remoteURL, resolvedDir, nil) on success.
// Returns ("", "", nil) if no remote is found.
// Returns ("", "", err) only if context is cancelled or another unexpected error occurs.
//
// The walk stops at the repository boundary. Once git can name the worktree a
// directory belongs to, the walk never ascends past that worktree's top level.
// A repository nested inside another one — a submodule, a clone inside a clone,
// a plain `git init` in a subdirectory — has its own identity and does not
// inherit the remote of whatever repository happens to contain it. Adopting the
// parent's remote there merges two repositories into one project identity, so
// work recorded in the inner one is stamped as the outer one's and a push scoped
// to the inner repository uploads the outer repository's sessions.
//
// The stop costs one extra git call per level only on the path where no remote
// was found; a directory that has one answers on the first call and never
// reaches the check.
func (g *ExecGitResolver) WalkUpRemoteURL(ctx context.Context, dir string) (string, string, error) {
	current := filepath.Clean(dir)
	for {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		remote, err := g.RemoteURL(ctx, current)
		if err == nil && remote != "" {
			return remote, current, nil
		}
		// git answered which worktree current belongs to, and current IS its top
		// level: this repository has no remote and the next step up would leave
		// it. A directory git cannot place in a worktree (it does not exist, or
		// it is outside every repository) keeps walking, which is how a recorded
		// path that has since been deleted still resolves to its repository.
		if root, rootErr := g.ResolveRepositoryRoot(ctx, current); rootErr == nil && sameDirectory(root, current) {
			return "", "", nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			// Reached filesystem root with no remote found.
			return "", "", nil
		}
		current = parent
	}
}

// sameDirectory reports whether two paths name the same directory, comparing
// through symlinks when both sides resolve. Git reports a worktree top level in
// its own resolved form, which need not be the string the caller walked down
// from, so a lexical comparison alone would miss the boundary.
func sameDirectory(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	resolvedA, errA := filepath.EvalSymlinks(a)
	resolvedB, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && resolvedA == resolvedB
}

// runGit executes a git command and returns trimmed stdout, or an error on
// non-zero exit.
func runGit(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	proc.HideConsoleWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", &gitError{args: strings.Join(args, " "), detail: detail, err: err}
	}
	return strings.TrimSpace(string(out)), nil
}

// gitError reports git's own diagnosis while keeping the underlying error in the
// chain.
//
// Both halves matter, and a formatted string can only have one of them. What a
// user must READ is git's explanation - "fatal: not a git repository" - because
// a bare "exit status 128" tells them nothing about why a path was rejected,
// least of all from inside a commit hook. What callers of this shared helper
// must still be able to INSPECT is the original error, so errors.Is and
// errors.As keep matching a cancelled context or an *exec.ExitError. Wrapping
// with %w would put the exit status back into the message; discarding the error
// breaks the chain. A dedicated type keeps both.
type gitError struct {
	args   string
	detail string
	err    error
}

func (e *gitError) Error() string { return fmt.Sprintf("git %s: %s", e.args, e.detail) }

// Unwrap exposes the original failure to errors.Is and errors.As.
func (e *gitError) Unwrap() error { return e.err }
