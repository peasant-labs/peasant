package ingest

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/salt"
)

// keepStoredProject keeps the remote and the project a session was stored under
// when git cannot answer for the folder it ran in (folderAnswers). An extraction
// then finds no remote and names the project after the path, which says nothing
// new about the session. A folder git can read answers for itself, and so does a
// remote the recording carries. A session that names another folder than before
// belongs to that one. When the harness names another project folder, its remote
// says whether it is the same project.
func (p *Pipeline) keepStoredProject(ctx context.Context, session DiscoveredSession, metadata *UnifiedMetadata) {
	if metadata == nil || derefString(metadata.Git.Remote) != "" {
		return
	}
	folder := ExtractionDirectory(session, metadata.CWD, func(path string) bool {
		info, err := p.fs.Stat(path)
		return err == nil && info.IsDir()
	})
	if folderAnswers(ctx, p.fs, p.git, folder) {
		return
	}
	stored := p.storedProjectMetadata(ctx, session)
	if stored == nil || stored.HostSlug == "" || stored.Project.Hash == "" {
		return
	}
	sameProject := metadata.Project.Hash == stored.Project.Hash && metadata.HostSlug == stored.HostSlug
	if sameProject && derefString(stored.Git.Remote) == "" {
		// Nothing was lost, and the name the harness gives the project can be new.
		return
	}
	if folder == "" {
		folder = KnownSession{GitWorktree: derefString(stored.Git.Worktree), CanonicalCwd: stored.Project.FilePath}.WorkingDirectory()
		if folder == "" || folderAnswers(ctx, p.fs, p.git, folder) {
			return
		}
	}
	saved := p.storedMetadataForDecision(ctx, session)
	if saved != nil && saved.Redaction.Applied {
		saved = nil
	}
	if saved != nil && saved.CWD != "" && metadata.CWD != "" && saved.CWD != metadata.CWD {
		return
	}
	remote, named := derefString(stored.Git.Remote), derefString(stored.Git.Remote)
	sameFolder := saved != nil && saved.Project.FilePath == metadata.Project.FilePath
	newFolder := !sameFolder && folderAnswers(ctx, p.fs, p.git, metadata.Project.FilePath)
	if newFolder && !folderHasRemote(ctx, p.git, metadata.Project.FilePath, remote) {
		return
	}
	if strings.HasPrefix(stored.HostSlug.String(), defaults.UntrackedPrefix) {
		// The project is named after a path. It can have a remote all the same,
		// one that the commits of the session gave it.
		if saved == nil && !isWithinWorktree(metadata.CWD, stored.Project.FilePath) {
			return
		}
		named = ""
	}
	hash, slug := p.projectIdentifiersOf(stored, named)
	metadata.HostSlug, metadata.Project.Hash = slug, hash
	metadata.Git.Remote, metadata.Git.Tracking = stored.Git.Remote, stored.Git.Tracking
	if derefString(metadata.Git.Branch) == "" {
		metadata.Git.Branch = stored.Git.Branch
	}
	if newFolder {
		// The same repository at the folder the harness names now.
		return
	}
	metadata.Git.Worktree = stored.Git.Worktree
	if saved != nil && saved.Project.Hash == stored.Project.Hash {
		metadata.Project.FilePath, metadata.Project.Name = saved.Project.FilePath, saved.Project.Name
	} else if name := RepoNameFromRemote(remote); name != "" {
		metadata.Project.Name = name
	}
}

// projectIdentifiersOf returns the ids a session is stored under. An early build
// made them without the salt of this installation, and those are made again.
func (p *Pipeline) projectIdentifiersOf(stored *UnifiedMetadata, remote string) (ProjectHash, HostSlug) {
	for _, path := range []string{stored.Project.FilePath, derefString(stored.Git.Worktree)} {
		unsalted, _, err := DeriveProjectIdentifiers(salt.Salt{}, remote, path)
		if err != nil || unsalted != stored.Project.Hash {
			continue
		}
		if hash, slug, err := DeriveProjectIdentifiers(p.salt, remote, path); err == nil {
			return hash, slug
		}
	}
	return stored.Project.Hash, stored.HostSlug
}

// storedProjectMetadata reads what is recorded for a session. The database
// decides: a harvest that was stopped can leave a saved file that is ahead of
// it. The file answers for a harvest without a database.
func (p *Pipeline) storedProjectMetadata(ctx context.Context, session DiscoveredSession) *UnifiedMetadata {
	if reader, ok := p.store.(StoredMetadataReader); ok {
		data, err := reader.ReadStoredMetadata(ctx, session.SessionID)
		var stored UnifiedMetadata
		if err == nil && len(data) > 0 && json.Unmarshal(data, &stored) == nil {
			return &stored
		}
	}
	return p.storedMetadataForDecision(ctx, session)
}

// folderAnswers reports whether git can say which remote a folder has, none
// included. It cannot for a folder that is gone or cannot be listed, nor for one
// in a repository whose own files cannot be read, such as a worktree whose main
// checkout is gone.
func folderAnswers(ctx context.Context, files FileSystem, git GitResolver, folder string) bool {
	if folder == "" {
		return false
	}
	if _, err := files.ReadDir(folder); err != nil {
		return false
	}
	for at := folder; ; at = filepath.Dir(at) {
		if _, err := files.Stat(filepath.Join(at, ".git")); err == nil {
			_, err = git.Worktree(ctx, folder)
			return err == nil
		}
		if filepath.Dir(at) == at {
			return true
		}
	}
}

// folderHasRemote reports whether a folder belongs to the repository of a remote.
// A harness can name the folder of a session's project beside the folder the
// session ran in, and move a session to another project. The main checkout of a
// deleted worktree is still the project the session was stored with.
func folderHasRemote(ctx context.Context, git GitResolver, folder, remote string) bool {
	found := ResolveGitRemoteURL(ctx, git, folder, "", "")
	return found != "" && NormalizeRemoteForMatch(found) == NormalizeRemoteForMatch(remote)
}
