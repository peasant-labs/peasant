package harnesscheck

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

const (
	verdictCasesPath           = "testdata/verdict_projection.yaml"
	verdictValidationCasesPath = "testdata/verdict_validation_cases.yaml"
)

func TestBuildVerdictProjectionTable(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(verdictCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	type jobFixture struct {
		Status string `yaml:"status"`
		Reason string `yaml:"reason"`
	}
	type assertionFixture struct {
		ID   string            `yaml:"id"`
		Jobs map[string]string `yaml:"jobs"`
	}
	type issueFixture struct {
		Class   string `yaml:"class"`
		Primary string `yaml:"primary"`
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name             string                `yaml:"name"`
			Required         []string              `yaml:"required"`
			Jobs             map[string]jobFixture `yaml:"jobs"`
			Assertions       []assertionFixture    `yaml:"assertions"`
			Outcome          string                `yaml:"outcome"`
			Issues           []issueFixture        `yaml:"issues"`
			ReasonContains   []string              `yaml:"reason_contains"`
			NotRunAssertions []string              `yaml:"not_run_assertions"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			input := VerdictInput{
				RunID:     "run-test",
				Harness:   "claude-code",
				UnderTest: VersionIdentity{Version: "2.2.0"},
				Control:   VersionIdentity{Version: "2.1.47"},
				Corpus:    CorpusIdentity{Digest: "sha256:test", Fixtures: 1, ObservedKeys: 62},
				Adapter:   AdapterIdentity{AdapterVersion: 6, IndexerVersion: 31},
				Redaction: RedactionIdentity{Version: "3.2.1"},
				Image:     ImageIdentity{Digest: "sha256:image"},
				Jobs:      map[string]JobRecord{},
			}
			for name, job := range row.Jobs {
				input.Jobs[name] = JobRecord{Status: JobStatus(job.Status), Reason: job.Reason}
			}
			for _, required := range row.Required {
				input.Required = append(input.Required, JobName(required))
			}
			for _, assertion := range row.Assertions {
				item := Assertion{ID: AssertionID(assertion.ID), Jobs: map[string]AssertionResult{}}
				for job, result := range assertion.Jobs {
					item.Jobs[job] = AssertionResult(result)
				}
				input.Assertions = append(input.Assertions, item)
			}
			verdict, err := BuildVerdict(input)
			if err != nil {
				t.Fatalf("BuildVerdict: %v", err)
			}
			if string(verdict.Outcome) != row.Outcome {
				t.Fatalf("outcome = %q, want %q (reason %q)", verdict.Outcome, row.Outcome, verdict.Reason)
			}
			wantIssues := make([]IssueRef, 0, len(row.Issues))
			for _, issue := range row.Issues {
				wantIssues = append(wantIssues, IssueRef{Class: IssueClass(issue.Class), PrimaryAssertion: AssertionID(issue.Primary)})
			}
			if len(wantIssues) == 0 {
				wantIssues = nil
			}
			if !reflect.DeepEqual(verdict.Issues, wantIssues) {
				t.Fatalf("issues = %+v, want %+v", verdict.Issues, wantIssues)
			}
			if verdict.Outcome != RunPassed && strings.TrimSpace(verdict.Reason) == "" {
				t.Fatal("non-passing verdict has an empty reason")
			}
			for _, fragment := range row.ReasonContains {
				if !strings.Contains(verdict.Reason, fragment) {
					t.Fatalf("reason %q does not contain %q", verdict.Reason, fragment)
				}
			}
			for _, assertion := range verdict.Assertions {
				for job, result := range assertion.Jobs {
					if record, ok := verdict.Jobs[job]; ok && record.Status == JobStatusNoResult && result != ResultNotRun {
						t.Fatalf("assertion %s job %s is %q while the job produced no result", assertion.ID, job, result)
					}
				}
			}
			for _, id := range row.NotRunAssertions {
				found := false
				for _, assertion := range verdict.Assertions {
					if string(assertion.ID) != id {
						continue
					}
					found = true
					hasNotRun := false
					for _, result := range assertion.Jobs {
						if result == ResultNotRun {
							hasNotRun = true
						}
					}
					if !hasNotRun {
						t.Fatalf("assertion %s has no not_run job: %+v", id, assertion.Jobs)
					}
				}
				if !found {
					t.Fatalf("assertion %s missing from verdict", id)
				}
			}
		})
	}
}

func TestBuildVerdictRejectsUnknownAssertionAndMissingHarness(t *testing.T) {
	t.Parallel()
	if _, err := BuildVerdict(VerdictInput{Harness: "claude-code", Required: []JobName{JobCorpus}, Assertions: []Assertion{{ID: "made.up"}}}); err == nil {
		t.Fatal("unknown assertion was accepted")
	}
	if _, err := BuildVerdict(VerdictInput{Required: []JobName{JobCorpus}}); err == nil {
		t.Fatal("missing harness was accepted")
	}
	if _, err := BuildVerdict(VerdictInput{Harness: "claude-code"}); err == nil {
		t.Fatal("missing required jobs was accepted")
	}
}

func TestParseVerdictValidationCases(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(verdictValidationCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name          string `yaml:"name"`
			Mutation      string `yaml:"mutation"`
			ExpectedError string `yaml:"expected_error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			verdict := reporterTestVerdict("2.1.47", "2.2.0")
			var raw []byte
			switch row.Mutation {
			case "unknown-field":
				valid, marshalErr := json.Marshal(verdict)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				raw = append([]byte(`{"unknownField":1,`), valid[1:]...)
			case "bad-schema":
				verdict.Schema = "harness-drift-verdict/999"
			case "bad-outcome":
				verdict.Outcome = RunName("bogus")
			case "unsafe-version":
				verdict.UnderTest.Version = "2.2.0$(id)"
			case "no-result-job-with-result":
				verdict.Jobs[string(JobUnderTest)] = JobRecord{Status: JobStatusNoResult, Reason: "no result"}
				verdict.Outcome = RunDrift
				verdict.Reason = "drift"
				verdict.Issues = []IssueRef{{Class: ClassDrift, PrimaryAssertion: AssertionCanaryIngest}}
				for i := range verdict.Assertions {
					if verdict.Assertions[i].ID == AssertionCanaryIngest {
						verdict.Assertions[i].Jobs = map[string]AssertionResult{"A": ResultPass, "B": ResultFail}
					}
				}
			case "full-jobs-without-canary-assertions":
				verdict.Assertions = verdict.Assertions[:3]
			case "trailing-data":
				valid, marshalErr := json.Marshal(verdict)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				raw = append(valid, []byte(`{"second":true}`)...)
			case "unknown-job":
				verdict.Jobs["extra"] = JobRecord{Status: JobStatusComplete}
			case "missing-corpus-job":
				delete(verdict.Jobs, string(JobCorpus))
			case "full-jobs-missing-one-job":
				delete(verdict.Jobs, string(JobUnderTest))
			case "assertions-reordered":
				verdict.Assertions[0], verdict.Assertions[len(verdict.Assertions)-1] = verdict.Assertions[len(verdict.Assertions)-1], verdict.Assertions[0]
			case "not-run-for-complete-job":
				for i := range verdict.Assertions {
					if verdict.Assertions[i].ID == AssertionCorpusCoverage {
						verdict.Assertions[i].Jobs["corpus"] = ResultNotRun
					}
				}
			case "duplicate-assertions":
				verdict.Assertions = append(verdict.Assertions, verdict.Assertions[0])
			case "wrong-job-set":
				verdict.Assertions = []Assertion{{ID: AssertionCorpusIngest, Jobs: map[string]AssertionResult{"B": ResultPass}}}
			case "drift-corpus-primary":
				verdict.Outcome = RunDrift
				verdict.Reason = "drift"
				verdict.Issues = []IssueRef{{Class: ClassDrift, PrimaryAssertion: AssertionCorpusIngest}}
			case "outcome-mismatch":
				verdict.Outcome = RunDrift
				verdict.Reason = "drift"
				verdict.Issues = nil
			case "empty-reason":
				verdict.Outcome = RunDrift
				verdict.Issues = []IssueRef{{Class: ClassDrift, PrimaryAssertion: AssertionCanaryIngest}}
			case "passed-without-passing-assertions":
				for i := range verdict.Assertions {
					for job := range verdict.Assertions[i].Jobs {
						verdict.Assertions[i].Jobs[job] = ResultFail
					}
				}
			case "drift-assertion-passes":
				verdict.Outcome = RunDrift
				verdict.Reason = "drift"
				verdict.Issues = []IssueRef{{Class: ClassDrift, PrimaryAssertion: AssertionCanaryIngest}}
			default:
				t.Fatalf("unknown mutation %q", row.Mutation)
			}
			if raw == nil {
				raw, err = json.Marshal(verdict)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := ParseVerdict(raw); err == nil || !strings.Contains(err.Error(), row.ExpectedError) {
				t.Fatalf("ParseVerdict error = %v, want containing %q (json %s)", err, row.ExpectedError, raw)
			}
		})
	}
}
