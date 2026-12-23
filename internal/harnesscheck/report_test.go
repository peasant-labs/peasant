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

type prCreateRecord struct {
	Number int
	Branch string
	Title  string
	Body   string
}

type prUpdateRecord struct {
	Number int
	Title  string
	Body   string
}

type fakeReportClient struct {
	harness         string
	registry        []byte
	issues          map[string]int // harness/class -> number
	issueByNumber   map[int]string
	openPRs         map[string]int // harness -> number
	nextIssue       int
	nextPR          int
	createdIssues   []createdIssueRecord
	commentedIssue  []commentRecord
	closedIssues    []int
	createdPRs      []prCreateRecord
	updatedPRs      []prUpdateRecord
	commentedPRs    []commentRecord
	branchWrites    []branchWriteRecord
	writtenBranches map[string]bool
}

const (
	reporterCasesPath      = "testdata/reporter_cases.yaml"
	reporterGuardCasesPath = "testdata/reporter_guard_cases.yaml"
)

func newFakeReportClient(t *testing.T, harness string, registry []byte, openIssues []struct {
	Class  IssueClass
	Number int
}, openPR bool, openPRNumber int) *fakeReportClient {
	t.Helper()
	client := &fakeReportClient{
		harness:         harness,
		registry:        append([]byte(nil), registry...),
		issues:          map[string]int{},
		issueByNumber:   map[int]string{},
		openPRs:         map[string]int{},
		writtenBranches: map[string]bool{},
		nextIssue:       100,
		nextPR:          70,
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

func (c *fakeReportClient) CloseIssue(_ context.Context, number int) error {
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
	c.writtenBranches[BumpBranch(harness)] = true
	return "commit-sha", nil
}

func (c *fakeReportClient) CreateBumpPR(_ context.Context, branch, title, body string) (int, error) {
	if !c.writtenBranches[branch] {
		return 0, fmt.Errorf("bump branch %s was not written before the PR was created", branch)
	}
	c.nextPR++
	number := c.nextPR
	c.openPRs[c.harness] = number
	c.createdPRs = append(c.createdPRs, prCreateRecord{Number: number, Branch: branch, Title: title, Body: body})
	return number, nil
}

func (c *fakeReportClient) UpdateBumpPR(_ context.Context, number int, title, body string) error {
	if !c.writtenBranches[BumpBranch(c.harness)] {
		return fmt.Errorf("bump branch was not written before the PR was updated")
	}
	c.updatedPRs = append(c.updatedPRs, prUpdateRecord{Number: number, Title: title, Body: body})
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
		RequiredNames []string `yaml:"requiredNames"`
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
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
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
			corpusResults := map[AssertionID]AssertionResult{
				AssertionCorpusIngest:             ResultPass,
				AssertionCorpusNoUnclassifiedKind: ResultPass,
				AssertionCorpusCoverage:           ResultPass,
			}
			canaryIngest := map[string]AssertionResult{"A": ResultPass, "B": ResultPass}
			canaryUnknown := map[string]AssertionResult{"A": ResultPass, "B": ResultPass}
			for _, issue := range verdict.Issues {
				switch issue.PrimaryAssertion {
				case AssertionCorpusCoverage, AssertionCorpusIngest, AssertionCorpusNoUnclassifiedKind:
					corpusResults[issue.PrimaryAssertion] = ResultFail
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
				for id := range corpusResults {
					corpusResults[id] = ResultPass
				}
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
				{ID: AssertionCorpusIngest, Jobs: map[string]AssertionResult{"corpus": corpusResults[AssertionCorpusIngest]}},
				{ID: AssertionCorpusNoUnclassifiedKind, Jobs: map[string]AssertionResult{"corpus": corpusResults[AssertionCorpusNoUnclassifiedKind]}},
				{ID: AssertionCorpusCoverage, Jobs: map[string]AssertionResult{"corpus": corpusResults[AssertionCorpusCoverage]}},
				{ID: AssertionCanaryIngest, Jobs: canaryIngest},
				{ID: AssertionCanaryNoUnclassifiedKind, Jobs: canaryUnknown},
			}
			for i := range verdict.Assertions {
				assertion := &verdict.Assertions[i]
				failed := false
				for _, result := range assertion.Jobs {
					if result == ResultFail {
						failed = true
					}
				}
				if !failed {
					continue
				}
				switch assertion.ID {
				case AssertionCorpusCoverage:
					assertion.Detail = &AssertionDetail{Keys: []string{"retained-format-1/content_block/image"}}
				case AssertionCorpusIngest:
					assertion.Detail = &AssertionDetail{Fixture: "claude-code/corpus", Error: "ingest rejected the fixture"}
				case AssertionCorpusNoUnclassifiedKind:
					assertion.Detail = &AssertionDetail{Kinds: []UnclassifiedKind{{Context: "retained-format-1", Namespace: "record", Kind: "future-record"}}}
				case AssertionCanaryNoUnclassifiedKind:
					assertion.Detail = &AssertionDetail{Kinds: []UnclassifiedKind{{Context: "retained-format-1", Namespace: "record", Kind: "future-kind"}}}
				case AssertionCanaryIngest:
					assertion.Detail = &AssertionDetail{Error: "canary transcript malformed"}
				}
			}
			if verdict.Outcome == RunDrift {
				verdict.Reason = string(verdict.Issues[0].PrimaryAssertion) + " passes in A and fails in B; corpus and every control assertion passed"
			}
			if verdict.Outcome == RunDefect && len(verdict.Issues) > 0 {
				primary := verdict.Issues[len(verdict.Issues)-1].PrimaryAssertion
				switch primary {
				case AssertionCorpusCoverage:
					verdict.Reason = "corpus.coverage failed (missing retained-format-1/content_block/image); A complete, B complete, corpus complete"
				case AssertionCorpusNoUnclassifiedKind:
					verdict.Reason = "corpus.no-unclassified-kind failed (unclassified record/future-record); A complete, B complete, corpus complete"
				case AssertionCanaryNoUnclassifiedKind:
					verdict.Reason = "canary.no-unclassified-kind fails in A and pass in B; corpus and every other assertion passed"
				default:
					verdict.Reason = string(primary) + " failed; A complete, B complete, corpus complete"
				}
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
				RegistryPath:   "internal/harnesscheck/registry.yaml",
				RunURL:         "https://example.test/run/1",
				UpstreamByHarn: map[string]string{harness: "upstream release notes"},
				Now:            func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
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
				wantTitle, err := IssueTitle(verdict, IssueClass(class))
				if err != nil {
					t.Fatal(err)
				}
				if issue.Title != wantTitle {
					t.Fatalf("issue title = %q, want %q", issue.Title, wantTitle)
				}
				primary := primaryAssertionFor(verdict, IssueClass(class))
				if !strings.Contains(issue.Body, "`"+string(primary)+"`") {
					t.Fatalf("issue body lacks primary assertion %s:\n%s", primary, issue.Body)
				}
				if len(issue.Body) == 0 || strings.Contains(issue.Body, "@") {
					t.Fatalf("issue body is empty or carries a ping:\n%s", issue.Body)
				}
				for _, fragment := range []string{
					"## What failed", "Why this class: " + classReason(IssueClass(class), primary), "## Assertions", "## Evidence identity", "## Expected versus observed", "## Jobs", "## Reproduce locally",
					"verdict schema: `harness-drift-verdict/1`", "run id: `run-test`", "version under test: `2.2.0`", "control version: `2.1.47`",
					"corpus digest: `sha256:test`", "adapter version: 6", "indexer version: 31", "redaction version: `3.2.1`", "image digest: `sha256:image`",
					"Run: https://example.test/run/1", "## Upstream signal", "upstream release notes",
					"- `corpus`: complete", "- `A`: complete", "- `B`: complete",
					"harness-test check --harness '" + harness + "' --version '2.2.0'",
				} {
					if !strings.Contains(issue.Body, fragment) {
						t.Fatalf("issue body lacks %q:\n%s", fragment, issue.Body)
					}
				}
				for _, assertion := range verdict.Assertions {
					if assertion.ID != primary || assertion.Detail == nil {
						continue
					}
					if len(assertion.Detail.Kinds) > 0 && !strings.Contains(issue.Body, assertion.Detail.Kinds[0].Kind) {
						t.Fatalf("issue body does not name unclassified kind %s:\n%s", assertion.Detail.Kinds[0].Kind, issue.Body)
					}
					if len(assertion.Detail.Keys) > 0 && !strings.Contains(issue.Body, assertion.Detail.Keys[0]) {
						t.Fatalf("issue body does not name missing key %s:\n%s", assertion.Detail.Keys[0], issue.Body)
					}
					if assertion.Detail.Fixture != "" && !strings.Contains(issue.Body, assertion.Detail.Fixture) {
						t.Fatalf("issue body does not name fixture %s:\n%s", assertion.Detail.Fixture, issue.Body)
					}
					if assertion.Detail.Error != "" && !strings.Contains(issue.Body, assertion.Detail.Error) {
						t.Fatalf("issue body does not carry detail error %q:\n%s", assertion.Detail.Error, issue.Body)
					}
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
			for _, comment := range client.commentedIssue {
				if strings.TrimSpace(comment.Body) == "" {
					t.Fatalf("empty comment posted to issue #%d", comment.Number)
				}
			}
			if verdict.Outcome == RunPassed {
				expectedNumbers := map[int]bool{}
				for _, issue := range row.OpenIssues {
					expectedNumbers[issue.Number] = true
				}
				for _, comment := range client.commentedIssue {
					if !expectedNumbers[comment.Number] {
						t.Fatalf("comment posted to unexpected issue #%d", comment.Number)
					}
					if !strings.Contains(comment.Body, "Passing verdict for `claude-code 2.2.0`") || !strings.Contains(comment.Body, "https://example.test/run/1") {
						t.Fatalf("closing comment = %q", comment.Body)
					}
				}
				for _, number := range client.closedIssues {
					if !expectedNumbers[number] {
						t.Fatalf("closed unexpected issue #%d", number)
					}
				}
				if len(client.closedIssues) != len(expectedNumbers) {
					t.Fatalf("closed issues = %v, want %v", client.closedIssues, expectedNumbers)
				}
			}
			if row.Name == "repeat-drift-comments-existing-issue" {
				if len(client.commentedIssue) != 1 || client.commentedIssue[0].Number != 40 || !strings.Contains(client.commentedIssue[0].Body, "canary.no-unclassified-kind") {
					t.Fatalf("repeat drift comment = %+v", client.commentedIssue)
				}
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
			if verdict.Outcome != RunPassed {
				if len(client.branchWrites) != 0 || len(client.createdPRs) != 0 || len(client.updatedPRs) != 0 || len(client.commentedPRs) != 0 {
					t.Fatalf("non-passing run wrote PR state: branches=%d creates=%d updates=%d comments=%d", len(client.branchWrites), len(client.createdPRs), len(client.updatedPRs), len(client.commentedPRs))
				}
			}
			if outcome.BumpPRAction == BumpActionCreated {
				if len(client.createdPRs) != 1 {
					t.Fatalf("created PR payloads = %d, want 1", len(client.createdPRs))
				}
				created := client.createdPRs[0]
				if created.Number <= 0 || created.Number != outcome.BumpPRNumber {
					t.Fatalf("created PR number = %d, outcome = %d", created.Number, outcome.BumpPRNumber)
				}
				if len(client.branchWrites) != 2 {
					t.Fatalf("created bump branch writes = %d, want creation write plus pull_request-number write", len(client.branchWrites))
				}
				if created.Title != BumpTitle(verdict) {
					t.Fatalf("bump title = %q, want %q", created.Title, BumpTitle(verdict))
				}
				for _, fragment := range []string{
					"version under test: `2.2.0`", "corpus digest: `sha256:test`", "adapter version: 6",
					"indexer version: 31", "redaction version: `3.2.1`", "image digest: `sha256:image`",
					"https://example.test/run/1", "harness-test check --harness '" + harness + "' --version '2.2.0'",
				} {
					if !strings.Contains(created.Body, fragment) {
						t.Fatalf("bump body lacks %q:\n%s", fragment, created.Body)
					}
				}
				if created.Branch != BumpBranch(harness) {
					t.Fatalf("bump branch = %q, want %q", created.Branch, BumpBranch(harness))
				}
			}
			if outcome.BumpPRAction == BumpActionUpdated {
				if len(client.updatedPRs) != 1 {
					t.Fatalf("updated PR payloads = %d, want 1", len(client.updatedPRs))
				}
				updated := client.updatedPRs[0]
				if updated.Title != BumpTitle(verdict) || !strings.Contains(updated.Body, "2.2.0") {
					t.Fatalf("updated PR payload = %+v", updated)
				}
				if expect.BumpPR > 0 && updated.Number != expect.BumpPR {
					t.Fatalf("updated PR number = %d, want %d", updated.Number, expect.BumpPR)
				}
				if len(client.commentedPRs) != 1 || client.commentedPRs[0].Number != updated.Number || !strings.Contains(client.commentedPRs[0].Body, "2.2.0") || !strings.Contains(client.commentedPRs[0].Body, "https://example.test/run/1") {
					t.Fatalf("updated PR comment = %+v", client.commentedPRs)
				}
				if len(client.branchWrites) != 1 {
					t.Fatalf("updated bump branch writes = %d, want 1", len(client.branchWrites))
				}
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
			if expect.DefaultBranchUnchanged && !reflect.DeepEqual(client.registry, baseRegistryBytes) {
				t.Fatal("reporter wrote the default branch")
			}
			if expect.NewVersion != "" {
				if len(client.branchWrites) == 0 {
					t.Fatal("no bump branch write recorded")
				}
				final := client.branchWrites[len(client.branchWrites)-1]
				if len(final.Files) != 1 {
					t.Fatalf("bump branch changed %d files, want only the registry", len(final.Files))
				}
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
					if record.Evidence.AdapterVersion != verdict.Adapter.AdapterVersion || record.Evidence.IndexerVersion != verdict.Adapter.IndexerVersion || record.Evidence.RedactionVersion != verdict.Redaction.Version {
						t.Fatalf("evidence revisions = %+v", record.Evidence)
					}
					if record.Evidence.VerdictAt != "2026-12-20T12:00:00Z" {
						t.Fatalf("evidence verdict_at = %q", record.Evidence.VerdictAt)
					}
					baseRecord := baseRegistry.Harnesses[harness]
					if record.MinimumSupported != baseRecord.MinimumSupported || !reflect.DeepEqual(record.ReleaseSource, baseRecord.ReleaseSource) {
						t.Fatalf("bump changed fields outside validated_through/evidence: %+v", record)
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

func reporterTestVerdict(control, underTest string) Verdict {
	return Verdict{
		Schema:    VerdictSchema,
		RunID:     "run-guard",
		Harness:   harnessClaudeCode,
		UnderTest: VersionIdentity{Version: underTest},
		Control:   VersionIdentity{Version: control},
		Corpus:    CorpusIdentity{Digest: "sha256:test", Fixtures: 1, ObservedKeys: 62},
		Adapter:   AdapterIdentity{AdapterVersion: 6, IndexerVersion: 31},
		Redaction: RedactionIdentity{Version: "3.2.1"},
		Image:     ImageIdentity{Digest: "sha256:image"},
		Outcome:   RunPassed,
		Jobs: map[string]JobRecord{
			string(JobCorpus):    {Status: JobStatusComplete},
			string(JobControl):   {Status: JobStatusComplete},
			string(JobUnderTest): {Status: JobStatusComplete},
		},
		Assertions: []Assertion{
			{ID: AssertionCorpusIngest, Jobs: map[string]AssertionResult{"corpus": ResultPass}},
			{ID: AssertionCorpusNoUnclassifiedKind, Jobs: map[string]AssertionResult{"corpus": ResultPass}},
			{ID: AssertionCorpusCoverage, Jobs: map[string]AssertionResult{"corpus": ResultPass}},
			{ID: AssertionCanaryIngest, Jobs: map[string]AssertionResult{"A": ResultPass, "B": ResultPass}},
			{ID: AssertionCanaryNoUnclassifiedKind, Jobs: map[string]AssertionResult{"A": ResultPass, "B": ResultPass}},
		},
	}
}

func TestReporterSkipsCorpusOnlyPassedVerdict(t *testing.T) {
	t.Parallel()
	verdict := reporterTestVerdict("2.1.47", "2.2.0")
	verdict.Jobs = map[string]JobRecord{string(JobCorpus): {Status: JobStatusComplete}}
	verdict.Assertions = []Assertion{
		{ID: AssertionCorpusIngest, Jobs: map[string]AssertionResult{"corpus": ResultPass}},
		{ID: AssertionCorpusNoUnclassifiedKind, Jobs: map[string]AssertionResult{"corpus": ResultPass}},
		{ID: AssertionCorpusCoverage, Jobs: map[string]AssertionResult{"corpus": ResultPass}},
	}
	registry, err := LoadRegistry(DefaultFS)
	if err != nil {
		t.Fatal(err)
	}
	base, _ := registry.Marshal()
	client := newFakeReportClient(t, harnessClaudeCode, base, nil, false, 0)
	outcome, err := ReportVerdict(context.Background(), verdict, client, ReportOptions{RegistryPath: "internal/harnesscheck/registry.yaml", RunURL: "https://example.test/run/1"})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.BumpPRAction != BumpActionNone || outcome.RegistryChanged || len(client.branchWrites) != 0 || outcome.Skipped == "" {
		t.Fatalf("corpus-only passed verdict bumped: %+v", outcome)
	}
}

func TestReporterRefusesStaleAndDowngradeVerdict(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(reporterGuardCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name          string `yaml:"name"`
			Control       string `yaml:"control"`
			UnderTest     string `yaml:"under_test"`
			ExpectedError string `yaml:"expected_error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
		t.Fatal(err)
	}
	registry, err := LoadRegistry(DefaultFS)
	if err != nil {
		t.Fatal(err)
	}
	base, _ := registry.Marshal()
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			client := newFakeReportClient(t, harnessClaudeCode, base, nil, false, 0)
			_, err := ReportVerdict(context.Background(), reporterTestVerdict(row.Control, row.UnderTest), client, ReportOptions{RegistryPath: "internal/harnesscheck/registry.yaml", RunURL: "https://example.test/run/1"})
			if err == nil || !strings.Contains(err.Error(), row.ExpectedError) {
				t.Fatalf("error = %v, want containing %q", err, row.ExpectedError)
			}
			if len(client.branchWrites) != 0 || len(client.createdPRs) != 0 {
				t.Fatal("refused verdict wrote a branch or PR")
			}
		})
	}
}
