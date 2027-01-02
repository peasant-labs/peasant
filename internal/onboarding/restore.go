package onboarding

import (
	"fmt"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
)

// PrepareBaseline replaces a legacy mode-all or pathless selected policy in
// memory. It does not write the config file. A selected policy that already
// names clone paths is returned unchanged. Mode all is narrowed to the exact
// projects the current scan can show, and stored sessions the scan cannot show
// stay in the residual that the caller merges before the user saves.
func PrepareBaseline(
	loaded *config.Config,
	scan []SessionListing,
	stored []store.IngestedSessionRow,
	resolver ingest.PathIdentityResolver,
) (*config.Config, error) {
	if loaded == nil {
		return nil, fmt.Errorf(
			"prepare an in-memory setup baseline.\n" +
				"what: no loaded configuration was provided.\n" +
				"why: legacy conversion needs the saved selection mode and auto-ingest flag.\n" +
				"where: onboarding.PrepareBaseline.\n" +
				"when: before a setup draft is opened.\n" +
				"means: no baseline was built and no file was written.\n" +
				"fix: load the configuration, then call PrepareBaseline with that value.")
	}
	if loaded.Selection.Mode == config.SelectionModeSelected && hasPathlessProject(loaded.Selection) {
		selection, err := ConvertLegacySelected(loaded.Selection, stored, resolver)
		if err != nil {
			return nil, err
		}
		converted := *loaded
		converted.Selection = selection
		return &converted, nil
	}
	if loaded.Selection.Mode != config.SelectionModeAll {
		return loaded, nil
	}
	conversion, err := ConvertLegacyAll(scan, stored, resolver, loaded.Selection.AutoIngestNewBranches)
	if err != nil {
		return nil, err
	}
	merged := MergeResidual(conversion.Initial, conversion.Unmatched)
	converted := *loaded
	converted.Selection = merged
	converted.Selection.KnownProjects = loaded.Selection.KnownProjects
	converted.Selection.Mode = conversion.Initial.Mode
	converted.Selection.AutoIngestNewBranches = conversion.Initial.AutoIngestNewBranches
	return &converted, nil
}

func hasPathlessProject(selection config.SelectionConfig) bool {
	if selection.Mode != config.SelectionModeSelected {
		return false
	}
	for _, configured := range selection.Harnesses {
		for _, project := range configured.Projects {
			if len(project.ClonePaths) == 0 {
				return true
			}
		}
	}
	return false
}

// Restored is a saved selection drawn on a forest.
type Restored struct {
	// Forest carries the ticks.
	Forest Forest
	// Residual are the saved choices the forest cannot show.
	Residual Residual
	// Selection is what a save writes when no tick is changed.
	Selection config.SelectionConfig
}

// RestoreSaved draws the saved selection on the forest and keeps every rule in it
// that the forest does not show. baseline is the selection PrepareBaseline made of
// saved: its ticks are exact, but it has no rule for a project that nothing is
// stored of. Such a rule stays in the selection and in the residual. When the
// forest lists sessions it would take in, they have no tick, so they are excluded:
// the rule outlives the save and a session without a tick is not imported.
//
// newProjects is whether the setup imports projects that appear later. The
// selection it returns also names every project of the forest as known, so what has
// no tick here stays out of every later import.
func RestoreSaved(forest Forest, saved, baseline config.SelectionConfig, fresh map[ingest.RepositoryCohortKey]bool, stored []store.IngestedSessionRow, resolver ingest.PathIdentityResolver) (Restored, error) {
	ticked, residual, err := RestoreSelectionImporting(forest, baseline, fresh)
	if err != nil {
		return Restored{}, err
	}
	restored := Restored{Forest: ticked, Residual: residual, Selection: baseline}
	kept := unconvertedRules(saved, stored, resolver)
	if saved.Mode == config.SelectionModeAll {
		// The rules under mode all take no part in the conversion.
		dormant := saved
		dormant.Mode = config.SelectionModeSelected
		_, unshown, err := RestoreSelection(forest, dormant)
		if err != nil {
			return Restored{}, err
		}
		kept = unshown.Harnesses
	}
	selection := cloneSelection(baseline)
	if selection.Harnesses == nil && len(kept) > 0 {
		selection.Harnesses = map[string]config.SelectionHarnessConfig{}
	}
	for harness, rules := range kept {
		configured := selection.Harnesses[harness]
		if before := saved.Harnesses[harness]; saved.Mode == config.SelectionModeSelected && len(rules.Projects) == pathlessProjects(before) {
			// No rule of this harness was converted, so they stand as written.
			added := configured.Sessions
			configured = cloneHarnesses(saved.Harnesses)[harness]
			for _, sessionID := range added {
				configured.Sessions = appendUnique(configured.Sessions, sessionID)
			}
		} else {
			configured.Projects = append(configured.Projects, cloneProjects(rules.Projects)...)
			for _, sessionID := range rules.Sessions {
				configured.Sessions = appendUnique(configured.Sessions, sessionID)
			}
		}
		selection.Harnesses[harness] = configured
	}
	if selection, err = spellOut(ticked, selection, fresh); err != nil {
		return Restored{}, err
	}
	selection.KnownProjects = WithKnownProjects(forest, saved.KnownProjects)
	restored.Selection = ExcludeLeftOut(ticked, selection)
	if len(kept) == 0 {
		return restored, nil
	}
	restored.Residual.Harnesses = MergeResidual(
		config.SelectionConfig{Mode: config.SelectionModeSelected, Harnesses: residual.Harnesses},
		Residual{Harnesses: kept}).Harnesses
	return restored, nil
}

func pathlessProjects(configured config.SelectionHarnessConfig) int {
	count := 0
	for _, project := range configured.Projects {
		if len(project.ClonePaths) == 0 {
			count++
		}
	}
	return count
}

// unconvertedRules are the rules ConvertLegacySelected drops: the ones without a
// folder that no stored session in a resolvable folder matches, by harness, with
// that harness's exclusions.
func unconvertedRules(saved config.SelectionConfig, stored []store.IngestedSessionRow, resolver ingest.PathIdentityResolver) map[string]config.SelectionHarnessConfig {
	pathless := legacyPathlessProjects(saved)
	if saved.Mode != config.SelectionModeSelected || len(pathless) == 0 {
		return nil
	}
	resolved := map[string][]store.IngestedSessionRow{}
	evidence, _ := prepareLegacyStoredEvidence(stored, resolver)
	for _, row := range evidence {
		if row.identity.Available() {
			resolved[row.row.Harness] = append(resolved[row.row.Harness], row.row)
		}
	}
	kept := map[string]config.SelectionHarnessConfig{}
	for harness, rules := range pathless {
		left := config.SelectionHarnessConfig{Exclusions: cloneExclusions(saved.Harnesses[harness].Exclusions)}
		for _, rule := range rules {
			if !legacyPathlessProjectMatchesAnyStoredRow(rule, resolved[harness]) {
				left.Projects = append(left.Projects, rule)
			}
		}
		if len(left.Projects) > 0 {
			kept[harness] = left
		}
	}
	return kept
}
