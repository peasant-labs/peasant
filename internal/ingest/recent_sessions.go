package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peasant-labs/peasant/internal/salt"
)

// KnownSource is where one session's source is: the harness that wrote it and
// the file or database that holds it.
type KnownSource struct {
	Harness Harness
	Path    ResolvedPath
}

// RecentSession is one session a harness holds on this machine, told from the
// least a harness lets a reader open: names and file times first, and one
// header or one table row when more is asked. It is not a discovered session:
// nothing here reads a transcript through, and nothing is stored.
type RecentSession struct {
	Harness Harness
	// ID is empty until the session is described when the harness keeps the id
	// inside the file only.
	ID   SessionID
	Path ResolvedPath
	// Activity is the last time the harness wrote to the session. For a harness
	// that lays its subagents out beside the main session, it covers them too.
	Activity time.Time
	// Folder is the working folder the harness recorded, or empty when it
	// recorded none.
	Folder string
	// Parent is the session that started this one, or empty for a main session.
	Parent SessionID
	// Described reports that ID, Folder and Parent hold what the source says.
	Described bool
}

// RecentSessionLister is the capability of a harness adapter to name its
// sessions without reading them through.
type RecentSessionLister interface {
	// ListRecentSessions names the sessions the configured roots hold. near
	// reports whether a working folder can matter to the caller. A harness that
	// groups sessions by folder skips the groups near refuses; nil keeps all.
	ListRecentSessions(ctx context.Context, cfg SourceConfig, near func(folder string) bool) ([]RecentSession, error)
	// DescribeRecentSession fills in the id, the working folder and the parent.
	// It reports false for a source that names no session. It is safe to call from
	// more than one goroutine.
	DescribeRecentSession(ctx context.Context, session RecentSession) (RecentSession, bool)
}

var (
	_ RecentSessionLister = (*ClaudeAdapter)(nil)
	_ RecentSessionLister = (*CodexAdapter)(nil)
	_ RecentSessionLister = (*CursorAdapter)(nil)
	_ RecentSessionLister = (*OpenCodeAdapter)(nil)
	_ RecentSessionLister = (*PiAdapter)(nil)
	_ RecentSessionLister = (*StrikeAdapter)(nil)
	_ RecentSessionLister = (*AntigravityCLIAdapter)(nil)
)

// RecentSessionFinder finds the main session a person or a harness is working
// in. It reads the harness sources only, so a session that is not indexed yet is
// found like any other.
type RecentSessionFinder struct {
	sources map[Harness]SourceConfig
	listers map[Harness]RecentSessionLister
	// locators search one harness by id. Every production adapter has one.
	locators map[Harness]SessionLocator
}

// NewRecentSessionFinder builds a finder over the enabled sources.
func NewRecentSessionFinder(fs FileSystem, git GitResolver, adapters map[Harness]AdapterFactory, sources map[Harness]SourceConfig) *RecentSessionFinder {
	finder := &RecentSessionFinder{
		sources:  sources,
		listers:  make(map[Harness]RecentSessionLister, len(sources)),
		locators: make(map[Harness]SessionLocator, len(sources)),
	}
	for harness, source := range sources {
		factory, ok := adapters[harness]
		if !ok || !source.Enabled {
			continue
		}
		// No project identity is derived here, so the salt is not needed.
		adapter := factory(fs, git, salt.Salt{})
		if lister, ok := adapter.(RecentSessionLister); ok {
			finder.listers[harness] = lister
		}
		if locator, ok := adapter.(SessionLocator); ok {
			finder.locators[harness] = locator
		}
	}
	return finder
}

// recentKey is one session's identity across harnesses.
type recentKey struct {
	harness Harness
	id      SessionID
}

// MainSession finds the session a harness names by id. When a session started
// it, the main session at the top is returned instead. It reports false when the
// harness is not enabled or none of its sources holds the id.
func (f *RecentSessionFinder) MainSession(ctx context.Context, harness Harness, id SessionID) (RecentSession, bool) {
	current, ok := f.locate(ctx, harness, id)
	if !ok {
		return RecentSession{}, false
	}
	seen := map[SessionID]bool{current.ID: true}
	for current.Parent != "" && !seen[current.Parent] {
		parent, ok := f.locate(ctx, harness, current.Parent)
		if !ok {
			// The parent's source is gone. The session that was named is the
			// closest one that can still be opened.
			break
		}
		if parent.Activity.Before(current.Activity) {
			parent.Activity = current.Activity
		}
		current = parent
		seen[current.ID] = true
	}
	return current, true
}

// locate finds one described session by id. The by-name lookup answers for most
// harnesses. A format that keeps the id inside the file, or a lookup that covers
// recent days only, is answered from the list.
func (f *RecentSessionFinder) locate(ctx context.Context, harness Harness, id SessionID) (RecentSession, bool) {
	lister, ok := f.listers[harness]
	if !ok {
		return RecentSession{}, false
	}
	source := f.sources[harness]
	if locator, ok := f.locators[harness]; ok {
		lookup, _ := locator.LookupSessionSources(ctx, source, id)
		var newest RecentSession
		for _, path := range lookup.Sources {
			session := RecentSession{Harness: harness, ID: id, Path: path, Activity: modTimeOf(path)}
			if described, ok := lister.DescribeRecentSession(ctx, session); ok && (!newest.Described || described.Activity.After(newest.Activity)) {
				newest = described
			}
		}
		if newest.Described {
			return newest, true
		}
	}
	sessions, _ := lister.ListRecentSessions(ctx, source, nil)
	sortNewestFirst(sessions)
	for _, session := range sessions {
		if ctx.Err() != nil {
			return RecentSession{}, false
		}
		if session.ID != "" && session.ID != id {
			continue
		}
		if described, ok := describeRecent(ctx, lister, session); ok && described.ID == id {
			return described, true
		}
	}
	return RecentSession{}, false
}

// NewestInFolder finds the main session with the newest activity whose working
// folder is folder. When there is none, it finds the newest one in the same Git
// repository, its worktrees included. It searches every enabled harness, and a
// subagent's activity counts for the main session above it.
//
// It reports false when no harness holds such a session. The error then names
// each harness that could not be read, and is nil when all of them were.
func (f *RecentSessionFinder) NewestInFolder(ctx context.Context, folder string) (RecentSession, bool, error) {
	scope := newFolderScope(ctx, folder)
	var candidates []RecentSession
	var unread []error
	for _, harness := range f.harnesses() {
		sessions, err := f.listers[harness].ListRecentSessions(ctx, f.sources[harness], scope.near)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return RecentSession{}, false, ctxErr
		}
		if err != nil {
			unread = append(unread, fmt.Errorf("%s could not be read: %w", harness, err))
		}
		candidates = append(candidates, sessions...)
	}
	sortNewestFirst(candidates)
	byID := make(map[recentKey]RecentSession, len(candidates))
	for _, candidate := range candidates {
		key := recentKey{candidate.Harness, candidate.ID}
		if _, newer := byID[key]; candidate.ID != "" && !newer {
			byID[key] = candidate
		}
	}

	var inRepository RecentSession
	for index, candidate := range candidates {
		if index%recentDescribeBatch == 0 {
			f.describeAhead(ctx, candidates[index:min(index+recentDescribeBatch, len(candidates))])
			candidate = candidates[index]
		}
		if err := ctx.Err(); err != nil {
			return RecentSession{}, false, err
		}
		main, ok := f.mainOf(ctx, candidate, byID)
		if !ok {
			continue
		}
		switch scope.match(main.Folder) {
		case folderMatchSame:
			return main, true, nil
		case folderMatchRepository:
			if !inRepository.Described {
				inRepository = main
			}
		}
	}
	if inRepository.Described {
		return inRepository, true, nil
	}
	return RecentSession{}, false, errors.Join(unread...)
}

// recentDescribeBatch is how many headers are read at once. The session wanted is
// mostly among the newest, so a small batch keeps the early stop worth having.
const recentDescribeBatch = 64

// describeAhead reads the headers of the next candidates in parallel and
// replaces each candidate that names a session. One it cannot describe stays as
// listed, and mainOf reads it again to refuse it.
func (f *RecentSessionFinder) describeAhead(ctx context.Context, candidates []RecentSession) {
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(runtime.NumCPU(), len(candidates)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				index := int(next.Add(1)) - 1
				if index >= len(candidates) || ctx.Err() != nil {
					return
				}
				if described, ok := describeRecent(ctx, f.listers[candidates[index].Harness], candidates[index]); ok {
					candidates[index] = described
				}
			}
		}()
	}
	workers.Wait()
}

// mainOf describes a listed session and climbs to the main session above it. It
// reports false for a source that names no session, and for a session whose
// parent is not listed: a subagent alone is not a main session. A described
// session replaces its listed one in byID, so no header is read twice.
func (f *RecentSessionFinder) mainOf(ctx context.Context, session RecentSession, byID map[recentKey]RecentSession) (RecentSession, bool) {
	seen := make(map[SessionID]bool, 1)
	for {
		described, ok := describeRecent(ctx, f.listers[session.Harness], session)
		if !ok || seen[described.ID] {
			return RecentSession{}, false
		}
		byID[recentKey{described.Harness, described.ID}] = described
		seen[described.ID] = true
		if described.Parent == "" {
			return described, true
		}
		if session, ok = byID[recentKey{described.Harness, described.Parent}]; !ok {
			return RecentSession{}, false
		}
	}
}

func describeRecent(ctx context.Context, lister RecentSessionLister, session RecentSession) (RecentSession, bool) {
	if session.Described {
		return session, true
	}
	return lister.DescribeRecentSession(ctx, session)
}

func (f *RecentSessionFinder) harnesses() []Harness {
	harnesses := make([]Harness, 0, len(f.listers))
	for harness := range f.listers {
		harnesses = append(harnesses, harness)
	}
	slices.Sort(harnesses)
	return harnesses
}

// sortNewestFirst orders by activity. Equal times keep one fixed order, so two
// runs over the same sources choose the same session.
func sortNewestFirst(sessions []RecentSession) {
	slices.SortFunc(sessions, func(a, b RecentSession) int {
		if order := b.Activity.Compare(a.Activity); order != 0 {
			return order
		}
		if order := strings.Compare(string(a.Harness), string(b.Harness)); order != 0 {
			return order
		}
		if order := strings.Compare(string(a.Path), string(b.Path)); order != 0 {
			return order
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
}

func modTimeOf(path ResolvedPath) time.Time {
	info, err := os.Stat(path.String())
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// folderMatch is how a session's working folder relates to the caller's.
type folderMatch uint8

const (
	folderMatchNone folderMatch = iota
	folderMatchRepository
	folderMatchSame
)

// folderScope answers how other folders relate to one folder. It asks Git once,
// for the repository's worktrees. Every later answer reads directories only, and
// each distinct folder is answered once.
type folderScope struct {
	here     string
	hereInfo os.FileInfo
	roots    map[string]bool
	answers  map[string]folderMatch
}

func newFolderScope(ctx context.Context, folder string) *folderScope {
	physical, _ := physicalFolder(folder)
	scope := &folderScope{here: physical, roots: make(map[string]bool), answers: make(map[string]folderMatch)}
	scope.hereInfo, _ = os.Stat(physical)
	// A folder outside every repository has no worktrees, and only the folder
	// itself can match.
	worktrees, _ := listWorktrees(ctx, folder)
	// Git lists a submodule's own directory under its superproject's metadata,
	// so the top level the caller stands in is added by name.
	if top, err := runGit(ctx, "git", "-C", folder, "rev-parse", "--show-toplevel"); err == nil && top != "" {
		worktrees = append(worktrees, top)
	}
	for _, worktree := range worktrees {
		root, _ := physicalFolder(filepath.FromSlash(worktree))
		scope.roots[root] = true
	}
	return scope
}

func (s *folderScope) near(folder string) bool { return s.match(folder) != folderMatchNone }

func (s *folderScope) match(folder string) folderMatch {
	if folder == "" {
		return folderMatchNone
	}
	if answer, ok := s.answers[folder]; ok {
		return answer
	}
	answer := s.compare(folder)
	s.answers[folder] = answer
	return answer
}

func (s *folderScope) compare(folder string) folderMatch {
	physical, existing := physicalFolder(folder)
	if physical == s.here {
		return folderMatchSame
	}
	// One folder has more than one spelling on a disk that ignores case.
	if info, err := os.Stat(physical); err == nil && s.hereInfo != nil && os.SameFile(info, s.hereInfo) {
		return folderMatchSame
	}
	if s.roots[physical] {
		return folderMatchRepository
	}
	// The closest directory above that starts a repository decides. A path
	// prefix cannot: a repository can hold clones of other repositories.
	for dir := existing; ; dir = filepath.Dir(dir) {
		if s.roots[dir] {
			return folderMatchRepository
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return folderMatchNone
		}
		if filepath.Dir(dir) == dir {
			return folderMatchNone
		}
	}
}

// physicalFolder resolves the symlinks of a folder that may no longer exist. It
// returns the folder with every existing part resolved, and the closest existing
// directory at or above it.
func physicalFolder(folder string) (physical, existing string) {
	clean := filepath.Clean(folder)
	missing := ""
	for dir := clean; ; dir = filepath.Dir(dir) {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, missing), resolved
		}
		if filepath.Dir(dir) == dir {
			return clean, dir
		}
		missing = filepath.Join(filepath.Base(dir), missing)
	}
}
