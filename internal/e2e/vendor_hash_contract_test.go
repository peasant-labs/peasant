package e2e

import (
	"bytes"
	_ "embed"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/workflows/vendor_hash_contract.yaml
var vendorHashContractBytes []byte

//go:embed testdata/workflows/vendor_hash_contract_cases.manifest.yaml
var vendorHashContractManifest []byte

type vendorHashContractFixture struct {
	WorkflowFile        string                   `yaml:"workflow_file"`
	ClassifierJob       string                   `yaml:"classifier_job"`
	DiffStepID          string                   `yaml:"diff_step_id"`
	GomodOutputName     string                   `yaml:"gomod_output_name"`
	GomodOutputExpr     string                   `yaml:"gomod_output_expr"`
	VendorHashJob       string                   `yaml:"vendor_hash_job"`
	VendorHashIf        string                   `yaml:"vendor_hash_if"`
	VendorHashStep      string                   `yaml:"vendor_hash_step"`
	ContinueOnErrorExpr string                   `yaml:"continue_on_error_expr"`
	Cases               []vendorHashContractCase `yaml:"cases"`
}

type vendorHashContractCase struct {
	Name                    string   `yaml:"name"`
	Event                   string   `yaml:"event"`
	Release                 string   `yaml:"release"`
	ChangedPaths            []string `yaml:"changed_paths"`
	ExpectedCode            string   `yaml:"expected_code"`
	ExpectedGomod           string   `yaml:"expected_gomod"`
	ExpectedContinueOnError bool     `yaml:"expected_continue_on_error"`
}

func loadVendorHashContractFixture(t *testing.T) vendorHashContractFixture {
	t.Helper()
	var fixture vendorHashContractFixture
	decoder := yaml.NewDecoder(bytes.NewReader(vendorHashContractBytes))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("vendor-hash contract: parse fixture: %v", err)
	}
	return fixture
}

// TestVendorHashContract pins the changes.outputs.gomod classifier and
// vendor-hash continue-on-error gating in .github/workflows/tests.yml, then
// executes the real Classify changed paths step and evaluates the real
// continue-on-error expression for each fixture case.
func TestVendorHashContract(t *testing.T) {
	t.Parallel()
	requireVerdictTools(t)
	fixture := loadVendorHashContractFixture(t)
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	requireVerdictCaseNames(t, vendorHashContractManifest, names, "vendor-hash contract cases")

	root := releaseWorkflowRepoRoot(t)
	doc := readWorkflowDoc(t, filepath.Join(root, fixture.WorkflowFile))
	jobs := yamlMappingValue(doc, "jobs")
	if jobs == nil {
		t.Fatalf("vendor-hash contract: %s has no jobs", fixture.WorkflowFile)
	}

	classifier := yamlMappingValue(jobs, fixture.ClassifierJob)
	if classifier == nil {
		t.Fatalf("vendor-hash contract: jobs.%s is missing", fixture.ClassifierJob)
	}
	outputs := yamlMappingValue(classifier, "outputs")
	if got := verdictScalar(outputs, fixture.GomodOutputName); got != fixture.GomodOutputExpr {
		t.Fatalf("jobs.%s.outputs.%s = %q, want %q", fixture.ClassifierJob, fixture.GomodOutputName, got, fixture.GomodOutputExpr)
	}
	diffStep := verdictJobStepByID(t, jobs, fixture.ClassifierJob, fixture.DiffStepID)
	diffScript := verdictScalar(diffStep, "run")
	if diffScript == "" {
		t.Fatalf("vendor-hash contract: jobs.%s step %s has no run script", fixture.ClassifierJob, fixture.DiffStepID)
	}

	vhJob := yamlMappingValue(jobs, fixture.VendorHashJob)
	if vhJob == nil {
		t.Fatalf("vendor-hash contract: jobs.%s is missing", fixture.VendorHashJob)
	}
	if got := normalizeCondition(verdictScalar(vhJob, "if")); got != fixture.VendorHashIf {
		t.Fatalf("jobs.%s.if = %q, want %q", fixture.VendorHashJob, got, fixture.VendorHashIf)
	}
	vhSteps := yamlMappingValue(vhJob, "steps")
	if vhSteps == nil {
		t.Fatalf("vendor-hash contract: jobs.%s has no steps", fixture.VendorHashJob)
	}
	vhStep := workflowStepNode(t, vhSteps.Content, fixture.VendorHashStep)
	coeRaw := verdictScalar(vhStep, "continue-on-error")
	if coeRaw != fixture.ContinueOnErrorExpr {
		t.Fatalf("jobs.%s step %q continue-on-error = %q, want %q", fixture.VendorHashJob, fixture.VendorHashStep, coeRaw, fixture.ContinueOnErrorExpr)
	}
	coeExpr := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(coeRaw), "${{"), "}}"))

	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			runnerTemp := filepath.Join(dir, "runner")
			if err := os.Mkdir(runnerTemp, 0o755); err != nil {
				t.Fatal(err)
			}
			// Stub git answers `fetch` and writes NUL-delimited changed_paths
			// for `diff --name-only -z`.
			gitStub := `case "$1" in
  fetch) return 0 ;;
  diff)
    if [ -n "$STUB_CHANGED_PATHS" ]; then
      printf '%s\0' $STUB_CHANGED_PATHS
    fi
    return 0
    ;;
  *) return 97 ;;
esac`
			outputFile := filepath.Join(dir, "diff.out")
			env := append(os.Environ(),
				"BASH_FUNC_git%%=() {\n  "+gitStub+"\n}",
				"STUB_CHANGED_PATHS="+strings.Join(c.ChangedPaths, " "),
				"RUNNER_TEMP="+runnerTemp,
				"GITHUB_OUTPUT="+outputFile,
				"EVENT="+c.Event,
				"BASE="+verdictStubBase,
				"HEAD="+verdictStubHead,
				"RELEASE="+c.Release,
			)
			exit, out := runVerdictStep(t, diffScript, root, env)
			if exit != 0 {
				t.Fatalf("diff step exit = %d:\n%s", exit, out)
			}
			got := readVerdictStepOutputs(t, outputFile)
			if got["code"] != c.ExpectedCode {
				t.Errorf("code = %q, want %q", got["code"], c.ExpectedCode)
			}
			if got["gomod"] != c.ExpectedGomod {
				t.Errorf("gomod = %q, want %q", got["gomod"], c.ExpectedGomod)
			}

			state := map[string]string{
				"needs.changes.outputs.release": c.Release,
				"needs.changes.outputs.gomod":   got["gomod"],
			}
			coe, err := evalVerdictMarkerCondition(coeExpr, state)
			if err != nil {
				t.Fatalf("evaluate continue-on-error %q: %v", coeExpr, err)
			}
			if coe != c.ExpectedContinueOnError {
				t.Errorf("continue-on-error = %t, want %t (release=%s, gomod=%s)", coe, c.ExpectedContinueOnError, c.Release, got["gomod"])
			}
		})
	}
}
