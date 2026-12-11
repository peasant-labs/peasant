package pull

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/google/uuid"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// installJournal spans the filesystem/index boundary, not a remote operation.
// Paths are derived from the requested transcript; only the random staging name
// is persisted. No account-private collective metadata belongs here.
type installJournal struct {
	Version        int              `json:"version"`
	Stage          string           `json:"stage"`
	Digest         string           `json:"digest"`
	Commit         store.PullCommit `json:"commit"`
	ReplaceInvalid bool             `json:"replaceInvalid,omitempty"`
	MetadataOnly   bool             `json:"metadataOnly,omitempty"`
	// ManifestStaged marks a metadata-only install that also staged an
	// advanced pull manifest (a new annotation identity revision and
	// confirmation time, nothing else). The digest then binds the staged
	// manifest, and recovery publishes it beside the staged metadata.
	ManifestStaged bool `json:"manifestStaged,omitempty"`
}

const installJournalVersion = 1
const stageOwnerFilename = ".pull-stage-owner"

func lockContentInstall(ctx context.Context, root string, id schema.TranscriptID) (func() error, error) {
	locker, err := store.NewFileSessionLocker(filepath.Join(root, ".pull-locks"))
	if err != nil {
		return nil, err
	}
	lockID, err := schema.NewSessionID(id.String())
	if err != nil {
		return nil, err
	}
	return locker.LockExclusive(ctx, lockID)
}

func syncContentPath(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	flags := os.O_RDWR
	if info.IsDir() {
		// Windows does not expose a portable directory flush through os.File.
		// File data is flushed; rename/restart guarantees still apply there.
		if runtime.GOOS == "windows" {
			return nil
		}
		flags = os.O_RDONLY
	}
	file, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func (p *Pipeline) syncInstallMove(ctx context.Context, root, final string) error {
	return errors.Join(p.syncBarrier(ctx, root), p.syncBarrier(ctx, filepath.Dir(final)))
}

// syncBarrier takes one durability barrier on the install path and counts it
// before the barrier runs, so a failed barrier is still counted as work the
// pull attempted. It lives beside syncInstall because it is the counted form of
// the same durability wrapper, not instrumentation-only code.
func (p *Pipeline) syncBarrier(ctx context.Context, path string) error {
	countFsync(ctx)
	return p.syncInstall(path)
}

// commitPullTx projects one pull commit through the store in the single
// CommitPull transaction, inside the DB-TX stage span. The error wrapping is
// the install recovery prose both callers already reported.
func (p *Pipeline) commitPullTx(ctx context.Context, commit store.PullCommit, action string) error {
	span, spanCtx := StageSpan(ctx, perf.StagePullDBTx)
	err := p.store.CommitPull(spanCtx, commit)
	span.End(SpanOutcome(err), nil)
	if err != nil {
		return installError(fmt.Errorf("%s: %w", action, err))
	}
	return nil
}

// Flush entries beneath the established data anchor, including directories lock
// setup may have created. Flush every parent in that bounded namespace, whether
// this process or a peer created it; no racy creation/ownership census is needed.
// Unchanged ancestors above the Store's data anchor require traversal only.
//
// The chain is a RUN-WIDE durability point, so it is flushed once per pipeline:
// the first LOCK stage flushes every directory the run's MkdirAll calls could
// have created, and a later transcript's MkdirAll then finds each ancestor
// already present and adds no entry, so there is nothing new to make durable.
// Measured on a four-transcript pull (2026-12-02, revision 1bfc7140, local
// village over loopback): the per-transcript re-flush took 3 of the 20 fsyncs
// each forced re-pull install paid and 3 of the 18 per cold install, and it
// repeated a chain that had not changed since the first transcript's flush.
//
// The lock is held across the flush itself, so transcripts pulled in parallel
// wait for the first flush instead of each flushing the same chain.
func (p *Pipeline) syncInstallAncestors(ctx context.Context, path string) error {
	p.installMu.Lock()
	defer p.installMu.Unlock()
	if p.ancestorsSynced {
		return nil
	}
	if err := p.syncInstallAncestorsChain(ctx, path); err != nil {
		return err
	}
	p.ancestorsSynced = true
	return nil
}

func (p *Pipeline) syncInstallAncestorsChain(ctx context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	configuredRoot, err := filepath.Abs(p.pullsRoot)
	if err != nil {
		return err
	}
	anchor := filepath.Dir(configuredRoot)
	rel, err := filepath.Rel(anchor, abs)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("pull installation: creation barriers must remain beneath the established data anchor")
	}
	for {
		if err := p.syncBarrier(ctx, abs); err != nil {
			return err
		}
		if abs == anchor {
			return nil
		}
		abs = filepath.Dir(abs)
	}
}

func (p *Pipeline) installRoot(host string, id schema.TranscriptID) string {
	return filepath.Join(p.pullsRoot, host, ".install-"+id.String())
}

func installError(err error) error {
	return fmt.Errorf("peasant village pull: content/index installation interrupted: %w; complete published files and any previous backup are retained; retry the pull (or --force) to validate files and repair the index before cleanup", err)
}

// updateMetadata publishes a changed metadata snapshot without transferring blob
// bytes. The annotation provenance remains unchanged; the derived row is
// projected through the same recoverable install boundary.
//
// confirmedAt is nonzero only when this run's annotation read confirmed every
// recorded author unchanged under meta's known annotation identity revision.
// The manifest is then advanced to that revision and confirmation time in the
// same install, even when the metadata itself is unchanged, so the next pull
// can skip the re-read; no other manifest field changes.
func (p *Pipeline) updateMetadata(ctx context.Context, host string, id schema.TranscriptID, meta *schema.PullTranscriptInfo, dryRun bool, confirmedAt int64) error {
	if dryRun {
		return nil
	}
	dir := p.pullDir(host, id)
	data, err := p.fs.ReadFile(filepath.Join(dir, MetadataFilename))
	if err != nil {
		return installError(err)
	}
	old, err := village.DecodePullTranscriptInfo(data)
	if err != nil {
		return installError(err)
	}
	a, err := json.Marshal(old)
	if err != nil {
		return installError(err)
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return installError(err)
	}
	metadataChanged := !bytes.Equal(a, b)
	if !metadataChanged && confirmedAt == 0 {
		return nil
	}
	manifest, ok := p.storedManifest(dir)
	if !ok {
		return installError(fmt.Errorf("metadata update requires a validated previous manifest"))
	}
	advanceManifest := false
	if confirmedAt != 0 {
		advanced := manifest
		advanced.AnnotationIdentityRevision = cloneAnnotationIdentityRevision(meta.AnnotationIdentityRevision)
		advanced.AnnotationsConfirmedAt = confirmedAt
		before, err := json.Marshal(manifest)
		if err != nil {
			return installError(err)
		}
		after, err := json.Marshal(advanced)
		if err != nil {
			return installError(err)
		}
		advanceManifest = !bytes.Equal(before, after)
		manifest = advanced
	}
	if !metadataChanged && !advanceManifest {
		return nil
	}
	commit := p.buildCommit(host, dir, manifest.ServedBlobHash, p.clock.NowUnixMilli(), meta, nil)
	commit.Transcript.FirstPulledAt = manifest.PulledAt
	commit.Transcript.AnnotationCount = len(manifest.Annotations)
	return p.installContent(ctx, host, id, nil, meta, manifest, commit, false, true, advanceManifest)
}

// installContent stages and publishes a pull. A content install stages the
// blob, the metadata and the manifest. A metadata-only install stages the
// metadata, plus the manifest when stageManifest is set (an advanced
// annotation identity confirmation); stageManifest has no effect on a content
// install, which always stages the manifest.
func (p *Pipeline) installContent(ctx context.Context, host string, id schema.TranscriptID, blob []byte, meta *schema.PullTranscriptInfo, manifest PullManifest, commit store.PullCommit, replaceInvalid, metadataOnly, stageManifest bool) (err error) {
	// INSTALL spans the staged write, the durability barriers, the journal, and
	// the recovery it ends with (which carries its own RECOVER and DB-TX
	// spans), so the install cost is readable as one number per transcript.
	span, ctx := StageSpan(ctx, perf.StagePullInstall)
	defer func() { span.End(SpanOutcome(err), nil) }()
	root := p.installRoot(host, id)
	if info, err := p.fs.Lstat(root); err == nil && (!info.IsDir() || info.Mode()&fs.ModeSymlink != 0) {
		return installError(fmt.Errorf("owned install namespace is not a real directory; no files removed"))
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return installError(err)
	}
	name := uuid.NewString()
	stage := filepath.Join(root, name)
	if err := p.fs.MkdirAll(stage, defaults.PrivateDirPerm); err != nil {
		return installError(err)
	}
	if err := p.fs.WriteFile(filepath.Join(stage, stageOwnerFilename), []byte(id.String()), defaults.PrivateFilePerm); err != nil {
		return installError(errors.Join(err, p.fs.RemoveAll(stage)))
	}
	if err := p.syncBarrier(ctx, filepath.Join(stage, stageOwnerFilename)); err != nil {
		return installError(err)
	}
	var stageErr error
	files := []string{TranscriptFilename, MetadataFilename, ManifestFilename}
	if metadataOnly {
		files = []string{MetadataFilename}
		stageErr = p.fs.MkdirAll(stage, defaults.PrivateDirPerm)
		if stageErr == nil {
			var data []byte
			data, stageErr = json.MarshalIndent(meta, "", "  ")
			if stageErr == nil {
				stageErr = p.fs.WriteFile(filepath.Join(stage, MetadataFilename), data, defaults.PrivateFilePerm)
			}
		}
		if stageErr == nil && stageManifest {
			files = append(files, ManifestFilename)
			var data []byte
			data, stageErr = json.MarshalIndent(manifest, "", "  ")
			if stageErr == nil {
				stageErr = p.fs.WriteFile(filepath.Join(stage, ManifestFilename), data, defaults.PrivateFilePerm)
			}
		}
	} else {
		stageErr = p.stageFiles(stage, blob, meta, manifest)
	}
	if stageErr != nil {
		return installError(errors.Join(stageErr, p.fs.RemoveAll(stage)))
	}
	for _, file := range files {
		if err := p.syncBarrier(ctx, filepath.Join(stage, file)); err != nil {
			return installError(err)
		}
	}
	if err := p.syncBarrier(ctx, stage); err != nil {
		return installError(err)
	}
	if err := p.syncInstallMove(ctx, root, p.pullDir(host, id)); err != nil {
		return installError(err)
	}
	digestDir := stage
	manifestPath := filepath.Join(stage, ManifestFilename)
	if metadataOnly {
		digestDir = p.pullDir(host, id)
		if !stageManifest {
			manifestPath = filepath.Join(digestDir, ManifestFilename)
		}
	}
	digest, err := p.contentDigestWithFiles(ctx, digestDir, manifestPath, filepath.Join(stage, MetadataFilename), host, id)
	if err != nil {
		return installError(err)
	}
	// A content install's digest binds the staged bytes this call just wrote and
	// verified; recovery may reuse it (same process, lock held). A metadata-only
	// install's digest mixes the published blob with the staged metadata, which
	// the metadata recovery path validates differently, so it carries no known
	// digest.
	stageDigest := digest
	if metadataOnly {
		stageDigest = ""
	}
	j := installJournal{Version: installJournalVersion, Stage: name, Digest: digest, Commit: commit, ReplaceInvalid: replaceInvalid, MetadataOnly: metadataOnly, ManifestStaged: metadataOnly && stageManifest}
	data, err := json.Marshal(j)
	if err != nil {
		return installError(err)
	}
	journal := filepath.Join(root, "journal.json")
	if err := p.fs.WriteFile(journal+".tmp", data, defaults.PrivateFilePerm); err != nil {
		return installError(err)
	}
	if err := p.syncBarrier(ctx, journal+".tmp"); err != nil {
		return installError(err)
	}
	if err := p.fs.Rename(journal+".tmp", journal); err != nil {
		return installError(err)
	}
	if err := p.syncBarrier(ctx, root); err != nil {
		return installError(err)
	}
	return p.recoverInstall(ctx, host, id, replaceInvalid, stageDigest)
}

// contentDigest validates the complete file set and binds the journal to exact
// bytes, including metadata/provenance. The transport's ETag remains separate.
func (p *Pipeline) contentDigest(ctx context.Context, dir, host string, id schema.TranscriptID) (string, error) {
	return p.contentDigestWithFiles(ctx, dir, filepath.Join(dir, ManifestFilename), filepath.Join(dir, MetadataFilename), host, id)
}

// contentDigestWithFiles is contentDigest with the manifest and metadata read
// from the given paths (a staged copy or the published one) and the blob from
// dir.
func (p *Pipeline) contentDigestWithFiles(ctx context.Context, dir, manifestPath, metadataPath, host string, id schema.TranscriptID) (string, error) {
	if err := p.validateDirectory(dir); err != nil {
		return "", err
	}
	for _, path := range []string{manifestPath, filepath.Join(dir, TranscriptFilename), metadataPath} {
		if err := p.validateRegular(path); err != nil {
			return "", err
		}
	}
	var manifest PullManifest
	var meta schema.PullTranscriptInfo
	m, err := p.fs.ReadFile(manifestPath)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(m, &manifest); err != nil {
		return "", err
	}
	b, err := p.fs.ReadFile(filepath.Join(dir, TranscriptFilename))
	if err != nil {
		return "", err
	}
	d, err := p.fs.ReadFile(metadataPath)
	if err != nil {
		return "", err
	}
	if meta, err = village.DecodePullTranscriptInfo(d); err != nil {
		return "", err
	}
	metaOwnerID, _ := publicPersonColumns(meta.Owner)
	if len(b) == 0 ||
		manifest.ManifestVersion != PullManifestVersion ||
		manifest.TranscriptID != id || meta.TranscriptID != id ||
		manifest.VillageHost != host || manifest.VillageURL != p.creds.VillageURL ||
		manifest.OwnerUserID != metaOwnerID ||
		manifest.LocalSessionID != meta.LocalID || manifest.ServedBlobHash == "" {
		return "", fmt.Errorf("validate complete pull files: manifest, metadata or blob identity does not match transcript %s; retain files and re-pull with --force", id)
	}
	if actual := schema.ComputeTranscriptHash(b); actual != manifest.ServedBlobHash {
		countBlobHash(ctx, len(b))
		return "", fmt.Errorf("validate complete pull files: blob checksum does not match manifest for transcript %s; previous content retained; retry with --force", id)
	} else {
		countBlobHash(ctx, len(b))
	}
	// Hash each component first so concatenation has an unambiguous boundary.
	return schema.ComputeTranscriptHash([]byte(schema.ComputeTranscriptHash(m) + schema.ComputeTranscriptHash(b) + schema.ComputeTranscriptHash(d))), nil
}

func (p *Pipeline) exists(path string) (bool, error) {
	_, err := p.fs.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// recoverInstall is called with exclusive per-transcript OS ownership. It never
// removes a prior directory until exact replacement bytes and index commit have
// both been verified. Repeated index commits are idempotent store projections.
//
// knownStageDigest carries the content digest the SAME pipeline run computed
// over the staged bytes it just wrote and fsynced (installContent); an empty
// value — every crash-recovery entry — makes recovery re-read and re-hash the
// staged bytes itself, so a stage this process did not just verify is never
// trusted. Measured (2026-12-02, revision 1bfc7140, local village over
// loopback): the unconditionally repeated stage digest was 1 of the 5 blob
// read+hash passes each forced re-pull install paid and 1 of 3 per cold
// install, over bytes the same process had verified microseconds earlier.
func (p *Pipeline) recoverInstall(ctx context.Context, host string, id schema.TranscriptID, force bool, knownStageDigest string) (err error) {
	// RECOVER spans validation, the atomic renames, and the journal cleanup; the
	// index commit inside it records its own DB-TX span.
	span, ctx := StageSpan(ctx, perf.StagePullRecover)
	defer func() { span.End(SpanOutcome(err), nil) }()
	root := p.installRoot(host, id)
	if info, err := p.fs.Lstat(root); err == nil && (!info.IsDir() || info.Mode()&fs.ModeSymlink != 0) {
		return installError(fmt.Errorf("owned recovery namespace is not a real directory; no files removed"))
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return installError(err)
	}
	journal := filepath.Join(root, "journal.json")
	if present, err := p.exists(journal); err != nil {
		return installError(err)
	} else if present {
		if err := p.validateRegular(journal); err != nil {
			return installError(err)
		}
	}
	data, err := p.fs.ReadFile(journal)
	if errors.Is(err, fs.ErrNotExist) {
		return p.cleanAbandonedStages(root, id)
	}
	if err != nil {
		return installError(err)
	}
	var j installJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return installError(err)
	}
	if err := normalizeJournalAnnotations(&j.Commit); err != nil {
		return installError(err)
	}
	stageID, err := uuid.Parse(j.Stage)
	final := p.pullDir(host, id)
	if err != nil ||
		j.Version != installJournalVersion ||
		stageID.String() != j.Stage ||
		j.Digest == "" ||
		j.Commit.Transcript.TranscriptID != id ||
		j.Commit.Transcript.VillageHost != host || j.Commit.Transcript.PullDir != final {
		return installError(fmt.Errorf("invalid install journal identity; no files were removed"))
	}
	stage := filepath.Join(root, j.Stage)
	if present, err := p.exists(stage); err != nil {
		return installError(err)
	} else if present {
		if err := p.validateStage(stage, id); err != nil {
			return installError(err)
		}
	}
	if j.MetadataOnly {
		return p.recoverMetadata(ctx, host, id, root, stage, j)
	}
	backup := filepath.Join(root, "previous")
	staged, err := p.exists(stage)
	if err != nil {
		return installError(err)
	}
	if staged {
		digest := knownStageDigest
		if digest == "" {
			digest, err = p.contentDigest(ctx, stage, host, id)
			if err != nil {
				return installError(err)
			}
		}
		if digest != j.Digest {
			return installError(fmt.Errorf("staged file checksum differs from journal; previous content retained"))
		}
		if err := p.validateProjection(stage, j.Commit, false); err != nil {
			return installError(err)
		}
		present, err := p.exists(final)
		if err != nil {
			return installError(err)
		}
		if present {
			if err := p.validateDirectory(final); err != nil {
				return installError(err)
			}
			if _, err := p.contentDigest(ctx, final, host, id); err != nil && !j.ReplaceInvalid && !force {
				return installError(err)
			}
			previous, err := p.exists(backup)
			if err != nil {
				return installError(err)
			}
			if previous {
				return installError(fmt.Errorf("prior backup already exists; no files removed"))
			}
			if err := p.fs.Rename(final, backup); err != nil {
				return installError(err)
			}
			// No barrier between this rename and the publish rename below: the
			// journal stays authoritative until the final cleanup succeeds, and
			// every intermediate state — either rename durable or lost — replays
			// correctly from the journal (the stage is re-digested and renamed,
			// or the published set is re-validated and the index re-committed
			// idempotently). Measured (2026-12-02, revision 1bfc7140): this
			// repeated barrier pair was 2 of the 20 fsyncs a forced re-pull
			// install paid, and guarded no state the journal does not already
			// recover.
		}
		if err := p.fs.Rename(stage, final); err != nil {
			return installError(err)
		}
		if err := p.syncInstallMove(ctx, root, final); err != nil {
			return installError(err)
		}
	} else if err := p.syncInstallMove(ctx, root, final); err != nil {
		// A crash-recovery entry (no staged copy left): a previous run's
		// renames may not be durable yet, so flush them before the published
		// set is validated and its index committed. When this run staged and
		// renamed the copy itself, the barrier pair above already covers it.
		return installError(err)
	}
	if err := p.validateStage(final, id); err != nil {
		return installError(err)
	}
	digest, err := p.contentDigest(ctx, final, host, id)
	if err != nil {
		return installError(err)
	}
	if digest != j.Digest {
		return installError(fmt.Errorf("published file checksum differs from journal; backup retained"))
	}
	if err := p.validateProjection(final, j.Commit, j.MetadataOnly); err != nil {
		return installError(err)
	}
	if err := p.commitPullTx(ctx, j.Commit, "project published files into database"); err != nil {
		return err
	}
	if err := p.fs.RemoveAll(backup); err != nil {
		return installError(err)
	}
	if err := p.syncBarrier(ctx, root); err != nil {
		return installError(err)
	}
	if err := p.fs.Remove(journal); err != nil {
		return installError(err)
	}
	if err := p.syncBarrier(ctx, root); err != nil {
		return installError(err)
	}
	return p.cleanAbandonedStages(root, id)
}

func (p *Pipeline) validateDirectory(path string) error {
	info, err := p.fs.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("pull installation: expected a real directory, not a symlink; no unowned content may be published")
	}
	return nil
}
func (p *Pipeline) validateRegular(path string) error {
	info, err := p.fs.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("pull installation: expected a regular file, not a symlink or special file; retain previous content and repair the owned stage")
	}
	return nil
}
func (p *Pipeline) validateStage(path string, id schema.TranscriptID) error {
	if err := p.validateDirectory(path); err != nil {
		return err
	}
	marker := filepath.Join(path, stageOwnerFilename)
	if err := p.validateRegular(marker); err != nil {
		return err
	}
	owner, err := p.fs.ReadFile(marker)
	if err != nil {
		return err
	}
	if string(owner) != id.String() {
		return fmt.Errorf("pull installation: stage ownership marker does not match transcript; no files removed")
	}
	return nil
}

// Metadata publication is an atomic file replacement, so content/provenance
// paths never move. Keep the previous metadata until the new projection commits.
//
// A journal with ManifestStaged also staged an advanced manifest. Each staged
// file is published on its own, keyed on its presence: the metadata first,
// then the manifest. A crash between the two renames leaves only the manifest
// staged, and recovery validates the journal digest over the files as they
// then stand (staged where still staged, published otherwise) before it
// publishes the rest. updateMetadata stages a manifest that differs from the
// published one only in the annotation identity revision and confirmation
// time, so it needs no backup: losing the old values loses nothing a later
// annotation read does not restore.
func (p *Pipeline) recoverMetadata(ctx context.Context, host string, id schema.TranscriptID, root, stage string, j installJournal) error {
	final := p.pullDir(host, id)
	metadata := filepath.Join(final, MetadataFilename)
	manifest := filepath.Join(final, ManifestFilename)
	stagedMetadata := filepath.Join(stage, MetadataFilename)
	stagedManifest := filepath.Join(stage, ManifestFilename)
	backup := filepath.Join(root, "previous-metadata.json")
	staged, err := p.exists(stagedMetadata)
	if err != nil {
		return installError(err)
	}
	manifestStaged := false
	if j.ManifestStaged {
		if manifestStaged, err = p.exists(stagedManifest); err != nil {
			return installError(err)
		}
	}
	if staged || manifestStaged {
		metadataPath := metadata
		if staged {
			metadataPath = stagedMetadata
		}
		manifestPath := manifest
		if manifestStaged {
			manifestPath = stagedManifest
		}
		digest, err := p.contentDigestWithFiles(ctx, final, manifestPath, metadataPath, host, id)
		if err != nil {
			return installError(err)
		}
		if digest != j.Digest {
			return installError(fmt.Errorf("staged metadata checksum differs from journal; previous metadata retained"))
		}
		if err := p.validateProjectionWithFiles(final, manifestPath, metadataPath, j.Commit, true); err != nil {
			return installError(err)
		}
	}
	if staged {
		// A crash during a backup copy cannot make a partial file authoritative.
		// Staged metadata still present means the original has not been replaced.
		if err := p.fs.CopyFile(metadata, backup+".tmp", defaults.PrivateFilePerm); err != nil {
			return installError(err)
		}
		if err := p.syncBarrier(ctx, backup+".tmp"); err != nil {
			return installError(err)
		}
		if err := p.fs.Rename(backup+".tmp", backup); err != nil {
			return installError(err)
		}
		if err := p.syncBarrier(ctx, root); err != nil {
			return installError(err)
		}
		if err := p.fs.Rename(stagedMetadata, metadata); err != nil {
			return installError(err)
		}
	}
	if manifestStaged {
		if err := p.fs.Rename(stagedManifest, manifest); err != nil {
			return installError(err)
		}
	}
	if err := p.syncBarrier(ctx, final); err != nil {
		return installError(err)
	}
	if present, err := p.exists(stage); err != nil {
		return installError(err)
	} else if present {
		if err := p.syncBarrier(ctx, stage); err != nil {
			return installError(err)
		}
	}
	digest, err := p.contentDigest(ctx, final, host, id)
	if err != nil {
		return installError(err)
	}
	if digest != j.Digest {
		return installError(fmt.Errorf("published metadata checksum differs from journal; previous metadata retained"))
	}
	if err := p.validateProjection(final, j.Commit, true); err != nil {
		return installError(err)
	}
	if err := p.commitPullTx(ctx, j.Commit, "project published metadata into database"); err != nil {
		return err
	}
	if err := p.fs.RemoveAll(backup); err != nil {
		return installError(err)
	}
	if err := p.syncBarrier(ctx, root); err != nil {
		return installError(err)
	}
	if err := p.fs.Remove(filepath.Join(root, "journal.json")); err != nil {
		return installError(err)
	}
	if err := p.syncBarrier(ctx, root); err != nil {
		return installError(err)
	}
	return p.cleanAbandonedStages(root, id)
}

func (p *Pipeline) validateProjection(dir string, commit store.PullCommit, metadataOnly bool) error {
	return p.validateProjectionWithFiles(dir, filepath.Join(dir, ManifestFilename), filepath.Join(dir, MetadataFilename), commit, metadataOnly)
}

func (p *Pipeline) validateProjectionWithFiles(dir, manifestPath, metadataPath string, commit store.PullCommit, metadataOnly bool) error {
	data, err := p.fs.ReadFile(metadataPath)
	if err != nil {
		return err
	}
	meta, err := village.DecodePullTranscriptInfo(data)
	if err != nil {
		return err
	}
	manifest, ok := p.manifestAt(manifestPath)
	if !ok {
		return fmt.Errorf("cannot validate index projection without complete manifest")
	}
	annotations := make([]schema.PullAnnotation, 0, len(commit.Annotations))
	for _, row := range commit.Annotations {
		a, err := village.DecodePullAnnotation([]byte(row.Payload))
		if err != nil {
			return err
		}
		annotations = append(annotations, a)
	}
	if err := validatePulledAnnotations(annotations); err != nil {
		return err
	}
	if metadataOnly {
		if len(annotations) != 0 {
			return fmt.Errorf("metadata-only index projection contains new annotations")
		}
	} else {
		a, err := json.Marshal(manifestAnnotations(annotations))
		if err != nil {
			return err
		}
		b, err := json.Marshal(manifest.Annotations)
		if err != nil {
			return err
		}
		if !bytes.Equal(a, b) {
			return fmt.Errorf("journal annotation projection differs from published provenance; previous backup retained")
		}
	}
	expected := p.buildCommit(manifest.VillageHost, commit.Transcript.PullDir, manifest.ServedBlobHash, commit.Transcript.LastPulledAt, &meta, annotations)
	expected.Transcript.FirstPulledAt = manifest.PulledAt
	// Metadata-only projection leaves existing annotation rows untouched.
	expected.Transcript.AnnotationCount = len(manifest.Annotations)
	a, err := json.Marshal(expected)
	if err != nil {
		return err
	}
	b, err := json.Marshal(commit)
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return fmt.Errorf("journal index projection does not match published metadata and provenance; no index changes committed")
	}
	return nil
}

func (p *Pipeline) cleanAbandonedStages(root string, transcriptID schema.TranscriptID) error {
	entries, err := p.fs.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return installError(err)
	}
	for _, entry := range entries {
		if (entry.Name() == "journal.json.tmp" || entry.Name() == "previous-metadata.json.tmp") && !entry.IsDir() {
			if err := p.fs.Remove(filepath.Join(root, entry.Name())); err != nil {
				return installError(err)
			}
			continue
		}
		id, err := uuid.Parse(entry.Name())
		if err == nil && id.String() == entry.Name() && entry.IsDir() {
			owner, err := p.fs.ReadFile(filepath.Join(root, entry.Name(), stageOwnerFilename))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return installError(err)
			}
			if string(owner) != transcriptID.String() {
				continue
			}
			if err := p.fs.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
				return installError(err)
			}
		}
	}
	return nil
}

// normalizeJournalAnnotations re-encodes each journaled annotation payload in
// the shape this CLI writes. A journal left by an earlier CLI holds payloads
// in the pull contract 0.2.0 shape (authorUserId/authorUsername); decoding
// them through the same reader as a fresh pull and re-encoding makes the
// journal compare equal to the projection rebuilt from the published files, so
// an interrupted install from an older CLI recovers. The journaled author
// columns are kept as written, so they must still match the payload's author
// (for a 0.2.0 payload, the same account id and username) or the projection
// check refuses the journal.
func normalizeJournalAnnotations(commit *store.PullCommit) error {
	for i := range commit.Annotations {
		row := &commit.Annotations[i]
		annotation, err := village.DecodePullAnnotation([]byte(row.Payload))
		if err != nil {
			return fmt.Errorf("read journaled annotation %s: %w", row.ContentHash, err)
		}
		payload, err := json.Marshal(annotation)
		if err != nil {
			return fmt.Errorf("re-encode journaled annotation %s: %w", row.ContentHash, err)
		}
		row.Payload = string(payload)
	}
	return nil
}
