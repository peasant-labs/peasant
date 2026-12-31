package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/salt"
)

// keepStoredProject keeps the remote and the project a session was stored under
// when the folder it ran in is gone. Git can no longer answer for that folder,
// so an extraction finds no remote and names the project after the path. That
// says nothing new about the session. A folder that is still there answers for
// itself, and so does a remote the recording carries. A recording that names
// another folder than it did before belongs to that one.
func (p *Pipeline) keepStoredProject(ctx context.Context, session DiscoveredSession, metadata *UnifiedMetadata) {
	if metadata == nil || derefString(metadata.Git.Remote) != "" {
		return
	}
	stat := func(path string) (os.FileInfo, error) { return p.fs.Stat(path) }
	folder := ExtractionDirectory(session, metadata.CWD, func(path string) bool {
		info, err := stat(path)
		return err == nil && info.IsDir()
	})
	if folder != "" && !folderGone(stat, folder) {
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
		if !folderGone(stat, folder) {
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
	metadata.Git.Remote, metadata.Git.Worktree, metadata.Git.Tracking = stored.Git.Remote, stored.Git.Worktree, stored.Git.Tracking
	if derefString(metadata.Git.Branch) == "" {
		metadata.Git.Branch = stored.Git.Branch
	}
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

// folderGone reports whether nothing is left at the path of a folder. A folder
// that cannot be looked at may still be there.
func folderGone(stat func(string) (os.FileInfo, error), folder string) bool {
	if folder == "" {
		return false
	}
	_, err := stat(folder)
	return errors.Is(err, fs.ErrNotExist)
}
