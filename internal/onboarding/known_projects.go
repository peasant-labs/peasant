package onboarding

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
)

// knownProjectsLockWait bounds how long an import waits for a save in progress.
const knownProjectsLockWait = 5 * time.Second

// WithKnownProjects returns the saved list of known projects with every project
// this forest shows added to it, chosen or not. A project the forest does not show
// stays: its folder may only be away. The time moves on when the list changed, so a
// save that changes nothing writes nothing.
func WithKnownProjects(forest Forest, saved *config.KnownProjects) *config.KnownProjects {
	known := saved.Clone()
	if known == nil {
		known = &config.KnownProjects{}
	}
	added := len(known.Projects)
	for _, project := range availableProjects(selectionTree(forest)) {
		for _, session := range project.sessions {
			for _, seen := range knownFrom(session.candidate) {
				if entry := known.Find(seen); entry != nil {
					entry.Learn(seen)
				} else {
					known.Projects = append(known.Projects, seen)
				}
			}
		}
	}
	slices.SortStableFunc(known.Projects[added:], func(a, b config.KnownProject) int {
		return strings.Compare(strings.Join(a.ClonePaths, "\x00"), strings.Join(b.ClonePaths, "\x00"))
	})
	// What could not be read is not on the list, and it is older than this save.
	if saved == nil || len(forest.Unread) > 0 || !reflect.DeepEqual(saved.Projects, known.Projects) {
		known.At = time.Now().UTC().Truncate(time.Millisecond)
	}
	return known
}

// knownFrom is what one session says about its project: the folder where it is, and
// how the session recorded it when that differs or the folder is gone. A folder that is
// gone can have been a worktree, so the repositories around it are known as well.
func knownFrom(candidate ingest.DiscoveryCandidate) []config.KnownProject {
	recorded, here := candidate.RecordedDir.String(), candidate.ClonePath.String()
	if here == "" && recorded != "" {
		here = ingest.PhysicalFolder(recorded)
	}
	project := config.KnownProject{}
	if candidate.ClonePath != "" && candidate.Repository.String() != here {
		project.Repository = candidate.Repository
	}
	seen := config.KnownProject{}
	for _, folder := range []string{here, recorded} {
		if folder != "" {
			seen.ClonePaths = append(seen.ClonePaths, folder)
		}
	}
	if candidate.GitRemote != "" {
		seen.GitRemotes = []string{candidate.GitRemote}
	}
	project.Learn(seen)
	if len(project.ClonePaths)+len(project.GitRemotes) == 0 {
		return nil
	}
	known := []config.KnownProject{project}
	if candidate.ClonePath == "" && here != "" {
		for _, checkout := range ingest.CheckoutsAround(here) {
			known = append(known, config.KnownProject{ClonePaths: []string{checkout}})
		}
	}
	return known
}

// NewProjects are the projects on the list that the next import takes in by itself,
// so they start ticked. There are none while the setting for it is off.
func NewProjects(ctx context.Context, forest Forest, cfg *config.Config, git ingest.RepositoryIdentityResolver) map[ingest.RepositoryCohortKey]bool {
	reader, ok := git.(ingest.RepositoryReader)
	if !ok || !cfg.Daemon.ImportsNewProjects() || cfg.Selection.KnownProjects == nil {
		return nil
	}
	selection := cfg.Selection
	selection.KnownProjects = selection.KnownProjects.Clone()
	selection.KnownProjects.Refresh(ctx, reader)
	return config.CompileSelectionMatcher(selection).ImportingNewProjects().NewProjects(ctx, reader, candidatesOf(availableProjects(selectionTree(forest))))
}

// RefreshKnownProjects returns cfg for an import, with the known projects read again
// where they are and in the configuration file at path. It writes what it learned
// into that file, so that a project is known by its identity when its folder is gone
// later. write is false for a run that changes nothing. It returns cfg itself while
// no project comes in by itself, and a usable configuration beside an error.
func RefreshKnownProjects(ctx context.Context, cfg *config.Config, path string, git ingest.RepositoryReader, write bool) (*config.Config, error) {
	if !cfg.Daemon.ImportsNewProjects() || cfg.Selection.KnownProjects == nil {
		return cfg, nil
	}
	known := cfg.Selection.KnownProjects.Clone()
	// A running server can hold an older list than the file.
	_, _, saved, readErr := config.ReadDocumentFile(ctx, path)
	if readErr == nil && saved.Selection.KnownProjects != nil {
		for _, project := range saved.Selection.KnownProjects.Clone().Projects {
			if entry := known.Find(project); entry != nil {
				entry.Learn(project)
			} else {
				known.Projects = append(known.Projects, project)
			}
		}
		if saved.Selection.KnownProjects.At.After(known.At) {
			known.At = saved.Selection.KnownProjects.At
		}
	}
	known.Refresh(ctx, git)
	refreshed := *cfg
	refreshed.Selection.KnownProjects = known
	if !write || readErr != nil || ctx.Err() != nil || sameYAMLValue(saved.Selection.KnownProjects, known) {
		return &refreshed, errors.Join(readErr, ctx.Err())
	}
	return &refreshed, saveKnownProjects(ctx, path, known)
}

// saveKnownProjects adds what is known now to the list in the file. A save can have
// replaced that list since it was read, and then its projects are the ones that count.
func saveKnownProjects(ctx context.Context, path string, known *config.KnownProjects) error {
	file, err := config.OpenConfigFile(path, time.Now().Add(knownProjectsLockWait))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	data, document, saved, err := file.Read(ctx)
	if err != nil || data == nil || saved.Selection.KnownProjects == nil {
		return err
	}
	selection := saved.Selection
	selection.KnownProjects = selection.KnownProjects.Clone()
	for _, project := range known.Projects {
		if entry := selection.KnownProjects.Find(project); entry != nil {
			entry.Learn(project)
		}
	}
	if sameYAMLValue(saved.Selection.KnownProjects, selection.KnownProjects) {
		return nil
	}
	if err := SetSelection(document, saved.Selection, selection); err != nil {
		return err
	}
	out, err := encodeEdited(data, document)
	if err != nil {
		return err
	}
	return file.Swap(data, out)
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
func spellOut(ticked Forest, selection config.SelectionConfig, fresh map[ingest.RepositoryCohortKey]bool) (config.SelectionConfig, error) {
	whole := unrestrictedHarnesses(selection)
	projects := availableProjects(selectionTree(ticked))
	matcher := config.CompileSelectionMatcher(selection).TakingIn(fresh)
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
