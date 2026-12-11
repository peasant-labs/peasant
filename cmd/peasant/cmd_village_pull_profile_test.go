package main

import (
	"encoding/json"
	"errors"
	regexp "github.com/wasilibs/go-re2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

// This file mirrors cmd_push_profile_test.go for the village pull flag
// surface. Push's profile flag tests are fixture-driven; pull's coverage was
// transitive or Linux-only, so the refusal paths and one full-document run are
// asserted directly here, against the production command. Refusals must fire
// BEFORE credentials are loaded and before any pull work starts (see
// validateProfilePaths in profile_flags.go), so no village double is needed for
// them; the valid-path case uses the collective village double's pull surface.

// pullProfileRefusal is one --profile-output/--profile-trace misuse the pull
// command must refuse before any pull work starts.
type pullProfileRefusal struct {
	name         string
	args         func(dir, outputPath, tracePath string) []string
	expectSubstr []string
}

func TestVillagePullCmd_ProfileRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []pullProfileRefusal{
		{
			name: "trace without output",
			args: func(dir, outputPath, tracePath string) []string {
				return []string{"--profile-trace", tracePath}
			},
			expectSubstr: []string{"--profile-trace", "--profile-output", "Fix:"},
		},
		{
			name: "empty output value",
			args: func(dir, outputPath, tracePath string) []string {
				return []string{"--profile-output", ""}
			},
			expectSubstr: []string{"--profile-output", "empty", "Fix:", "pull-profile.json"},
		},
		{
			name: "missing parent directory",
			args: func(dir, outputPath, tracePath string) []string {
				return []string{"--profile-output", filepath.Join(dir, "missing", "profile.json")}
			},
			expectSubstr: []string{"--profile-output", "parent directory", "Fix:"},
		},
		{
			name: "destination is a directory",
			args: func(dir, outputPath, tracePath string) []string {
				return []string{"--profile-output", dir}
			},
			expectSubstr: []string{"--profile-output", "directory", "Fix:"},
		},
		{
			name: "same file for profile and trace",
			args: func(dir, outputPath, tracePath string) []string {
				return []string{"--profile-output", outputPath, "--profile-trace", outputPath}
			},
			expectSubstr: []string{"--profile-output", "--profile-trace", "same file", "Fix:", "pull-profile.json"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			outputPath := filepath.Join(dir, "profile.json")
			tracePath := filepath.Join(dir, "trace.jsonl")
			args := append([]string{"transcripts", "pull", testutil.TestSessionUUID}, c.args(dir, outputPath, tracePath)...)
			_, stderr, err := runVillageSeparated(t, dir, args...)
			assertNoProfileTemps(t, dir)
			if err == nil {
				t.Fatalf("invalid profile path accepted: stderr=%s", stderr)
			}
			for _, want := range c.expectSubstr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal error missing %q: %v", want, err)
				}
			}
			// The refusal copy is the shared validator parameterized by the
			// command noun: a pull refusal must name pull's own example paths
			// and prose, and must never leak push's (M1 regression guard).
			if strings.Contains(err.Error(), "push") {
				t.Errorf("pull refusal mentions push: %v", err)
			}
			if !strings.Contains(err.Error(), "pull") {
				t.Errorf("pull refusal does not name pull: %v", err)
			}
			// Validation precedes the store open, the credential load, and any
			// village contact: nothing may have been pulled or opened.
			if _, statErr := os.Stat(string(defaults.ResolveDBFilePathWith(dir))); !os.IsNotExist(statErr) {
				t.Errorf("store opened before validation: %v", statErr)
			}
			if _, statErr := os.Stat(outputPath); !os.IsNotExist(statErr) {
				t.Errorf("profile file created before preflight completed: %v", statErr)
			}
			if strings.Contains(stderr, "profile written") {
				t.Error("claimed a profile that was never validated")
			}
		})
	}
}

// subjectTokenRE is the hashed safe-subject shape both surfaces emit. The raw
// transcript UUID must never appear (finding: raw ids leak which transcripts a
// shared profile pulled).
var subjectTokenRE = regexp.MustCompile(`^transcript:[0-9a-f]{64}$`)

// TestVillagePullCmd_ProfileDocument runs one real single-transcript pull
// through the production command with profiling on and asserts the emitted
// document: identity, the hashed subject policy, and that pull's headline
// counters actually fired (an all-zero profile must fail this test, not pass
// CI silently).
func TestVillagePullCmd_ProfileDocument(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	id := pullCollectiveTestIDs(1)[0]
	server.SetPullTranscript(id, pullCollectiveTestBlob(t, id), nil)
	server.Share(id, pullCollectiveAID, schema.VillageShareStatusApproved)
	writeCredsAt(t, dir, server.URL())

	outputPath := filepath.Join(dir, "profile.json")
	tracePath := filepath.Join(dir, "trace.jsonl")

	_, stderr, err := runVillageSeparated(t, dir, "transcripts", "pull", id.String(),
		"--profile-output", outputPath, "--profile-trace", tracePath)
	assertNoProfileTemps(t, dir)
	if err != nil {
		t.Fatalf("profiled pull must exit 0: %v\nstderr: %s", err, stderr)
	}

	data := readPrivateProfileFile(t, outputPath)
	// The document is shared evidence: no raw transcript id, no local paths.
	assertProfileText(t, string(data), nil, []string{id.String(), dir})
	var doc perf.ProfileDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.FormatVersion != perf.JSONFormatVersion {
		t.Errorf("formatVersion = %d, want %d", doc.FormatVersion, perf.JSONFormatVersion)
	}
	if doc.Producer.Command != "village pull" {
		t.Errorf("wrong producer identity: %+v", doc.Producer)
	}

	// Exactly one CLI-owned pull.run root span brackets the measured stages.
	runCount := 0
	runSpanID := ""
	for _, span := range doc.Spans {
		if span.Stage != perf.StagePullRun {
			continue
		}
		runCount++
		runSpanID = span.SpanID
		if span.ParentSpanID != "" {
			t.Errorf("pull.run span has a parent %q", span.ParentSpanID)
		}
	}
	if runCount != 1 {
		t.Fatalf("expected exactly one pull.run span, got %d", runCount)
	}

	// The subject policy is the hashed token, never the raw UUID.
	foundSubject := false
	for _, span := range doc.Spans {
		if span.Stage != perf.StagePullTranscript {
			continue
		}
		foundSubject = true
		if !subjectTokenRE.MatchString(span.SafeSubjectID) {
			t.Errorf("transcript subject %q is not a hashed token", span.SafeSubjectID)
		}
		// The transcript container hangs under the run span, as the profile
		// contract's pull measurement boundaries state.
		if span.ParentSpanID != runSpanID {
			t.Errorf("pull.transcript parent = %q, want the pull.run span %q", span.ParentSpanID, runSpanID)
		}
	}
	if !foundSubject {
		t.Error("no pull.transcript container span with a subject")
	}

	// The headline counters must actually fire; an all-zero profile is the
	// regression this test exists to catch.
	counters := map[perf.CounterName]int64{}
	for _, event := range docEvents(t, tracePath) {
		if event.Kind == perf.EventKindCounter {
			counters[event.CounterName] += event.CounterValue
		}
	}
	// Must-fire counters only need a floor: the install may legitimately take
	// more than one barrier or request on some hosts.
	for name, want := range map[perf.CounterName]int64{
		perf.CounterPullHTTPRequests:      1,
		perf.CounterPullFsyncs:            1,
		perf.CounterPullTranscriptsPulled: 1,
	} {
		if got := counters[name]; got < want {
			t.Errorf("counter %s = %d, want >= %d (must fire on a real pull)", name, got, want)
		}
	}
	// Zero-expected counters need EXACT equality: with a `got < want` check a
	// want of 0 can never fail, so a bug that classified the fresh single pull
	// as up-to-date or failed would pass CI silently.
	for name, want := range map[perf.CounterName]int64{
		perf.CounterPullTranscriptsUpToDate: 0,
		perf.CounterPullTranscriptsFailed:   0,
	} {
		if got := counters[name]; got != want {
			t.Errorf("counter %s = %d, want exactly %d (one fresh pull: nothing was already current and nothing failed)", name, got, want)
		}
	}
	// The profile document and the trace sidecar are two reductions of one
	// event stream: their counter totals must agree name for name, so neither
	// view can silently diverge from the other.
	docCounters := map[perf.CounterName]int64{}
	for _, counter := range doc.Counters {
		docCounters[counter.Name] += counter.Value
	}
	for name, total := range docCounters {
		if counters[name] != total {
			t.Errorf("counter %s totals %d in doc.Counters but %d in the trace events", name, total, counters[name])
		}
	}
	for name, total := range counters {
		if _, present := docCounters[name]; !present {
			t.Errorf("counter %s totals %d in the trace events but is missing from doc.Counters", name, total)
		}
	}

	// The trace sidecar is referenced opaquely and actually written.
	if doc.TraceFile != "profile-trace" {
		t.Errorf("traceFile = %q, want the opaque profile-trace reference", doc.TraceFile)
	}
	traceData, err := os.ReadFile(tracePath)
	if err != nil || len(traceData) == 0 {
		t.Fatalf("trace not written: %v", err)
	}
	assertProfileText(t, string(traceData), nil, []string{id.String(), dir})

	// The human summary names the file and states the INSTALL inclusiveness
	// caveat (INSTALL wraps RECOVER and DB-TX).
	assertProfileText(t, stderr, []string{"profile written to", "INSTALL is inclusive"}, nil)
}

// docEvents decodes the JSONL trace into events, so counter assertions read the
// same stream the profile document was reduced from.
func docEvents(t *testing.T, tracePath string) []perf.Event {
	t.Helper()
	data, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	var events []perf.Event
	for {
		var event perf.Event
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode trace: %v", err)
		}
		events = append(events, event)
	}
	if len(events) == 0 {
		t.Fatal("empty trace")
	}
	return events
}

// TestVillagePullCmd_ProfileDocumentUnderConcurrency runs a profiled bulk pull
// through the production command with four workers and asserts the shared
// collector stays coherent under parallel recording (run under -race in CI):
// the run records its concurrency limit, every transcript container hangs
// under the run span, and the outcome counter matches the listed corpus.
func TestVillagePullCmd_ProfileDocumentUnderConcurrency(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	server := newPullCollectiveDouble(t)
	ids := pullCollectiveTestIDs(6)
	for _, id := range ids {
		server.SetPullTranscript(id, pullCollectiveTestBlob(t, id), nil)
		server.Share(id, pullCollectiveAID, schema.VillageShareStatusApproved)
	}
	server.SetPullContentLatency(5 * time.Millisecond)
	writeCredsAt(t, dir, server.URL())

	outputPath := filepath.Join(dir, "profile.json")
	_, stderr, err := runVillageSeparated(t, dir, "transcripts", "pull",
		"--collective", pullCollectiveAName, "--concurrency", "4", "--profile-output", outputPath)
	assertNoProfileTemps(t, dir)
	if err != nil {
		t.Fatalf("profiled parallel pull must exit 0: %v\nstderr: %s", err, stderr)
	}

	var doc perf.ProfileDocument
	if err := json.Unmarshal(readPrivateProfileFile(t, outputPath), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Run.ConcurrencyLimit != 4 {
		t.Errorf("run.concurrencyLimit = %d, want the resolved --concurrency 4", doc.Run.ConcurrencyLimit)
	}
	runSpanID := ""
	for _, span := range doc.Spans {
		if span.Stage == perf.StagePullRun {
			runSpanID = span.SpanID
		}
	}
	if runSpanID == "" {
		t.Fatal("no pull.run span")
	}
	subjects := map[string]bool{}
	for _, span := range doc.Spans {
		if span.Stage != perf.StagePullTranscript {
			continue
		}
		subjects[span.SafeSubjectID] = true
		if span.ParentSpanID != runSpanID {
			t.Errorf("pull.transcript parent = %q, want the pull.run span %q", span.ParentSpanID, runSpanID)
		}
	}
	if len(subjects) != len(ids) {
		t.Errorf("pull.transcript subjects = %d, want one per listed transcript (%d)", len(subjects), len(ids))
	}
	pulled := int64(0)
	for _, counter := range doc.Counters {
		if counter.Name == perf.CounterPullTranscriptsPulled {
			pulled += counter.Value
		}
	}
	if pulled != int64(len(ids)) {
		t.Errorf("counter %s = %d, want %d", perf.CounterPullTranscriptsPulled, pulled, len(ids))
	}
}
