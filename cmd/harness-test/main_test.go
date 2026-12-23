package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/harnesscheck"
	"github.com/peasant-labs/peasant/internal/ingest"
)

func TestLaneRunCorpusOnlyExitsZeroOnEmbeddedCorpus(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"lane-run", "--harness", "claude-code", "--control-version", "2.1.47", "--version", "2.2.0",
		"--work-root", work, "--corpus-only", "--run-id", "cli-test", "--image-digest", "sha256:test",
	}, &stdout, &stderr)
	if code != exitPassed {
		t.Fatalf("exit = %d, stderr:\n%s", code, stderr.String())
	}
	var verdict harnesscheck.Verdict
	if err := json.Unmarshal(stdout.Bytes(), &verdict); err != nil {
		t.Fatalf("stdout is not one JSON verdict: %v\n%s", err, stdout.String())
	}
	if verdict.Outcome != harnesscheck.RunPassed || verdict.Harness != string(ingest.HarnessClaudeCode) {
		t.Fatalf("verdict = %+v", verdict)
	}
	if !strings.Contains(stderr.String(), "harness claude-code: passed") {
		t.Fatalf("stderr lacks the human summary:\n%s", stderr.String())
	}
}

func TestCorpusAddRefusesHistoryWithoutReviewer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	session := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(session, []byte(`{"type":"user","version":"2.1.47","sessionId":"11111111-1111-4111-8111-111111111111","message":{"role":"user","content":"hello"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"corpus", "add", "--harness", "claude-code", "--session", session, "--capture-version", "2.1.47",
		"--corpus-dir", filepath.Join(dir, "corpus"),
	}, &stdout, &stderr)
	if code == exitPassed {
		t.Fatal("history fixture without --reviewed-by was accepted")
	}
	if !strings.Contains(stderr.String(), "reviewed-by") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestUnknownCommandExitsError(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"bogus"}, &stdout, &stderr); code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
}

func TestExitForOutcomeDistinguishesRunNames(t *testing.T) {
	t.Parallel()
	if got := exitForOutcome(harnesscheck.RunPassed); got != exitPassed {
		t.Fatalf("passed exit = %d", got)
	}
	if got := exitForOutcome(harnesscheck.RunDrift); got != exitDrift {
		t.Fatalf("drift exit = %d", got)
	}
	if got := exitForOutcome(harnesscheck.RunDefect); got != exitDefect {
		t.Fatalf("defect exit = %d", got)
	}
	if got := exitForOutcome(harnesscheck.RunInfrastructure); got != exitInfrastructure {
		t.Fatalf("infrastructure exit = %d", got)
	}
	if got := exitForOutcome(harnesscheck.RunName("unknown")); got != exitError {
		t.Fatalf("unknown exit = %d", got)
	}
}

func TestCheckRequiresExactlyOneVersionSelector(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"check", "--harness", string(ingest.HarnessClaudeCode)}, &stdout, &stderr); code != exitError {
		t.Fatalf("missing selector exit = %d, want %d", code, exitError)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), []string{"check", "--harness", string(ingest.HarnessClaudeCode), "--control", "--version", "2.2.0"}, &stdout, &stderr); code != exitError {
		t.Fatalf("both selectors exit = %d, want %d", code, exitError)
	}
}

func TestReportDoesNotPrintTokenInFlagErrors(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "super-secret-token")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"report", "--bogus"}, &stdout, &stderr); code != exitError {
		t.Fatalf("exit = %d", code)
	}
	if strings.Contains(stdout.String()+stderr.String(), "super-secret-token") {
		t.Fatalf("token leaked in flag output:\n%s\n%s", stdout.String(), stderr.String())
	}
}

func TestCheckRejectsCanaryWithCorpusOnly(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"check", "--harness", string(ingest.HarnessClaudeCode), "--control", "--canary", "--corpus-only"}, &stdout, &stderr); code != exitError {
		t.Fatalf("exit = %d, want error", code)
	}
	if !strings.Contains(stderr.String(), "mutually exclusive") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
