package harnesscheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// CanaryDeclaration is one harness's canary script declaration. The required
// feature list is the whole of the job completion predicate: a script that
// exits zero without producing every declared feature is a no-result job.
type CanaryDeclaration struct {
	Harness          string                  `yaml:"harness"`
	Script           string                  `yaml:"script"`
	RequiredFeatures []string                `yaml:"required_features"`
	FeatureEvidence  map[string]FeatureProbe `yaml:"feature_evidence"`
	Budget           CanaryBudget            `yaml:"budget"`
	ModelCallType    string                  `yaml:"model_call_type"`
}

// FeatureProbe is the deterministic evidence a declared feature produces.
type FeatureProbe struct {
	PathGlob string `yaml:"path_glob"`
	Contains string `yaml:"contains,omitempty"`
}

// CanaryBudget bounds one job. It is enforced by the runner, never advisory.
type CanaryBudget struct {
	MaxWallSeconds int `yaml:"max_wall_seconds"`
	MaxModelCalls  int `yaml:"max_model_calls"`
}

// ParseCanaryDeclaration validates one declaration.
func ParseCanaryDeclaration(data []byte, harness string) (CanaryDeclaration, error) {
	var declaration CanaryDeclaration
	if err := unmarshalYAMLStrict(data, &declaration); err != nil {
		return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s: %w", harness, err)
	}
	if declaration.Harness != harness {
		return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s names harness %q", harness, declaration.Harness)
	}
	if strings.TrimSpace(declaration.Script) == "" {
		return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s has no script", harness)
	}
	if len(declaration.RequiredFeatures) == 0 {
		return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s declares no required_features", harness)
	}
	seen := make(map[string]bool)
	for _, feature := range declaration.RequiredFeatures {
		if strings.TrimSpace(feature) == "" {
			return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s has a blank required feature", harness)
		}
		if seen[feature] {
			return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s repeats feature %q", harness, feature)
		}
		seen[feature] = true
		probe, ok := declaration.FeatureEvidence[feature]
		if !ok || strings.TrimSpace(probe.PathGlob) == "" {
			return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s has no feature_evidence path_glob for %q", harness, feature)
		}
	}
	if declaration.Budget.MaxWallSeconds <= 0 || declaration.Budget.MaxModelCalls <= 0 {
		return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s requires a positive budget max_wall_seconds and max_model_calls", harness)
	}
	if strings.TrimSpace(declaration.ModelCallType) == "" {
		return CanaryDeclaration{}, fmt.Errorf("canary declaration for %s requires model_call_type", harness)
	}
	return declaration, nil
}

// LoadCanary loads one declaration and its script path from a canaries FS
// rooted so that canaries/<harness>/canary.yaml is valid.
func LoadCanary(canariesFS fs.FS, harness string) (CanaryDeclaration, string, error) {
	dir := path.Join("canaries", harness)
	data, err := fs.ReadFile(canariesFS, path.Join(dir, "canary.yaml"))
	if err != nil {
		return CanaryDeclaration{}, "", fmt.Errorf("canary %s: read declaration: %w", harness, err)
	}
	declaration, err := ParseCanaryDeclaration(data, harness)
	if err != nil {
		return CanaryDeclaration{}, "", err
	}
	scriptPath := path.Join(dir, declaration.Script)
	if _, err := fs.Stat(canariesFS, scriptPath); err != nil {
		return CanaryDeclaration{}, "", fmt.Errorf("canary %s: script %q is missing: %w", harness, declaration.Script, err)
	}
	return declaration, scriptPath, nil
}

// CanaryJobRequest is one canary job invocation.
type CanaryJobRequest struct {
	Harness     string
	Version     string
	Job         string
	JobDir      string
	Declaration CanaryDeclaration
	Script      string
}

// CanaryRunResult is what the runner observed of one script execution.
type CanaryRunResult struct {
	ExitCode     int
	TimedOut     bool
	BudgetReason string
	Detail       string
	Err          error
}

// CanaryRunner executes one canary script. Production uses ExecCanaryRunner;
// tests inject a stub harness that writes fixed session bytes.
type CanaryRunner interface {
	RunCanary(ctx context.Context, request CanaryJobRequest) CanaryRunResult
}

// ExecCanaryRunner runs the canary script as a child process. The job dir is
// the process HOME and harness config root; the installed release on PATH is
// the only thing the two jobs do not share.
type ExecCanaryRunner struct{}

// RunCanary implements CanaryRunner.
func (ExecCanaryRunner) RunCanary(ctx context.Context, request CanaryJobRequest) CanaryRunResult {
	budget := time.Duration(request.Declaration.Budget.MaxWallSeconds) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	enforcedCtx, cancelEnforced := context.WithCancel(runCtx)
	defer cancelEnforced()
	command := exec.CommandContext(enforcedCtx, "bash", request.Script)
	command.Dir = request.JobDir
	command.Env = append(os.Environ(),
		"HOME="+request.JobDir,
		"HARNESS_VERSION="+request.Version,
		"HARNESS_JOB="+request.Job,
		"CLAUDE_CONFIG_DIR="+filepath.Join(request.JobDir, ".claude"),
		"CODEX_HOME="+filepath.Join(request.JobDir, ".codex"),
	)
	configureCanaryProcess(command)
	var exceeded atomic.Bool
	stopPoll := make(chan struct{})
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopPoll:
				return
			case <-ticker.C:
				calls, err := countModelCalls(request.Harness, request.JobDir, request.Declaration.ModelCallType)
				if err == nil && calls > request.Declaration.Budget.MaxModelCalls {
					exceeded.Store(true)
					cancelEnforced()
					return
				}
			}
		}
	}()
	output, err := command.CombinedOutput()
	close(stopPoll)
	result := CanaryRunResult{}
	if detail := canaryOutputTail(output); detail != "" {
		result.Detail = detail
	}
	if exceeded.Load() {
		result.BudgetReason = "model call budget exceeded"
		result.Err = fmt.Errorf("model call budget exceeded")
		return result
	}
	if runCtx.Err() != nil && ctx.Err() == nil {
		result.TimedOut = true
		result.Err = fmt.Errorf("canary job %s wall budget %ds exceeded", request.Job, request.Declaration.Budget.MaxWallSeconds)
		return result
	}
	if err != nil {
		result.Err = err
		if exitErr, ok := err.(*exec.ExitError); ok {
			result.ExitCode = exitErr.ExitCode()
		} else {
			result.ExitCode = 1
		}
	}
	return result
}

// EvaluateCanaryJob judges one completed script run against the declaration:
// wall and model-call budget plus every declared feature evidence probe. It
// returns a job record and whether the job completed.
func EvaluateCanaryJob(request CanaryJobRequest, run CanaryRunResult) (JobRecord, bool) {
	if run.BudgetReason != "" {
		return JobRecord{Status: JobStatusNoResult, Reason: run.BudgetReason}, false
	}
	if run.TimedOut {
		return JobRecord{Status: JobStatusNoResult, Reason: "wall budget exceeded"}, false
	}
	if run.Err != nil || run.ExitCode != 0 {
		reason := "script exited non-zero"
		if run.ExitCode != 0 {
			reason = fmt.Sprintf("script exited non-zero (%d)", run.ExitCode)
		} else if run.Err != nil {
			reason = "script failed to run"
		}
		if run.Detail != "" {
			reason += ": " + run.Detail
		}
		return JobRecord{Status: JobStatusNoResult, Reason: reason}, false
	}
	calls, err := countModelCalls(request.Harness, request.JobDir, request.Declaration.ModelCallType)
	if err != nil {
		return JobRecord{Status: JobStatusNoResult, Reason: "could not count model calls: " + err.Error()}, false
	}
	if calls > request.Declaration.Budget.MaxModelCalls {
		return JobRecord{Status: JobStatusNoResult, Reason: fmt.Sprintf("model call budget exceeded: %d > %d", calls, request.Declaration.Budget.MaxModelCalls)}, false
	}
	var missing []string
	for _, feature := range request.Declaration.RequiredFeatures {
		probe := request.Declaration.FeatureEvidence[feature]
		matched, err := probeMatches(request.JobDir, probe)
		if err != nil {
			return JobRecord{Status: JobStatusNoResult, Reason: fmt.Sprintf("feature evidence %q failed: %v", feature, err)}, false
		}
		if !matched {
			missing = append(missing, feature)
		}
	}
	if len(missing) > 0 {
		return JobRecord{Status: JobStatusNoResult, Reason: "declared feature absent: " + strings.Join(missing, ", ")}, false
	}
	return JobRecord{Status: JobStatusComplete, Features: append([]string(nil), request.Declaration.RequiredFeatures...)}, true
}

func countModelCalls(harness, jobDir, modelCallType string) (int, error) {
	sessionRoot := CanarySessionRoot(harness, jobDir)
	if _, err := os.Stat(sessionRoot); os.IsNotExist(err) {
		return 0, nil
	}
	count := 0
	err := filepath.WalkDir(sessionRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var record struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(trimmed, &record) == nil && record.Type == modelCallType {
				count++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func probeMatches(jobDir string, probe FeatureProbe) (bool, error) {
	pattern, err := globToRegexp(probe.PathGlob)
	if err != nil {
		return false, err
	}
	matched := false
	err = filepath.WalkDir(jobDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || matched {
			return nil
		}
		relative, err := filepath.Rel(jobDir, p)
		if err != nil {
			return err
		}
		slashed := filepath.ToSlash(relative)
		if !pattern.MatchString(slashed) {
			return nil
		}
		if probe.Contains == "" {
			matched = true
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(probe.Contains)) {
			matched = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return matched, nil
}

func globToRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch glob[i] {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				i++
				if i+1 < len(glob) && glob[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(glob[i])))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// CanarySessionRoot returns the provider session directory a canary job wrote
// under its job directory.
func CanarySessionRoot(harness, jobDir string) string {
	switch harness {
	case harnessClaudeCode:
		return filepath.Join(jobDir, ".claude", "projects")
	case harnessCodex:
		return filepath.Join(jobDir, ".codex", "sessions")
	default:
		return jobDir
	}
}

// canaryOutputTail bounds script output for a job reason without copying an
// unbounded log into the verdict. Control characters are dropped.
func canaryOutputTail(output []byte) string {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return ""
	}
	if len(trimmed) > 240 {
		trimmed = trimmed[len(trimmed)-240:]
	}
	var b strings.Builder
	for _, r := range string(trimmed) {
		if r == '\n' || r == '\r' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
