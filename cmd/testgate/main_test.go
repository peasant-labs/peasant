package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/testkit/testgate"
	"gopkg.in/yaml.v3"
)

// These tests freeze the CLI and environment contract of the gate:
// subcommands, flags, exit codes, budget/env precedence, and the
// INCONCLUSIVE-under-load verdict. Expected values live in testdata/*.yaml; the
// mutation cases prove each checker is not vacuous.

//go:embed testdata/cli_contract.yaml
var cliContractYAML []byte

//go:embed testdata/env_contract.yaml
var envContractYAML []byte

//go:embed testdata/subset_plan.yaml
var subsetPlanYAML []byte

type cliCheck struct {
	Name     string `yaml:"name"`
	Contains string `yaml:"contains"`
}

type cliMutation struct {
	Name     string `yaml:"name"`
	Check    string `yaml:"check"`
	Contains string `yaml:"contains"`
}

type cliContractFile struct {
	RequiredNames []string      `yaml:"required_names"`
	Checks        []cliCheck    `yaml:"checks"`
	Mutations     []cliMutation `yaml:"mutations"`
}

type budgetCase struct {
	Name            string `yaml:"name"`
	FileSeconds     int    `yaml:"file_seconds"`
	FileEnforcement string `yaml:"file_enforcement"`
	EnvSeconds      int    `yaml:"env_seconds"`
	WantPresent     bool   `yaml:"want_present"`
	WantSeconds     int    `yaml:"want_seconds"`
	WantBasis       string `yaml:"want_basis"`
	WantEnforcement string `yaml:"want_enforcement"`
}

type checkStartCase struct {
	Name        string `yaml:"name"`
	Value       string `yaml:"value"`
	WantPresent bool   `yaml:"want_present"`
}

type budgetVerdictCase struct {
	Name     string  `yaml:"name"`
	Present  bool    `yaml:"present"`
	CalL     float64 `yaml:"cal_l"`
	WallMS   int64   `yaml:"wall_ms"`
	Seconds  int     `yaml:"seconds"`
	Enforce  string  `yaml:"enforcement"`
	WantFail bool    `yaml:"want_fail"`
	WantWarn bool    `yaml:"want_warn"`
	WantNote string  `yaml:"want_note"`
}

type budgetModeCase struct {
	Name     string  `yaml:"name"`
	Subset   bool    `yaml:"subset"`
	Planned  int     `yaml:"planned"`
	Total    int     `yaml:"total"`
	Present  bool    `yaml:"present"`
	CalL     float64 `yaml:"cal_l"`
	WallMS   int64   `yaml:"wall_ms"`
	Seconds  int     `yaml:"seconds"`
	Enforce  string  `yaml:"enforcement"`
	WantFail bool    `yaml:"want_fail"`
	WantWarn bool    `yaml:"want_warn"`
	WantNote string  `yaml:"want_note"`
}

type envContractFile struct {
	RequiredNames      []string            `yaml:"required_names"`
	BudgetCases        []budgetCase        `yaml:"budget_cases"`
	CheckStartCases    []checkStartCase    `yaml:"check_start_cases"`
	BudgetVerdictCases []budgetVerdictCase `yaml:"budget_verdict_cases"`
	BudgetModeCases    []budgetModeCase    `yaml:"budget_mode_cases"`
}

type subsetPlanCase struct {
	Name                  string              `yaml:"name"`
	ModulePath            string              `yaml:"module_path"`
	InScopeImportPaths    []string            `yaml:"in_scope_import_paths"`
	ListedTests           map[string][]string `yaml:"listed_tests"`
	Registry              testgate.Registry   `yaml:"registry"`
	WantPackageDirs       []string            `yaml:"want_package_dirs"`
	WantMissingRegistered []string            `yaml:"want_missing_registered"`
}

type subsetPlanFile struct {
	RequiredNames []string         `yaml:"required_names"`
	Cases         []subsetPlanCase `yaml:"cases"`
}

func decodeContractFixture(data []byte, target any, source string) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode %s: %w", source, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s must contain exactly one YAML document, got %v", source, err)
	}
	return nil
}

func loadCLIContract(t *testing.T) cliContractFile {
	t.Helper()
	var file cliContractFile
	if err := decodeContractFixture(cliContractYAML, &file, "CLI contract fixture"); err != nil {
		t.Fatal(err)
	}
	if len(file.RequiredNames) == 0 {
		t.Fatal("CLI contract fixture declares no required_names manifest")
	}
	present := map[string]bool{}
	for _, c := range file.Checks {
		if c.Name == "" || present[c.Name] {
			t.Fatalf("CLI contract fixture has an empty or duplicate check %q", c.Name)
		}
		present[c.Name] = true
	}
	for _, m := range file.Mutations {
		if m.Name == "" || present[m.Name] {
			t.Fatalf("CLI contract fixture has an empty or duplicate name %q", m.Name)
		}
		present[m.Name] = true
	}
	for _, want := range file.RequiredNames {
		if !present[want] {
			t.Fatalf("required CLI contract %q is missing from the fixture", want)
		}
	}
	return file
}

func loadEnvContract(t *testing.T) envContractFile {
	t.Helper()
	var file envContractFile
	if err := decodeContractFixture(envContractYAML, &file, "env contract fixture"); err != nil {
		t.Fatal(err)
	}
	if len(file.RequiredNames) == 0 {
		t.Fatal("env contract fixture declares no required_names manifest")
	}
	names := map[string]bool{}
	collect := func(name string) {
		if name == "" || names[name] {
			t.Fatalf("env contract fixture has an empty or duplicate case %q", name)
		}
		names[name] = true
	}
	for _, c := range file.BudgetCases {
		collect(c.Name)
	}
	for _, c := range file.CheckStartCases {
		collect(c.Name)
	}
	for _, c := range file.BudgetVerdictCases {
		collect(c.Name)
	}
	for _, c := range file.BudgetModeCases {
		collect(c.Name)
	}
	for _, want := range file.RequiredNames {
		if !names[want] {
			t.Fatalf("required env contract %q is missing from the fixture", want)
		}
	}
	return file
}

func loadSubsetPlan(t *testing.T) subsetPlanFile {
	t.Helper()
	var file subsetPlanFile
	if err := decodeContractFixture(subsetPlanYAML, &file, "subset plan fixture"); err != nil {
		t.Fatal(err)
	}
	if len(file.RequiredNames) == 0 {
		t.Fatal("subset plan fixture declares no required_names manifest")
	}
	present := map[string]bool{}
	for _, c := range file.Cases {
		if c.Name == "" || present[c.Name] {
			t.Fatalf("subset plan fixture has an empty or duplicate case %q", c.Name)
		}
		present[c.Name] = true
	}
	for _, want := range file.RequiredNames {
		if !present[want] {
			t.Fatalf("required subset plan case %q is missing from the fixture", want)
		}
	}
	return file
}

// TestPlan_SubsetScoping proves a subset plan covers only the requested
// packages: a registry entry outside the scope is absent from the plan and is
// not reported missing, while an in-scope package that produced no listed tests
// is still reported missing.
func TestPlan_SubsetScoping(t *testing.T) {
	file := loadSubsetPlan(t)
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			dirs := map[string]bool{}
			for _, ip := range tc.InScopeImportPaths {
				dirs[testgate.PackageDir(tc.ModulePath, ip)] = true
			}
			scoped := testgate.ScopeRegistry(tc.Registry, dirs)
			plan, err := testgate.BuildPlan("", tc.ModulePath, tc.ListedTests, scoped)
			if err != nil {
				t.Fatalf("BuildPlan: %v", err)
			}
			gotDirs := make([]string, 0, len(plan.Packages))
			for _, p := range plan.Packages {
				gotDirs = append(gotDirs, p.Dir)
			}
			sort.Strings(gotDirs)
			wantDirs := append([]string(nil), tc.WantPackageDirs...)
			sort.Strings(wantDirs)
			if !slicesEqual(gotDirs, wantDirs) {
				t.Fatalf("plan package dirs = %v, want %v", gotDirs, wantDirs)
			}
			gotMissing := append([]string(nil), plan.MissingRegistered...)
			sort.Strings(gotMissing)
			wantMissing := append([]string(nil), tc.WantMissingRegistered...)
			sort.Strings(wantMissing)
			if !slicesEqual(gotMissing, wantMissing) {
				t.Fatalf("MissingRegistered = %v, want %v", gotMissing, wantMissing)
			}
		})
	}
}

func slicesEqual(a, b []string) bool {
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

// captureUsage runs the real usage() and returns what it wrote to stderr.
func captureUsage(t *testing.T) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stderr = w
	usage()
	os.Stderr = old
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}
	return string(data)
}

func checkUsage(usage string, checks []cliCheck) []string {
	var problems []string
	for _, c := range checks {
		if !strings.Contains(usage, c.Contains) {
			problems = append(problems, fmt.Sprintf("%s: usage does not contain %q", c.Name, c.Contains))
		}
	}
	return problems
}

func TestCLI_UsageMatchesFrozenContract(t *testing.T) {
	file := loadCLIContract(t)
	usage := captureUsage(t)
	if problems := checkUsage(usage, file.Checks); len(problems) > 0 {
		t.Fatalf("the gate CLI contract moved:\n  %s\n\nusage:\n%s", strings.Join(problems, "\n  "), usage)
	}
}

// TestCLI_UsageMutationIsDetected proves the substring checker fails when the
// contract text is absent, so a real usage change cannot pass silently.
func TestCLI_UsageMutationIsDetected(t *testing.T) {
	file := loadCLIContract(t)
	usage := captureUsage(t)
	byName := map[string]cliCheck{}
	for _, c := range file.Checks {
		byName[c.Name] = c
	}
	for _, m := range file.Mutations {
		t.Run(m.Name, func(t *testing.T) {
			c, ok := byName[m.Check]
			if !ok {
				t.Fatalf("mutation targets unknown check %q", m.Check)
			}
			c.Contains = m.Contains
			if len(checkUsage(usage, []cliCheck{c})) == 0 {
				t.Fatalf("the %s mutation was NOT detected; the usage freeze is vacuous", m.Name)
			}
		})
	}
}

func TestBudget_ResolutionPrecedence(t *testing.T) {
	file := loadEnvContract(t)
	for _, tc := range file.BudgetCases {
		t.Run(tc.Name, func(t *testing.T) {
			root := t.TempDir()
			if tc.FileSeconds > 0 {
				body := fmt.Sprintf("version: 1\nseconds: %d\nbasis: reference-machine wall\n", tc.FileSeconds)
				if tc.FileEnforcement != "" {
					body += fmt.Sprintf("enforcement: %s\n", tc.FileEnforcement)
				}
				if err := os.WriteFile(filepath.Join(root, "budget.yaml"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("TEST_BUDGET", strconv.Itoa(tc.EnvSeconds))
			budget, present, err := resolveBudget(root)
			if err != nil {
				t.Fatalf("resolveBudget: %v", err)
			}
			if present != tc.WantPresent {
				t.Fatalf("present = %v, want %v", present, tc.WantPresent)
			}
			if !tc.WantPresent {
				return
			}
			if budget.Seconds != tc.WantSeconds {
				t.Fatalf("seconds = %d, want %d", budget.Seconds, tc.WantSeconds)
			}
			if budget.Basis != tc.WantBasis {
				t.Fatalf("basis = %q, want %q", budget.Basis, tc.WantBasis)
			}
			if string(budget.Enforcement) != tc.WantEnforcement {
				t.Fatalf("enforcement = %q, want %q", budget.Enforcement, tc.WantEnforcement)
			}
		})
	}
}

func TestCheckStartNS_Contract(t *testing.T) {
	file := loadEnvContract(t)
	for _, tc := range file.CheckStartCases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Setenv("CHECK_START_NS", tc.Value)
			start, present := checkStartNS()
			if present != tc.WantPresent {
				t.Fatalf("present = %v, want %v", present, tc.WantPresent)
			}
			if present && start.UnixNano() != mustParseInt(t, tc.Value) {
				t.Fatalf("start = %d, want %s", start.UnixNano(), tc.Value)
			}
		})
	}
}

func TestBudget_VerdictSemantics(t *testing.T) {
	file := loadEnvContract(t)
	for _, tc := range file.BudgetVerdictCases {
		t.Run(tc.Name, func(t *testing.T) {
			budget := testgate.Budget{Seconds: tc.Seconds, Basis: "fixture", Enforcement: testgate.BudgetEnforcement(tc.Enforce)}
			if budget.Enforcement == "" {
				budget.Enforcement = testgate.EnforcementBlocking
			}
			line, fail, warn := budgetVerdict(false, 0, 0, tc.CalL, time.Duration(tc.WallMS)*time.Millisecond, budget, tc.Present)
			if fail != tc.WantFail {
				t.Fatalf("budgetVerdict fail = %v, want %v (line %q)", fail, tc.WantFail, line)
			}
			if warn != tc.WantWarn {
				t.Fatalf("budgetVerdict warn = %v, want %v (line %q)", warn, tc.WantWarn, line)
			}
			if !strings.Contains(line, tc.WantNote) {
				t.Fatalf("budget line %q does not contain %q", line, tc.WantNote)
			}
			// A demoted miss must never read as a PASS.
			if warn && strings.Contains(line, "PASS") {
				t.Fatalf("warn-mode miss line reads as a PASS: %q", line)
			}
			// printBudget is the subset-free view of the same verdict: its
			// fail/warn decision must agree.
			pFail, pWarn := printBudget(tc.CalL, time.Duration(tc.WallMS)*time.Millisecond, budget, tc.Present)
			if pFail != fail || pWarn != warn {
				t.Fatalf("printBudget = (%v, %v), budgetVerdict = (%v, %v)", pFail, pWarn, fail, warn)
			}
		})
	}
}

// TestBudget_SubsetModeIsNotApplicable proves a subset run states the budget is
// not applicable and never fails on it, while a full run keeps the verdict —
// blocking fails the gate on a miss, warn demotes it to a WARN line.
func TestBudget_SubsetModeIsNotApplicable(t *testing.T) {
	file := loadEnvContract(t)
	for _, tc := range file.BudgetModeCases {
		t.Run(tc.Name, func(t *testing.T) {
			budget := testgate.Budget{Seconds: tc.Seconds, Basis: "fixture", Enforcement: testgate.BudgetEnforcement(tc.Enforce)}
			if budget.Enforcement == "" {
				budget.Enforcement = testgate.EnforcementBlocking
			}
			line, fail, warn := budgetVerdict(tc.Subset, tc.Planned, tc.Total, tc.CalL, time.Duration(tc.WallMS)*time.Millisecond, budget, tc.Present)
			if fail != tc.WantFail {
				t.Fatalf("budgetVerdict fail = %v, want %v (line %q)", fail, tc.WantFail, line)
			}
			if warn != tc.WantWarn {
				t.Fatalf("budgetVerdict warn = %v, want %v (line %q)", warn, tc.WantWarn, line)
			}
			if !strings.Contains(line, tc.WantNote) {
				t.Fatalf("budget line %q does not contain %q", line, tc.WantNote)
			}
		})
	}
}

func mustParseInt(t *testing.T, value string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		t.Fatalf("fixture value %q is not an integer: %v", value, err)
	}
	return n
}

// TestCLI_ExitCodes exercises the real built binary on its cheap error paths:
// no subcommand, an unknown subcommand, and an invalid registry all exit 2. The
// success (0) and failure (1) codes require a full suite run and are pinned by
// the usage contract above.
func TestCLI_ExitCodes(t *testing.T) {
	root := repoRoot(t)
	bin := filepath.Join(t.TempDir(), "testgate")
	build := exec.Command("go", "build", "-o", bin, "./cmd/testgate")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the gate binary: %v\n%s", err, out)
	}

	badRegistry := filepath.Join(t.TempDir(), "no-race-partition.yaml")
	if err := os.WriteFile(badRegistry, []byte("version: 2\npartition: []\nprotected: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
		want int
	}{
		{name: "no-subcommand", args: nil, want: 2},
		{name: "unknown-subcommand", args: []string{"bogus"}, want: 2},
		{name: "invalid-registry", args: []string{"plan", "-registry", badRegistry}, want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(bin, tc.args...)
			cmd.Dir = root
			out, err := cmd.CombinedOutput()
			code := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("run %v: %v\n%s", tc.args, err, out)
			}
			if code != tc.want {
				t.Fatalf("exit code = %d, want %d\n%s", code, tc.want, out)
			}
		})
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod found above %s", dir)
		}
		dir = parent
	}
}

// TestCLI_ListingFailureFailsClosed verifies that when a registered package
// fails `go test -list` in a temporary module, `testgate plan` and `testgate run`
// fail closed with a clear listing-failure report naming the package, command,
// exit status, and compiler stderr, rather than reporting missing registered tests.
func TestCLI_ListingFailureFailsClosed(t *testing.T) {
	root := repoRoot(t)
	bin := filepath.Join(t.TempDir(), "testgate")
	build := exec.Command("go", "build", "-o", bin, "./cmd/testgate")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the gate binary: %v\n%s", err, out)
	}

	mod := t.TempDir()
	writeTempFile(t, mod, "go.mod", "module example.com/e2elist\n\ngo 1.26\n")
	writeTempFile(t, mod, "good/good_test.go", "package good\n\nimport \"testing\"\n\nfunc TestGood(t *testing.T) {}\n")
	writeTempFile(t, mod, "bad/bad.go", "package bad\n\nfunc Broken() int { return brokenInTestgateModule }\n")
	writeTempFile(t, mod, "bad/bad_test.go", "package bad\n\nimport \"testing\"\n\nfunc TestBadOne(t *testing.T) {}\nfunc TestBadTwo(t *testing.T) {}\n")
	writeTempFile(t, mod, "no-race-partition.yaml", `version: 1
partition:
  - package: good
    test: TestGood
    class: single-threaded-bytes
    evidence: "#TestGood"
    justification: "fixture partition member"
    cost: { wall_ms: 1, cpu_ms: 1 }
  - package: bad
    test: TestBadOne
    class: single-threaded-bytes
    evidence: "#TestBadOne"
    justification: "fixture partition member"
    cost: { wall_ms: 1, cpu_ms: 1 }
  - package: bad
    test: TestBadTwo
    class: single-threaded-bytes
    evidence: "#TestBadTwo"
    justification: "fixture partition member"
    cost: { wall_ms: 1, cpu_ms: 1 }
protected: []
`)

	t.Run("plan", func(t *testing.T) {
		cmd := exec.Command(bin, "plan")
		cmd.Dir = mod
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
			t.Fatalf("plan exit = %v, want exit 2\n%s", err, out)
		}
		text := string(out)
		for _, want := range []string{"LISTING FAILURES", "bad", "go test -list", "exit status 1", "brokenInTestgateModule"} {
			if !strings.Contains(text, want) {
				t.Fatalf("plan output missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "MISSING registered tests") {
			t.Fatalf("plan misreported listing failure as missing registered tests:\n%s", text)
		}
	})

	t.Run("run", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "out")
		cmd := exec.Command(bin, "run", "-race=false", "-out", outDir)
		cmd.Dir = mod
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("run exit = %v, want exit 1\n%s", err, out)
		}
		text := string(out)
		for _, want := range []string{"[FAIL] listing-failure:", "bad", "go test -list", "exit status 1", "brokenInTestgateModule", "testgate: FAIL"} {
			if !strings.Contains(text, want) {
				t.Fatalf("run output missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "registered-liveness") {
			t.Fatalf("run misreported listing failure as registered-liveness:\n%s", text)
		}

		data, err := os.ReadFile(filepath.Join(outDir, "report.json"))
		if err != nil {
			t.Fatalf("read report.json: %v", err)
		}
		var rep testgate.Report
		if err := json.Unmarshal(data, &rep); err != nil {
			t.Fatalf("decode report.json: %v", err)
		}
		if len(rep.Findings) != 1 {
			t.Fatalf("report findings = %+v, want 1 listing-failure finding", rep.Findings)
		}
		if rep.Findings[0].Rule != testgate.RuleListingFailure.String() || rep.Findings[0].Severity != testgate.SeverityFail.String() {
			t.Fatalf("report finding[0] = %+v, want listing-failure FAIL", rep.Findings[0])
		}
	})

	t.Run("broken-go-mod-run", func(t *testing.T) {
		fatalMod := t.TempDir()
		writeTempFile(t, fatalMod, "go.mod", "module example.com/fatalmod\nbogus directive\n")
		writeTempFile(t, fatalMod, "pkg/pkg_test.go", "package pkg\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n")
		writeTempFile(t, fatalMod, "no-race-partition.yaml", "version: 1\npartition: []\nprotected: []\n")

		cmd := exec.Command(bin, "run", "-race=false", "-out", filepath.Join(t.TempDir(), "out"))
		cmd.Dir = fatalMod
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
			t.Fatalf("broken go.mod run exit = %v, want exit 2\n%s", err, out)
		}
		text := string(out)
		for _, want := range []string{"plan failed", "go test -list", "exit status 1", "go.mod"} {
			if !strings.Contains(text, want) {
				t.Fatalf("broken go.mod run output missing %q:\n%s", want, text)
			}
		}
	})
}

func writeTempFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
