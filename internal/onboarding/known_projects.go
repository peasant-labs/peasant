package onboarding

import (
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/config"
)

// WithKnownProjects returns the saved list of known projects with every project
// this forest shows added to it, chosen or not. A project the forest does not show
// stays: its folder may only be away. A session whose folder is gone names no
// project, and discovery never takes one of those in as new.
func WithKnownProjects(forest Forest, saved *[]config.KnownProject) *[]config.KnownProject {
	known := []config.KnownProject{}
	if saved != nil {
		known = *cloneKnownProjects(saved)
	}
	added := len(known)
	for _, project := range availableProjects(selectionTree(forest)) {
		for _, session := range project.sessions {
			folder := session.candidate.ClonePath.String()
			if folder == "" {
				continue
			}
			repository := session.candidate.Repository.String()
			if repository == folder {
				repository = ""
			}
			at := slices.IndexFunc(known, func(entry config.KnownProject) bool {
				if entry.Repository != repository {
					return false
				}
				return repository != "" || slices.Contains(entry.ClonePaths, folder)
			})
			if at < 0 {
				known = append(known, config.KnownProject{Repository: repository})
				at = len(known) - 1
			}
			if known[at].GitRemote == "" {
				known[at].GitRemote = session.candidate.GitRemote
			}
			known[at].ClonePaths = appendUnique(known[at].ClonePaths, folder)
		}
	}
	for index := range known {
		slices.Sort(known[index].ClonePaths)
	}
	slices.SortStableFunc(known[added:], func(a, b config.KnownProject) int {
		return strings.Compare(strings.Join(a.ClonePaths, "\x00"), strings.Join(b.ClonePaths, "\x00"))
	})
	return &known
}

// TakesInEverything reports whether the saved selection imports any project that
// appears: it has no filter, or a harness in it has no rule that narrows it.
func TakesInEverything(selection config.SelectionConfig) bool {
	return selection.Mode != config.SelectionModeSelected || len(unrestrictedHarnesses(selection)) > 0
}

// unrestrictedHarnesses are the harnesses a selected-mode configuration names
// without a project or a session, which the matcher reads as all of them.
func unrestrictedHarnesses(selection config.SelectionConfig) []string {
	if selection.Mode != config.SelectionModeSelected {
		return nil
	}
	var names []string
	for harness, configured := range selection.Harnesses {
		if len(configured.Projects) == 0 && len(configured.Sessions) == 0 {
			names = append(names, harness)
		}
	}
	slices.Sort(names)
	return names
}

// spellOut writes rules for the ticks the saved rules do not name themselves: the
// projects that are ticked because they are new, and a harness saved without any
// rule, which stands for all of it. Once the list is saved they are known
// projects, so without a rule of their own they would read as left out.
func spellOut(ticked Forest, selection config.SelectionConfig, newProjects bool) (config.SelectionConfig, error) {
	whole := unrestrictedHarnesses(selection)
	matcher := config.CompileSelectionMatcher(selection)
	if newProjects {
		matcher = matcher.ImportingNewProjects()
	}
	var ids []string
	for _, project := range availableProjects(selectionTree(ticked)) {
		for _, session := range project.sessions {
			if session.node.state == triAll && (slices.Contains(whole, session.candidate.Harness.String()) || matcher.IsNewProject(session.candidate)) {
				ids = append(ids, session.node.id)
			}
		}
	}
	if len(whole) == 0 && len(ids) == 0 {
		return selection, nil
	}
	spelled, err := deriveSelection(ticked, SelectedForest{IDs: ids}, selection.AutoIngestNewBranches, Residual{}, nil)
	if err != nil {
		return config.SelectionConfig{}, err
	}
	out := cloneSelection(selection)
	for _, harness := range whole {
		// The rules below replace it. Its exclusions stay with them.
		if len(spelled.Harnesses[harness].Projects) == 0 && len(spelled.Harnesses[harness].Sessions) == 0 {
			delete(out.Harnesses, harness)
		}
	}
	for harness, rules := range spelled.Harnesses {
		rules.Exclusions = config.SelectionExclusions{}
		spelled.Harnesses[harness] = rules
	}
	return MergeResidual(out, Residual{Harnesses: spelled.Harnesses}), nil
}

func cloneKnownProjects(source *[]config.KnownProject) *[]config.KnownProject {
	if source == nil {
		return nil
	}
	clone := make([]config.KnownProject, len(*source))
	for index, project := range *source {
		project.ClonePaths = cloneStrings(project.ClonePaths)
		clone[index] = project
	}
	return &clone
}
