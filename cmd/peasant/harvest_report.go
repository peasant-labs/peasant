package main

import (
	"fmt"
	"io"
	"slices"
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
	// args are the flags a named harvest command needs to cover the same
	// sessions, with a leading space. Only a --project run has them.
	args string
	// nothingFound replaces the line of a run that found no session.
	nothingFound string
	// leftOut are the lines about sessions that may be the project's.
	leftOut string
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
	if facts.leftOut != "" {
		fmt.Fprintln(w, facts.leftOut)
	}
	if s.ContentCaptureRemaining > 0 {
		fmt.Fprintf(w, "%s without %s full text yet. the next harvest continues, or run `peasant harvest index`.\n", countIs(s.ContentCaptureRemaining), plural(s.ContentCaptureRemaining, "its", "their"))
	}
	if len(s.RefusedRecordKinds) > 0 {
		fmt.Fprintln(w, "some sessions have parts peasant can't read yet. `peasant harvest --verbose` names them.")
	}
	printIndexGaps(w, result)
	failures := printFailures(w, result, facts)
	next := ""
	switch {
	case facts.dryRun && s.New+s.Updated > 0:
		next = fmt.Sprintf("nothing was changed. run `peasant %s%s` to do it.", harvestCommandName(facts.mode), facts.args)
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

// countedByStore is the result as a person reads its counts: a session is new
// when the store did not hold its transcript before the run. The run itself goes
// by the files, which a stopped harvest leaves ahead of the store. A nil held
// keeps the counts, and sessions still being written keep their own line.
func countedByStore(result *ingest.PipelineResult, held map[string]bool) *ingest.PipelineResult {
	if held == nil {
		return result
	}
	finished := ingest.PipelineResult{Summary: result.Summary, Sessions: slices.DeleteFunc(slices.Clone(result.Sessions), func(session ingest.SessionResult) bool {
		return session.Status == ingest.DiffActive
	})}
	counts := finished.Written(func(id ingest.SessionID) bool { return held[id.String()] })
	counted := *result
	counted.Summary.New, counted.Summary.Updated, counted.Summary.Unchanged = counts.New, counts.Updated, counts.Unchanged
	return &counted
}

func plural(count int, one, many string) string {
	if count == 1 {
		return one
	}
	return many
}

// printShortWarnings names the places peasant could not read, the sessions
// only a newer build reads again and the ones without an index, and counts the
// other warnings. The harvest log has every one in full.
func printShortWarnings(w io.Writer, result *ingest.PipelineResult, facts harvestReportFacts) {
	skipped := result.DiscoveryDiagnostics
	for _, diagnostic := range skipped[:min(len(skipped), shownFailures)] {
		fmt.Fprintf(w, "couldn't read %s in %s: %s\n", diagnostic.Provider, diagnostic.Location, diagnostic.Summary)
	}
	if more := len(skipped) - shownFailures; more > 0 {
		fmt.Fprintf(w, "couldn't read %d more %s.\n", more, plural(more, "place", "places"))
	}
	if newer := ingest.NewerPeasantSessions(result.Diagnostics); len(newer) > 0 {
		if len(newer) == 1 {
			fmt.Fprintf(w, "session %s needs a newer peasant to read it again. the saved copy is kept.\n", newer[0])
		} else {
			fmt.Fprintf(w, "%d sessions need a newer peasant to read them again. the saved copies are kept.\n", len(newer))
		}
		fmt.Fprintln(w, "run `peasant upgrade`, then harvest again.")
	}
	if left := result.Unindexed.Sessions; len(left) > 0 {
		if len(left) == 1 {
			fmt.Fprintf(w, "session %s couldn't be indexed, because peasant couldn't read its file.\n", left[0])
			fmt.Fprintf(w, "check that the file is still there, then harvest again. %s says more.\n", fullReport(facts))
		} else {
			fmt.Fprintf(w, "%d sessions couldn't be indexed, because peasant couldn't read their files.\n", len(left))
			fmt.Fprintf(w, "check that the files are still there, then harvest again. %s names them.\n", fullReport(facts))
		}
	}
	if count := len(result.OtherDiagnostics()); count > 0 {
		fmt.Fprintf(w, "%d %s. %s %s.\n", count, plural(count, "warning", "warnings"), fullReport(facts), plural(count, "shows it", "shows them"))
	}
}

// fullReport names what has every line of this run. A run that writes has its
// own log, whose path is the last line of the report. A dry run has none.
func fullReport(facts harvestReportFacts) string {
	if facts.dryRun {
		return fmt.Sprintf("`peasant %s%s --dry-run --verbose`", harvestCommandName(facts.mode), facts.args)
	}
	return "the harvest log"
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
	left := notReadAgain(result)
	s.Unchanged -= left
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
		switch {
		case s.Indexed == 0 && len(result.Diagnostics)+s.Errors+countIndexFailures(result.IndexLog) > 0:
			return "nothing was indexed again."
		case s.Indexed == 0:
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
	case s.Active+s.ExcludedBySelection+s.Errors+keptSessions(result)+left > 0:
		return "nothing new was indexed."
	}
	if facts.nothingFound != "" {
		return facts.nothingFound
	}
	return "no sessions found. `peasant config` shows where peasant looks."
}

// notReadAgain counts the sessions the summary has as unchanged though the run
// could not read them: a newer build saved them, or they have no index. Whether
// their source changed is not known.
func notReadAgain(result *ingest.PipelineResult) int {
	unread := append(ingest.NewerPeasantSessions(result.Diagnostics), result.Unindexed.Sessions...)
	count := 0
	for _, session := range result.Sessions {
		if session.Status == ingest.DiffUnchanged && !session.ExcludedBySelection && session.Failure() == nil && slices.Contains(unread, session.SessionID) {
			count++
		}
	}
	return count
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
func printFailures(w io.Writer, result *ingest.PipelineResult, facts harvestReportFacts) bool {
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
		fmt.Fprintf(w, "  and %d more. %s lists them all.\n", more, fullReport(facts))
	}
	return true
}
