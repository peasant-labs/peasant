package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/antigravitydb"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/salt"
	regexp "github.com/wasilibs/go-re2"
)

const (
	antigravityDirBrain           = "brain"
	antigravityDirSystemGenerated = ".system_generated"
	antigravityDirLogs            = "logs"
	antigravityDirSubagents       = "subagents"
	antigravityDirAnnotations     = "annotations"
	antigravityFileTranscriptFull = "transcript_full.jsonl"
	antigravityFileTranscript     = "transcript.jsonl"
	antigravityFileSummariesDB    = "conversation_summaries.db"
	antigravityExtJSON            = ".json"
	antigravityExtPbtxt           = ".pbtxt"
	antigravityTimeLayoutFull     = "2006-01-02 15:04:05.999999999-07:00"
	antigravityTimeLayoutZone     = "2006-01-02 15:04:05.999999999Z07:00"
	antigravityTimeLayoutSec      = "2006-01-02 15:04:05-07:00"
	antigravityTimeLayoutPlain    = "2006-01-02 15:04:05"
	antigravitySQLiteBusyTimeout  = 5 * time.Second
)

var antigravityCLIUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// AntigravityCLIAdapter discovers Antigravity CLI (`agy`) sessions under
// ~/.gemini/antigravity-cli/brain/<uuid>/ and enriches them from subagent
// descriptors, annotations, and read-only conversation_summaries.db lookups.
// It intentionally does not implement TranscriptMetadataExtractor because
// enrichment relies on native sidecar state outside the transcript bytes.
type AntigravityCLIAdapter struct {
	discoveryProgressAttachment
	fs          FileSystem
	git         GitResolver
	salt        salt.Salt
	diagnostics []DiscoveryDiagnostic
}

var _ SourceAdapter = (*AntigravityCLIAdapter)(nil)
var _ DiscoveryProgressReporting = (*AntigravityCLIAdapter)(nil)
var _ DiscoveryDiagnosticReporter = (*AntigravityCLIAdapter)(nil)
var _ SessionLocator = (*AntigravityCLIAdapter)(nil)

// NewAntigravityCLIAdapter constructs an AntigravityCLIAdapter.
func NewAntigravityCLIAdapter(fs FileSystem, git GitResolver, s salt.Salt) *AntigravityCLIAdapter {
	return &AntigravityCLIAdapter{fs: fs, git: git, salt: s}
}

// Harness returns HarnessAntigravityCLI.
func (a *AntigravityCLIAdapter) Harness() Harness { return HarnessAntigravityCLI }

// DiscoveryDiagnostics returns non-fatal warnings collected during the most recent Discover call.
func (a *AntigravityCLIAdapter) DiscoveryDiagnostics() []DiscoveryDiagnostic {
	return append([]DiscoveryDiagnostic(nil), a.diagnostics...)
}

type antigravityCLICandidate struct {
	id         SessionID
	root       ResolvedPath
	sourcePath ResolvedPath
	modTime    time.Time
	size       int64
}

type antigravityCLISubagentFile struct {
	ConversationID     string                            `json:"conversationId"`
	SpawnStepIndex     *int                              `json:"spawnStepIndex"`
	WorkspaceURIs      []string                          `json:"workspaceUris"`
	SubagentDescriptor *antigravityCLISubagentDescriptor `json:"subagentDescriptor"`
}

type antigravityCLISubagentDescriptor struct {
	Role     string `json:"role"`
	TypeName string `json:"typeName"`
}

type antigravityCLISubagentMeta struct {
	parentID      *SessionID
	childID       SessionID
	role          string
	typeName      string
	workspaceURIs []string
}

type antigravityCLISummaryRow struct {
	workspaceURIs []string
	parentID      *SessionID
	agentName     string
	lastModified  time.Time
}

// Discover enumerates Antigravity CLI sessions strictly under <root>/brain/<uuid>/
// and prefers transcript_full.jsonl over transcript.jsonl.
func (a *AntigravityCLIAdapter) Discover(ctx context.Context, cfg SourceConfig) ([]DiscoveredSession, error) {
	a.diagnostics = nil
	if !cfg.Enabled {
		discoveryTotal(a.progress, HarnessAntigravityCLI, 0)
		return nil, nil
	}

	candidates, err := a.collectCandidates(ctx, cfg.Paths)
	if err != nil {
		return nil, err
	}
	discoveryTotal(a.progress, HarnessAntigravityCLI, len(candidates))

	dbReaders := make(map[string]*antigravitydb.Reader)
	defer closeAntigravityCLISummariesReaders(dbReaders)

	subagentByChild := make(map[SessionID]antigravityCLISubagentMeta)
	childrenByParent := make(map[SessionID][]ResolvedPath)
	candidatePathsByID := make(map[SessionID]ResolvedPath, len(candidates))
	for _, candidate := range candidates {
		candidatePathsByID[candidate.id] = candidate.sourcePath
	}

	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		metas := a.readSubagentDir(candidate.root.String(), candidate.id)
		for _, meta := range metas {
			if meta.childID == "" || meta.childID == candidate.id {
				continue
			}
			if _, exists := subagentByChild[meta.childID]; !exists {
				subagentByChild[meta.childID] = meta
			}
			if childPath, ok := candidatePathsByID[meta.childID]; ok {
				childrenByParent[candidate.id] = append(childrenByParent[candidate.id], childPath)
			}
		}
	}

	dbRowsByID := make(map[SessionID]antigravityCLISummaryRow, len(candidates))
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reader := a.summariesReaderForRoot(ctx, dbReaders, candidate.root.String())
		if reader == nil {
			continue
		}
		row, err := lookupAntigravitySummaryRow(ctx, reader, candidate.id)
		if err != nil {
			a.diagnosePath(filepath.Join(candidate.root.String(), antigravityFileSummariesDB), err)
			continue
		}
		dbRowsByID[candidate.id] = row
		if row.parentID != nil && *row.parentID != candidate.id {
			if _, exists := candidatePathsByID[*row.parentID]; exists {
				if !containsResolvedPath(childrenByParent[*row.parentID], candidate.sourcePath) {
					childrenByParent[*row.parentID] = append(childrenByParent[*row.parentID], candidate.sourcePath)
				}
			}
		}
	}

	sessions := make([]DiscoveredSession, 0, len(candidates))
	for i, candidate := range candidates {
		if i > 0 {
			discoveryAdvance(a.progress, HarnessAntigravityCLI)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		session, err := a.buildSession(candidate, dbRowsByID[candidate.id], subagentByChild[candidate.id], childrenByParent[candidate.id])
		if err != nil {
			a.diagnosePath(candidate.sourcePath.String(), err)
			continue
		}
		sessions = append(sessions, session)
	}
	if len(candidates) > 0 {
		discoveryAdvance(a.progress, HarnessAntigravityCLI)
	}
	return sessions, nil
}

func (a *AntigravityCLIAdapter) collectCandidates(ctx context.Context, roots []ResolvedPath) ([]antigravityCLICandidate, error) {
	winners := make(map[SessionID]antigravityCLICandidate)
	seenRoots := make(map[string]bool, len(roots))
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cleanRoot := filepath.Clean(root.String())
		if seenRoots[cleanRoot] {
			continue
		}
		seenRoots[cleanRoot] = true

		brainDir := filepath.Join(cleanRoot, antigravityDirBrain)
		entries, err := a.fs.ReadDir(brainDir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				a.diagnosePath(brainDir, err)
			}
			continue
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			name := entry.Name()
			if !antigravityCLIUUIDPattern.MatchString(name) {
				continue
			}
			dirPath := filepath.Join(brainDir, name)
			if !entry.IsDir() {
				if entry.Type()&os.ModeSymlink == 0 {
					continue
				}
				info, statErr := a.fs.Stat(dirPath)
				if statErr != nil {
					if !errors.Is(statErr, fs.ErrNotExist) {
						a.diagnosePath(dirPath, statErr)
					}
					continue
				}
				if !info.IsDir() {
					continue
				}
			}
			sid, err := NewSessionID(name)
			if err != nil {
				continue
			}
			sourcePath, info, err := a.resolveTranscriptPath(cleanRoot, sid)
			if err != nil {
				a.diagnosePath(dirPath, err)
				continue
			}
			if sourcePath == "" {
				continue
			}
			candidate := antigravityCLICandidate{
				id:         sid,
				root:       root,
				sourcePath: sourcePath,
				modTime:    info.ModTime(),
				size:       info.Size(),
			}
			prev, exists := winners[sid]
			if !exists || candidateWins(candidate, prev) {
				winners[sid] = candidate
			}
		}
	}

	out := make([]antigravityCLICandidate, 0, len(winners))
	for _, c := range winners {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].id.String() < out[j].id.String()
	})
	return out, nil
}

func candidateWins(next, prev antigravityCLICandidate) bool {
	if !next.modTime.Equal(prev.modTime) {
		return next.modTime.After(prev.modTime)
	}
	if next.size != prev.size {
		return next.size > prev.size
	}
	return next.sourcePath.String() < prev.sourcePath.String()
}

func (a *AntigravityCLIAdapter) resolveTranscriptPath(root string, id SessionID) (ResolvedPath, os.FileInfo, error) {
	logsDir := filepath.Join(root, antigravityDirBrain, id.String(), antigravityDirSystemGenerated, antigravityDirLogs)
	for _, filename := range []string{antigravityFileTranscriptFull, antigravityFileTranscript} {
		path := filepath.Join(logsDir, filename)
		info, err := a.fs.Stat(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return "", nil, err
		}
		if info.IsDir() {
			continue
		}
		resolved, err := NewResolvedPath(filepath.Clean(path))
		if err != nil {
			return "", nil, err
		}
		return resolved, info, nil
	}
	return "", nil, nil
}

// LookupSessionSources locates candidate transcript paths by session UUID using
// only direct Stat calls (zero ReadDir and zero file content reads).
func (a *AntigravityCLIAdapter) LookupSessionSources(ctx context.Context, cfg SourceConfig, id SessionID) (SourceLookup, error) {
	if err := ctx.Err(); err != nil {
		return SourceLookup{}, err
	}
	if _, err := NewSessionID(string(id)); err != nil {
		return SourceLookup{}, fmt.Errorf("ingest: AntigravityCLIAdapter.LookupSessionSources was given %q, which is not a session id: %w", id, err)
	}
	if !cfg.Enabled {
		return SourceLookup{}, nil
	}

	var result SourceLookup
	seenRoots := make(map[string]bool, len(cfg.Paths))
	isValidUUID := antigravityCLIUUIDPattern.MatchString(id.String())
	for _, root := range cfg.Paths {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		cleanRoot := filepath.Clean(root.String())
		if seenRoots[cleanRoot] {
			continue
		}
		seenRoots[cleanRoot] = true

		logsDir := filepath.Join(cleanRoot, antigravityDirBrain, id.String(), antigravityDirSystemGenerated, antigravityDirLogs)
		searched := SearchedSource{
			Harness:  HarnessAntigravityCLI,
			Method:   SearchNamePattern,
			Location: filepath.Join(logsDir, "transcript*.jsonl"),
		}
		if !isValidUUID {
			result.Searched = append(result.Searched, searched)
			continue
		}
		var foundPath ResolvedPath
		for _, filename := range []string{antigravityFileTranscriptFull, antigravityFileTranscript} {
			candidate := filepath.Join(logsDir, filename)
			info, err := a.fs.Stat(candidate)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return result, fmt.Errorf("ingest: the Antigravity CLI lookup for session %s could not stat %q: %w", id, candidate, err)
			}
			if info.IsDir() {
				continue
			}
			resolved, err := NewResolvedPath(filepath.Clean(candidate))
			if err != nil {
				return result, err
			}
			foundPath = resolved
			break
		}
		result.Searched = append(result.Searched, searched)
		if foundPath != "" {
			result.Sources = append(result.Sources, foundPath)
		}
	}
	return result, nil
}

// DiscoverSessionAt builds the LocatedMember family for a single located
// Antigravity CLI session without walking <root>/brain/.
func (a *AntigravityCLIAdapter) DiscoverSessionAt(ctx context.Context, cfg SourceConfig, at LocatedSource) (LocatedBuild, error) {
	if err := ctx.Err(); err != nil {
		return LocatedBuild{}, err
	}
	if at.ID == "" {
		return LocatedBuild{}, fmt.Errorf("ingest: AntigravityCLIAdapter.DiscoverSessionAt was given a located source with no session id at %q", at.Path)
	}
	if _, err := NewSessionID(string(at.ID)); err != nil {
		return LocatedBuild{}, fmt.Errorf("ingest: AntigravityCLIAdapter.DiscoverSessionAt was given %q, which is not a session id: %w", at.ID, err)
	}
	if !antigravityCLIUUIDPattern.MatchString(at.ID.String()) {
		return LocatedBuild{}, fmt.Errorf("ingest: the located Antigravity CLI path %q for session %s does not match canonical UUID layout: %w", at.Path, at.ID, ErrSourceGone)
	}
	root, ok := piEnumeratedRoot(cfg, at.Path)
	if !ok {
		return LocatedBuild{}, fmt.Errorf("ingest: the located Antigravity CLI path %q lies outside every configured source root", at.Path)
	}
	cleanRoot := filepath.Clean(root.String())
	if !antigravityCLIPathMatchesSession(cleanRoot, at.ID, at.Path.String()) {
		return LocatedBuild{}, fmt.Errorf("ingest: the located Antigravity CLI path %q no longer matches session %s: %w", at.Path, at.ID, ErrSourceGone)
	}
	info, err := a.fs.Stat(at.Path.String())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return LocatedBuild{}, fmt.Errorf("ingest: the located Antigravity CLI transcript %q for session %s no longer exists: %w", at.Path, at.ID, ErrSourceGone)
		}
		return LocatedBuild{}, fmt.Errorf("ingest: the Antigravity CLI transcript %q for session %s could not be read: %w", at.Path, at.ID, err)
	}
	if info.IsDir() {
		return LocatedBuild{}, fmt.Errorf("ingest: the located Antigravity CLI path %q for session %s is a directory: %w", at.Path, at.ID, ErrSourceGone)
	}

	dbReaders := make(map[string]*antigravitydb.Reader)
	defer closeAntigravityCLISummariesReaders(dbReaders)

	reader := a.summariesReaderForRoot(ctx, dbReaders, cleanRoot)
	var dbRow antigravityCLISummaryRow
	if reader != nil {
		row, err := lookupAntigravitySummaryRow(ctx, reader, at.ID)
		if err == nil {
			dbRow = row
		}
	}

	var parentCandidate *SessionID
	if at.Stored.Parent != nil && *at.Stored.Parent != at.ID {
		p := *at.Stored.Parent
		parentCandidate = &p
	} else if dbRow.parentID != nil && *dbRow.parentID != at.ID {
		p := *dbRow.parentID
		parentCandidate = &p
	}

	var selfSubagentMeta antigravityCLISubagentMeta
	if parentCandidate != nil {
		subagentPath := filepath.Join(cleanRoot, antigravityDirBrain, parentCandidate.String(), antigravityDirSystemGenerated, antigravityDirSubagents, at.ID.String()+antigravityExtJSON)
		if meta, found, readErr := a.readSingleSubagentFile(subagentPath, *parentCandidate, at.ID); readErr == nil && found {
			selfSubagentMeta = meta
		}
	}

	// Build direct children from brain/<at.ID>/.system_generated/subagents/ plus at.Stored.Children.
	ownedSubagents := a.readSubagentDir(cleanRoot, at.ID)
	childByID := make(map[SessionID]antigravityCLISubagentMeta)
	var orderedChildIDs []SessionID
	for _, meta := range ownedSubagents {
		if meta.childID == "" || meta.childID == at.ID {
			continue
		}
		if _, seen := childByID[meta.childID]; !seen {
			childByID[meta.childID] = meta
			orderedChildIDs = append(orderedChildIDs, meta.childID)
		}
	}
	storedByID := make(map[SessionID]StoredSessionSource)
	for _, storedChild := range at.Stored.Children {
		if storedChild.ID == "" || storedChild.ID == at.ID {
			continue
		}
		if storedChild.Harness != "" && storedChild.Harness != HarnessAntigravityCLI {
			continue
		}
		storedByID[storedChild.ID] = storedChild
		if _, seen := childByID[storedChild.ID]; !seen {
			childByID[storedChild.ID] = antigravityCLISubagentMeta{parentID: &at.ID, childID: storedChild.ID}
			orderedChildIDs = append(orderedChildIDs, storedChild.ID)
		}
	}
	sortSessionIDs(orderedChildIDs)

	var childMembers []LocatedMember
	var childPaths []ResolvedPath
	for _, childID := range orderedChildIDs {
		childPath, childInfo, statErr := a.resolveTranscriptPath(cleanRoot, childID)
		_, isStored := storedByID[childID]
		if statErr != nil {
			if isStored {
				childMembers = append(childMembers, LocatedMember{
					ID:         childID,
					Harness:    HarnessAntigravityCLI,
					Unreadable: UnreadableSourceFailed,
					Detail:     statErr.Error(),
				})
			}
			continue
		}
		if childPath == "" {
			if isStored {
				childMembers = append(childMembers, LocatedMember{
					ID:         childID,
					Harness:    HarnessAntigravityCLI,
					Unreadable: UnreadableSourceGone,
				})
			}
			continue
		}
		var childDBRow antigravityCLISummaryRow
		if reader != nil {
			if row, rowErr := lookupAntigravitySummaryRow(ctx, reader, childID); rowErr == nil {
				childDBRow = row
			}
		}
		childCandidate := antigravityCLICandidate{
			id:         childID,
			root:       root,
			sourcePath: childPath,
			modTime:    childInfo.ModTime(),
			size:       childInfo.Size(),
		}
		childSession, buildErr := a.buildSession(childCandidate, childDBRow, childByID[childID], nil)
		if buildErr != nil {
			if isStored {
				childMembers = append(childMembers, LocatedMember{
					ID:         childID,
					Harness:    HarnessAntigravityCLI,
					Unreadable: UnreadableSourceFailed,
					Detail:     buildErr.Error(),
				})
			}
			continue
		}
		childPaths = append(childPaths, childPath)
		childMembers = append(childMembers, LocatedMember{
			ID:      childID,
			Harness: HarnessAntigravityCLI,
			Source:  &childSession,
		})
	}

	resolvedAtPath, err := NewResolvedPath(filepath.Clean(at.Path.String()))
	if err != nil {
		return LocatedBuild{}, err
	}
	candidate := antigravityCLICandidate{
		id:         at.ID,
		root:       root,
		sourcePath: resolvedAtPath,
		modTime:    info.ModTime(),
		size:       info.Size(),
	}
	session, err := a.buildSession(candidate, dbRow, selfSubagentMeta, childPaths)
	if err != nil {
		return LocatedBuild{}, fmt.Errorf("ingest: the Antigravity CLI transcript %q for session %s could not be read: %w", at.Path, at.ID, err)
	}

	rootMember := LocatedMember{
		ID:      at.ID,
		Harness: HarnessAntigravityCLI,
		Source:  &session,
	}
	if session.ParentUUID != nil && at.Stored.Parent == nil {
		parentID := *session.ParentUUID
		rootMember.ParentProbe = &AncestorProbe{
			Kind:    ProbeRow,
			Harness: HarnessAntigravityCLI,
			ID:      parentID,
		}
	}

	members := make([]LocatedMember, 0, 1+len(childMembers))
	members = append(members, rootMember)
	members = append(members, childMembers...)
	return LocatedBuild{Members: members, Deferred: NoDeferredWrites{}}, nil
}

func antigravityCLIPathMatchesSession(cleanRoot string, id SessionID, path string) bool {
	cleaned := filepath.Clean(path)
	logsDir := filepath.Join(cleanRoot, antigravityDirBrain, id.String(), antigravityDirSystemGenerated, antigravityDirLogs)
	return cleaned == filepath.Join(logsDir, antigravityFileTranscriptFull) ||
		cleaned == filepath.Join(logsDir, antigravityFileTranscript)
}

func (a *AntigravityCLIAdapter) readSubagentDir(root string, parentID SessionID) []antigravityCLISubagentMeta {
	subagentsDir := filepath.Join(root, antigravityDirBrain, parentID.String(), antigravityDirSystemGenerated, antigravityDirSubagents)
	entries, err := a.fs.ReadDir(subagentsDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			a.diagnosePath(subagentsDir, err)
		}
		return nil
	}
	var metas []antigravityCLISubagentMeta
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != antigravityExtJSON {
			continue
		}
		stem := strings.TrimSuffix(entry.Name(), antigravityExtJSON)
		if !antigravityCLIUUIDPattern.MatchString(stem) {
			continue
		}
		childID, err := NewSessionID(stem)
		if err != nil {
			continue
		}
		path := filepath.Join(subagentsDir, entry.Name())
		meta, ok, err := a.readSingleSubagentFile(path, parentID, childID)
		if err != nil {
			a.diagnosePath(path, err)
			continue
		}
		if ok {
			metas = append(metas, meta)
		}
	}
	return metas
}

func (a *AntigravityCLIAdapter) readSingleSubagentFile(path string, parentID, expectedChildID SessionID) (antigravityCLISubagentMeta, bool, error) {
	data, err := a.fs.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return antigravityCLISubagentMeta{}, false, nil
		}
		return antigravityCLISubagentMeta{}, false, err
	}
	var parsed antigravityCLISubagentFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return antigravityCLISubagentMeta{}, false, err
	}
	if parsed.ConversationID != "" && parsed.ConversationID != expectedChildID.String() {
		return antigravityCLISubagentMeta{}, false, nil
	}
	var role, typeName string
	if parsed.SubagentDescriptor != nil {
		role = strings.TrimSpace(parsed.SubagentDescriptor.Role)
		typeName = strings.TrimSpace(parsed.SubagentDescriptor.TypeName)
	}
	parentCopy := parentID
	return antigravityCLISubagentMeta{
		parentID:      &parentCopy,
		childID:       expectedChildID,
		role:          role,
		typeName:      typeName,
		workspaceURIs: parsed.WorkspaceURIs,
	}, true, nil
}

func (a *AntigravityCLIAdapter) buildSession(
	candidate antigravityCLICandidate,
	dbRow antigravityCLISummaryRow,
	subagentMeta antigravityCLISubagentMeta,
	childPaths []ResolvedPath,
) (DiscoveredSession, error) {
	data, err := a.fs.ReadFile(candidate.sourcePath.String())
	if err != nil {
		return DiscoveredSession{}, err
	}
	scan := scanAntigravityCLITranscriptDiscover(data)

	title := scan.title
	if title == "" {
		annotPath := filepath.Join(filepath.Clean(candidate.root.String()), antigravityDirAnnotations, candidate.id.String()+antigravityExtPbtxt)
		if rawAnnot, annotErr := a.fs.ReadFile(annotPath); annotErr == nil {
			if rawTitle := parseAntigravityPbtxtTitle(rawAnnot); rawTitle != "" {
				title = fallbackTitle(rawTitle)
			}
		}
	}

	var parentUUID *SessionID
	if subagentMeta.parentID != nil && *subagentMeta.parentID != candidate.id {
		p := *subagentMeta.parentID
		parentUUID = &p
	} else if dbRow.parentID != nil && *dbRow.parentID != candidate.id {
		p := *dbRow.parentID
		parentUUID = &p
	}

	agent := firstNonEmpty(subagentMeta.role, subagentMeta.typeName, dbRow.agentName)
	workspacePath := firstValidAntigravityFileURI(dbRow.workspaceURIs)
	if workspacePath == "" {
		workspacePath = firstValidAntigravityFileURI(subagentMeta.workspaceURIs)
	}
	var projectName string
	if workspacePath != "" {
		projectName = filepath.Base(workspacePath)
	}

	createdAt := candidate.modTime
	if scan.minTs > 0 {
		createdAt = time.UnixMilli(scan.minTs)
	} else if !dbRow.lastModified.IsZero() {
		createdAt = dbRow.lastModified
	}
	modTime := candidate.modTime
	if modTime.IsZero() && !dbRow.lastModified.IsZero() {
		modTime = dbRow.lastModified
	}

	var normalizedChildren []ResolvedPath
	if len(childPaths) > 0 {
		seenChild := make(map[string]bool, len(childPaths))
		for _, cp := range childPaths {
			cleaned := cp.String()
			if cleaned == "" || seenChild[cleaned] {
				continue
			}
			seenChild[cleaned] = true
			normalizedChildren = append(normalizedChildren, cp)
		}
		sort.Slice(normalizedChildren, func(i, j int) bool {
			return normalizedChildren[i].String() < normalizedChildren[j].String()
		})
	}

	return DiscoveredSession{
		SessionID:         candidate.id,
		Harness:           HarnessAntigravityCLI,
		SourcePath:        candidate.sourcePath,
		OriginalRoot:      candidate.root,
		SourceFormat:      SourceFormatJSONL,
		TranscriptOrigin:  TranscriptOriginFile,
		Title:             title,
		CWD:               workspacePath,
		ProjectName:       projectName,
		ParentUUID:        parentUUID,
		Agent:             agent,
		CreatedAt:         createdAt,
		ModTime:           modTime,
		SubagentPaths:     normalizedChildren,
		DiscoveryWarnings: scan.warnings,
	}, nil
}

type antigravityCLIDiscoverScan struct {
	title    string
	minTs    int64
	maxTs    int64
	warnings []DiagnosticEntry
}

func scanAntigravityCLITranscriptDiscover(data []byte) antigravityCLIDiscoverScan {
	var out antigravityCLIDiscoverScan
	data = trimLeadingUTF8BOM(data)
	scanner := newJSONLRecordScanner(data, defaults.MaxJSONLRecordBytes)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		if _, omitted := parseOmittedRecordSentinel(raw); omitted {
			continue
		}
		var rec antigravityCLIRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if ts := parseIndexTimestamp(rec.CreatedAt); ts != nil {
			if out.minTs == 0 || *ts < out.minTs {
				out.minTs = *ts
			}
			if *ts > out.maxTs {
				out.maxTs = *ts
			}
		}
		kind, ok := parseAntigravityCLIRecordType(rec.Type)
		if !ok || kind != antigravityCLIRecordUserInput {
			continue
		}
		if out.title == "" && rec.Content != nil {
			if candidate := simpleTitle(*rec.Content, HarnessAntigravityCLI); candidate != "" {
				out.title = candidate
			}
		}
	}
	if scanner.SawOversized() {
		for _, skip := range scanner.Oversized() {
			out.warnings = append(out.warnings, DiagnosticEntry{
				ErrorType:   OversizedRecordDiagnosticType,
				Location:    fmt.Sprintf("line %d", skip.Line),
				Message:     fmt.Sprintf("skipped oversized Antigravity CLI JSONL record (%d bytes > %d-byte limit)", skip.Size, defaults.MaxJSONLRecordBytes),
				Remediation: "Inspect the source line if full record capture is needed.",
			})
		}
	}
	return out
}

// ExtractMetadata reads the Antigravity CLI transcript (and any optional
// local workspace/SQLite context) to build UnifiedMetadata.
func (a *AntigravityCLIAdapter) ExtractMetadata(ctx context.Context, session DiscoveredSession) (*UnifiedMetadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := a.fs.ReadFile(session.SourcePath.String())
	if err != nil {
		return nil, fmt.Errorf("antigravity-cli metadata: read %s: %w", session.SourcePath, err)
	}

	meta := NewUnifiedMetadata()
	meta.SessionID = session.SessionID
	meta.ModelHarness = HarnessAntigravityCLI
	meta.CWD = ""
	meta.Source = SourceInfo{
		FilePath: session.SourcePath.String(),
		Format:   SourceFormatJSONL,
	}
	if err := parseAntigravityCLITranscriptMetadata(data, &meta); err != nil {
		return nil, err
	}

	var dbRow antigravityCLISummaryRow
	if root := antigravityCLIRootForSession(session); root != "" {
		dbReaders := make(map[string]*antigravitydb.Reader, 1)
		defer closeAntigravityCLISummariesReaders(dbReaders)
		if reader := a.summariesReaderForRoot(ctx, dbReaders, root); reader != nil {
			if row, lookupErr := lookupAntigravitySummaryRow(ctx, reader, session.SessionID); lookupErr == nil {
				dbRow = row
			} else {
				meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
					ErrorType:   "sqlite_read_warning",
					Location:    filepath.Join(root, antigravityFileSummariesDB),
					Message:     fmt.Sprintf("failed reading optional summaries database: %v", lookupErr),
					Remediation: "Transcript metadata was extracted; check file readability if workspace enrichment is needed.",
				})
			}
		}
	}

	if meta.Timestamp.Start == 0 {
		switch {
		case !dbRow.lastModified.IsZero():
			meta.Timestamp.Start = dbRow.lastModified.UnixMilli()
		case !session.CreatedAt.IsZero():
			meta.Timestamp.Start = session.CreatedAt.UnixMilli()
		}
	}
	if !dbRow.lastModified.IsZero() && dbRow.lastModified.UnixMilli() > meta.Timestamp.End {
		meta.Timestamp.End = dbRow.lastModified.UnixMilli()
	}
	if meta.Timestamp.End == 0 && !session.ModTime.IsZero() {
		meta.Timestamp.End = session.ModTime.UnixMilli()
	}
	if meta.Timestamp.Start > 0 && meta.Timestamp.End < meta.Timestamp.Start {
		meta.Timestamp.End = meta.Timestamp.Start
	}
	meta.Stats.DurationMs = meta.Timestamp.End - meta.Timestamp.Start

	meta.Stats.SubagentCount = len(session.SubagentPaths)
	for _, sp := range session.SubagentPaths {
		childIDStr := antigravityCLIUUIDFromSourcePath(sp)
		if childIDStr == "" {
			continue
		}
		childID, idErr := NewSessionID(childIDStr)
		if idErr != nil {
			continue
		}
		meta.Subagents = append(meta.Subagents, SubagentRef{
			SessionID:  childID,
			ParentUUID: session.SessionID,
		})
	}

	projectDir := session.CWD
	if projectDir == "" {
		projectDir = firstValidAntigravityFileURI(dbRow.workspaceURIs)
	}
	var projectName string
	if projectDir != "" {
		projectName = firstNonEmpty(session.ProjectName, filepath.Base(projectDir))
		remoteURL, _ := a.git.RemoteURL(ctx, projectDir)
		branch := ResolveGitBranch(ctx, a.git, projectDir, session.Branch)
		worktree, _ := a.git.Worktree(ctx, projectDir)
		if worktree == "" {
			worktree = projectDir
		}
		if remoteURL != "" {
			meta.Git.Remote = &remoteURL
		}
		if branch != "" {
			meta.Git.Branch = &branch
		}
		meta.Git.Worktree = &worktree

		projectHash, hostSlug, idErr := DeriveProjectIdentifiersWithGit(ctx, a.salt, a.git, remoteURL, projectDir)
		if idErr != nil {
			meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
				ErrorType:   "derive_identity_error",
				Location:    fmt.Sprintf("session %s", session.SessionID),
				Message:     fmt.Sprintf("failed to derive project identifiers: %v", idErr),
				Remediation: "Check git remote URL or workspace path.",
			})
			meta.Project = ProjectInfo{FilePath: projectDir, Name: projectName}
		} else {
			meta.Project = ProjectInfo{Hash: projectHash, FilePath: projectDir, Name: projectName}
			meta.HostSlug = hostSlug
		}
	} else {
		branch := ResolveGitBranch(ctx, a.git, "", session.Branch)
		if branch != "" {
			meta.Git.Branch = &branch
		}
		projectHash, hostSlug, idErr := DeriveProjectIdentifiers(a.salt, "", "")
		if idErr != nil {
			meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
				ErrorType:   "derive_identity_error",
				Location:    fmt.Sprintf("session %s", session.SessionID),
				Message:     fmt.Sprintf("failed to derive fallback project identifiers: %v", idErr),
				Remediation: "Verify hostname configuration.",
			})
		} else {
			meta.Project = ProjectInfo{Hash: projectHash}
			meta.HostSlug = hostSlug
		}
	}
	return &meta, nil
}

// parseAntigravityCLITranscriptMetadata scans pure JSONL transcript bytes into
// UnifiedMetadata (stats, model, timestamps, and physical-line parse warnings).
func parseAntigravityCLITranscriptMetadata(data []byte, meta *UnifiedMetadata) error {
	if meta == nil {
		return fmt.Errorf("antigravity-cli metadata: destination metadata is nil")
	}
	data = trimLeadingUTF8BOM(data)
	scanner := newJSONLRecordScanner(data, defaults.MaxJSONLRecordBytes)
	var minTs, maxTs int64

	for scanner.Scan() {
		lineNum := scanner.Line()
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		if _, omitted := parseOmittedRecordSentinel(raw); omitted {
			continue
		}
		var rec antigravityCLIRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
				ErrorType:   "parse_error",
				Location:    fmt.Sprintf("line %d", lineNum),
				Message:     fmt.Sprintf("failed to parse Antigravity CLI JSONL line %d: %v", lineNum, err),
				Remediation: "Check JSON syntax on that line of the Antigravity CLI transcript.",
			})
			continue
		}
		if ts := parseIndexTimestamp(rec.CreatedAt); ts != nil {
			if minTs == 0 || *ts < minTs {
				minTs = *ts
			}
			if *ts > maxTs {
				maxTs = *ts
			}
		}
		kind, ok := parseAntigravityCLIRecordType(rec.Type)
		if !ok {
			continue
		}
		switch kind {
		case antigravityCLIRecordUserInput:
			meta.Stats.TurnCount++
		case antigravityCLIRecordPlannerResponse:
			meta.Stats.TurnCount++
			meta.Stats.ToolCallCount += len(rec.ToolCalls)
			if modelName := strings.TrimSpace(rec.Model); modelName != "" && meta.Model == "" {
				if parsedModel, modelErr := NewModelID(modelName); modelErr == nil {
					meta.Model = parsedModel
				}
			}
			if rec.InputTokens > 0 {
				meta.Stats.TokensIn += rec.InputTokens
			}
			if rec.OutputTokens > 0 {
				meta.Stats.TokensOut += rec.OutputTokens
			}
		case antigravityCLIRecordErrorMessage:
			meta.Stats.TurnCount++
		}
	}

	if err := scanner.Err(); err != nil {
		meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
			ErrorType:   "parse_error",
			Location:    fmt.Sprintf("line %d", scanner.Line()),
			Message:     fmt.Sprintf("failed to read Antigravity CLI JSONL line %d: %v", scanner.Line(), err),
			Remediation: "Check for malformed or truncated JSONL records.",
		})
	}
	if scanner.SawOversized() {
		for _, skip := range scanner.Oversized() {
			meta.Diagnostics.Warnings = append(meta.Diagnostics.Warnings, DiagnosticEntry{
				ErrorType:   OversizedRecordDiagnosticType,
				Location:    fmt.Sprintf("line %d", skip.Line),
				Message:     fmt.Sprintf("skipped oversized Antigravity CLI JSONL record (%d bytes > %d-byte limit)", skip.Size, defaults.MaxJSONLRecordBytes),
				Remediation: "Inspect the source line if full record capture is needed.",
			})
		}
	}
	if minTs > 0 {
		meta.Timestamp.Start = minTs
	}
	if maxTs > 0 {
		meta.Timestamp.End = maxTs
	}
	return nil
}

func (a *AntigravityCLIAdapter) diagnosePath(path string, err error) {
	if diag, ok := unreadableSourceDiagnostic(HarnessAntigravityCLI, path, err); ok {
		a.diagnostics = append(a.diagnostics, diag)
		return
	}
	a.diagnostics = append(a.diagnostics, DiscoveryDiagnostic{
		Provider: HarnessAntigravityCLI,
		Code:     "antigravity_cli_source_skipped",
		Location: path,
		Summary:  "Antigravity CLI source skipped during discovery",
		Detail:   fmt.Sprintf("AntigravityCLIAdapter could not read %q: %v", path, err),
	})
}

func antigravityCLIRootForSession(session DiscoveredSession) string {
	if session.OriginalRoot != "" {
		return filepath.Clean(session.OriginalRoot.String())
	}
	cleaned := filepath.Clean(session.SourcePath.String())
	// Expected layout: <root>/brain/<uuid>/.system_generated/logs/<file>.jsonl
	logsDir := filepath.Dir(cleaned)
	sysDir := filepath.Dir(logsDir)
	uuidDir := filepath.Dir(sysDir)
	brainDir := filepath.Dir(uuidDir)
	if filepath.Base(logsDir) == antigravityDirLogs &&
		filepath.Base(sysDir) == antigravityDirSystemGenerated &&
		filepath.Base(brainDir) == antigravityDirBrain {
		return filepath.Dir(brainDir)
	}
	return ""
}

func antigravityCLIUUIDFromSourcePath(path ResolvedPath) string {
	cleaned := filepath.Clean(path.String())
	uuidDir := filepath.Dir(filepath.Dir(filepath.Dir(cleaned)))
	name := filepath.Base(uuidDir)
	if antigravityCLIUUIDPattern.MatchString(name) {
		return name
	}
	return ""
}

func parseAntigravityPbtxtTitle(data []byte) string {
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		value, ok := strings.CutPrefix(trimmed, "title:")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return ""
		}
		if unquoted, err := strconv.Unquote(value); err == nil {
			return strings.TrimSpace(unquoted)
		}
		return strings.TrimSpace(strings.Trim(value, `"`))
	}
	return ""
}

func decodeAntigravityWorkspaceURIsJSON(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var uris []string
	if err := json.Unmarshal([]byte(trimmed), &uris); err != nil {
		return nil
	}
	return uris
}

type antigravityURIScheme string

const antigravityURISchemeFile antigravityURIScheme = "file"

func firstValidAntigravityFileURI(uris []string) string {
	for _, raw := range uris {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		parsed, err := url.Parse(trimmed)
		if err != nil || antigravityURIScheme(parsed.Scheme) != antigravityURISchemeFile || parsed.Host != "" {
			continue
		}
		if !filepath.IsAbs(parsed.Path) {
			continue
		}
		return filepath.Clean(parsed.Path)
	}
	return ""
}

func parseAntigravityCLITime(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		antigravityTimeLayoutFull,
		antigravityTimeLayoutZone,
		antigravityTimeLayoutSec,
	} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed, true
		}
	}
	if parsed, err := time.ParseInLocation(antigravityTimeLayoutPlain, trimmed, time.UTC); err == nil {
		return parsed, true
	}
	return time.Time{}, false
}

func containsResolvedPath(paths []ResolvedPath, target ResolvedPath) bool {
	cleaned := filepath.Clean(target.String())
	for _, p := range paths {
		if filepath.Clean(p.String()) == cleaned {
			return true
		}
	}
	return false
}

func (a *AntigravityCLIAdapter) summariesReaderForRoot(ctx context.Context, cache map[string]*antigravitydb.Reader, root string) *antigravitydb.Reader {
	cleanRoot := filepath.Clean(root)
	if reader, ok := cache[cleanRoot]; ok {
		return reader
	}
	dbPath := filepath.Join(cleanRoot, antigravityFileSummariesDB)
	info, err := a.fs.Stat(dbPath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			a.diagnosePath(dbPath, err)
		}
		cache[cleanRoot] = nil
		return nil
	}
	if info.IsDir() {
		cache[cleanRoot] = nil
		return nil
	}
	// Ensure MemFS tests never read an accidental host path sharing the same name.
	osInfo, osErr := os.Stat(dbPath)
	if osErr != nil || osInfo.IsDir() || osInfo.Size() != info.Size() {
		cache[cleanRoot] = nil
		return nil
	}

	reader, err := antigravitydb.OpenReader(ctx, dbPath, antigravitySQLiteBusyTimeout)
	if err != nil {
		a.diagnosePath(dbPath, err)
		cache[cleanRoot] = nil
		return nil
	}
	cache[cleanRoot] = reader
	return reader
}

func closeAntigravityCLISummariesReaders(readers map[string]*antigravitydb.Reader) {
	for _, reader := range readers {
		if reader != nil {
			_ = reader.Close()
		}
	}
}

func lookupAntigravitySummaryRow(ctx context.Context, reader *antigravitydb.Reader, id SessionID) (antigravityCLISummaryRow, error) {
	if reader == nil {
		return antigravityCLISummaryRow{}, nil
	}
	raw, found, err := reader.Lookup(ctx, id.String())
	if err != nil || !found {
		return antigravityCLISummaryRow{}, err
	}
	var row antigravityCLISummaryRow
	row.workspaceURIs = decodeAntigravityWorkspaceURIsJSON(raw.WorkspaceURIsRaw)
	rawParent := strings.TrimSpace(raw.ParentConversationID)
	if antigravityCLIUUIDPattern.MatchString(rawParent) {
		if pid, pidErr := NewSessionID(rawParent); pidErr == nil && pid != id {
			row.parentID = &pid
		}
	}
	row.agentName = strings.TrimSpace(raw.AgentName)
	if ts, ok := parseAntigravityCLITime(raw.LastModifiedTime); ok {
		row.lastModified = ts
	}
	return row, nil
}
