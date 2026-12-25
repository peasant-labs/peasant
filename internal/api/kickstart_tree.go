package api

import (
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/schema"
)

// tree returns the whole selection forest of a session, each row under the
// session's answer. The server computes every row's state and lock; the page
// never recomputes either.
func (st *kickstartSessions) tree(id string) (schema.LocalKickstartTree, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	sess, err := st.liveLocked(id)
	if err != nil {
		return schema.LocalKickstartTree{}, err
	}
	return kickstartTreeWire(sess.tree.Forest)
}

// kickstartTreeWire projects a forest onto the wire. Every kind and state goes
// through its contract constructor, so a row the contract does not know fails
// here rather than reaching the page as a token it cannot parse.
func kickstartTreeWire(forest onboarding.Forest) (schema.LocalKickstartTree, error) {
	tree := schema.LocalKickstartTree{Nodes: make([]schema.LocalKickstartNode, 0, len(forest.Nodes))}
	for _, node := range forest.Nodes {
		kind, err := schema.NewLocalKickstartNodeKind(node.Kind.String())
		if err != nil {
			return schema.LocalKickstartTree{}, fmt.Errorf("project forest row %q onto the wire: %w", node.ID, err)
		}
		state, err := schema.NewLocalKickstartNodeState(node.State.String())
		if err != nil {
			return schema.LocalKickstartTree{}, fmt.Errorf("project forest row %q onto the wire: %w", node.ID, err)
		}
		// Group rows and sessions the scan has no time for carry none.
		var lastActive *time.Time
		if node.Kind == onboarding.NodeKindSession && !node.Date.IsZero() {
			at := node.Date.UTC()
			lastActive = &at
		}
		tree.Nodes = append(tree.Nodes, schema.LocalKickstartNode{
			ID:           node.ID,
			ParentID:     node.ParentID,
			Kind:         kind,
			State:        state,
			Label:        nodeLabel(node),
			SessionID:    node.SessionID,
			Harness:      string(node.Harness),
			ChildCount:   node.ChildCount,
			Locked:       node.Locked,
			LastActiveAt: lastActive,
		})
	}
	return tree, nil
}

// nodeLabel is the name the page shows for a row.
func nodeLabel(node onboarding.Node) string {
	if node.Label == "" {
		return node.ID
	}
	return node.Label
}

// importOtherSessions names the row for sessions an import reads that the list
// it was started from does not show, such as stored ones it reads again.
const importOtherSessions = "other sessions"

// importGroups sorts the sessions of a list under its top rows, by the names the
// list shows, so an import started from it can say how far each project is.
func importGroups(forest onboarding.Forest) ingest.ReadGroups {
	groups := ingest.ReadGroups{Of: make(map[ingest.SessionID]int), Rest: importOtherSessions}
	parents := make(map[string]string, len(forest.Nodes))
	tops := make(map[string]int)
	for _, node := range forest.Nodes {
		parents[node.ID] = node.ParentID
		if node.ParentID == "" && node.Kind != onboarding.NodeKindSession {
			tops[node.ID] = len(groups.Labels)
			groups.Labels = append(groups.Labels, nodeLabel(node))
		}
	}
	for _, node := range forest.Nodes {
		if node.Kind != onboarding.NodeKindSession {
			continue
		}
		top := node.ID
		for range forest.Nodes {
			if parents[top] == "" {
				break
			}
			top = parents[top]
		}
		if group, ok := tops[top]; ok {
			groups.Of[ingest.SessionID(node.SessionID)] = group
		}
	}
	return groups
}
