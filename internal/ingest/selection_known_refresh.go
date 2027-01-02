package ingest

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// knownFolderWait bounds how long an import waits for the folders of the known
	// projects, all together. One on a drive that does not answer is left out of it.
	knownFolderWait = time.Second
	// repositoryWait bounds how long reading one repository takes.
	repositoryWait = 30 * time.Second
	// repositoryReaders is how many repositories are read at once.
	repositoryReaders = 8
)

// knownPlace is a folder of a known project that is there.
type knownPlace struct {
	folder string
	// gitConfigAt is when the Git configuration of its repository last changed.
	gitConfigAt time.Time
}

// knownSight is what the disk says about a known project, without asking Git.
type knownSight struct {
	// settled is set when it is there and nothing about it can have changed.
	settled bool
	places  []knownPlace
	names   []string
}

// Refresh looks for every known project in its places, and reads the repositories
// again whose Git configuration changed, so that an identity is complete before the
// folder goes away. Every import and every list does it before it judges what is new: a
// project that was not found, or did not answer in time, counts as gone.
func (k *KnownProjects) Refresh(ctx context.Context, git RepositoryReader) {
	sights := lookAtAll(k.Clone().Projects, KnownProject.look, knownFolderWait)
	turn := make(chan struct{}, repositoryReaders)
	var reading sync.WaitGroup
	for index := range k.Projects {
		project, sight := &k.Projects[index], sights[index]
		project.found, project.goneNames = false, nil
		if sight == nil {
			for _, place := range project.places() {
				project.goneNames = append(project.goneNames, plainName(place))
			}
			continue
		}
		project.found, project.goneNames = sight.settled, sight.names
		if sight.settled || len(sight.places) == 0 {
			continue
		}
		reading.Go(func() {
			turn <- struct{}{}
			defer func() { <-turn }()
			ctx, cancel := context.WithTimeout(ctx, repositoryWait)
			defer cancel()
			project.found = slices.ContainsFunc(sight.places, func(place knownPlace) bool { return project.readAt(ctx, git, place) })
		})
	}
	reading.Wait()
}

// lookAtAll looks at all projects at once and returns what answered in time, by index.
func lookAtAll(projects []KnownProject, look func(KnownProject) knownSight, wait time.Duration) map[int]*knownSight {
	type answer struct {
		index int
		sight knownSight
	}
	answers := make(chan answer, len(projects))
	for index, project := range projects {
		go func() { answers <- answer{index, look(project)} }()
	}
	sights := make(map[int]*knownSight, len(projects))
	late := time.After(wait)
	for range projects {
		select {
		case one := <-answers:
			sights[one.index] = &one.sight
		case <-late:
			return sights
		}
	}
	return sights
}

func (p KnownProject) look() knownSight {
	sight := knownSight{}
	for _, folder := range p.places() {
		sight.names = append(sight.names, plainName(folder))
		if info, err := os.Stat(folder); err != nil || !info.IsDir() {
			for above := NearestFolder(folder); folder != above && filepath.Dir(folder) != above; {
				folder = filepath.Dir(folder)
				sight.names = append(sight.names, plainName(folder))
			}
			continue
		}
		place := knownPlace{folder: folder}
		git := commonGitDirectory(folder)
		if info, err := os.Stat(filepath.Join(git, "config")); git != "" && err == nil {
			place.gitConfigAt = info.ModTime().UTC()
		}
		outsideGit := p.Repository == "" && !insideGitFolder(folder)
		if outsideGit || p.complete() && place.gitConfigAt.Equal(p.GitConfigAt) {
			sight.settled = true
		}
		sight.places = append(sight.places, place)
	}
	return sight
}

// readAt reads the repository at a place of the project, and reports whether it is
// this project: another one can be in its place now.
func (p *KnownProject) readAt(ctx context.Context, git RepositoryReader, place knownPlace) bool {
	folder := ClonePath(place.folder)
	if p.complete() {
		if !git.HasCommit(ctx, folder, p.FirstCommits[0]) {
			return false
		}
	} else {
		identity, err := git.ResolveRepositoryIdentity(ctx, folder)
		key := RepositoryKey(folder, identity, err)
		noRepository := key == "" || key.String() == place.folder
		another := p.Repository != "" && key != p.Repository
		if noRepository || another {
			return false
		}
		p.Learn(KnownProject{Repository: key})
		if history, err := git.History(ctx, folder); err == nil && !history.Shallow {
			p.Learn(KnownProject{FirstCommits: history.FirstCommits})
		}
	}
	if remotes, err := git.Remotes(ctx, folder); err == nil {
		p.Learn(KnownProject{GitRemotes: remotes, GitConfigAt: place.gitConfigAt})
	}
	return true
}

// commonGitDirectory is the Git directory all worktrees of the repository around a
// folder share, or "" when there is none.
func commonGitDirectory(folder string) string {
	for !hasGit(folder) {
		above := filepath.Dir(folder)
		if above == folder {
			return ""
		}
		folder = above
	}
	if isBare(folder) {
		return folder
	}
	git := filepath.Join(folder, ".git")
	if pointer, err := os.ReadFile(git); err == nil {
		git = pathFrom(folder, strings.TrimPrefix(string(pointer), "gitdir:"))
	}
	if common, err := os.ReadFile(filepath.Join(git, "commondir")); err == nil {
		git = pathFrom(git, string(common))
	}
	return git
}

func pathFrom(folder, path string) string {
	path = filepath.FromSlash(strings.TrimSpace(path))
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(folder, path)
}

// worktreesAround lists the folders Git knows as worktrees of the repository around a
// folder, also those that were deleted without telling Git.
func worktreesAround(folder string) []string {
	git := commonGitDirectory(folder)
	if git == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(git, "worktrees"))
	if err != nil {
		return nil
	}
	var folders []string
	for _, entry := range entries {
		if pointer, err := os.ReadFile(filepath.Join(git, "worktrees", entry.Name(), "gitdir")); err == nil {
			folders = append(folders, filepath.Dir(pathFrom(filepath.Join(git, "worktrees", entry.Name()), string(pointer))))
		}
	}
	return folders
}

// CheckoutsAround lists the repositories a folder that is gone can have been a worktree
// of: the one around it, and the ones its name, or that of a folder above it in the home
// folder, starts with: app for app-fix, app-worktrees/fix and worktrees/app/fix.
func CheckoutsAround(gone string) []string {
	if isFolder(gone) {
		return nil
	}
	home, err := os.UserHomeDir()
	if err == nil {
		home = PhysicalFolder(home)
	}
	var checkouts []string
	inHome := true
	for folder := gone; ; folder = filepath.Dir(folder) {
		if isCheckout(folder) {
			return append(checkouts, folder)
		}
		if folder == filepath.Dir(folder) {
			return checkouts
		}
		if inHome = inHome && folder != home; inHome {
			checkouts = append(checkouts, checkoutsNamed(filepath.Base(folder), filepath.Dir(folder))...)
		}
	}
}

// checkoutsNamed lists the repositories in a folder that a worktree can be named after.
// When the folder only holds worktrees, they are beside it.
func checkoutsNamed(worktree, folder string) []string {
	starts := []string{worktree}
	for end, letter := range worktree {
		if end > 0 && strings.ContainsRune("-._ ", letter) {
			starts = append(starts, worktree[:end])
		}
	}
	var checkouts []string
	for {
		for _, start := range starts {
			for _, name := range []string{start, start + ".git"} {
				if beside := filepath.Join(folder, name); isCheckout(beside) {
					checkouts = append(checkouts, beside)
				}
			}
		}
		if !strings.Contains(strings.ToLower(filepath.Base(folder)), "worktree") {
			return checkouts
		}
		folder = filepath.Dir(folder)
	}
}

func isFolder(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isCheckout(folder string) bool { return isFolder(folder) && hasGit(folder) }
