package e2e

import (
	"bytes"
	_ "embed"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testkit/executable"
	"github.com/peasant-labs/peasant/internal/testutil"
	"gopkg.in/yaml.v3"
	"mvdan.cc/sh/v3/syntax"
)

//go:embed testdata/workflows/e2e_contract.yaml
var e2eWorkflowContractFixtureBytes []byte

//go:embed testdata/workflows/e2e_asserted_tests.manifest.yaml
var e2eAssertedTestsManifest []byte

//go:embed testdata/workflows/queue_required_jobs.manifest.yaml
var queueRequiredJobsManifest []byte

//go:embed testdata/workflows/release_validate_rpm.yaml
var releaseValidateRPMFixtureBytes []byte

const (
	// routedRunnerExpression is the runs-on a routed reusable workflow uses to
	// place an x86_64 job on the runner that its determine-runner job selects.
	routedRunnerExpression = "${{ fromJson(needs.determine-runner.outputs.runner) }}"
	// runnerRoutingSecret is read by the shared runner-router reusable workflow
	// that every routed workflow calls from its determine-runner job. Secrets do
	// not cross a reusable-workflow call unless the caller passes them
	// explicitly, so each call maps this secret to the router's input.
	runnerRoutingSecret = "${{ secrets.RUNNER_STATUS_TOKEN }}"
	// localWorkflowPrefix marks a call to a reusable workflow in this repository.
	localWorkflowPrefix = "./.github/workflows/"
)

type releaseValidateRPMFixture struct {
	PrepareExit   int                              `yaml:"prepare_exit"`
	MutationCases []releaseValidateRPMMutationCase `yaml:"mutation_cases"`
}

type releaseValidateRPMMutationCase struct {
	Name string `yaml:"name"`
	Old  string `yaml:"old"`
	New  string `yaml:"new"`
}

type e2eWorkflowContractFixture struct {
	ExpectedVillageRef string `yaml:"expected_village_ref"`
	QueueAdoption      struct {
		RequiredGateJobs nonEmptyStrings `yaml:"required_gate_jobs"`
		EntryScript      string          `yaml:"entry_script"`
		PinFixture       string          `yaml:"pin_fixture"`
		E2EResolver      string          `yaml:"e2e_resolver_workflow"`
		ValidateResolver string          `yaml:"validate_resolver_workflow"`
	} `yaml:"queue_adoption"`
	E2E struct {
		RequiredTriggers         nonEmptyStrings          `yaml:"required_triggers"`
		RequiredPaths            nonEmptyStrings          `yaml:"required_paths"`
		ParityStep               string                   `yaml:"parity_step"`
		ParityRunContains        string                   `yaml:"parity_run_contains"`
		ParityEnv                workflowEnvExpectation   `yaml:"parity_env"`
		DriverStep               string                   `yaml:"driver_step"`
		DriverEnv                workflowEnvExpectation   `yaml:"driver_env"`
		DriverContains           nonEmptyStrings          `yaml:"driver_contains"`
		AssertedTests            nonEmptyStrings          `yaml:"asserted_tests"`
		CleanupRequiredStatuses  nonEmptyStrings          `yaml:"cleanup_required_statuses"`
		CleanupForbiddenStatuses []workflowForbiddenValue `yaml:"cleanup_forbidden_statuses"`
		DriverRunner             string                   `yaml:"driver_runner"`
		DriverForbiddenRunner    string                   `yaml:"driver_forbidden_runner_substring"`
		DriverForbiddenRouter    string                   `yaml:"driver_forbidden_router"`
	} `yaml:"e2e"`
	Release struct {
		ParityStep        string                 `yaml:"parity_step"`
		ParityRunContains string                 `yaml:"parity_run_contains"`
		ParityEnv         workflowEnvExpectation `yaml:"parity_env"`
		DriverStep        string                 `yaml:"driver_step"`
		DriverEnv         workflowEnvExpectation `yaml:"driver_env"`
		DriverContains    nonEmptyStrings        `yaml:"driver_contains"`
		OutputGuards      nonEmptyStrings        `yaml:"output_guards"`
	} `yaml:"release"`
	ReleaseGuard struct {
		Workflow               string                   `yaml:"workflow"`
		Job                    string                   `yaml:"job"`
		JobIfCondition         string                   `yaml:"job_if_condition"`
		RequiredPRBranches     nonEmptyStrings          `yaml:"required_pr_branches"`
		RequiredPRPaths        nonEmptyStrings          `yaml:"required_pr_paths"`
		RequiredJobPermissions []workflowEnvExpectation `yaml:"required_job_permissions"`
		RequiredJobEnv         []workflowEnvExpectation `yaml:"required_job_env"`
		ActorStep              string                   `yaml:"actor_step"`
		ActorEnv               []workflowEnvExpectation `yaml:"actor_env"`
		ActorRun               string                   `yaml:"actor_run"`
		CheckoutStep           string                   `yaml:"checkout_step"`
		ParseStep              string                   `yaml:"parse_step"`
		CheckoutFetchDepth     string                   `yaml:"checkout_fetch_depth"`
		CheckoutFetchTags      string                   `yaml:"checkout_fetch_tags"`
	} `yaml:"release_guard"`
	ReusableCallers []reusableWorkflowCallerExpectation `yaml:"reusable_callers"`
	Router          struct {
		Workflow        string          `yaml:"workflow"`
		Ref             string          `yaml:"ref"`
		SecretKey       string          `yaml:"secret_key"`
		RoutedWorkflows nonEmptyStrings `yaml:"routed_workflows"`
	} `yaml:"router"`
	ReleaseValidate struct {
		Workflow                string          `yaml:"workflow"`
		RequiredTriggers        nonEmptyStrings `yaml:"required_triggers"`
		ForbiddenTriggers       nonEmptyStrings `yaml:"forbidden_triggers"`
		SnapshotJob             string          `yaml:"snapshot_job"`
		SnapshotRunner          string          `yaml:"snapshot_runner"`
		SnapshotForbiddenRouter string          `yaml:"snapshot_forbidden_router"`
	} `yaml:"release_validate"`
	TestsWorkflow struct {
		Triggers          nonEmptyStrings `yaml:"triggers"`
		RequiredPaths     nonEmptyStrings `yaml:"required_paths"`
		PostMergeEvidence struct {
			Job                 string                   `yaml:"job"`
			JobIfCondition      string                   `yaml:"job_if_condition"`
			RequiredPermissions []workflowEnvExpectation `yaml:"required_permissions"`
			Output              string                   `yaml:"output"`
			Step                string                   `yaml:"step"`
			StepID              string                   `yaml:"step_id"`
			Command             string                   `yaml:"command"`
			CheckNeeds          string                   `yaml:"check_needs"`
		} `yaml:"post_merge_evidence"`
	} `yaml:"tests_workflow"`
}

type nonEmptyStrings []string

func (values *nonEmptyStrings) UnmarshalYAML(node *yaml.Node) error {
	var decoded []string
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	for i, value := range decoded {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("list item %d must be non-empty", i)
		}
	}
	*values = decoded
	return nil
}

type workflowEnvExpectation struct {
	Key   string `yaml:"key"`
	Value string `yaml:"value"`
}

// workflowNeeds accepts either a scalar or a sequence; the caller compares the
// values as an exact set.
type workflowNeeds []string

func (needs *workflowNeeds) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		var single string
		if err := node.Decode(&single); err != nil {
			return err
		}
		if strings.TrimSpace(single) == "" {
			return fmt.Errorf("needs must be non-empty")
		}
		*needs = []string{single}
		return nil
	}
	var decoded []string
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	for i, value := range decoded {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("needs item %d must be non-empty", i)
		}
	}
	*needs = decoded
	return nil
}

func workflowNeedsValues(node *yaml.Node) []string {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.ScalarNode {
		return []string{node.Value}
	}
	values := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		values = append(values, item.Value)
	}
	return values
}

func sameStringSet(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	counts := make(map[string]int, len(got))
	for _, value := range got {
		counts[value]++
	}
	for _, value := range want {
		counts[value]--
		if counts[value] < 0 {
			return false
		}
	}
	for _, count := range counts {
		if count != 0 {
			return false
		}
	}
	return true
}

type workflowJobPermissionsExpectation struct {
	Job         string                   `yaml:"job"`
	Uses        string                   `yaml:"uses"`
	Needs       workflowNeeds            `yaml:"needs"`
	IfContains  nonEmptyStrings          `yaml:"if_contains"`
	Permissions []workflowEnvExpectation `yaml:"permissions"`
}

type reusableWorkflowCallerExpectation struct {
	Workflow string                              `yaml:"workflow"`
	Jobs     []workflowJobPermissionsExpectation `yaml:"jobs"`
}

func (expectation *workflowEnvExpectation) UnmarshalYAML(node *yaml.Node) error {
	type rawExpectation workflowEnvExpectation
	var decoded rawExpectation
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if strings.TrimSpace(decoded.Key) == "" || strings.TrimSpace(decoded.Value) == "" {
		return fmt.Errorf("workflow environment expectation requires non-empty key and value")
	}
	*expectation = workflowEnvExpectation(decoded)
	return nil
}

type workflowForbiddenValue struct {
	Value  string `yaml:"value"`
	Reason string `yaml:"reason"`
}

func (forbidden *workflowForbiddenValue) UnmarshalYAML(node *yaml.Node) error {
	type rawForbiddenValue workflowForbiddenValue
	var decoded rawForbiddenValue
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if strings.TrimSpace(decoded.Value) == "" || strings.TrimSpace(decoded.Reason) == "" {
		return fmt.Errorf("forbidden workflow value requires non-empty value and reason")
	}
	*forbidden = workflowForbiddenValue(decoded)
	return nil
}

func loadE2EWorkflowContractFixture(t *testing.T) e2eWorkflowContractFixture {
	t.Helper()
	var fixture e2eWorkflowContractFixture
	decoder := yaml.NewDecoder(bytes.NewReader(e2eWorkflowContractFixtureBytes))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("e2e: parse workflow contract fixture: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("e2e: workflow contract fixture must have exact EOF: %v", err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(fixture.ExpectedVillageRef) || len(fixture.E2E.RequiredTriggers) != 3 || len(fixture.E2E.RequiredPaths) != 9 ||
		len(fixture.QueueAdoption.RequiredGateJobs) == 0 || fixture.QueueAdoption.EntryScript == "" || fixture.QueueAdoption.PinFixture == "" ||
		fixture.QueueAdoption.E2EResolver == "" || fixture.QueueAdoption.ValidateResolver == "" ||
		fixture.E2E.ParityStep == "" || fixture.E2E.ParityRunContains == "" ||
		fixture.E2E.ParityEnv.Key == "" || fixture.E2E.ParityEnv.Value == "" ||
		fixture.E2E.DriverStep == "" || fixture.E2E.DriverEnv.Key == "" || fixture.E2E.DriverEnv.Value == "" ||
		len(fixture.E2E.DriverContains) != 3 ||
		len(fixture.E2E.CleanupRequiredStatuses) != 2 || len(fixture.E2E.CleanupForbiddenStatuses) != 3 ||
		fixture.E2E.DriverRunner == "" || fixture.E2E.DriverForbiddenRunner == "" ||
		fixture.E2E.DriverForbiddenRouter == "" ||
		fixture.Release.ParityStep == "" || fixture.Release.ParityRunContains == "" ||
		fixture.Release.ParityEnv.Key == "" || fixture.Release.ParityEnv.Value == "" ||
		fixture.Release.DriverStep == "" || fixture.Release.DriverEnv.Key == "" || fixture.Release.DriverEnv.Value == "" ||
		len(fixture.Release.DriverContains) != 4 || len(fixture.Release.OutputGuards) != 3 ||
		fixture.ReleaseGuard.Workflow == "" || fixture.ReleaseGuard.Job == "" || fixture.ReleaseGuard.JobIfCondition == "" ||
		len(fixture.ReleaseGuard.RequiredJobPermissions) != 1 || len(fixture.ReleaseGuard.RequiredJobEnv) != 1 ||
		fixture.ReleaseGuard.ActorStep == "" || len(fixture.ReleaseGuard.ActorEnv) != 4 || strings.TrimSpace(fixture.ReleaseGuard.ActorRun) == "" ||
		fixture.ReleaseGuard.CheckoutStep == "" || fixture.ReleaseGuard.ParseStep == "" || fixture.ReleaseGuard.CheckoutFetchDepth == "" || fixture.ReleaseGuard.CheckoutFetchTags == "" ||
		len(fixture.ReusableCallers) != 2 ||
		fixture.Router.Workflow == "" || fixture.Router.Ref == "" || fixture.Router.SecretKey == "" || len(fixture.Router.RoutedWorkflows) == 0 ||
		fixture.ReleaseValidate.Workflow == "" || len(fixture.ReleaseValidate.RequiredTriggers) == 0 || len(fixture.ReleaseValidate.ForbiddenTriggers) == 0 ||
		fixture.ReleaseValidate.SnapshotJob == "" || fixture.ReleaseValidate.SnapshotRunner == "" || fixture.ReleaseValidate.SnapshotForbiddenRouter == "" ||
		len(fixture.TestsWorkflow.Triggers) == 0 || len(fixture.TestsWorkflow.RequiredPaths) == 0 ||
		fixture.TestsWorkflow.PostMergeEvidence.Job == "" ||
		fixture.TestsWorkflow.PostMergeEvidence.JobIfCondition == "" ||
		len(fixture.TestsWorkflow.PostMergeEvidence.RequiredPermissions) != 2 ||
		fixture.TestsWorkflow.PostMergeEvidence.Output == "" ||
		fixture.TestsWorkflow.PostMergeEvidence.Step == "" ||
		fixture.TestsWorkflow.PostMergeEvidence.StepID == "" ||
		fixture.TestsWorkflow.PostMergeEvidence.Command == "" ||
		fixture.TestsWorkflow.PostMergeEvidence.CheckNeeds == "" {
		t.Fatalf("e2e: workflow contract fixture is incomplete: %+v", fixture)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(e2eAssertedTestsManifest, "asserted E2E tests")
	if err != nil {
		t.Fatal(err)
	}
	if err := testutil.ValidateRequiredNames(manifest, fixture.E2E.AssertedTests, "asserted E2E tests"); err != nil {
		t.Fatal(err)
	}
	queueManifest, err := testutil.DecodeRequiredNamesManifest(queueRequiredJobsManifest, "queue gate jobs")
	if err != nil {
		t.Fatal(err)
	}
	if err := testutil.ValidateRequiredNames(queueManifest, fixture.QueueAdoption.RequiredGateJobs, "queue gate jobs"); err != nil {
		t.Fatal(err)
	}
	seenCallers := make(map[string]struct{}, len(fixture.ReusableCallers))
	for callerIndex, caller := range fixture.ReusableCallers {
		if strings.TrimSpace(caller.Workflow) == "" || len(caller.Jobs) == 0 {
			t.Fatalf("e2e: reusable caller fixture %d is incomplete: %+v", callerIndex, caller)
		}
		if _, exists := seenCallers[caller.Workflow]; exists {
			t.Fatalf("e2e: reusable caller fixture repeats workflow %q", caller.Workflow)
		}
		seenCallers[caller.Workflow] = struct{}{}
		seenJobs := make(map[string]struct{}, len(caller.Jobs))
		for jobIndex, job := range caller.Jobs {
			if strings.TrimSpace(job.Job) == "" || strings.TrimSpace(job.Uses) == "" || len(job.Permissions) == 0 {
				t.Fatalf("e2e: reusable caller fixture %d job %d is incomplete: %+v", callerIndex, jobIndex, job)
			}
			if _, exists := seenJobs[job.Job]; exists {
				t.Fatalf("e2e: reusable caller fixture %d repeats job %q", callerIndex, job.Job)
			}
			seenJobs[job.Job] = struct{}{}
		}
	}
	return fixture
}

func TestReleaseE2EWorkflowContract(t *testing.T) {
	t.Parallel()
	assertReleaseE2EWorkflowContract(t)
	assertReusableWorkflowCallerSecrets(t)
}

// TestReleaseQueueWorkflowContract protects the mounted queue caller and the
// reusable workflows. The Village ref comes only from the existing fixture.
func TestReleaseQueueWorkflowContract(t *testing.T) {
	t.Parallel()
	fixture := loadE2EWorkflowContractFixture(t)
	root := releaseWorkflowRepoRoot(t)
	tests := readWorkflowDoc(t, filepath.Join(root, ".github/workflows/tests.yml"))
	jobs := yamlMappingValue(tests, "jobs")
	gate := yamlMappingValue(jobs, "merge-gate")
	if gate == nil || yamlMappingValue(gate, "if") == nil || yamlMappingValue(gate, "if").Value != "always()" {
		t.Fatal("merge-gate must always report")
	}
	needs := workflowNeedsValues(yamlMappingValue(gate, "needs"))
	for _, required := range fixture.QueueAdoption.RequiredGateJobs {
		found := false
		for _, need := range needs {
			found = found || need == required
		}
		if !found {
			t.Fatalf("merge-gate must need %q", required)
		}
	}
	parity := yamlMappingValue(jobs, "schema-parity")
	paritySteps := yamlMappingValue(parity, "steps")
	if paritySteps == nil || !strings.Contains(workflowStepRun(t, paritySteps.Content, "Read the existing Village fixture pin"), fixture.QueueAdoption.PinFixture) {
		t.Fatal("schema parity must read the Village pin from the existing fixture")
	}
	if !strings.Contains(workflowStepRun(t, paritySteps.Content, "Verify every Village table is classified"), "make e2e-village-tables") {
		t.Fatal("schema parity must check that every table of the pinned Village is classified")
	}
	checkResolver := func(path, jobName string) {
		t.Helper()
		doc := readWorkflowDoc(t, filepath.Join(root, path))
		job := yamlMappingValue(yamlMappingValue(doc, "jobs"), jobName)
		steps := yamlMappingValue(job, "steps")
		if steps == nil || !strings.Contains(workflowStepRun(t, steps.Content, "Resolve and classify the entry"), fixture.QueueAdoption.EntryScript) {
			t.Fatalf("%s must resolve and classify its merge-group entry", path)
		}
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "parse-title") || strings.Contains(string(data), "github.event.pull_request.title") {
			t.Fatalf("%s must not infer release identity or candidate status from a PR title", path)
		}
	}
	checkResolver(fixture.QueueAdoption.E2EResolver, "entry")
	checkResolver(fixture.QueueAdoption.ValidateResolver, "classify")
	e2e := readWorkflowDoc(t, filepath.Join(root, ".github/workflows/e2e.yml"))
	job := yamlMappingValue(yamlMappingValue(e2e, "jobs"), "e2e")
	condition := yamlMappingValue(job, "if")
	if condition == nil || !strings.Contains(condition.Value, "github.event_name == 'merge_group'") ||
		!strings.Contains(condition.Value, "needs.entry.outputs.kind == 'release'") {
		t.Fatal("e2e must admit the classified release group and not an ordinary PR")
	}
}

func TestReleaseArtifactWorkflowsRequireRealDashboard(t *testing.T) {
	t.Parallel()
	assertReleaseWorkflowBuildsRealDashboard(t, ".github/workflows/release.yml", "build", "Run goreleaser")
	assertReleaseWorkflowBuildsRealDashboard(t, ".github/workflows/release-e2e.yml", "release-e2e", "Build release snapshot artifacts")
	assertReleaseWorkflowBuildsRealDashboard(t, ".github/workflows/release-validate.yml", "snapshot", "goreleaser release --snapshot")
}

func TestReleaseWorkflowGuardDoesNotRequirePriorRC(t *testing.T) {
	t.Parallel()
	fixture := loadE2EWorkflowContractFixture(t)
	path := filepath.Join(releaseWorkflowRepoRoot(t), fixture.ReleaseGuard.Workflow)
	doc := readWorkflowDoc(t, path)
	job := yamlMappingValue(yamlMappingValue(doc, "jobs"), fixture.ReleaseGuard.Job)
	if job == nil {
		t.Fatalf("release: workflow must define jobs.%s", fixture.ReleaseGuard.Job)
	}
	jobCondition := yamlMappingValue(job, "if")
	if jobCondition == nil || jobCondition.Value != fixture.ReleaseGuard.JobIfCondition {
		t.Fatalf("release: jobs.%s if = %v, want %q", fixture.ReleaseGuard.Job, jobCondition, fixture.ReleaseGuard.JobIfCondition)
	}
	on := yamlMappingValue(doc, "on")
	if yamlMappingValue(on, "pull_request") != nil || yamlMappingValue(on, "push") == nil {
		t.Fatal("release: publisher must run only on a pushed tag")
	}

	permissions := yamlMappingValue(job, "permissions")
	assertYAMLMappingExact(t, permissions, fixture.ReleaseGuard.RequiredJobPermissions, "release guard permissions")
	jobEnv := yamlMappingValue(job, "env")
	assertYAMLMappingExact(t, jobEnv, fixture.ReleaseGuard.RequiredJobEnv, "release guard job env")

	steps := yamlMappingValue(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatalf("release: jobs.%s must define steps", fixture.ReleaseGuard.Job)
	}
	actorStep := workflowStepNode(t, steps.Content, fixture.ReleaseGuard.ActorStep)
	actorEnv := yamlMappingValue(actorStep, "env")
	assertYAMLMappingExact(t, actorEnv, fixture.ReleaseGuard.ActorEnv, "release actor guard env")
	actorGuard := workflowStepRun(t, steps.Content, fixture.ReleaseGuard.ActorStep)
	if strings.TrimSpace(actorGuard) != strings.TrimSpace(fixture.ReleaseGuard.ActorRun) {
		t.Fatalf("release: actor guard run script = %q, want exact fail-closed script %q", actorGuard, fixture.ReleaseGuard.ActorRun)
	}

	for _, step := range steps.Content {
		run := yamlMappingValue(step, "run")
		if run != nil && strings.Contains(run.Value, "check-final") {
			t.Fatalf("release: final release guard must not require a prior rc: %q", run.Value)
		}
	}

	checkout := workflowStepNode(t, steps.Content, fixture.ReleaseGuard.CheckoutStep)
	with := yamlMappingValue(checkout, "with")
	depth := yamlMappingValue(with, "fetch-depth")
	tags := yamlMappingValue(with, "fetch-tags")
	if depth == nil || depth.Value != fixture.ReleaseGuard.CheckoutFetchDepth || tags == nil || tags.Value != fixture.ReleaseGuard.CheckoutFetchTags {
		t.Fatalf("release: guard checkout must match the workflow contract; fetch-depth=%v fetch-tags=%v", depth, tags)
	}
	assertStepBefore(t, steps.Content, fixture.ReleaseGuard.ActorStep, fixture.ReleaseGuard.CheckoutStep)
	assertStepBefore(t, steps.Content, fixture.ReleaseGuard.CheckoutStep, fixture.ReleaseGuard.ParseStep)
}

func TestReusableWorkflowCallerPermissions(t *testing.T) {
	t.Parallel()
	fixture := loadE2EWorkflowContractFixture(t)
	for _, caller := range fixture.ReusableCallers {
		path := filepath.Join(releaseWorkflowRepoRoot(t), caller.Workflow)
		doc := readWorkflowDoc(t, path)
		jobs := yamlMappingValue(doc, "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode {
			t.Fatalf("%s: workflow must define a jobs mapping", caller.Workflow)
		}
		actualReusableJobs := 0
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			uses := yamlMappingValue(jobs.Content[i+1], "uses")
			if uses != nil && strings.HasPrefix(uses.Value, localWorkflowPrefix) {
				actualReusableJobs++
			}
		}
		if actualReusableJobs != len(caller.Jobs) {
			t.Fatalf("%s: found %d reusable caller jobs, want exactly %d", caller.Workflow, actualReusableJobs, len(caller.Jobs))
		}
		for _, expectation := range caller.Jobs {
			job := yamlMappingValue(jobs, expectation.Job)
			uses := yamlMappingValue(job, "uses")
			if job == nil || uses == nil {
				t.Fatalf("%s: workflow must define reusable job %q", caller.Workflow, expectation.Job)
			}
			if uses.Value != expectation.Uses {
				t.Fatalf("%s: reusable job %q uses %q, want %q", caller.Workflow, expectation.Job, uses.Value, expectation.Uses)
			}
			if len(expectation.Needs) > 0 {
				got := workflowNeedsValues(yamlMappingValue(job, "needs"))
				if !sameStringSet(got, expectation.Needs) {
					t.Fatalf("%s: reusable job %q needs %v, want exactly %v", caller.Workflow, expectation.Job, got, expectation.Needs)
				}
			}
			if len(expectation.IfContains) > 0 {
				condition := yamlMappingValue(job, "if")
				if condition == nil {
					t.Fatalf("%s: reusable job %q must define an if condition", caller.Workflow, expectation.Job)
				}
				for _, want := range expectation.IfContains {
					if !strings.Contains(condition.Value, want) {
						t.Fatalf("%s: reusable job %q if condition missing %q: %q", caller.Workflow, expectation.Job, want, condition.Value)
					}
				}
			}
			assertYAMLMappingExact(t, yamlMappingValue(job, "permissions"), expectation.Permissions, caller.Workflow+" reusable job "+expectation.Job+" permissions")
		}
	}
}

// TestRoutedWorkflowsCallTheSharedRouter pins every routed workflow to the
// published reusable router: the inline gh-api router must be deleted, the call
// must pin the tag, the routing secret must be mapped explicitly, and the job
// must grant the permissions the router workflow declares. A reusable-workflow
// call can only maintain or reduce the caller's permissions, so a workflow with
// empty top-level permissions must grant `contents: read` on the calling job or
// GitHub rejects the whole workflow graph at startup (release.yml did exactly
// that before this assertion existed).
func TestRoutedWorkflowsCallTheSharedRouter(t *testing.T) {
	t.Parallel()
	fixture := loadE2EWorkflowContractFixture(t)
	wantUses := fixture.Router.Workflow + "@" + fixture.Router.Ref
	for _, relativePath := range fixture.Router.RoutedWorkflows {
		doc := readWorkflowDoc(t, filepath.Join(releaseWorkflowRepoRoot(t), relativePath))
		job := yamlMappingValue(yamlMappingValue(doc, "jobs"), "determine-runner")
		if job == nil {
			t.Fatalf("%s: must define jobs.determine-runner", relativePath)
		}
		uses := yamlMappingValue(job, "uses")
		if uses == nil || uses.Value != wantUses {
			t.Fatalf("%s: jobs.determine-runner.uses = %v, want %q", relativePath, uses, wantUses)
		}
		token := yamlMappingValue(yamlMappingValue(job, "secrets"), fixture.Router.SecretKey)
		if token == nil || token.Value != runnerRoutingSecret {
			t.Fatalf("%s: jobs.determine-runner must map %s: %s", relativePath, fixture.Router.SecretKey, runnerRoutingSecret)
		}
		for _, forbidden := range []string{"steps", "outputs", "runs-on"} {
			if yamlMappingValue(job, forbidden) != nil {
				t.Fatalf("%s: jobs.determine-runner must not define %s; the inline router must be deleted", relativePath, forbidden)
			}
		}
		assertJobCanCallTheRouter(t, relativePath, doc, job)
	}
}

// assertJobCanCallTheRouter checks the permission grant a reusable-workflow call
// needs. The router declares `contents: read`; a call may not elevate, so when
// the workflow's top-level permissions do not already include it, the calling
// job must grant it explicitly. `permissions: {}` means the workflow grants
// nothing by default and every job opts in on its own.
func assertJobCanCallTheRouter(t *testing.T, relativePath string, doc *yaml.Node, job *yaml.Node) {
	t.Helper()
	if mappingGrantsContentsRead(yamlMappingValue(job, "permissions")) {
		return
	}
	if mappingGrantsContentsRead(yamlMappingValue(doc, "permissions")) {
		return
	}
	t.Fatalf("%s: jobs.determine-runner must grant `contents: read`; the called router workflow declares it and a call may not elevate permissions (the workflow's top-level permissions do not grant it)", relativePath)
}

// mappingGrantsContentsRead reports whether a permissions mapping grants the
// read scope on contents.
func mappingGrantsContentsRead(permissions *yaml.Node) bool {
	if permissions == nil || permissions.Kind != yaml.MappingNode {
		return false
	}
	value := yamlMappingValue(permissions, "contents")
	return value != nil && value.Value == "read"
}

func TestReleaseValidateRunsOnlyFromReleaseFlows(t *testing.T) {
	t.Parallel()
	fixture := loadE2EWorkflowContractFixture(t)
	path := filepath.Join(releaseWorkflowRepoRoot(t), fixture.ReleaseValidate.Workflow)
	doc := readWorkflowDoc(t, path)
	on := yamlMappingValue(doc, "on")
	if on == nil || on.Kind != yaml.MappingNode {
		t.Fatalf("release-validate: workflow must define an on mapping")
	}
	for _, trigger := range fixture.ReleaseValidate.RequiredTriggers {
		if yamlMappingValue(on, trigger) == nil {
			t.Fatalf("release-validate: missing required trigger %q", trigger)
		}
	}
	for _, trigger := range fixture.ReleaseValidate.ForbiddenTriggers {
		if yamlMappingValue(on, trigger) != nil {
			t.Fatalf("release-validate: forbidden direct trigger %q is present", trigger)
		}
	}
}

// TestReleaseValidateSnapshotPinsTheAmd64Runner pins the snapshot producer's
// runner. The self-hosted container pool keeps a runner's workspace between
// jobs, and an earlier container run leaves root-owned dist/ that goreleaser's
// --clean cannot unlink (release PR run 35268401677), so the producer is pinned
// directly to the amd64 Blacksmith runner and must not route through
// determine-runner. The install jobs keep the router; that job must stay
// defined. Expectations live in testdata/workflows/e2e_contract.yaml.
func TestReleaseValidateSnapshotPinsTheAmd64Runner(t *testing.T) {
	t.Parallel()
	fixture := loadE2EWorkflowContractFixture(t)
	doc := readWorkflowDoc(t, filepath.Join(releaseWorkflowRepoRoot(t), fixture.ReleaseValidate.Workflow))
	jobs := yamlMappingValue(doc, "jobs")
	job := yamlMappingValue(jobs, fixture.ReleaseValidate.SnapshotJob)
	if job == nil {
		t.Fatalf("release-validate: workflow must define the %q job", fixture.ReleaseValidate.SnapshotJob)
	}
	runsOn := yamlMappingValue(job, "runs-on")
	if runsOn == nil || runsOn.Value != fixture.ReleaseValidate.SnapshotRunner {
		got := "<missing>"
		if runsOn != nil {
			got = runsOn.Value
		}
		t.Fatalf("release-validate: jobs.%s runs-on = %s, want the pinned amd64 runner %q", fixture.ReleaseValidate.SnapshotJob, got, fixture.ReleaseValidate.SnapshotRunner)
	}
	for _, need := range workflowNeedsValues(yamlMappingValue(job, "needs")) {
		if need == fixture.ReleaseValidate.SnapshotForbiddenRouter {
			t.Fatalf("release-validate: jobs.%s must not depend on %q; the pool workspace holds root-owned dist/", fixture.ReleaseValidate.SnapshotJob, need)
		}
	}
	if yamlMappingValue(jobs, fixture.ReleaseValidate.SnapshotForbiddenRouter) == nil {
		t.Fatalf("release-validate: the %q router must stay defined for the install jobs that run on the pool", fixture.ReleaseValidate.SnapshotForbiddenRouter)
	}
}

func TestReleaseValidateRPMPreparationFailsClosed(t *testing.T) {
	t.Parallel()
	fixture := loadReleaseValidateRPMFixture(t)
	doc := readWorkflowDoc(t, filepath.Join(releaseWorkflowRepoRoot(t), fixtureWorkflowReleaseValidate))
	job := yamlMappingValue(yamlMappingValue(doc, "jobs"), "rpm")
	steps := yamlMappingValue(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatalf("release: rpm job must define a steps sequence")
	}
	installRun := workflowStepRun(t, steps.Content, "Install + smoke the .rpm in a clean container")
	matrix := yamlMappingValue(yamlMappingValue(yamlMappingValue(job, "strategy"), "matrix"), "include")
	if matrix == nil || matrix.Kind != yaml.SequenceNode || len(matrix.Content) != 2 {
		t.Fatalf("release: rpm matrix must contain Fedora and openSUSE entries, got %v", matrix)
	}

	var fedora, openSUSE *yaml.Node
	for _, entry := range matrix.Content {
		image := yamlMappingValue(entry, "image")
		switch {
		case image != nil && strings.HasPrefix(image.Value, "quay.io/fedora/fedora@"):
			fedora = entry
		case image != nil && strings.HasPrefix(image.Value, "registry.opensuse.org/opensuse/leap@"):
			openSUSE = entry
		}
	}
	if fedora == nil || openSUSE == nil {
		t.Fatalf("release: rpm matrix must identify Fedora and openSUSE entries")
	}
	if got := yamlMappingValue(fedora, "prepare"); got == nil || got.Value != "true" {
		t.Fatalf("release: Fedora prepare command = %v, want explicit true", got)
	}
	if got := yamlMappingValue(fedora, "install"); got == nil || got.Value != "dnf install -y" {
		t.Fatalf("release: Fedora install command = %v, want unchanged dnf install -y", got)
	}
	prepare := yamlMappingValue(openSUSE, "prepare")
	install := yamlMappingValue(openSUSE, "install")
	if prepare == nil || prepare.Value != "zypper --non-interactive modifyrepo --disable --all" {
		t.Fatalf("release: openSUSE prepare command = %v, want standalone repository disable", prepare)
	}
	if install == nil || install.Value != "zypper --non-interactive --no-refresh install --allow-unsigned-rpm" {
		t.Fatalf("release: openSUSE install command = %v, want standalone local install", install)
	}

	body, err := extractReleaseValidateRPMBody(installRun)
	if err != nil {
		t.Fatalf("release: mounted RPM smoke is not structurally fail closed: %v", err)
	}
	t.Run("mounted preparation failure", func(t *testing.T) {
		runReleaseValidateRPMPreparationFailure(t, body, prepare.Value, install.Value, fixture.PrepareExit)
	})

	for _, mutation := range fixture.MutationCases {
		t.Run("reject mutant "+mutation.Name, func(t *testing.T) {
			mutated := strings.Replace(installRun, mutation.Old, mutation.New, 1)
			if mutated == installRun || strings.Count(installRun, mutation.Old) != 1 {
				t.Fatalf("release: mutation must replace exactly one mounted workflow fragment")
			}
			if _, mutationErr := extractReleaseValidateRPMBody(mutated); mutationErr == nil {
				t.Fatalf("release: mutation escaped the mounted RPM shell contract")
			}
		})
	}
}

const fixtureWorkflowReleaseValidate = ".github/workflows/release-validate.yml"

func loadReleaseValidateRPMFixture(t *testing.T) releaseValidateRPMFixture {
	t.Helper()
	var fixture releaseValidateRPMFixture
	decoder := yaml.NewDecoder(bytes.NewReader(releaseValidateRPMFixtureBytes))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("release: parse RPM workflow fixture: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("release: RPM workflow fixture must have exact EOF: %v", err)
	}
	if fixture.PrepareExit != 106 || len(fixture.MutationCases) != 2 {
		t.Fatalf("release: RPM workflow fixture must contain exit 106 and two mutation cases: %+v", fixture)
	}
	wantNames := map[string]bool{"masked preparation failure": false, "lost errexit": false}
	for _, mutation := range fixture.MutationCases {
		if _, exists := wantNames[mutation.Name]; !exists || wantNames[mutation.Name] || strings.TrimSpace(mutation.Old) == "" || strings.TrimSpace(mutation.New) == "" || mutation.Old == mutation.New {
			t.Fatalf("release: invalid RPM workflow mutation case: %+v", mutation)
		}
		wantNames[mutation.Name] = true
	}
	return fixture
}

func extractReleaseValidateRPMBody(run string) (string, error) {
	const imagePlaceholder = "${{ matrix.image }}"
	if strings.Count(run, imagePlaceholder) != 1 {
		return "", fmt.Errorf("docker command must contain exactly one matrix.image placeholder")
	}
	outer := strings.Replace(run, imagePlaceholder, "rpm-image", 1)
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(outer), "release-validate-rpm")
	if err != nil {
		return "", fmt.Errorf("parse mounted shell: %w", err)
	}

	var dockerCall *syntax.CallExpr
	for _, stmt := range file.Stmts {
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 || call.Args[0].Lit() != "docker" {
			continue
		}
		if dockerCall != nil {
			return "", fmt.Errorf("mounted shell contains multiple docker commands")
		}
		dockerCall = call
	}
	if dockerCall == nil {
		return "", fmt.Errorf("mounted shell has no top-level docker command")
	}

	bashIndex := -1
	for index, word := range dockerCall.Args {
		if word.Lit() == "bash" {
			bashIndex = index
			break
		}
	}
	if bashIndex < 0 || bashIndex+3 != len(dockerCall.Args) {
		return "", fmt.Errorf("docker command must invoke bash with an option and body")
	}
	if dockerCall.Args[bashIndex+1].Lit() != "-euxc" {
		return "", fmt.Errorf("inner bash must retain -euxc so errexit is active")
	}
	bodyWord := dockerCall.Args[bashIndex+2]
	if len(bodyWord.Parts) != 1 {
		return "", fmt.Errorf("inner bash body must be one single-quoted shell word")
	}
	quoted, ok := bodyWord.Parts[0].(*syntax.SglQuoted)
	if !ok || quoted.Dollar {
		return "", fmt.Errorf("inner bash body must use ordinary single quotes")
	}
	body := quoted.Value
	if err := validateReleaseValidateRPMBody(body); err != nil {
		return "", err
	}
	return body, nil
}

func validateReleaseValidateRPMBody(body string) error {
	const (
		preparePlaceholder = "${{ matrix.prepare }}"
		installPlaceholder = "${{ matrix.install }}"
	)
	if strings.Count(body, preparePlaceholder) != 1 || strings.Count(body, installPlaceholder) != 1 {
		return fmt.Errorf("inner body must contain each matrix command placeholder exactly once")
	}
	parseable := strings.NewReplacer(preparePlaceholder, "rpm_prepare", installPlaceholder, "rpm_install").Replace(body)
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(parseable), "release-validate-rpm-body")
	if err != nil {
		return fmt.Errorf("parse inner bash body: %w", err)
	}
	want := [][]string{
		{"rpm_prepare"},
		{"rpm_install", "/dist/peasant_*_linux_amd64.rpm"},
		{"peasant", "version"},
		{"rpm", "-q", "peasant"},
	}
	if len(file.Stmts) != len(want) {
		return fmt.Errorf("inner body has %d top-level commands, want %d", len(file.Stmts), len(want))
	}
	for index, stmt := range file.Stmts {
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || stmt.Negated || stmt.Background || len(stmt.Redirs) != 0 {
			return fmt.Errorf("inner body command %d must be a standalone simple command", index)
		}
		if len(call.Args) != len(want[index]) {
			return fmt.Errorf("inner body command %d has %d arguments, want %d", index, len(call.Args), len(want[index]))
		}
		for argIndex, word := range call.Args {
			if word.Lit() != want[index][argIndex] {
				return fmt.Errorf("inner body command %d argument %d = %q, want %q", index, argIndex, word.Lit(), want[index][argIndex])
			}
		}
	}
	return nil
}

func runReleaseValidateRPMPreparationFailure(t *testing.T, body, prepare, install string, prepareExit int) {
	t.Helper()
	tmp := t.TempDir()
	prepareMarker := filepath.Join(tmp, "prepare-ran")
	installMarker := filepath.Join(tmp, "install-ran")
	versionMarker := filepath.Join(tmp, "version-ran")
	rpmMarker := filepath.Join(tmp, "rpm-ran")
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("release: locate bash for mounted RPM body: %v", err)
	}
	writeExecutable(t, filepath.Join(tmp, "zypper"), "#!"+bashPath+`
if [[ "$*" == *modifyrepo* ]]; then
  touch "$PREPARE_MARKER"
  exit "$PREPARE_EXIT"
fi
touch "$INSTALL_MARKER"
`)
	writeExecutable(t, filepath.Join(tmp, "peasant"), "#!"+bashPath+"\ntouch \"$VERSION_MARKER\"\n")
	writeExecutable(t, filepath.Join(tmp, "rpm"), "#!"+bashPath+"\ntouch \"$RPM_MARKER\"\n")
	executableBody := strings.NewReplacer("${{ matrix.prepare }}", prepare, "${{ matrix.install }}", install).Replace(body)
	cmd := exec.Command(bashPath, "-euxc", executableBody)
	cmd.Env = append(os.Environ(),
		"PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"),
		"PREPARE_EXIT="+fmt.Sprint(prepareExit),
		"PREPARE_MARKER="+prepareMarker,
		"INSTALL_MARKER="+installMarker,
		"VERSION_MARKER="+versionMarker,
		"RPM_MARKER="+rpmMarker,
	)
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("release: mounted RPM body unexpectedly succeeded after preparation failure")
	}
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != prepareExit {
		t.Fatalf("release: mounted RPM body exit = %v, want %d\n%s", err, prepareExit, output)
	}
	for _, marker := range []string{installMarker, versionMarker, rpmMarker} {
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("release: preparation failure reached forbidden later stage %s: %v", marker, statErr)
		}
	}
	if _, statErr := os.Stat(prepareMarker); statErr != nil {
		t.Fatalf("release: mounted RPM body did not execute preparation: %v", statErr)
	}
}

func writeExecutable(t *testing.T, path, contents string) {
	t.Helper()
	if err := executable.Write(path, []byte(contents), 0o700); err != nil {
		t.Fatalf("release: write command stub %s: %v", path, err)
	}
}

func assertReleaseWorkflowBuildsRealDashboard(t *testing.T, relativePath, jobName, artifactStep string) {
	t.Helper()
	doc := readWorkflowDoc(t, filepath.Join(releaseWorkflowRepoRoot(t), relativePath))
	job := yamlMappingValue(yamlMappingValue(doc, "jobs"), jobName)
	if job == nil {
		t.Fatalf("%s: workflow job %q is missing", relativePath, jobName)
	}
	steps := yamlMappingValue(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatalf("%s: workflow job %q has no steps", relativePath, jobName)
	}
	build := workflowStepRun(t, steps.Content, "Build real web dashboard")
	if strings.TrimSpace(build) != "make web" || strings.Contains(build, "web-stub") || strings.Contains(build, "||") {
		t.Fatalf("%s: artifact workflow must fail closed on the exact real dashboard build, got %q", relativePath, build)
	}
	assertion := workflowStepRun(t, steps.Content, "Assert real dashboard artifact")
	for _, required := range []string{"web/out/index.html", "is not bundled in this build", "exit 1"} {
		if !strings.Contains(assertion, required) {
			t.Fatalf("%s: real-dashboard assertion is missing %q", relativePath, required)
		}
	}
	assertStepBefore(t, steps.Content, "Build real web dashboard", "Assert real dashboard artifact")
	assertStepBefore(t, steps.Content, "Assert real dashboard artifact", artifactStep)
}

func TestE2EWorkflowContract(t *testing.T) {
	t.Parallel()
	fixture := loadE2EWorkflowContractFixture(t)
	workflowPath := filepath.Join(releaseWorkflowRepoRoot(t), ".github", "workflows", "e2e.yml")
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("e2e: read workflow contract %s: %v", workflowPath, err)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatalf("e2e: parse workflow YAML: %v", err)
	}
	if len(root.Content) == 0 {
		t.Fatal("e2e: workflow YAML is empty")
	}
	doc := root.Content[0]
	on := yamlMappingValue(doc, "on")
	if on == nil {
		t.Fatal("e2e: workflow must define triggers")
	}
	for _, trigger := range fixture.E2E.RequiredTriggers {
		if yamlMappingValue(on, trigger) == nil {
			t.Fatalf("e2e: workflow must keep on.%s trigger", trigger)
		}
	}
	pr := yamlMappingValue(on, "pull_request")
	if pr == nil {
		t.Fatal("e2e: workflow must run on relevant pull_request events")
	}
	branches := yamlMappingValue(pr, "branches")
	if !yamlSequenceContains(branches, "develop") {
		t.Fatal("e2e: pull_request trigger must target develop")
	}
	paths := yamlMappingValue(pr, "paths")
	for _, want := range fixture.E2E.RequiredPaths {
		if !yamlSequenceContains(paths, want) {
			t.Fatalf("e2e: pull_request paths missing %q", want)
		}
	}
	concurrency := yamlMappingValue(doc, "concurrency")
	cancel := yamlMappingValue(concurrency, "cancel-in-progress")
	if cancel == nil || !strings.Contains(cancel.Value, "github.event_name == 'pull_request'") {
		t.Fatal("e2e: only PR runs may cancel an earlier run")
	}
	steps := e2eWorkflowSteps(t, doc)
	cleanup := workflowStepRun(t, steps, "Clean up stale e2e podman containers")
	if !strings.Contains(cleanup, "podman ps -aq --filter name=peasant-e2e-") {
		t.Fatal("e2e: cleanup step must select peasant-e2e-* podman containers")
	}
	if !strings.Contains(cleanup, "podman rm") {
		t.Fatal("e2e: cleanup step must remove selected stale containers, not just list them")
	}
	for _, status := range fixture.E2E.CleanupRequiredStatuses {
		if !strings.Contains(cleanup, "--filter "+status) {
			t.Fatalf("e2e: cleanup step must filter %s containers", status)
		}
	}
	if got := strings.Count(cleanup, "--filter status="); got != len(fixture.E2E.CleanupRequiredStatuses) {
		t.Fatalf("e2e: cleanup step status filter count = %d, want %d", got, len(fixture.E2E.CleanupRequiredStatuses))
	}
	for _, forbidden := range fixture.E2E.CleanupForbiddenStatuses {
		if strings.Contains(cleanup, forbidden.Value) {
			t.Fatalf("e2e: cleanup step must not use %s: %s", forbidden.Value, forbidden.Reason)
		}
	}
	parity := workflowStepRun(t, steps, fixture.E2E.ParityStep)
	if !strings.Contains(parity, fixture.E2E.ParityRunContains) {
		t.Fatalf("e2e: parity step must run %q", fixture.E2E.ParityRunContains)
	}
	assertWorkflowStepEnv(t, steps, fixture.E2E.ParityStep, fixture.E2E.ParityEnv)
	driver := workflowStepRun(t, steps, fixture.E2E.DriverStep)
	assertWorkflowStepEnv(t, steps, fixture.E2E.DriverStep, fixture.E2E.DriverEnv)
	for _, want := range fixture.E2E.DriverContains {
		if !strings.Contains(driver, want) {
			t.Fatalf("e2e: driver step %q missing %q", fixture.E2E.DriverStep, want)
		}
	}
	assertStepBefore(t, steps, fixture.E2E.ParityStep, fixture.E2E.DriverStep)
	assertStepBefore(t, steps, "Clean up stale e2e podman containers", fixture.E2E.DriverStep)
	// The coverage assertions run in the SAME step as the driver: the runner
	// does not share files written by one step with a later step, so a separate
	// assert step could not read the captured log.
	asserted := driver
	for _, testName := range fixture.E2E.AssertedTests {
		if !strings.Contains(asserted, "--- SKIP: "+testName) {
			t.Fatalf("e2e: assertion step must fail when %s skips", testName)
		}
		if !strings.Contains(asserted, "--- PASS: "+testName) {
			t.Fatalf("e2e: assertion step must require positive PASS for %s", testName)
		}
	}
	if !strings.Contains(asserted, "no tests to run") {
		t.Fatal("e2e: assertion step must fail on no-tests output")
	}
	assertE2EWorkflowPinsThePodmanDriverRunner(t, doc, fixture)
	assertWorkflowVillageRefsMatch(t, doc, fixture.ExpectedVillageRef)
	assertTestsWorkflowTracksE2EChanges(t, fixture)
	assertTestsWorkflowPostMergeEvidence(t, fixture)
}

// assertE2EWorkflowPinsThePodmanDriverRunner pins the warm-stack driver's runner.
// The harness provisions an amd64-only Village stack and needs rootless podman,
// which the self-hosted container pool cannot provide: a pool landing leaves the
// harness t.Skip()ing and the fail-closed assertion failing with no coverage
// (release PR run 35268401677). The driver therefore runs directly on the amd64
// Blacksmith runner, has no route through determine-runner, and is never pinned
// to an arm64 label. Expectations live in testdata/workflows/e2e_contract.yaml.
func assertE2EWorkflowPinsThePodmanDriverRunner(t *testing.T, doc *yaml.Node, fixture e2eWorkflowContractFixture) {
	t.Helper()
	jobs := yamlMappingValue(doc, "jobs")
	job := yamlMappingValue(jobs, "e2e")
	if job == nil {
		t.Fatal("e2e: workflow must define jobs.e2e")
	}
	runsOn := yamlMappingValue(job, "runs-on")
	if runsOn == nil || runsOn.Value != fixture.E2E.DriverRunner {
		got := "<missing>"
		if runsOn != nil {
			got = runsOn.Value
		}
		t.Fatalf("e2e: jobs.e2e runs-on = %s, want the pinned amd64 runner %q", got, fixture.E2E.DriverRunner)
	}
	if strings.Contains(runsOn.Value, fixture.E2E.DriverForbiddenRunner) {
		t.Fatalf("e2e: jobs.e2e runs-on = %q must not match %q; the warm-stack harness skips on an arm64 runner", runsOn.Value, fixture.E2E.DriverForbiddenRunner)
	}
	for _, need := range workflowNeedsValues(yamlMappingValue(job, "needs")) {
		if need == fixture.E2E.DriverForbiddenRouter {
			t.Fatalf("e2e: jobs.e2e must not depend on %q; the podman driver cannot run on the self-hosted container pool", need)
		}
	}
	if yamlMappingValue(jobs, fixture.E2E.DriverForbiddenRouter) != nil {
		t.Fatalf("e2e: workflow must not define a %q router; the podman driver runs directly on %q", fixture.E2E.DriverForbiddenRouter, fixture.E2E.DriverRunner)
	}
}

func assertReleaseE2EWorkflowContract(t *testing.T) {
	t.Helper()
	fixture := loadE2EWorkflowContractFixture(t)
	workflowPath := filepath.Join(releaseWorkflowRepoRoot(t), ".github", "workflows", "release-e2e.yml")
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("release-e2e: read workflow contract %s: %v", workflowPath, err)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatalf("release-e2e: parse workflow YAML: %v", err)
	}
	if len(root.Content) == 0 {
		t.Fatal("release-e2e: workflow YAML is empty")
	}
	doc := root.Content[0]
	on := yamlMappingValue(doc, "on")
	if on == nil || yamlMappingValue(on, "workflow_call") == nil {
		t.Fatal("release-e2e: workflow must expose on.workflow_call for release.yml to call")
	}
	jobs := yamlMappingValue(doc, "jobs")
	if jobs == nil {
		t.Fatal("release-e2e: workflow must define jobs")
	}
	job := yamlMappingValue(jobs, defaults.ReleaseE2EWorkflowJob)
	if job == nil {
		t.Fatalf("release-e2e: workflow must define job named exactly %q", defaults.ReleaseE2EWorkflowJob)
	}
	if yamlMappingValue(job, "if") != nil {
		t.Fatalf("release-e2e: jobs.%s must not have an if condition; it must run whenever release.yml calls it", defaults.ReleaseE2EWorkflowJob)
	}
	runsOn := yamlMappingValue(job, "runs-on")
	if runsOn == nil || runsOn.Value != routedRunnerExpression {
		got := "<missing>"
		if runsOn != nil {
			got = runsOn.Value
		}
		t.Fatalf("release-e2e: jobs.%s runs-on = %s, want %s so the amd64-only warm-stack driver runs on the routed runner", defaults.ReleaseE2EWorkflowJob, got, routedRunnerExpression)
	}
	steps := yamlMappingValue(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatalf("release-e2e: jobs.%s must have a steps sequence", defaults.ReleaseE2EWorkflowJob)
	}
	stepNodes := steps.Content
	parity := workflowStepRun(t, stepNodes, fixture.Release.ParityStep)
	if !strings.Contains(parity, fixture.Release.ParityRunContains) {
		t.Fatalf("release-e2e: parity step must run %q", fixture.Release.ParityRunContains)
	}
	assertWorkflowStepEnv(t, stepNodes, fixture.Release.ParityStep, fixture.Release.ParityEnv)
	driver := workflowStepRun(t, stepNodes, fixture.Release.DriverStep)
	assertWorkflowStepEnv(t, stepNodes, fixture.Release.DriverStep, fixture.Release.DriverEnv)
	for _, want := range fixture.Release.DriverContains {
		if !strings.Contains(driver, want) {
			t.Fatalf("release-e2e: driver step %q missing %q", fixture.Release.DriverStep, want)
		}
	}
	for _, want := range fixture.Release.OutputGuards {
		if !strings.Contains(driver, want) {
			t.Fatalf("release-e2e: driver step %q missing output guard %q", fixture.Release.DriverStep, want)
		}
	}
	assertStepBefore(t, stepNodes, fixture.Release.ParityStep, fixture.Release.DriverStep)
	goTestSteps := 0
	for _, step := range steps.Content {
		run := yamlMappingValue(step, "run")
		if run != nil && strings.Contains(run.Value, "go test") && strings.Contains(run.Value, "TestReleasePerDistro") {
			goTestSteps++
		}
	}
	if goTestSteps != 1 {
		t.Fatalf("release-e2e: jobs.%s must have exactly one go test driver step for TestReleasePerDistro, found %d", defaults.ReleaseE2EWorkflowJob, goTestSteps)
	}
}

func assertWorkflowVillageRefsMatch(t *testing.T, e2eDoc *yaml.Node, expected string) {
	t.Helper()
	releasePath := filepath.Join(releaseWorkflowRepoRoot(t), ".github", "workflows", "release-e2e.yml")
	releaseDoc := readWorkflowDoc(t, releasePath)
	e2eRef := workflowEnvValue(t, e2eDoc, "VILLAGE_REF")
	releaseRef := workflowEnvValue(t, releaseDoc, "VILLAGE_REF")
	if e2eRef == "" || releaseRef == "" || e2eRef != releaseRef || e2eRef != expected || releaseRef != expected {
		t.Fatalf("e2e: VILLAGE_REF pins must equal exact accepted fixture SHA %q; e2e=%q release-e2e=%q", expected, e2eRef, releaseRef)
	}
	// The pin only matters if the checkout reads it: a step that hard-codes its
	// own ref would check out another Village while VILLAGE_REF still agrees.
	assertVillageCheckoutReadsPin(t, "e2e.yml", e2eDoc)
	assertVillageCheckoutReadsPin(t, "release-e2e.yml", releaseDoc)
}

const (
	// villageCheckoutRepository is the repository the E2E workflows check out
	// as the companion Village backend.
	villageCheckoutRepository = "peasant-labs/village"
	// villageCheckoutRef is the one ref expression the Village checkout may
	// carry: the workflow's VILLAGE_REF pin.
	villageCheckoutRef = "${{ env.VILLAGE_REF }}"
)

// assertVillageCheckoutReadsPin requires the workflow to check out Village in
// exactly one step, and that step to take its ref from env.VILLAGE_REF.
func assertVillageCheckoutReadsPin(t *testing.T, workflow string, doc *yaml.Node) {
	t.Helper()
	jobs := yamlMappingValue(doc, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		t.Fatalf("e2e: %s must define jobs", workflow)
	}
	var refs []string
	for i := 1; i < len(jobs.Content); i += 2 {
		steps := yamlMappingValue(jobs.Content[i], "steps")
		if steps == nil || steps.Kind != yaml.SequenceNode {
			continue
		}
		for _, step := range steps.Content {
			with := yamlMappingValue(step, "with")
			repository := yamlMappingValue(with, "repository")
			if repository == nil || repository.Value != villageCheckoutRepository {
				continue
			}
			ref := yamlMappingValue(with, "ref")
			if ref == nil {
				refs = append(refs, "<missing>")
				continue
			}
			refs = append(refs, ref.Value)
		}
	}
	if len(refs) != 1 {
		t.Fatalf("e2e: %s checks out %s in %d steps, want exactly one", workflow, villageCheckoutRepository, len(refs))
	}
	if refs[0] != villageCheckoutRef {
		t.Fatalf("e2e: %s checks out %s at ref %q, want %q so the checkout follows the VILLAGE_REF pin", workflow, villageCheckoutRepository, refs[0], villageCheckoutRef)
	}
}

func assertTestsWorkflowTracksE2EChanges(t *testing.T, fixture e2eWorkflowContractFixture) {
	t.Helper()
	path := filepath.Join(releaseWorkflowRepoRoot(t), ".github", "workflows", "tests.yml")
	doc := readWorkflowDoc(t, path)
	on := yamlMappingValue(doc, "on")
	for _, trigger := range fixture.TestsWorkflow.Triggers {
		if yamlMappingValue(on, trigger) == nil {
			t.Fatalf("e2e: tests workflow missing trigger %s", trigger)
		}
	}
	changes := yamlMappingValue(yamlMappingValue(doc, "jobs"), "changes")
	steps := yamlMappingValue(changes, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatal("e2e: tests workflow changes job must define steps")
	}
	diff := workflowStepRun(t, steps.Content, "Classify changed paths")
	for _, want := range fixture.TestsWorkflow.RequiredPaths {
		if !strings.Contains(diff, want) {
			t.Fatalf("e2e: tests workflow changes job missing %q", want)
		}
	}
}

// assertTestsWorkflowPostMergeEvidence pins the post-merge probe: the job runs
// only on pushes, reads the checks and pull request APIs, publishes the `skip`
// output from the tool step, and the `check` job gates on that output while
// still depending on the probe job.
func assertTestsWorkflowPostMergeEvidence(t *testing.T, fixture e2eWorkflowContractFixture) {
	t.Helper()
	expect := fixture.TestsWorkflow.PostMergeEvidence
	path := filepath.Join(releaseWorkflowRepoRoot(t), ".github", "workflows", "tests.yml")
	doc := readWorkflowDoc(t, path)
	jobs := yamlMappingValue(doc, "jobs")
	probe := yamlMappingValue(jobs, expect.Job)
	if probe == nil {
		t.Fatalf("e2e: tests workflow has no %q job", expect.Job)
	}
	if got := yamlMappingValue(probe, "if"); got == nil || !strings.Contains(got.Value, expect.JobIfCondition) {
		t.Fatalf("e2e: tests workflow job %s if = %v, want it to contain %q", expect.Job, got, expect.JobIfCondition)
	}
	permissions := yamlMappingValue(probe, "permissions")
	for _, want := range expect.RequiredPermissions {
		if got := yamlMappingValue(permissions, want.Key); got == nil || got.Value != want.Value {
			t.Fatalf("e2e: tests workflow job %s permissions.%s = %v, want %q", expect.Job, want.Key, got, want.Value)
		}
	}
	if got := yamlMappingValue(yamlMappingValue(probe, "outputs"), expect.Output); got == nil || !strings.Contains(got.Value, "steps."+expect.StepID+".outputs") {
		t.Fatalf("e2e: tests workflow job %s outputs.%s = %v, want it to reference steps.%s.outputs", expect.Job, expect.Output, got, expect.StepID)
	}
	steps := yamlMappingValue(probe, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatalf("e2e: tests workflow job %s must define a steps sequence", expect.Job)
	}
	if run := workflowStepRun(t, steps.Content, expect.Step); !strings.Contains(run, expect.Command) {
		t.Fatalf("e2e: tests workflow step %q run does not invoke %q", expect.Step, expect.Command)
	}
	check := yamlMappingValue(jobs, "check")
	if check == nil {
		t.Fatal("e2e: tests workflow has no check job")
	}
	needFound := false
	for _, need := range workflowNeedsValues(yamlMappingValue(check, "needs")) {
		if need == expect.CheckNeeds {
			needFound = true
		}
	}
	if !needFound {
		t.Fatalf("e2e: tests workflow check job must need %q", expect.CheckNeeds)
	}
	if got := yamlMappingValue(check, "if"); got == nil || !strings.Contains(got.Value, "needs."+expect.Job+".outputs."+expect.Output) {
		t.Fatalf("e2e: tests workflow check job if = %v, want it to gate on needs.%s.outputs.%s", got, expect.Job, expect.Output)
	}
}

func readWorkflowDoc(t *testing.T, path string) *yaml.Node {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("e2e: read workflow %s: %v", path, err)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatalf("e2e: parse workflow %s: %v", path, err)
	}
	if len(root.Content) == 0 {
		t.Fatalf("e2e: workflow %s is empty", path)
	}
	return root.Content[0]
}

func workflowEnvValue(t *testing.T, doc *yaml.Node, key string) string {
	t.Helper()
	env := yamlMappingValue(doc, "env")
	value := yamlMappingValue(env, key)
	if value == nil {
		t.Fatalf("e2e: workflow env missing %s", key)
	}
	return value.Value
}

func yamlMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func assertYAMLMappingValue(t *testing.T, node *yaml.Node, key, want, context string) {
	t.Helper()
	value := yamlMappingValue(node, key)
	if value == nil || value.Value != want {
		t.Fatalf("%s: %s = %v, want %q", context, key, value, want)
	}
}

func assertYAMLMappingExact(t *testing.T, node *yaml.Node, want []workflowEnvExpectation, context string) {
	t.Helper()
	if node == nil || node.Kind != yaml.MappingNode {
		t.Fatalf("%s: expected YAML mapping, got %v", context, node)
	}
	if len(node.Content) != 2*len(want) {
		t.Fatalf("%s: mapping has %d entries, want exactly %d", context, len(node.Content)/2, len(want))
	}
	for _, expectation := range want {
		assertYAMLMappingValue(t, node, expectation.Key, expectation.Value, context)
	}
}

func assertYAMLSequenceExact(t *testing.T, node *yaml.Node, want []string, context string) {
	t.Helper()
	if node == nil || node.Kind != yaml.SequenceNode {
		t.Fatalf("%s: expected YAML sequence, got %v", context, node)
	}
	if len(node.Content) != len(want) {
		t.Fatalf("%s: sequence has %d entries, want exactly %d", context, len(node.Content), len(want))
	}
	for i, expected := range want {
		if node.Content[i].Value != expected {
			t.Fatalf("%s: entry %d = %q, want %q", context, i, node.Content[i].Value, expected)
		}
	}
}

func yamlSequenceContains(node *yaml.Node, want string) bool {
	if node == nil || node.Kind != yaml.SequenceNode {
		return false
	}
	for _, item := range node.Content {
		if item.Value == want {
			return true
		}
	}
	return false
}

func assertReusableWorkflowCallerSecrets(t *testing.T) {
	t.Helper()
	fixture := loadE2EWorkflowContractFixture(t)
	for _, caller := range fixture.ReusableCallers {
		jobs := yamlMappingValue(readWorkflowDoc(t, filepath.Join(releaseWorkflowRepoRoot(t), caller.Workflow)), "jobs")
		for _, expectation := range caller.Jobs {
			job := yamlMappingValue(jobs, expectation.Job)
			if job == nil {
				t.Fatalf("%s: workflow must define reusable job %q", caller.Workflow, expectation.Job)
			}
			secrets := yamlMappingValue(job, "secrets")
			if calledWorkflowRoutesRunners(t, fixture, expectation) {
				token := yamlMappingValue(secrets, fixture.Router.SecretKey)
				if secrets == nil || secrets.Kind != yaml.MappingNode || len(secrets.Content) != 2 || token == nil || token.Value != runnerRoutingSecret {
					t.Fatalf("%s: reusable job %q must pass only the runner routing secret", caller.Workflow, expectation.Job)
				}
				continue
			}
			if secrets != nil {
				t.Fatalf("%s: reusable job %q must not declare a secrets mapping or scalar; %s does not route runners through the shared router", caller.Workflow, expectation.Job, expectation.Uses)
			}
		}
	}
}

// calledWorkflowRoutesRunners reports whether the reusable workflow that a
// caller job invokes defines a determine-runner job that calls the shared
// runner-router reusable workflow and maps the routing secret explicitly. Only
// those callers may pass the named runner routing secret.
func calledWorkflowRoutesRunners(t *testing.T, fixture e2eWorkflowContractFixture, expectation workflowJobPermissionsExpectation) bool {
	t.Helper()
	if !strings.HasPrefix(expectation.Uses, localWorkflowPrefix) {
		t.Fatalf("reusable job %q uses %q, which is not a local reusable workflow", expectation.Job, expectation.Uses)
	}
	path := filepath.Join(releaseWorkflowRepoRoot(t), ".github", "workflows", strings.TrimPrefix(expectation.Uses, localWorkflowPrefix))
	determineRunner := yamlMappingValue(yamlMappingValue(readWorkflowDoc(t, path), "jobs"), "determine-runner")
	if determineRunner == nil {
		return false
	}
	wantUses := fixture.Router.Workflow + "@" + fixture.Router.Ref
	uses := yamlMappingValue(determineRunner, "uses")
	if uses == nil || uses.Value != wantUses {
		t.Fatalf("%s: jobs.determine-runner.uses = %v, want the shared router %q; the inline router must be deleted", path, uses, wantUses)
	}
	token := yamlMappingValue(yamlMappingValue(determineRunner, "secrets"), fixture.Router.SecretKey)
	return token != nil && token.Value == runnerRoutingSecret
}

func e2eWorkflowSteps(t *testing.T, doc *yaml.Node) []*yaml.Node {
	t.Helper()
	jobs := yamlMappingValue(doc, "jobs")
	if jobs == nil {
		t.Fatal("e2e: workflow must define jobs")
	}
	job := yamlMappingValue(jobs, "e2e")
	if job == nil {
		t.Fatal("e2e: workflow must define jobs.e2e")
	}
	steps := yamlMappingValue(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatal("e2e: jobs.e2e must define a steps sequence")
	}
	return steps.Content
}

func workflowStepRun(t *testing.T, steps []*yaml.Node, name string) string {
	t.Helper()
	step := workflowStepNode(t, steps, name)
	run := yamlMappingValue(step, "run")
	if run == nil {
		t.Fatalf("e2e: step %q must have a run script", name)
	}
	return run.Value
}

func workflowStepNode(t *testing.T, steps []*yaml.Node, name string) *yaml.Node {
	t.Helper()
	for _, step := range steps {
		stepName := yamlMappingValue(step, "name")
		if stepName == nil || stepName.Value != name {
			continue
		}
		return step
	}
	t.Fatalf("e2e: missing workflow step %q", name)
	return nil
}

func workflowStepEnvValue(t *testing.T, steps []*yaml.Node, stepName, key string) string {
	t.Helper()
	for _, step := range steps {
		name := yamlMappingValue(step, "name")
		if name == nil || name.Value != stepName {
			continue
		}
		env := yamlMappingValue(step, "env")
		value := yamlMappingValue(env, key)
		if value == nil {
			t.Fatalf("e2e: step %q env missing %s", stepName, key)
		}
		return value.Value
	}
	t.Fatalf("e2e: missing workflow step %q", stepName)
	return ""
}

func assertWorkflowStepEnv(t *testing.T, steps []*yaml.Node, stepName string, want workflowEnvExpectation) {
	t.Helper()
	got := workflowStepEnvValue(t, steps, stepName, want.Key)
	if got != want.Value {
		t.Fatalf("e2e: step %q env %s = %q, want %q", stepName, want.Key, got, want.Value)
	}
}

func assertStepBefore(t *testing.T, steps []*yaml.Node, before, after string) {
	t.Helper()
	beforeIndex, afterIndex := -1, -1
	for i, step := range steps {
		name := yamlMappingValue(step, "name")
		if name == nil {
			continue
		}
		switch name.Value {
		case before:
			beforeIndex = i
		case after:
			afterIndex = i
		}
	}
	if beforeIndex < 0 || afterIndex < 0 {
		t.Fatalf("e2e: cannot compare step order, %q index=%d %q index=%d", before, beforeIndex, after, afterIndex)
	}
	if beforeIndex >= afterIndex {
		t.Fatalf("e2e: workflow step %q must run before %q", before, after)
	}
}

func releaseWorkflowRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("release-e2e: getwd: %v", err)
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && strings.Contains(string(data), "module github.com/peasant-labs/peasant") {
			return dir
		}
		if parent := filepath.Dir(dir); parent == dir {
			t.Fatalf("release-e2e: cannot locate peasant repository root from %s", wd)
		}
	}
}

//go:embed testdata/workflows/private-install.yaml
var privateInstallFixture []byte

type privateWorkflow struct {
	Jobs map[string]struct {
		Steps []struct {
			Name string `yaml:"name"`
			Run  string `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}
type privateInstallConfig struct {
	Prefix   string `yaml:"prefix_pattern"`
	Install  string `yaml:"install_pattern"`
	Path     string `yaml:"path_pattern"`
	Workflow string `yaml:"workflow"`
	Job      string `yaml:"job"`
	Step     string `yaml:"step"`
}

// TestWorkflowPrivateNpmInstall verifies the pinned private-prefix npm install
// and GITHUB_PATH wiring on tests.yml; the repo-wide global-npm scan is owned
// by release-intent check-workflows.
func TestWorkflowPrivateNpmInstall(t *testing.T) {
	t.Parallel()
	var f privateInstallConfig
	decoder := yaml.NewDecoder(bytes.NewReader(privateInstallFixture))
	decoder.KnownFields(true)
	if err := decoder.Decode(&f); err != nil {
		t.Fatal(err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("private-install fixture must have exact EOF: %v", err)
	}
	if f.Prefix == "" || f.Install == "" || f.Path == "" || f.Workflow == "" || f.Job == "" || f.Step == "" {
		t.Fatalf("private-install fixture is incomplete: %+v", f)
	}
	continuation := regexp.MustCompile(`\\\n\s*`)
	normalize := func(s string) string { return continuation.ReplaceAllString(s, " ") }
	data, err := os.ReadFile(filepath.Join(releaseWorkflowRepoRoot(t), ".github", "workflows", f.Workflow))
	if err != nil {
		t.Fatal(err)
	}
	var doc privateWorkflow
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var target []string
	if job, ok := doc.Jobs[f.Job]; ok {
		for _, step := range job.Steps {
			if step.Name == f.Step {
				target = append(target, normalize(step.Run))
			}
		}
	}
	if len(target) != 1 {
		t.Fatalf("%s job %s: found %d install steps, want 1", f.Workflow, f.Job, len(target))
	}
	for _, pattern := range []string{f.Prefix, f.Install, f.Path} {
		if !regexp.MustCompile(pattern).MatchString(target[0]) {
			t.Errorf("%s job %s step %s lacks private install invariant %q", f.Workflow, f.Job, f.Step, pattern)
		}
	}
}
