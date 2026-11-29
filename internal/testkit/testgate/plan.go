package testgate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const maxListingStderrBytes = 64 * 1024

// ListingFailure records a package whose `go test -list` failed.
type ListingFailure struct {
	Package  string
	Dir      string
	Command  string
	ExitCode int
	Stderr   string
}

// DisplayPackage returns "dir (package)" when both are set and distinct, or
// whichever identifier is available.
func (f ListingFailure) DisplayPackage() string {
	if f.Dir != "" && f.Dir != f.Package {
		if f.Package != "" {
			return fmt.Sprintf("%s (%s)", f.Dir, f.Package)
		}
		return f.Dir
	}
	if f.Package != "" {
		return f.Package
	}
	return "<unknown>"
}

// ListingResult is the typed outcome of `go test -list -json`.
type ListingResult struct {
	Tests    map[string][]string
	Failures []ListingFailure
	Wall     time.Duration
	ExitCode int
}

// ListingError reports a non-zero exit or execution failure from `go test -list`.
// Partial package listings that succeeded are returned alongside it.
type ListingError struct {
	Command  string
	ExitCode int
	Stderr   string
	Failures []ListingFailure
	Err      error
}

func (e *ListingError) Error() string {
	var b strings.Builder
	if e.ExitCode >= 0 {
		fmt.Fprintf(&b, "%s failed (exit status %d)", e.Command, e.ExitCode)
	} else {
		fmt.Fprintf(&b, "%s failed: %v", e.Command, e.Err)
	}
	if len(e.Failures) > 0 {
		pkgs := make([]string, 0, len(e.Failures))
		for _, f := range e.Failures {
			if f.Dir != "" {
				pkgs = append(pkgs, f.Dir)
			} else {
				pkgs = append(pkgs, f.Package)
			}
		}
		fmt.Fprintf(&b, " (failed packages: %s)", strings.Join(pkgs, ", "))
	}
	if s := strings.TrimSpace(e.Stderr); s != "" {
		b.WriteByte('\n')
		b.WriteString(s)
	}
	return b.String()
}

func (e *ListingError) Unwrap() error { return e.Err }

// PackagePlan is one package's run plan: the tests that run in each pass.
type PackagePlan struct {
	ImportPath    string
	Dir           string // repo-relative
	Tests         []string
	RaceTests     []string
	NoRaceTests   []string
	NoRaceClasses map[string]Class // partition test name -> class
	Registered    bool
}

// Plan is the computed run plan. ListWall records the cost of the
// `go test -list` step that produced it.
type Plan struct {
	ModulePath string
	Packages   []PackagePlan
	ListWall   time.Duration
	// MissingRegistered names registered tests that a package that DID list no
	// longer lists (renamed or deleted).
	MissingRegistered []string
	// ListingFailures records packages whose `go test -list` failed.
	ListingFailures []ListingFailure
	// UnregisteredPackages names packages with no registry entry.
	UnregisteredPackages []string
}

// testNameRE matches a top-level test, benchmark, example, or fuzz name.
var testNameRE = regexp.MustCompile(`^(Test|Benchmark|Example|Fuzz)[A-Za-z0-9_]*$`)

// ModulePath reads the module path from the root go.mod.
func ModulePath(root string) (string, error) {
	f, err := os.Open(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("open go.mod: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module ")), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("no module directive in %s", filepath.Join(root, "go.mod"))
}

// DefaultPackagePattern is the whole-module pattern. A run whose patterns
// reduce to exactly this pattern is a full-suite run; anything narrower is a
// subset run.
const DefaultPackagePattern = "./..."

// normalizePatterns returns the patterns unchanged, or the whole-module default
// when none were given.
func normalizePatterns(patterns []string) []string {
	if len(patterns) == 0 {
		return []string{DefaultPackagePattern}
	}
	return patterns
}

// ListPackages runs `go list` over the given package patterns from root and
// returns the import paths. `go list` does not compile, so a package with a
// build error is still listed; a pattern that matches nothing is an error, so a
// typo cannot silently resolve to an empty run.
func ListPackages(root string, patterns []string) ([]string, error) {
	patterns = normalizePatterns(patterns)
	cmd := exec.Command("go", append([]string{"list"}, patterns...)...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %w", strings.Join(patterns, " "), err)
	}
	var pkgs []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			pkgs = append(pkgs, line)
		}
	}
	return pkgs, nil
}

const (
	listActionOutput      = "output"
	listActionFail        = "fail"
	listActionBuildOutput = "build-output"
	listActionBuildFail   = "build-fail"
)

type listEvent struct {
	Action      string `json:"Action"`
	Package     string `json:"Package"`
	ImportPath  string `json:"ImportPath"`
	Output      string `json:"Output"`
	FailedBuild string `json:"FailedBuild"`
}

// tailBuffer captures at most limit trailing bytes written to it.
type tailBuffer struct {
	limit     int
	buf       []byte
	truncated bool
}

var _ io.Writer = (*tailBuffer)(nil)

func (b *tailBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	if len(p) >= b.limit {
		b.buf = append(b.buf[:0], p[len(p)-b.limit:]...)
		b.truncated = true
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.limit {
		drop := len(b.buf) + len(p) - b.limit
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
		b.truncated = true
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailBuffer) String() string {
	buf := b.buf
	if b.truncated {
		for len(buf) > 0 && !utf8.RuneStart(buf[0]) {
			buf = buf[1:]
		}
	}
	s := strings.TrimSpace(string(buf))
	if b.truncated && s != "" {
		return "... (truncated)\n" + s
	}
	return s
}

func boundText(s string, limit int) string {
	if len(s) <= limit {
		return strings.TrimSpace(s)
	}
	var tb tailBuffer
	tb.limit = limit
	_, _ = tb.Write([]byte(s))
	return tb.String()
}

type listCommandRunner func(root string, args []string) (stdout []byte, stderr string, exitCode int, err error)

func execListCommand(root string, args []string) ([]byte, string, int, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	var stdout bytes.Buffer
	stderr := &tailBuffer{limit: maxListingStderrBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return stdout.Bytes(), stderr.String(), exitCode, err
}

// ListTests runs `go test -list '.*' -json` over the given package patterns
// from root and returns the top-level test/benchmark/example/fuzz names per
// package, plus the wall cost. An empty pattern list means the whole module.
//
// Packages that listed fine still return their test names. When `go test -list`
// exits non-zero, a typed *ListingError carrying the command, exit status,
// bounded stderr, and per-package failures is returned alongside any partial
// listing rather than dropped.
func ListTests(root string, patterns []string) (map[string][]string, time.Duration, error) {
	res, err := ListTestsResult(root, patterns)
	return res.Tests, res.Wall, err
}

// ListTestsResult runs `go test -list '.*' -json` over the given package
// patterns from root and returns the per-package test names alongside any
// per-package listing failures, command metadata, and bounded stderr.
func ListTestsResult(root string, patterns []string) (ListingResult, error) {
	return listTestsWithRunner(root, patterns, execListCommand)
}

func listTestsWithRunner(root string, patterns []string, run listCommandRunner) (ListingResult, error) {
	patterns = normalizePatterns(patterns)
	args := append([]string{"test", "-list", ".*", "-json"}, patterns...)
	cmdStr := "go " + strings.Join(args, " ")

	start := time.Now()
	stdout, stderr, exitCode, runErr := run(root, args)
	elapsed := time.Since(start)

	res, err := parseListOutput(root, cmdStr, stdout, stderr, exitCode, runErr)
	res.Wall = elapsed
	return res, err
}

func parseListOutput(root, cmdStr string, stdout []byte, stderr string, exitCode int, runErr error) (ListingResult, error) {
	modulePath := ""
	if root != "" {
		if mp, err := ModulePath(root); err == nil {
			modulePath = mp
		}
	}

	byPkg := map[string]map[string]bool{}
	buildOutput := map[string]*tailBuffer{}
	buildFailed := map[string]bool{}
	pkgNonTestOutput := map[string]*tailBuffer{}
	failedPkgs := map[string]bool{}
	failedBuildOf := map[string]string{}

	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for sc.Scan() {
		var e listEvent
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		switch e.Action {
		case listActionBuildOutput:
			if e.ImportPath == "" || e.Output == "" {
				continue
			}
			appendTail(buildOutput, e.ImportPath, e.Output)
		case listActionBuildFail:
			if e.ImportPath != "" {
				buildFailed[e.ImportPath] = true
			}
		case listActionOutput:
			if e.Package == "" {
				continue
			}
			for _, line := range strings.Split(e.Output, "\n") {
				name := strings.TrimSpace(line)
				if testNameRE.MatchString(name) {
					if byPkg[e.Package] == nil {
						byPkg[e.Package] = map[string]bool{}
					}
					byPkg[e.Package][name] = true
				} else if name != "" {
					appendTail(pkgNonTestOutput, e.Package, name+"\n")
					if name == "FAIL" || strings.HasPrefix(name, "FAIL\t") || strings.HasPrefix(name, "FAIL ") {
						failedPkgs[e.Package] = true
					}
				}
			}
		case listActionFail:
			if e.Package != "" {
				failedPkgs[e.Package] = true
				if e.FailedBuild != "" {
					failedBuildOf[e.Package] = e.FailedBuild
				}
			}
		}
	}

	coveredBuilds := map[string]bool{}
	for pkg := range failedPkgs {
		coveredBuilds[pkg] = true
		coveredBuilds[pkg+" ["+pkg+".test]"] = true
		if fb := failedBuildOf[pkg]; fb != "" {
			coveredBuilds[fb] = true
		}
	}

	buildFallbackImport := map[string]string{}
	for imp := range buildFailed {
		if coveredBuilds[imp] {
			continue
		}
		pkg := normalizeBuildImportPath(imp)
		if !failedPkgs[pkg] {
			failedPkgs[pkg] = true
			buildFallbackImport[pkg] = imp
		}
	}

	procStderr := boundText(stderr, maxListingStderrBytes)
	var failures []ListingFailure
	for _, pkg := range sortedKeys(failedPkgs) {
		delete(byPkg, pkg)
		pkgErr := resolvePkgListingStderr(pkg, failedBuildOf[pkg], buildFallbackImport[pkg], buildOutput, pkgNonTestOutput, procStderr)
		failures = append(failures, ListingFailure{
			Package:  pkg,
			Dir:      resolveListingDir(modulePath, pkg),
			Command:  cmdStr,
			ExitCode: exitCode,
			Stderr:   pkgErr,
		})
	}

	tests := map[string][]string{}
	for pkg, set := range byPkg {
		names := make([]string, 0, len(set))
		for name := range set {
			names = append(names, name)
		}
		sort.Strings(names)
		tests[pkg] = names
	}

	res := ListingResult{
		Tests:    tests,
		Failures: failures,
		ExitCode: exitCode,
	}

	if runErr != nil || exitCode != 0 {
		errStderr := procStderr
		if len(failures) > 0 {
			combined := combineFailureStderr(failures)
			if combined != "" {
				if errStderr == "" {
					errStderr = combined
				} else if !strings.Contains(errStderr, combined) {
					errStderr = boundText(errStderr+"\n"+combined, maxListingStderrBytes)
				}
			}
		}
		return res, &ListingError{
			Command:  cmdStr,
			ExitCode: exitCode,
			Stderr:   errStderr,
			Failures: failures,
			Err:      runErr,
		}
	}
	return res, nil
}

func appendTail(m map[string]*tailBuffer, key, text string) {
	tb := m[key]
	if tb == nil {
		tb = &tailBuffer{limit: maxListingStderrBytes}
		m[key] = tb
	}
	_, _ = tb.Write([]byte(text))
}

func normalizeBuildImportPath(imp string) string {
	if idx := strings.Index(imp, " ["); idx > 0 {
		return imp[:idx]
	}
	return imp
}

func resolvePkgListingStderr(pkg, failedBuild, fallbackImp string, buildOutput, pkgNonTestOutput map[string]*tailBuffer, procStderr string) string {
	candidates := []string{
		failedBuild,
		fallbackImp,
		pkg,
		pkg + " [" + pkg + ".test]",
	}
	var msg string
	for _, key := range candidates {
		if key == "" {
			continue
		}
		if tb := buildOutput[key]; tb != nil {
			if s := tb.String(); s != "" {
				msg = s
				break
			}
		}
	}
	if msg == "" && pkgNonTestOutput[pkg] != nil {
		msg = pkgNonTestOutput[pkg].String()
	}
	if procStderr != "" {
		if msg == "" {
			msg = procStderr
		} else if !strings.Contains(msg, procStderr) {
			msg = msg + "\n" + procStderr
		}
	}
	return boundText(msg, maxListingStderrBytes)
}

func combineFailureStderr(failures []ListingFailure) string {
	seen := map[string]bool{}
	var parts []string
	for _, f := range failures {
		if f.Stderr == "" || seen[f.Stderr] {
			continue
		}
		seen[f.Stderr] = true
		parts = append(parts, f.Stderr)
	}
	return boundText(strings.Join(parts, "\n"), maxListingStderrBytes)
}

func resolveListingDir(modulePath, pkg string) string {
	if pkg == "" {
		return ""
	}
	if pkg == "." || pkg == "./" {
		return "."
	}
	if strings.HasPrefix(pkg, "./") {
		return strings.TrimPrefix(pkg, "./")
	}
	if modulePath == "" {
		return ""
	}
	if pkg == modulePath {
		return "."
	}
	if strings.HasPrefix(pkg, modulePath+"/") {
		return strings.TrimPrefix(pkg, modulePath+"/")
	}
	return ""
}

// partitionIndex maps a repo-relative package directory to its partition test
// names and each test's class.
type partitionIndex struct {
	tests map[string]map[string]bool
	class map[string]map[string]Class
}

func indexPartition(reg Registry) partitionIndex {
	idx := partitionIndex{tests: map[string]map[string]bool{}, class: map[string]map[string]Class{}}
	for _, e := range reg.Partition {
		if idx.tests[e.Package] == nil {
			idx.tests[e.Package] = map[string]bool{}
			idx.class[e.Package] = map[string]Class{}
		}
		idx.tests[e.Package][e.Test] = true
		idx.class[e.Package][e.Test] = e.Class
	}
	return idx
}

// BuildPlan computes the run plan from the listed tests and the registry.
//
// The race pass runs every listed test that is not a partition member; the
// no-race pass runs exactly the partition members. A registered test that is
// not listed is recorded in MissingRegistered rather than silently dropped.
func BuildPlan(root string, modulePath string, tests map[string][]string, reg Registry) (*Plan, error) {
	return BuildPlanFromListing(root, modulePath, ListingResult{Tests: tests}, reg)
}

// BuildPlanFromListing computes the run plan from a ListingResult and the
// registry. Registered tests belonging to a package whose `go test -list`
// failed are represented by ListingFailures rather than MissingRegistered.
func BuildPlanFromListing(root string, modulePath string, listing ListingResult, reg Registry) (*Plan, error) {
	idx := indexPartition(reg)
	registeredDirs := map[string]bool{}
	for _, e := range reg.Partition {
		registeredDirs[e.Package] = true
	}
	for _, e := range reg.Protected {
		registeredDirs[e.Package] = true
	}

	plan := &Plan{ModulePath: modulePath, ListWall: listing.Wall}
	resolved, failedDirs := collectFailedListingDirs(modulePath, listing.Failures)
	plan.ListingFailures = resolved
	sort.Slice(plan.ListingFailures, func(i, j int) bool {
		if plan.ListingFailures[i].Package != plan.ListingFailures[j].Package {
			return plan.ListingFailures[i].Package < plan.ListingFailures[j].Package
		}
		return plan.ListingFailures[i].Dir < plan.ListingFailures[j].Dir
	})

	listed := map[string]bool{}
	for _, importPath := range sortedKeys(listing.Tests) {
		dir := PackageDir(modulePath, importPath)
		names := listing.Tests[importPath]
		for _, n := range names {
			listed[dir+"|"+n] = true
		}
		p := PackagePlan{
			ImportPath: importPath,
			Dir:        dir,
			Tests:      names,
			Registered: registeredDirs[dir],
		}
		if !p.Registered {
			plan.UnregisteredPackages = append(plan.UnregisteredPackages, importPath)
		}
		part := idx.tests[dir]
		p.NoRaceClasses = idx.class[dir]
		for _, n := range names {
			if part[n] {
				p.NoRaceTests = append(p.NoRaceTests, n)
			} else {
				p.RaceTests = append(p.RaceTests, n)
			}
		}
		plan.Packages = append(plan.Packages, p)
	}

	for _, e := range append(append([]Entry{}, reg.Partition...), reg.Protected...) {
		if failedDirs[e.Package] {
			continue
		}
		if !listed[e.Package+"|"+e.Test] {
			plan.MissingRegistered = append(plan.MissingRegistered, e.Package+"/"+e.Test)
		}
	}
	sort.Strings(plan.MissingRegistered)
	return plan, nil
}

func collectFailedListingDirs(modulePath string, failures []ListingFailure) ([]ListingFailure, map[string]bool) {
	failedDirs := map[string]bool{}
	resolved := make([]ListingFailure, 0, len(failures))
	for _, f := range failures {
		if f.Dir == "" && f.Package != "" {
			f.Dir = resolveListingDir(modulePath, f.Package)
		}
		if f.Dir != "" {
			failedDirs[f.Dir] = true
		}
		if f.Package != "" {
			failedDirs[f.Package] = true
		}
		resolved = append(resolved, f)
	}
	return resolved, failedDirs
}

// PackageDir converts an import path to its repo-relative directory.
func PackageDir(modulePath, importPath string) string {
	if importPath == modulePath {
		return "."
	}
	return strings.TrimPrefix(strings.TrimPrefix(importPath, modulePath), "/")
}

// ScopeRegistry returns a copy of reg holding only the entries whose package is
// in dirs. A subset run scopes its registry this way so the plan's
// missing-registered check and the screen's liveness rule cover the requested
// packages and nothing outside them.
func ScopeRegistry(reg Registry, dirs map[string]bool) Registry {
	out := Registry{Version: reg.Version}
	for _, e := range reg.Partition {
		if dirs[e.Package] {
			out.Partition = append(out.Partition, e)
		}
	}
	for _, e := range reg.Protected {
		if dirs[e.Package] {
			out.Protected = append(out.Protected, e)
		}
	}
	return out
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// RunRegex builds an anchored alternation that matches exactly the named tests,
// or "" when names is empty.
func RunRegex(names []string) string {
	if len(names) == 0 {
		return ""
	}
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, regexp.QuoteMeta(n))
	}
	return "^(" + strings.Join(parts, "|") + ")$"
}
