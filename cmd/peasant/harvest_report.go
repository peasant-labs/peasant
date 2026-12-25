package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
)

// shownFailures is how many failed sessions the short report names.
const shownFailures = 3

// harvestReportFacts is what the short report needs beside the result.
type harvestReportFacts struct {
	mode          harvestMode
	dryRun        bool
	includeActive bool
}

// printHarvestReport says what a harvest did in a few lines: what was indexed,
// what needs the person, and the next step. A line whose count is zero is left
// out. Versions, sources, ids and paths are in --verbose, in --json and in the
// harvest log.
func printHarvestReport(w io.Writer, result *ingest.PipelineResult, facts harvestReportFacts) {
	s := result.Summary
	fmt.Fprintln(w, harvestHeadline(result, facts))
	if s.Active > 0 {
		switch {
		case !facts.includeActive:
			fmt.Fprintf(w, "%s still being written. a later harvest reads %s.\n", countIs(s.Active), plural(s.Active, "it", "them"))
		case !facts.dryRun:
			fmt.Fprintf(w, "%s still being written, and %s read as far as %s.\n", countIs(s.Active), plural(s.Active, "was", "were"), plural(s.Active, "it goes", "they go"))
		}
	}
	if s.ExcludedBySelection > 0 {
		fmt.Fprintf(w, "%s left out, because you didn't choose %s. `peasant config` changes that.\n", countIs(s.ExcludedBySelection), plural(s.ExcludedBySelection, "it", "them"))
	}
	if s.ContentCaptureRemaining > 0 {
		fmt.Fprintf(w, "%s without %s full text yet. the next harvest continues, or run `peasant harvest index`.\n", countIs(s.ContentCaptureRemaining), plural(s.ContentCaptureRemaining, "its", "their"))
	}
	if len(s.RefusedRecordKinds) > 0 {
		fmt.Fprintln(w, "some sessions have parts peasant can't read yet. `peasant harvest --verbose` names them.")
	}
	printIndexGaps(w, result)
	failures := printFailures(w, result)
	next := ""
	switch {
	case facts.dryRun && s.New+s.Updated > 0:
		next = fmt.Sprintf("nothing was changed. run `peasant %s` to do it.", harvestCommandName(facts.mode))
	case facts.dryRun:
	case facts.mode == harvestLogsOnly && s.New+s.Updated > 0:
		next = "they are not indexed yet. run `peasant harvest index` to do it."
	case facts.mode == harvestLogsOnly:
	case s.New+s.Updated+s.Unchanged+s.Indexed+keptSessions(result) > 0:
		next = "see them with `peasant web start`."
	}
	if next == "" {
		return
	}
	if failures {
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, next)
}

func plural(count int, one, many string) string {
	if count == 1 {
		return one
	}
	return many
}

// printShortWarnings names the places peasant could not read and counts the
// other warnings. The harvest log has every one in full.
func printShortWarnings(w io.Writer, result *ingest.PipelineResult) {
	skipped := result.DiscoveryDiagnostics
	for _, diagnostic := range skipped[:min(len(skipped), shownFailures)] {
		fmt.Fprintf(w, "couldn't read %s in %s: %s\n", diagnostic.Provider, diagnostic.Location, diagnostic.Summary)
	}
	if more := len(skipped) - shownFailures; more > 0 {
		fmt.Fprintf(w, "couldn't read %d more %s.\n", more, plural(more, "place", "places"))
	}
	switch count := len(result.Diagnostics); count {
	case 0:
	case 1:
		fmt.Fprintln(w, "1 warning. `peasant harvest --verbose` shows it.")
	default:
		fmt.Fprintf(w, "%d warnings. `peasant harvest --verbose` shows them.\n", count)
	}
}

func countIs(count int) string {
	if count == 1 {
		return "1 session is"
	}
	return fmt.Sprintf("%d sessions are", count)
}

// harvestHeadline is what the run did, in one line.
func harvestHeadline(result *ingest.PipelineResult, facts harvestReportFacts) string {
	s := result.Summary
	did, updated, took := "indexed", "updated", " in "+shortDuration(result.Duration)
	switch {
	case facts.dryRun && facts.mode == harvestLogsOnly:
		did, updated, took = "a harvest would save", "update", ""
	case facts.dryRun:
		did, updated, took = "a harvest would index", "update", ""
	case facts.mode == harvestLogsOnly:
		did = "saved"
	}
	if facts.mode == harvestIndexOnly && !facts.dryRun {
		if s.Indexed == 0 {
			return "the index is up to date."
		}
		return fmt.Sprintf("indexed %d %s again%s.", s.Indexed, defaults.SessionWord(s.Indexed), took)
	}
	unchanged := ""
	if s.Unchanged > 0 {
		unchanged = fmt.Sprintf(" %d had not changed.", s.Unchanged)
	}
	switch {
	case s.New > 0 && s.Updated > 0:
		return fmt.Sprintf("%s %d new %s and %s %d%s.%s", did, s.New, defaults.SessionWord(s.New), updated, s.Updated, took, unchanged)
	case s.New > 0:
		return fmt.Sprintf("%s %d new %s%s.%s", did, s.New, defaults.SessionWord(s.New), took, unchanged)
	case s.Updated > 0 && facts.dryRun:
		return fmt.Sprintf("a harvest would update %d %s.%s", s.Updated, defaults.SessionWord(s.Updated), unchanged)
	case s.Updated > 0:
		return fmt.Sprintf("updated %d %s%s.%s", s.Updated, defaults.SessionWord(s.Updated), took, unchanged)
	case s.Unchanged > 0:
		return fmt.Sprintf("nothing new. %d %s had not changed.", s.Unchanged, defaults.SessionWord(s.Unchanged))
	case s.Indexed > 0:
		return fmt.Sprintf("indexed %d %s%s.", s.Indexed, defaults.SessionWord(s.Indexed), took)
	case s.Active+s.ExcludedBySelection+s.Errors+keptSessions(result) > 0:
		return "nothing new was indexed."
	}
	return "no sessions found. `peasant config` shows where peasant looks."
}

// keptSessions counts the named sessions whose source could not be read again.
// The run keeps their stored copies and has no result for them.
func keptSessions(result *ingest.PipelineResult) int {
	kept := 0
	if result.ScopeReport == nil {
		return kept
	}
	for _, member := range result.ScopeReport.Members {
		if member.Role == ingest.CohortSelected && member.Outcome == ingest.LocateStoredUnreadable {
			kept++
		}
	}
	return kept
}

func shortDuration(d time.Duration) string {
	if d < 10*time.Second {
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

// printIndexGaps says which stored sessions a reader will find empty or old.
// Without a coverage measurement it claims neither.
func printIndexGaps(w io.Writer, result *ingest.PipelineResult) {
	const why = "`peasant harvest --json` says why."
	if coverage := result.IndexCoverage; coverage != nil {
		if coverage.Empty > 0 {
			fmt.Fprintf(w, "%s empty: no text is stored, here or in what you publish. %s\n", countIs(coverage.Empty), why)
		}
		if coverage.FailedRetained > 0 {
			fmt.Fprintf(w, "%d %s couldn't be indexed again. the earlier copy is kept. %s\n", coverage.FailedRetained, defaults.SessionWord(coverage.FailedRetained), why)
		}
		return
	}
	if failed := countIndexFailures(result.IndexLog); failed > 0 {
		fmt.Fprintf(w, "%d %s couldn't be indexed. %s\n", failed, defaults.SessionWord(failed), why)
	}
}

// printFailures names the first failed sessions and why each one failed. It
// reports whether there were any.
func printFailures(w io.Writer, result *ingest.PipelineResult) bool {
	var failed []ingest.SessionResult
	for _, session := range sessionsInOrder(result.Sessions) {
		if session.Failure() != nil {
			failed = append(failed, session)
		}
	}
	if len(failed) == 0 {
		return false
	}
	fmt.Fprintf(w, "\n%d %s failed:\n", len(failed), defaults.SessionWord(len(failed)))
	for _, session := range failed[:min(len(failed), shownFailures)] {
		reason := strings.ReplaceAll(session.Failure().Error(), "\n", "\n    ")
		fmt.Fprintf(w, "  %s %s\n    %s\n", session.Harness, session.SessionID, reason)
	}
	if more := len(failed) - shownFailures; more > 0 {
		fmt.Fprintf(w, "  and %d more. `peasant harvest --verbose` lists them all.\n", more)
	}
	return true
}
