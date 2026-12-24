package ingest

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
)

// DiskFullReason says why an import could not finish, to the person who ran it.
const DiskFullReason = "the disk is full."

// DiskFull reports whether err says that nothing more can be written: the disk
// is full, or this user's share of it is. A file write and a database write
// report it in different ways.
func DiskFull(err error) bool {
	if err == nil {
		return false
	}
	return sqlite.ErrCode(err).ToPrimary() == sqlite.ResultFull ||
		slices.ContainsFunc(diskFullErrnos, func(full error) bool { return errors.Is(err, full) })
}

// diskProbe is the file ExplainDiskFull writes, and diskProbeBytes its size.
// SQLite can't open a database with less room than this.
const (
	diskProbe      = ".disk-probe"
	diskProbeBytes = 1 << 20
)

// ExplainDiskFull returns err, naming the full disk where that is the cause.
// SQLite calls a disk with no room for its helper files a database it can't open
// or can't read, and those codes have other causes too. On them the disk itself
// is asked, with one small write in dir that is removed again.
func ExplainDiskFull(files FileSystem, dir string, err error) error {
	if !diskMayBeFull(err) {
		return err
	}
	probe := filepath.Join(dir, diskProbe)
	full := files.WriteFile(probe, make([]byte, diskProbeBytes), defaults.PrivateFilePerm)
	_ = files.Remove(probe)
	if !DiskFull(full) {
		return err
	}
	return fmt.Errorf("%w: %w", err, full)
}

func diskMayBeFull(err error) bool {
	code := sqlite.ErrCode(err).ToPrimary()
	return !DiskFull(err) && (code == sqlite.ResultIOErr || code == sqlite.ResultCantOpen)
}

// DiskFull reports whether the run left a session behind because nothing more
// could be written.
func (r *PipelineResult) DiskFull() bool {
	if r == nil {
		return false
	}
	return slices.ContainsFunc(r.Sessions, func(session SessionResult) bool { return DiskFull(session.Failure()) }) ||
		slices.ContainsFunc(r.IndexLog, func(entry IndexLogEntry) bool { return DiskFull(entry.StoreErr) })
}

// markStored records, on each session, whether the store took what the run read
// from it. A session that another attempt of the same run stored, or that
// another command stored in the meantime, did not fail.
func (p *Pipeline) markStored(results []SessionResult, log []IndexLogEntry) {
	failed := make(map[SessionID]error)
	for _, entry := range log {
		var stale *StaleIndexWorkError
		if entry.StoreErr != nil && !errors.As(entry.StoreErr, &stale) {
			failed[entry.SessionID] = entry.StoreErr
		}
	}
	indexed := make(map[SessionID]bool)
	for _, entry := range log {
		if IndexOutcomeCompleted(entry.Outcome) {
			indexed[entry.SessionID] = true
			delete(failed, entry.SessionID)
		}
	}
	unexplained := -1
	for i := range results {
		result := &results[i]
		result.Indexed = indexed[result.SessionID]
		if err := failed[result.SessionID]; err != nil && result.NotStored == nil {
			result.NotStored = err
		}
		if unexplained < 0 && diskMayBeFull(result.NotStored) {
			unexplained = i
		}
	}
	// One session that names the full disk is enough, so the disk is asked once.
	if unexplained >= 0 {
		results[unexplained].NotStored = ExplainDiskFull(p.fs, string(p.config.OutputDir), results[unexplained].NotStored)
	}
}
