package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/antigravitydb"
	"github.com/peasant-labs/peasant/internal/defaults"
)

// recentHeaderSizes are the header reads tried in order. The first holds the
// header of almost every transcript. The second is for one that opens with a
// long instruction text or a pasted image.
var recentHeaderSizes = [...]int{64 << 10, codexHeaderLimit}

// readRecentHeader hands growing prefixes of a transcript to parse until parse
// finds what it needs or the whole file was given.
func readRecentHeader(fsys FileSystem, path string, parse func(header []byte) bool) bool {
	for _, size := range recentHeaderSizes {
		header, err := codexReadHeader(fsys, path, size)
		if err != nil {
			return false
		}
		if parse(header) {
			return true
		}
		if len(header) < size {
			return false
		}
	}
	return false
}

// listRecentDir reads one directory. A directory that does not exist holds
// nothing: most people have one or two of the supported harnesses.
func listRecentDir(fsys FileSystem, dir string) ([]os.DirEntry, error) {
	entries, err := fsys.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

// ListRecentSessions names Claude Code's main sessions. The sessions of one
// project directory started in one folder, so one transcript's folder answers
// for the directory. Subagent transcripts lie under their main session's
// directory, and the newest of them counts as that session's activity.
func (a *ClaudeAdapter) ListRecentSessions(ctx context.Context, cfg SourceConfig, near func(string) bool) ([]RecentSession, error) {
	var sessions []RecentSession
	for _, root := range cfg.Paths {
		projects, err := listRecentDir(a.fs, root.String())
		if err != nil {
			return sessions, err
		}
		for _, project := range projects {
			if err := ctx.Err(); err != nil {
				return sessions, err
			}
			if !project.IsDir() {
				continue
			}
			dir := filepath.Join(root.String(), project.Name())
			entries, err := listRecentDir(a.fs, dir)
			if err != nil {
				return sessions, err
			}
			var transcripts []RecentSession
			for _, entry := range entries {
				id, err := NewSessionID(strings.TrimSuffix(entry.Name(), defaults.ExtJSONL.String()))
				if err != nil || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), defaults.ExtJSONL.String()) {
					continue
				}
				transcripts = append(transcripts, RecentSession{Harness: HarnessClaudeCode, ID: id, Path: ResolvedPath(filepath.Join(dir, entry.Name()))})
			}
			if near != nil && !a.claudeProjectNear(transcripts, near) {
				continue
			}
			for _, session := range transcripts {
				info, err := a.fs.Stat(session.Path.String())
				if err != nil {
					continue
				}
				session.Activity = info.ModTime()
				if latest := a.claudeSubagentActivity(filepath.Join(dir, session.ID.String())); latest.After(session.Activity) {
					session.Activity = latest
				}
				sessions = append(sessions, session)
			}
		}
	}
	return sessions, nil
}

// claudeProjectNear asks near about the folder a project directory's sessions
// started in. The first transcript that records a folder answers.
func (a *ClaudeAdapter) claudeProjectNear(transcripts []RecentSession, near func(string) bool) bool {
	for _, transcript := range transcripts {
		if folder := a.claudeStartFolder(transcript.Path); folder != "" {
			return near(folder)
		}
	}
	return false
}

// claudeSubagentActivity is the newest write to a subagent transcript of the
// session sessionDir belongs to, or the zero time when it started none.
func (a *ClaudeAdapter) claudeSubagentActivity(sessionDir string) time.Time {
	subagents := filepath.Join(sessionDir, defaults.DirSubagents.String())
	dirs := []string{subagents}
	runs, _ := a.fs.ReadDir(filepath.Join(subagents, defaults.ClaudeDirWorkflows.String()))
	for _, run := range runs {
		if run.IsDir() && isClaudeWorkflowRun(run.Name()) {
			dirs = append(dirs, filepath.Join(subagents, defaults.ClaudeDirWorkflows.String(), run.Name()))
		}
	}
	var latest time.Time
	for _, dir := range dirs {
		entries, _ := a.fs.ReadDir(dir)
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), defaults.ExtJSONL.String()) {
				continue
			}
			if info, err := entry.Info(); err == nil && info.ModTime().After(latest) {
				latest = info.ModTime()
			}
		}
	}
	return latest
}

// claudeStartFolder is the first working folder a transcript records.
func (a *ClaudeAdapter) claudeStartFolder(path ResolvedPath) string {
	folder := ""
	readRecentHeader(a.fs, path.String(), func(header []byte) bool {
		scanner := newJSONLRecordScanner(header, defaults.MaxJSONLRecordBytes)
		for folder == "" && scanner.Scan() {
			var line struct {
				CWD string `json:"cwd"`
			}
			if !isClaudeBookkeepingLine(scanner.Bytes()) && json.Unmarshal(scanner.Bytes(), &line) == nil {
				folder = line.CWD
			}
		}
		return folder != ""
	})
	return folder
}

// DescribeRecentSession reads a subagent's main session from its path, and a
// main session's folder from the first record that names one. A file with no
// folder holds no conversation.
func (a *ClaudeAdapter) DescribeRecentSession(_ context.Context, session RecentSession) (RecentSession, bool) {
	parsed, ok := parseClaudeTranscriptPath(session.Path)
	if !ok {
		return session, false
	}
	session.ID, session.Parent, session.Described = parsed.id, parsed.parent, true
	if session.Parent != "" {
		return session, true
	}
	session.Folder = a.claudeStartFolder(session.Path)
	return session, session.Folder != ""
}

// ListRecentSessions names every rollout file. Its name holds the session id.
func (a *CodexAdapter) ListRecentSessions(ctx context.Context, cfg SourceConfig, _ func(string) bool) ([]RecentSession, error) {
	var sessions []RecentSession
	for _, root := range cfg.Paths {
		sources, _, err := a.enumerateCodexRollouts(ctx, root)
		if err != nil {
			return sessions, err
		}
		for _, source := range sources {
			name, _ := codexSessionIDFromFilename(filepath.Base(source.path.String()))
			id, err := NewSessionID(name)
			if err != nil {
				continue
			}
			info, err := a.fs.Stat(source.path.String())
			if err != nil {
				continue
			}
			sessions = append(sessions, RecentSession{Harness: HarnessCodex, ID: id, Path: source.path, Activity: info.ModTime()})
		}
	}
	return sessions, nil
}

// DescribeRecentSession reads the rollout's first record, which holds the folder
// and the thread that started this one. Codex runs a review or a compaction in a
// subagent thread that names no parent: it is nobody's main session, so it is
// reported as no session.
func (a *CodexAdapter) DescribeRecentSession(_ context.Context, session RecentSession) (RecentSession, bool) {
	subagent := false
	session.Described = readRecentHeader(a.fs, session.Path.String(), func(header []byte) bool {
		scanner := newJSONLRecordScanner(header, defaults.MaxJSONLRecordBytes)
		if !scanner.Scan() {
			return false
		}
		// The record also holds the instructions Codex gave the model, which can
		// be long, so it is decoded once for everything needed here.
		var line struct {
			Type    string `json:"type"`
			Payload struct {
				CWD            string          `json:"cwd"`
				ParentThreadID string          `json:"parent_thread_id"`
				Source         json.RawMessage `json:"source"`
			} `json:"payload"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil || line.Type != codexTypeSessionMeta {
			return false
		}
		native := codexNativeSessionMeta{ParentThreadID: line.Payload.ParentThreadID, Source: line.Payload.Source}
		session.Folder = line.Payload.CWD
		session.Parent, _ = NewSessionID(native.nativeParentThreadID())
		subagent = codexSourceIsSubagent(native.Source)
		return session.Folder != ""
	})
	return session, session.Described && (session.Parent != "" || !subagent)
}

// codexSourceIsSubagent reports whether a session_meta source is the subagent
// form. A main session's source is a plain string.
func codexSourceIsSubagent(source json.RawMessage) bool {
	var form struct {
		Subagent json.RawMessage `json:"subagent"`
	}
	return json.Unmarshal(source, &form) == nil && len(form.Subagent) > 0
}

// ListRecentSessions names Cursor's main sessions. Cursor records no folder in a
// transcript, so the workspace directory's name is the only evidence.
func (a *CursorAdapter) ListRecentSessions(ctx context.Context, cfg SourceConfig, near func(string) bool) ([]RecentSession, error) {
	var sessions []RecentSession
	for _, root := range cfg.Paths {
		sources, err := a.enumerateCursorRoot(ctx, root)
		if err != nil {
			return sessions, err
		}
		folders := make(map[string]string)
		mains := make(map[SessionID]int)
		for _, source := range sources {
			folder, ok := folders[source.workspace]
			if !ok {
				folder, _ = a.decodeCursorWorkspace(root.String(), source.workspace)
				folders[source.workspace] = folder
			}
			if near != nil && !near(folder) {
				continue
			}
			info, err := a.fs.Stat(source.path)
			if err != nil {
				continue
			}
			if source.parent != nil {
				// The walk returns main sessions first.
				if main, ok := mains[*source.parent]; ok && info.ModTime().After(sessions[main].Activity) {
					sessions[main].Activity = info.ModTime()
				}
				continue
			}
			mains[source.id] = len(sessions)
			sessions = append(sessions, RecentSession{
				Harness: HarnessCursor, ID: source.id, Path: ResolvedPath(source.path),
				Activity: info.ModTime(), Folder: folder, Described: true,
			})
		}
	}
	return sessions, nil
}

// DescribeRecentSession reads the workspace and a subagent's main session from
// the path.
func (a *CursorAdapter) DescribeRecentSession(_ context.Context, session RecentSession) (RecentSession, bool) {
	parsed, ok := parseCursorSourcePath(session.Path.String())
	if !ok {
		return session, false
	}
	session.ID, session.Parent, session.Described = parsed.ID, parsed.ParentID, true
	session.Folder, _ = a.decodeCursorWorkspace(parsed.Root, parsed.Workspace)
	return session, true
}

// ListRecentSessions reads the session tables of each OpenCode database, one
// bounded page at a time, and the names of the older JSON session files. No
// message is read.
func (a *OpenCodeAdapter) ListRecentSessions(ctx context.Context, cfg SourceConfig, _ func(string) bool) ([]RecentSession, error) {
	if a.candidateInitErr != nil {
		return nil, a.candidateInitErr
	}
	var sessions []RecentSession
	inDatabase := make(map[SessionID]bool)
	for _, candidate := range a.resolveOpenCodeCandidateSources(cfg.Paths) {
		if candidate.Kind != OpenCodeSourceSQLite {
			continue
		}
		if _, err := a.fs.Stat(candidate.Path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := a.withOpenCodeSQLiteSource(ctx, candidate.Path, func(source OpenCodeSQLiteSource) error {
			return eachOpenCodeRecentSession(ctx, source, ResolvedPath(candidate.Path), func(session RecentSession) {
				if !inDatabase[session.ID] {
					inDatabase[session.ID] = true
					sessions = append(sessions, session)
				}
			})
		})
		if err != nil {
			return sessions, err
		}
	}
	for _, root := range cfg.Paths {
		for _, source := range a.enumerateOpenCodeLegacyJSONRoot(ctx, root) {
			id, err := NewSessionID(strings.TrimSuffix(filepath.Base(source.path), defaults.ExtJSON.String()))
			// OpenCode leaves these files behind when it moves a session into
			// its database, and the database is then the live copy.
			if err != nil || inDatabase[id] {
				continue
			}
			info, err := a.fs.Stat(source.path)
			if err != nil {
				continue
			}
			sessions = append(sessions, RecentSession{Harness: HarnessOpenCode, ID: id, Path: ResolvedPath(source.path), Activity: info.ModTime()})
		}
	}
	return sessions, nil
}

// eachOpenCodeRecentSession visits every row of the preferred session table, and
// then of the older one when both exist.
func eachOpenCodeRecentSession(ctx context.Context, source OpenCodeSQLiteSource, path ResolvedPath, visit func(RecentSession)) error {
	pageSize, err := NewOpenCodeCurrentPageSize(MaxOpenCodeCurrentPageSize)
	if err != nil {
		return err
	}
	for _, selection := range []OpenCodeSessionRecordSelection{OpenCodeSessionRecordsPreferred, OpenCodeSessionRecordsLegacy} {
		request := OpenCodeSessionRecordPageRequest{Selection: selection, PageSize: pageSize}
		for {
			page, err := source.SessionRecords(ctx, request)
			if err != nil {
				return fmt.Errorf("read the session table: %w", err)
			}
			for _, record := range page.Records {
				if session, ok := openCodeRecentSession(record, path); ok {
					visit(session)
				}
			}
			if page.Next == nil {
				if page.Table != OpenCodeSessionTableV2 {
					return nil
				}
				break
			}
			request.After = page.Next
		}
	}
	return nil
}

func openCodeRecentSession(record OpenCodeSessionRecord, path ResolvedPath) (RecentSession, bool) {
	id, err := NewSessionID(record.SessionID.String())
	if err != nil {
		return RecentSession{}, false
	}
	parent := SessionID("")
	if raw := record.ParentID.String(); raw != "" && raw != id.String() {
		if parent, err = NewSessionID(raw); err != nil {
			return RecentSession{}, false
		}
	}
	return RecentSession{
		Harness: HarnessOpenCode, ID: id, Path: path, Folder: record.Directory, Parent: parent,
		Activity: time.UnixMilli(max(record.TimeUpdated, record.TimeCreated)), Described: true,
	}, true
}

// DescribeRecentSession reads one session row, or one older JSON session file.
func (a *OpenCodeAdapter) DescribeRecentSession(ctx context.Context, session RecentSession) (RecentSession, bool) {
	if filepath.Ext(session.Path.String()) == defaults.ExtJSON.String() {
		source, ok := a.readOpenCodeLegacyJSONSource(session.Path.String(), "")
		if !ok {
			return session, false
		}
		session.ID, session.Folder, session.Parent, session.Described = source.ID, source.Directory, source.Parent, true
		return session, true
	}
	linkID, err := NewOpenCodeSessionLinkID(session.ID.String())
	if err != nil {
		return session, false
	}
	pageSize, err := NewOpenCodeCurrentPageSize(1)
	if err != nil {
		return session, false
	}
	found := false
	err = a.withOpenCodeSQLiteSource(ctx, session.Path.String(), func(source OpenCodeSQLiteSource) error {
		for _, selection := range []OpenCodeSessionRecordSelection{OpenCodeSessionRecordsPreferred, OpenCodeSessionRecordsLegacy} {
			page, err := source.SessionRecords(ctx, OpenCodeSessionRecordPageRequest{Selection: selection, PageSize: pageSize, SessionID: &linkID})
			if err != nil {
				return err
			}
			for _, record := range page.Records {
				if row, ok := openCodeRecentSession(record, session.Path); ok && row.ID == session.ID {
					session, found = row, true
					return nil
				}
			}
			if page.Table != OpenCodeSessionTableV2 {
				return nil
			}
		}
		return nil
	})
	return session, err == nil && found
}

// ListRecentSessions names Pi's session files. The id is inside each file.
func (a *PiAdapter) ListRecentSessions(_ context.Context, cfg SourceConfig, _ func(string) bool) ([]RecentSession, error) {
	var sessions []RecentSession
	for _, root := range cfg.Paths {
		paths, err := a.candidatePaths(root.String())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return sessions, err
		}
		for _, path := range paths {
			info, err := a.fs.Stat(path)
			if err != nil {
				continue
			}
			sessions = append(sessions, RecentSession{Harness: HarnessPi, Path: ResolvedPath(path), Activity: info.ModTime()})
		}
	}
	return sessions, nil
}

// DescribeRecentSession reads the file's header record. Pi starts no subagent
// sessions, and the parentSession of a header names the session it was forked
// from, so every Pi session is a main session.
func (a *PiAdapter) DescribeRecentSession(_ context.Context, session RecentSession) (RecentSession, bool) {
	session.Described = readRecentHeader(a.fs, session.Path.String(), func(data []byte) bool {
		scanner := newJSONLRecordScanner(data, defaults.MaxJSONLRecordBytes)
		if !scanner.Scan() {
			return false
		}
		var header struct {
			Type piEntryType `json:"type"`
			ID   string      `json:"id"`
			CWD  string      `json:"cwd"`
		}
		if json.Unmarshal(scanner.Bytes(), &header) != nil || header.Type != piSession {
			return false
		}
		id, err := NewSessionID(header.ID)
		if err != nil {
			return false
		}
		session.ID, session.Folder = id, header.CWD
		return true
	})
	return session, session.Described
}

// ListRecentSessions names Strike's transcript files. The sidecar beside each
// one is written while the session runs, so its time counts too.
func (a *StrikeAdapter) ListRecentSessions(ctx context.Context, cfg SourceConfig, _ func(string) bool) ([]RecentSession, error) {
	var sessions []RecentSession
	for _, root := range cfg.Paths {
		sources, err := a.enumerateStrikeRoot(ctx, root)
		if err != nil {
			return sessions, err
		}
		for _, source := range sources {
			info, err := a.fs.Stat(source.path)
			if err != nil {
				continue
			}
			session := RecentSession{Harness: HarnessStrike, ID: source.id, Path: ResolvedPath(source.path), Activity: info.ModTime()}
			if sidecar, err := a.fs.Stat(strikeSidecarPath(source.path)); err == nil && sidecar.ModTime().After(session.Activity) {
				session.Activity = sidecar.ModTime()
			}
			sessions = append(sessions, session)
		}
	}
	return sessions, nil
}

// DescribeRecentSession reads the session's sidecar, which holds the folder and
// the parent.
func (a *StrikeAdapter) DescribeRecentSession(_ context.Context, session RecentSession) (RecentSession, bool) {
	sidecar, err := a.readStrikeSidecar(session.Path.String())
	if err != nil {
		return session, false
	}
	session.Folder, session.Described = sidecar.worktreePath(), true
	if parent := strikeParent(sidecar); parent != nil && *parent != session.ID {
		session.Parent = *parent
	}
	return session, true
}

// ListRecentSessions names the Antigravity CLI sessions. The folder and the
// parent come from its summaries database and from the descriptor files a parent
// keeps for its subagents, so no transcript is opened.
func (a *AntigravityCLIAdapter) ListRecentSessions(ctx context.Context, cfg SourceConfig, _ func(string) bool) ([]RecentSession, error) {
	candidates, err := a.collectCandidates(ctx, cfg.Paths)
	if err != nil {
		return nil, err
	}
	readers := make(map[string]*antigravitydb.Reader)
	defer closeAntigravityCLISummariesReaders(readers)
	children := make(map[SessionID]antigravityCLISubagentMeta)
	for _, candidate := range candidates {
		metas, _ := a.readSubagentDir(candidate.root.String(), candidate.id)
		for _, meta := range metas {
			if _, named := children[meta.childID]; !named && meta.childID != candidate.id {
				children[meta.childID] = meta
			}
		}
	}
	sessions := make([]RecentSession, 0, len(candidates))
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return sessions, err
		}
		reader, err := a.summariesReaderForRoot(ctx, readers, candidate.root.String())
		if err != nil {
			return sessions, err
		}
		row, err := lookupAntigravitySummaryRow(ctx, reader, candidate.id)
		if err != nil {
			return sessions, err
		}
		meta := children[candidate.id]
		session := RecentSession{
			Harness: HarnessAntigravityCLI, ID: candidate.id, Path: candidate.sourcePath, Activity: candidate.modTime,
			Folder: firstValidAntigravityFileURI(row.workspaceURIs), Described: true,
		}
		if session.Folder == "" {
			session.Folder = firstValidAntigravityFileURI(meta.workspaceURIs)
		}
		if meta.parentID != nil {
			session.Parent = *meta.parentID
		} else if row.parentID != nil {
			session.Parent = *row.parentID
		}
		sessions = append(sessions, session)
	}
	return sessions, nil
}

// DescribeRecentSession reports false: the parent can be named only by another
// session's descriptor, so a single source is answered from the list, which
// describes every session.
func (a *AntigravityCLIAdapter) DescribeRecentSession(_ context.Context, session RecentSession) (RecentSession, bool) {
	return session, session.Described
}
