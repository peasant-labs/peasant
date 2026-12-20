package harnesscheck

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testkit/executable"
	"github.com/peasant-labs/peasant/internal/testutil"
)

const canaryIncompleteCasesPath = "testdata/canary_incomplete_cases.yaml"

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
	sid := SessionIdentity(harnessClaudeCode, []byte(strings.Join(lines, "\n")))
	if sid == "" {
		sid = "bbbbbbbb-0000-4000-8000-000000000001"
	}
	path := filepath.Join(jobDir, ".claude", "projects", "-home-user-projects-canary", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCommittedCorpusCoversEveryRepresentedKeyByName(t *testing.T) {
	t.Parallel()
	registry, err := LoadRegistry(DefaultFS)
	if err != nil {
		t.Fatal(err)
	}
	declared, err := ingest.LoadRecordKindRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, harness := range registry.SupportedHarnesses() {
		harness := harness
		t.Run(harness, func(t *testing.T) {
			t.Parallel()
			index, err := LoadCorpus(DefaultFS, harness)
			if err != nil {
				t.Fatal(err)
			}
			work := t.TempDir()
			materialized, err := MaterializeCorpus(DefaultFS, harness, filepath.Join(work, "corpus"))
			if err != nil {
				t.Fatal(err)
			}
			collector := NewKindCollector()
			failures, err := runCorpusIngest(context.Background(), harness, materialized.SourceRoot, filepath.Join(work, "output"), materialized.FixtureByFile, index, collector)
			if err != nil {
				t.Fatal(err)
			}
			if len(failures) > 0 {
				t.Fatalf("corpus ingest failures: %+v", failures)
			}
			analysis, err := collector.Analyze(harness)
			if err != nil {
				t.Fatal(err)
			}
			represented := make(map[string]bool)
			var requiredNames []string
			for _, inventory := range declared.Harnesses[ingest.Harness(harness)].Inventories {
				for _, kind := range inventory.Kinds {
					if kind.Status == ingest.RecordKindRepresented {
						key := canonicalKey(string(inventory.Context), inventory.Namespace, kind.Kind)
						represented[key] = true
						requiredNames = append(requiredNames, key)
					}
				}
			}
			observed := make(map[string]bool)
			for _, key := range analysis.Observed {
				observed[key] = true
			}
			if err := testutil.RequireFixtureNames("committed corpus for "+harness, "represented key", requiredNames, observed); err != nil {
				t.Fatalf("coverage is a name gate: %v", err)
			}
			for key := range observed {
				if !represented[key] {
					t.Fatalf("observed key %q is not represented in the generated declarations", key)
				}
			}
			record := registry.Harnesses[harness]
			verdict, err := RunLane(context.Background(), LaneOptions{
				Harness:    harness,
				UnderTest:  VersionIdentity{Version: record.ValidatedThrough},
				WorkRoot:   t.TempDir(),
				RunID:      "run-corpus-" + harness,
				CorpusOnly: true,
			})
			if err != nil {
				t.Fatalf("RunLane: %v", err)
			}
			if verdict.Outcome != RunPassed {
				t.Fatalf("outcome = %q, reason = %q", verdict.Outcome, verdict.Reason)
			}
			for _, assertion := range verdict.Assertions {
				if !assertion.ID.IsCorpus() {
					t.Fatalf("corpus-only run produced non-corpus assertion %s", assertion.ID)
				}
				if len(assertion.Jobs) != 1 || assertion.Jobs[string(JobCorpus)] != ResultPass {
					t.Fatalf("assertion %s = %+v", assertion.ID, assertion.Jobs)
				}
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

func TestStubCanaryIncompleteIsNoResult(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(canaryIncompleteCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name           string `yaml:"name"`
			ExitCode       int    `yaml:"exit_code"`
			PartialSession bool   `yaml:"partial_session"`
			MissingFeature bool   `yaml:"missing_feature"`
			ExpectedReason string `yaml:"expected_reason"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			lines := cleanClaudeLines(t, "bbbbbbbb-0000-4000-8000-000000000001", "2.2.0")
			runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
				written := lines
				if row.PartialSession {
					written = lines[:1]
				}
				writeStubCanarySession(t, request.JobDir, request.Version, written)
				if row.ExitCode != 0 {
					return CanaryRunResult{ExitCode: row.ExitCode, Err: fmt.Errorf("script exited non-zero")}
				}
				return CanaryRunResult{ExitCode: 0}
			}}
			work := t.TempDir()
			verdict, err := RunLane(context.Background(), LaneOptions{
				Harness:      "claude-code",
				UnderTest:    VersionIdentity{Version: "2.2.0"},
				Control:      VersionIdentity{Version: "2.1.47"},
				CanariesFS:   stubCanaryFS(t, row.MissingFeature),
				WorkRoot:     work,
				RunID:        "run-stub-incomplete-" + row.Name,
				CanaryRunner: runner,
			})
			if err != nil {
				t.Fatalf("RunLane: %v", err)
			}
			for _, name := range []string{"A", "B"} {
				job := verdict.Jobs[name]
				if job.Status != JobStatusNoResult || !strings.Contains(job.Reason, row.ExpectedReason) {
					t.Fatalf("job %s = %+v, want no_result containing %q", name, job, row.ExpectedReason)
				}
			}
			if verdict.Outcome != RunInfrastructure || len(verdict.Issues) != 0 {
				t.Fatalf("outcome = %q issues = %+v, want infrastructure and no issues", verdict.Outcome, verdict.Issues)
			}
			for _, assertion := range verdict.Assertions {
				if assertion.ID.IsCanary() && (assertion.Jobs["A"] != ResultNotRun || assertion.Jobs["B"] != ResultNotRun) {
					t.Fatalf("assertion %s = %q/%q, want not_run/not_run", assertion.ID, assertion.Jobs["A"], assertion.Jobs["B"])
				}
			}
			if row.PartialSession {
				for _, job := range []string{"A", "B"} {
					if _, err := os.Stat(filepath.Join(work, "lane-claude-code", "canary-"+job+"-output")); !os.IsNotExist(err) {
						t.Fatalf("partial canary bytes for job %s were ingested: %v", job, err)
					}
				}
			}
		})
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
	missingKey := ""
	for _, assertion := range verdict.Assertions {
		if assertion.ID == AssertionCorpusCoverage && assertion.Detail != nil && len(assertion.Detail.Keys) > 0 {
			missingKey = assertion.Detail.Keys[0]
		}
	}
	if missingKey == "" || !strings.Contains(body, missingKey) || !strings.Contains(body, "corpus.coverage") {
		t.Fatalf("issue body does not name missing coverage key %q:\n%s", missingKey, body)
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

func appendUnknownClaudeRecord(t *testing.T, lines []string, sid, version, uuid string) []string {
	t.Helper()
	return append(lines, compactJSON(t, testClaudeRecord{
		SessionID: sid, Version: version, Timestamp: "2026-01-05T10:00:05.000Z", UUID: uuid, Type: "future-kind",
	}))
}

func TestLaneStubCanaryDriftFilesOneDriftIssue(t *testing.T) {
	t.Parallel()
	sidA, sidB := "cccccccc-0000-4000-8000-000000000001", "dddddddd-0000-4000-8000-000000000001"
	cleanA := cleanClaudeLines(t, sidA, "2.1.47")
	cleanB := cleanClaudeLines(t, sidB, "2.2.0")
	driftedB := appendUnknownClaudeRecord(t, cleanB, sidB, "2.2.0", "22222222-0000-4000-8000-000000000099")
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		if request.Job == JobControl {
			writeStubCanarySession(t, request.JobDir, request.Version, cleanA)
		} else {
			writeStubCanarySession(t, request.JobDir, request.Version, driftedB)
		}
		return CanaryRunResult{ExitCode: 0}
	}}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CanariesFS:   stubCanaryFS(t, false),
		WorkRoot:     t.TempDir(),
		RunID:        "run-stub-drift",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunDrift {
		t.Fatalf("outcome = %q reason = %q issues = %+v", verdict.Outcome, verdict.Reason, verdict.Issues)
	}
	if len(verdict.Issues) != 1 || verdict.Issues[0].Class != ClassDrift || verdict.Issues[0].PrimaryAssertion != AssertionCanaryNoUnclassifiedKind {
		t.Fatalf("issues = %+v", verdict.Issues)
	}
	for _, assertion := range verdict.Assertions {
		if assertion.ID == AssertionCanaryNoUnclassifiedKind {
			if assertion.Jobs["A"] != ResultPass || assertion.Jobs["B"] != ResultFail {
				t.Fatalf("canary.no-unclassified-kind = %+v", assertion.Jobs)
			}
			if assertion.Detail == nil || len(assertion.Detail.Kinds) == 0 || assertion.Detail.Kinds[0].Kind != "future-kind" {
				t.Fatalf("drift detail = %+v", assertion.Detail)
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
	if len(client.createdIssues) != 1 || outcome.BumpPRAction != BumpActionNone || len(client.branchWrites) != 0 {
		t.Fatalf("reporter outcome = %+v created = %d", outcome, len(client.createdIssues))
	}
	if !strings.Contains(client.createdIssues[0].Body, "future-kind") {
		t.Fatalf("drift issue body does not name the unclassified kind:\n%s", client.createdIssues[0].Body)
	}
}

func TestLaneStubCanaryControlRedTestGreenIsDefect(t *testing.T) {
	t.Parallel()
	sidA, sidB := "eeeeeeee-0000-4000-8000-000000000001", "ffffffff-0000-4000-8000-000000000001"
	cleanA := cleanClaudeLines(t, sidA, "2.1.47")
	cleanB := cleanClaudeLines(t, sidB, "2.2.0")
	failedA := appendUnknownClaudeRecord(t, cleanA, sidA, "2.1.47", "33333333-0000-4000-8000-000000000099")
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		if request.Job == JobControl {
			writeStubCanarySession(t, request.JobDir, request.Version, failedA)
		} else {
			writeStubCanarySession(t, request.JobDir, request.Version, cleanB)
		}
		return CanaryRunResult{ExitCode: 0}
	}}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CanariesFS:   stubCanaryFS(t, false),
		WorkRoot:     t.TempDir(),
		RunID:        "run-stub-control-red",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunDefect {
		t.Fatalf("outcome = %q reason = %q issues = %+v", verdict.Outcome, verdict.Reason, verdict.Issues)
	}
	if len(verdict.Issues) != 1 || verdict.Issues[0].Class != ClassDefect || verdict.Issues[0].PrimaryAssertion != AssertionCanaryNoUnclassifiedKind {
		t.Fatalf("issues = %+v", verdict.Issues)
	}
	registry, _ := LoadRegistry(DefaultFS)
	base, _ := registry.Marshal()
	client := newFakeReportClient(t, "claude-code", base, nil, false, 0)
	if _, err := ReportVerdict(context.Background(), verdict, client, ReportOptions{RegistryPath: "internal/harnesscheck/registry.yaml"}); err != nil {
		t.Fatal(err)
	}
	if len(client.createdIssues) != 1 {
		t.Fatalf("created issues = %d, want 1", len(client.createdIssues))
	}
	foundDefect := false
	for _, label := range client.createdIssues[0].Labels {
		if label == LabelDefect {
			foundDefect = true
		}
		if label == LabelDrift {
			t.Fatal("control-red/test-green issue carried the drift label")
		}
	}
	if !foundDefect {
		t.Fatalf("labels = %v", client.createdIssues[0].Labels)
	}
}

func TestLaneStubCanaryDriftAndDefectBothFile(t *testing.T) {
	t.Parallel()
	sidA, sidB := "12121212-0000-4000-8000-000000000001", "34343434-0000-4000-8000-000000000001"
	cleanA := cleanClaudeLines(t, sidA, "2.1.47")
	cleanB := cleanClaudeLines(t, sidB, "2.2.0")
	driftA := appendUnknownClaudeRecord(t, cleanA, sidA, "2.1.47", "44444444-0000-4000-8000-000000000099")
	brokenB := append(cleanB, "{malformed json")
	runner := stubCanaryRunner{run: func(request CanaryJobRequest) CanaryRunResult {
		if request.Job == JobControl {
			writeStubCanarySession(t, request.JobDir, request.Version, driftA)
		} else {
			writeStubCanarySession(t, request.JobDir, request.Version, brokenB)
		}
		return CanaryRunResult{ExitCode: 0}
	}}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:      "claude-code",
		UnderTest:    VersionIdentity{Version: "2.2.0"},
		Control:      VersionIdentity{Version: "2.1.47"},
		CanariesFS:   stubCanaryFS(t, false),
		WorkRoot:     t.TempDir(),
		RunID:        "run-stub-both-classes",
		CanaryRunner: runner,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	if verdict.Outcome != RunDefect || len(verdict.Issues) != 2 {
		t.Fatalf("outcome = %q reason = %q issues = %+v", verdict.Outcome, verdict.Reason, verdict.Issues)
	}
	registry, _ := LoadRegistry(DefaultFS)
	base, _ := registry.Marshal()
	client := newFakeReportClient(t, "claude-code", base, nil, false, 0)
	if _, err := ReportVerdict(context.Background(), verdict, client, ReportOptions{RegistryPath: "internal/harnesscheck/registry.yaml"}); err != nil {
		t.Fatal(err)
	}
	if len(client.createdIssues) != 2 {
		t.Fatalf("created issues = %d, want 2 (one per class)", len(client.createdIssues))
	}
	driftBody, defectBody := "", ""
	for _, issue := range client.createdIssues {
		for _, label := range issue.Labels {
			if label == LabelDrift {
				driftBody = issue.Body
			}
			if label == LabelDefect {
				defectBody = issue.Body
			}
		}
	}
	if driftBody == "" || defectBody == "" {
		t.Fatalf("missing class bodies: drift=%q defect=%q", driftBody, defectBody)
	}
	if !strings.Contains(driftBody, "**defect** issue") || !strings.Contains(defectBody, "**drift** issue") {
		t.Fatalf("bodies do not name the other class:\ndrift:\n%s\ndefect:\n%s", driftBody, defectBody)
	}
	if !strings.Contains(defectBody, "Canary pass/fail row") {
		t.Fatalf("defect body lost the pass/fail row:\n%s", defectBody)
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

func TestEvaluateCanaryJobEnforcesModelCallBudget(t *testing.T) {
	t.Parallel()
	jobDir := t.TempDir()
	sessionDir := filepath.Join(jobDir, ".claude", "projects", "-home-user-projects-canary")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := `{"type":"assistant","text":"one"}
{"type":"assistant","text":"two"}
{"type":"assistant","text":"three"}
`
	if err := os.WriteFile(filepath.Join(sessionDir, "budget.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	declaration := CanaryDeclaration{
		Harness:          harnessClaudeCode,
		Script:           "canary.sh",
		RequiredFeatures: []string{"assistant-line"},
		FeatureEvidence: map[string]FeatureProbe{
			"assistant-line": {PathGlob: ".claude/projects/**/*.jsonl", Contains: `"type":"assistant"`},
		},
		ModelCallType: "assistant",
		Budget:        CanaryBudget{MaxWallSeconds: 30, MaxModelCalls: 2},
	}
	record, complete := EvaluateCanaryJob(CanaryJobRequest{Harness: harnessClaudeCode, Version: "2.2.0", Job: "B", JobDir: jobDir, Declaration: declaration}, CanaryRunResult{ExitCode: 0})
	if complete || record.Status != JobStatusNoResult || !strings.Contains(record.Reason, "model call budget exceeded") {
		t.Fatalf("record = %+v complete=%v", record, complete)
	}
}

func TestExecCanaryRunnerKillsChildTreeOnWallBudget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash canary runner is unix-only")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "slow.sh")
	if err := executable.Write(script, []byte("#!/usr/bin/env bash\nsleep 6 &\necho $! > \"$HOME/child.pid\"\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	declaration := CanaryDeclaration{
		Harness:          harnessClaudeCode,
		Script:           "slow.sh",
		RequiredFeatures: []string{"assistant-line"},
		FeatureEvidence:  map[string]FeatureProbe{"assistant-line": {PathGlob: "*.jsonl"}},
		ModelCallType:    "assistant",
		Budget:           CanaryBudget{MaxWallSeconds: 1, MaxModelCalls: 5},
	}
	start := time.Now()
	result := (ExecCanaryRunner{}).RunCanary(context.Background(), CanaryJobRequest{
		Harness: harnessClaudeCode, Version: "2.2.0", Job: "B", JobDir: dir, Declaration: declaration, Script: script,
	})
	elapsed := time.Since(start)
	if !result.TimedOut || elapsed > 5*time.Second {
		t.Fatalf("wall budget did not kill the child tree: elapsed=%s result=%+v", elapsed, result)
	}
	assertChildProcessGone(t, filepath.Join(dir, "child.pid"))
}
