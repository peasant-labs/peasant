package setup

import (
	"context"
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
)

// Found is a finished scan of this computer.
type Found struct {
	Inventory discovery.ProviderInventory
	Listings  []onboarding.SessionListing
	Subagents discovery.SubagentRelation
	// Preview reads what a row of the list stands for. contexts answers for a
	// project or a Git branch. It may be nil.
	Preview func(contexts kickstart.ListingPreviewContextSource) kit.BodySource
}

// ScanFunc looks for sessions on this computer.
type ScanFunc func(ctx context.Context, progress discovery.ScanProgress) (Found, error)

// choice is the first sessions question: the sessions found, which of them the
// saved configuration already takes in, and the save of what the person picks.
type choice struct {
	source    Source
	loaded    *config.Config
	selection config.SelectionConfig
	forest    onboarding.Forest
	residual  onboarding.Residual
	found     Found
	// stored is how many sessions the local store already holds.
	stored   int
	contexts map[string]discovery.PreviewContext
	// folderless are the sessions whose project folder can't be resolved.
	folderless map[string]bool

	resolutions onboarding.Resolutions
}

var _ kickstart.ListingPreviewContextSource = (*choice)(nil)

// openChoice reads the configuration the three steps saved and lays the found
// sessions out under it.
func openChoice(ctx context.Context, source Source, found Found) (*choice, error) {
	loaded, err := source.Load()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", source.ConfigPath, err)
	}
	stored, err := source.Stored(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the sessions already imported: %w", err)
	}
	imported := make(map[string]bool, len(stored))
	for _, row := range stored {
		imported[row.SessionID] = true
	}
	prepared := discovery.PrepareSessionListingsWith(ctx, found.Listings, source.Paths, source.Repositories)
	forest := discovery.BuildForest(prepared, imported, found.Subagents)
	forest.Unread = found.Inventory.Unread()
	baseline, err := onboarding.PrepareBaseline(loaded, found.Listings, stored, source.Paths)
	if err != nil {
		return nil, fmt.Errorf("read the saved choice of sessions: %w", err)
	}
	folderless := map[string]bool{}
	for _, id := range onboarding.FolderlessSessionIDs(forest) {
		folderless[id] = true
	}
	restored, residual, err := onboarding.RestoreSelectionImporting(forest, baseline.Selection, onboarding.NewProjects(ctx, forest, loaded, source.Repositories))
	if err != nil {
		return nil, fmt.Errorf("show the saved choice of sessions: %w", err)
	}
	if loaded.Selection.Mode == config.SelectionModeAll && len(stored) == 0 {
		// Nothing was chosen or imported before. The list starts with every
		// session of a project in, and the person leaves out what they don't
		// want. A session without a folder starts out, and is chosen by hand.
		restored = onboarding.ApplyTreeAnswer(restored, sessionIDs(restored, folderless)).Forest
	}
	return &choice{
		source: source, loaded: loaded, selection: baseline.Selection,
		forest: restored, residual: residual, found: found, stored: len(stored),
		contexts: discovery.PreviewContexts(restored), resolutions: onboarding.Resolutions{}, folderless: folderless,
	}, nil
}

// ListingPreviewContext answers for a project or a Git branch row.
func (c *choice) ListingPreviewContext(id string) (kickstart.ListingPreviewContext, bool) {
	found, ok := c.contexts[id]
	return found, ok
}

// sessions are the rows that can be imported, in list order.
func (c *choice) sessions() []onboarding.Node {
	var rows []onboarding.Node
	for _, node := range c.forest.Nodes {
		if node.Kind == onboarding.NodeKindSession && !node.Locked {
			rows = append(rows, node)
		}
	}
	return rows
}

// offered are the sessions "import all" takes, and apart is how many it does
// not: the ones without a project folder, which are chosen from the list. When
// there are no others, they are what is offered.
func (c *choice) offered() (rows []onboarding.Node, apart int) {
	all := c.sessions()
	for _, node := range all {
		if !c.folderless[node.ID] {
			rows = append(rows, node)
		}
	}
	if len(rows) == 0 {
		return all, 0
	}
	return rows, len(all) - len(rows)
}

// contradicts reports whether two saved choices disagree about some of the
// sessions found. Nothing can be saved over them until the file is corrected.
func (c *choice) contradicts() bool { return onboarding.LockedRows(c.forest) > 0 }

// chosen are the sessions the saved choice takes in, in list order.
func (c *choice) chosen() []string {
	var ids []string
	for _, node := range c.sessions() {
		if node.State == onboarding.NodeStateAll {
			ids = append(ids, node.ID)
		}
	}
	return ids
}

// sessionIDs lists the session rows of a forest that are not in without.
func sessionIDs(forest onboarding.Forest, without map[string]bool) []string {
	ids := []string{}
	for _, node := range forest.Nodes {
		if node.Kind == onboarding.NodeKindSession && !without[node.ID] {
			ids = append(ids, node.ID)
		}
	}
	return ids
}

// projects counts the projects that hold them.
func (c *choice) projects() int {
	count := 0
	for _, node := range c.forest.Nodes {
		if node.Kind == onboarding.NodeKindProject {
			count++
		}
	}
	return count
}

// save writes the chosen sessions as the selection every import follows. newProjects
// is the answer of the box beside the list, or nil when the list was not opened:
// then what is saved about new projects stays.
func (c *choice) save(ctx context.Context, ids []string, newProjects *bool) (savedNote, error) {
	draft, err := onboarding.OpenDraft(c.source.ConfigPath, c.loaded)
	if err != nil {
		return "", err
	}
	draft.Working().Selection = c.selection
	value, err := onboarding.SelectionIDsValue(ids)
	if err != nil {
		return "", err
	}
	given := onboarding.Answers{onboarding.FieldSelection: value}
	if newProjects != nil {
		given[onboarding.FieldNewProjects] = onboarding.BoolValue(*newProjects)
	}
	result, err := draft.Commit(ctx, onboarding.CommitInput{
		Model:   onboarding.BuildModel(onboarding.Options{Scope: onboarding.ScopeSelection}),
		Answers: given, Resolutions: c.resolutions,
		Context: onboarding.WriteContext{
			Config: draft.Working(), Answers: given, Forest: c.forest, Residual: c.residual, ListsProjects: true,
			ScanState: onboarding.ScanDone, LockedNodes: onboarding.LockedRows(c.forest),
		},
		LockDeadline: time.Now().Add(commitLockWait),
		Hooks:        onboarding.CommitHooks{Publish: func(*config.Config) {}},
	})
	if err != nil {
		return "", err
	}
	note, err := committed(result, c.resolutions)
	if note == "" {
		note = savedNote(discovery.UnreadNote(c.forest.Unread))
	}
	return note, err
}
