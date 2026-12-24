package ingest_test

import (
	"context"
	_ "embed"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/attachments"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/image_interruptions.yaml
var imageInterruptionsData []byte

type importCut string

const (
	cutNone             importCut = "none"
	cutStopped          importCut = "stopped-after-transcript"
	cutCrashedAfter     importCut = "crashed-after-transcript"
	cutCrashedBefore    importCut = "crashed-before-transcript"
	cutFolderRefused    importCut = "folder-refused"
	interruptedPictures           = "stored"
	brokenPicture                 = "broken"
)

type imageInterruptionCase struct {
	Name         string    `yaml:"name"`
	Cut          importCut `yaml:"cut"`
	Picture      string    `yaml:"picture"`
	SourceGone   bool      `yaml:"sourceGone"`
	Failed       *int      `yaml:"failed"`
	WantPictures int       `yaml:"wantPictures"`
}

// interruptedStore runs a hook on each side of the commit that stores a
// session's transcript. Every other call goes to the real store.
type interruptedStore struct {
	*store.Store
	before, after func()
}

func (s interruptedStore) ActivateStagedGenerationCandidates(ctx context.Context, candidates []ingest.GenerationActivation, staged []ingest.GenerationStaged) []ingest.NativeActivationResult {
	if s.before != nil {
		s.before()
	}
	results := s.Store.ActivateStagedGenerationCandidates(ctx, candidates, staged)
	if s.after != nil {
		s.after()
	}
	return results
}

// TestPicturesSurviveAnInterruptedImport cuts an import short around the two
// saves of a session with a picture. The next import must store the picture,
// whatever cut the first one off, and the one after that must have no work.
func TestPicturesSurviveAnInterruptedImport(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string                `yaml:"requiredNames"`
		Cases         []imageInterruptionCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(imageInterruptionsData, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, test := range fixture.Cases {
		names = append(names, test.Name)
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			runImageInterruption(t, test)
		})
	}
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Fatalf("cases = %v, want the required %v", names, fixture.RequiredNames)
	}
}

func runImageInterruption(t *testing.T, test imageInterruptionCase) {
	id, err := ingest.NewSessionID(testutil.TestSessionUUID)
	if err != nil {
		t.Fatal(err)
	}
	transcript := `{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"look"}`
	switch test.Picture {
	case interruptedPictures:
		transcript += `,{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + base64.StdEncoding.EncodeToString(tinyPNG(t, 1, 1)) + `"}}`
	case brokenPicture:
		transcript += `,{"type":"image","source":{"type":"base64","media_type":"image/png","data":"not a picture"}}`
	}
	transcript += "]}}\n"

	fs := testutil.NewMemFS()
	nativePath := "/synthetic/native/" + id.String() + ".jsonl"
	if err := fs.WriteFile(nativePath, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	meta := makeMinimalMeta(t, id.String())
	meta.ModelHarness = ingest.HarnessClaudeCode
	meta.Source.FilePath = nativePath
	meta.Source.Format = ingest.SourceFormatJSONL
	meta.ContentHash = schema.ComputeTranscriptHash([]byte(transcript))
	discovered := []ingest.DiscoveredSession{{
		SessionID: id, Harness: ingest.HarnessClaudeCode,
		SourcePath: ingest.ResolvedPath(nativePath), SourceFormat: ingest.SourceFormatJSONL,
	}}
	run := func(ctx context.Context, database interruptedStore) (*ingest.PipelineResult, error) {
		t.Helper()
		adapters := map[ingest.Harness]ingest.AdapterFactory{
			ingest.HarnessClaudeCode: makeStubAdapter(discovered, map[ingest.SessionID]*ingest.UnifiedMetadata{id: meta}),
		}
		pipeline, err := newTestPipeline(fs, testutil.DefaultGitResolver(), adapters, makePipelineConfig(testOutputDir),
			ingest.WithStore(database), ingest.WithMetricsStore(database), ingest.WithIndexLogger(database), ingest.WithLogger(database),
			ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
			ingest.WithHarvesterVersions(ingest.GenerationTargets(ingest.HarvesterVersionRegistry)))
		if err != nil {
			t.Fatal(err)
		}
		return pipeline.Run(ctx)
	}

	data, afterCrash := t.TempDir(), t.TempDir()
	database := openImageTestStore(t, data)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	// A crash leaves what is on disk at that moment. The copy is taken inside
	// the import, and the rest of the run can only change the original.
	crash := func() {
		if err := os.CopyFS(afterCrash, os.DirFS(data)); err != nil {
			t.Errorf("copy the data directory: %v", err)
		}
		stop()
	}
	interrupted := interruptedStore{Store: database}
	folder := filepath.Join(data, attachments.DirName)
	switch test.Cut {
	case cutStopped:
		interrupted.after = stop
	case cutCrashedAfter:
		interrupted.after = crash
	case cutCrashedBefore:
		interrupted.before = crash
	case cutFolderRefused:
		if err := os.WriteFile(folder, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	case cutNone:
	default:
		t.Fatalf("unknown cut %q", test.Cut)
	}

	first, err := run(ctx, interrupted)
	if test.Failed != nil {
		if err != nil {
			t.Fatalf("first import: %v", err)
		}
		if first.Summary.Errors != *test.Failed {
			t.Errorf("first import counts %d failed, want %d", first.Summary.Errors, *test.Failed)
		}
	}
	switch test.Cut {
	case cutCrashedAfter, cutCrashedBefore:
		database = openImageTestStore(t, afterCrash)
	case cutFolderRefused:
		if err := os.Remove(folder); err != nil {
			t.Fatal(err)
		}
	}
	entries := storedEntryCount(t, database, id)
	if readable := entries > 0; readable != (test.Cut != cutCrashedBefore) {
		t.Errorf("after the first import the transcript has %d entries", entries)
	}

	if test.SourceGone {
		if err := fs.Remove(nativePath); err != nil {
			t.Fatal(err)
		}
		discovered = nil
	}
	second, err := run(t.Context(), interruptedStore{Store: database})
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if second.Summary.Errors != 0 {
		t.Errorf("second import counts %d failed, want 0", second.Summary.Errors)
	}
	facts, err := database.ImageFacts(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	pictures := 0
	for _, fact := range facts {
		if fact.SHA256 == "" {
			continue
		}
		if _, _, err := database.AttachmentStore().Open(t.Context(), fact.SHA256); err != nil {
			t.Errorf("open the stored picture: %v", err)
		}
		pictures++
	}
	if pictures != test.WantPictures {
		t.Errorf("after the second import %d pictures are stored, want %d", pictures, test.WantPictures)
	}
	if after := storedEntryCount(t, database, id); after == 0 || entries > 0 && after != entries {
		t.Errorf("after the second import the transcript has %d entries, want %d", after, entries)
	}

	third, err := run(t.Context(), interruptedStore{Store: database})
	if err != nil {
		t.Fatalf("third import: %v", err)
	}
	if third.Summary.Errors != 0 || third.Summary.Indexed != 0 || len(third.IndexLog) != 0 {
		t.Errorf("third import read the session again: failed %d, indexed %d, log %+v", third.Summary.Errors, third.Summary.Indexed, third.IndexLog)
	}
}

func openImageTestStore(t *testing.T, data string) *store.Store {
	t.Helper()
	root := filepath.Join(data, "artifacts")
	artifacts, err := store.NewOSGenerationArtifactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	locker, err := store.NewFileSessionLocker(root)
	if err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(data, "peasant.db"), store.WithIndexFormats(store.V2IndexFormat()), store.WithGenerationArtifacts(artifacts, locker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func storedEntryCount(t *testing.T, database *store.Store, id ingest.SessionID) int {
	t.Helper()
	count := 0
	if err := database.WithSessionSnapshot(t.Context(), id, func(snapshot indexformat.ReadSnapshot) error {
		count = len(snapshot.Main.Entries)
		return nil
	}); err != nil {
		t.Fatalf("read the stored transcript: %v", err)
	}
	return count
}
