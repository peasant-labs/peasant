package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/autopublish"
	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/discovery"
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

// harvestProjectGit is what the flag asks Git.
type harvestProjectGit interface {
	autopublish.RepositoryGit
	ingest.RepositoryIdentityResolver
	TrackedFolder(ctx context.Context, root, folder string) bool
}

// harvestProjectStore is what the flag asks the store about a saved session.
type harvestProjectStore interface {
	ingest.SessionLocationLookup
	LookupSourceInfo(context.Context, ingest.SessionID) (string, ingest.SourceFormat, string, error)
}

// harvestProject is the project `peasant harvest --project` names by a folder.
//
// It follows the two identities the rest of Peasant uses. A repository with a
// remote is one project wherever it is cloned, because the stored project hash,
// which `peasant prune --project` deletes by, is made from the normalized
// remote. A folder is read as the auto-publish rules read it: a linked worktree
// belongs to its main repository, and a repository inside another one is its own
// project. A folder that is gone belongs to the nearest repository that still
// holds it.
type harvestProject struct {
	folder string
	// roots are the physical folders of the project: its repository root and,
	// for a linked worktree, the main one. Outside git it is the folder itself.
	roots []string
	// remotes are the normalized remotes of the project. A checkout on a branch
	// that tracks a fork has two. A project identified by path has none.
	remotes []string
	// worktrees groups the worktrees of a bare repository, which have no main
	// one to share. It is "" for any other project.
	worktrees ingest.RepositoryCohortKey
	// harness is the one harness the run looks at, or "" for every one.
	harness string
	// scope are the flags that narrow this run beside the folder, for a command
	// it names.
	scope string

	git harvestProjectGit
	// gone is whether the folder the flag names is not there any more.
	gone bool
	// known is what the store recorded for each session, and saved the store
	// itself. A run without a store has neither.
	known discovery.StoreKnownSessions
	saved harvestProjectStore
	// Sessions share folders and repositories, and each answer is a git process.
	repositories map[string]autopublish.Repository
	owned        map[string]bool
	// worked are the folders sessions worked in, by remote, and holders what
	// they say about the remotes asked for so far.
	worked  map[string]map[string]bool
	holders map[string]remoteHolders
	// found is whether a discovered session belongs to the project, and unsure
	// what was left out because it may.
	found  bool
	unsure harvestLeftOut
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

func newHarvestProject(ctx context.Context, git harvestProjectGit, raw string) (*harvestProject, error) {
	folder, err := harvestProjectFolder(raw)
	if err != nil {
		return nil, err
	}
	project := &harvestProject{folder: folder, gone: folderIsGone(folder), git: git, repositories: map[string]autopublish.Repository{}, owned: map[string]bool{}}
	repo, err := autopublish.Resolve(ctx, git, folder, true)
	if err != nil {
		// Gone, or not in a repository: the folder is all there is to go by.
		project.roots = []string{physicalFolder(folder)}
		return project, nil
	}
	project.roots = repositoryRoots(repo)
	project.remotes = projectRemotes(repo)
	project.worktrees = project.bareWorktrees(ctx, repo)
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
	p.recordFolders(sessions)
	covered, unsure := make(map[ingest.SessionID]bool), make(map[ingest.SessionID]string)
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if covered[session.SessionID] || unsure[session.SessionID] != "" {
			continue
		}
		starting := startingSession(session, byID)
		switch p.place(ctx, starting) {
		case inProject:
			covered[session.SessionID] = true
		case maybeInProject:
			unsure[session.SessionID] = p.recordedFolder(starting)
		}
	}
	p.found = len(covered) > 0
	p.unsure = harvestLeftOut{Sessions: len(unsure), Folders: outermostFolders(slices.Collect(maps.Values(unsure)))}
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

// projectPlace says how a session stands to the project.
type projectPlace int

const (
	outsideProject projectPlace = iota
	inProject
	// maybeInProject is a session of a deleted folder that can have been the
	// project's or another repository's. It is left out, and counted.
	maybeInProject
)

// place reports whether the session was recorded in the project.
func (p *harvestProject) place(ctx context.Context, session ingest.DiscoveredSession) projectPlace {
	folder, remote := p.recordedFolder(session), p.recordedRemote(session)
	if folder == "" {
		had := p.repositoriesWith(ctx, remote)
		return placeIf(p.names(remote) || had.project && !had.other)
	}
	repo := p.repository(ctx, folder)
	if repo.Gone == "" {
		return placeIf(p.owns(ctx, repo))
	}
	if p.names(remote) {
		return inProject
	}
	gone := physicalFolder(repo.Gone)
	inside := p.heldFolder(ctx, gone)
	if projectRemote(remote) == "" || p.gone || !folderIsGone(folder) {
		return placeIf(inside)
	}
	// The folder was deleted, and the session has a remote the project hasn't
	// now. It can be the project's own from before a rename, or the one of a
	// worktree or a repository that stood here.
	had := p.repositoriesWith(ctx, remote)
	partOfProject := inside && (had.project || had.other) && p.tracked(ctx, gone)
	switch {
	case had.project && (!had.other || partOfProject):
		return inProject
	case had.project || partOfProject:
		return maybeInProject
	case had.other:
		return outsideProject
	case inside:
		return maybeInProject
	}
	return outsideProject
}

func placeIf(held bool) projectPlace {
	if held {
		return inProject
	}
	return outsideProject
}

// recordedFolder is the folder a session worked in. What the store recorded
// holds after the session file changed too: a session keeps the project it was
// recorded in.
func (p *harvestProject) recordedFolder(session ingest.DiscoveredSession) string {
	if folder := ingest.SessionProjectDirectory(session); folder != "" {
		return folder
	}
	return p.known[session.SessionID.String()].WorkingDirectory()
}

func (p *harvestProject) recordedRemote(session ingest.DiscoveredSession) string {
	if session.RecordedRemote != "" {
		return session.RecordedRemote
	}
	return p.known[session.SessionID.String()].GitRemote
}

// remoteHolders says which repositories that are still there had a remote.
type remoteHolders struct {
	// project is whether the project had it: a session with that remote worked
	// in its own folder. A folder below it proves nothing, because another
	// repository can have stood there.
	project bool
	// other is whether a repository of another project has it now.
	other bool
}

func (p *harvestProject) repositoriesWith(ctx context.Context, remote string) remoteHolders {
	if p.worked == nil {
		p.recordFolders(nil)
	}
	remote = projectRemote(remote)
	if holders, asked := p.holders[remote]; asked || remote == "" {
		return holders
	}
	var holders remoteHolders
	for folder := range p.worked[remote] {
		repo := p.repository(ctx, folder)
		switch {
		case repo.Gone != "":
		case p.owns(ctx, repo):
			holders.project = holders.project || sameFolder(physicalFolder(repo.Root), physicalFolder(folder))
		case !holders.other:
			full, err := autopublish.Resolve(ctx, p.git, repo.Root, true)
			holders.other = err == nil && slices.Contains(projectRemotes(full), remote)
		}
	}
	p.holders[remote] = holders
	return holders
}

// recordFolders notes in which folders sessions with each remote worked.
func (p *harvestProject) recordFolders(sessions []ingest.DiscoveredSession) {
	p.worked, p.holders = map[string]map[string]bool{}, map[string]remoteHolders{}
	note := func(remote, folder string) {
		if remote = projectRemote(remote); remote == "" || folder == "" {
			return
		}
		if p.worked[remote] == nil {
			p.worked[remote] = map[string]bool{}
		}
		p.worked[remote][folder] = true
	}
	for _, session := range p.known {
		note(session.GitRemote, session.GitWorktree)
		note(session.GitRemote, session.CanonicalCwd)
	}
	for _, session := range sessions {
		note(p.recordedRemote(session), p.recordedFolder(session))
	}
}

// tracked reports whether a folder that is gone was once part of the repository
// around it. A worktree or a repository of another project never is.
func (p *harvestProject) tracked(ctx context.Context, folder string) bool {
	root := p.repository(ctx, nearestFolder(folder)).Root
	return root != "" && p.git.TrackedFolder(ctx, physicalFolder(root), folder)
}

// heldFolder reports whether a folder that is gone, or is in no repository, was
// in the project. The nearest folder that is still there answers when its
// repository is the project's or lies inside the project. A repository further
// up says nothing about a project below it.
func (p *harvestProject) heldFolder(ctx context.Context, folder string) bool {
	nearest := p.repository(ctx, nearestFolder(folder))
	if nearest.Root != "" {
		if p.owns(ctx, nearest) {
			return true
		}
		root := physicalFolder(nearest.Root)
		if slices.ContainsFunc(p.roots, func(own string) bool { return pathInsideRoot(own, root) }) {
			return false
		}
	}
	return slices.ContainsFunc(p.roots, func(own string) bool { return pathInsideRoot(own, folder) })
}

// owns reports whether a repository is the project's: the same one, a worktree
// of it, or another clone of its remote.
func (p *harvestProject) owns(ctx context.Context, repo autopublish.Repository) bool {
	owned, asked := p.owned[repo.Root]
	if !asked {
		owned = p.sameRepository(ctx, repo)
		p.owned[repo.Root] = owned
	}
	return owned
}

func (p *harvestProject) sameRepository(ctx context.Context, repo autopublish.Repository) bool {
	for _, root := range repositoryRoots(repo) {
		if slices.ContainsFunc(p.roots, func(own string) bool { return sameFolder(own, root) }) {
			return true
		}
	}
	if p.worktrees != "" && p.bareWorktrees(ctx, repo) == p.worktrees {
		return true
	}
	if len(p.remotes) == 0 {
		return false
	}
	full, err := autopublish.Resolve(ctx, p.git, repo.Root, true)
	return err == nil && slices.ContainsFunc(projectRemotes(full), func(remote string) bool { return slices.Contains(p.remotes, remote) })
}

// names reports whether a remote is one of the project's.
func (p *harvestProject) names(remote string) bool {
	normalized := projectRemote(remote)
	return normalized != "" && slices.Contains(p.remotes, normalized)
}

func (p *harvestProject) repository(ctx context.Context, folder string) autopublish.Repository {
	repo, found := p.repositories[folder]
	if !found {
		repo = autopublish.SessionRepository(ctx, p.git, folder, "", false)
		p.repositories[folder] = repo
	}
	return repo
}

// bareWorktrees is the key the worktrees of one bare repository share, or "" for
// a repository that is no such worktree.
func (p *harvestProject) bareWorktrees(ctx context.Context, repo autopublish.Repository) ingest.RepositoryCohortKey {
	info, err := os.Lstat(filepath.Join(repo.Root, ".git"))
	if err != nil || info.IsDir() || repo.MainRoot != "" {
		return ""
	}
	identity, err := p.git.ResolveRepositoryIdentity(ctx, ingest.ClonePath(physicalFolder(repo.Root)))
	if err != nil {
		return ""
	}
	return identity.CohortKey
}

// harvestLeftOut are the sessions a --project run left out because Peasant can't
// tell whose they are, and the deleted folders they worked in.
type harvestLeftOut struct {
	Sessions int      `json:"sessions"`
	Folders  []string `json:"folders"`
}

// outermostFolders sorts folders and drops each one that is another or lies
// below it: a run that names a deleted folder covers everything below it.
func outermostFolders(folders []string) []string {
	slices.SortFunc(folders, func(a, b string) int { return strings.Compare(physicalFolder(a), physicalFolder(b)) })
	var outermost []string
	for _, folder := range folders {
		if !slices.ContainsFunc(outermost, func(outer string) bool {
			return pathInsideRoot(physicalFolder(outer), physicalFolder(folder))
		}) {
			outermost = append(outermost, folder)
		}
	}
	return outermost
}

// shownLeftOutFolders is how many commands the line about left out sessions
// names at most.
const shownLeftOutFolders = 3

// leftOut says how many sessions the run left out because Peasant can't tell
// whose they are, with a command for each folder that harvests them. It is ""
// for none.
func (p *harvestProject) leftOut() string {
	if p.unsure.Sessions == 0 {
		return ""
	}
	var text strings.Builder
	if p.unsure.Sessions == 1 {
		text.WriteString("1 session from a deleted folder was left out, because Peasant couldn't tell whether it belongs to this project. To include it, run:")
	} else {
		fmt.Fprintf(&text, "%d sessions from deleted folders were left out, because Peasant couldn't tell whether they belong to this project. To include them, run:", p.unsure.Sessions)
	}
	shown := p.unsure.Folders[:min(len(p.unsure.Folders), shownLeftOutFolders)]
	for _, folder := range shown {
		fmt.Fprintf(&text, "\n  peasant harvest --%s %s%s", harvestProjectFlag, shellFolder(folder), p.scope)
	}
	switch more := len(p.unsure.Folders) - len(shown); more {
	case 0:
	case 1:
		text.WriteString("\nand 1 more folder")
	default:
		fmt.Fprintf(&text, "\nand %d more folders", more)
	}
	return text.String()
}

// nothingFound says that the run found no session of the project, or "" when it
// found one. It names the harness of a run that looked at one, a project whose
// sessions are saved already, and a folder that is not there when no session,
// saved ones included, belongs to it.
func (p *harvestProject) nothingFound(ctx context.Context) string {
	if p.found {
		return ""
	}
	name, harness := homeRelative(p.folder), ""
	if p.harness != "" {
		harness = p.harness + " "
	}
	saved := p.savedSessions(ctx)
	if p.gone && len(saved) == 0 {
		return fmt.Sprintf("%s doesn't exist.", name)
	}
	matching, fileThere := false, false
	for _, id := range saved {
		path, _, recordedBy, err := p.saved.LookupSourceInfo(ctx, id)
		if err == nil && p.harness != "" && recordedBy != p.harness {
			continue
		}
		matching = true
		fileThere = fileThere || err != nil || !folderIsGone(path)
	}
	switch {
	case !matching:
		return fmt.Sprintf("No %ssessions found for %s.", harness, name)
	case fileThere:
		// The run looked somewhere else, as --source-path makes it do.
		return fmt.Sprintf("No %ssession files found for %s. The sessions Peasant already saved are still there.", harness, name)
	}
	return fmt.Sprintf("No %ssession files left for %s. The sessions Peasant already saved are still there.", harness, name)
}

// savedSessions are the sessions in the store that belong to the project. A
// subagent session goes with the one that started it.
func (p *harvestProject) savedSessions(ctx context.Context) []ingest.SessionID {
	if p.saved == nil {
		return nil
	}
	var saved []ingest.SessionID
	for known := range p.known {
		id := ingest.SessionID(known)
		if _, parent, err := p.saved.LookupSessionLocation(ctx, id); err == nil && parent != "" {
			continue
		}
		if p.place(ctx, ingest.DiscoveredSession{SessionID: id}) == inProject {
			saved = append(saved, id)
		}
	}
	return saved
}

// folderIsGone reports whether nothing is at a path any more. One that cannot be
// looked at may still be there.
func folderIsGone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func projectRemotes(repo autopublish.Repository) []string {
	var remotes []string
	for _, remote := range []string{repo.Remote, repo.Origin} {
		if normalized := projectRemote(remote); normalized != "" {
			remotes = append(remotes, normalized)
		}
	}
	return remotes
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
	existing := nearestFolder(folder)
	physical, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return folder
	}
	rest, err := filepath.Rel(existing, folder)
	if err != nil {
		return folder
	}
	return filepath.Join(physical, rest)
}

// nearestFolder is the folder itself, or the closest one above it that is there.
func nearestFolder(folder string) string {
	for {
		info, err := os.Stat(folder)
		if above := filepath.Dir(folder); (err != nil || !info.IsDir()) && above != folder {
			folder = above
			continue
		}
		return folder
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
	return " --" + harvestProjectFlag + " " + shellWord(flags.project) + harvestScopeArgs(flags)
}

// harvestScopeArgs are the flags beside --project that narrow a run, each with a
// leading space.
func harvestScopeArgs(flags *harvestFlags) string {
	args := ""
	if flags.sourceHarness != "" {
		args += " --harness " + shellWord(flags.sourceHarness)
	}
	if flags.sourcePath != "" {
		args += " --source-path " + shellWord(flags.sourcePath)
	}
	if flags.since != "" {
		args += " --since " + shellWord(flags.since)
	}
	return args
}

// shellFolder is a folder as an argument of a named command, short when it is
// in the home folder. --project reads a quoted "~/" too.
func shellFolder(folder string) string {
	name := homeRelative(folder)
	if rest, inHome := strings.CutPrefix(name, "~/"); inHome && shellWord(rest) == rest {
		return name
	}
	return shellWord(name)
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
