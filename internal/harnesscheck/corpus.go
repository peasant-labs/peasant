package harnesscheck

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/peasant-labs/peasant/internal/ingest"
)

func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func ingestAllHarnesses() []string {
	out := make([]string, 0, len(ingest.AllHarnesses))
	for _, harness := range ingest.AllHarnesses {
		out = append(out, string(harness))
	}
	return out
}

// allSupportedHarnesses is the harness set this check knows how to expand and
// run. A later milestone adds a harness by adding its registry record, corpus
// and canary; the runner itself needs no change for the two here.
func allSupportedHarnesses() []string {
	return []string{harnessClaudeCode, harnessCodex}
}

// MaterializedCorpus is the expanded, harness-shaped source tree written from
// the committed corpus into the caller-supplied root.
type Materialized struct {
	Harness       string
	TreeRoot      string
	SourceRoot    string
	FixtureByFile map[string]string // absolute file path -> fixture id
	FixturesByID  map[string][]string
	FixtureOrder  []string
	SourcePaths   []string
}

// MaterializeCorpus expands every fixture into a harness-shaped source root
// under workRoot. Fixture identity is never a filesystem path: callers map a
// discovered source path back to its fixture through FixtureByFile.
func MaterializeCorpus(corpusFS fs.FS, harness, workRoot string) (Materialized, error) {
	if !slices.Contains(allSupportedHarnesses(), harness) {
		return Materialized{}, fmt.Errorf("corpus materialize: harness %q is not supported by this check", harness)
	}
	index, err := LoadCorpus(corpusFS, harness)
	if err != nil {
		return Materialized{}, err
	}
	treeRoot := filepath.Join(workRoot, "corpus-source", harness)
	if err := os.MkdirAll(treeRoot, 0o755); err != nil {
		return Materialized{}, fmt.Errorf("corpus materialize: create %s: %w", treeRoot, err)
	}
	materialized := Materialized{
		Harness:       harness,
		TreeRoot:      treeRoot,
		FixtureByFile: make(map[string]string),
		FixturesByID:  make(map[string][]string),
	}
	fixtures := slices.Clone(index.Fixtures)
	sort.Slice(fixtures, func(i, j int) bool { return fixtures[i].ID < fixtures[j].ID })
	for _, fixture := range fixtures {
		files, err := FixtureFiles(corpusFS, fixture)
		if err != nil {
			return Materialized{}, err
		}
		if len(files) == 0 {
			return Materialized{}, fmt.Errorf("corpus fixture %q has no committed files", fixture.ID)
		}
		fixturePrefix := path.Join("corpus", fixture.ID) + "/"
		for _, file := range files {
			relative := strings.TrimPrefix(file, fixturePrefix)
			if relative == file || relative == "" || strings.HasPrefix(relative, "..") {
				return Materialized{}, fmt.Errorf("corpus fixture %q file %q does not live under its fixture directory", fixture.ID, file)
			}
			data, err := fs.ReadFile(corpusFS, file)
			if err != nil {
				return Materialized{}, fmt.Errorf("corpus fixture %q: read %s: %w", fixture.ID, file, err)
			}
			target := filepath.Join(treeRoot, filepath.FromSlash(relative))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return Materialized{}, fmt.Errorf("corpus materialize: %w", err)
			}
			if existing, err := os.ReadFile(target); err == nil {
				// Only the shared Codex session index is additive: every fixture
				// contributes its own line to one provider index beside sessions/.
				if relative != "session_index.jsonl" {
					return Materialized{}, fmt.Errorf("corpus fixtures collide on %s; rename or fold the duplicate fixture", relative)
				}
				merged := append(existing, data...)
				if err := os.WriteFile(target, merged, 0o644); err != nil {
					return Materialized{}, fmt.Errorf("corpus materialize: %w", err)
				}
			} else if err := os.WriteFile(target, data, 0o644); err != nil {
				return Materialized{}, fmt.Errorf("corpus materialize: %w", err)
			}
			absolute, err := filepath.Abs(target)
			if err != nil {
				return Materialized{}, fmt.Errorf("corpus materialize: %w", err)
			}
			materialized.FixtureByFile[absolute] = fixture.ID
			materialized.FixturesByID[fixture.ID] = append(materialized.FixturesByID[fixture.ID], absolute)
			materialized.SourcePaths = append(materialized.SourcePaths, absolute)
		}
		materialized.FixtureOrder = append(materialized.FixtureOrder, fixture.ID)
	}
	materialized.SourceRoot = sourceRootFor(harness, treeRoot)
	return materialized, nil
}

// sourceRootFor returns the path each adapter's Discover expects under the
// materialized tree.
func sourceRootFor(harness, treeRoot string) string {
	switch harness {
	case harnessClaudeCode:
		return treeRoot
	case harnessCodex:
		return filepath.Join(treeRoot, "sessions")
	default:
		return treeRoot
	}
}

// TranscriptFiles returns the provider transcript files (not the shared Codex
// session index) among a fixture's materialized files.
func TranscriptFiles(materialized Materialized, fixtureID string) []string {
	var out []string
	for _, file := range materialized.FixturesByID[fixtureID] {
		if filepath.Base(file) == "session_index.jsonl" {
			continue
		}
		out = append(out, file)
	}
	return out
}
