package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
)

//go:embed testdata/failed_tool_calls.yaml
var failedToolCallsYAML []byte

type failedToolCallsCase struct {
	Name      string            `yaml:"name"`
	Harness   string            `yaml:"harness"`
	Reimport  bool              `yaml:"reimport"`
	Unmanaged bool              `yaml:"unmanaged"`
	ReadsCopy bool              `yaml:"reads_copy"`
	SessionID string            `yaml:"session_id"`
	Files     map[string]string `yaml:"files"`
	Database  *struct {
		Path       string   `yaml:"path"`
		Schema     string   `yaml:"schema"`
		Statements []string `yaml:"statements"`
	} `yaml:"database"`
	Want []struct {
		Result string `yaml:"result"`
		Failed bool   `yaml:"failed"`
	} `yaml:"want"`
}

type failedToolCallsFixture struct {
	Required          []string              `yaml:"required_names"`
	RequiredReimports []string              `yaml:"required_reimports"`
	Schemas           map[string]string     `yaml:"schemas"`
	Cases             []failedToolCallsCase `yaml:"cases"`
}

func loadFailedToolCallsFixture(t *testing.T) failedToolCallsFixture {
	t.Helper()
	const path = "testdata/failed_tool_calls.yaml"
	var fixture failedToolCallsFixture
	if err := testutil.DecodeFixtureYAML(failedToolCallsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	present, reimports := map[string]bool{}, map[string]bool{}
	for _, c := range fixture.Cases {
		if c.Name == "" || present[c.Name] || len(c.Want) == 0 {
			t.Fatalf("invalid failed tool call fixture %q", c.Name)
		}
		present[c.Name] = true
		if c.Reimport {
			reimports[c.Name] = true
		}
	}
	if err := testutil.RequireFixtureNames(path, "failed tool call", fixture.Required, present); err != nil {
		t.Fatal(err)
	}
	if err := testutil.RequireFixtureNames(path, "failed tool call re-import", fixture.RequiredReimports, reimports); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// failedToolCallsRun is one installation: a source directory as the harness
// wrote it, and the store and saved copies peasant makes from it.
type failedToolCallsRun struct {
	source string
	dbPath string
	// plain opens the store without managed sessions, as an installation that
	// cannot hold them does. The indexers then take their other path.
	plain bool
	cfg   *config.Config
}

func newFailedToolCallsRun(t *testing.T, fixture failedToolCallsFixture, c failedToolCallsCase) failedToolCallsRun {
	t.Helper()
	root := t.TempDir()
	run := failedToolCallsRun{source: filepath.Join(root, "recordings"), dbPath: newTestXDGHomes(t).dbPath(), cfg: config.BaseConfig()}
	run.cfg.Output.BasePath = filepath.Join(root, "managed")
	for harness := range ingest.DefaultAdapterRegistry {
		if provider, ok := run.cfg.Sources.Provider(harness); ok {
			provider.Enabled = string(harness) == c.Harness
			provider.Paths = []string{run.source}
		}
	}
	// Written long enough ago that no session still looks active.
	written := time.Now().Add(-time.Hour)
	for name, content := range c.Files {
		path := filepath.Join(run.source, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
	}
	if c.Database != nil {
		if err := os.MkdirAll(run.source, 0o700); err != nil {
			t.Fatal(err)
		}
		conn, err := sqlite.OpenConn(filepath.Join(run.source, c.Database.Path), sqlite.OpenReadWrite|sqlite.OpenCreate)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := sqlitex.ExecuteScript(conn, fixture.Schemas[c.Database.Schema], nil); err != nil {
			t.Fatal(err)
		}
		for _, statement := range c.Database.Statements {
			if err := sqlitex.ExecuteTransient(conn, statement, nil); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(run.dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	storetest.CopyGoldenTo(t, run.dbPath)
	return run
}

func (run failedToolCallsRun) open(t *testing.T) *store.Store {
	t.Helper()
	var options []store.OpenOption
	if !run.plain {
		var err error
		if options, err = store.ManagedGenerationOptions(run.cfg.Output.BasePath); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(run.dbPath, options...)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// harvest imports the sources as `peasant harvest` does.
func (run failedToolCallsRun) harvest(t *testing.T, options ...ingest.PipelineOption) ingest.PipelineSummary {
	t.Helper()
	db := run.open(t)
	defer db.Close()
	fs := &ingest.OSFileSystem{}
	pipeline, err := ingest.NewPipeline(fs, &ingest.ExecGitResolver{}, ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
		Sources:            buildWebSourceConfigs(run.cfg),
		OutputDir:          ingest.ResolvedPath(run.cfg.Output.BasePath),
		StalenessThreshold: time.Minute,
	}, append([]ingest.PipelineOption{
		ingest.WithStore(db), ingest.WithMetricsStore(db), ingest.WithSalt(db.InstallationSalt()),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
	}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(t.Context())
	if err != nil {
		t.Fatalf("harvest: %v", err)
	}
	return result.Summary
}

// detail reads the session back through the API.
func (run failedToolCallsRun) detail(t *testing.T, sessionID string) schema.SessionDetailPayload {
	t.Helper()
	db := run.open(t)
	defer db.Close()
	server := NewServer(ServerConfig{Provider: NewStoreDataProvider(db, sessionvisibility.Browsing(), run.cfg.Output.BasePath)})
	path, err := route.LocalGetSessionPath(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.SetPathValue("id", sessionID)
	response := httptest.NewRecorder()
	server.handleSessionDetail(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("session detail status = %d; body %s", response.Code, response.Body.String())
	}
	var detail schema.SessionDetailPayload
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	return detail
}

// assertCalls checks each wanted call's mark, or with marked false that the
// session holds the same calls and none of them is marked.
func (run failedToolCallsRun) assertCalls(t *testing.T, c failedToolCallsCase, marked bool) {
	t.Helper()
	detail := run.detail(t, c.SessionID)
	var calls []schema.ToolCallDetail
	for _, turn := range detail.Turns {
		calls = append(calls, turn.ToolCalls...)
	}
	if len(calls) != len(c.Want) {
		t.Fatalf("the API answer has %d tool calls, want %d: %+v", len(calls), len(c.Want), calls)
	}
	for _, want := range c.Want {
		found := false
		for _, call := range calls {
			if !strings.Contains(call.Result, want.Result) {
				continue
			}
			found = true
			if wantFailed := want.Failed && marked; call.IsError != wantFailed {
				t.Errorf("the call that answered %q has isError %t, want %t", want.Result, call.IsError, wantFailed)
			}
		}
		if !found {
			t.Errorf("no tool call answered %q: %+v", want.Result, calls)
		}
	}
}

// TestFailedToolCallsReachTheSessionAnswer imports what each harness writes and
// reads the session back through the API.
func TestFailedToolCallsReachTheSessionAnswer(t *testing.T) {
	t.Parallel()
	fixture := loadFailedToolCallsFixture(t)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			run := newFailedToolCallsRun(t, fixture, c)
			run.harvest(t)
			run.assertCalls(t, c, true)
		})
		t.Run(c.Name+"/plain store", func(t *testing.T) {
			t.Parallel()
			run := newFailedToolCallsRun(t, fixture, c)
			run.plain = true
			run.harvest(t)
			run.assertCalls(t, c, true)
		})
	}
}

// The indexers below store what an earlier build stored: the same entries, with
// no call marked as failed.
type (
	unmarkedClaude   struct{ *ingest.ClaudeIndexer }
	unmarkedCodex    struct{ *ingest.CodexIndexer }
	unmarkedOpenCode struct{ *ingest.OpenCodeIndexer }
)

func unmark(entries []schema.SessionEntry) {
	for i := range entries {
		entries[i].IsError = false
	}
}

func unmarkGeneration(candidate ingest.GenerationCandidate, err error) (ingest.GenerationCandidate, error) {
	unmark(candidate.Result.Generation.Main.Entries)
	return candidate, err
}

func (idx unmarkedClaude) BuildGeneration(ctx context.Context, in ingest.GenerationBuildInput) (ingest.GenerationCandidate, error) {
	return unmarkGeneration(idx.ClaudeIndexer.BuildGeneration(ctx, in))
}

func (idx unmarkedCodex) BuildGeneration(ctx context.Context, in ingest.GenerationBuildInput) (ingest.GenerationCandidate, error) {
	return unmarkGeneration(idx.CodexIndexer.BuildGeneration(ctx, in))
}

func (idx unmarkedOpenCode) BuildGeneration(ctx context.Context, in ingest.GenerationBuildInput) (ingest.GenerationCandidate, error) {
	return unmarkGeneration(idx.OpenCodeIndexer.BuildGeneration(ctx, in))
}

func (idx unmarkedOpenCode) IndexTranscriptForCapture(ctx context.Context, session ingest.DiscoveredSession) (ingest.TranscriptCaptureResult, error) {
	result, err := idx.OpenCodeIndexer.IndexTranscriptForCapture(ctx, session)
	unmark(result.Entries)
	return result, err
}

func (idx unmarkedOpenCode) IndexTranscriptBytesForCapture(ctx context.Context, session ingest.DiscoveredSession, data []byte) (ingest.TranscriptCaptureResult, error) {
	result, err := idx.OpenCodeIndexer.IndexTranscriptBytesForCapture(ctx, session, data)
	unmark(result.Entries)
	return result, err
}

// asEarlierBuild imports the case with its previous indexer version and no
// marks.
func (c failedToolCallsCase) asEarlierBuild() []ingest.PipelineOption {
	fs := &ingest.OSFileSystem{}
	versions := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
	if c.Unmanaged {
		versions = maps.Clone(ingest.HarvesterVersionRegistry)
	}
	target := versions[ingest.Harness(c.Harness)]
	target.IndexerVersion--
	versions[ingest.Harness(c.Harness)] = target
	indexers := ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})
	indexers[ingest.HarnessClaudeCode] = unmarkedClaude{indexers[ingest.HarnessClaudeCode].(*ingest.ClaudeIndexer)}
	indexers[ingest.HarnessCodex] = unmarkedCodex{indexers[ingest.HarnessCodex].(*ingest.CodexIndexer)}
	indexers[ingest.HarnessOpenCode] = unmarkedOpenCode{indexers[ingest.HarnessOpenCode].(*ingest.OpenCodeIndexer)}
	return []ingest.PipelineOption{ingest.WithHarvesterVersions(versions), ingest.WithIndexers(indexers)}
}

// TestEarlierImportsRegainFailedToolCalls proves that a session an earlier
// build stored without its marks is read again once, and that a session whose
// source is gone loses nothing.
func TestEarlierImportsRegainFailedToolCalls(t *testing.T) {
	t.Parallel()
	fixture := loadFailedToolCallsFixture(t)
	for _, c := range fixture.Cases {
		if !c.Reimport {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			run := newFailedToolCallsRun(t, fixture, c)
			if summary := run.harvest(t, c.asEarlierBuild()...); summary.Indexed != 1 {
				t.Fatalf("the earlier build indexed %d sessions, want 1", summary.Indexed)
			}
			run.assertCalls(t, c, false)
			if summary := run.harvest(t); summary.Indexed != 1 {
				t.Fatalf("the first import after the update indexed %d sessions, want 1", summary.Indexed)
			}
			run.assertCalls(t, c, true)
			if summary := run.harvest(t); summary.Indexed != 0 {
				t.Fatalf("the second import after the update indexed %d sessions, want none", summary.Indexed)
			}
		})
		t.Run(c.Name+"/source gone", func(t *testing.T) {
			t.Parallel()
			run := newFailedToolCallsRun(t, fixture, c)
			run.harvest(t, c.asEarlierBuild()...)
			before := run.detail(t, c.SessionID).Turns
			if err := os.RemoveAll(run.source); err != nil {
				t.Fatal(err)
			}
			run.harvest(t)
			run.assertCalls(t, c, c.ReadsCopy)
			after := run.detail(t, c.SessionID).Turns
			for i := range after {
				for j := range after[i].ToolCalls {
					after[i].ToolCalls[j].IsError = false
				}
			}
			if !reflect.DeepEqual(after, before) {
				t.Errorf("the session changed after its source went away:\nbefore %+v\nafter  %+v", before, after)
			}
		})
		t.Run(c.Name+"/source and saved copy gone", func(t *testing.T) {
			t.Parallel()
			run := newFailedToolCallsRun(t, fixture, c)
			run.harvest(t, c.asEarlierBuild()...)
			before := run.detail(t, c.SessionID).Turns
			removed := 0
			if err := filepath.WalkDir(run.cfg.Output.BasePath, func(path string, entry os.DirEntry, err error) error {
				if err != nil || entry.IsDir() || !strings.Contains(entry.Name(), "--transcript.") {
					return err
				}
				removed++
				return os.Remove(path)
			}); err != nil {
				t.Fatal(err)
			}
			if removed == 0 {
				t.Fatal("no saved copy was found to remove")
			}
			if err := os.RemoveAll(run.source); err != nil {
				t.Fatal(err)
			}
			run.harvest(t)
			if after := run.detail(t, c.SessionID).Turns; !reflect.DeepEqual(after, before) {
				t.Errorf("the session changed after everything it was read from went away:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}
