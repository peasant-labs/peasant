package ingest_test

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
)

//go:embed testdata/disk_full_errors.yaml
var diskFullErrorsData []byte

const diskFullErrorsPath = "internal/ingest/testdata/disk_full_errors.yaml"

//go:embed testdata/full_disk.yaml
var fullDiskData []byte

const fullDiskPath = "internal/ingest/testdata/full_disk.yaml"

type diskFullError struct {
	Name string `yaml:"name"`
	Leaf string `yaml:"leaf"`
	Want bool   `yaml:"want"`
}

func TestDiskFull(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string        `yaml:"requiredNames"`
		Cases         []diskFullError `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(diskFullErrorsData, &fixture); err != nil {
		t.Fatal(err)
	}
	leaves := map[string]error{
		"none":          nil,
		"no-space":      &fs.PathError{Op: "mkdir", Path: "/data/peasant", Err: syscall.ENOSPC},
		"quota":         &fs.PathError{Op: "write", Path: "/data/peasant", Err: syscall.EDQUOT},
		"database-full": sqlite.ResultFull.ToError(),
		"database-busy": sqlite.ResultBusy.ToError(),
		"permission":    &fs.PathError{Op: "mkdir", Path: "/data/peasant", Err: syscall.EACCES},
		"words":         errors.New("no space left on device"),
	}
	present := map[string]bool{}
	for _, test := range fixture.Cases {
		present[test.Name] = true
		leaf, ok := leaves[test.Leaf]
		if !ok {
			t.Fatalf("%s: unknown leaf %q", test.Name, test.Leaf)
		}
		err := leaf
		if leaf != nil {
			err = fmt.Errorf("record session: %w", errors.Join(errors.New("another failure"), fmt.Errorf("save it: %w", leaf)))
		}
		if got := ingest.DiskFull(err); got != test.Want {
			t.Errorf("%s: DiskFull(%v) = %t, want %t", test.Name, err, got, test.Want)
		}
	}
	if err := testutil.RequireFixtureNames(diskFullErrorsPath, "case", fixture.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
}

type fullDiskCase struct {
	Name    string   `yaml:"name"`
	At      string   `yaml:"at"`
	Cause   string   `yaml:"cause"`
	Failing []string `yaml:"failing"`
	NoRoom  bool     `yaml:"noRoom"`
	Want    struct {
		New      int  `yaml:"new"`
		Errors   int  `yaml:"errors"`
		Readable int  `yaml:"readable"`
		DiskFull bool `yaml:"diskFull"`
	} `yaml:"want"`
}

func (c fullDiskCase) fails(at, name string) error {
	if c.At != at || !slices.ContainsFunc(c.Failing, func(id string) bool { return strings.Contains(name, id) }) {
		return nil
	}
	switch c.Cause {
	case "disk":
		return &fs.PathError{Op: "write", Path: name, Err: syscall.ENOSPC}
	case "database-full":
		return fmt.Errorf("store session %s: %w", name, sqlite.ResultFull.ToError())
	case "database-io":
		return sqlite.ResultIOErrWrite.ToError()
	}
	return errors.New("the store refused it")
}

// failingFiles fails what is written under the managed folder.
type failingFiles struct {
	ingest.OSFileSystem
	test fullDiskCase
	root string
}

func (f *failingFiles) WriteFile(path string, data []byte, perm os.FileMode) error {
	if strings.HasPrefix(path, f.root) {
		if err := f.test.fails("copy", path); err != nil {
			return err
		}
		if f.test.NoRoom && filepath.Base(path) == ".disk-probe" {
			return &fs.PathError{Op: "write", Path: path, Err: syscall.ENOSPC}
		}
	}
	return f.OSFileSystem.WriteFile(path, data, perm)
}

// failingStore is the real store, with the case's writes failing.
type failingStore struct {
	*store.Store
	test fullDiskCase
}

func (s *failingStore) MirrorArtifacts(ctx context.Context, requests []ingest.ArtifactMirrorRequest) []ingest.ArtifactMirrorResult {
	var kept []ingest.ArtifactMirrorRequest
	var results []ingest.ArtifactMirrorResult
	for _, request := range requests {
		id := request.Artifact.Metadata.SessionID
		if err := s.test.fails("row", id.String()); err != nil {
			results = append(results, ingest.ArtifactMirrorResult{SessionID: id, Err: err})
			continue
		}
		kept = append(kept, request)
	}
	if len(kept) == 0 {
		return results
	}
	return append(results, s.Store.MirrorArtifacts(ctx, kept)...)
}

func (s *failingStore) ActivateStagedGenerationCandidates(ctx context.Context, activations []ingest.GenerationActivation, staged []ingest.GenerationStaged) []ingest.NativeActivationResult {
	var results []ingest.NativeActivationResult
	for i, activation := range activations {
		if err := s.test.fails("content", activation.Generation.Generation.Metadata.SessionID.String()); err != nil {
			results = append(results, ingest.NativeActivationResult{Err: err})
			continue
		}
		results = append(results, s.Store.ActivateStagedGenerationCandidates(ctx, activations[i:i+1], staged[i:i+1])...)
	}
	return results
}

func TestAFullDiskIsNotAnImport(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string       `yaml:"requiredNames"`
		Sessions      []string       `yaml:"sessions"`
		Cases         []fullDiskCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(fullDiskData, &fixture); err != nil {
		t.Fatal(err)
	}
	present := map[string]bool{}
	for _, test := range fixture.Cases {
		present[test.Name] = true
	}
	if err := testutil.RequireFixtureNames(fullDiskPath, "case", fixture.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for _, id := range fixture.Sessions {
				writeClaimSource(t, root, id, time.Now().Add(-72*time.Hour))
			}
			cfg := claimPipelineConfig(root)
			options, err := store.ManagedGenerationOptions(cfg.OutputDir.String())
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(filepath.Join(root, "peasant.db"), options...)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			run := func(test fullDiskCase) *ingest.PipelineResult {
				t.Helper()
				files := &failingFiles{test: test, root: cfg.OutputDir.String()}
				target := &failingStore{Store: db, test: test}
				pipeline, err := newTestPipeline(files, testutil.NoGitResolver(), ingest.DefaultAdapterRegistry, cfg,
					ingest.WithStore(target), ingest.WithMetricsStore(target),
					ingest.WithIndexers(ingest.NewIndexerRegistry(files, ingest.IndexerRegistryOptions{})))
				if err != nil {
					t.Fatal(err)
				}
				result, err := pipeline.Run(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			readable := func() int {
				t.Helper()
				ids := make([]ingest.SessionID, len(fixture.Sessions))
				for i, id := range fixture.Sessions {
					ids[i] = ingest.SessionID(id)
				}
				empty, err := db.SessionsWithoutEntries(t.Context(), ids)
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				for _, id := range ids {
					if !empty[id] {
						count++
					}
				}
				return count
			}

			result := run(test)
			written := result.Written(func(ingest.SessionID) bool { return false })
			if written.New != test.Want.New || written.Updated != 0 || result.Summary.Errors != test.Want.Errors {
				t.Errorf("the run says %+v written and %d failed, want %d new and %d failed", written, result.Summary.Errors, test.Want.New, test.Want.Errors)
			}
			if got := readable(); got != test.Want.Readable {
				t.Errorf("%d sessions can be read, want %d", got, test.Want.Readable)
			}
			if got := result.DiskFull(); got != test.Want.DiskFull {
				t.Errorf("DiskFull = %t, want %t", got, test.Want.DiskFull)
			}

			// With room again, one more run brings in the rest, and counts it.
			before, err := db.ReadableSessionIDs(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			again := run(fullDiskCase{})
			came := again.Written(func(id ingest.SessionID) bool { return before[id.String()] })
			if came.New+came.Updated != len(fixture.Sessions)-test.Want.Readable {
				t.Errorf("the next run says %+v came in, want the %d that were missing", came, len(fixture.Sessions)-test.Want.Readable)
			}
			if probes, _ := filepath.Glob(filepath.Join(cfg.OutputDir.String(), ".disk-probe")); len(probes) != 0 {
				t.Errorf("the test write was left behind: %v", probes)
			}
			if again.Summary.Errors != 0 || again.DiskFull() || readable() != len(fixture.Sessions) {
				t.Errorf("the next run left %d failed and %d of %d readable", again.Summary.Errors, readable(), len(fixture.Sessions))
			}
		})
	}
}
