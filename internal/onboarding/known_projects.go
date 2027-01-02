package onboarding

import (
	"slices"
	"strings"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
)

// WithKnownProjects returns the saved list of known projects with every project
// this forest shows added to it, chosen or not. A project the forest does not show
// stays: its folder may only be away. A session whose folder is gone, or that
// names none, is known by what it recorded.
func WithKnownProjects(forest Forest, saved *[]config.KnownProject) *[]config.KnownProject {
	known := []config.KnownProject{}
	if saved != nil {
		known = *cloneKnownProjects(saved)
	}
	added := len(known)
	for _, project := range availableProjects(selectionTree(forest)) {
		for _, session := range project.sessions {
			candidate := session.candidate
			folders := foldersOf(candidate)
			repository := ""
			if candidate.ClonePath != "" && candidate.Repository.String() != candidate.ClonePath.String() {
				repository = candidate.Repository.String()
			}
			at := knownAt(known, repository, folders)
			if at < 0 {
				known = append(known, config.KnownProject{})
				at = len(known) - 1
			}
			entry := &known[at]
			if entry.Repository == "" {
				entry.Repository = repository
			}
			remote := ingest.SameRemote(candidate.GitRemote)
			if remote != "" && !slices.ContainsFunc(entry.GitRemotes, func(listed string) bool { return ingest.SameRemote(listed) == remote }) {
				entry.GitRemotes = append(entry.GitRemotes, candidate.GitRemote)
			}
			for _, commit := range candidate.FirstCommits {
				entry.FirstCommits = appendUnique(entry.FirstCommits, commit)
			}
			for _, folder := range folders {
				entry.ClonePaths = appendUnique(entry.ClonePaths, folder)
			}
			if len(folders) == 0 {
				entry.Sessions = appendUnique(entry.Sessions, candidate.SessionID.String())
			}
		}
	}
	if forest.Unread != nil {
		// What was unread before is on the list now, or is unread still.
		known = slices.DeleteFunc(known, func(entry config.KnownProject) bool { return len(entry.UnreadFolders) > 0 })
		added = min(added, len(known))
		if len(forest.Unread) > 0 {
			known = append(known, config.KnownProject{UnreadFolders: cloneStrings(forest.Unread)})
		}
	}
	for index := range known {
		slices.Sort(known[index].ClonePaths)
		slices.Sort(known[index].Sessions)
	}
	slices.SortStableFunc(known[added:], func(a, b config.KnownProject) int {
		return strings.Compare(strings.Join(a.ClonePaths, "\x00"), strings.Join(b.ClonePaths, "\x00"))
	})
	return &known
}

// foldersOf are the paths a session's folder is known by: where it is, and how the
// session recorded it when that differs or the folder is gone.
func foldersOf(candidate ingest.DiscoveryCandidate) []string {
	var folders []string
	recorded := candidate.RecordedDir.String()
	here := candidate.ClonePath.String()
	if here == "" && recorded != "" {
		here = ingest.PhysicalFolder(recorded)
	}
	for _, folder := range []string{here, recorded} {
		if folder != "" {
			folders = appendUnique(folders, folder)
		}
	}
	return folders
}

// knownAt finds the entry of a project: by its repository, else by a folder that
// no other repository has. Sessions without a folder share one entry.
func knownAt(known []config.KnownProject, repository string, folders []string) int {
	if repository != "" {
		if at := slices.IndexFunc(known, func(entry config.KnownProject) bool { return entry.Repository == repository }); at >= 0 {
			return at
		}
	}
	return slices.IndexFunc(known, func(entry config.KnownProject) bool {
		if repository != "" && entry.Repository != "" {
			return false
		}
		if len(folders) == 0 {
			return len(entry.Sessions) > 0
		}
		return slices.ContainsFunc(folders, func(folder string) bool { return slices.Contains(entry.ClonePaths, folder) })
	})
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
	projects := availableProjects(selectionTree(ticked))
	matcher := config.CompileSelectionMatcher(selection)
	if newProjects {
		matcher = matcher.ImportingNewProjects().Learning(candidatesOf(projects))
	}
	var ids []string
	for _, project := range projects {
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

func candidatesOf(projects []availProject) []ingest.DiscoveryCandidate {
	var candidates []ingest.DiscoveryCandidate
	for _, project := range projects {
		for _, session := range project.sessions {
			candidates = append(candidates, session.candidate)
		}
	}
	return candidates
}

func cloneKnownProjects(source *[]config.KnownProject) *[]config.KnownProject {
	if source == nil {
		return nil
	}
	clone := make([]config.KnownProject, len(*source))
	for index, project := range *source {
		project.GitRemotes, project.FirstCommits = cloneStrings(project.GitRemotes), cloneStrings(project.FirstCommits)
		project.ClonePaths, project.Sessions = cloneStrings(project.ClonePaths), cloneStrings(project.Sessions)
		project.UnreadFolders = cloneStrings(project.UnreadFolders)
		clone[index] = project
	}
	return &clone
}
