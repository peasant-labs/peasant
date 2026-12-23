package main

import (
	"errors"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
)

// TestKickstartIngestResultCarriesExcluded: the wizard's result keeps the
// sessions a selection excluded, so new + updated + unchanged + excluded +
// errors still equals the sessions the run saw.
func TestKickstartIngestResultCarriesExcluded(t *testing.T) {
	t.Parallel()
	got := kickstartIngestResult(&ingest.PipelineResult{Summary: ingest.PipelineSummary{New: 1, Unchanged: 2, ExcludedBySelection: 3, Errors: 1}}, func(ingest.SessionID) bool { return false })
	if got.ExcludedBySelection != 3 || got.New+got.Updated+got.Unchanged+got.ExcludedBySelection+got.Errors != 7 {
		t.Errorf("kickstart result = %+v, want 3 excluded and a total of 7", got)
	}
}

// TestKickstartIngestResultCountsSessionsStillInUse: a session whose file was
// still being written is imported like the others, so the total and the count
// per harness both include it, as new or updated by what the store held before.
func TestKickstartIngestResultCountsSessionsStillInUse(t *testing.T) {
	t.Parallel()
	const stored, failed = ingest.SessionID("stored-before"), ingest.SessionID("failed")
	result := &ingest.PipelineResult{
		Summary: ingest.PipelineSummary{New: 1, Active: 3},
		Sessions: []ingest.SessionResult{
			{SessionID: "settled", Harness: defaults.HarnessClaudeCode, Status: ingest.DiffNew},
			{SessionID: "in-use", Harness: defaults.HarnessClaudeCode, Status: ingest.DiffActive},
			{SessionID: stored, Harness: defaults.HarnessClaudeCode, Status: ingest.DiffActive},
			{SessionID: "left-out", Harness: defaults.HarnessClaudeCode, Status: ingest.DiffActive, ExcludedBySelection: true},
			{SessionID: failed, Harness: defaults.HarnessClaudeCode, Status: ingest.DiffActive, Error: errors.New("unreadable")},
		},
	}
	got := kickstartIngestResult(result, func(id ingest.SessionID) bool { return id == stored })
	if got.New != 2 || got.Updated != 1 {
		t.Errorf("kickstart result = %d new, %d updated; want 2 new, 1 updated", got.New, got.Updated)
	}
	if len(got.ProviderCounts) != 1 || got.ProviderCounts[0].New != got.New || got.ProviderCounts[0].Updated != got.Updated {
		t.Errorf("counts per harness = %+v, want the same 2 new and 1 updated", got.ProviderCounts)
	}
}
