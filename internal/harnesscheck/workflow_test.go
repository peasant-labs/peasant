package harnesscheck

import (
	"os"
	"strings"
	"testing"
)

const harnessDriftWorkflowPath = "../../.github/workflows/harness-drift.yml"

func TestHarnessDriftWorkflowContract(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(harnessDriftWorkflowPath)
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(data)
	for _, required := range []string{
		"schedule:",
		"workflow_dispatch:",
		"force_all:",
		"stage one - resolve releases",
		"stage two - lane",
		"stage four - reporter",
		"runs-on: ubuntu-latest",
		"peasant-harness-test:lane lane-run",
		"--corpus-fs /harness",
		"stage one runs",
		"HARNESS_DRIFT_CANARY_READY",
		"permissions:\n      contents: read",
		"secrets.HARNESS_DRIFT_TOKEN",
	} {
		if !strings.Contains(strings.ToLower(workflow), strings.ToLower(required)) {
			t.Fatalf("workflow lacks %q", required)
		}
	}
	for _, forbidden := range []string{
		"gh pr merge",
		"merge-async",
		"pulls/merge",
		"git push",
		"contents: write",
		"pull-requests: write",
		"issues: write",
		"github.token",
	} {
		if strings.Contains(workflow, forbidden) {
			t.Fatalf("workflow contains forbidden merge/default-branch write %q", forbidden)
		}
	}
	// Stage one must not carry a secret reference.
	watchStart := strings.Index(workflow, "  watch:")
	laneStart := strings.Index(workflow, "  lane:")
	if watchStart < 0 || laneStart < 0 || laneStart <= watchStart {
		t.Fatal("workflow job layout is not watch then lane")
	}
	if strings.Contains(workflow[watchStart:laneStart], "secrets.") {
		t.Fatal("stage one references a secret")
	}
	if !strings.Contains(workflow[watchStart:laneStart], "HARNESS_DRIFT_CANARY_READY") {
		t.Fatal("stage one is not gated on the canary credential readiness decision")
	}
	// Every job keeps the default token read-only and the reporter uses the
	// dedicated fine-grained token secret instead.
	reportStart := strings.Index(workflow, "  report:")
	if reportStart < 0 || reportStart <= laneStart {
		t.Fatal("workflow lacks the reporter job after lane")
	}
	if !strings.Contains(workflow[reportStart:], "secrets.HARNESS_DRIFT_TOKEN") {
		t.Fatal("reporter job does not use the dedicated reporter token secret")
	}
	if !strings.Contains(workflow[reportStart:], "always()") {
		t.Fatal("reporter does not run when a sibling lane job fails")
	}
}
