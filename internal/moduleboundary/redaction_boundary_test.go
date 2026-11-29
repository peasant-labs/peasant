package moduleboundary_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
)

const (
	expectedForbiddenImportFixtures = 1
	expectedForbiddenTreeFixtures   = 1
	expectedScannerCallFixtures     = 3
)

//go:embed testdata/redaction.yaml
var redactionFixtureYAML []byte

type boundaryFixture struct {
	Module           moduleFixture        `yaml:"module"`
	ForbiddenImports []string             `yaml:"forbidden_imports"`
	ForbiddenTrees   []string             `yaml:"forbidden_trees"`
	ScannerCalls     []scannerCallFixture `yaml:"scanner_calls"`
}

type moduleFixture struct {
	Path    string `yaml:"path"`
	Version string `yaml:"version"`
}

type scannerCallFixture struct {
	File          string `yaml:"file"`
	Function      string `yaml:"function"`
	ExpectedCalls int    `yaml:"expected_calls"`
}

type goModJSON struct {
	Require []struct {
		Path     string
		Version  string
		Indirect bool
	}
	Replace []struct {
		Old struct {
			Path string
		}
	}
}

func TestRedactionModuleBoundary(t *testing.T) {
	fixture := loadBoundaryFixture(t)
	root := moduleRoot(t)
	assertDirectRequirement(t, root, fixture.Module)
	assertSelectedDependency(t, root, fixture.Module)
	assertForbiddenTreesAbsent(t, root, fixture.ForbiddenTrees)
	assertForbiddenImportsAbsent(t, root, fixture.ForbiddenImports)
	assertScannerCalls(t, root, fixture.ScannerCalls)
}

func loadBoundaryFixture(t *testing.T) boundaryFixture {
	t.Helper()
	fixture, err := decodeBoundaryFixture(redactionFixtureYAML)
	if err != nil {
		t.Fatalf("decode embedded redaction boundary fixture: %v", err)
	}
	if fixture.Module.Path == "" || fixture.Module.Version == "" {
		t.Fatal("redaction boundary fixture must declare a module path and version")
	}
	assertUniqueFixtureRows(t, "forbidden import", fixture.ForbiddenImports, expectedForbiddenImportFixtures)
	assertUniqueFixtureRows(t, "forbidden tree", fixture.ForbiddenTrees, expectedForbiddenTreeFixtures)
	if len(fixture.ScannerCalls) != expectedScannerCallFixtures {
		t.Fatalf("redaction boundary fixture has %d scanner call declarations; want exactly %d", len(fixture.ScannerCalls), expectedScannerCallFixtures)
	}
	seen := make(map[string]struct{}, len(fixture.ScannerCalls))
	for _, call := range fixture.ScannerCalls {
		identity := call.File + "#" + call.Function
		if call.File == "" || call.Function == "" || call.ExpectedCalls < 1 {
			t.Fatalf("redaction boundary fixture has incomplete scanner call declaration %q", identity)
		}
		if _, duplicate := seen[identity]; duplicate {
			t.Fatalf("redaction boundary fixture repeats scanner call identity %q", identity)
		}
		seen[identity] = struct{}{}
	}
	return fixture
}

func decodeBoundaryFixture(data []byte) (boundaryFixture, error) {
	var fixture boundaryFixture
	if err := testutil.DecodeFixtureYAML(data, &fixture); err != nil {
		return boundaryFixture{}, err
	}
	return fixture, nil
}

func TestRedactionBoundaryFixtureStrictDecoding(t *testing.T) {
	unknownField := append([]byte("unexpected_fixture_field: true\n"), redactionFixtureYAML...)
	if _, err := decodeBoundaryFixture(unknownField); err == nil || !strings.Contains(err.Error(), "field unexpected_fixture_field not found") {
		t.Fatalf("unknown field error = %v, want strict field rejection", err)
	}

	trailingDocument := append(append([]byte{}, redactionFixtureYAML...), []byte("\n---\nunexpected: document\n")...)
	if _, err := decodeBoundaryFixture(trailingDocument); err == nil || !strings.Contains(err.Error(), "exactly one YAML document") {
		t.Fatalf("trailing document error = %v, want single-document rejection", err)
	}
}

func assertUniqueFixtureRows(t *testing.T, kind string, rows []string, expected int) {
	t.Helper()
	if len(rows) != expected {
		t.Fatalf("redaction boundary fixture has %d %s declarations; want exactly %d", len(rows), kind, expected)
	}
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if row == "" {
			t.Fatalf("redaction boundary fixture has an empty %s declaration", kind)
		}
		if _, duplicate := seen[row]; duplicate {
			t.Fatalf("redaction boundary fixture repeats %s identity %q", kind, row)
		}
		seen[row] = struct{}{}
	}
}

func assertDirectRequirement(t *testing.T, root string, want moduleFixture) {
	t.Helper()
	cmd := exec.Command("go", "mod", "edit", "-json")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("inspect root go.mod with go mod edit: %v", err)
	}
	var mod goModJSON
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatalf("decode go mod edit output: %v", err)
	}
	found := false
	for _, requirement := range mod.Require {
		if requirement.Path == want.Path {
			found = true
			if requirement.Indirect || requirement.Version != want.Version {
				t.Fatalf("root go.mod must directly require %s %s; got version %q, indirect=%v", want.Path, want.Version, requirement.Version, requirement.Indirect)
			}
		}
	}
	if !found {
		t.Fatalf("root go.mod does not directly require %s %s", want.Path, want.Version)
	}
	for _, replacement := range mod.Replace {
		if replacement.Old.Path == want.Path {
			t.Fatalf("root go.mod replaces %s; consume the published %s directly", want.Path, want.Version)
		}
	}
}

func assertSelectedDependency(t *testing.T, root string, want moduleFixture) {
	t.Helper()
	cmd := exec.Command("go", "list", "-m", "-json", want.Path)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("inspect selected build dependency %s: %v", want.Path, err)
	}
	var selected struct {
		Path    string
		Version string
		Replace *struct {
			Path    string
			Version string
		}
	}
	if err := json.Unmarshal(out, &selected); err != nil {
		t.Fatalf("decode selected build dependency %s: %v", want.Path, err)
	}
	if selected.Path != want.Path || selected.Version != want.Version || selected.Replace != nil {
		t.Fatalf("selected build dependency for %s must be unreplaced %s; got path %q, version %q, replacement=%v", want.Path, want.Version, selected.Path, selected.Version, selected.Replace)
	}
}

func assertForbiddenTreesAbsent(t *testing.T, root string, trees []string) {
	t.Helper()
	for _, tree := range trees {
		path := filepath.Join(root, filepath.FromSlash(tree))
		err := filepath.WalkDir(path, func(found string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				return fmt.Errorf("retired package tree %s contains %s", tree, found)
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func assertForbiddenImportsAbsent(t *testing.T, root string, forbidden []string) {
	t.Helper()
	if err := walkForbiddenImports(root, forbidden); err != nil {
		t.Fatal(err)
	}
}

// walkForbiddenImports returns the first walk error or the first source file that
// imports a retired package. It is separate from the assertion so the fail-closed
// behaviour can be tested directly.
func walkForbiddenImports(root string, forbidden []string) error {
	forbiddenSet := make(map[string]struct{}, len(forbidden))
	for _, importPath := range forbidden {
		forbiddenSet[importPath] = struct{}{}
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// WalkDir reports a directory it could not read, and an entry it
			// could not classify when the filesystem reports no type. The test
			// gate writes a CPU profile in the repository root and moves it when
			// the run ends, so an entry can vanish mid-walk. Such an entry
			// cannot be inspected and is not a boundary violation. A missing
			// root, an unreadable entry and every other class stay fatal: the
			// scan must never pass by reading nothing.
			if entry != nil && errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || entry.Name() == "vendor" || entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			if path != root && testutil.GoToolIgnoresDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse Go imports in %s: %w", path, err)
		}
		for _, imported := range file.Imports {
			value, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				return fmt.Errorf("decode Go import in %s: %w", path, err)
			}
			if _, stale := forbiddenSet[value]; stale {
				return fmt.Errorf("non-historical Go source %s imports retired package %s", path, value)
			}
		}
		return nil
	})
}

// TestForbiddenImportWalkFailsOnAnUnreadableEntry keeps the other half of the
// fail-closed rule: an entry that is present but cannot be read is an error, not
// a vanished entry. Without it, widening the tolerance to every error on a
// present entry would leave the suite green and the scan would skip a subtree.
func TestForbiddenImportWalkFailsOnAnUnreadableEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not deny reads on Windows, so the fixture cannot express an unreadable entry")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores mode bits, so no entry is unreadable for this process")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "source.go"), []byte("package locked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if err := walkForbiddenImports(root, nil); err == nil {
		t.Fatal("the forbidden-import walk passed over an unreadable directory; an unreadable entry must fail the scan")
	}
}

// TestForbiddenImportWalkFailsOnAMissingRoot keeps the tolerance for a vanished
// entry from becoming a scan that reads nothing: when the tree itself is absent,
// the walk must still fail closed.
func TestForbiddenImportWalkFailsOnAMissingRoot(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent")
	if err := walkForbiddenImports(absent, []string{"github.com/peasant-labs/peasant/internal/redact"}); err == nil {
		t.Fatal("the forbidden-import walk passed on a missing root; a scan that reads no file must not pass")
	}
}

func assertScannerCalls(t *testing.T, root string, calls []scannerCallFixture) {
	t.Helper()
	for _, want := range calls {
		path := filepath.Join(root, filepath.FromSlash(want.File))
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatalf("parse mounted redaction source %s: %v", want.File, err)
		}
		matchedFunction := false
		matchedCalls := 0
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Name.Name != want.Function {
				continue
			}
			matchedFunction = true
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || !isSelectorCall(call.Fun, "redact", "RedactJSONLBytes") {
					return true
				}
				matchedCalls++
				if !hasScannerOption(call.Args) {
					t.Errorf("%s function %s calls redact.RedactJSONLBytes without redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, defaults.RedactScannerMaxLineBytes)", want.File, want.Function)
				}
				return true
			})
		}
		if !matchedFunction {
			t.Errorf("%s does not contain mounted function %s", want.File, want.Function)
		} else if matchedCalls != want.ExpectedCalls {
			t.Errorf("%s function %s has %d redact.RedactJSONLBytes calls; want exactly %d", want.File, want.Function, matchedCalls, want.ExpectedCalls)
		}
	}
}

func hasScannerOption(arguments []ast.Expr) bool {
	for _, argument := range arguments {
		call, ok := argument.(*ast.CallExpr)
		if !ok || !isSelectorCall(call.Fun, "redact", "WithRedactScannerBufSize") || len(call.Args) != 2 {
			continue
		}
		// The line limit, not the record limit: a record exactly at the record
		// limit needs one more byte for its newline (see
		// TestRedactionScannerHoldsALineAtTheRecordLimit).
		if isSelectorCall(call.Args[0], "defaults", "ScannerInitBuf") && isSelectorCall(call.Args[1], "defaults", "RedactScannerMaxLineBytes") {
			return true
		}
	}
	return false
}

func isSelectorCall(expression ast.Expr, packageName, member string) bool {
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != member {
		return false
	}
	identifier, ok := selector.X.(*ast.Ident)
	return ok && identifier.Name == packageName
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("get boundary test working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("locate Peasant module root from %s: no go.mod found", strings.TrimSpace(dir))
		}
		dir = parent
	}
}

// TestRedactionScannerHoldsALineAtTheRecordLimit proves the pairing the
// oversized-record filter depends on. The filter KEEPS a record whose length is
// exactly defaults.MaxJSONLRecordBytes. The redact stage behind it reads that
// record as a LINE through a bufio.Scanner, and a Scanner refuses a line it
// cannot hold together with its newline terminator, so a scanner limit equal to
// the record limit refuses the largest record the filter keeps: the call returns
// the original bytes with an error, the pipeline treats that as fatal, and the
// session is not stored at all.
//
// The rule is a byte-level one, so it is proven at a short limit instead of at
// 256 MiB. The scaled pair keeps the production initial buffer, so the record
// still has to grow the read buffer exactly as a production record does, and the
// production pair is the same derivation (pinned below).
func TestRedactionScannerHoldsALineAtTheRecordLimit(t *testing.T) {
	t.Parallel()
	// Twice the production initial buffer, so the record cannot be read without
	// growing it.
	const recordLimit = 2 * defaults.ScannerInitBuf
	const secret = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	const laterRecord = `{"type":"session.titled","data":{"title":"kept"}}`

	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("construct the pinned redaction engine: %v", err)
	}
	head := `{"type":"user","message":{"role":"user","content":"` + secret + " "
	tail := `"}}`
	record := head + strings.Repeat("p", recordLimit-len(head)-len(tail)) + tail
	if len(record) != recordLimit {
		t.Fatalf("the built record is %d bytes; this case only means something at exactly %d", len(record), recordLimit)
	}
	// The record is not the file's last line, so the scanner must find its
	// newline inside the limit.
	input := []byte(record + "\n" + laterRecord + "\n")

	out, err := redact.RedactJSONLBytes(redactor, input,
		redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, recordLimit+1))
	if err != nil {
		t.Fatalf("the engine refused a record of exactly the %d-byte record limit at a line limit of %d: %v", recordLimit, recordLimit+1, err)
	}
	if bytes.Contains(out, []byte(secret)) {
		t.Fatal("the secret survived redaction; the engine returned the original bytes for the at-limit record")
	}
	// The engine re-encodes each record, so the later record is recognized by
	// its content rather than by its exact bytes.
	if !bytes.Contains(out, []byte(`"kept"`)) {
		t.Fatalf("the record after the at-limit one was lost: %q", lastLineOf(out))
	}

	// Mutation guard: a line limit equal to the record limit, which is what the
	// call sites passed before this pairing was derived, refuses the same record
	// and hands back the original bytes, secret included.
	same, sameErr := redact.RedactJSONLBytes(redactor, input,
		redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, recordLimit))
	if sameErr == nil || !bytes.Contains(same, []byte(secret)) {
		t.Fatalf("a line limit of %d bytes no longer refuses a %d-byte record (err=%v); the case can no longer tell the two pairings apart", recordLimit, recordLimit, sameErr)
	}

	// The production pair is the same derivation: the largest record the filter
	// keeps, plus its newline.
	if defaults.RedactScannerMaxLineBytes < defaults.MaxJSONLRecordBytes+1 {
		t.Fatalf("the redact stage reads lines of at most %d bytes while records of up to %d bytes are kept; the largest kept record's line is %d bytes",
			defaults.RedactScannerMaxLineBytes, defaults.MaxJSONLRecordBytes, defaults.MaxJSONLRecordBytes+1)
	}
}

// TestRedactionEngineHandlesRecordOverTheOldLimit proves the outcome the
// mounted scanner-buffer option exists for: a JSONL record far larger than the
// 10 MiB limit this build replaced is still REDACTED, not returned as its
// original bytes. Before the limit was raised, the pinned engine refused a
// record that long, returned the original bytes with an error, and Peasant
// treated that as fatal, so a session with one long record could not be
// ingested at all and its secrets never reached the redactor.
//
// Cost: the record has to be over the retired 10 MiB limit for the case to
// mean anything, and redacting that much takes about 24 seconds normally
// (23.80 s as the minimum of five runs; 23.80-25.71 s spread). The race
// detector adds roughly an order of magnitude: 346.7 s in an isolated run and
// 438.6 s in an earlier, busier one, i.e. about 15-18x depending on machine
// load. The size is not negotiable, so this is the price of proving the
// outcome on the real engine.
func TestRedactionEngineHandlesRecordOverTheOldLimit(t *testing.T) {
	const oldScannerLimit = 10 << 20
	const secret = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatalf("construct the pinned redaction engine: %v", err)
	}

	padding := strings.Repeat("p", oldScannerLimit)
	record, err := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": padding + " " + secret},
	})
	if err != nil {
		t.Fatalf("build the oversized record: %v", err)
	}
	if len(record) <= oldScannerLimit {
		t.Fatalf("record is %d bytes; the case only means something over the old %d-byte limit", len(record), oldScannerLimit)
	}
	input := append(record, '\n')

	out, err := redact.RedactJSONLBytes(redactor, input,
		redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, defaults.MaxJSONLRecordBytes))
	if err != nil {
		t.Fatalf("the engine refused a %d-byte record: %v; a record within %d bytes must be redacted whole", len(record), err, defaults.MaxJSONLRecordBytes)
	}
	if bytes.Contains(out, []byte(secret)) {
		t.Fatal("the secret survived redaction; the engine returned the original bytes for the oversized record")
	}
	if !bytes.Contains(out, []byte(padding[:1024])) {
		t.Fatal("the record's ordinary content did not survive; the engine truncated instead of redacting")
	}

	// Mutation guard: with the limit this build replaced, the same call fails
	// and hands back the original bytes, secret included.
	old, oldErr := redact.RedactJSONLBytes(redactor, input,
		redact.WithRedactScannerBufSize(defaults.ScannerInitBuf, oldScannerLimit))
	if oldErr == nil || !bytes.Contains(old, []byte(secret)) {
		t.Fatalf("the old %d-byte limit no longer refuses this record (err=%v); the case can no longer tell the two limits apart", oldScannerLimit, oldErr)
	}
}

// lastLineOf is the final non-empty line of out, for a failure message that
// shows what the engine actually returned.
func lastLineOf(out []byte) string {
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	return lines[len(lines)-1]
}
