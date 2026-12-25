package discovery

import (
	"sort"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
)

const (
	// DefaultSourceTurnsCacheSize is how many parsed sessions a preview reader
	// keeps. The selection tree previews one row at a time.
	DefaultSourceTurnsCacheSize = 4
)

// PreviewKind identifies the non-session row a preview describes.
type PreviewKind uint8

const (
	PreviewUnknown PreviewKind = iota
	PreviewProject
	PreviewBranch
	// PreviewGroup is a group of sessions that no project holds.
	PreviewGroup
)

// PreviewContext is the resolved repository metadata shown for a project, group
// or branch row. Project is the name of a group when the row is one. It is built
// from the same forest the selection tree renders.
type PreviewContext struct {
	Kind           PreviewKind
	Project        string
	Harnesses      []string
	Remotes        []string
	GitDirectories []string
	ClonePaths     []string
	Branches       []string
	Branch         string
	SessionCount   int
	// LastUsed is when the newest of its sessions was last used, and Folder is
	// where that session ran.
	LastUsed time.Time
	Folder   string
}

// GitBranchCount is how many Git branches the row covers. The row for sessions
// without a Git branch is not one.
func (c PreviewContext) GitBranchCount() int {
	count := 0
	for _, branch := range c.Branches {
		if branch != branchlessPlaceholder {
			count++
		}
	}
	return count
}

// PreviewContexts returns project, group and branch metadata keyed by node ID. It
// does not rerun Git and does not reconstruct identity from display labels.
func PreviewContexts(forest onboarding.Forest) map[string]PreviewContext {
	children := childrenByParent(forest)
	contexts := make(map[string]PreviewContext)
	for _, node := range forest.Nodes {
		if node.Kind != onboarding.NodeKindProject && node.Kind != onboarding.NodeKindGroup {
			continue
		}
		contexts[node.ID] = previewContext(node, nil, children)
		for _, child := range children[node.ID] {
			if child.Kind != onboarding.NodeKindBranch {
				continue
			}
			contexts[child.ID] = previewContext(node, &child, children)
		}
	}
	return contexts
}

func childrenByParent(forest onboarding.Forest) map[string][]onboarding.Node {
	children := make(map[string][]onboarding.Node)
	for _, node := range forest.Nodes {
		if node.ParentID == "" {
			continue
		}
		children[node.ParentID] = append(children[node.ParentID], node)
	}
	return children
}

func previewContext(root onboarding.Node, selectedBranch *onboarding.Node, children map[string][]onboarding.Node) PreviewContext {
	kind := PreviewProject
	if root.Kind == onboarding.NodeKindGroup {
		kind = PreviewGroup
	}
	covered := children[root.ID]
	branchName := ""
	if selectedBranch != nil {
		kind = PreviewBranch
		covered = []onboarding.Node{*selectedBranch}
		branchName = selectedBranch.Label
	}

	harnessSet := map[string]struct{}{}
	remoteSet := map[string]struct{}{}
	clonePathSet := map[string]struct{}{}
	branchSet := map[string]struct{}{}
	gitSet := map[string]struct{}{}
	sessionCount := 0
	var lastUsed time.Time
	folder := ""
	for _, child := range covered {
		if child.Kind == onboarding.NodeKindBranch && child.Label != "" {
			branchSet[child.Label] = struct{}{}
		}
	}
	for _, session := range previewSessions(covered, children) {
		sessionCount++
		if harness := string(session.Harness); harness != "" {
			harnessSet[harness] = struct{}{}
		}
		if remote := previewRemote(session.Candidate.GitRemote); remote != "" {
			remoteSet[remote] = struct{}{}
		}
		if clonePath := session.Candidate.ClonePath.String(); clonePath != "" {
			clonePathSet[clonePath] = struct{}{}
		}
		if gitDirectory := session.Labels.Location; gitDirectory != "" {
			gitSet[gitDirectory] = struct{}{}
		}
		if session.Date.After(lastUsed) || folder == "" {
			folder = session.Candidate.ClonePath.String()
		}
		if session.Date.After(lastUsed) {
			lastUsed = session.Date
		}
	}
	if len(remoteSet) == 0 {
		if remote := previewRemote(root.Candidate.GitRemote); remote != "" {
			remoteSet[remote] = struct{}{}
		}
	}
	return PreviewContext{
		Kind:           kind,
		Project:        root.Label,
		Harnesses:      sortedValues(harnessSet),
		Remotes:        sortedValues(remoteSet),
		GitDirectories: sortedValues(gitSet),
		ClonePaths:     sortedValues(clonePathSet),
		Branches:       sortedValues(branchSet),
		Branch:         branchName,
		SessionCount:   sessionCount,
		LastUsed:       lastUsed,
		Folder:         folder,
	}
}

func previewSessions(covered []onboarding.Node, children map[string][]onboarding.Node) []onboarding.Node {
	var sessions []onboarding.Node
	for _, child := range covered {
		if child.Kind == onboarding.NodeKindSession {
			sessions = append(sessions, child)
			continue
		}
		for _, nested := range children[child.ID] {
			if nested.Kind == onboarding.NodeKindSession {
				sessions = append(sessions, nested)
			}
		}
	}
	return sessions
}

func previewRemote(remote string) string {
	if normalized := ingest.NormalizeRemoteForMatch(remote); normalized != "" {
		return normalized
	}
	return remote
}

func sortedValues(set map[string]struct{}) []string {
	values := make([]string, 0, len(set))
	for value := range set {
		values = append(values, value)
	}
	sort.Strings(values)
	return values
}
