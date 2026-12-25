package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/spf13/cobra"
)

// storeUpgradeLogPrefix starts the name of every store upgrade log. The full
// name is upgrade--<unix-ns>.log, as the harvest run logs beside it are named.
const storeUpgradeLogPrefix = "upgrade--"

// storeUpgradeLog is the lasting record of one store upgrade: the plan, every
// step as it starts and ends, the notices, and how it ended. It is written
// while the upgrade runs, so an upgrade that is killed leaves what it did. The
// nil log writes nothing: an upgrade never depends on its log.
type storeUpgradeLog struct {
	path  string
	file  *os.File
	lines *storeUpgradeLinePrinter
}

// openStoreUpgradeLog creates the log of an upgrade that is about to run. A
// log that can't be created is a warning on warn, and the upgrade goes on.
func openStoreUpgradeLog(cmd *cobra.Command, warn io.Writer, plan store.UpgradePlan, started time.Time) *storeUpgradeLog {
	dir := filepath.Join(defaults.ResolveStateDirPathWith(stateDirOverride(cmd)).String(), "logs")
	path := filepath.Join(dir, fmt.Sprintf("%s%d.log", storeUpgradeLogPrefix, started.UnixNano()))
	err := os.MkdirAll(dir, defaults.PrivateDirPerm)
	var file *os.File
	if err == nil {
		file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, defaults.PrivateFilePerm)
	}
	if err != nil {
		fmt.Fprintf(warn, "warning: could not write the store upgrade log: %v\n", err)
		return nil
	}
	fmt.Fprintf(file, "peasant store upgrade log\nstarted: %s\npeasant: %s\n", started.UTC().Format(time.RFC3339), defaults.Version)
	writeStoreUpgradePlan(file, plan)
	return &storeUpgradeLog{path: path, file: file, lines: newStoreUpgradeLinePrinter(file)}
}

// Path is where the log is, or nothing when there is none.
func (l *storeUpgradeLog) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// event records one step moment.
func (l *storeUpgradeLog) event(event store.UpgradeEvent) {
	if l != nil {
		l.lines.event(event)
	}
}

// Write records a notice. It never fails, so a full disk doesn't keep a notice
// from the terminal.
func (l *storeUpgradeLog) Write(p []byte) (int, error) {
	if l != nil {
		_, _ = l.file.Write(p)
	}
	return len(p), nil
}

// captureRecords sends the process's log records to this log until the returned
// function is called. The progress view owns the terminal meanwhile, and a
// record written there lands in the middle of it.
func (l *storeUpgradeLog) captureRecords() (restore func()) {
	records, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
	return func() {
		slog.SetDefault(records)
		// slog.SetDefault also points the log package at the new handler, and
		// setting the first one back doesn't undo that.
		log.SetOutput(out)
		log.SetFlags(flags)
	}
}

// finish records how the upgrade ended and closes the log.
func (l *storeUpgradeLog) finish(report store.UpgradeReport, took time.Duration, upgradeErr error) {
	if l == nil {
		return
	}
	ended := "finished"
	if upgradeErr != nil {
		ended = "stopped with an error: " + upgradeErr.Error()
	}
	_, err := fmt.Fprintf(l.file, "%s\nsteps done: %d in %s\n", ended, len(report.Steps), took.Round(time.Millisecond))
	_ = errors.Join(err, l.file.Close())
}

var _ io.Writer = (*storeUpgradeLog)(nil)
