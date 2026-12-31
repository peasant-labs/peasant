package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/interrupted_upgrade.yaml
var interruptedUpgradeYAML []byte

const (
	interruptedUpgradeSessions = 6
	// beforeUpgrade is the run of the build before the upgrade.
	beforeUpgrade = "build-before"
)

// upgradeStopFileSystem ends a harvest once it installed the metadata of a
// number of sessions. The database has recorded none of them at that point.
type upgradeStopFileSystem struct {
	*ingest.OSFileSystem
	left atomic.Int32
	stop context.CancelFunc
}

func (f *upgradeStopFileSystem) Rename(from, to string) error {
	err := f.OSFileSystem.Rename(from, to)
	if strings.HasSuffix(to, "--metadata.json") && f.left.Add(-1) == 0 {
		f.stop()
	}
	return err
}

type interruptedUpgradeWorld struct {
	source, output, database string
	// generations says that the text is stored as generations, as `peasant
	// harvest` stores the sessions of Claude Code.
	generations bool
}

func TestHarvestAfterAnInterruptedUpgrade(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string   `yaml:"name"`
			Damage string   `yaml:"damage"`
			Runs   []string `yaml:"runs"`
			Left   int      `yaml:"left"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(interruptedUpgradeYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			w := interruptedUpgradeWorld{source: filepath.Join(root, "source"), output: filepath.Join(root, "output"), database: filepath.Join(root, "peasant.db")}
			for number := range interruptedUpgradeSessions {
				w.writeSource(t, number)
			}
			w.harvest(t, beforeUpgrade)
			before := w.savedFiles(t)
			if err := os.RemoveAll(w.source); err != nil {
				t.Fatal(err)
			}
			w.harvest(t, "stopped")
			if len(w.aheadMetadata(t)) == 0 {
				t.Fatal("the stopped harvest left no saved session ahead of the database")
			}

			switch c.Damage {
			case "":
			case "original-back":
				for number := range interruptedUpgradeSessions {
					w.writeSource(t, number)
				}
			case "older-files":
				// Finish first, so that the database is ahead of the old files.
				w.harvest(t, "harvest")
				for path, data := range before {
					if err := os.WriteFile(path, data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			case "torn", "no-checksum":
				w.damage(t, c.Damage)
			default:
				t.Fatalf("unknown damage %q", c.Damage)
			}
			for _, run := range c.Runs {
				w.harvest(t, run)
			}
			if left := w.behind(t, upgradeRunVersions(c.Runs[len(c.Runs)-1])); left != c.Left {
				t.Errorf("%d sessions stay on the old index, want %d", left, c.Left)
			}
		})
	}
}

func interruptedUpgradeSession(number int) ingest.SessionID {
	return ingest.SessionID(fmt.Sprintf("%08d-0000-4000-8000-000000000001", number))
}

// upgradeRunVersions are the versions of the build that makes a run: the one
// before the upgrade, the upgrade, or the one after it.
func upgradeRunVersions(run string) map[ingest.Harness]ingest.HarvesterVersions {
	versions := maps.Clone(ingest.HarvesterVersionRegistry)
	target := versions[ingest.HarnessClaudeCode]
	switch run {
	case beforeUpgrade:
		target.AdapterVersion--
		target.IndexerVersion--
	case "next-upgrade":
		target.AdapterVersion++
		target.IndexerVersion++
	}
	versions[ingest.HarnessClaudeCode] = target
	return versions
}

// open opens the database of the world.
func (w interruptedUpgradeWorld) open(t *testing.T) *store.Store {
	t.Helper()
	if !w.generations {
		return openEvidenceStore(t, w.database)
	}
	root := w.database + "-artifacts"
	artifacts, err := store.NewOSGenerationArtifactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	locker, err := store.NewFileSessionLocker(root)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openPreparedStore(t, w.database, store.WithIndexFormats(store.V2IndexFormat()), store.WithGenerationArtifacts(artifacts, locker))
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// versions are the versions of a run, for the form the text is stored in.
func (w interruptedUpgradeWorld) versions(run string) map[ingest.Harness]ingest.HarvesterVersions {
	versions := upgradeRunVersions(run)
	if w.generations {
		target := versions[ingest.HarnessClaudeCode]
		target.IndexVersion = ingest.GenerationRepairTargets[ingest.HarnessClaudeCode].IndexVersion
		versions[ingest.HarnessClaudeCode] = target
	}
	return versions
}

func (w interruptedUpgradeWorld) writeSource(t *testing.T, number int) {
	t.Helper()
	id := interruptedUpgradeSession(number).String()
	path := filepath.Join(w.source, "-workspace", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	for _, role := range []string{"user", "assistant"} {
		fmt.Fprintf(&lines, `{"type":%q,"sessionId":%q,"uuid":"%s-%s","timestamp":"2026-01-01T00:00:00Z","cwd":"/workspace","message":{"role":%q,"content":"synthetic text %d"}}`+"\n", role, id, id, role, role, number)
	}
	if err := os.WriteFile(path, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

// harvest makes one run. A stopped one leaves what a killed process leaves:
// saved files the database has no record of, and returns nothing.
func (w interruptedUpgradeWorld) harvest(t *testing.T, run string) *ingest.PipelineResult {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	files := &upgradeStopFileSystem{OSFileSystem: &ingest.OSFileSystem{}, stop: stop}
	var recorded []byte
	if run == "stopped" {
		files.left.Store(2)
		var err error
		if recorded, err = os.ReadFile(w.database); err != nil {
			t.Fatal(err)
		}
	}
	db := w.open(t)
	pipeline, err := newTestPipeline(files, testutil.NoGitResolver(), ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
		Sources: map[ingest.Harness]ingest.SourceConfig{
			ingest.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(w.source)}},
		},
		OutputDir: ingest.ResolvedPath(w.output), Parallelism: 2, Force: run == "force", Reindex: run == "rebuild-index",
	}, ingest.WithHarvesterVersions(w.versions(run)), ingest.WithStore(db), ingest.WithMetricsStore(db), ingest.WithIndexers(ingest.NewIndexerRegistry(files, ingest.IndexerRegistryOptions{})))
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(ctx)
	if closed := db.Close(); closed != nil {
		t.Fatal(closed)
	}
	if run != "stopped" {
		if err != nil || result.Summary.Errors != 0 {
			t.Fatalf("%s: error=%v result=%+v", run, err, result)
		}
		return result
	}
	if ctx.Err() == nil {
		t.Fatal("the harvest ended before it could be stopped")
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(w.database + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(w.database, recorded, 0o600); err != nil {
		t.Fatal(err)
	}
	return nil
}

// savedFiles reads the saved metadata and transcript of every session.
func (w interruptedUpgradeWorld) savedFiles(t *testing.T) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(w.output, "*", "*", "*--*"))
	if err != nil || len(paths) != 2*interruptedUpgradeSessions {
		t.Fatalf("saved files = %v, %v; want two for each session", paths, err)
	}
	files := make(map[string][]byte, len(paths))
	for _, path := range paths {
		if files[path], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// aheadMetadata names the saved metadata files the stopped harvest wrote.
func (w interruptedUpgradeWorld) aheadMetadata(t *testing.T) []string {
	t.Helper()
	var ahead []string
	for path, data := range w.savedFiles(t) {
		if !strings.HasSuffix(path, "--metadata.json") {
			continue
		}
		var metadata ingest.UnifiedMetadata
		if err := json.Unmarshal(data, &metadata); err != nil {
			t.Fatal(err)
		}
		if *metadata.AdapterVersion == ingest.HarvesterVersionRegistry[ingest.HarnessClaudeCode].AdapterVersion {
			ahead = append(ahead, path)
		}
	}
	return ahead
}

// damage spoils one of the saved pairs the stopped harvest wrote.
func (w interruptedUpgradeWorld) damage(t *testing.T, damage string) {
	t.Helper()
	path := w.aheadMetadata(t)[0]
	if damage == "torn" {
		path = strings.TrimSuffix(path, "--metadata.json") + "--transcript.jsonl"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if damage == "torn" {
		data = append(data, data...)
	} else {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "contentHash")
		delete(fields, "metadataHash")
		if data, err = json.Marshal(fields); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// behind counts the sessions whose index an earlier build made.
func (w interruptedUpgradeWorld) behind(t *testing.T, versions map[ingest.Harness]ingest.HarvesterVersions) int {
	t.Helper()
	db := openEvidenceStore(t, w.database)
	defer db.Close()
	behind := 0
	for number := range interruptedUpgradeSessions {
		state, err := db.ReadIndexState(t.Context(), interruptedUpgradeSession(number))
		if err != nil || state == nil || state.IndexedAt == nil {
			t.Fatalf("session %d has no index: %+v, %v", number, state, err)
		}
		if state.IndexerVersion < versions[ingest.HarnessClaudeCode].IndexerVersion {
			behind++
		}
	}
	return behind
}
