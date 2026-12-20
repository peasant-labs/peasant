package harnesscheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// VerdictSchema is the stable schema tag carried in every run record.
const VerdictSchema = "harness-drift-verdict/1"

// VersionIdentity names one resolved harness release.
type VersionIdentity struct {
	Version      string `json:"version"`
	ResolvedFrom string `json:"resolved_from,omitempty"`
	ResolvedAt   string `json:"resolved_at,omitempty"`
}

// CorpusIdentity records the corpus content identity a run covered.
type CorpusIdentity struct {
	Digest       string `json:"digest"`
	Fixtures     int    `json:"fixtures"`
	ObservedKeys int    `json:"observed_keys"`
}

// AdapterIdentity records the build that produced the verdict.
type AdapterIdentity struct {
	AdapterVersion int `json:"adapter_version"`
	IndexerVersion int `json:"indexer_version"`
}

// RedactionIdentity records the redaction rule-set version.
type RedactionIdentity struct {
	Version string `json:"version"`
}

// ImageIdentity records the one image the corpus and both canary jobs shared.
type ImageIdentity struct {
	Digest string `json:"digest"`
}

// JobRecord records one lane job's completion state.
type JobRecord struct {
	Status   JobStatus `json:"status"`
	Reason   string    `json:"reason,omitempty"`
	Features []string  `json:"features,omitempty"`
}

// UnclassifiedKind names one kind the declarations do not classify.
type UnclassifiedKind struct {
	Context   string `json:"context,omitempty"`
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
}

// AssertionDetail carries failure evidence; it is never used to derive the
// outcome.
type AssertionDetail struct {
	Keys    []string           `json:"keys,omitempty"`
	Kinds   []UnclassifiedKind `json:"kinds,omitempty"`
	Fixture string             `json:"fixture,omitempty"`
	Session string             `json:"session,omitempty"`
	Error   string             `json:"error,omitempty"`
}

// Assertion is one named check with a result per job it names.
type Assertion struct {
	ID     AssertionID                `json:"id"`
	Jobs   map[string]AssertionResult `json:"jobs"`
	Detail *AssertionDetail           `json:"detail,omitempty"`
}

// IssueRef is one filing payload reference projected from completed
// assertions. It is the only filing authority.
type IssueRef struct {
	Class            IssueClass  `json:"class"`
	PrimaryAssertion AssertionID `json:"primary_assertion"`
}

// Verdict is the run record: every assertion result, the evidence identity,
// the projected issues and the derived run name.
type Verdict struct {
	Schema     string               `json:"schema"`
	RunID      string               `json:"run_id"`
	Harness    string               `json:"harness"`
	UnderTest  VersionIdentity      `json:"under_test"`
	Control    VersionIdentity      `json:"control"`
	Corpus     CorpusIdentity       `json:"corpus"`
	Adapter    AdapterIdentity      `json:"adapter"`
	Redaction  RedactionIdentity    `json:"redaction"`
	Image      ImageIdentity        `json:"image"`
	Jobs       map[string]JobRecord `json:"jobs"`
	Assertions []Assertion          `json:"assertions"`
	Outcome    RunName              `json:"outcome"`
	Issues     []IssueRef           `json:"issues"`
	Reason     string               `json:"reason"`
}

// VerdictInput is everything a lane observed; BuildVerdict is the pure
// projection from this input to the verdict.
type VerdictInput struct {
	Schema     string
	RunID      string
	Harness    string
	UnderTest  VersionIdentity
	Control    VersionIdentity
	Corpus     CorpusIdentity
	Adapter    AdapterIdentity
	Redaction  RedactionIdentity
	Image      ImageIdentity
	Jobs       map[string]JobRecord
	Assertions []Assertion
	Required   []JobName
}

// BuildVerdict normalizes assertion results against job completion and
// projects issues and the run name. It has no side effects.
func BuildVerdict(in VerdictInput) (Verdict, error) {
	if strings.TrimSpace(in.Harness) == "" {
		return Verdict{}, fmt.Errorf("verdict: harness is required")
	}
	if in.Schema == "" {
		in.Schema = VerdictSchema
	}
	if len(in.Required) == 0 {
		return Verdict{}, fmt.Errorf("verdict: required jobs are required")
	}
	jobs := make(map[string]JobRecord, len(in.Jobs))
	for name, record := range in.Jobs {
		jobs[name] = record
	}
	for _, job := range in.Required {
		if _, ok := jobs[string(job)]; !ok {
			jobs[string(job)] = JobRecord{Status: JobStatusNoResult, Reason: "job produced no result"}
		}
	}
	for name, record := range jobs {
		if record.Status == "" {
			record.Status = JobStatusNoResult
			if record.Reason == "" {
				record.Reason = "job produced no result"
			}
		}
		if _, err := ParseJobStatus(string(record.Status)); err != nil {
			return Verdict{}, fmt.Errorf("verdict: job %s: %w", name, err)
		}
		jobs[name] = record
	}

	byID := make(map[AssertionID]Assertion)
	for _, raw := range in.Assertions {
		if !slices.Contains(AssertionIDs, raw.ID) {
			return Verdict{}, fmt.Errorf("verdict: unknown assertion %q", raw.ID)
		}
		if _, dup := byID[raw.ID]; dup {
			return Verdict{}, fmt.Errorf("verdict: assertion %q appears more than once", raw.ID)
		}
		normalized, err := normalizeAssertion(raw, jobs)
		if err != nil {
			return Verdict{}, err
		}
		byID[raw.ID] = normalized
	}
	assertions := make([]Assertion, 0, len(byID))
	for _, id := range AssertionIDs {
		if assertion, ok := byID[id]; ok {
			assertions = append(assertions, assertion)
		}
	}

	issues, reason := projectIssues(assertions, jobs)
	outcome := deriveOutcome(issues, jobs, in.Required)
	if outcome == RunInfrastructure && strings.TrimSpace(reason) == "" {
		reason = "no completed assertion failed and a required job produced no result: " + jobsSummary(jobs)
	}
	if outcome != RunPassed && strings.TrimSpace(reason) == "" {
		return Verdict{}, fmt.Errorf("verdict: non-passing run name %q with an empty reason is invalid", outcome)
	}
	return Verdict{
		Schema:     in.Schema,
		RunID:      in.RunID,
		Harness:    in.Harness,
		UnderTest:  in.UnderTest,
		Control:    in.Control,
		Corpus:     in.Corpus,
		Adapter:    in.Adapter,
		Redaction:  in.Redaction,
		Image:      in.Image,
		Jobs:       jobs,
		Assertions: assertions,
		Outcome:    outcome,
		Issues:     issues,
		Reason:     reason,
	}, nil
}

func normalizeAssertion(raw Assertion, jobs map[string]JobRecord) (Assertion, error) {
	wantJobs := []string{string(JobCorpus)}
	if raw.ID.IsCanary() {
		wantJobs = []string{string(JobControl), string(JobUnderTest)}
	}
	normalized := Assertion{ID: raw.ID, Jobs: make(map[string]AssertionResult, len(wantJobs)), Detail: raw.Detail}
	for name := range raw.Jobs {
		if !slices.Contains(wantJobs, name) {
			return Assertion{}, fmt.Errorf("verdict: assertion %q names unexpected job %q", raw.ID, name)
		}
	}
	for _, name := range wantJobs {
		rawResult, present := raw.Jobs[name]
		result := rawResult
		if !present || result == "" {
			result = ResultNotRun
		}
		if _, err := ParseAssertionResult(string(result)); err != nil {
			return Assertion{}, fmt.Errorf("verdict: assertion %q job %s: %w", raw.ID, name, err)
		}
		record, known := jobs[name]
		if !known || record.Status != JobStatusComplete {
			result = ResultNotRun
		} else if present && rawResult == ResultNotRun {
			return Assertion{}, fmt.Errorf("verdict: assertion %q job %s is not_run while the job is complete", raw.ID, name)
		}
		normalized.Jobs[name] = result
	}
	return normalized, nil
}

func completionOf(assertion Assertion) (completed bool, pass bool, controlResult, testResult AssertionResult) {
	names := []string{string(JobCorpus)}
	if assertion.ID.IsCanary() {
		names = []string{string(JobControl), string(JobUnderTest)}
	}
	for _, name := range names {
		if assertion.Jobs[name] == ResultNotRun {
			return false, false, ResultNotRun, ResultNotRun
		}
	}
	if assertion.ID.IsCorpus() {
		pass = assertion.Jobs[string(JobCorpus)] == ResultPass
		return true, pass, ResultNotRun, ResultNotRun
	}
	controlResult = assertion.Jobs[string(JobControl)]
	testResult = assertion.Jobs[string(JobUnderTest)]
	return true, controlResult == ResultPass && testResult == ResultPass, controlResult, testResult
}

func projectIssues(assertions []Assertion, jobs map[string]JobRecord) ([]IssueRef, string) {
	var defectPrimary, driftPrimary AssertionID
	var defectSummary, driftDetail string
	for _, assertion := range assertions {
		completed, pass, controlResult, testResult := completionOf(assertion)
		if !completed {
			continue
		}
		if assertion.ID.IsCorpus() {
			if !pass && defectPrimary == "" {
				defectPrimary = assertion.ID
				defectSummary = corpusFailureSummary(assertion)
			}
			continue
		}
		switch {
		case controlResult == ResultPass && testResult == ResultFail:
			if driftPrimary == "" {
				driftPrimary = assertion.ID
				driftDetail = assertionDetailText(assertion.Detail)
			}
		case controlResult == ResultFail || testResult == ResultFail:
			if defectPrimary == "" {
				defectPrimary = assertion.ID
				defectSummary = canaryFailureSummary(assertion, testResult)
			}
		}
	}
	var issues []IssueRef
	if driftPrimary != "" {
		issues = append(issues, IssueRef{Class: ClassDrift, PrimaryAssertion: driftPrimary})
	}
	if defectPrimary != "" {
		issues = append(issues, IssueRef{Class: ClassDefect, PrimaryAssertion: defectPrimary})
	}
	if len(issues) == 0 {
		return nil, ""
	}
	if defectPrimary != "" {
		parts := []string{defectSummary}
		if driftPrimary != "" {
			parts = append(parts, fmt.Sprintf("drift: %s passes in A and fails in B", driftPrimary))
		}
		return issues, strings.Join(parts, "; ") + "; " + jobsSummary(jobs)
	}
	summary := fmt.Sprintf("%s passes in A and fails in B", driftPrimary)
	if driftDetail != "" {
		summary += " (" + driftDetail + ")"
	}
	return issues, summary + "; corpus and every control assertion passed"
}

func corpusFailureSummary(assertion Assertion) string {
	summary := fmt.Sprintf("%s failed", assertion.ID)
	if detail := assertionDetailText(assertion.Detail); detail != "" {
		summary += " (" + detail + ")"
	}
	return summary
}

func canaryFailureSummary(assertion Assertion, test AssertionResult) string {
	summary := fmt.Sprintf("%s fails in A and %s in B", assertion.ID, test)
	if detail := assertionDetailText(assertion.Detail); detail != "" {
		summary += " (" + detail + ")"
	}
	return summary
}

func assertionDetailText(detail *AssertionDetail) string {
	if detail == nil {
		return ""
	}
	if len(detail.Keys) > 0 {
		return "missing " + strings.Join(detail.Keys, ", ")
	}
	if len(detail.Kinds) > 0 {
		names := make([]string, 0, len(detail.Kinds))
		for _, kind := range detail.Kinds {
			name := kind.Kind
			if kind.Namespace != "" {
				name = kind.Namespace + "/" + name
			}
			names = append(names, name)
		}
		return "unclassified " + strings.Join(names, ", ")
	}
	if detail.Fixture != "" && detail.Error != "" {
		return "fixture " + detail.Fixture + ": " + detail.Error
	}
	if detail.Fixture != "" {
		return "fixture " + detail.Fixture
	}
	if detail.Error != "" {
		return detail.Error
	}
	return ""
}

func jobsSummary(jobs map[string]JobRecord) string {
	names := make([]string, 0, len(jobs))
	for name := range jobs {
		names = append(names, name)
	}
	slices.Sort(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		record := jobs[name]
		text := name + " " + string(record.Status)
		if record.Reason != "" && record.Status != JobStatusComplete {
			text += " (" + record.Reason + ")"
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		return "no job reported"
	}
	return strings.Join(parts, ", ")
}

func deriveOutcome(issues []IssueRef, jobs map[string]JobRecord, required []JobName) RunName {
	hasDrift, hasDefect := false, false
	for _, issue := range issues {
		switch issue.Class {
		case ClassDrift:
			hasDrift = true
		case ClassDefect:
			hasDefect = true
		}
	}
	if hasDefect {
		return RunDefect
	}
	if hasDrift {
		return RunDrift
	}
	for _, job := range required {
		if jobs[string(job)].Status != JobStatusComplete {
			return RunInfrastructure
		}
	}
	return RunPassed
}

// IssueTitle renders the issue title for one finding class.
func IssueTitle(v Verdict, class IssueClass) (string, error) {
	primary := primaryAssertionFor(v, class)
	if primary == "" {
		return "", fmt.Errorf("verdict for %s has no %s issue", v.Harness, class)
	}
	switch class {
	case ClassDrift:
		return fmt.Sprintf("harness drift: %s %s — %s", v.Harness, v.UnderTest.Version, primary), nil
	case ClassDefect:
		return fmt.Sprintf("harness defect: %s — %s", v.Harness, primary), nil
	default:
		return "", fmt.Errorf("unknown issue class %q", class)
	}
}

// IssueLabels returns the class label and the per-harness label.
func IssueLabels(harness string, class IssueClass) []string {
	if class == ClassDrift {
		return []string{LabelDrift, HarnessLabel(harness)}
	}
	return []string{LabelDefect, HarnessLabel(harness)}
}

// primaryAssertionFor returns the primary assertion id for one class.
func primaryAssertionFor(v Verdict, class IssueClass) AssertionID {
	for _, issue := range v.Issues {
		if issue.Class == class {
			return issue.PrimaryAssertion
		}
	}
	return ""
}

// BumpTitle is the bump pull request title.
func BumpTitle(v Verdict) string {
	return fmt.Sprintf("harness: validate %s %s", v.Harness, v.UnderTest.Version)
}

// LocalReproduceCommand is the command a developer runs to reproduce a lane
// locally.
func LocalReproduceCommand(v Verdict) string {
	return fmt.Sprintf("harness-test check --harness %s --version %s", shellQuote(v.Harness), shellQuote(v.UnderTest.Version))
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// IssueBody renders the issue body for one class. The body names the other
// class when both filed and always carries every canary pass/fail row.
func IssueBody(v Verdict, class IssueClass, upstream string, runURL string) string {
	var b strings.Builder
	primary := primaryAssertionFor(v, class)
	fmt.Fprintf(&b, "## What failed\n\n")
	fmt.Fprintf(&b, "Harness `%s` release `%s` (control `%s`) filed a **%s** finding with primary assertion `%s`.\n\n", v.Harness, v.UnderTest.Version, v.Control.Version, class, primary)
	if len(v.Issues) > 1 {
		for _, other := range v.Issues {
			if other.Class != class {
				fmt.Fprintf(&b, "This run also filed a **%s** issue (primary assertion `%s`); neither class hides the other.\n\n", other.Class, other.PrimaryAssertion)
			}
		}
	}
	fmt.Fprintf(&b, "Why this class: %s.\n\n", classReason(class, primary))
	fmt.Fprintf(&b, "## Reason\n\n%s\n\n", v.Reason)

	fmt.Fprintf(&b, "## Assertions\n\n")
	fmt.Fprintf(&b, "| assertion | corpus | A (control) | B (under test) | detail |\n|---|---|---|---|---|\n")
	for _, assertion := range v.Assertions {
		corpus := "-"
		control := "-"
		test := "-"
		if assertion.ID.IsCorpus() {
			corpus = string(assertion.Jobs[string(JobCorpus)])
		} else {
			control = string(assertion.Jobs[string(JobControl)])
			test = string(assertion.Jobs[string(JobUnderTest)])
		}
		detail := assertionDetailText(assertion.Detail)
		if detail == "" {
			detail = "-"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", assertion.ID, corpus, control, test, detail)
	}
	fmt.Fprintf(&b, "\n")
	if class == ClassDefect && hasDriftRow(v) {
		fmt.Fprintf(&b, "## Canary pass/fail row\n\n")
		fmt.Fprintf(&b, "A different canary assertion passed in A and failed in B, which is drift in the same run:\n\n")
		for _, assertion := range v.Assertions {
			completed, _, control, test := completionOf(assertion)
			if completed && control == ResultPass && test == ResultFail {
				fmt.Fprintf(&b, "- `%s` passes in A, fails in B%s\n", assertion.ID, detailSuffix(assertion.Detail))
			}
		}
		fmt.Fprintf(&b, "\n")
	}

	fmt.Fprintf(&b, "## Jobs\n\n")
	for _, name := range []string{string(JobCorpus), string(JobControl), string(JobUnderTest)} {
		record, ok := v.Jobs[name]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "- `%s`: %s", name, record.Status)
		if record.Reason != "" {
			fmt.Fprintf(&b, " — %s", record.Reason)
		}
		if len(record.Features) > 0 {
			fmt.Fprintf(&b, " (features: %s)", strings.Join(record.Features, ", "))
		}
		fmt.Fprintf(&b, "\n")
	}
	fmt.Fprintf(&b, "\n## Evidence identity\n\n")
	fmt.Fprintf(&b, "- verdict schema: `%s`\n- run id: `%s`\n- version under test: `%s`", v.Schema, v.RunID, v.UnderTest.Version)
	if v.UnderTest.ResolvedFrom != "" {
		fmt.Fprintf(&b, " (resolved from %s)", v.UnderTest.ResolvedFrom)
	}
	fmt.Fprintf(&b, "\n- control version: `%s`\n- corpus digest: `%s` (%d fixtures, %d observed keys)\n- adapter version: %d\n- indexer version: %d\n- redaction version: `%s`\n- image digest: `%s`\n\n",
		v.Control.Version, v.Corpus.Digest, v.Corpus.Fixtures, v.Corpus.ObservedKeys, v.Adapter.AdapterVersion, v.Adapter.IndexerVersion, v.Redaction.Version, v.Image.Digest)

	fmt.Fprintf(&b, "## Expected versus observed\n\n")
	fmt.Fprintf(&b, "- expected: every corpus session ingests, no unclassified kind appears, and every represented key is covered; each canary job completes its declared features and both jobs agree.\n")
	fmt.Fprintf(&b, "- observed: run name `%s`; %s.\n\n", v.Outcome, v.Reason)

	if strings.TrimSpace(upstream) != "" {
		fmt.Fprintf(&b, "## Upstream signal\n\n%s\n\n", upstream)
	}
	fmt.Fprintf(&b, "## Reproduce locally\n\n```sh\n%s\n```\n\n", LocalReproduceCommand(v))
	if strings.TrimSpace(runURL) != "" {
		fmt.Fprintf(&b, "Run: %s\n", runURL)
	}
	return b.String()
}

func classReason(class IssueClass, primary AssertionID) string {
	if class == ClassDrift {
		return fmt.Sprintf("`%s` passed in control job A and failed in test job B; the only difference between the jobs is the installed release", primary)
	}
	if strings.HasPrefix(string(primary), "corpus.") {
		return fmt.Sprintf("`%s` is a corpus assertion: the corpus input is identical in every run, so a failure is a defect in the adapter or corpus, never attributable to the release under test", primary)
	}
	return fmt.Sprintf("`%s` failed in the control job or in both jobs: the pinned release's own output did not pass, so the release under test is not the sole difference", primary)
}

func hasDriftRow(v Verdict) bool {
	for _, assertion := range v.Assertions {
		completed, _, control, test := completionOf(assertion)
		canary := assertion.ID.IsCanary()
		driftRow := control == ResultPass && test == ResultFail
		if completed && canary && driftRow {
			return true
		}
	}
	return false
}

func detailSuffix(detail *AssertionDetail) string {
	if text := assertionDetailText(detail); text != "" {
		return " (" + text + ")"
	}
	return ""
}

// BumpPRBody renders the bump pull request body: the verdict identity block,
// the corpus digest, the adapter and redaction revisions, the image digest,
// the run link and the local reproduce command.
func BumpPRBody(v Verdict, runURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Automated validation bump for `%s` to `%s`.\n\n", v.Harness, v.UnderTest.Version)
	fmt.Fprintf(&b, "This pull request changes only the registry record's `validated_through` and `evidence`. A person reviews and merges it.\n\n")
	fmt.Fprintf(&b, "## Verdict\n\n")
	fmt.Fprintf(&b, "- schema: `%s`\n- run id: `%s`\n- harness: `%s`\n- version under test: `%s`", v.Schema, v.RunID, v.Harness, v.UnderTest.Version)
	if v.UnderTest.ResolvedFrom != "" {
		fmt.Fprintf(&b, " (resolved from %s)", v.UnderTest.ResolvedFrom)
	}
	fmt.Fprintf(&b, "\n- control version: `%s`\n- corpus digest: `%s` (%d fixtures, %d observed keys)\n- adapter version: %d\n- indexer version: %d\n- redaction version: `%s`\n- image digest: `%s`\n- outcome: `%s`\n\n",
		v.Control.Version, v.Corpus.Digest, v.Corpus.Fixtures, v.Corpus.ObservedKeys, v.Adapter.AdapterVersion, v.Adapter.IndexerVersion, v.Redaction.Version, v.Image.Digest, v.Outcome)
	if strings.TrimSpace(runURL) != "" {
		fmt.Fprintf(&b, "Run: %s\n\n", runURL)
	}
	fmt.Fprintf(&b, "## Reproduce\n\n```sh\n%s\n```\n", LocalReproduceCommand(v))
	return b.String()
}

// ValidateVerdict checks one verdict artifact against the closed sets and the
// derived run-name invariant before any reporter action reads it.
func ValidateVerdict(v Verdict) error {
	if v.Schema != VerdictSchema {
		return fmt.Errorf("verdict: schema %q is not %q", v.Schema, VerdictSchema)
	}
	if !slices.Contains(allSupportedHarnesses(), v.Harness) {
		return fmt.Errorf("verdict: harness %q is not supported by this check", v.Harness)
	}
	if strings.TrimSpace(v.UnderTest.Version) == "" {
		return fmt.Errorf("verdict: under_test.version is required")
	}
	if err := ValidateReleaseVersion(v.UnderTest.Version); err != nil {
		return fmt.Errorf("verdict: under_test: %w", err)
	}
	if v.Control.Version != "" {
		if err := ValidateReleaseVersion(v.Control.Version); err != nil {
			return fmt.Errorf("verdict: control: %w", err)
		}
	}
	switch v.Outcome {
	case RunPassed, RunDrift, RunDefect, RunInfrastructure:
	default:
		return fmt.Errorf("verdict: outcome %q is not passed, drift, defect or infrastructure", v.Outcome)
	}
	if v.Outcome != RunPassed && strings.TrimSpace(v.Reason) == "" {
		return fmt.Errorf("verdict: non-passing run name %q has an empty reason", v.Outcome)
	}
	allowedJobs := []string{string(JobCorpus), string(JobControl), string(JobUnderTest)}
	for name, record := range v.Jobs {
		if !slices.Contains(allowedJobs, name) {
			return fmt.Errorf("verdict: unknown job %q", name)
		}
		if _, err := ParseJobStatus(string(record.Status)); err != nil {
			return fmt.Errorf("verdict: job %s: %w", name, err)
		}
	}
	if _, ok := v.Jobs[string(JobCorpus)]; !ok {
		return fmt.Errorf("verdict: corpus job result is missing")
	}
	fullJobs := false
	for _, name := range []string{string(JobControl), string(JobUnderTest)} {
		if _, ok := v.Jobs[name]; ok {
			fullJobs = true
		}
	}
	if fullJobs {
		for _, name := range []string{string(JobControl), string(JobUnderTest)} {
			if _, ok := v.Jobs[name]; !ok {
				return fmt.Errorf("verdict: job %s is missing from a full run", name)
			}
		}
	}
	seenAssertions := make(map[AssertionID]bool, len(v.Assertions))
	normalizedAssertions := make([]Assertion, 0, len(v.Assertions))
	lastCanonicalIndex := -1
	for _, assertion := range v.Assertions {
		canonicalIndex := slices.Index(AssertionIDs, assertion.ID)
		if canonicalIndex < 0 {
			return fmt.Errorf("verdict: unknown assertion %q", assertion.ID)
		}
		if seenAssertions[assertion.ID] {
			return fmt.Errorf("verdict: assertion %q appears more than once", assertion.ID)
		}
		seenAssertions[assertion.ID] = true
		if canonicalIndex <= lastCanonicalIndex {
			return fmt.Errorf("verdict: assertions are not in canonical order")
		}
		lastCanonicalIndex = canonicalIndex
		wantJobs := []string{string(JobCorpus)}
		if assertion.ID.IsCanary() {
			wantJobs = []string{string(JobControl), string(JobUnderTest)}
		}
		if len(assertion.Jobs) != len(wantJobs) {
			return fmt.Errorf("verdict: assertion %q names %d jobs, want %d", assertion.ID, len(assertion.Jobs), len(wantJobs))
		}
		for name, result := range assertion.Jobs {
			if !slices.Contains(wantJobs, name) {
				return fmt.Errorf("verdict: assertion %q names unexpected job %q", assertion.ID, name)
			}
			if _, err := ParseAssertionResult(string(result)); err != nil {
				return fmt.Errorf("verdict: assertion %q job %s: %w", assertion.ID, name, err)
			}
		}
		for _, name := range wantJobs {
			if _, ok := assertion.Jobs[name]; !ok {
				return fmt.Errorf("verdict: assertion %q has no %s result", assertion.ID, name)
			}
		}
		normalized, err := normalizeAssertion(assertion, v.Jobs)
		if err != nil {
			return err
		}
		for _, name := range wantJobs {
			if normalized.Jobs[name] != assertion.Jobs[name] {
				return fmt.Errorf("verdict: assertion %q job %s result %q does not match job completion %q", assertion.ID, name, assertion.Jobs[name], normalized.Jobs[name])
			}
		}
		normalizedAssertions = append(normalizedAssertions, normalized)
	}
	for _, required := range []AssertionID{AssertionCorpusIngest, AssertionCorpusNoUnclassifiedKind, AssertionCorpusCoverage} {
		if !seenAssertions[required] {
			return fmt.Errorf("verdict: required corpus assertion %q is missing", required)
		}
	}
	hasCanaryIngest := seenAssertions[AssertionCanaryIngest]
	hasCanaryUnknown := seenAssertions[AssertionCanaryNoUnclassifiedKind]
	if hasCanaryIngest != hasCanaryUnknown {
		return fmt.Errorf("verdict: canary assertions must be present together")
	}
	if fullJobs != hasCanaryIngest {
		return fmt.Errorf("verdict: full job set and canary assertion pair must be present together")
	}
	hasDrift, hasDefect := false, false
	for _, issue := range v.Issues {
		switch issue.Class {
		case ClassDrift:
			hasDrift = true
		case ClassDefect:
			hasDefect = true
		default:
			return fmt.Errorf("verdict: issue class %q is not drift or defect", issue.Class)
		}
		if !slices.Contains(AssertionIDs, issue.PrimaryAssertion) {
			return fmt.Errorf("verdict: issue primary assertion %q is unknown", issue.PrimaryAssertion)
		}
		if issue.Class == ClassDrift && !issue.PrimaryAssertion.IsCanary() {
			return fmt.Errorf("verdict: drift issue primary assertion %q is not a canary assertion", issue.PrimaryAssertion)
		}
	}
	switch v.Outcome {
	case RunPassed, RunInfrastructure:
		if len(v.Issues) != 0 {
			return fmt.Errorf("verdict: outcome %q carries issues", v.Outcome)
		}
	case RunDrift:
		if !hasDrift || hasDefect {
			return fmt.Errorf("verdict: outcome drift requires a drift issue and no defect issue")
		}
	case RunDefect:
		if !hasDefect {
			return fmt.Errorf("verdict: outcome defect requires a defect issue")
		}
	}
	required := []JobName{JobCorpus}
	if fullJobs {
		required = []JobName{JobCorpus, JobControl, JobUnderTest}
	}
	projectedIssues, _ := projectIssues(normalizedAssertions, v.Jobs)
	projectedOutcome := deriveOutcome(projectedIssues, v.Jobs, required)
	if !issuesEqual(projectedIssues, v.Issues) {
		return fmt.Errorf("verdict: issues %+v do not match the projection from completed assertions %+v", v.Issues, projectedIssues)
	}
	if projectedOutcome != v.Outcome {
		return fmt.Errorf("verdict: outcome %q does not match the derived run name %q", v.Outcome, projectedOutcome)
	}
	return nil
}

func issuesEqual(a, b []IssueRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ParseVerdict decodes and validates one verdict artifact.
func ParseVerdict(data []byte) (Verdict, error) {
	var verdict Verdict
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&verdict); err != nil {
		return Verdict{}, fmt.Errorf("verdict: decode: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Verdict{}, fmt.Errorf("verdict: trailing data after the verdict document")
	}
	if err := ValidateVerdict(verdict); err != nil {
		return Verdict{}, err
	}
	return verdict, nil
}
