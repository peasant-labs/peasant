package main

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/harvest_report.yaml
var harvestReportYAML []byte

func TestHarvestReport(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name          string   `yaml:"name"`
			IndexOnly     bool     `yaml:"indexOnly"`
			LogsOnly      bool     `yaml:"logsOnly"`
			DryRun        bool     `yaml:"dryRun"`
			IncludeActive bool     `yaml:"includeActive"`
			Took          string   `yaml:"took"`
			New           int      `yaml:"new"`
			Updated       int      `yaml:"updated"`
			Unchanged     int      `yaml:"unchanged"`
			Active        int      `yaml:"active"`
			Excluded      int      `yaml:"excluded"`
			Indexed       int      `yaml:"indexed"`
			Remaining     int      `yaml:"remaining"`
			Empty         int      `yaml:"empty"`
			Retained      int      `yaml:"retained"`
			RefusedKinds  int      `yaml:"refusedKinds"`
			Failures      []string `yaml:"failures"`
			Diagnostics   int      `yaml:"diagnostics"`
			NeedNewer     int      `yaml:"needNewer"`
			Unindexed     int      `yaml:"unindexed"`
			HalfDone      int      `yaml:"halfDone"`
			Unreadable    []string `yaml:"unreadable"`
			Kept          int      `yaml:"kept"`
			Want          string   `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(harvestReportYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			took, err := time.ParseDuration(c.Took)
			if err != nil {
				t.Fatal(err)
			}
			result := &ingest.PipelineResult{Duration: took, Summary: ingest.PipelineSummary{
				New: c.New, Updated: c.Updated, Unchanged: c.Unchanged, Active: c.Active, ExcludedBySelection: c.Excluded,
				Indexed: c.Indexed, ContentCaptureRemaining: c.Remaining, Errors: len(c.Failures),
				RefusedRecordKinds: make([]ingest.RecordKindRefusalCount, c.RefusedKinds),
				// Never in the short report.
				MetadataVersion: 12, HarvesterVersions: ingest.HarvesterVersionRegistry,
			}, Diagnostics: make([]ingest.DiagnosticEntry, c.Diagnostics)}
			if c.Empty+c.Retained > 0 {
				result.IndexCoverage = &ingest.IndexCoverage{Empty: c.Empty, FailedRetained: c.Retained}
			}
			if c.Kept > 0 {
				kept := ingest.LocatedMember{Role: ingest.CohortSelected, Outcome: ingest.LocateStoredUnreadable}
				result.ScopeReport = &ingest.ScopeReport{Members: slices.Repeat([]ingest.LocatedMember{kept}, c.Kept)}
			}
			for i, reason := range c.Failures {
				result.Sessions = append(result.Sessions, ingest.SessionResult{SessionID: ingest.SessionID(fmt.Sprintf("session-%d", i+1)), Harness: ingest.HarnessCodex, Error: errors.New(reason)})
			}
			for _, place := range c.Unreadable {
				result.DiscoveryDiagnostics = append(result.DiscoveryDiagnostics, ingest.DiscoveryDiagnostic{Provider: ingest.HarnessCodex, Location: place, Summary: "permission denied", Detail: "a long story"})
			}
			for i := range c.NeedNewer {
				id := ingest.SessionID(fmt.Sprintf("11111111-1111-1111-1111-11111111111%d", i+1))
				result.Sessions = append(result.Sessions, ingest.SessionResult{SessionID: id, Harness: ingest.HarnessCodex, Status: ingest.DiffUnchanged})
				result.Diagnostics = append(result.Diagnostics, ingest.MetadataRefusal(string(id), &ingest.UnsupportedMetadataVersionError{Path: string(id), Version: 999}))
			}
			for i := range c.Unindexed {
				id := ingest.SessionID(fmt.Sprintf("22222222-2222-2222-2222-22222222222%d", i+1))
				reason := ingest.DiagnosticEntry{ErrorType: "metrics_incomplete", Location: string(id)}
				result.Sessions = append(result.Sessions, ingest.SessionResult{SessionID: id, Harness: ingest.HarnessCodex, Status: ingest.DiffUnchanged})
				result.Diagnostics = append(result.Diagnostics, reason)
				result.Unindexed.Sessions = append(result.Unindexed.Sessions, id)
				result.Unindexed.Diagnostics = append(result.Unindexed.Diagnostics, reason)
			}
			for i := range c.HalfDone {
				result.Sessions = append(result.Sessions, ingest.SessionResult{SessionID: ingest.SessionID(fmt.Sprintf("half-done-%d", i)), Harness: ingest.HarnessCodex, Status: ingest.DiffUnchanged, Indexed: true})
			}
			for i := range c.Active {
				result.Sessions = append(result.Sessions, ingest.SessionResult{SessionID: ingest.SessionID(fmt.Sprintf("active-%d", i)), Harness: ingest.HarnessCodex, Status: ingest.DiffActive, Indexed: true})
			}
			result = countedByStore(result, map[string]bool{})
			mode := harvestAll
			switch {
			case c.IndexOnly:
				mode = harvestIndexOnly
			case c.LogsOnly:
				mode = harvestLogsOnly
			}
			var out bytes.Buffer
			facts := harvestReportFacts{mode: mode, dryRun: c.DryRun, includeActive: c.IncludeActive}
			printShortWarnings(&out, result, facts)
			printHarvestReport(&out, result, facts)
			if got := out.String(); got != c.Want {
				t.Errorf("got\n%s\nwant\n%s", got, c.Want)
			}
			for _, line := range strings.Split(out.String(), "\n") {
				if len(line) > 110 {
					t.Errorf("a line is %d cells: %q", len(line), line)
				}
			}
		})
	}
}
