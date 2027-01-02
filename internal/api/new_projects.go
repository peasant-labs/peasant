package api

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

const projectModeKey = "daemon.projectMode"

// foundProjects is what one scan found on this computer.
type foundProjects struct {
	forest   onboarding.Forest
	listings []onboarding.SessionListing
	stored   []store.IngestedSessionRow
	sessions *kickstartSessions
}

// unwatchedScan is the progress of a scan no page follows.
type unwatchedScan struct{}

func (unwatchedScan) SetPhase(string)      {}
func (unwatchedScan) SetProgress(int, int) {}

// findProjects scans this computer for the projects a list would show now. It
// runs on the server's own context, so leaving the page does not stop it. It
// refuses when a harness, or a folder of it, could not be read: a project that was
// not seen is on no list, so nothing would know it again in another place.
func (st *kickstartSessions) findProjects(cfg *config.Config) (*foundProjects, error) {
	ctx := st.env.ctx
	rows, err := st.env.stored(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the sessions the local store already holds: %w", err)
	}
	inventory, listings, subagents := st.env.scan(ctx, cfg, discovery.NewStoreKnownSessions(rows), unwatchedScan{})
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("the search for projects was stopped: %w", err)
	}
	if unread := unreadSessions(inventory); len(unread) > 0 {
		return nil, errors.New(strings.Join(unread, ", "))
	}
	return &foundProjects{forest: st.forestOf(ctx, rows, inventory, listings, subagents), listings: listings, stored: rows, sessions: st}, nil
}

// unreadSessions names what a search could not read: a harness with the reason, or the
// folders of it.
func unreadSessions(inventory discovery.ProviderInventory) []string {
	var unread []string
	for _, harness := range slices.Sorted(maps.Keys(inventory)) {
		if found := inventory[harness]; found.State == discovery.DiscoveryFailed {
			unread = append(unread, fmt.Sprintf("%s (%s)", schema.HarnessDisplayName(harness), found.Detail))
		}
	}
	return append(unread, inventory.Unread()...)
}

// leftOut is the selection with every project found that has no rule left out, and
// all of them known: what a save of the list with no tick changed writes.
func (f *foundProjects) leftOut(cfg *config.Config) (config.SelectionConfig, error) {
	paths := f.sessions.env.paths
	baseline, err := onboarding.PrepareBaseline(cfg, f.listings, f.stored, paths)
	if err != nil {
		return config.SelectionConfig{}, err
	}
	restored, err := onboarding.RestoreSaved(f.forest, cfg.Selection, baseline.Selection, nil, f.stored, paths)
	return restored.Selection, err
}

// startsNewProjects reports whether saving a project mode over cfg is the moment
// from which projects are new. It is not when the mode was on with a list
// already, and a selection that takes in everything needs no list.
func startsNewProjects(cfg *config.Config, mode string) bool {
	on := config.DaemonConfig{ProjectMode: mode}.ImportsNewProjects()
	if !on || onboarding.TakesInEverything(cfg.Selection) {
		return false
	}
	return !cfg.Daemon.ImportsNewProjects() || cfg.Selection.KnownProjects == nil
}

// recordKnownProjects writes the projects found into the document that is about to
// be saved with the mode turned on.
func (f *foundProjects) recordKnownProjects(document *yaml.Node, before *config.Config) error {
	selection, err := f.leftOut(before)
	if err != nil || reflect.DeepEqual(selection, before.Selection) {
		return err
	}
	return onboarding.SetSelection(document, before.Selection, selection)
}
