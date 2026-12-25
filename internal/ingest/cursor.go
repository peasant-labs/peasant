package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/schema"
)

const (
	cursorAgentTranscriptsDir = "agent-transcripts"
	// cursorAncestorProbeKind is this adapter's one declared ancestor-probe
	// kind: one stat of the parent's exact file, derived from the child's own
	// path, and never a directory read.
	cursorAncestorProbeKind = ProbePath
)

// CursorAdapter discovers and extracts metadata from Cursor agent JSONL transcripts.
type CursorAdapter struct {
	discoveryProgressAttachment
	fs   FileSystem
	git  GitResolver
	salt salt.Salt
}

var _ SourceAdapter = (*CursorAdapter)(nil)
var _ DiscoveryProgressReporting = (*CursorAdapter)(nil)
var _ SessionLocator = (*CursorAdapter)(nil)

// NewCursorAdapter creates a CursorAdapter with injected dependencies.
func NewCursorAdapter(fs FileSystem, git GitResolver, s salt.Salt) *CursorAdapter {
	return &CursorAdapter{fs: fs, git: git, salt: s}
}

func (a *CursorAdapter) Harness() Harness {
	return HarnessCursor
}

type cursorJSONLLine struct {
	Type       string          `json:"type"`
	Status     string          `json:"status"`
	Error      *string         `json:"error"`
	Role       string          `json:"role"`
	UUID       string          `json:"uuid"`
	ParentUUID string          `json:"parentUuid"`
	Timestamp  json.RawMessage `json:"timestamp"`
	StopReason string          `json:"stop_reason"`
	Message    struct {
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage,omitempty"`
	} `json:"message"`
	Content json.RawMessage `json:"content"`
}

func (line cursorJSONLLine) content() json.RawMessage {
	if len(line.Message.Content) > 0 {
		return line.Message.Content
	}
	return line.Content
}

type cursorContentBlock struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	ToolName  string          `json:"tool_name"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Content   json.RawMessage `json:"content"`
	Input     json.RawMessage `json:"input"`
	IsError   bool            `json:"is_error"`
}

// cursorSourcePath is one native Cursor session file read from its path
// layout:
//
//	{root}/{workspace}/agent-transcripts/{id}/{id}.jsonl
//	{root}/{workspace}/agent-transcripts/{parent}/subagents/{id}.jsonl
//
// The path alone names the session, its workspace, its project root and, for a
// subagent, its parent, so one parser serves the walk, the by-name lookup and
// the derived ancestor probe.
type cursorSourcePath struct {
	Root      string
	Workspace string
	ID        SessionID
	ParentID  SessionID // empty for a root session
}

// parseCursorSourcePath reads a Cursor transcript path without touching the
// filesystem. It returns false for a path outside the two known layouts, so a
// caller never guesses that an unrelated file holds a session.
func parseCursorSourcePath(path string) (cursorSourcePath, bool) {
	clean := filepath.Clean(path)
	ext := defaults.ExtJSONL.String()
	base := filepath.Base(clean)
	if !strings.HasSuffix(base, ext) {
		return cursorSourcePath{}, false
	}
	id, err := NewSessionID(strings.TrimSuffix(base, ext))
	if err != nil {
		return cursorSourcePath{}, false
	}
	dir := filepath.Dir(clean)

	// Subagent session: {parent}/subagents/{id}.jsonl under agent-transcripts.
	if filepath.Base(dir) == defaults.DirSubagents.String() {
		parentDir := filepath.Dir(dir)
		transcriptsDir := filepath.Dir(parentDir)
		if filepath.Base(transcriptsDir) != cursorAgentTranscriptsDir {
			return cursorSourcePath{}, false
		}
		parentID, err := NewSessionID(filepath.Base(parentDir))
		if err != nil {
			return cursorSourcePath{}, false
		}
		workspaceDir := filepath.Dir(transcriptsDir)
		return cursorSourcePath{
			Root:      filepath.Dir(workspaceDir),
			Workspace: filepath.Base(workspaceDir),
			ID:        id,
			ParentID:  parentID,
		}, true
	}

	// Root session: {id}/{id}.jsonl under agent-transcripts.
	if filepath.Base(dir) != string(id) {
		return cursorSourcePath{}, false
	}
	transcriptsDir := filepath.Dir(dir)
	if filepath.Base(transcriptsDir) != cursorAgentTranscriptsDir {
		return cursorSourcePath{}, false
	}
	workspaceDir := filepath.Dir(transcriptsDir)
	return cursorSourcePath{
		Root:      filepath.Dir(workspaceDir),
		Workspace: filepath.Base(workspaceDir),
		ID:        id,
	}, true
}

// cursorSource is one native Cursor session file the enumeration found, before
// the shared build reads it.
type cursorSource struct {
	root      ResolvedPath
	workspace string
	id        SessionID
	path      string
	parent    *SessionID
	// info is the stat a caller already observed, so the build never stats one
	// path twice when the caller needed the result first.
	info os.FileInfo
}

// Discover walks configured Cursor IDE project roots looking for transcripts.
// With the default source root ~/.cursor/projects, Cursor IDE stores transcripts at:
//
//	~/.cursor/projects/{workspace}/agent-transcripts/{sessionId}/{sessionId}.jsonl
//	~/.cursor/projects/{workspace}/agent-transcripts/{parentId}/subagents/{sessionId}.jsonl
//
// It enumerates by walking each root and hands every file it finds to the same
// build DiscoverSessionAt uses, so the two paths cannot describe one session
// two ways.
func (a *CursorAdapter) Discover(ctx context.Context, cfg SourceConfig) ([]DiscoveredSession, error) {
	var sessions []DiscoveredSession
	groups := make([][]cursorSource, 0, len(cfg.Paths))
	total := 0
	for _, basePath := range cfg.Paths {
		sources, err := a.enumerateCursorRoot(ctx, basePath)
		if err != nil {
			return nil, err
		}
		groups = append(groups, sources)
		total += len(sources)
	}
	discoveryTotal(a.progress, HarnessCursor, total)
	for _, sources := range groups {
		built, _ := a.buildCursorSessions(sources, a.progress)
		sessions = append(sessions, built...)
	}
	return sessions, nil
}

// enumerateCursorRoot walks one configured root and returns the native Cursor
// session files it holds. It reads names only; the shared build reads each one.
// Roots precede their subagents in the result, so the build links a subagent to
// its root without reordering the walk.
func (a *CursorAdapter) enumerateCursorRoot(ctx context.Context, root ResolvedPath) ([]cursorSource, error) {
	var roots, subagents []cursorSource
	rootText := string(root)
	walkErr := a.fs.WalkDir(rootText, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, defaults.ExtJSONL.String()) {
			return nil
		}
		parsed, ok := parseCursorSourcePath(path)
		if !ok || parsed.Root != rootText {
			return nil
		}
		source := cursorSource{root: root, workspace: parsed.Workspace, id: parsed.ID, path: path}
		if parsed.ParentID != "" {
			parent := parsed.ParentID
			source.parent = &parent
			subagents = append(subagents, source)
			return nil
		}
		roots = append(roots, source)
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("cursor discover: walk %q: %w", rootText, walkErr)
	}
	return append(roots, subagents...), nil
}

// LookupSessionSources finds the transcript paths that can hold id BY NAME. It
// tries the two known layouts under each configured root and never walks a
// workspace: one directory read names the workspaces, one names the session
// directories, and one stat per candidate confirms the file.
//
// A failed search is recorded ONCE, by the core: on a returned error the core
// appends the SearchFailed entry and carries the miss, so this method never
// appends one itself. It returns the entries it gathered for the roots it
// completed, so the miss still names where else the id was searched. Every
// adapter's lookup obeys the same convention.
func (a *CursorAdapter) LookupSessionSources(ctx context.Context, cfg SourceConfig, id SessionID) (SourceLookup, error) {
	if err := ctx.Err(); err != nil {
		return SourceLookup{}, err
	}
	if _, err := NewSessionID(string(id)); err != nil {
		return SourceLookup{}, fmt.Errorf("ingest: CursorAdapter.LookupSessionSources was given %q, which is not a session id; no Cursor source can be searched under a name no session can hold; where: ingest.CursorAdapter.LookupSessionSources in internal/ingest/cursor.go; when: locating a named session by name; impact: no Cursor source is searched; fix: pass the session id the user named: %w", id, err)
	}
	ext := defaults.ExtJSONL.String()
	var lookup SourceLookup
	listed := make(map[ResolvedPath]struct{}, len(cfg.Paths))
	for _, basePath := range cfg.Paths {
		if _, duplicate := listed[basePath]; duplicate {
			// One root named twice would claim the same transcript twice, read
			// downstream as a duplicate session, and report the same search
			// twice.
			continue
		}
		listed[basePath] = struct{}{}
		if err := ctx.Err(); err != nil {
			return lookup, err
		}
		root := string(basePath)
		searched := SearchedSource{Harness: HarnessCursor, Method: SearchNamePattern, Location: cursorSearchLocation(basePath, id)}
		workspaces, err := a.fs.ReadDir(root)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				lookup.Searched = append(lookup.Searched, searched)
				continue
			}
			return lookup, cursorLookupFailure(id, "list", root, err)
		}

		transcriptDirs := make([]string, 0, len(workspaces))
		for _, workspace := range workspaces {
			if !workspace.IsDir() {
				continue
			}
			dir := filepath.Join(root, workspace.Name(), cursorAgentTranscriptsDir)
			transcriptDirs = append(transcriptDirs, dir)
			candidate := filepath.Join(dir, string(id), string(id)+ext)
			hit, err := a.cursorSourceExists(candidate)
			if err != nil {
				return lookup, cursorLookupFailure(id, "stat", candidate, err)
			}
			if hit {
				resolved, err := NewResolvedPath(candidate)
				if err != nil {
					return lookup, cursorLookupFailure(id, "resolve", candidate, err)
				}
				lookup.Sources = append(lookup.Sources, resolved)
			}
		}
		for _, dir := range transcriptDirs {
			sessions, err := a.fs.ReadDir(dir)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return lookup, cursorLookupFailure(id, "list", dir, err)
			}
			for _, session := range sessions {
				if !session.IsDir() {
					continue
				}
				candidate := filepath.Join(dir, session.Name(), defaults.DirSubagents.String(), string(id)+ext)
				hit, err := a.cursorSourceExists(candidate)
				if err != nil {
					return lookup, cursorLookupFailure(id, "stat", candidate, err)
				}
				if hit {
					resolved, err := NewResolvedPath(candidate)
					if err != nil {
						return lookup, cursorLookupFailure(id, "resolve", candidate, err)
					}
					lookup.Sources = append(lookup.Sources, resolved)
				}
			}
		}
		lookup.Searched = append(lookup.Searched, searched)
	}
	return lookup, nil
}

// cursorSearchLocation is the pattern one configured root was searched with,
// for the miss error's searched block: the two transcript shapes the lookup
// enumerates, a root session and a subagent, in one pattern. The block composes
// one line per source from this value alone, so it carries no resolved folder or
// file that happens to exist.
func cursorSearchLocation(root ResolvedPath, id SessionID) string {
	name := string(id)
	sep := string(filepath.Separator)
	return filepath.Join(
		cursorDisplayPath(string(root)),
		"*",
		cursorAgentTranscriptsDir,
		"{"+name+sep+name+",*"+sep+defaults.DirSubagents.String()+sep+name+"}"+defaults.ExtJSONL.String(),
	)
}

// cursorLookupFailure is the one statement of "the by-name lookup could not
// cover this source". The core records the failure from the returned error, and
// the detail says why the id cannot be reported absent from this source.
func cursorLookupFailure(id SessionID, action, path string, err error) error {
	return fmt.Errorf("ingest: the Cursor lookup for session %s could not %s %q; the search stopped before this source was fully covered, so the id cannot be reported absent from it; where: ingest.CursorAdapter.LookupSessionSources in internal/ingest/cursor.go; when: locating the named session by name; impact: this source was not fully searched, and the miss text names the failure; fix: make the path readable and retry: %w", id, action, path, err)
}

// cursorSourceExists reports whether path is a readable file. A missing path is
// not a failure: it is simply not a hit.
func (a *CursorAdapter) cursorSourceExists(path string) (bool, error) {
	info, err := a.fs.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return !info.IsDir(), nil
}

// DiscoverSessionAt builds the members for one located Cursor source. It reads
// the source, the subagents its layout names, and the stored children the core
// passed in; it never writes, so a refused run has nothing to undo. A stored
// child that cannot be read comes back with no source and its reason rather
// than being dropped.
//
// The role and the outcome of every member are the core's: only the core knows
// whether a member was requested, related-only, or an ancestor, so the adapter
// leaves both at their zero value.
func (a *CursorAdapter) DiscoverSessionAt(ctx context.Context, cfg SourceConfig, at LocatedSource) (LocatedBuild, error) {
	if err := ctx.Err(); err != nil {
		return LocatedBuild{}, err
	}
	if at.ID == "" {
		return LocatedBuild{}, fmt.Errorf("ingest: CursorAdapter.DiscoverSessionAt was given a located source with no session id at %q; a located source must name the session it holds so the member can be matched to its store row; where: ingest.CursorAdapter.DiscoverSessionAt in internal/ingest/cursor.go; when: building a located source; impact: nothing was read and no member was built; fix: pass the id the store or the lookup resolved", at.Path)
	}
	parsed, ok := parseCursorSourcePath(at.Path.String())
	if !ok || parsed.ID != at.ID {
		return LocatedBuild{}, cursorSourceGoneError(at.Path, at.ID, "the path is outside Cursor's two transcript layouts or names another session id")
	}
	root, ok := cursorEnumeratedRoot(cfg, parsed.Root)
	if !ok {
		return LocatedBuild{}, fmt.Errorf("ingest: the located Cursor path %q lies outside every configured Cursor source root; a Cursor workspace sits directly below its configured root, so a source no root contains would carry an OriginalRoot no full walk gives it; where: ingest.CursorAdapter.DiscoverSessionAt in internal/ingest/cursor.go; when: resolving the source root of the located path; impact: nothing was read and no member was built; fix: restore the transcript under a configured Cursor source path, or add the path's root to the configured source paths", at.Path)
	}
	info, err := a.fs.Stat(at.Path.String())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return LocatedBuild{}, cursorSourceGoneError(at.Path, at.ID, "the file no longer exists")
		}
		return LocatedBuild{}, fmt.Errorf("ingest: the Cursor transcript %q for session %s could not be read; the path exists but its state cannot be observed, so the member cannot be built from it; where: ingest.CursorAdapter.DiscoverSessionAt in internal/ingest/cursor.go; when: re-reading the path a previous discovery recorded; impact: no member was built from this path, and the core records the read failure; fix: make the file readable and retry: %w", at.Path, at.ID, err)
	}
	if info.IsDir() {
		return LocatedBuild{}, cursorSourceGoneError(at.Path, at.ID, "the path is a directory, not a transcript file")
	}
	source := cursorSource{root: root, workspace: parsed.Workspace, id: at.ID, path: at.Path.String(), info: info}
	if parsed.ParentID != "" {
		parent := parsed.ParentID
		source.parent = &parent
	}
	sources := []cursorSource{source}
	children, err := a.enumerateCursorSubagents(root, parsed.Workspace, at.ID)
	if err != nil {
		return LocatedBuild{}, err
	}
	sources = append(sources, children...)
	unreadable := a.appendCursorStoredChildren(&sources, cfg, at)
	sessions, built := a.buildCursorSessions(sources, nil)
	members := make([]LocatedMember, 0, len(sources)+len(unreadable))
	for index, enumerated := range sources {
		builtIndex := built[index]
		if builtIndex < 0 {
			continue
		}
		member := LocatedMember{ID: enumerated.id, Harness: HarnessCursor, Source: &sessions[builtIndex]}
		if enumerated.id == at.ID && at.Stored.Parent == nil {
			member.ParentProbe = cursorAncestorProbe(parsed)
		}
		members = append(members, member)
	}
	members = append(members, unreadable...)
	return LocatedBuild{Members: members, Deferred: NoDeferredWrites{}}, nil
}

// cursorSourceGoneError is the one statement of "this recorded path no longer
// holds the session it was recorded for". It wraps ErrSourceGone, so the core
// takes the by-name lookup path for the id.
func cursorSourceGoneError(path ResolvedPath, id SessionID, because string) error {
	return fmt.Errorf("ingest: the located Cursor path %q no longer holds session %s because %s; a Cursor transcript is named by the session id it holds, so this path is not that session's source; where: ingest.CursorAdapter.DiscoverSessionAt in internal/ingest/cursor.go; when: re-reading the path a previous discovery recorded; impact: no member was built from this path; fix: let the by-name lookup find the source the session is in now: %w", path, id, because, ErrSourceGone)
}

// cursorEnumeratedRoot returns the configured source root a located path hangs
// from. A Cursor workspace sits directly below its configured root, so the root
// the path layout names must be configured exactly; that is the only shape a
// full walk admits, and therefore the only OriginalRoot it would record.
func cursorEnumeratedRoot(cfg SourceConfig, parsedRoot string) (ResolvedPath, bool) {
	for _, configured := range cfg.Paths {
		if string(configured) == parsedRoot {
			return configured, true
		}
	}
	return "", false
}

// enumerateCursorSubagents reads the subagents directory a located session's
// own id names, so a subagent of a subagent is built as the walk builds it. A
// missing directory is no children, not a failure; every other read error is
// returned so the core can name it.
func (a *CursorAdapter) enumerateCursorSubagents(root ResolvedPath, workspace string, parent SessionID) ([]cursorSource, error) {
	dir := filepath.Join(string(root), workspace, cursorAgentTranscriptsDir, string(parent), defaults.DirSubagents.String())
	entries, err := a.fs.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("ingest: the Cursor subagents directory %q for session %s could not be listed; a directory that cannot be read may hold child transcripts, so the build cannot claim this session has none; where: ingest.CursorAdapter.DiscoverSessionAt in internal/ingest/cursor.go; when: enumerating a located source's layout relatives; impact: nothing was built for this located source; fix: make the directory readable and retry: %w", dir, parent, err)
	}
	ext := defaults.ExtJSONL.String()
	sources := make([]cursorSource, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ext) {
			continue
		}
		id, err := NewSessionID(strings.TrimSuffix(entry.Name(), ext))
		if err != nil {
			continue
		}
		parentID := parent
		sources = append(sources, cursorSource{
			root:      root,
			workspace: workspace,
			id:        id,
			path:      filepath.Join(dir, entry.Name()),
			parent:    &parentID,
		})
	}
	return sources, nil
}

// appendCursorStoredChildren adds the stored children the build must re-read.
// A child whose file is gone, belongs to another harness, or cannot be observed
// comes back as a member with no source and its reason, because the store still
// records it and the run's upkeep set must see it.
func (a *CursorAdapter) appendCursorStoredChildren(sources *[]cursorSource, cfg SourceConfig, at LocatedSource) []LocatedMember {
	seen := make(map[SessionID]struct{}, len(*sources))
	for _, source := range *sources {
		seen[source.id] = struct{}{}
	}
	var unreadable []LocatedMember
	for _, child := range at.Stored.Children {
		if _, duplicate := seen[child.ID]; duplicate {
			continue
		}
		seen[child.ID] = struct{}{}
		member, source, ok := a.buildCursorStoredChild(cfg, child)
		if ok {
			*sources = append(*sources, source)
			continue
		}
		unreadable = append(unreadable, member)
	}
	return unreadable
}

// buildCursorStoredChild resolves one stored child either to a source the
// shared build reads or to an unreadable member that names why. A readable
// child is built from its path, exactly as the full walk builds it, so its
// OriginalRoot, title and parent come from the source and not from the store's
// link.
func (a *CursorAdapter) buildCursorStoredChild(cfg SourceConfig, child StoredSessionSource) (LocatedMember, cursorSource, bool) {
	member := LocatedMember{ID: child.ID, Harness: child.Harness}
	if child.Harness != HarnessCursor {
		// Another harness owns this source, or none was recorded. That is the
		// cross-harness read failure UnreadableSourceFailed states; the source is
		// not gone.
		member.Unreadable = UnreadableSourceFailed
		if child.Harness == "" {
			member.Detail = "the store records no harness for this child, so the cursor adapter cannot attribute its source"
		} else {
			member.Detail = "a " + string(child.Harness) + " source cannot be read by the cursor adapter"
		}
		return member, cursorSource{}, false
	}
	parsed, ok := parseCursorSourcePath(child.Path.String())
	if !ok || parsed.ID != child.ID {
		member.Unreadable = UnreadableSourceGone
		return member, cursorSource{}, false
	}
	root, ok := cursorEnumeratedRoot(cfg, parsed.Root)
	if !ok {
		member.Unreadable = UnreadableSourceFailed
		member.Detail = "the recorded path is outside every configured Cursor source root"
		return member, cursorSource{}, false
	}
	info, err := a.fs.Stat(child.Path.String())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			member.Unreadable = UnreadableSourceGone
			return member, cursorSource{}, false
		}
		member.Unreadable = UnreadableSourceFailed
		member.Detail = firstLine(err.Error())
		return member, cursorSource{}, false
	}
	if info.IsDir() {
		member.Unreadable = UnreadableSourceFailed
		member.Detail = "the recorded path is a directory, not a Cursor transcript file"
		return member, cursorSource{}, false
	}
	source := cursorSource{root: root, workspace: parsed.Workspace, id: child.ID, path: child.Path.String(), info: info}
	if parsed.ParentID != "" {
		parent := parsed.ParentID
		source.parent = &parent
	}
	return LocatedMember{}, source, true
}

// cursorAncestorProbe derives one unstored parent's exact source file from the
// child's own path. It is a pure value: no stat, no directory read.
func cursorAncestorProbe(parsed cursorSourcePath) *AncestorProbe {
	if parsed.ParentID == "" {
		return nil
	}
	parentPath := filepath.Join(parsed.Root, parsed.Workspace, cursorAgentTranscriptsDir, string(parsed.ParentID), string(parsed.ParentID)+defaults.ExtJSONL.String())
	path, err := NewResolvedPath(parentPath)
	if err != nil {
		return nil
	}
	return &AncestorProbe{Kind: cursorAncestorProbeKind, Harness: HarnessCursor, Path: path}
}

// buildCursorSessions is the one construction path for Discover and
// DiscoverSessionAt. It builds a session per source in source order and links
// each subagent's path onto its root's SubagentPaths, so a walk and a located
// source cannot describe the same session two ways. built[i] is the index in
// the returned sessions for sources[i], or -1 when the file was gone by the
// time the build read it.
func (a *CursorAdapter) buildCursorSessions(sources []cursorSource, progress DiscoveryProgress) ([]DiscoveredSession, []int) {
	built := make([]int, len(sources))
	rootIndex := make(map[SessionID]int, len(sources))
	sessions := make([]DiscoveredSession, 0, len(sources))
	for index, source := range sources {
		if index > 0 {
			discoveryAdvance(progress, HarnessCursor)
		}
		built[index] = -1
		session, ok := a.buildCursorSession(source)
		if !ok {
			continue
		}
		built[index] = len(sessions)
		sessions = append(sessions, session)
		if source.parent == nil {
			rootIndex[source.id] = len(sessions) - 1
		}
	}
	if len(sources) > 0 {
		discoveryAdvance(progress, HarnessCursor)
	}
	for index := range sessions {
		if sessions[index].ParentUUID == nil {
			continue
		}
		if root, ok := rootIndex[*sessions[index].ParentUUID]; ok {
			sessions[root].SubagentPaths = append(sessions[root].SubagentPaths, sessions[index].SourcePath)
		}
	}
	return sessions, built
}

// buildCursorSession constructs one discovered session. A root reads its cheap
// title hint; a subagent carries its parent instead, exactly as a full walk
// records them.
func (a *CursorAdapter) buildCursorSession(source cursorSource) (DiscoveredSession, bool) {
	info := source.info
	if info == nil {
		observed, err := a.fs.Stat(source.path)
		if err != nil {
			return DiscoveredSession{}, false
		}
		info = observed
	}
	resolved, err := NewResolvedPath(source.path)
	if err != nil {
		return DiscoveredSession{}, false
	}
	projectDir, projectName := a.decodeCursorWorkspace(string(source.root), source.workspace)
	session := DiscoveredSession{
		SessionID:     source.id,
		Harness:       HarnessCursor,
		SourcePath:    resolved,
		SourceFormat:  SourceFormatJSONL,
		OriginalRoot:  source.root,
		SubagentPaths: []ResolvedPath{},
		DebugPaths:    []ResolvedPath{},
		ModTime:       info.ModTime(),
		ProjectName:   projectName,
		CWD:           projectDir,
	}
	if source.parent != nil {
		parent := *source.parent
		session.ParentUUID = &parent
	} else {
		session.Title = a.extractCursorHints(source.path).title
	}
	return session, true
}

// cursorDisplayPath shortens a path under the user's home for a rendered
// searched location. It never holds transcript text.
func cursorDisplayPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+string(filepath.Separator)) {
		return "~" + path[len(home):]
	}
	return path
}

type cursorSessionHints struct {
	title string
}

func (a *CursorAdapter) extractCursorHints(path string) cursorSessionHints {
	data, err := a.fs.ReadFile(path)
	if err != nil {
		return cursorSessionHints{}
	}
	scanner := newJSONLRecordScanner(data, defaults.MaxJSONLRecordBytes)
	for i := 0; i < 10 && scanner.Scan(); i++ {
		var line cursorJSONLLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			continue
		}
		if cursorLineRole(line) == RoleUser {
			if text := extractCursorText(line.content()); text != "" {
				return cursorSessionHints{title: simpleTitle(text, defaults.HarnessCursor)}
			}
		}
	}
	return cursorSessionHints{}
}

// ExtractMetadata reads the Cursor JSONL transcript and builds UnifiedMetadata.
func (a *CursorAdapter) ExtractMetadata(ctx context.Context, session DiscoveredSession) (*UnifiedMetadata, error) {
	data, err := a.fs.ReadFile(string(session.SourcePath))
	if err != nil {
		return nil, fmt.Errorf("cursor: read session %s: %w", session.SessionID, err)
	}

	meta := NewUnifiedMetadata()
	meta.SessionID = session.SessionID
	meta.ParentUUID = session.ParentUUID
	meta.ModelHarness = HarnessCursor
	meta.Source = SourceInfo{
		FilePath: string(session.SourcePath),
		Format:   SourceFormatJSONL,
	}

	startMs, endMs := parseCursorTranscriptMetadata(data, &meta)
	if startMs == 0 {
		if !session.CreatedAt.IsZero() {
			startMs = session.CreatedAt.UnixMilli()
		} else if !session.ModTime.IsZero() {
			startMs = session.ModTime.UnixMilli()
		}
	}
	if endMs == 0 && !session.ModTime.IsZero() {
		endMs = session.ModTime.UnixMilli()
	}
	if endMs < startMs {
		endMs = startMs
	}
	ingested := time.Now().UnixMilli()
	meta.Timestamp = TimestampInfo{
		Start:    startMs,
		End:      endMs,
		Ingested: &ingested,
	}
	if startMs > 0 && endMs >= startMs {
		meta.Stats.DurationMs = endMs - startMs
	}
	meta.Stats.SubagentCount = len(session.SubagentPaths)
	for _, sp := range session.SubagentPaths {
		subIDStr := strings.TrimSuffix(filepath.Base(string(sp)), defaults.ExtJSONL.String())
		subSID, err := NewSessionID(subIDStr)
		if err != nil {
			continue
		}
		meta.Subagents = append(meta.Subagents, SubagentRef{
			SessionID:  subSID,
			ParentUUID: session.SessionID,
		})
	}

	a.enrichCursorProject(ctx, &meta, session, session.CWD)
	return &meta, nil
}

func parseCursorTranscriptMetadata(data []byte, meta *UnifiedMetadata) (int64, int64) {
	var (
		firstTimestamp json.RawMessage
		lastTimestamp  json.RawMessage
		turnCount      int
		toolCount      int
		tokensIn       int
		tokensOut      int
	)

	scanner := newJSONLRecordScanner(data, defaults.MaxJSONLRecordBytes)
	for scanner.Scan() {
		// The reader is the one source of the line number, so a diagnostic after
		// a record the reader passed over still names the physical line.
		lineNum := scanner.Line()
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var line cursorJSONLLine
		if err := json.Unmarshal(raw, &line); err != nil {
			meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
				ErrorType:   "parse_error",
				Location:    fmt.Sprintf("line %d", lineNum),
				Message:     fmt.Sprintf("failed to parse Cursor JSONL line: %v", err),
				Remediation: "Check the transcript file for corruption or truncation at the indicated line.",
			})
			continue
		}
		if len(line.Timestamp) > 0 && string(line.Timestamp) != "null" {
			if len(firstTimestamp) == 0 {
				firstTimestamp = append(json.RawMessage(nil), line.Timestamp...)
			}
			lastTimestamp = append(json.RawMessage(nil), line.Timestamp...)
		}
		role := cursorLineRole(line)
		if role == RoleUser || role == RoleAssistant {
			turnCount++
		}
		for _, block := range parseCursorContentBlocks(line.content()) {
			if block.Type == "tool_use" {
				toolCount++
			}
		}
		if meta.Model == "" && line.Message.Model != "" {
			if mid, err := NewModelID(line.Message.Model); err == nil {
				meta.Model = mid
			}
		}
		if line.Message.Usage != nil {
			tokensIn += line.Message.Usage.InputTokens
			tokensOut += line.Message.Usage.OutputTokens
		}
	}
	if err := scanner.Err(); err != nil {
		meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
			ErrorType:   "read_error",
			Location:    fmt.Sprintf("line %d", scanner.Line()),
			Message:     fmt.Sprintf("scanner error reading Cursor transcript: %v", err),
			Remediation: "Verify the transcript file is not corrupted or truncated.",
		})
	}
	if meta.Model == "" {
		meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
			ErrorType:   "missing_model",
			Location:    fmt.Sprintf("session %s", meta.SessionID),
			Message:     "Cursor transcript omitted message.model; peasant will hold this session from village push because peasant online requires a recorded model.",
			Remediation: "Keep the transcript ingested for local analysis, but do not publish it until Cursor records model metadata or the source transcript is corrected.",
		})
	}

	meta.Stats.TurnCount = turnCount
	meta.Stats.ToolCallCount = toolCount
	meta.Stats.TokensIn = tokensIn
	meta.Stats.TokensOut = tokensOut
	return cursorTimestampMillis(firstTimestamp), cursorTimestampMillis(lastTimestamp)
}

func cursorTimestampMillis(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	if ts := parseIndexTimestamp(raw); ts != nil {
		return *ts
	}
	return 0
}

func (a *CursorAdapter) enrichCursorProject(ctx context.Context, meta *UnifiedMetadata, session DiscoveredSession, projectDir string) {
	if projectDir == "" {
		return
	}
	if a.git == nil {
		return
	}

	// Git is asked about the session's project directory, and the remote is the
	// one the recorded branch (or, with none, the checkout) names: the same
	// answers the tree and the import filter give before the session is stored.
	gitDir := SessionProjectDirectory(session)
	branch := ResolveGitBranch(ctx, a.git, gitDir, session.Branch)
	remoteURL, trackingStr := ResolveGitRemote(ctx, a.git, gitDir, session.Branch, "")
	worktreeStr, worktreeErr := "", error(nil)
	if gitDir != "" {
		worktreeStr, worktreeErr = a.git.Worktree(ctx, gitDir)
	}

	gitInfo := GitContext{}
	if branch != "" {
		gitInfo.Branch = &branch
	}
	if remoteURL != "" {
		gitInfo.Remote = &remoteURL
	}
	if worktreeErr == nil && worktreeStr != "" {
		gitInfo.Worktree = &worktreeStr
	}
	if trackingStr != "" {
		gitInfo.Tracking = &trackingStr
	}
	meta.Git = gitInfo
	// A decoded workspace identifies project scope, not an exact session CWD.
	meta.CWD = ""

	projectPath := worktreeStr
	if projectPath == "" {
		projectPath = projectDir
	}
	// Prefer the repo name from git remote, then the slug-derived name from discovery,
	// then the filesystem basename as a last resort.
	projectName := RepoNameFromRemote(remoteURL)
	if projectName == "" {
		projectName = session.ProjectName
	}
	if projectName == "" {
		projectName = filepath.Base(projectPath)
	}

	projectHash, hostSlug, err := DeriveProjectIdentifiersWithGit(ctx, a.salt, a.git, remoteURL, projectPath)
	if err != nil {
		meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
			ErrorType:   "derive_identity_error",
			Location:    fmt.Sprintf("session %s", session.SessionID),
			Message:     fmt.Sprintf("failed to derive project identifiers: %v", err),
			Remediation: "Check git remote URL or working directory path.",
		})
		meta.Project = ProjectInfo{FilePath: projectPath, Name: projectName}
		return
	}
	meta.HostSlug = hostSlug
	meta.Project = ProjectInfo{
		Hash:     projectHash,
		FilePath: projectPath,
		Name:     projectName,
	}
}

// decodeCursorWorkspace resolves a Cursor workspace name to the real project directory
// and a best-effort project name hint. Cursor writes every run of characters other
// than ASCII letters and digits as one dash (e.g. "/Users/foo/My_Proj" →
// "Users-foo-My-Proj"; see docs/harness-layouts/cursor.md).
//
// Cursor workspace folder names omit the leading "-" that Claude slugs include, so
// this prepends "-" before calling DecodeCursorSlug. A name that does not resolve
// in full that way is compared with the folders on disk.
//
// Returns (projectDir, projectName):
//   - projectDir: the matched filesystem path (or the raw workspace path as fallback)
//   - projectName: repo/directory name for use when git resolution fails
//
// A partial decode names a project only when the matched directory is inside a
// git work tree: the unmatched tail is then a branch or worktree suffix of
// that repository (workspace "Users-foo-myrepo-feature-branch"). Outside a
// work tree the matched prefix is just a parent folder of a directory that is
// gone or could not be decoded, and attributing the session to it would be a
// guess (a session under "/tmp/claude-501/-Users-x/proj" became a project
// named "claude-501"), so the workspace stands for itself, as when nothing
// matched.
func (a *CursorAdapter) decodeCursorWorkspace(root, workspace string) (projectDir, projectName string) {
	encoded := "-" + workspace
	matched, unmatched := DecodeCursorSlug(encoded, a.dirExists)
	if matched == "" || unmatched != "" {
		// Two folders can share one name. Neither is chosen then.
		if folders := a.cursorFoldersNamed(string(filepath.Separator), cursorSlug(workspace)); len(folders) == 1 {
			return folders[0], filepath.Base(folders[0])
		}
	}
	if matched == "" {
		return filepath.Join(root, workspace), workspace
	}
	if unmatched != "" {
		if !a.insideGitWorkTree(matched) {
			return filepath.Join(root, workspace), workspace
		}
		return matched, filepath.Base(matched)
	}
	return matched, filepath.Base(matched)
}

// cursorSlug writes a path or a folder name the way Cursor names a workspace.
func cursorSlug(path string) string {
	return strings.Join(strings.FieldsFunc(path, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	}), "-")
}

// cursorFoldersNamed returns the folders below parent whose path from there
// Cursor writes as slug. It finds what the dashes alone cannot tell: a dot, or a
// character that the dash beside it took in, as in "/.config" or "/_work". Only
// folders whose own name starts what is left of slug are entered.
func (a *CursorAdapter) cursorFoldersNamed(parent, slug string) []string {
	var names []string
	if entries, err := a.fs.ReadDir(parent); err == nil {
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
	} else {
		// A folder may be entered without being readable, like /home on a shared
		// computer. The names it can hold are then tried as written.
		for end := range slug {
			if slug[end] == '-' {
				names = append(names, slug[:end])
			}
		}
		names = append(names, slug)
	}
	var folders []string
	for _, name := range names {
		own := cursorSlug(name)
		rest, ok := strings.CutPrefix(slug, own)
		if own == "" || !ok || rest != "" && rest[0] != '-' {
			continue
		}
		folder := filepath.Join(parent, name)
		if !a.dirExists(folder) {
			continue
		}
		if rest == "" {
			folders = append(folders, folder)
			continue
		}
		folders = append(folders, a.cursorFoldersNamed(folder, rest[1:])...)
	}
	return folders
}

// insideGitWorkTree reports whether dir or one of its ancestors holds a .git
// entry (a directory, or the file a linked worktree carries).
func (a *CursorAdapter) insideGitWorkTree(dir string) bool {
	for {
		if _, err := a.fs.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// cursorSegmentVariants returns the candidate directory names to try for a given
// dash-encoded segment: as-is, with dashes replaced by underscores, and with
// dashes replaced by spaces (deduped when replacements produce no change). These
// are the common names; cursorFoldersNamed finds the others.
func cursorSegmentVariants(segment string) []string {
	seen := make(map[string]bool, 3)
	variants := make([]string, 0, 3)
	for _, v := range []string{
		segment,
		strings.ReplaceAll(segment, "-", "_"),
		strings.ReplaceAll(segment, "-", " "),
	} {
		if !seen[v] {
			seen[v] = true
			variants = append(variants, v)
		}
	}
	return variants
}

// dirExists checks if path exists as a directory using the adapter's FileSystem.
func (a *CursorAdapter) dirExists(path string) bool {
	info, err := a.fs.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}

// CursorIndexer parses Cursor JSONL transcripts into SessionEntry slices.
type CursorIndexer struct {
	retainUnknown bool
	fs            FileSystem
	fullDepth     bool
	fullContent   bool
	// maxRecordBytes is the per-record read limit. Zero means the
	// production limit; a test injects a small one so it can prove the
	// over-limit path without building a record of production size.
	maxRecordBytes int
}

// WithCursorFullContent retains source prose before store preview normalization.
func WithCursorFullContent(enabled bool) CursorIndexerOption {
	return func(idx *CursorIndexer) { idx.fullContent = enabled }
}

// WithCursorMaxRecordBytes sets the per-record read limit. Zero keeps the
// production limit defaults.MaxJSONLRecordBytes. Passing the limit here
// keeps it out of any global, so tests that inject a small one stay safe
// to run in parallel.
func WithCursorMaxRecordBytes(limit int) CursorIndexerOption {
	return func(idx *CursorIndexer) { idx.maxRecordBytes = limit }
}

var _ TranscriptIndexer = (*CursorIndexer)(nil)
var _ VersionedTranscriptIndexer = (*CursorIndexer)(nil)

// IndexTranscriptResult verifies completion before authorizing persistent replacement.
func (idx *CursorIndexer) IndexTranscriptResult(ctx context.Context, session DiscoveredSession) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	if err := ctx.Err(); err != nil {
		return nil, completion.failure(err)
	}
	data, err := idx.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return nil, completion.failure(err)
	}
	return idx.IndexTranscriptBytesResult(ctx, session, data)
}

// IndexTranscriptBytesResult consumes precisely the supplied transcript snapshot.
func (idx *CursorIndexer) IndexTranscriptBytesResult(ctx context.Context, session DiscoveredSession, data []byte) (indexformat.Result, error) {
	completion := &indexCompletion{ctx: ctx, session: session}
	entries, err := idx.parseJSONLWithCompletion(session.SessionID, data, completion)
	return completion.result(entries, err)
}

// SourceKind reports that Cursor's entries come from a single JSONL file; every entry is in its bytes.
func (idx *CursorIndexer) SourceKind() TranscriptSourceKind { return TranscriptSourceFile }

// CursorIndexerOption configures a CursorIndexer.
type CursorIndexerOption func(*CursorIndexer)

// WithCursorFullDepth enables or disables full-depth content block decomposition.
func WithCursorFullDepth(enabled bool) CursorIndexerOption {
	return func(idx *CursorIndexer) {
		idx.fullDepth = enabled
	}
}

// NewCursorIndexer creates a CursorIndexer for Cursor JSONL transcripts.
func NewCursorIndexer(fs FileSystem, opts ...CursorIndexerOption) *CursorIndexer {
	idx := &CursorIndexer{fs: fs}
	for _, opt := range opts {
		opt(idx)
	}
	return idx
}

func (idx *CursorIndexer) IndexTranscript(_ context.Context, session DiscoveredSession) ([]schema.SessionEntry, error) {
	data, err := idx.fs.ReadFile(string(session.SourcePath))
	if err != nil {
		return nil, fmt.Errorf("cursor indexer: read %s: %w", session.SourcePath, err)
	}
	return idx.parseJSONL(session.SessionID, data)
}

func (idx *CursorIndexer) IndexTranscriptBytes(_ context.Context, session DiscoveredSession, data []byte) ([]schema.SessionEntry, error) {
	return idx.parseJSONL(session.SessionID, data)
}

func (idx *CursorIndexer) parseJSONL(sessionID SessionID, data []byte) ([]schema.SessionEntry, error) {
	return idx.parseJSONLWithCompletion(sessionID, data, nil)
}

func (idx *CursorIndexer) parseJSONLWithCompletion(sessionID SessionID, data []byte, completion *indexCompletion) ([]schema.SessionEntry, error) {
	var traversal unknownJSONLTraversal
	scanner := newJSONLRecordScanner(data, productionJSONLRecordLimit(idx.maxRecordBytes))

	var entries []schema.SessionEntry
	entryIndex := 0
	for scanner.Scan() {
		var placeholderErr error
		entries, placeholderErr = appendOmissionPlaceholders(entries, scanner, sessionID, HarnessCursor, &entryIndex)
		if placeholderErr != nil {
			return entries, placeholderErr
		}
		if completion != nil {
			completion.line = scanner.Line()
		}
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var unknown []RetainedUnknown
		if idx.retainUnknown {
			filtered, records, whole, err := prepareUnknownJSONL(HarnessCursor, scanner.Bytes(), scanner.Line(), &traversal)
			if err != nil {
				return nil, err
			}
			if whole {
				carrier, err := RetainedUnknownEntry(sessionID, entryIndex, records[0])
				if err != nil {
					return nil, err
				}
				entries = append(entries, carrier)
				entryIndex++
				continue
			}
			raw, unknown = filtered, records
		}
		var line cursorJSONLLine
		decodeErr := json.Unmarshal(raw, &line)
		if completion != nil {
			if err := completion.record(raw); err != nil {
				return nil, err
			}
			if decodeErr != nil {
				return nil, decodeErr
			}
			control, err := validateCursorTurnEnding(line)
			if err != nil {
				return nil, err
			}
			if !control && line.Role == "" && line.Message.Role == "" {
				return nil, fmt.Errorf("record has no transcript role")
			}
			if err := validateIndexContent(line.content()); err != nil {
				return nil, err
			}
			completion.recognized++
		}
		content := decodeCursorContent(line.content())
		entry, ok := cursorDecodedLineEntry(sessionID, entryIndex, raw, line, content, decodeErr, idx.fullContent)
		if !ok {
			entryIndex++
			continue
		}
		parentIndex := entryIndex
		if err := AttachRetainedUnknown(&entry, unknown); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
		entryIndex++
		if idx.fullDepth {
			childEntries := decomposeCursorDecodedContent(sessionID, &entryIndex, parentIndex, line, content, idx.fullContent)
			if entry.Role == RoleSystem {
				for i := range childEntries {
					childEntries[i].Role = RoleSystem
					childEntries[i].EntryType = EntryTypeSystem
				}
			}
			entries = append(entries, childEntries...)
		}
	}
	if err := scanner.Err(); err != nil {
		return entries, fmt.Errorf("cursor indexer: scanner error for %s: %w", sessionID, err)
	}
	if completion != nil && scanner.SawOversized() {
		return entries, uncertifiableOversizedRecord(scanner.Oversized(), scanner.limit)
	}
	entries, err := appendOmissionPlaceholders(entries, scanner, sessionID, HarnessCursor, &entryIndex)
	if err != nil {
		return entries, err
	}
	if completion != nil {
		completion.line = scanner.Line()
	}
	return entries, nil
}

func cursorLineEntry(sessionID SessionID, index int, raw []byte, line cursorJSONLLine, decodeErr error, fullContent bool) (schema.SessionEntry, bool) {
	return cursorDecodedLineEntry(sessionID, index, raw, line, decodeCursorContent(line.content()), decodeErr, fullContent)
}

type cursorDecodedContent struct {
	Blocks    []cursorContentBlock
	PlainText string
}

func decodeCursorContent(raw json.RawMessage) cursorDecodedContent {
	var content cursorDecodedContent
	if json.Unmarshal(raw, &content.PlainText) != nil {
		content.Blocks = parseCursorContentBlocks(raw)
	}
	return content
}

func cursorDecodedLineEntry(sessionID SessionID, index int, raw []byte, line cursorJSONLLine, content cursorDecodedContent, decodeErr error, fullContent bool) (schema.SessionEntry, bool) {
	if decodeErr != nil {
		return schema.SessionEntry{}, false
	}
	role := cursorLineRole(line)
	entry := schema.SessionEntry{
		SessionID:  sessionID,
		EntryIndex: index,
		Harness:    HarnessCursor,
		Role:       role,
		EntryType:  classifyCursorEntry(role),
	}
	if ts := parseIndexTimestamp(line.Timestamp); ts != nil {
		entry.TimestampMs = ts
	}
	rawLen := len(raw)
	entry.RawByteLength = &rawLen
	if line.UUID != "" {
		entry.EntryID = &line.UUID
	}
	if line.ParentUUID != "" {
		entry.ParentEntryID = &line.ParentUUID
	}
	if isCursorSpecialRecordKind(line.Type) && line.Status == "aborted" && line.Error != nil {
		entry.Role, entry.EntryType, entry.IsError = RoleSystem, EntryTypeError, true
		text := *line.Error
		if !fullContent {
			text = truncateString(text, defaults.ContentPreviewLimit)
		}
		entry.ContentPreview = &text
		return entry, true
	}

	blocks := content.Blocks
	plainText := content.PlainText
	if !fullContent {
		plainText = strings.TrimSpace(plainText)
	}
	var toolNames []string
	var preview strings.Builder
	var thinkingFallback string
	if plainText != "" {
		preview.WriteString(cursorCapturedText(plainText, fullContent))
	}
	for _, block := range blocks {
		switch block.Type {
		case "tool_use":
			entry.HasToolUse = true
			if block.Name != "" {
				toolNames = append(toolNames, block.Name)
			}
		case "thinking":
			entry.HasThinking = true
			if thinkingFallback == "" {
				thinkingFallback = firstNonEmpty(block.Thinking, block.Text)
			}
		case "text":
			if preview.Len() == 0 && block.Text != "" {
				preview.WriteString(cursorCapturedText(block.Text, fullContent))
			}
		case "tool_result":
			if block.IsError {
				entry.IsError = true
			}
			if preview.Len() == 0 {
				preview.WriteString(rawMessagePreview(block.Content))
			}
		}
	}
	if preview.Len() == 0 && thinkingFallback != "" {
		preview.WriteString(thinkingFallback)
	}
	if len(toolNames) > 0 {
		csv := strings.Join(toolNames, ",")
		entry.ToolNamesCSV = &csv
	}
	textToCheck := cursorSystemCheckText(plainText, blocks)
	if entry.Role == RoleUser && textToCheck != "" {
		if isSystemInjectedContent(textToCheck) {
			entry.Role = RoleSystem
			entry.EntryType = EntryTypeSystem
		} else if cmdName, cmdArgs, ok := parseSkillInvocation(textToCheck); ok {
			extra := `{"command_name":"` + jsonEscapeString(cmdName) + `"`
			if cmdArgs != "" {
				extra += `,"command_args":"` + jsonEscapeString(cmdArgs) + `"`
			}
			extra += `}`
			entry.Extra = &extra
		}
	}
	// hasProse is the record's own words: non-blank plain text or a
	// non-blank text block. A preview filled from a tool result or from
	// thinking is not prose, so those records stay typed by what they hold.
	hasProse := strings.TrimSpace(plainText) != ""
	if !hasProse {
		for _, block := range blocks {
			if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
				hasProse = true
				break
			}
		}
	}
	if entry.Role == RoleAssistant {
		hasToolUse := entry.HasToolUse
		hasThinking := entry.HasThinking
		entry.EntryType = assistantEntryType(hasProse, hasToolUse, hasThinking)
	}
	if entry.IsError && entry.Role == RoleTool {
		entry.EntryType = EntryTypeToolResult
	}
	if preview.Len() > 0 {
		p := cursorContentPreview(preview.String(), fullContent)
		entry.ContentPreview = &p
	}
	if line.Message.Usage != nil {
		if line.Message.Usage.InputTokens > 0 {
			v := line.Message.Usage.InputTokens
			entry.TokensIn = &v
		}
		if line.Message.Usage.OutputTokens > 0 {
			v := line.Message.Usage.OutputTokens
			entry.TokensOut = &v
		}
	}
	if line.StopReason != "" {
		sr := schema.StopReason(line.StopReason)
		if sr.IsValid() {
			entry.StopReason = &sr
		}
	}
	return entry, true
}

func decomposeCursorContentBlocks(sessionID SessionID, entryIndex *int, parentIndex int, raw []byte, fullContent bool) []schema.SessionEntry {
	var line cursorJSONLLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return nil
	}
	return decomposeCursorDecodedContent(sessionID, entryIndex, parentIndex, line, decodeCursorContent(line.content()), fullContent)
}

func decomposeCursorDecodedContent(sessionID SessionID, entryIndex *int, parentIndex int, line cursorJSONLLine, content cursorDecodedContent, fullContent bool) []schema.SessionEntry {
	blocks := content.Blocks
	if len(blocks) == 0 {
		return nil
	}
	role := cursorLineRole(line)
	var entries []schema.SessionEntry
	for _, block := range blocks {
		entry := schema.SessionEntry{
			SessionID:   sessionID,
			EntryIndex:  *entryIndex,
			Harness:     HarnessCursor,
			Role:        role,
			Depth:       1,
			ParentIndex: &parentIndex,
		}
		pt := block.Type
		entry.PartType = &pt
		switch block.Type {
		case "text":
			entry.EntryType = EntryTypeText
			if block.Text != "" {
				cleaned := cursorCapturedText(block.Text, fullContent)
				p := cursorContentPreview(cleaned, fullContent)
				entry.ContentPreview = &p
				if isSystemInjectedContent(block.Text) {
					entry.Role = RoleSystem
					entry.EntryType = EntryTypeSystem
				}
			}
		case "tool_use":
			entry.EntryType = EntryTypeToolUse
			entry.HasToolUse = true
			if block.Name != "" {
				entry.ToolNamesCSV = &block.Name
				if kind := classifyCursorToolKind(block.Name); kind != "" {
					entry.ToolKind = &kind
				}
			}
			if block.ID != "" {
				entry.ToolCallID = &block.ID
			}
			if len(block.Input) > 0 && string(block.Input) != "null" {
				s := string(block.Input)
				entry.ToolInput = &s
			}
		case "tool_result":
			entry.EntryType = EntryTypeToolResult
			entry.IsError = block.IsError
			if block.ToolUseID != "" {
				entry.ToolCallID = &block.ToolUseID
			}
			if output := rawMessagePreview(block.Content); output != "" {
				entry.ToolOutput = &output
			}
		case "thinking":
			entry.EntryType = EntryTypeThinking
			entry.HasThinking = true
			text := firstNonEmpty(block.Thinking, block.Text)
			if text != "" {
				p := cursorContentPreview(text, fullContent)
				entry.ContentPreview = &p
			}
			thinkLen := len(text)
			entry.RawByteLength = &thinkLen
		default:
			entry.EntryType = EntryTypeText
		}
		entries = append(entries, entry)
		*entryIndex++
	}
	return entries
}

func cursorLineRole(line cursorJSONLLine) Role {
	raw := line.Role
	if raw == "" {
		raw = line.Message.Role
	}
	role := Role(raw)
	if role.IsValid() {
		return role
	}
	switch raw {
	case "human":
		return RoleUser
	default:
		return RoleSystem
	}
}

func classifyCursorEntry(role Role) EntryType {
	switch role {
	case RoleUser, RoleAssistant:
		return EntryTypeText
	case RoleTool:
		return EntryTypeToolResult
	case RoleSystem:
		return EntryTypeSystem
	default:
		return EntryTypeText
	}
}

func parseCursorContentBlocks(raw json.RawMessage) []cursorContentBlock {
	if len(raw) == 0 {
		return nil
	}
	var blocks []cursorContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		return blocks
	}
	return nil
}

func extractCursorText(raw json.RawMessage) string {
	var candidate string
	text := extractCursorPlainText(raw)
	if text != "" {
		candidate = stripCursorQueryTag(strings.TrimSpace(text))
	} else {
		for _, block := range parseCursorContentBlocks(raw) {
			if block.Type == "text" && block.Text != "" {
				candidate = stripCursorQueryTag(strings.TrimSpace(block.Text))
				break
			}
		}
	}
	if candidate == "" {
		return ""
	}
	// Use only the first non-empty line so the picker shows a tidy one-liner.
	for _, line := range strings.Split(candidate, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			if len(line) > 80 {
				line = line[:77] + "..."
			}
			return line
		}
	}
	return ""
}

func extractCursorPlainText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func cursorSystemCheckText(plainText string, blocks []cursorContentBlock) string {
	if plainText != "" {
		return plainText
	}
	if len(blocks) == 0 {
		return ""
	}
	for _, block := range blocks {
		if block.Type != "text" {
			return ""
		}
	}
	for _, block := range blocks {
		if block.Text != "" {
			return block.Text
		}
	}
	return ""
}

func rawMessagePreview(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ IndexerSessionNamer = (*CursorIndexer)(nil)

// ExtractIndexedSessionNames extracts any recorded session_name extension on
// indexed Cursor entries.
func (idx *CursorIndexer) ExtractIndexedSessionNames(entries []schema.SessionEntry) (SessionNameCandidates, error) {
	return ExtractHarnessSessionNameExtra(entries), nil
}
