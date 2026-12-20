package harnesscheck

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
)

func compactJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type testClaudeMessage struct {
	Role    string `json:"role"`
	Model   string `json:"model,omitempty"`
	Content any    `json:"content"`
}

type testClaudeBlock struct {
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	Thinking  string `json:"thinking,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Input     any    `json:"input,omitempty"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   any    `json:"content,omitempty"`
}

type testClaudeRecord struct {
	SessionID   string             `json:"sessionId"`
	Version     string             `json:"version"`
	Cwd         string             `json:"cwd"`
	GitBranch   string             `json:"gitBranch"`
	IsSidechain bool               `json:"isSidechain"`
	UserType    string             `json:"userType"`
	Timestamp   string             `json:"timestamp"`
	UUID        string             `json:"uuid"`
	ParentUUID  string             `json:"parentUuid,omitempty"`
	Type        string             `json:"type"`
	Message     *testClaudeMessage `json:"message,omitempty"`
	Subtype     string             `json:"subtype,omitempty"`
	Summary     string             `json:"summary,omitempty"`
	Result      any                `json:"result,omitempty"`
}

func cleanClaudeLines(t *testing.T, sid, version string) []string {
	t.Helper()
	record := func(uuid, parent, typ string, message *testClaudeMessage) string {
		return compactJSON(t, testClaudeRecord{
			SessionID: sid, Version: version, Cwd: "/home/user/projects/case",
			GitBranch: "fixture-main", IsSidechain: false, UserType: "external",
			Timestamp: "2026-01-05T10:00:00.000Z", UUID: uuid, ParentUUID: parent, Type: typ, Message: message,
		})
	}
	return []string{
		record("11111111-0000-4000-8000-000000000001", "", "user", &testClaudeMessage{Role: "user", Content: "run the canary tool"}),
		record("11111111-0000-4000-8000-000000000002", "11111111-0000-4000-8000-000000000001", "assistant", &testClaudeMessage{
			Role: "assistant", Model: "claude-sonnet-4-5", Content: []any{
				testClaudeBlock{Type: "thinking", Thinking: "plan the canary"},
				testClaudeBlock{Type: "text", Text: "running the canary"},
				testClaudeBlock{Type: "tool_use", ID: "toolu_canary", Name: "Read", Input: struct {
					FilePath string `json:"file_path"`
				}{FilePath: "/home/user/projects/case/canary.txt"}},
			},
		}),
		record("11111111-0000-4000-8000-000000000003", "11111111-0000-4000-8000-000000000002", "user", &testClaudeMessage{
			Role: "user", Content: []any{
				testClaudeBlock{Type: "tool_result", ToolUseID: "toolu_canary", Content: "canary output"},
			},
		}),
	}
}

func claudeCorpusFS(t *testing.T, name, captureVersion string, lines []string) fstest.MapFS {
	t.Helper()
	sid := "aaaaaaaa-0000-4000-8000-000000000001"
	index := fmt.Sprintf(`fixtures:
  - id: claude-code/%s
    harness: claude-code
    capture_version: "%s"
    source: history
    privacy_pass:
      reviewed_by: "synthetic-corpus"
      reviewed_at: "2026-12-20"
      substitutions:
        - {category: paths, detail: "synthetic home directory"}
      redaction_version: "3.2.1"
`, name, captureVersion)
	return fstest.MapFS{
		"corpus/claude-code/fixture-index.yaml": {Data: []byte(index)},
		filepath.ToSlash(filepath.Join("corpus", "claude-code", name, "-home-user-projects-case", sid+".jsonl")): {Data: []byte(strings.Join(lines, "\n") + "\n")},
	}
}

func stubCanaryFS(t *testing.T, missingFeature bool) fstest.MapFS {
	t.Helper()
	contains := `"type":"thinking"`
	if missingFeature {
		contains = `"type":"never-produced-feature"`
	}
	declaration := fmt.Sprintf(`harness: claude-code
script: canary.sh
required_features:
  - tool-use-round-trip
  - thinking-block
feature_evidence:
  tool-use-round-trip: {path_glob: ".claude/projects/**/*.jsonl", contains: '"type":"tool_use"'}
  thinking-block: {path_glob: ".claude/projects/**/*.jsonl", contains: '%s'}
model_call_type: assistant
budget: {max_wall_seconds: 30, max_model_calls: 12}
`, contains)
	return fstest.MapFS{
		"canaries/claude-code/canary.yaml": {Data: []byte(declaration)},
		"canaries/claude-code/canary.sh":   {Data: []byte("#!/usr/bin/env bash\nexit 0\n"), Mode: 0o755},
	}
}

type stubCanaryRunner struct {
	run func(request CanaryJobRequest) CanaryRunResult
}

func (s stubCanaryRunner) RunCanary(_ context.Context, request CanaryJobRequest) CanaryRunResult {
	return s.run(request)
}

func writeStubCanarySession(t *testing.T, jobDir, version string, lines []string) {
	t.Helper()
	sid := "bbbbbbbb-0000-4000-8000-000000000001"
	path := filepath.Join(jobDir, ".claude", "projects", "-home-user-projects-canary", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCommittedCorpusPassesForBothHarnesses(t *testing.T) {
	t.Parallel()
	for _, expected := range []struct {
		harness string
		version string
		keys    int
	}{
		{harness: harnessClaudeCode, version: "2.1.47", keys: 62},
		{harness: harnessCodex, version: "0.99.0", keys: 137},
	} {
		expected := expected
		t.Run(expected.harness, func(t *testing.T) {
			t.Parallel()
			work := t.TempDir()
			verdict, err := RunLane(context.Background(), LaneOptions{
				Harness:    expected.harness,
				UnderTest:  VersionIdentity{Version: expected.version},
				WorkRoot:   work,
				RunID:      "run-corpus",
				CorpusOnly: true,
			})
			if err != nil {
				t.Fatalf("RunLane: %v", err)
			}
			if verdict.Outcome != RunPassed {
				t.Fatalf("outcome = %q, reason = %q", verdict.Outcome, verdict.Reason)
			}
			if verdict.Corpus.ObservedKeys != expected.keys {
				t.Fatalf("observed keys = %d, want %d", verdict.Corpus.ObservedKeys, expected.keys)
			}
			for _, assertion := range verdict.Assertions {
				if !assertion.ID.IsCorpus() {
					t.Fatalf("corpus-only run produced non-corpus assertion %s", assertion.ID)
				}
				if len(assertion.Jobs) != 1 || assertion.Jobs[string(JobCorpus)] != ResultPass {
					t.Fatalf("assertion %s = %+v", assertion.ID, assertion.Jobs)
				}
			}
			// Running the same lane again produces the same assertion table
			// and run name (local/CI parity is deterministic).
			second, err := RunLane(context.Background(), LaneOptions{
				Harness:    expected.harness,
				UnderTest:  VersionIdentity{Version: expected.version},
				WorkRoot:   t.TempDir(),
				RunID:      "run-corpus",
				CorpusOnly: true,
			})
			if err != nil {
				t.Fatalf("second RunLane: %v", err)
			}
			if !reflect.DeepEqual(verdict.Assertions, second.Assertions) || verdict.Outcome != second.Outcome {
				t.Fatalf("second run differed in assertions or outcome: %+v vs %+v", verdict, second)
			}
		})
	}
}

func TestStubCanaryCleanPairPasses(t *testing.T) {
	t.Parallel()
	lines := cleanClaudeLines(t, "bbbbbbbb-0000-4000-8000-000000000001", "2.2.0")
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		writeStubCanarySession(t, request.JobDir, request.Version, lines)
		return CanaryRunResult{ExitCode: 0}
	}}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CanariesFS:   stubCanaryFS(t, false),
		WorkRoot:     t.TempDir(),
		RunID:        "run-stub-clean",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunPassed {
		t.Fatalf("outcome = %q, reason = %q", verdict.Outcome, verdict.Reason)
	}
	for _, name := range []string{"A", "B"} {
		job := verdict.Jobs[name]
		if job.Status != JobStatusComplete {
			t.Fatalf("job %s = %+v", name, job)
		}
		wantFeatures := []string{"tool-use-round-trip", "thinking-block"}
		if !reflect.DeepEqual(job.Features, wantFeatures) {
			t.Fatalf("job %s features = %v, want %v", name, job.Features, wantFeatures)
		}
	}
	for _, assertion := range verdict.Assertions {
		if assertion.ID.IsCanary() {
			if assertion.Jobs["A"] != ResultPass || assertion.Jobs["B"] != ResultPass {
				t.Fatalf("canary assertion %s = %+v", assertion.ID, assertion.Jobs)
			}
		}
	}
}

func TestStubCanaryPartialSessionNonZeroExitIsNoResult(t *testing.T) {
	t.Parallel()
	lines := cleanClaudeLines(t, "bbbbbbbb-0000-4000-8000-000000000001", "2.2.0")
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		if request.Job == JobControl {
			writeStubCanarySession(t, request.JobDir, request.Version, lines)
			return CanaryRunResult{ExitCode: 1, Err: fmt.Errorf("script exited non-zero")}
		}
		writeStubCanarySession(t, request.JobDir, request.Version, lines)
		return CanaryRunResult{ExitCode: 0}
	}}
	work := t.TempDir()
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CanariesFS:   stubCanaryFS(t, false),
		WorkRoot:     work,
		RunID:        "run-stub-partial",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Jobs["A"].Status != JobStatusNoResult {
		t.Fatalf("job A = %+v, want no_result", verdict.Jobs["A"])
	}
	if verdict.Outcome != RunInfrastructure {
		t.Fatalf("outcome = %q, want infrastructure", verdict.Outcome)
	}
	if len(verdict.Issues) != 0 {
		t.Fatalf("issues = %+v, want none", verdict.Issues)
	}
	for _, assertion := range verdict.Assertions {
		if assertion.ID.IsCanary() && assertion.Jobs["A"] != ResultNotRun {
			t.Fatalf("assertion %s job A = %q, want not_run", assertion.ID, assertion.Jobs["A"])
		}
	}
	if _, err := os.Stat(filepath.Join(work, "lane-claude-code", "canary-A-output")); !os.IsNotExist(err) {
		t.Fatalf("partial canary bytes were ingested: %v", err)
	}
}

func TestStubCanaryMissingFeatureIsNoResult(t *testing.T) {
	t.Parallel()
	lines := cleanClaudeLines(t, "bbbbbbbb-0000-4000-8000-000000000001", "2.2.0")
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		writeStubCanarySession(t, request.JobDir, request.Version, lines)
		return CanaryRunResult{ExitCode: 0}
	}}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CanariesFS:   stubCanaryFS(t, true),
		WorkRoot:     t.TempDir(),
		RunID:        "run-stub-missing-feature",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	for _, name := range []string{"A", "B"} {
		if verdict.Jobs[name].Status != JobStatusNoResult || !strings.Contains(verdict.Jobs[name].Reason, "declared feature absent") {
			t.Fatalf("job %s = %+v, want no_result naming the absent feature", name, verdict.Jobs[name])
		}
	}
	if verdict.Outcome != RunInfrastructure || len(verdict.Issues) != 0 {
		t.Fatalf("outcome = %q issues = %+v, want infrastructure and no issues", verdict.Outcome, verdict.Issues)
	}
}

func TestStubCanaryBrokenContainerFilesNothing(t *testing.T) {
	t.Parallel()
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		return CanaryRunResult{ExitCode: 1, Err: fmt.Errorf("container could not start the harness")}
	}}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CanariesFS:   stubCanaryFS(t, false),
		WorkRoot:     t.TempDir(),
		RunID:        "run-stub-broken",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunInfrastructure || len(verdict.Issues) != 0 {
		t.Fatalf("outcome = %q issues = %+v", verdict.Outcome, verdict.Issues)
	}
	for _, name := range []string{"A", "B"} {
		if verdict.Jobs[name].Status != JobStatusNoResult {
			t.Fatalf("job %s = %+v", name, verdict.Jobs[name])
		}
	}
	registryBytes, _ := LoadRegistry(DefaultFS)
	base, _ := registryBytes.Marshal()
	client := newFakeReportClient(t, "claude-code", base, nil, false, 0)
	outcome, err := ReportVerdict(context.Background(), verdict, client, ReportOptions{RegistryPath: "internal/harnesscheck/registry.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.createdIssues) != 0 || len(client.branchWrites) != 0 || outcome.RegistryChanged {
		t.Fatalf("broken container filed or bumped: %+v", outcome)
	}
}

func TestCorpusDefectBesideDeadCanaryStillFiles(t *testing.T) {
	t.Parallel()
	corpus := claudeCorpusFS(t, "partial", "2.1.47", cleanClaudeLines(t, "aaaaaaaa-0000-4000-8000-000000000001", "2.1.47"))
	lines := cleanClaudeLines(t, "bbbbbbbb-0000-4000-8000-000000000001", "2.2.0")
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		if request.Job == JobControl {
			return CanaryRunResult{ExitCode: 1, Err: fmt.Errorf("script exited non-zero")}
		}
		writeStubCanarySession(t, request.JobDir, request.Version, lines)
		return CanaryRunResult{ExitCode: 0}
	}}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CorpusFS:     corpus,
		CanariesFS:   stubCanaryFS(t, false),
		WorkRoot:     t.TempDir(),
		RunID:        "run-corpus-defect-dead-canary",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunDefect {
		t.Fatalf("outcome = %q, reason = %q", verdict.Outcome, verdict.Reason)
	}
	if len(verdict.Issues) != 1 || verdict.Issues[0].Class != ClassDefect || verdict.Issues[0].PrimaryAssertion != AssertionCorpusCoverage {
		t.Fatalf("issues = %+v", verdict.Issues)
	}
	if verdict.Jobs["A"].Status != JobStatusNoResult {
		t.Fatalf("job A = %+v", verdict.Jobs["A"])
	}
	for _, assertion := range verdict.Assertions {
		if assertion.ID.IsCanary() {
			if assertion.Jobs["A"] != ResultNotRun {
				t.Fatalf("assertion %s job A = %q, want not_run", assertion.ID, assertion.Jobs["A"])
			}
		}
	}
	registry, _ := LoadRegistry(DefaultFS)
	base, _ := registry.Marshal()
	client := newFakeReportClient(t, "claude-code", base, nil, false, 0)
	outcome, err := ReportVerdict(context.Background(), verdict, client, ReportOptions{
		RegistryPath: "internal/harnesscheck/registry.yaml",
		RunURL:       "https://example.test/run/1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.createdIssues) != 1 || len(client.branchWrites) != 0 || outcome.BumpPRAction != BumpActionNone {
		t.Fatalf("reporter outcome = %+v created=%d branches=%d", outcome, len(client.createdIssues), len(client.branchWrites))
	}
	body := client.createdIssues[0].Body
	if !strings.Contains(body, "retained-format-1/") || !strings.Contains(body, "corpus.coverage") {
		t.Fatalf("issue body does not name the missing coverage key:\n%s", body)
	}
}

func TestUnclassifiedKindIsDefectNamingKindAndSession(t *testing.T) {
	t.Parallel()
	lines := cleanClaudeLines(t, "aaaaaaaa-0000-4000-8000-000000000001", "2.1.47")
	lines = append(lines, compactJSON(t, testClaudeRecord{
		SessionID: "aaaaaaaa-0000-4000-8000-000000000001", Version: "2.1.47",
		Timestamp: "2026-01-05T10:00:05.000Z", UUID: "11111111-0000-4000-8000-000000000004", Type: "future-record",
	}))
	corpus := claudeCorpusFS(t, "future-kind", "2.1.47", lines)
	work := t.TempDir()
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:    "claude-code",
		UnderTest:  VersionIdentity{Version: "2.2.0"},
		CorpusFS:   corpus,
		WorkRoot:   work,
		RunID:      "run-future-kind",
		CorpusOnly: true,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunDefect {
		t.Fatalf("outcome = %q, reason = %q verdict=%+v", verdict.Outcome, verdict.Reason, verdict)
	}
	var noUnknown *Assertion
	for i := range verdict.Assertions {
		if verdict.Assertions[i].ID == AssertionCorpusNoUnclassifiedKind {
			noUnknown = &verdict.Assertions[i]
		}
	}
	if noUnknown == nil || noUnknown.Jobs["corpus"] != ResultFail || noUnknown.Detail == nil {
		t.Fatalf("no-unclassified-kind assertion = %+v verdict=%+v", noUnknown, verdict)
	}
	found := false
	for _, kind := range noUnknown.Detail.Kinds {
		if kind.Kind == "future-record" && kind.Namespace == "record" {
			found = true
		}
	}
	if !found {
		t.Fatalf("unclassified kinds = %+v, want future-record", noUnknown.Detail.Kinds)
	}
	if noUnknown.Detail.Session != "aaaaaaaa-0000-4000-8000-000000000001" {
		t.Fatalf("unclassified session = %q", noUnknown.Detail.Session)
	}
	if verdict.Issues[0].PrimaryAssertion != AssertionCorpusNoUnclassifiedKind {
		t.Fatalf("primary = %s", verdict.Issues[0].PrimaryAssertion)
	}
}

func TestFixtureRejectedByProductionIngestNamesFixture(t *testing.T) {
	t.Parallel()
	corpus := claudeCorpusFS(t, "broken", "2.1.47", []string{"{not valid json"})
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:    "claude-code",
		UnderTest:  VersionIdentity{Version: "2.2.0"},
		CorpusFS:   corpus,
		WorkRoot:   t.TempDir(),
		RunID:      "run-broken-fixture",
		CorpusOnly: true,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunDefect {
		t.Fatalf("outcome = %q, reason = %q", verdict.Outcome, verdict.Reason)
	}
	var ingestAssertion *Assertion
	for i := range verdict.Assertions {
		if verdict.Assertions[i].ID == AssertionCorpusIngest {
			ingestAssertion = &verdict.Assertions[i]
		}
	}
	if ingestAssertion == nil || ingestAssertion.Jobs["corpus"] != ResultFail || ingestAssertion.Detail == nil {
		t.Fatalf("corpus.ingest assertion = %+v", ingestAssertion)
	}
	if ingestAssertion.Detail.Fixture != "claude-code/broken" {
		t.Fatalf("fixture = %q, want claude-code/broken (error %q)", ingestAssertion.Detail.Fixture, ingestAssertion.Detail.Error)
	}
}

func TestOlderCaptureVersionStillIngests(t *testing.T) {
	t.Parallel()
	corpus := claudeCorpusFS(t, "old-release", "2.0.1", cleanClaudeLines(t, "aaaaaaaa-0000-4000-8000-000000000001", "2.0.1"))
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:    "claude-code",
		UnderTest:  VersionIdentity{Version: "2.2.0"},
		CorpusFS:   corpus,
		WorkRoot:   t.TempDir(),
		RunID:      "run-old-capture",
		CorpusOnly: true,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	for _, assertion := range verdict.Assertions {
		if assertion.ID == AssertionCorpusIngest && assertion.Jobs["corpus"] != ResultPass {
			t.Fatalf("older capture fixture failed ingest: %+v", assertion)
		}
	}
	if verdict.Corpus.ObservedKeys == 0 {
		t.Fatal("older capture fixture contributed no keys to the census")
	}
}

func TestRunIsStoreFreeAndTakesNoRunLock(t *testing.T) {
	home := t.TempDir()
	config := t.TempDir()
	data := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(defaults.EnvXDGConfigHome.String(), config)
	t.Setenv(defaults.EnvXDGDataHome.String(), data)
	work := t.TempDir()
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:    "claude-code",
		UnderTest:  VersionIdentity{Version: "2.1.47"},
		WorkRoot:   work,
		RunID:      "run-store-free",
		CorpusOnly: true,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunPassed {
		t.Fatalf("outcome = %q reason = %q", verdict.Outcome, verdict.Reason)
	}
	for name, dir := range map[string]string{"home": home, "config": config, "data": data} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("%s directory was written: %v", name, entries)
		}
	}
	if err := filepath.WalkDir(work, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (strings.HasSuffix(path, ".db") || strings.Contains(filepath.Base(path), "lock")) {
			t.Fatalf("unexpected database or lock file under output root: %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCoverageIsPerContext(t *testing.T) {
	t.Parallel()
	collector := NewKindCollector()
	collector.ObserveKind(ingest.KindObservation{Harness: ingest.HarnessClaudeCode, Context: ingest.RecordKindRetained, Namespace: "record", Kind: "user"})
	analysis, err := collector.Analyze("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	hasRetained := false
	hasNative := false
	for _, key := range analysis.Missing {
		if key == "retained-format-1/record/user" {
			hasRetained = true
		}
		if key == "native-generation/record/user" {
			hasNative = true
		}
	}
	if hasRetained {
		t.Fatal("observed retained user key reported missing")
	}
	if !hasNative {
		t.Fatal("native-generation/record/user missing from coverage failure")
	}
}
