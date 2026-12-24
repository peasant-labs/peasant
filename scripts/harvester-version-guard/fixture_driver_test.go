package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/fixture-driver-support.yaml
var fixtureDriverSupportYAML []byte

type fixtureDriverCase struct {
	Name            string            `yaml:"name"`
	Mode            string            `yaml:"mode"`
	CandidateFiles  map[string]string `yaml:"candidate_files"`
	HistoricalFiles map[string]string `yaml:"historical_files"`
	ExpectedFiles   map[string]string `yaml:"expected_files"`
	// ExpectedDiffering names the driver files the guard must report as
	// different. The files themselves must stay as they are (ExpectedFiles).
	ExpectedDiffering []string `yaml:"expected_differing"`
	ExpectedError     string   `yaml:"expected_error"`
}

func loadFixtureDriverCases(t *testing.T) []fixtureDriverCase {
	t.Helper()
	var fixture struct {
		Cases []fixtureDriverCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(fixtureDriverSupportYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("trailing fixture driver input: %v", err)
	}
	required := map[string]string{
		"absent historical driver receives only shared fixture runtime support": "absent",
		"identical historical driver remains untouched":                         "identical",
		"different historical runtime is kept and named":                        "different",
		"additional historical runtime is kept and named":                       "additional",
		"unrelated migration package keeps its historical implementation":       "unrelated",
		"different transitive fixture dependency is kept and named":             "transitive",
		"unresolved fixture dependency fails closed":                            "unresolved",
		"original module based fixture builder needs no driver injection":       "legacy",
	}
	seen := make(map[string]bool)
	for _, c := range fixture.Cases {
		if mode, ok := required[c.Name]; !ok || mode != c.Mode || seen[c.Name] {
			t.Fatalf("invalid named fixture driver obligation %q", c.Name)
		}
		switch c.Mode {
		case "absent":
			if c.CandidateFiles["sqlite.go"] == "" || c.CandidateFiles["sqlitex/exec.go"] == "" || c.CandidateFiles["LICENSE"] == "" || len(c.HistoricalFiles) != 0 || c.ExpectedError != "" {
				t.Fatalf("absent-support obligation is inert: %q", c.Name)
			}
		case "identical":
			if c.CandidateFiles["sqlite.go"] == "" || c.CandidateFiles["sqlite.go"] != c.HistoricalFiles["sqlite.go"] || c.HistoricalFiles["README.md"] == "" || c.ExpectedError != "" {
				t.Fatalf("existing-support preservation is inert: %q", c.Name)
			}
		case "different":
			if c.CandidateFiles["sqlite.go"] == c.HistoricalFiles["sqlite.go"] || !reflect.DeepEqual(c.HistoricalFiles, c.ExpectedFiles) || len(c.ExpectedDiffering) == 0 || c.ExpectedError != "" {
				t.Fatalf("different-driver preservation is inert: %q", c.Name)
			}
		case "additional":
			if c.HistoricalFiles["extra.go"] == "" || c.CandidateFiles["extra.go"] != "" || !reflect.DeepEqual(c.HistoricalFiles, c.ExpectedFiles) || len(c.ExpectedDiffering) == 0 || c.ExpectedError != "" {
				t.Fatalf("additional-driver preservation is inert: %q", c.Name)
			}
		case "unrelated", "transitive":
			if c.CandidateFiles["sqlite.go"] == "" || c.CandidateFiles["sqlite.go"] != c.HistoricalFiles["sqlite.go"] || c.CandidateFiles["sqlitemigration/migrate.go"] == c.HistoricalFiles["sqlitemigration/migrate.go"] {
				t.Fatalf("package-dependency obligation is inert: %q", c.Name)
			}
			if !reflect.DeepEqual(c.HistoricalFiles, c.ExpectedFiles) || c.ExpectedError != "" || (c.Mode == "transitive") != (len(c.ExpectedDiffering) > 0) {
				t.Fatalf("package-dependency report is incorrect: %q", c.Name)
			}
		case "unresolved":
			if c.CandidateFiles["sqlite.go"] == "" || c.CandidateFiles["sqlite.go"] != c.HistoricalFiles["sqlite.go"] || c.CandidateFiles["sqlitemigration/migrate.go"] == "" || c.HistoricalFiles["sqlitemigration/migrate.go"] != "" || c.ExpectedError == "" {
				t.Fatalf("unresolved dependency obligation is inert: %q", c.Name)
			}
		case "legacy":
			if len(c.CandidateFiles) != 0 || len(c.HistoricalFiles) != 0 || len(c.ExpectedFiles) != 0 || c.ExpectedError != "" {
				t.Fatalf("legacy candidate obligation changed: %q", c.Name)
			}
		}
		seen[c.Name] = true
	}
	for name := range required {
		if !seen[name] {
			t.Fatalf("missing fixture driver obligation %q", name)
		}
	}
	return fixture.Cases
}

func TestSharedFixtureDriverSupport(t *testing.T) {
	for _, c := range loadFixtureDriverCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			candidate, historical := filepath.Join(t.TempDir(), "candidate"), filepath.Join(t.TempDir(), "historical")
			module := "module github.com/peasant-labs/peasant\n"
			builder := "package testfixture\nimport _ \"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite\"\n"
			writeFixtureFiles(t, candidate, map[string]string{"go.mod": module, "internal/ingest/testfixture/builder.go": builder})
			writeFixtureFiles(t, historical, map[string]string{"go.mod": module, "internal/ingest/testfixture/builder.go": builder, "internal/ingest/reader.go": "original production imports\n"})
			writeFixtureFiles(t, filepath.Join(candidate, fixtureDriverPath), c.CandidateFiles)
			writeFixtureFiles(t, filepath.Join(historical, fixtureDriverPath), c.HistoricalFiles)
			differing, err := supplyFixtureDriver(historical, candidate)
			if c.ExpectedError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.ExpectedError) {
				t.Fatalf("expected refusal %q, got %v", c.ExpectedError, err)
			}
			if !slices.Equal(differing, c.ExpectedDiffering) {
				t.Fatalf("differing driver files = %q, want %q", differing, c.ExpectedDiffering)
			}
			actual := make(map[string]string)
			target := filepath.Join(historical, fixtureDriverPath)
			if _, err := os.Stat(target); err == nil {
				if err := filepath.WalkDir(target, func(path string, entry fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if entry.IsDir() {
						return nil
					}
					relative, err := filepath.Rel(target, path)
					if err != nil {
						return err
					}
					content, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					actual[relative] = string(content)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(actual, c.ExpectedFiles) {
				t.Fatalf("historical fixture support changed: got %#v, want %#v", actual, c.ExpectedFiles)
			}
			for name, expected := range map[string]string{"go.mod": module, "internal/ingest/reader.go": "original production imports\n"} {
				content, err := os.ReadFile(filepath.Join(historical, name))
				if err != nil {
					t.Fatal(err)
				}
				if string(content) != expected {
					t.Fatalf("historical production changed: %s", name)
				}
			}
		})
	}
}

func writeFixtureFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if !fs.ValidPath(name) {
			t.Fatalf("invalid fixture path %q", name)
		}
		target := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

//go:embed testdata/compare-trees.yaml
var compareTreesYAML []byte

type compareTreesCase struct {
	Name            string `yaml:"name"`
	BaseDriver      string `yaml:"base_driver"`
	CandidateDriver string `yaml:"candidate_driver"`
	BaseParser      string `yaml:"base_parser"`
	CandidateParser string `yaml:"candidate_parser"`
	BaseVersion     int    `yaml:"base_version"`
	NextVersion     int    `yaml:"candidate_version"`
	ExpectedError   string `yaml:"expected_error"`
}

// TestDifferentDriversAreStillCompared runs the whole comparison over two trees
// on disk, with a capture that reports each tree's own parser file as its
// output. A driver that differs must neither skip the comparison nor pass it.
func TestDifferentDriversAreStillCompared(t *testing.T) {
	var fixture struct {
		RequiredNames []string           `yaml:"required_names"`
		Cases         []compareTreesCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(compareTreesYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Fatalf("cases = %q, want %q", names, fixture.RequiredNames)
	}
	corpus, err := os.ReadFile(filepath.Join("..", "..", nativeCorpusPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			temp := t.TempDir()
			base, candidate := filepath.Join(temp, "base"), filepath.Join(temp, "candidate")
			for tree, files := range map[string][2]string{base: {c.BaseDriver, c.BaseParser}, candidate: {c.CandidateDriver, c.CandidateParser}} {
				writeFixtureFiles(t, tree, map[string]string{
					"go.mod":                                 "module github.com/peasant-labs/peasant\n",
					"internal/ingest/testfixture/builder.go": "package testfixture\nimport _ \"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite\"\n",
					nativeCorpusPath:                         string(corpus),
					"internal/ingest/parser.go":              files[1],
					fixtureDriverPath + "/sqlite.go":         files[0],
				})
			}
			versionOf := map[string]int{base: c.BaseVersion, candidate: c.NextVersion}
			driverOf := map[string]string{base: c.BaseDriver, candidate: c.CandidateDriver}
			captured := map[string]int{}
			err := compareTrees(temp, base, candidate, func(tree, _, _, _, _ string, _ []byte, observedNames, _ string) (snapshot, error) {
				captured[tree]++
				driver, err := os.ReadFile(filepath.Join(tree, fixtureDriverPath, "sqlite.go"))
				if err != nil {
					return snapshot{}, err
				}
				if string(driver) != driverOf[tree] {
					t.Errorf("%s was captured with another driver: %q", filepath.Base(tree), driver)
				}
				parsed, err := os.ReadFile(filepath.Join(tree, "internal/ingest/parser.go"))
				if err != nil {
					return snapshot{}, err
				}
				output, err := json.Marshal(string(parsed))
				if err != nil {
					return snapshot{}, err
				}
				result := snapshot{
					Versions: map[string]versions{"claude-code": {IndexerVersion: versionOf[tree]}},
					Outputs:  map[string]json.RawMessage{"claude-code/IndexerVersion/session": output},
				}
				return result, json.Unmarshal([]byte(observedNames), &result.NativeObserved)
			})
			if captured[base] != 2 || captured[candidate] != 2 {
				t.Errorf("captured the base %d times and the candidate %d times, want both over both corpora", captured[base], captured[candidate])
			}
			if c.ExpectedError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.ExpectedError) {
				t.Fatalf("error = %v, want %q", err, c.ExpectedError)
			}
		})
	}
}
