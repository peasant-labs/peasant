package ingest

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/peasant-labs/schema"
)

// A fallback never creates metadata. It can reuse a persisted capture only
// after proving the input, and the entry writer still checks its revision in
// the write transaction. Keep the verified bytes, not a path to reread later.
func (p *Pipeline) prepareReindexFallback(ctx context.Context, target reindexTarget) indexedMeta {
	im := indexedMeta{session: target.session, startMs: target.startMs, outputTranscriptPath: target.transcriptPath}
	// One validated read of both halves. The index must never pair bytes
	// from two different reads, and the decoded publication projection has
	// already dropped the fields the metadata document carries outside the
	// struct, so re-encoding it as the pair's metadata would be lossy.
	artifact, err := readArtifactPair(p.fs, string(p.config.OutputDir), adapterTargetMetadataPath(target), target.session.SessionID)
	if err != nil {
		slog.Warn("reindex: cannot read managed capture", "session_id", target.session.SessionID, "error", err,
			"impact", "no publication proof will be assigned", "fix", "restore the stored source and run peasant ingest")
		// Do not retry a failed read later against a potentially different file.
		im.transcriptData = []byte{}
		return im
	}
	im.transcriptData = artifact.Transcript
	im.metadataData = artifact.MetadataJSON
	reader, ok := p.store.(PublicationMetadataReader)
	if !ok {
		return im
	}
	// Proof needs metadata and its paired revision, not the old transcript
	// entries, quality metrics, or association ledger. Keep this projection
	// lightweight even when publication loads full entry bodies.
	snapshots, err := reader.LoadPublicationMetadata(ctx, []SessionID{target.session.SessionID})
	snapshot := snapshots[target.session.SessionID]
	if err != nil || snapshot.Error != nil || snapshot.Readiness != PublicationReady || snapshot.Metadata.ModelHarness != target.session.Harness || snapshot.Metadata.Source.Format != target.session.SourceFormat || snapshot.Metadata.ContentHash != schema.ComputeTranscriptHash(artifact.Transcript) {
		return im
	}
	indexer, ok := p.indexers[target.session.Harness]
	if !ok {
		return im
	}
	sourceKind := indexer.SourceKind()
	if resolver, ok := indexer.(SessionTranscriptSourceResolver); ok {
		sourceKind = resolver.TranscriptSourceKindFor(indexTargetSession(im))
	}
	if sourceKind != TranscriptSourceFile {
		// Legacy JSON captures hash the header, not the separate message/part
		// files. Equal parsed entries cannot prove metadata facts (such as a
		// model) that the index might omit. Without the original source header
		// this format has no complete byte proof; do not certify it. SQLite
		// projections are self-contained and use the verified-bytes path below.
		return im
	}
	im.captureRevision = snapshot.CaptureRevision
	return im
}

// captureFileSystem retains exactly the source reads used by extraction. The
// OpenCode JSON indexer consumes the same message/part tree, rather than a newer
// tree that happens to exist when its queued index work runs.
type captureFileSystem struct {
	FileSystem
	files map[string]captureFile
	dirs  map[string]captureDirectory
}

type captureFile struct {
	data []byte
	err  error
}

type captureDirectory struct {
	entries []os.DirEntry
	err     error
}

var _ FileSystem = (*captureFileSystem)(nil)

func newCaptureFileSystem(fs FileSystem) *captureFileSystem {
	return &captureFileSystem{FileSystem: fs, files: make(map[string]captureFile), dirs: make(map[string]captureDirectory)}
}

func (fs *captureFileSystem) release() {
	fs.files = nil
	fs.dirs = nil
}

func (fs *captureFileSystem) ReadFile(path string) ([]byte, error) {
	if file, ok := fs.files[path]; ok {
		return file.data, file.err
	}
	data, err := fs.FileSystem.ReadFile(path)
	fs.files[path] = captureFile{data: data, err: err}
	return data, err
}

func (fs *captureFileSystem) ReadDir(path string) ([]os.DirEntry, error) {
	if dir, ok := fs.dirs[path]; ok {
		return dir.entries, dir.err
	}
	entries, err := fs.FileSystem.ReadDir(path)
	fs.dirs[path] = captureDirectory{entries: entries, err: err}
	return entries, err
}

// publicationCWDProvenance says how the session's folder is known. A harness that
// records the working directory gives source_exact. One that only leads to the
// project's folder gives source_worktree. source_absent means no folder is known,
// whatever folder the session is filed under. OpenCode sessions that name none
// share one stored project, whose folder can be another session's. A Cursor
// session whose workspace name leads to no one folder keeps source_workspace: only
// the name is known. The transcript's path comes from the metadata, because a run
// over stored sessions reads Peasant's own copy.
func publicationCWDProvenance(meta *UnifiedMetadata, session DiscoveredSession) CWDProvenanceKind {
	if meta.CWD != "" {
		return CWDSourceExact
	}
	switch meta.ModelHarness {
	case HarnessCursor:
		if cursorFolderKnown(meta.Source.FilePath, session.CWD) {
			return CWDSourceWorktree
		}
		if session.CWD != "" {
			return CWDSourceWorkspace
		}
	case HarnessAntigravityCLI:
		// The adapter stores a worktree only for a workspace it found, also
		// when the discovered session did not carry one.
		if session.CWD != "" || meta.Git.Worktree != nil {
			return CWDSourceWorktree
		}
	case HarnessStrike:
		// Without a recorded worktree the adapter stores the transcript's own
		// folder as one.
		if worktree := meta.Git.Worktree; worktree != nil && *worktree != filepath.Dir(meta.Source.FilePath) {
			return CWDSourceWorktree
		}
	case HarnessClaudeCode:
		if claudeFolderKnown(meta.Source.FilePath) {
			return CWDSourceWorktree
		}
	}
	return CWDSourceAbsent
}

// cursorFolderKnown reports whether the folder discovery gave a Cursor session is
// the one folder its workspace is named after. Discovery otherwise falls back to a
// parent folder, or to the folder Cursor keeps the session in.
func cursorFolderKnown(transcript, folder string) bool {
	source, ok := parseCursorSourcePath(transcript)
	if !ok || !filepath.IsAbs(folder) {
		return false
	}
	root := filepath.VolumeName(folder) + string(filepath.Separator)
	slug, ok := cutPrefixFold(cursorSlug(source.Workspace), cursorSlug(root))
	return ok && onlyFolderNamed(root, strings.TrimPrefix(slug, "-"), folder, cursorSlug)
}

// claudeFolderKnown reports whether the name of a Claude Code session's transcript
// folder leads to one folder on this computer, the one the adapter decodes.
func claudeFolderKnown(transcript string) bool {
	encoded := filepath.Base(filepath.Dir(transcript))
	root, slug, ok := splitSlugRoot(encoded)
	return ok && onlyFolderNamed(root, slug, DecodeClaudeSlug(encoded, osDirectoryExists), claudeSlugName)
}

// claudeSlugName writes a folder name the way Claude Code does: every character
// other than an ASCII letter or digit is a dash.
func claudeSlugName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, name)
}

// onlyFolderNamed reports whether folder is the one folder below root whose path
// from there is written as slug. A dash can stand for a separator or for a
// character in a name, so "a-b" can be "a/b" and "a-b" at once; then the name does
// not say which. A folder that cannot be listed may hide a second one, so it
// proves nothing either. Case is ignored, as many file systems do.
func onlyFolderNamed(root, slug, folder string, nameSlug func(string) string) bool {
	found, certain := foldersNamed(root, slug, nameSlug)
	return certain && len(found) == 1 && strings.EqualFold(found[0], filepath.Clean(folder))
}

func foldersNamed(parent, slug string, nameSlug func(string) string) (folders []string, certain bool) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, false
	}
	for _, entry := range entries {
		own := nameSlug(entry.Name())
		rest, ok := cutPrefixFold(slug, own)
		if own == "" || !ok || rest != "" && rest[0] != '-' {
			continue
		}
		folder := filepath.Join(parent, entry.Name())
		if !osDirectoryExists(folder) {
			continue
		}
		if rest == "" {
			folders = append(folders, folder)
			continue
		}
		below, sure := foldersNamed(folder, rest[1:], nameSlug)
		if !sure {
			return nil, false
		}
		folders = append(folders, below...)
	}
	return folders, true
}

func cutPrefixFold(s, prefix string) (rest string, ok bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return s, false
	}
	return s[len(prefix):], true
}

// ValidatePublicationCaptureSnapshot reports why a recorded metadata snapshot
// and a working-directory provenance kind do not form a publication-capture
// agreement. It is the ONE rule the store enforces when it records a capture and
// the pipeline applies before it certifies one, so a caller never supplies a
// snapshot the store must refuse. A nil return means the snapshot is a capture;
// any error names the reason it is not, and the caller must record nothing and
// leave the stored provenance exactly as it was.
func ValidatePublicationCaptureSnapshot(m *schema.UnifiedMetadata, kind CWDProvenanceKind) error {
	if _, err := NewCWDProvenanceKind(string(kind)); err != nil {
		return err
	}
	if kind == CWDNotRecovered {
		return errors.New("source has not been inspected")
	}
	if (kind == CWDSourceExact) != (m.CWD != "") {
		return errors.New("CWD and its source provenance disagree")
	}
	if !MetadataSchemaVersionIsCurrent(m.SchemaVersion) {
		return errors.New("unsupported metadata schema")
	}
	if _, err := schema.NewSessionID(string(m.SessionID)); err != nil {
		return errors.New("invalid metadata session identity")
	}
	if _, err := schema.NewProjectHash(string(m.Project.Hash)); err != nil {
		return errors.New("invalid metadata project identity")
	}
	if _, err := schema.NewTranscriptContentHash(m.ContentHash); err != nil {
		return errors.New("invalid captured content digest")
	}
	if m.MetadataHash != schema.ComputeMetadataHash(m) {
		return errors.New("metadata integrity digest does not match snapshot")
	}
	return nil
}
