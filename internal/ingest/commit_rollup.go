package ingest

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
)

// Child-session commit roll-up.
//
// A parent session must end up publishable, and matchable to a pull request,
// with a commit its subagent session made. The mechanism chosen is the
// publication's association surface, not a rewrite of stored capture evidence:
//
//   - A child session's commits are not source facts of the parent transcript.
//     Deriving them into the parent's GitContext.Commits at extraction time
//     would make stored metadata a function of data the store already holds,
//     and a re-ingest of one side could not repair the other.
//   - The durable association ledger (session_commit_associations) is
//     append-only and already feeds publications:
//     sqlListCurrentSessionCommitAssociations publishes the ledger rows whose
//     hash is in the session's CURRENT commit projection. So a parent is
//     published with a child's commit exactly when that commit is in the
//     parent's projection.
//
// The pass therefore only maintains projections: after a harvest's write stage,
// every installed session (a) pulls the stored commit projections of its
// children into its own, and (b) pushes its own into its stored parent's. Both
// directions go through WriteSessionCommitProjection with preserveExisting=true,
// which preserves bindings and artifact identity while keeping the ledger
// append-only; hashes already present are skipped, so a steady-state harvest
// writes nothing. A child whose project resolved no canonical remote
// contributes nothing: its commits carry no repository identity, and
// attributing them to the parent's remote would mislabel them.
//
// Roll-up failures are diagnostics, never fatal: commits remain recorded on
// the session that made them either way.

// ChildCommitSession names one stored child session of a parent together with
// the canonical repository that child's project resolved.
type ChildCommitSession struct {
	SessionID SessionID
	Remote    string
}

// SessionChildCommitsReader reads the stored children of one parent with the
// canonical repository each child worked in.
type SessionChildCommitsReader interface {
	ChildCommitSessions(context.Context, SessionID) ([]ChildCommitSession, error)
}

// SessionCommitFamilyStore is the store surface the child-commit roll-up pass
// needs: read stored metadata (the session remote), read the stored family,
// and merge commit projections across family members.
type SessionCommitFamilyStore interface {
	StoredMetadataReader
	SessionChildCommitsReader
	SessionCommitProjectionStore
}

// rollUpChildSessionCommits moves commit bindings between the sessions this
// run installed and their stored family. It runs after the write stage on
// every harvest that installed a pair.
func (p *Pipeline) rollUpChildSessionCommits(ctx context.Context, results []SessionResult) {
	if p.store == nil || p.config.DryRun {
		return
	}
	family, ok := p.store.(SessionCommitFamilyStore)
	if !ok {
		return
	}
	// The family members are the sessions whose write path actually installed
	// a pair this run; a session that was queued and settled without a write
	// has no projection change to reconcile.
	installed := make([]SessionResult, 0, len(results))
	seen := make(map[SessionID]struct{}, len(results))
	for i := range results {
		if results[i].Error != nil || results[i].OutputPath == "" {
			continue
		}
		if _, duplicate := seen[results[i].SessionID]; duplicate {
			continue
		}
		seen[results[i].SessionID] = struct{}{}
		installed = append(installed, results[i])
	}
	if len(installed) == 0 {
		return
	}
	// A scoped run rolls up only sessions it may touch. The upkeep set is the
	// same one the SQL scope and the in-memory gate use, so a session rolled
	// up is always a session this run was going to maintain anyway.
	upkeep, scoped := p.runStoreScope().Narrowed()
	upkeepSet := make(map[SessionID]struct{}, len(upkeep))
	for _, id := range upkeep {
		upkeepSet[id] = struct{}{}
	}
	sort.Slice(installed, func(i, j int) bool {
		return installed[i].SessionID < installed[j].SessionID
	})
	for _, result := range installed {
		if scoped {
			if _, inUpkeep := upkeepSet[result.SessionID]; !inUpkeep {
				continue
			}
		}
		p.pullChildCommitsIntoParent(ctx, family, result.SessionID)
		if result.ParentUUID != nil && *result.ParentUUID != result.SessionID {
			p.pushSessionCommitsIntoParent(ctx, family, result.SessionID, *result.ParentUUID)
		}
	}
}

// pullChildCommitsIntoParent merges the commit projections of the stored
// children of one session into that session's own projection.
func (p *Pipeline) pullChildCommitsIntoParent(ctx context.Context, family SessionCommitFamilyStore, parentID SessionID) {
	known, err := family.ListSessionCommits(ctx, parentID)
	if err != nil {
		p.reportSessionDiagnostic(parentID, DiagnosticEntry{
			ErrorType:   "child_commit_rollup_failed",
			Location:    string(parentID),
			Message:     "child commit roll-up could not read the recorded commits of session " + string(parentID) + ": " + err.Error(),
			Remediation: "Restore database access and re-run 'peasant open --session " + string(parentID) + "'.",
		})
		return
	}
	knownHashes := make(map[string]struct{}, len(known))
	for _, commit := range known {
		knownHashes[commit.Hash] = struct{}{}
	}
	missing, _ := p.collectChildCommitsForParent(ctx, family, parentID, knownHashes)
	p.mergeRolledUpCommits(ctx, family, parentID, missing)
}

func (p *Pipeline) collectChildCommitsForParent(ctx context.Context, family SessionCommitFamilyStore, parentID SessionID, knownHashes map[string]struct{}) (missing []CommitInfo, complete bool) {
	children, err := family.ChildCommitSessions(ctx, parentID)
	if err != nil {
		p.reportSessionDiagnostic(parentID, DiagnosticEntry{
			ErrorType:   "child_commit_rollup_failed",
			Location:    string(parentID),
			Message:     "child commit roll-up could not list the stored children of session " + string(parentID) + ": " + err.Error(),
			Remediation: "Restore database access and re-run 'peasant open --session " + string(parentID) + "'. The children's commits stay recorded on the child sessions.",
		})
		return nil, false
	}
	if len(children) == 0 {
		return nil, true
	}
	parentRemote := p.storedSessionRemote(ctx, family, parentID)
	complete = true
	missing = make([]CommitInfo, 0, len(children))
	for _, child := range children {
		if child.SessionID == parentID {
			continue
		}
		childCommits, err := family.ListSessionCommits(ctx, child.SessionID)
		if err != nil {
			complete = false
			p.reportSessionDiagnostic(parentID, DiagnosticEntry{
				ErrorType:   "child_commit_rollup_failed",
				Location:    string(child.SessionID),
				Message:     "child commit roll-up could not read the recorded commits of child session " + string(child.SessionID) + ": " + err.Error(),
				Remediation: "Restore database access and re-run 'peasant open --session " + string(parentID) + "'.",
			})
			continue
		}
		missing = appendMissingChildCommits(missing, knownHashes, childCommits, child.Remote, parentRemote)
	}
	return missing, complete
}

// pushSessionCommitsIntoParent merges one installed child session's commits
// into its stored parent's projection and continues up the ancestor chain while
// each parent receives new commits (with cycle protection). A parent the store
// does not know yet is skipped silently: when that parent is installed by a
// later harvest, the parent side of this pass pulls the child's commits.
func (p *Pipeline) pushSessionCommitsIntoParent(ctx context.Context, family SessionCommitFamilyStore, childID, parentID SessionID) {
	visited := map[SessionID]struct{}{childID: {}}
	for parentID != "" {
		if _, seen := visited[parentID]; seen {
			return
		}
		visited[parentID] = struct{}{}

		parentMetaData, err := family.ReadStoredMetadata(ctx, parentID)
		if err != nil {
			p.reportSessionDiagnostic(childID, DiagnosticEntry{
				ErrorType:   "child_commit_rollup_failed",
				Location:    string(childID),
				Message:     "child commit roll-up could not read stored parent session " + string(parentID) + ": " + err.Error(),
				Remediation: "Restore database access and re-run 'peasant open --session " + string(parentID) + "'.",
			})
			return
		}
		if len(parentMetaData) == 0 {
			return
		}
		childRemote := p.storedSessionRemote(ctx, family, childID)
		known, err := family.ListSessionCommits(ctx, parentID)
		if err != nil {
			p.reportSessionDiagnostic(childID, DiagnosticEntry{
				ErrorType:   "child_commit_rollup_failed",
				Location:    string(childID),
				Message:     "child commit roll-up could not read the recorded commits of parent session " + string(parentID) + ": " + err.Error(),
				Remediation: "Restore database access and re-run 'peasant open --session " + string(parentID) + "'.",
			})
			return
		}
		knownHashes := make(map[string]struct{}, len(known))
		for _, commit := range known {
			knownHashes[commit.Hash] = struct{}{}
		}
		own, err := family.ListSessionCommits(ctx, childID)
		if err != nil {
			p.reportSessionDiagnostic(childID, DiagnosticEntry{
				ErrorType:   "child_commit_rollup_failed",
				Location:    string(childID),
				Message:     "child commit roll-up could not read the recorded commits of child session " + string(childID) + ": " + err.Error(),
				Remediation: "Restore database access and re-run 'peasant open --session " + string(parentID) + "'.",
			})
			return
		}
		if len(own) == 0 {
			return
		}
		var parentMeta UnifiedMetadata
		parentRemote := ""
		if json.Unmarshal(parentMetaData, &parentMeta) == nil && parentMeta.Git.Remote != nil {
			parentRemote = *parentMeta.Git.Remote
		}
		missing := appendMissingChildCommits(make([]CommitInfo, 0, len(own)), knownHashes, own, childRemote, parentRemote)
		if !p.mergeRolledUpCommits(ctx, family, parentID, missing) || parentMeta.ParentUUID == nil {
			return
		}
		childID = parentID
		parentID = *parentMeta.ParentUUID
	}
}

func appendMissingChildCommits(missing []CommitInfo, knownHashes map[string]struct{}, commits []CommitInfo, childRemote, parentRemote string) []CommitInfo {
	for _, commit := range commits {
		if _, recorded := knownHashes[commit.Hash]; recorded {
			continue
		}
		if commit.Repository == "" {
			if childRemote == "" {
				continue
			}
			if parentRemote == "" || NormalizeRemoteForMatch(childRemote) != NormalizeRemoteForMatch(parentRemote) {
				commit.Repository = childRemote
			}
		}
		knownHashes[commit.Hash] = struct{}{}
		missing = append(missing, commit)
	}
	return missing
}

// mergeRolledUpCommits applies one roll-up merge, reporting a diagnostic when
// the store refuses it. An empty set writes nothing, so a steady-state
// harvest never rewrites a projection or clears an artifact digest.
func (p *Pipeline) mergeRolledUpCommits(ctx context.Context, family SessionCommitFamilyStore, parentID SessionID, commits []CommitInfo) bool {
	if len(commits) == 0 {
		return false
	}
	if err := family.WriteSessionCommitProjection(ctx, parentID, commits, true); err != nil {
		p.reportSessionDiagnostic(parentID, DiagnosticEntry{
			ErrorType:   "child_commit_rollup_failed",
			Location:    string(parentID),
			Message:     "child commit roll-up could not merge " + strconv.Itoa(len(commits)) + " commits into session " + string(parentID) + ": " + err.Error(),
			Remediation: "Restore database access and re-run 'peasant open --session " + string(parentID) + "'.",
		})
		return false
	}
	return true
}

// storedSessionRemote reads the git remote stored metadata records for one
// session, empty when the session has no stored metadata or no remote.
func (p *Pipeline) storedSessionRemote(ctx context.Context, family StoredMetadataReader, sessionID SessionID) string {
	data, err := family.ReadStoredMetadata(ctx, sessionID)
	if err != nil || len(data) == 0 {
		return ""
	}
	return remoteFromMetadataJSON(data)
}

func remoteFromMetadataJSON(data []byte) string {
	var meta UnifiedMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return ""
	}
	if meta.Git.Remote == nil {
		return ""
	}
	return *meta.Git.Remote
}
