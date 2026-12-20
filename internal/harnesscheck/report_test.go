package harnesscheck

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/testutil"
	"gopkg.in/yaml.v3"
)

type createdIssueRecord struct {
	Number int
	Title  string
	Body   string
	Labels []string
}

type commentRecord struct {
	Number int
	Body   string
}

type branchWriteRecord struct {
	Harness string
	Message string
	Files   map[string][]byte
}

type fakeReportClient struct {
	harness        string
	registry       []byte
	initialRef     string
	issues         map[string]int // harness/class -> number
	issueByNumber  map[int]string
	openPRs        map[string]int // harness -> number
	nextIssue      int
	nextPR         int
	createdIssues  []createdIssueRecord
	commentedIssue []commentRecord
	closedIssues   []int
	createdPRs     []int
	updatedPRs     []int
	commentedPRs   []commentRecord
	branchWrites   []branchWriteRecord
	mergeCalls     int
}

const reporterCasesPath = "testdata/reporter_cases.yaml"

func newFakeReportClient(t *testing.T, harness string, registry []byte, openIssues []struct {
	Class  IssueClass
	Number int
}, openPR bool, openPRNumber int) *fakeReportClient {
	t.Helper()
	client := &fakeReportClient{
		harness:       harness,
		registry:      append([]byte(nil), registry...),
		initialRef:    "refs/heads/develop@base",
		issues:        map[string]int{},
		issueByNumber: map[int]string{},
		openPRs:       map[string]int{},
		nextIssue:     100,
		nextPR:        70,
	}
	for _, issue := range openIssues {
		key := harness + "/" + string(issue.Class)
		client.issues[key] = issue.Number
		client.issueByNumber[issue.Number] = key
	}
	if openPR {
		client.openPRs[harness] = openPRNumber
		if openPRNumber >= client.nextPR {
			client.nextPR = openPRNumber + 1
		}
	}
	return client
}

func (c *fakeReportClient) FindOpenIssue(_ context.Context, harness string, class IssueClass) (int, bool, error) {
	number, ok := c.issues[harness+"/"+string(class)]
	return number, ok, nil
}

func (c *fakeReportClient) CreateIssue(_ context.Context, title, body string, labels []string) (int, error) {
	c.nextIssue++
	number := c.nextIssue
	class := ClassDefect
	for _, label := range labels {
		if label == LabelDrift {
			class = ClassDrift
		}
	}
	key := c.harness + "/" + string(class)
	c.issues[key] = number
	c.issueByNumber[number] = key
	c.createdIssues = append(c.createdIssues, createdIssueRecord{Number: number, Title: title, Body: body, Labels: append([]string(nil), labels...)})
	return number, nil
}

func (c *fakeReportClient) CommentIssue(_ context.Context, number int, body string) error {
	c.commentedIssue = append(c.commentedIssue, commentRecord{Number: number, Body: body})
	return nil
}

func (c *fakeReportClient) CloseIssue(_ context.Context, number int, body string) error {
	c.closedIssues = append(c.closedIssues, number)
	if key, ok := c.issueByNumber[number]; ok {
		delete(c.issues, key)
		delete(c.issueByNumber, number)
	}
	return nil
}

func (c *fakeReportClient) FindOpenBumpPR(_ context.Context, harness string) (int, bool, error) {
	number, ok := c.openPRs[harness]
	return number, ok, nil
}

func (c *fakeReportClient) ReadDefaultBranchFile(_ context.Context, path string) ([]byte, error) {
	if path != "internal/harnesscheck/registry.yaml" {
		return nil, fmt.Errorf("unexpected path %s", path)
	}
	return append([]byte(nil), c.registry...), nil
}

func (c *fakeReportClient) WriteBumpBranch(_ context.Context, harness string, files map[string][]byte, message string) (string, error) {
	copied := map[string][]byte{}
	for path, data := range files {
		copied[path] = append([]byte(nil), data...)
	}
	c.branchWrites = append(c.branchWrites, branchWriteRecord{Harness: harness, Message: message, Files: copied})
	return "commit-sha", nil
}

func (c *fakeReportClient) CreateBumpPR(_ context.Context, _ string, title, body string) (int, error) {
	c.nextPR++
	number := c.nextPR
	c.openPRs[c.harness] = number
	c.createdPRs = append(c.createdPRs, number)
	return number, nil
}

func (c *fakeReportClient) UpdateBumpPR(_ context.Context, number int, title, body string) error {
	c.updatedPRs = append(c.updatedPRs, number)
	return nil
}

func (c *fakeReportClient) CommentBumpPR(_ context.Context, number int, body string) error {
	c.commentedPRs = append(c.commentedPRs, commentRecord{Number: number, Body: body})
	return nil
}

func TestReporterCases(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(reporterCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	type openIssueFixture struct {
		Class  string `yaml:"class"`
		Number int    `yaml:"number"`
	}
	var fixture struct {
		RequiredNames []string `yaml:"required_names"`
		Cases         []struct {
			Name    string `yaml:"name"`
			Verdict struct {
				Harness string `yaml:"harness"`
				Outcome string `yaml:"outcome"`
				Issues  []struct {
					Class            string `yaml:"class"`
					PrimaryAssertion string `yaml:"primary_assertion"`
				} `yaml:"issues"`
				Jobs map[string]struct {
					Status JobStatus `yaml:"status"`
					Reason string    `yaml:"reason"`
				} `yaml:"jobs"`
			} `yaml:"verdict"`
			AssertCrossReference bool               `yaml:"assert_cross_reference"`
			OpenIssues           []openIssueFixture `yaml:"open_issues"`
			OpenPR               bool               `yaml:"open_pr"`
			OpenPRNumber         int                `yaml:"open_pr_number"`
			Expect               struct {
				CreatedIssues          int            `yaml:"created_issues"`
				CreatedClasses         []string       `yaml:"created_classes"`
				CommentedIssues        int            `yaml:"commented_issues"`
				ClosedIssues           int            `yaml:"closed_issues"`
				BumpAction             string         `yaml:"bump_action"`
				BumpPR                 int            `yaml:"bump_pr"`
				CommentedPR            int            `yaml:"commented_pr"`
				RegistryChanged        bool           `yaml:"registry_changed"`
				NewVersion             string         `yaml:"new_version"`
				EvidenceSource         string         `yaml:"evidence_source"`
				UnchangedRegistry      bool           `yaml:"unchanged_registry"`
				OpenIssueCount         map[string]int `yaml:"open_issue_count"`
				OpenPRCount            int            `yaml:"open_pr_count"`
				DefaultBranchUnchanged bool           `yaml:"default_branch_unchanged"`
			} `yaml:"expect"`
		} `yaml:"cases"`
	}
	if err := yaml.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	present := make(map[string]bool)
	for _, row := range fixture.Cases {
		present[row.Name] = true
	}
	if err := testutil.RequireFixtureNames(reporterCasesPath, "case", fixture.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
	baseRegistry, err := LoadRegistry(DefaultFS)
	if err != nil {
		t.Fatal(err)
	}
	baseRegistryBytes, err := baseRegistry.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			harness := row.Verdict.Harness
			if harness == "" {
				harness = "claude-code"
			}
			verdict := Verdict{
				Schema:    VerdictSchema,
				RunID:     "run-test",
				Harness:   harness,
				UnderTest: VersionIdentity{Version: "2.2.0", ResolvedFrom: "npm"},
				Control:   VersionIdentity{Version: "2.1.47"},
				Corpus:    CorpusIdentity{Digest: "sha256:test", Fixtures: 1, ObservedKeys: 62},
				Adapter:   AdapterIdentity{AdapterVersion: 6, IndexerVersion: 31},
				Redaction: RedactionIdentity{Version: "3.2.1"},
				Image:     ImageIdentity{Digest: "sha256:image"},
				Outcome:   RunName(row.Verdict.Outcome),
				Jobs: map[string]JobRecord{
					string(JobCorpus):    {Status: JobStatusComplete},
					string(JobControl):   {Status: JobStatusComplete},
					string(JobUnderTest): {Status: JobStatusComplete},
				},
			}
			for name, job := range row.Verdict.Jobs {
				verdict.Jobs[name] = JobRecord{Status: job.Status, Reason: job.Reason}
			}
			for _, issue := range row.Verdict.Issues {
				verdict.Issues = append(verdict.Issues, IssueRef{Class: IssueClass(issue.Class), PrimaryAssertion: AssertionID(issue.PrimaryAssertion)})
			}
			corpusResult := AssertionResult(ResultPass)
			canaryIngest := map[string]AssertionResult{"A": ResultPass, "B": ResultPass}
			canaryUnknown := map[string]AssertionResult{"A": ResultPass, "B": ResultPass}
			for _, issue := range verdict.Issues {
				switch issue.PrimaryAssertion {
				case AssertionCorpusCoverage, AssertionCorpusIngest, AssertionCorpusNoUnclassifiedKind:
					corpusResult = AssertionResult(ResultFail)
				case AssertionCanaryIngest:
					if issue.Class == ClassDrift {
						canaryIngest = map[string]AssertionResult{"A": ResultPass, "B": ResultFail}
					} else {
						canaryIngest = map[string]AssertionResult{"A": ResultFail, "B": ResultPass}
					}
				case AssertionCanaryNoUnclassifiedKind:
					if issue.Class == ClassDrift {
						canaryUnknown = map[string]AssertionResult{"A": ResultPass, "B": ResultFail}
					} else {
						canaryUnknown = map[string]AssertionResult{"A": ResultFail, "B": ResultFail}
					}
				}
			}
			if verdict.Outcome == RunPassed {
				corpusResult = AssertionResult(ResultPass)
				canaryIngest = map[string]AssertionResult{"A": ResultPass, "B": ResultPass}
				canaryUnknown = map[string]AssertionResult{"A": ResultPass, "B": ResultPass}
			}
			if verdict.Jobs[string(JobControl)].Status == JobStatusNoResult {
				canaryIngest["A"] = ResultNotRun
				canaryUnknown["A"] = ResultNotRun
			}
			if verdict.Jobs[string(JobUnderTest)].Status == JobStatusNoResult {
				canaryIngest["B"] = ResultNotRun
				canaryUnknown["B"] = ResultNotRun
			}
			verdict.Assertions = []Assertion{
				{ID: AssertionCorpusIngest, Jobs: map[string]AssertionResult{"corpus": corpusResult}},
				{ID: AssertionCorpusNoUnclassifiedKind, Jobs: map[string]AssertionResult{"corpus": ResultPass}},
				{ID: AssertionCorpusCoverage, Jobs: map[string]AssertionResult{"corpus": corpusResult}},
				{ID: AssertionCanaryIngest, Jobs: canaryIngest},
				{ID: AssertionCanaryNoUnclassifiedKind, Jobs: canaryUnknown},
			}
			if verdict.Outcome != RunPassed && len(verdict.Issues) > 0 {
				verdict.Reason = "defect: corpus.coverage failed (missing retained-format-1/content_block/image)"
			}
			if verdict.Outcome == RunInfrastructure {
				verdict.Reason = "no completed assertion failed and a required job produced no result: A no_result"
			}
			openIssues := make([]struct {
				Class  IssueClass
				Number int
			}, 0, len(row.OpenIssues))
			for _, issue := range row.OpenIssues {
				openIssues = append(openIssues, struct {
					Class  IssueClass
					Number int
				}{Class: IssueClass(issue.Class), Number: issue.Number})
			}
			client := newFakeReportClient(t, harness, baseRegistryBytes, openIssues, row.OpenPR, row.OpenPRNumber)
			outcome, err := ReportVerdict(context.Background(), verdict, client, ReportOptions{
				RegistryPath: "internal/harnesscheck/registry.yaml",
				RunURL:       "https://example.test/run/1",
				Now:          func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
			})
			if err != nil {
				t.Fatalf("ReportVerdict: %v", err)
			}
			expect := row.Expect
			if len(client.createdIssues) != expect.CreatedIssues {
				t.Fatalf("created issues = %d, want %d", len(client.createdIssues), expect.CreatedIssues)
			}
			var createdClasses []string
			for _, issue := range client.createdIssues {
				var class string
				for _, label := range issue.Labels {
					if label == LabelDrift {
						class = "drift"
					}
					if label == LabelDefect {
						class = "defect"
					}
				}
				createdClasses = append(createdClasses, class)
				harnessLabelFound := false
				for _, label := range issue.Labels {
					if label == HarnessLabel(harness) {
						harnessLabelFound = true
					}
				}
				if !harnessLabelFound {
					t.Fatalf("issue labels %v lack %s", issue.Labels, HarnessLabel(harness))
				}
				if class == string(ClassDrift) && !strings.HasPrefix(issue.Title, "harness drift: "+harness+" 2.2.0 — ") {
					t.Fatalf("drift title = %q", issue.Title)
				}
				if class == string(ClassDefect) && !strings.HasPrefix(issue.Title, "harness defect: "+harness+" — ") {
					t.Fatalf("defect title = %q", issue.Title)
				}
			}
			if len(expect.CreatedClasses) > 0 && !reflect.DeepEqual(createdClasses, expect.CreatedClasses) {
				t.Fatalf("created classes = %v, want %v", createdClasses, expect.CreatedClasses)
			}
			if len(client.commentedIssue) != expect.CommentedIssues {
				t.Fatalf("commented issues = %d, want %d", len(client.commentedIssue), expect.CommentedIssues)
			}
			if len(client.closedIssues) != expect.ClosedIssues {
				t.Fatalf("closed issues = %d, want %d", len(client.closedIssues), expect.ClosedIssues)
			}
			for class, want := range expect.OpenIssueCount {
				got := 0
				for key := range client.issues {
					if strings.HasPrefix(key, harness+"/"+class) {
						got++
					}
				}
				if got != want {
					t.Fatalf("open %s issue count = %d, want %d", class, got, want)
				}
			}
			if outcome.BumpPRAction != expect.BumpAction {
				t.Fatalf("bump action = %q, want %q", outcome.BumpPRAction, expect.BumpAction)
			}
			if expect.BumpPR > 0 && outcome.BumpPRNumber != expect.BumpPR {
				t.Fatalf("bump PR = %d, want %d", outcome.BumpPRNumber, expect.BumpPR)
			}
			if expect.CommentedPR > 0 && len(client.commentedPRs) != expect.CommentedPR {
				t.Fatalf("commented PRs = %d, want %d", len(client.commentedPRs), expect.CommentedPR)
			}
			if expect.OpenPRCount > 0 && len(client.openPRs) != expect.OpenPRCount {
				t.Fatalf("open PR count = %d, want %d", len(client.openPRs), expect.OpenPRCount)
			}
			if outcome.RegistryChanged != expect.RegistryChanged {
				t.Fatalf("registry changed = %v, want %v", outcome.RegistryChanged, expect.RegistryChanged)
			}
			if expect.UnchangedRegistry && !reflect.DeepEqual(client.registry, baseRegistryBytes) {
				t.Fatal("default-branch registry changed on a failed run")
			}
			if expect.DefaultBranchUnchanged {
				if !reflect.DeepEqual(client.registry, baseRegistryBytes) || client.initialRef != "refs/heads/develop@base" {
					t.Fatal("reporter wrote the default branch")
				}
				if client.mergeCalls != 0 {
					t.Fatal("reporter made a merge call")
				}
			}
			if expect.NewVersion != "" {
				if len(client.branchWrites) == 0 {
					t.Fatal("no bump branch write recorded")
				}
				final := client.branchWrites[len(client.branchWrites)-1]
				written := final.Files["internal/harnesscheck/registry.yaml"]
				updated, err := ParseRegistry(written)
				if err != nil {
					t.Fatalf("bump branch registry invalid: %v", err)
				}
				record := updated.Harnesses[harness]
				if record.ValidatedThrough != expect.NewVersion {
					t.Fatalf("validated_through = %q, want %q", record.ValidatedThrough, expect.NewVersion)
				}
				if expect.EvidenceSource != "" && string(record.Evidence.Source) != expect.EvidenceSource {
					t.Fatalf("evidence source = %q, want %q", record.Evidence.Source, expect.EvidenceSource)
				}
				if expect.EvidenceSource == string(EvidenceSourceVerdict) {
					if record.Evidence.PullRequest != outcome.BumpPRNumber {
						t.Fatalf("evidence pull_request = %d, want %d", record.Evidence.PullRequest, outcome.BumpPRNumber)
					}
					if record.Evidence.RunURL != "https://example.test/run/1" || record.Evidence.ImageDigest != "sha256:image" || record.Evidence.CorpusDigest != "sha256:test" {
						t.Fatalf("evidence identity incomplete: %+v", record.Evidence)
					}
				}
				if len(updated.Harnesses) != len(baseRegistry.Harnesses) {
					t.Fatal("bump registry dropped another harness record")
				}
				other := harnessCodex
				if harness == harnessCodex {
					other = "claude-code"
				}
				if !reflect.DeepEqual(updated.Harnesses[other], baseRegistry.Harnesses[other]) {
					t.Fatal("bump registry changed another harness record")
				}
			}
			if row.AssertCrossReference {
				if len(client.createdIssues) != 2 {
					t.Fatalf("expected two issues, got %d", len(client.createdIssues))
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
				if !strings.Contains(driftBody, "**defect** issue") || !strings.Contains(defectBody, "**drift** issue") {
					t.Fatalf("issue bodies do not name each other:\ndrift:\n%s\ndefect:\n%s", driftBody, defectBody)
				}
				if !strings.Contains(defectBody, "Canary pass/fail row") || !strings.Contains(defectBody, "passes in A, fails in B") {
					t.Fatalf("defect body lost the canary pass/fail row:\n%s", defectBody)
				}
			}
		})
	}
}
