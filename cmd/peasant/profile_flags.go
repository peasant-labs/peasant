package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/perf"
)

// This file holds the profile flag and output helpers shared by
// `village push` and `village pull`: the --profile-output/--profile-trace
// validation and trace sidecar plumbing, and the shared JSON v1 profile
// writer plus its human stderr summary. It is a pure move out of cmd_push.go;
// the behavior is unchanged.

// profileCommandNoun is the short surface noun ("push" / "pull") the shared
// validation copy uses in its example paths and prose, derived from the
// caller's full command name so push's and pull's refusals stay parallel.
func profileCommandNoun(command string) string {
	return strings.TrimPrefix(command, "village ")
}

// validateProfilePaths checks the --profile-output / --profile-trace flag pair
// before any village-contacting work starts (shared by push and pull). An unwritable profile path must refuse the run
// rather than publish and then report the evidence is missing, so every failure
// here precedes session reads and transfers. Temporary writability probes are
// removed before returning.
//
// impact is the refusal's "Impact:" sentence, passed PRE-CAPITALIZED by the
// caller: capitalizing prose by first byte would mangle non-ASCII runes, and
// only the caller knows the surface-appropriate sentence.
func validateProfilePaths(command, when, nothingDone, impact string, profileOutput, profileTrace string, outputChanged, traceChanged bool) error {
	where := command + " flag validation"
	noun := profileCommandNoun(command)

	// A trace sidecar is referenced from the JSON profile document, so it is
	// only meaningful alongside --profile-output.
	if strings.TrimSpace(profileTrace) != "" && strings.TrimSpace(profileOutput) == "" {
		return fmt.Errorf(
			"%s: --profile-trace %q was given without --profile-output\n"+
				"What went wrong: the JSONL trace is a sidecar referenced from the JSON v1 profile, so a trace file alone is not a complete profile.\n"+
				"Why: --profile-trace only names the optional trace file; the profile document it belongs to is named by --profile-output.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: add --profile-output <file> alongside --profile-trace, or drop --profile-trace to write only the JSON profile",
			command, profileTrace, where, when, impact)
	}
	if outputChanged && strings.TrimSpace(profileOutput) == "" {
		return fmt.Errorf(
			command+": --profile-output was given an empty value\n"+
				"What went wrong: an empty value names no file, so the profile would have nowhere to go.\n"+
				"Why: the flag was passed explicitly with nothing after it (for example --profile-output \"\").\n"+
				"Where: "+where+".\n"+
				"When: "+when+".\n"+
				"Impact: "+impact+"\n"+
				"Fix: pass a writable file path such as --profile-output /tmp/opencode/%s-profile.json, or drop the flag to run without profiling", noun)
	}
	if traceChanged && strings.TrimSpace(profileTrace) == "" {
		return fmt.Errorf(
			command+": --profile-trace was given an empty value\n"+
				"What went wrong: an empty value names no file, so the trace would have nowhere to go.\n"+
				"Why: the flag was passed explicitly with nothing after it (for example --profile-trace \"\").\n"+
				"Where: "+where+".\n"+
				"When: "+when+".\n"+
				"Impact: "+impact+"\n"+
				"Fix: pass a writable file path such as --profile-trace /tmp/opencode/%s-profile.jsonl, or drop the flag to write only the JSON profile", noun)
	}
	if strings.TrimSpace(profileOutput) == "" {
		return nil
	}
	if err := checkProfilePathWritable(command, nothingDone, "--profile-output", profileOutput, where, when, impact); err != nil {
		return err
	}
	if strings.TrimSpace(profileTrace) == "" {
		return nil
	}
	if err := checkProfilePathWritable(command, nothingDone, "--profile-trace", profileTrace, where, when, impact); err != nil {
		return err
	}
	outputCanonical, err := canonicalProfilePath(command, nothingDone, profileOutput)
	if err != nil {
		return err
	}
	traceCanonical, err := canonicalProfilePath(command, nothingDone, profileTrace)
	if err != nil {
		return err
	}
	outputInfo, _ := os.Stat(profileOutput)
	traceInfo, _ := os.Stat(profileTrace)
	if outputCanonical == traceCanonical || (outputInfo != nil && traceInfo != nil && os.SameFile(outputInfo, traceInfo)) {
		return fmt.Errorf(
			"%s: --profile-output and --profile-trace name the same file %q\n"+
				"What went wrong: the JSON profile and the JSONL trace are different documents and cannot share one file.\n"+
				"Why: both flags were given the same path, so writing the second document would destroy the first.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: give the two documents different paths, for example --profile-output /tmp/opencode/%s-profile.json --profile-trace /tmp/opencode/%s-profile.jsonl",
			command, profileOutput, where, when, impact, noun, noun)
	}
	return nil
}

// Resolve directory aliases as well as relative spellings without creating the
// destination. The parent was checked for existence by checkProfilePathWritable.
func canonicalProfilePath(command, nothingDone, path string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err == nil {
		parent, err = filepath.Abs(parent)
	}
	if err != nil {
		return "", fmt.Errorf("%s: profile destination could not be resolved during startup path validation: %w; "+nothingDone+"; Fix: check the parent directory and retry", command, err)
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

// checkProfilePathWritable proves a profile path can receive a file before the
// run starts: the path must not be an existing directory, its parent directory
// must exist, and a temporary file must be creatable there (then removed).
func checkProfilePathWritable(command, nothingDone, flag, path, where, when, impact string) error {
	noun := profileCommandNoun(command)
	fix := fmt.Sprintf("pass a writable file path for %s (its parent directory must already exist), or drop the flag to run without profiling", flag)
	if info, statErr := os.Lstat(path); statErr == nil {
		if info.IsDir() {
			return fmt.Errorf(
				"%s: %s names %q, which is a directory\n"+
					"What went wrong: the profile is one file, and a directory cannot be overwritten with it.\n"+
					"Why: %s already exists as a directory.\n"+
					"Where: %s.\n"+
					"When: %s.\n"+
					"Impact: %s\n"+
					"Fix: %s",
				command, flag, path, path, where, when, impact, fix)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: %s destination %q is not a regular file (symbolic links and special files are refused); Where: %s; When: %s; Impact: %s Fix: %s", command, flag, path, where, when, impact, fix)
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf(
			"%s: %s path %q could not be checked: %v\n"+
				"What went wrong: the profile destination could not even be inspected, so the run cannot promise to write it.\n"+
				"Why: checking the path failed before any "+noun+" work started.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: %s",
			command, flag, path, statErr, where, when, impact, fix)
	}
	parent := filepath.Dir(path)
	if info, statErr := os.Stat(parent); statErr != nil || !info.IsDir() {
		return fmt.Errorf(
			"%s: %s names %q, whose parent directory %q does not exist\n"+
				"What went wrong: the profile file cannot be created because the directory it would live in is missing.\n"+
				"Why: the run never creates parent directories for profile output, so a path under a missing directory can never be written.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: create the directory first (for example mkdir -p %s), or %s",
			command, flag, path, parent, where, when, impact, parent, fix)
	}
	probe, probeErr := os.CreateTemp(parent, ".profile-writable-*.tmp")
	if probeErr != nil {
		return fmt.Errorf(
			"%s: %s names %q, which is not writable: %v\n"+
				"What went wrong: a probe file could not be created in the destination directory, so the profile could not be written there.\n"+
				"Why: the destination directory refused the write (permissions or disk state).\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: %s",
			command, flag, path, probeErr, where, when, impact, fix)
	}
	probeName := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(probeName)
	if err := errors.Join(closeErr, removeErr); err != nil {
		return fmt.Errorf("%s: %s destination probe failed during startup path validation: %w; "+nothingDone+"; Fix: check directory permissions and disk state, then retry", command, flag, err)
	}
	return nil
}

// profileTraceFile retains write errors because the shared collector deliberately
// does not propagate sink failures into push operations. It is written by the
// sink under its mutex and finalized only after both push stages have joined.
type profileTraceFile struct {
	*os.File
	command  string
	noun     string
	writeErr error
}

var _ io.Writer = (*profileTraceFile)(nil)

func (f *profileTraceFile) Write(p []byte) (int, error) {
	n, err := f.File.Write(p)
	if err != nil && f.writeErr == nil {
		f.writeErr = err
	}
	return n, err
}

func (f *profileTraceFile) discard() {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

func (f *profileTraceFile) finish(path string) error {
	err := errors.Join(f.writeErr, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("%s: profile trace could not be committed after the "+f.noun+" stages: %w; trace evidence is unavailable, but the "+f.noun+" result is unchanged; check --profile-trace directory permissions and disk space before the next run", f.command, err)
	}
	return nil
}

// A private temporary file prevents streaming through symlinks, truncating
// existing content, or inheriting broad permissions from a previous trace.
func openProfileTraceFile(command, nothingDone, path string) (*profileTraceFile, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".profile-trace-*.tmp")
	if err != nil {
		return nil, fmt.Errorf(
			"%s: the profile trace file %q could not be opened: %v; "+
				nothingDone+"; pass a writable --profile-trace path, or drop the flag to write only the JSON profile",
			command, path, err)
	}
	return &profileTraceFile{File: f, command: command, noun: profileCommandNoun(command)}, nil
}

// writePushProfile builds the JSON v1 profile document from the run collector
// and writes it to outputPath (mode 0600), then prints the human summary. A
// profile that cannot be built or written is a warning, never a push failure:
// the upload already happened, and profiling must not mark a failed push as
// successful nor a successful push as failed. The summary goes to w (stderr),
// so --json and --quiet stdout stay exactly what they are without profiling.
func writePushProfile(w io.Writer, collector *perf.Collector, outputPath, tracePath string, run perf.ProfileRun, showSummary bool) {
	writeCommandProfile(w, collector, outputPath, tracePath, run, showSummary, "village push", "push", "")
}

// writePullProfile is the pull twin of writePushProfile: same document, same
// file convention, pull's own producer command and subject. Its summary carries
// the INSTALL-inclusiveness note (the pull INSTALL span wraps RECOVER and
// DB-TX), which push's summary must not.
func writePullProfile(w io.Writer, collector *perf.Collector, outputPath, tracePath string, run perf.ProfileRun, showSummary bool) {
	writeCommandProfile(w, collector, outputPath, tracePath, run, showSummary, "village pull", "pull",
		"note: INSTALL is inclusive of its nested RECOVER and DB-TX stages; do not add their shares")
}

// isProfileRunStage reports whether a profile bottleneck stage is a
// whole-command run wrapper (push or pull). It is not an actionable child
// stage, so the human summary keeps the reducer's child ranking.
func isProfileRunStage(stage perf.StageID) bool {
	return stage == perf.StagePushRun || stage == perf.StagePullRun
}

// writeCommandProfile is the shared body of writePushProfile/writePullProfile;
// subject is the short noun ("push" / "pull") used in the warnings, and
// summaryNote (empty for push) is printed after the summary when showSummary.
func writeCommandProfile(w io.Writer, collector *perf.Collector, outputPath, tracePath string, run perf.ProfileRun, showSummary bool, command, subject, summaryNote string) {
	traceRef := ""
	if strings.TrimSpace(tracePath) != "" {
		// Even a basename can contain private project history. Keep an opaque
		// logical reference; only human stderr names the user-selected file.
		traceRef = "profile-trace"
	}
	doc, err := perf.BuildProfileDocument(collector,
		perf.ProfileProducer{App: "peasant", Command: command, Version: defaults.Version.String()},
		run, traceRef)
	if err != nil {
		fmt.Fprintf(w, "warning: build %s profile: %v\n", subject, err)
		return
	}
	if err := perf.WriteProfileJSONFile(outputPath, doc); err != nil {
		fmt.Fprintf(w, "warning: write %s profile: %v\n", subject, err)
		return
	}
	if showSummary {
		printProfileSummary(w, outputPath, doc)
		if summaryNote != "" {
			fmt.Fprintln(w, summaryNote)
		}
		if traceRef != "" {
			fmt.Fprintf(w, "profile trace written to %s\n", tracePath)
		}
	}
}

// printProfileSummary prints the short human summary for a written profile: the
// file path plus the top bottleneck hints from the stage summaries. Only closed
// stage identifiers, totals, and shares are named in the hints — never
// transcript content or project history. The destination path is human-only.
func printProfileSummary(w io.Writer, profilePath string, doc perf.ProfileDocument) {
	fmt.Fprintf(w, "profile written to %s\n", profilePath)
	printed := false
	for _, bottleneck := range doc.Summaries.TopBottlenecks {
		// The whole-run wrapper is not an actionable stage, even if a
		// supplied summary includes it. Keep the reducer's child ranking.
		if isProfileRunStage(bottleneck.Stage) {
			continue
		}
		if !printed {
			fmt.Fprintln(w, "profile bottlenecks:")
			printed = true
		}
		fmt.Fprintf(w, "  %-28s total=%-9s %5.1f%% of run time\n",
			bottleneck.Stage.String(), formatProfileDurationMs(bottleneck.TotalMs), bottleneck.ShareOfRun*100)
	}
	if !printed {
		fmt.Fprintln(w, "profile bottlenecks: no child stage timings recorded")
	}
}

// formatProfileDurationMs renders whole milliseconds compactly for the human
// summary (for example "12.0ms").
func formatProfileDurationMs(ms int64) string {
	return fmt.Sprintf("%.1fms", float64(ms))
}
