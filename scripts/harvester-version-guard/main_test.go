package main

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
)

func TestCompareRequiresAffectedVersion(t *testing.T) {
	data, err := os.ReadFile("../../internal/ingest/testdata/strike_protocol.meta.json")
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.ReplaceAll(data, []byte("canonical sidecar title"), []byte("changed title"))
	if bytes.Equal(data, changed) {
		t.Fatal("existing Strike fixture no longer exercises a title change")
	}
	name := "strike/AdapterVersion/strike_protocol"
	base := snapshot{Versions: map[string]versions{"strike": {AdapterVersion: 1, IndexerVersion: 16}}, Outputs: map[string]json.RawMessage{name: data}}
	if failures := compare(base, base); len(failures) != 0 {
		t.Fatalf("unchanged behavior failed: %v", failures)
	}
	candidate := snapshot{Versions: map[string]versions{"strike": {AdapterVersion: 1, IndexerVersion: 17}}, Outputs: map[string]json.RawMessage{name: changed}}
	if failures := compare(base, candidate); len(failures) != 1 {
		t.Fatalf("missing adapter bump was not refused: %v", failures)
	}
	candidate.Versions["strike"] = versions{AdapterVersion: 2, IndexerVersion: 17}
	if failures := compare(base, candidate); len(failures) != 0 {
		t.Fatalf("affected adapter bump failed: %v", failures)
	}
}

func TestCompareJudgesTheGenerationLaneByItsOwnIndexer(t *testing.T) {
	codex := string(defaults.HarnessCodex)
	codexGeneration := codex + "@generation"
	name := codexGeneration + "/IndexerVersion/native/rollout.jsonl"
	base := snapshot{
		Versions: map[string]versions{codex: {AdapterVersion: 3, IndexerVersion: 19}, codexGeneration: {AdapterVersion: 4, IndexerVersion: 20}},
		Outputs:  map[string]json.RawMessage{name: json.RawMessage(`{"Failed":false,"Output":{"timestampMs":null}}`)},
	}
	candidate := snapshot{
		Versions: map[string]versions{codex: {AdapterVersion: 3, IndexerVersion: 20}, codexGeneration: {AdapterVersion: 4, IndexerVersion: 20}},
		Outputs:  map[string]json.RawMessage{name: json.RawMessage(`{"Failed":false,"Output":{"timestampMs":1704164403000}}`)},
	}
	if failures := compare(base, candidate); len(failures) != 1 {
		t.Fatalf("a managed-generation change was accepted on a baseline indexer bump: %v", failures)
	}
	candidate.Versions[codexGeneration] = versions{AdapterVersion: 4, IndexerVersion: 21}
	if failures := compare(base, candidate); len(failures) != 0 {
		t.Fatalf("a managed-generation indexer bump was refused: %v", failures)
	}
}

func TestEmbeddedProbeObservesTheGenerationLane(t *testing.T) {
	for _, required := range []string{`MethodByName("BuildGeneration")`, "guardGenerationSuffix", `"/IndexerVersion/"`} {
		if !bytes.Contains(probe, []byte(required)) {
			t.Fatalf("the embedded probe no longer observes the managed-generation builder (%s); a change only that lane makes would pass unbumped", required)
		}
	}
}

func TestEmbeddedProbePinsTheRunnerContract(t *testing.T) {
	reads := probeGetenvNames(t)
	for _, name := range []string{corpusEnv, fallbackCorpusEnv, observedNativeEnv, outputEnv, nativeRootEnv} {
		if !reads[name] {
			t.Fatalf("the embedded probe no longer reads os.Getenv(%q); the runner and probe disagree about the contract", name)
		}
	}
	if !bytes.Contains(probe, []byte("NativeObserved")) {
		t.Fatal("the embedded probe no longer reports NativeObserved; the runner would hand it names it never sees")
	}
}

func TestEmbeddedProbeClearsBeforeWriting(t *testing.T) {
	clear := bytes.Index(probe, []byte("os.RemoveAll(filepath.Dir(nativePath))"))
	write := bytes.Index(probe, []byte("os.WriteFile(nativePath"))
	if clear < 0 || write < 0 || clear > write {
		t.Fatal("the probe no longer clears the case directory before writing the capture's main file")
	}
}

// probeGetenvNames finds the string literal of every os.Getenv call in the
// embedded probe, so a comment or a dead string cannot satisfy the contract.
// A refactor to os.LookupEnv or a helper would fail this check even though the
// contract still holds; update the walk with that refactor.
func probeGetenvNames(t *testing.T) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "probe_test.go", probe, 0)
	if err != nil {
		t.Fatalf("parse embedded probe: %v", err)
	}
	names := make(map[string]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Getenv" {
			return true
		}
		pkg, ok := selector.X.(*ast.Ident)
		if !ok || pkg.Name != "os" || len(call.Args) != 1 {
			return true
		}
		literal, ok := call.Args[0].(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		if value, err := strconv.Unquote(literal.Value); err == nil {
			names[value] = true
		}
		return true
	})
	return names
}

func TestNewHarnessNeedsNoInventedHistoricalOutput(t *testing.T) {
	base := snapshot{Versions: map[string]versions{}, Outputs: map[string]json.RawMessage{}}
	name := "pi/IndexerVersion/native/header-only"
	candidate := snapshot{
		Versions: map[string]versions{"pi": {AdapterVersion: 1, IndexerVersion: 16}},
		Outputs:  map[string]json.RawMessage{name: json.RawMessage(`{"Failed":false}`)},
	}
	if failures := compare(base, candidate); len(failures) != 0 {
		t.Fatalf("new harness requires invented historical observations: %v", failures)
	}
	if failures := compare(candidate, base); len(failures) == 0 {
		t.Fatal("removing an observed harness was silently accepted")
	}
}

func TestEmbeddedProbeIsValidGo(t *testing.T) {
	if _, err := parser.ParseFile(token.NewFileSet(), "harvester_guard_probe_test.go", probe, parser.AllErrors); err != nil {
		t.Fatalf("archived-revision probe has invalid Go syntax: %v", err)
	}
}

func TestUnobservedNativeUsesProcessedNames(t *testing.T) {
	name := "empty-valid"
	if missing := unobservedNative([]string{name}, nil); len(missing) != 1 {
		t.Fatalf("an unprocessed name was not reported missing: %v", missing)
	}
	// An empty database is a legitimate observation; the probe records the
	// name it processed, not the number of sessions it found.
	if missing := unobservedNative([]string{name}, []string{name}); len(missing) != 0 {
		t.Fatalf("a processed empty case was reported missing: %v", missing)
	}
}

func TestEmbeddedProbePinsIncompleteSettleStripping(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "probe_test.go", probe, 0)
	if err != nil {
		t.Fatalf("parse embedded probe: %v", err)
	}
	for _, forbidden := range []string{"IncompleteSettleUnset", "IncompleteSettleAllowed", "IncompleteSettleRetryRequired"} {
		ast.Inspect(file, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && ident.Name == forbidden {
				t.Fatalf("embedded probe references %s; it must not name enum constants that older revisions lack", forbidden)
			}
			return true
		})
	}

	var extracted bytes.Buffer
	found := map[string]bool{
		"guardIsIncompleteNewCandidate":     false,
		"guardStripDefaultIncompleteSettle": false,
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if _, wanted := found[fn.Name.Name]; !wanted {
			continue
		}
		found[fn.Name.Name] = true
		if err := printer.Fprint(&extracted, fset, fn); err != nil {
			t.Fatalf("print %s: %v", fn.Name.Name, err)
		}
		extracted.WriteString("\n\n")
	}
	for name, ok := range found {
		if !ok {
			t.Fatalf("embedded probe no longer defines %s", name)
		}
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module probeharness\n\ngo 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	harness := `package probeharness

import (
	"fmt"
	"reflect"
	"testing"
)

type stringerPolicy uint8

func (p stringerPolicy) String() string {
	switch p {
	case 0:
		return "unset"
	case 1:
		return "allowed"
	case 2:
		return "retry_required"
	default:
		return "unknown"
	}
}

type legacyPolicy uint8

` + extracted.String() + `

func TestStripRule(t *testing.T) {
	makeCandidate := func(completeness string, policy any) map[string]any {
		return map[string]any{
			"IncompleteSettle": policy,
			"Result": map[string]any{
				"Generation": map[string]any{
					"Completeness": completeness,
				},
			},
		}
	}
	cases := []struct {
		name         string
		raw          any
		completeness string
		jsonPolicy   any
		wantPresent  bool
		wantPolicy   any
	}{
		{
			name:         "complete-unset",
			raw:          struct{ IncompleteSettle stringerPolicy }{IncompleteSettle: 0},
			completeness: "complete",
			jsonPolicy:   float64(0),
			wantPresent:  false,
		},
		{
			name:         "incomplete-unset",
			raw:          struct{ IncompleteSettle stringerPolicy }{IncompleteSettle: 0},
			completeness: "incomplete_new",
			jsonPolicy:   float64(0),
			wantPresent:  true,
			wantPolicy:   "unset",
		},
		{
			name:         "complete-allowed",
			raw:          struct{ IncompleteSettle stringerPolicy }{IncompleteSettle: 1},
			completeness: "complete",
			jsonPolicy:   float64(1),
			wantPresent:  false,
		},
		{
			name:         "incomplete-allowed",
			raw:          struct{ IncompleteSettle stringerPolicy }{IncompleteSettle: 1},
			completeness: "incomplete_new",
			jsonPolicy:   float64(1),
			wantPresent:  false,
		},
		{
			name:         "retry-required",
			raw:          struct{ IncompleteSettle stringerPolicy }{IncompleteSettle: 2},
			completeness: "incomplete_new",
			jsonPolicy:   float64(2),
			wantPresent:  true,
			wantPolicy:   "retry_required",
		},
		{
			name:         "legacy-numeric-0",
			raw:          struct{ IncompleteSettle legacyPolicy }{IncompleteSettle: 0},
			completeness: "incomplete_new",
			jsonPolicy:   float64(0),
			wantPresent:  false,
		},
		{
			name:         "legacy-numeric-1",
			raw:          struct{ IncompleteSettle legacyPolicy }{IncompleteSettle: 1},
			completeness: "incomplete_new",
			jsonPolicy:   float64(1),
			wantPresent:  true,
			wantPolicy:   "retry_required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := makeCandidate(tc.completeness, tc.jsonPolicy)
			guardStripDefaultIncompleteSettle(reflect.ValueOf(tc.raw), candidate)
			got, present := candidate["IncompleteSettle"]
			if present != tc.wantPresent {
				t.Fatalf("IncompleteSettle present = %v (value=%v), want %v", present, got, tc.wantPresent)
			}
			if tc.wantPresent && got != tc.wantPolicy {
				t.Fatalf("IncompleteSettle = %v, want %v", got, tc.wantPolicy)
			}
		})
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "strip_test.go"), []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("extracted guardStripDefaultIncompleteSettle test failed: %v\n%s", err, out)
	}
}

func TestCompareTreatsUnsetAndRetryIncompleteSettleAsChanges(t *testing.T) {
	codexGen := string(defaults.HarnessCodex) + "@generation"
	name := codexGen + "/IndexerVersion/native/rollout.jsonl"
	base := snapshot{
		Versions: map[string]versions{codexGen: {AdapterVersion: 4, IndexerVersion: 24}},
		Outputs:  map[string]json.RawMessage{name: json.RawMessage(`{"Failed":false,"Output":{"Result":{}}}`)},
	}
	if failures := compare(base, base); len(failures) != 0 {
		t.Fatalf("stripped default policy failed compare: %v", failures)
	}
	for _, nonDefault := range []int{0, 2} {
		candidate := snapshot{
			Versions: map[string]versions{codexGen: {AdapterVersion: 4, IndexerVersion: 24}},
			Outputs:  map[string]json.RawMessage{name: json.RawMessage(`{"Failed":false,"Output":{"IncompleteSettle":` + strconv.Itoa(nonDefault) + `,"Result":{}}}`)},
		}
		if failures := compare(base, candidate); len(failures) != 1 {
			t.Fatalf("non-default IncompleteSettle=%d was not flagged by compare: %v", nonDefault, failures)
		}
	}
}
