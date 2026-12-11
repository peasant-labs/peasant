package ingest_test

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/antigravity_cli_session_locator.yaml
var antigravityCLISessionLocatorYAML []byte

type antigravityLocatorSubagent struct {
	ID           string `yaml:"id"`
	Role         string `yaml:"role"`
	WorkspaceURI string `yaml:"workspaceURI"`
}

type antigravityLocatorTreeEntry struct {
	Session     string                       `yaml:"session"`
	HasFull     bool                         `yaml:"hasFull"`
	HasStandard bool                         `yaml:"hasStandard"`
	Title       string                       `yaml:"title"`
	Subagents   []antigravityLocatorSubagent `yaml:"subagents"`
}

type antigravityLocatorCase struct {
	Name          string                        `yaml:"name"`
	UseOSTempRoot bool                          `yaml:"useOSTempRoot"`
	Tree          []antigravityLocatorTreeEntry `yaml:"tree"`
	Lookup        *struct {
		ID           string   `yaml:"id"`
		Roots        []string `yaml:"roots"`
		WantSources  []string `yaml:"wantSources"`
		WantStats    []string `yaml:"wantStats"`
		WantSearched []struct {
			Harness  string `yaml:"harness"`
			Method   string `yaml:"method"`
			Location string `yaml:"location"`
		} `yaml:"wantSearched"`
		Fault *struct {
			Op     string `yaml:"op"`
			Path   string `yaml:"path"`
			Detail string `yaml:"detail"`
		} `yaml:"fault"`
	} `yaml:"lookup"`
	Discover *struct {
		ID             string `yaml:"id"`
		Path           string `yaml:"path"`
		StoredParent   string `yaml:"storedParent"`
		StoredChildren []struct {
			ID   string `yaml:"id"`
			Path string `yaml:"path"`
		} `yaml:"storedChildren"`
		WantMembers    []string `yaml:"wantMembers"`
		WantUnreadable []struct {
			ID     string `yaml:"id"`
			Reason string `yaml:"reason"`
		} `yaml:"wantUnreadable"`
		WantProbe *struct {
			Kind    string `yaml:"kind"`
			Harness string `yaml:"harness"`
			ID      string `yaml:"id"`
		} `yaml:"wantProbe"`
		WantZeroParentSubagentReaddir string   `yaml:"wantZeroParentSubagentReaddir"`
		WantExactReads                []string `yaml:"wantExactReads"`
		WantErrorIsGone               bool     `yaml:"wantErrorIsGone"`
	} `yaml:"discover"`
}

func TestAntigravityCLISessionLocatorParity(t *testing.T) {
	t.Parallel()
	var doc struct {
		RequiredNames []string                 `yaml:"requiredNames"`
		Cases         []antigravityLocatorCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(antigravityCLISessionLocatorYAML, &doc); err != nil {
		t.Fatalf("decode antigravity_cli_session_locator.yaml: %v", err)
	}
	seen := make(map[string]bool, len(doc.Cases))
	for _, tc := range doc.Cases {
		if tc.Name == "" || seen[tc.Name] {
			t.Fatalf("missing or duplicate case %q", tc.Name)
		}
		seen[tc.Name] = true
	}
	if err := testutil.RequireFixtureNames("antigravity_cli_session_locator.yaml", "case", doc.RequiredNames, seen); err != nil {
		t.Fatal(err)
	}

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			switch {
			case tc.Lookup != nil:
				runAntigravityLookupCase(t, tc)
			case tc.Discover != nil:
				runAntigravityDiscoverAtCase(t, tc)
			default:
				t.Fatalf("case %q defines neither lookup nor discover", tc.Name)
			}
		})
	}
}

func populateAntigravityLocatorFS(t *testing.T, root string, tc antigravityLocatorCase, targetFS interface {
	MkdirAll(string, os.FileMode) error
	WriteFile(string, []byte, os.FileMode) error
}) {
	t.Helper()
	type dbSeedRow struct {
		id     string
		uri    string
		parent string
		role   string
	}
	var dbRows []dbSeedRow
	for _, entry := range tc.Tree {
		line := fmt.Sprintf(`{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","step_index":0,"created_at":"2026-01-02T03:04:00Z","content":%q}`, entry.Title) + "\n"
		logsDir := filepath.Join(root, "brain", entry.Session, ".system_generated", "logs")
		if entry.HasFull {
			if err := targetFS.MkdirAll(logsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := targetFS.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if entry.HasStandard {
			if err := targetFS.MkdirAll(logsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := targetFS.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, sub := range entry.Subagents {
			subDir := filepath.Join(root, "brain", entry.Session, ".system_generated", "subagents")
			if err := targetFS.MkdirAll(subDir, 0o755); err != nil {
				t.Fatal(err)
			}
			payload := fmt.Sprintf(`{"conversationId":%q,"spawnStepIndex":0,"workspaceUris":[%q],"subagentDescriptor":{"role":%q}}`, sub.ID, sub.WorkspaceURI, sub.Role)
			if err := targetFS.WriteFile(filepath.Join(subDir, sub.ID+".json"), []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			dbRows = append(dbRows, dbSeedRow{id: sub.ID, uri: fmt.Sprintf("[%q]", sub.WorkspaceURI), parent: entry.Session, role: sub.Role})
		}
	}
	if tc.UseOSTempRoot && len(dbRows) > 0 {
		conn, err := sqlite.OpenConn(filepath.Join(root, "conversation_summaries.db"), sqlite.OpenReadWrite|sqlite.OpenCreate)
		if err != nil {
			t.Fatal(err)
		}
		if err := sqlitex.ExecuteTransient(conn, `CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, workspace_uris text NOT NULL DEFAULT '[]', parent_conversation_id text NOT NULL DEFAULT '', agent_name text NOT NULL DEFAULT '')`, nil); err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		stmt, err := conn.Prepare(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?)`)
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		for _, row := range dbRows {
			stmt.BindText(1, row.id)
			stmt.BindText(2, row.uri)
			stmt.BindText(3, row.parent)
			stmt.BindText(4, row.role)
			if _, stepErr := stmt.Step(); stepErr != nil {
				_ = stmt.Finalize()
				_ = conn.Close()
				t.Fatal(stepErr)
			}
			_ = stmt.Reset()
			_ = stmt.ClearBindings()
		}
		_ = stmt.Finalize()
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func runAntigravityLookupCase(t *testing.T, tc antigravityLocatorCase) {
	t.Helper()
	const defaultRoot = "/ag-root"
	mfs := testutil.NewMemFS()
	populateAntigravityLocatorFS(t, defaultRoot, tc, mfs)
	counting := testutil.NewCountingFS(mfs)

	roots := tc.Lookup.Roots
	if len(roots) == 0 {
		roots = []string{defaultRoot}
	}
	cfg := ingest.SourceConfig{Enabled: true}
	for _, r := range roots {
		resolved, err := ingest.NewResolvedPath(r)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Paths = append(cfg.Paths, resolved)
	}
	if tc.Lookup.Fault != nil {
		op, ok := testutil.NewFSOp(tc.Lookup.Fault.Op)
		if !ok {
			t.Fatalf("unknown op %q", tc.Lookup.Fault.Op)
		}
		counting.Fail(op, tc.Lookup.Fault.Path, errors.New(tc.Lookup.Fault.Detail))
	}

	adapter := ingest.NewAntigravityCLIAdapter(counting, testutil.NoGitResolver(), salt.Salt{})
	counting.ResetCounts()
	lookup, err := adapter.LookupSessionSources(context.Background(), cfg, ingest.SessionID(tc.Lookup.ID))
	for _, s := range lookup.Searched {
		if s.Method == ingest.SearchFailed {
			t.Errorf("LookupSessionSources must never emit SearchFailed directly")
		}
	}
	if tc.Lookup.Fault != nil {
		if err == nil {
			t.Fatal("expected error after stat fault")
		}
	} else if err != nil {
		t.Fatalf("LookupSessionSources: %v", err)
	}

	var gotSources []string
	for _, s := range lookup.Sources {
		gotSources = append(gotSources, s.String())
	}
	sort.Strings(gotSources)
	wantSources := append([]string(nil), tc.Lookup.WantSources...)
	sort.Strings(wantSources)
	if len(gotSources) == 0 && len(wantSources) == 0 {
		// ok
	} else if !reflect.DeepEqual(gotSources, wantSources) {
		t.Errorf("sources = %v, want %v", gotSources, wantSources)
	}

	if len(lookup.Searched) != len(tc.Lookup.WantSearched) {
		t.Fatalf("searched len = %d, want %d (%+v)", len(lookup.Searched), len(tc.Lookup.WantSearched), lookup.Searched)
	}
	for i, want := range tc.Lookup.WantSearched {
		got := lookup.Searched[i]
		if got.Harness.String() != want.Harness || got.Method != ingest.SearchNamePattern || got.Location != want.Location {
			t.Errorf("searched[%d] = %+v, want %+v", i, got, want)
		}
	}

	if got := counting.CountUnder(testutil.FSOpReadDir, defaultRoot); got != 0 {
		t.Errorf("LookupSessionSources called ReadDir %d times, want 0", got)
	}
	if got := counting.CountUnder(testutil.FSOpReadFile, defaultRoot); got != 0 {
		t.Errorf("LookupSessionSources called ReadFile %d times, want 0", got)
	}
	if got := counting.CountUnder(testutil.FSOpWalkDir, defaultRoot); got != 0 {
		t.Errorf("LookupSessionSources called WalkDir %d times, want 0", got)
	}
	assertCursorOpSet(t, counting, defaultRoot, testutil.FSOpStat, "stat", tc.Lookup.WantStats)
}

type antigravityFSRecorder interface {
	ingest.FileSystem
	ResetCounts()
	Count(op testutil.FSOp, path string) int
	CountUnder(op testutil.FSOp, prefix string) int
}

type antigravityCountingOSFS struct {
	*ingest.OSFileSystem
	mu     sync.Mutex
	counts map[testutil.FSOp]map[string]int
}

func newAntigravityCountingOSFS() *antigravityCountingOSFS {
	return &antigravityCountingOSFS{
		OSFileSystem: &ingest.OSFileSystem{},
		counts:       make(map[testutil.FSOp]map[string]int),
	}
}

func (f *antigravityCountingOSFS) bump(op testutil.FSOp, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts[op] == nil {
		f.counts[op] = make(map[string]int)
	}
	f.counts[op][filepath.Clean(path)]++
}

func (f *antigravityCountingOSFS) ResetCounts() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.counts)
}

func (f *antigravityCountingOSFS) Count(op testutil.FSOp, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[op][filepath.Clean(path)]
}

func (f *antigravityCountingOSFS) CountUnder(op testutil.FSOp, prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	cleaned := filepath.Clean(prefix)
	total := 0
	for path, n := range f.counts[op] {
		if path == cleaned || strings.HasPrefix(path, cleaned+string(filepath.Separator)) {
			total += n
		}
	}
	return total
}

func (f *antigravityCountingOSFS) ReadFile(path string) ([]byte, error) {
	f.bump(testutil.FSOpReadFile, path)
	return f.OSFileSystem.ReadFile(path)
}

func (f *antigravityCountingOSFS) ReadDir(path string) ([]os.DirEntry, error) {
	f.bump(testutil.FSOpReadDir, path)
	return f.OSFileSystem.ReadDir(path)
}

func (f *antigravityCountingOSFS) Stat(path string) (os.FileInfo, error) {
	f.bump(testutil.FSOpStat, path)
	return f.OSFileSystem.Stat(path)
}

func (f *antigravityCountingOSFS) WalkDir(root string, fn iofs.WalkDirFunc) error {
	f.bump(testutil.FSOpWalkDir, root)
	return f.OSFileSystem.WalkDir(root, fn)
}

func runAntigravityDiscoverAtCase(t *testing.T, tc antigravityLocatorCase) {
	t.Helper()
	root := "/ag-root"
	var counting antigravityFSRecorder
	if tc.UseOSTempRoot {
		root = t.TempDir()
		osFS := newAntigravityCountingOSFS()
		populateAntigravityLocatorFS(t, root, tc, osFS)
		counting = osFS
	} else {
		mfs := testutil.NewMemFS()
		populateAntigravityLocatorFS(t, root, tc, mfs)
		counting = testutil.NewCountingFS(mfs)
	}
	adapter := ingest.NewAntigravityCLIAdapter(counting, testutil.NoGitResolver(), salt.Salt{})

	cfg := ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(root)}}
	full, err := adapter.Discover(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	fullByID := make(map[ingest.SessionID]ingest.DiscoveredSession, len(full))
	for _, s := range full {
		fullByID[s.SessionID] = s
	}

	locPath := strings.ReplaceAll(tc.Discover.Path, "ROOT", root)
	at := ingest.LocatedSource{
		ID:   ingest.SessionID(tc.Discover.ID),
		Path: ingest.ResolvedPath(locPath),
	}
	if tc.Discover.StoredParent != "" {
		p := ingest.SessionID(tc.Discover.StoredParent)
		at.Stored.Parent = &p
	}
	for _, child := range tc.Discover.StoredChildren {
		at.Stored.Children = append(at.Stored.Children, ingest.StoredSessionSource{
			ID:      ingest.SessionID(child.ID),
			Harness: ingest.HarnessAntigravityCLI,
			Path:    ingest.ResolvedPath(strings.ReplaceAll(child.Path, "ROOT", root)),
			Format:  ingest.SourceFormatJSONL,
		})
	}

	counting.ResetCounts()
	build, err := adapter.DiscoverSessionAt(context.Background(), cfg, at)
	if tc.Discover.WantErrorIsGone {
		if !errors.Is(err, ingest.ErrSourceGone) {
			t.Fatalf("DiscoverSessionAt err = %v, want wrapped ErrSourceGone", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("DiscoverSessionAt: %v", err)
	}
	if got := counting.CountUnder(testutil.FSOpWalkDir, root); got != 0 {
		t.Errorf("DiscoverSessionAt walked root %d times, want 0", got)
	}
	if got := counting.Count(testutil.FSOpReadDir, filepath.Join(root, "brain")); got != 0 {
		t.Errorf("DiscoverSessionAt listed root/brain %d times, want 0", got)
	}
	if tc.Discover.WantZeroParentSubagentReaddir != "" {
		parentSubDir := filepath.Join(root, "brain", tc.Discover.WantZeroParentSubagentReaddir, ".system_generated", "subagents")
		if got := counting.Count(testutil.FSOpReadDir, parentSubDir); got != 0 {
			t.Errorf("DiscoverSessionAt listed parent subagents dir %q %d times, want 0", parentSubDir, got)
		}
	}
	if len(tc.Discover.WantExactReads) > 0 {
		for _, wantRead := range tc.Discover.WantExactReads {
			expanded := strings.ReplaceAll(wantRead, "ROOT", root)
			if got := counting.Count(testutil.FSOpReadFile, expanded); got != 1 {
				t.Errorf("ReadFile on %q = %d, want 1", expanded, got)
			}
		}
	}

	membersByID := make(map[ingest.SessionID]ingest.LocatedMember, len(build.Members))
	for _, m := range build.Members {
		if m.Role != ingest.CohortRole(0) || m.Outcome != ingest.LocateOutcome(0) {
			t.Errorf("member %s carries non-zero role/outcome", m.ID)
		}
		membersByID[m.ID] = m
	}
	if len(build.Members) != len(tc.Discover.WantMembers) {
		t.Fatalf("members = %d, want %d", len(build.Members), len(tc.Discover.WantMembers))
	}
	for _, wantID := range tc.Discover.WantMembers {
		m, ok := membersByID[ingest.SessionID(wantID)]
		if !ok {
			t.Fatalf("missing member %s", wantID)
		}
		wantSrc, hasFull := fullByID[ingest.SessionID(wantID)]
		if hasFull {
			if m.Source == nil || !reflect.DeepEqual(*m.Source, wantSrc) {
				t.Errorf("member %s parity mismatch:\n got: %+v\nwant: %+v", wantID, m.Source, wantSrc)
			}
		}
	}
	for _, unreadable := range tc.Discover.WantUnreadable {
		m := membersByID[ingest.SessionID(unreadable.ID)]
		if m.Source != nil || m.Unreadable != ingest.UnreadableSourceGone {
			t.Errorf("unreadable %s = (src=%v, reason=%v), want SourceGone", unreadable.ID, m.Source, m.Unreadable)
		}
	}

	locatedMember := membersByID[at.ID]
	if tc.Discover.WantProbe == nil {
		if locatedMember.ParentProbe != nil {
			t.Errorf("unexpected ParentProbe: %+v", locatedMember.ParentProbe)
		}
	} else {
		if locatedMember.ParentProbe == nil {
			t.Fatal("expected non-nil ParentProbe")
		}
		if locatedMember.ParentProbe.Kind != ingest.ProbeRow ||
			locatedMember.ParentProbe.Harness != ingest.HarnessAntigravityCLI ||
			locatedMember.ParentProbe.ID.String() != tc.Discover.WantProbe.ID {
			t.Errorf("ParentProbe = %+v, want ProbeRow(antigravity-cli, %s)", locatedMember.ParentProbe, tc.Discover.WantProbe.ID)
		}
	}
}

func TestAntigravityCLIScopedLocatorProbeRowPipeline(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const (
		parentID = "11111111-1111-4111-8111-111111111111"
		childID  = "22222222-2222-4222-8222-222222222222"
	)
	for _, pair := range []struct {
		id      string
		content string
	}{
		{parentID, `{"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-01-02T03:04:00Z","content":"Root request"}` + "\n"},
		{childID, `{"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-01-02T03:04:01Z","content":"Child request"}` + "\n"},
	} {
		logsDir := filepath.Join(root, "brain", pair.id, ".system_generated", "logs")
		if err := os.MkdirAll(logsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(pair.content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := sqlite.OpenConn(filepath.Join(root, "conversation_summaries.db"), sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{sql: `CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, workspace_uris text NOT NULL DEFAULT '[]', parent_conversation_id text NOT NULL DEFAULT '', agent_name text NOT NULL DEFAULT '')`},
		{sql: `INSERT INTO conversation_summaries VALUES (?, '["file:///synthetic/ws"]', '', 'main')`, args: []any{parentID}},
		{sql: `INSERT INTO conversation_summaries VALUES (?, '["file:///synthetic/ws"]', ?, 'worker')`, args: []any{childID, parentID}},
	} {
		if err := sqlitex.ExecuteTransient(conn, row.sql, &sqlitex.ExecOptions{Args: row.args}); err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	dbFile := storetest.CopyGoldenDB(t)
	st, err := store.Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	scope, err := ingest.NewSessionScope([]ingest.SessionID{ingest.SessionID(childID)}, ingest.RelatedInclude)
	if err != nil {
		t.Fatal(err)
	}
	fsys := &ingest.OSFileSystem{}
	pipeline, err := newTestPipeline(
		fsys,
		testutil.DefaultGitResolver(),
		ingest.DefaultAdapterRegistry,
		ingest.PipelineConfig{
			Sources:     map[ingest.Harness]ingest.SourceConfig{ingest.HarnessAntigravityCLI: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(root)}}},
			OutputDir:   ingest.ResolvedPath(outDir),
			Scope:       &scope,
			Parallelism: 1,
		},
		ingest.WithSalt(st.InstallationSalt()),
		ingest.WithStore(st),
		ingest.WithMetricsStore(st),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fsys, ingest.IndexerRegistryOptions{})),
	)
	if err != nil {
		t.Fatal(err)
	}
	res, err := pipeline.Run(context.Background())
	if err != nil {
		t.Fatalf("scoped Pipeline.Run: %v", err)
	}
	if res.ScopeReport == nil {
		t.Fatal("ScopeReport is nil")
	}
	roles := make(map[string]ingest.CohortRole)
	for _, member := range res.ScopeReport.Members {
		roles[member.ID.String()] = member.Role
	}
	if roles[childID] != ingest.CohortSelected {
		t.Errorf("child role = %v, want CohortSelected", roles[childID])
	}
	if roles[parentID] != ingest.CohortAncestor {
		t.Errorf("parent role = %v, want CohortAncestor via ProbeRow", roles[parentID])
	}
}
