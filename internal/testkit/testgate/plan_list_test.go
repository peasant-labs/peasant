package testgate

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/list_cases.yaml
var listCasesYAML []byte

type wantListFailure struct {
	Package        string   `yaml:"package"`
	Dir            string   `yaml:"dir"`
	StderrContains []string `yaml:"stderr_contains"`
}

type listCase struct {
	Name            string              `yaml:"name"`
	ModulePath      string              `yaml:"module_path"`
	ExitCode        int                 `yaml:"exit_code"`
	Stdout          string              `yaml:"stdout"`
	Stderr          string              `yaml:"stderr"`
	WantTests       map[string][]string `yaml:"want_tests"`
	WantFailures    []wantListFailure   `yaml:"want_failures"`
	WantErrContains []string            `yaml:"want_err_contains"`
}

type listCaseFile struct {
	RequiredNames []string   `yaml:"required_names"`
	Cases         []listCase `yaml:"cases"`
}

func loadListCases(t *testing.T) listCaseFile {
	t.Helper()
	var file listCaseFile
	decoder := yaml.NewDecoder(bytes.NewReader(listCasesYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&file); err != nil {
		t.Fatalf("decode list cases: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		t.Fatalf("list cases must contain exactly one YAML document, got %v", err)
	}
	if len(file.RequiredNames) == 0 {
		t.Fatal("list cases declare no required_names manifest")
	}
	present := map[string]bool{}
	for _, c := range file.Cases {
		if c.Name == "" || present[c.Name] {
			t.Fatalf("list cases have an empty or duplicate case %q", c.Name)
		}
		present[c.Name] = true
	}
	for _, want := range file.RequiredNames {
		if !present[want] {
			t.Fatalf("required list case %q is missing from the fixture", want)
		}
	}
	return file
}

func TestListTests_CasesFromFixture(t *testing.T) {
	file := loadListCases(t)
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			root := t.TempDir()
			if tc.ModulePath != "" {
				if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+tc.ModulePath+"\n\ngo 1.26\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var runErr error
			if tc.ExitCode != 0 {
				runErr = fmt.Errorf("exit status %d", tc.ExitCode)
			}
			runner := func(_ string, _ []string) ([]byte, string, int, error) {
				return []byte(tc.Stdout), strings.TrimSpace(tc.Stderr), tc.ExitCode, runErr
			}

			res, err := listTestsWithRunner(root, nil, runner)
			if res.ExitCode != tc.ExitCode {
				t.Fatalf("res.ExitCode = %d, want %d", res.ExitCode, tc.ExitCode)
			}
			wantTests := tc.WantTests
			if wantTests == nil {
				wantTests = map[string][]string{}
			}
			if !reflect.DeepEqual(res.Tests, wantTests) {
				t.Fatalf("Tests = %#v, want %#v", res.Tests, wantTests)
			}
			if len(res.Failures) != len(tc.WantFailures) {
				t.Fatalf("Failures = %#v, want %d failures", res.Failures, len(tc.WantFailures))
			}
			for i, wf := range tc.WantFailures {
				got := res.Failures[i]
				if got.Package != wf.Package {
					t.Fatalf("failure[%d].Package = %q, want %q", i, got.Package, wf.Package)
				}
				if got.Dir != wf.Dir {
					t.Fatalf("failure[%d].Dir = %q, want %q", i, got.Dir, wf.Dir)
				}
				if !strings.Contains(got.Command, "go test -list") {
					t.Fatalf("failure[%d].Command = %q, want go test -list", i, got.Command)
				}
				if got.ExitCode != tc.ExitCode {
					t.Fatalf("failure[%d].ExitCode = %d, want %d", i, got.ExitCode, tc.ExitCode)
				}
				for _, sub := range wf.StderrContains {
					if !strings.Contains(got.Stderr, sub) {
						t.Fatalf("failure[%d].Stderr = %q, missing %q", i, got.Stderr, sub)
					}
				}
			}
			if len(tc.WantErrContains) > 0 {
				if err == nil {
					t.Fatalf("expected error containing %v, got nil", tc.WantErrContains)
				}
				var listErr *ListingError
				if !errors.As(err, &listErr) {
					t.Fatalf("error = %T, want *ListingError", err)
				}
				if !strings.Contains(listErr.Command, "go test -list") {
					t.Fatalf("listErr.Command = %q, want go test -list", listErr.Command)
				}
				if listErr.ExitCode != tc.ExitCode {
					t.Fatalf("listErr.ExitCode = %d, want %d", listErr.ExitCode, tc.ExitCode)
				}
				for _, sub := range tc.WantErrContains {
					if !strings.Contains(err.Error(), sub) {
						t.Fatalf("error %q missing %q", err.Error(), sub)
					}
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestListTests_TemporaryModulePartialFailure(t *testing.T) {
	root := t.TempDir()
	writeModuleFile(t, root, "go.mod", "module example.com/listprobe\n\ngo 1.26\n")
	writeModuleFile(t, root, "good/good_test.go", "package good\n\nimport \"testing\"\n\nfunc TestGoodAlpha(t *testing.T) {}\nfunc BenchmarkGoodBeta(b *testing.B) {}\n")
	writeModuleFile(t, root, "bad/bad.go", "package bad\n\nfunc Broken() int { return missingListingSymbol }\n")
	writeModuleFile(t, root, "bad/bad_test.go", "package bad\n\nimport \"testing\"\n\nfunc TestBad(t *testing.T) {}\n")

	tests, _, err := ListTests(root, nil)
	wantGood := []string{"BenchmarkGoodBeta", "TestGoodAlpha"}
	if !reflect.DeepEqual(tests["example.com/listprobe/good"], wantGood) {
		t.Fatalf("good package tests = %v, want %v", tests["example.com/listprobe/good"], wantGood)
	}
	if _, ok := tests["example.com/listprobe/bad"]; ok {
		t.Fatalf("bad package must not appear in listed tests: %v", tests["example.com/listprobe/bad"])
	}
	if err == nil {
		t.Fatal("ListTests must not drop the error when a package fails to build")
	}
	var listErr *ListingError
	if !errors.As(err, &listErr) {
		t.Fatalf("error = %T (%v), want *ListingError", err, err)
	}
	if listErr.ExitCode == 0 {
		t.Fatalf("ExitCode = %d, want non-zero", listErr.ExitCode)
	}
	if !strings.Contains(listErr.Command, "go test -list") {
		t.Fatalf("Command = %q, want go test -list", listErr.Command)
	}
	if !strings.Contains(listErr.Stderr, "missingListingSymbol") {
		t.Fatalf("Stderr = %q, want compiler diagnostic naming missingListingSymbol", listErr.Stderr)
	}
	if len(listErr.Failures) != 1 {
		t.Fatalf("Failures = %#v, want 1 failure", listErr.Failures)
	}
	f := listErr.Failures[0]
	if f.Package != "example.com/listprobe/bad" || f.Dir != "bad" {
		t.Fatalf("failure = %+v, want Package=example.com/listprobe/bad Dir=bad", f)
	}
	if !strings.Contains(f.Stderr, "missingListingSymbol") {
		t.Fatalf("failure.Stderr = %q, want missingListingSymbol", f.Stderr)
	}
}

func TestListTests_FatalBrokenGoMod(t *testing.T) {
	root := t.TempDir()
	writeModuleFile(t, root, "go.mod", "module example.com/brokenmod\nbogus directive\n")
	writeModuleFile(t, root, "pkg/pkg_test.go", "package pkg\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n")

	tests, _, err := ListTests(root, nil)
	if len(tests) != 0 {
		t.Fatalf("expected no listed tests on broken go.mod, got %v", tests)
	}
	if err == nil {
		t.Fatal("expected error for broken go.mod")
	}
	var listErr *ListingError
	if !errors.As(err, &listErr) {
		t.Fatalf("error = %T (%v), want *ListingError", err, err)
	}
	if len(listErr.Failures) != 0 {
		t.Fatalf("expected 0 per-package failures for fatal go.mod error, got %#v", listErr.Failures)
	}
	if listErr.ExitCode == 0 {
		t.Fatalf("ExitCode = %d, want non-zero", listErr.ExitCode)
	}
	if !strings.Contains(listErr.Stderr, "go.mod") {
		t.Fatalf("Stderr = %q, want go.mod parse error", listErr.Stderr)
	}
}

func TestListTestsResult_CleanTemporaryModule(t *testing.T) {
	root := t.TempDir()
	writeModuleFile(t, root, "go.mod", "module example.com/cleanmod\n\ngo 1.26\n")
	writeModuleFile(t, root, "alpha/alpha_test.go", "package alpha\n\nimport \"testing\"\n\nfunc TestAlphaOne(t *testing.T) {}\nfunc FuzzAlpha(f *testing.F) {}\n")
	writeModuleFile(t, root, "beta/beta_test.go", "package beta\n\nimport \"testing\"\n\nfunc TestBetaOne(t *testing.T) {}\n")

	res, err := ListTestsResult(root, nil)
	if err != nil {
		t.Fatalf("ListTestsResult on clean module returned err: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("res.ExitCode = %d, want 0", res.ExitCode)
	}
	if len(res.Failures) != 0 {
		t.Fatalf("res.Failures = %#v, want empty", res.Failures)
	}
	if res.Wall <= 0 {
		t.Fatalf("res.Wall = %v, want > 0", res.Wall)
	}
	want := map[string][]string{
		"example.com/cleanmod/alpha": {"FuzzAlpha", "TestAlphaOne"},
		"example.com/cleanmod/beta":  {"TestBetaOne"},
	}
	if !reflect.DeepEqual(res.Tests, want) {
		t.Fatalf("res.Tests = %#v, want %#v", res.Tests, want)
	}
}

func TestListTests_ProductionStderrBounds(t *testing.T) {
	maxWithPrefix := maxListingStderrBytes + len("... (truncated)\n")

	t.Run("raw-process-stderr", func(t *testing.T) {
		raw := strings.Repeat("noisy-stderr-line\n", 8000) + "FINAL_ERROR_TAIL_LINE\n"
		if len(raw) <= maxListingStderrBytes {
			t.Fatalf("test fixture must exceed %d bytes", maxListingStderrBytes)
		}
		runner := func(_ string, _ []string) ([]byte, string, int, error) {
			return nil, raw, 1, errors.New("exit status 1")
		}
		_, err := listTestsWithRunner("", nil, runner)
		var listErr *ListingError
		if !errors.As(err, &listErr) {
			t.Fatalf("error = %T, want *ListingError", err)
		}
		if !strings.HasPrefix(listErr.Stderr, "... (truncated)\n") {
			t.Fatalf("expected truncation prefix, got prefix %q", listErr.Stderr[:min(40, len(listErr.Stderr))])
		}
		if !strings.Contains(listErr.Stderr, "FINAL_ERROR_TAIL_LINE") {
			t.Fatalf("bounded stderr lost the tail line")
		}
		if len(listErr.Stderr) > maxWithPrefix {
			t.Fatalf("bounded stderr length = %d, exceeds limit %d", len(listErr.Stderr), maxWithPrefix)
		}
	})

	t.Run("oversized-build-output-json", func(t *testing.T) {
		root := t.TempDir()
		writeModuleFile(t, root, "go.mod", "module example.com/m\n\ngo 1.26\n")

		var stdout bytes.Buffer
		enc := json.NewEncoder(&stdout)
		chunk := strings.Repeat("bad/bad.go:1:1: oversized compiler error line\n", 200)
		for i := 0; i < 16; i++ {
			_ = enc.Encode(listEvent{Action: listActionBuildOutput, ImportPath: "example.com/m/bad", Output: chunk})
		}
		_ = enc.Encode(listEvent{Action: listActionBuildOutput, ImportPath: "example.com/m/bad", Output: "FINAL_BUILD_TAIL_LINE\n"})
		_ = enc.Encode(listEvent{Action: listActionBuildFail, ImportPath: "example.com/m/bad"})
		_ = enc.Encode(listEvent{Action: listActionFail, Package: "example.com/m/bad", FailedBuild: "example.com/m/bad"})

		runner := func(_ string, _ []string) ([]byte, string, int, error) {
			return stdout.Bytes(), "", 1, errors.New("exit status 1")
		}

		res, err := listTestsWithRunner(root, nil, runner)
		var listErr *ListingError
		if !errors.As(err, &listErr) {
			t.Fatalf("error = %T, want *ListingError", err)
		}
		if len(res.Failures) != 1 {
			t.Fatalf("Failures = %#v, want 1 failure", res.Failures)
		}
		gotPkgStderr := res.Failures[0].Stderr
		if len(gotPkgStderr) > maxWithPrefix {
			t.Fatalf("failure.Stderr length = %d, exceeds limit %d", len(gotPkgStderr), maxWithPrefix)
		}
		if !strings.HasPrefix(gotPkgStderr, "... (truncated)\n") {
			t.Fatalf("failure.Stderr missing truncation prefix, got %q", gotPkgStderr[:min(40, len(gotPkgStderr))])
		}
		if !strings.Contains(gotPkgStderr, "FINAL_BUILD_TAIL_LINE") {
			t.Fatalf("failure.Stderr lost FINAL_BUILD_TAIL_LINE")
		}
		if len(listErr.Stderr) > maxWithPrefix {
			t.Fatalf("listErr.Stderr length = %d, exceeds limit %d", len(listErr.Stderr), maxWithPrefix)
		}
	})

	t.Run("oversized-combined-build-and-proc-stderr", func(t *testing.T) {
		root := t.TempDir()
		writeModuleFile(t, root, "go.mod", "module example.com/m\n\ngo 1.26\n")

		var stdout bytes.Buffer
		enc := json.NewEncoder(&stdout)
		_ = enc.Encode(listEvent{Action: listActionBuildOutput, ImportPath: "example.com/m/bad", Output: strings.Repeat("build-err\n", 5000)})
		_ = enc.Encode(listEvent{Action: listActionBuildFail, ImportPath: "example.com/m/bad"})
		_ = enc.Encode(listEvent{Action: listActionFail, Package: "example.com/m/bad", FailedBuild: "example.com/m/bad"})

		rawStderr := strings.Repeat("proc-stderr-noise\n", 5000) + "FINAL_PROC_TAIL_LINE\n"
		runner := func(_ string, _ []string) ([]byte, string, int, error) {
			return stdout.Bytes(), rawStderr, 1, errors.New("exit status 1")
		}

		res, err := listTestsWithRunner(root, nil, runner)
		var listErr *ListingError
		if !errors.As(err, &listErr) {
			t.Fatalf("error = %T, want *ListingError", err)
		}
		if len(res.Failures[0].Stderr) > maxWithPrefix {
			t.Fatalf("combined failure.Stderr length = %d, exceeds limit %d", len(res.Failures[0].Stderr), maxWithPrefix)
		}
		if len(listErr.Stderr) > maxWithPrefix {
			t.Fatalf("combined listErr.Stderr length = %d, exceeds limit %d", len(listErr.Stderr), maxWithPrefix)
		}
		if !strings.Contains(listErr.Stderr, "FINAL_PROC_TAIL_LINE") {
			t.Fatalf("combined listErr.Stderr lost FINAL_PROC_TAIL_LINE")
		}
	})
}

func writeModuleFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
