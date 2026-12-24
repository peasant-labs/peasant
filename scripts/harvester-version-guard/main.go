// Command harvester-version-guard compares actual parsers at two Git revisions.
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/peasant-labs/peasant/internal/ingest/testfixture"
)

//go:embed probe_test.go.txt
var probe []byte

// The probe's parserVersions, in the form for a revision with per-harness
// registration (internal/ingest/harvester_versions.go) and in the form for an
// older revision without it; versionProbe picks one per archived tree.
var (
	//go:embed versions_test.go.txt
	versionsProbe []byte
	//go:embed versions_legacy_test.go.txt
	legacyVersionsProbe []byte
)

// versionProbe returns the parserVersions source for the revision archived at
// tree. This is the sole historical bridge: before per-harness registration,
// adapter baseline 1 and CurrentIndexVersion described these same parsers.
func versionProbe(tree string) ([]byte, error) {
	registry := filepath.Join(tree, "internal", "ingest", "harvester_versions.go")
	_, err := os.Stat(registry)
	switch {
	case err == nil:
		return versionsProbe, nil
	case os.IsNotExist(err):
		return legacyVersionsProbe, nil
	default:
		return nil, fmt.Errorf("cannot tell which version registry the archived revision at %s uses: stat %s: %w; the guard compares nothing until it can read the archive, so check the temporary directory's permissions and retry", tree, registry, err)
	}
}

type versions struct{ AdapterVersion, IndexerVersion int }
type snapshot struct {
	Versions       map[string]versions
	Outputs        map[string]json.RawMessage
	NativeObserved []string
}

func main() {
	base := flag.String("base", "", "exact reviewed base Git revision (required)")
	candidate := flag.String("candidate", "HEAD", "candidate Git revision; working edits are excluded")
	flag.Parse()
	if *base == "" {
		fail(fmt.Errorf("missing -base; select the reviewed base commit explicitly"))
	}
	if err := run(*base, *candidate); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "harvester version guard:", err)
	os.Exit(1)
}

func command(dir string, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %v in %s: %w\n%s\n%s", name, args, dir, err, stderr.Bytes(), out)
	}
	return out, nil
}

func run(base, candidate string) error {
	rootBytes, err := command("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	root := strings.TrimSpace(string(rootBytes))
	baseID, err := command(root, "git", "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return err
	}
	candidateID, err := command(root, "git", "rev-parse", "--verify", candidate+"^{commit}")
	if err != nil {
		return err
	}
	fmt.Printf("Comparing %s -> %s (committed trees only)\n", strings.TrimSpace(string(baseID)), strings.TrimSpace(string(candidateID)))
	temp, err := os.MkdirTemp("", "peasant-version-guard-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	baseTree, candidateTree := filepath.Join(temp, "base"), filepath.Join(temp, "candidate")
	for tree, id := range map[string]string{baseTree: string(baseID), candidateTree: string(candidateID)} {
		if err := os.Mkdir(tree, 0700); err != nil {
			return err
		}
		archive, err := command(root, "git", "archive", strings.TrimSpace(id))
		if err != nil {
			return err
		}
		cmd := exec.Command("tar", "-x", "-C", tree)
		cmd.Stdin = bytes.NewReader(archive)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("extract guarded revision: %w: %s", err, out)
		}
	}
	return compareTrees(temp, baseTree, candidateTree, capture)
}

// captureFunc runs one tree's parsers over a corpus and returns what they
// produced. It is capture, except in the test of compareTrees.
type captureFunc func(tree, corpus, fallbackCorpus, temp, builder string, nativeCorpus []byte, observedNames string, nativeRoot string) (snapshot, error)

// compareTrees compares what the parsers of two extracted revisions produce,
// and fails when an output changed without its version increasing.
func compareTrees(temp, baseTree, candidateTree string, capture captureFunc) error {
	// Preserve both input corpora. Removed or edited fixtures cannot hide an old
	// behavior, and additions only demand a bump if the parsers actually differ.
	// Materialize native SQLite with one shared fixture builder, never with
	// two implementations that could construct different input databases.
	builder := filepath.Join(temp, "fixture-builder")
	if err := os.CopyFS(builder, os.DirFS(filepath.Join(candidateTree, "internal/ingest/testfixture"))); err != nil {
		return err
	}
	nativeCorpora := make(map[string][]byte)
	for _, corpus := range []string{baseTree, candidateTree} {
		var err error
		nativeCorpora[corpus], err = os.ReadFile(filepath.Join(corpus, nativeCorpusPath))
		if err != nil {
			return err
		}
	}
	// Install the same fixture builder before resolving its dependencies in
	// either tree. Each corpus is saved above before the overlay is applied.
	for _, tree := range []string{baseTree, candidateTree} {
		if err := installFixtureBuilder(tree, builder, nativeCorpora[tree]); err != nil {
			return err
		}
		// The shared builder returns paths, never driver Conn/Stmt types. Older
		// production keeps its driver and module graph; only otherwise-absent
		// package support is supplied.
		differing, err := supplyFixtureDriver(tree, candidateTree)
		if err != nil {
			return err
		}
		if len(differing) > 0 {
			fmt.Printf("The base's SQLite driver differs in %s; each revision runs with its own, so a change reported below may come from the driver\n", strings.Join(differing, ", "))
		}
	}
	baseNames, err := testfixture.CaseNames(nativeCorpora[baseTree])
	if err != nil {
		return err
	}
	candidateNames, err := testfixture.CaseNames(nativeCorpora[candidateTree])
	if err != nil {
		return err
	}
	sort.Strings(baseNames)
	sort.Strings(candidateNames)
	// The candidate corpus is compared in full. The base pass replays only the
	// cases whose bytes changed, so an edit that weakens a fixture is judged
	// against the old body; an unchanged case would repeat the candidate pass,
	// and a removed case is guarded by required_cases instead.
	changedNames, err := testfixture.ChangedCaseNames(nativeCorpora[baseTree], nativeCorpora[candidateTree])
	if err != nil {
		return err
	}
	var failures []string
	for _, corpus := range []string{baseTree, candidateTree} {
		names := changedNames
		if corpus == candidateTree {
			names = candidateNames
		}
		namesJSON, err := json.Marshal(names)
		if err != nil {
			return err
		}
		// One native root per corpus pass: the two parsers must see the same
		// absolute locator, because unattributed sessions derive project
		// identity from it.
		nativeRoot, err := os.MkdirTemp(temp, "native-")
		if err != nil {
			return err
		}
		old, err := capture(baseTree, corpus, candidateTree, temp, builder, nativeCorpora[corpus], string(namesJSON), nativeRoot)
		if err != nil {
			return err
		}
		current, err := capture(candidateTree, corpus, candidateTree, temp, builder, nativeCorpora[corpus], string(namesJSON), nativeRoot)
		if err != nil {
			return err
		}
		if unobserved := unobservedNative(names, old.NativeObserved); len(unobserved) > 0 {
			return fmt.Errorf("native fixtures were not observed by the base parser: %v", unobserved)
		}
		failures = append(failures, compare(old, current)...)
	}
	sort.Strings(failures)
	last := ""
	for _, failure := range failures {
		if failure != last {
			fmt.Fprintln(os.Stderr, failure)
			last = failure
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("parser behavior changed without the affected revision increasing; bump the named registry field after reviewing the change")
	}
	fmt.Println("PASS: all observed adapter/indexer changes carry a version increase")
	return nil
}

const (
	nativeCorpusPath        = "internal/ingest/testfixture/testdata/opencode_sqlite.yaml"
	fixtureDriverPath       = "third_party/zombiezen-sqlite"
	fixtureDriverImportPath = "github.com/peasant-labs/peasant/" + fixtureDriverPath
	corpusEnv               = "PEASANT_GUARD_CORPUS"
	fallbackCorpusEnv       = "PEASANT_GUARD_FALLBACK_CORPUS"
	observedNativeEnv       = "PEASANT_GUARD_OBSERVED_NATIVE"
	outputEnv               = "PEASANT_GUARD_OUTPUT"
	nativeRootEnv           = "PEASANT_GUARD_NATIVE"
)

func fixtureDriverFiles(root string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if relative != "LICENSE" && (!strings.HasSuffix(relative, ".go") || strings.HasSuffix(relative, "_test.go")) {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("fixture driver support is not regular: %s", relative)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[relative] = data
		return nil
	})
	return files, err
}

// fixtureDriverPackages asks Go for the fixture builder's transitive driver
// dependencies in this tree. The comparison must fail closed if the graph
// cannot be resolved, rather than assume that an unfamiliar package is unused.
func fixtureDriverPackages(tree string) (map[string]bool, error) {
	out, err := command(tree, "go", "list", "-mod=readonly", "-deps", "-f", "{{.ImportPath}}", "./internal/ingest/testfixture")
	if err != nil {
		return nil, fmt.Errorf("resolve shared fixture builder dependencies in %s: %w", filepath.Base(tree), err)
	}
	packages := make(map[string]bool)
	for _, path := range strings.Fields(string(out)) {
		if path == fixtureDriverImportPath {
			packages["."] = true
		} else if relative, ok := strings.CutPrefix(path, fixtureDriverImportPath+"/"); ok {
			packages[relative] = true
		}
	}
	return packages, nil
}

func fixtureDriverPackageFiles(files map[string][]byte, packages map[string]bool) map[string][]byte {
	selected := make(map[string][]byte)
	for name, data := range files {
		if name == "LICENSE" || packages[filepath.ToSlash(filepath.Dir(name))] {
			selected[name] = data
		}
	}
	return selected
}

// supplyFixtureDriver gives tree the candidate's driver when it has none. A
// driver tree already has is never changed: the parsers of a revision are
// compared as they shipped, with the driver they shipped with. It returns the
// driver files the fixture builder uses that differ between the two.
func supplyFixtureDriver(tree, candidateTree string) (differing []string, err error) {
	source := filepath.Join(candidateTree, fixtureDriverPath)
	if _, err := os.Stat(source); os.IsNotExist(err) {
		return nil, nil // Earlier candidate builders use their original module dependency.
	} else if err != nil {
		return nil, err
	}
	files, err := fixtureDriverFiles(source)
	if err != nil {
		return nil, err
	}
	if _, ok := files["sqlite.go"]; !ok {
		return nil, fmt.Errorf("shared fixture driver lacks sqlite.go")
	}
	if tree == candidateTree {
		return nil, nil
	}
	destination := filepath.Join(tree, fixtureDriverPath)
	if _, err := os.Stat(destination); err == nil {
		existing, err := fixtureDriverFiles(destination)
		if err != nil {
			return nil, err
		}
		// The builder is compiled separately with each tree. Compare every
		// source file of the union of their actual driver dependency packages,
		// but leave unrelated packages (such as migrations) out.
		required, err := fixtureDriverPackages(tree)
		if err != nil {
			return nil, err
		}
		candidateRequired, err := fixtureDriverPackages(candidateTree)
		if err != nil {
			return nil, err
		}
		for name := range candidateRequired {
			required[name] = true
		}
		return differingFiles(fixtureDriverPackageFiles(existing, required), fixtureDriverPackageFiles(files, required)), nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	for relative, data := range files {
		target := filepath.Join(destination, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(target, data, 0600); err != nil {
			return nil, err
		}
	}
	fmt.Printf("Supplied candidate SQLite support for shared fixture builder in %s; production imports and go.mod unchanged\n", filepath.Base(tree))
	return nil, nil
}

// differingFiles names, in order, the files that are not the same in both sets,
// including those only one of them has.
func differingFiles(a, b map[string][]byte) []string {
	var names []string
	for name, data := range a {
		if other, ok := b[name]; !ok || !bytes.Equal(data, other) {
			names = append(names, name)
		}
	}
	for name := range b {
		if _, ok := a[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// unobservedNative lists the passed cases the probe did not process. A name is
// observed because the probe recorded it, not because its output is non-empty:
// an empty database is a legitimate observation.
func unobservedNative(names, observed []string) []string {
	seen := make(map[string]bool, len(observed))
	for _, name := range observed {
		seen[name] = true
	}
	var missing []string
	for _, name := range names {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

func installFixtureBuilder(tree, builder string, nativeCorpus []byte) error {
	return filepath.WalkDir(builder, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(builder, path)
		if err != nil {
			return err
		}
		target := filepath.Join(tree, "internal/ingest/testfixture", relative)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if relative == "testdata/opencode_sqlite.yaml" {
			data = nativeCorpus
		}
		return os.WriteFile(target, data, 0600)
	})
}

func capture(tree, corpus, fallbackCorpus, temp, builder string, nativeCorpus []byte, observedNames string, nativeRoot string) (snapshot, error) {
	var result snapshot
	if err := installFixtureBuilder(tree, builder, nativeCorpus); err != nil {
		return result, err
	}
	probeDir := filepath.Join(tree, "internal", "ingest")
	if err := os.MkdirAll(probeDir, 0700); err != nil {
		return result, err
	}
	if err := os.WriteFile(filepath.Join(probeDir, "harvester_guard_probe_test.go"), probe, 0600); err != nil {
		return result, err
	}
	versionSource, err := versionProbe(tree)
	if err != nil {
		return result, err
	}
	if err := os.WriteFile(filepath.Join(probeDir, "harvester_guard_versions_test.go"), versionSource, 0600); err != nil {
		return result, err
	}
	output := filepath.Join(temp, "snapshot.json")
	// The native corpus runs in parallel, so keep the race detector on: the
	// fan-out is the guard's own concurrent code, and the gate's race lane does
	// not execute this injected probe.
	cmd := exec.Command("go", "test", "-race", "-count=1", "-parallel=8", "-run", "^TestHarvesterGuardCapture$", "./internal/ingest")
	cmd.Dir = tree
	cmd.Env = append(os.Environ(), corpusEnv+"="+corpus, fallbackCorpusEnv+"="+fallbackCorpus, observedNativeEnv+"="+observedNames, outputEnv+"="+output, nativeRootEnv+"="+nativeRoot)
	if out, err := cmd.CombinedOutput(); err != nil {
		return result, fmt.Errorf("cannot compare %s against corpus %s; restore compatible probe APIs/fixtures before claiming a guard result: %w\n%s", filepath.Base(tree), filepath.Base(corpus), err, out)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(data, &result)
	return result, err
}

func compare(base, candidate snapshot) []string {
	var failures []string
	for name, previous := range base.Outputs {
		current, exists := candidate.Outputs[name]
		if !exists {
			failures = append(failures, "missing candidate observation: "+name)
			continue
		}
		if bytes.Equal(previous, current) {
			continue
		}
		parts := strings.SplitN(name, "/", 3)
		oldVersion, newVersion := base.Versions[parts[0]], candidate.Versions[parts[0]]
		old, next := oldVersion.AdapterVersion, newVersion.AdapterVersion
		if parts[1] == "IndexerVersion" {
			old, next = oldVersion.IndexerVersion, newVersion.IndexerVersion
		}
		if next <= old {
			var before, after any
			_ = json.Unmarshal(previous, &before)
			_ = json.Unmarshal(current, &after)
			failures = append(failures, fmt.Sprintf("%s changed: %s %d -> %d (increase required); %s", name, parts[1], old, next, difference("output", before, after)))
		} else {
			fmt.Printf("changed %s: %d -> %d\n", name, old, next)
		}
	}
	return failures
}

func difference(path string, before, after any) string {
	if old, ok := before.(map[string]any); ok {
		if current, ok := after.(map[string]any); ok {
			keys := make(map[string]bool)
			for key := range old {
				keys[key] = true
			}
			for key := range current {
				keys[key] = true
			}
			ordered := make([]string, 0, len(keys))
			for key := range keys {
				ordered = append(ordered, key)
			}
			sort.Strings(ordered)
			for _, key := range ordered {
				if !reflect.DeepEqual(old[key], current[key]) {
					return difference(path+"."+key, old[key], current[key])
				}
			}
		}
	}
	if old, ok := before.([]any); ok {
		if current, ok := after.([]any); ok && len(old) == len(current) {
			for n := range old {
				if !reflect.DeepEqual(old[n], current[n]) {
					return difference(fmt.Sprintf("%s[%d]", path, n), old[n], current[n])
				}
			}
		}
	}
	return fmt.Sprintf("%s: %.160v -> %.160v", path, before, after)
}
