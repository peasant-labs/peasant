package discovery_test

import (
	"context"
	_ "embed"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/testutil"
	sqlite "github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/antigravity_cli.yaml
var antigravityCLIDiscoveryYAML []byte

//go:embed testdata/antigravity_cli.manifest.yaml
var antigravityCLIDiscoveryManifestYAML []byte

type antigravityCLIDiscoverySession struct {
	ID             string `yaml:"id"`
	TranscriptFull string `yaml:"transcriptFull"`
	Transcript     string `yaml:"transcript"`
}

type antigravityCLIDiscoveryCase struct {
	Name                  string                           `yaml:"name"`
	Op                    string                           `yaml:"op"`
	UseMemFS              bool                             `yaml:"useMemFS"`
	Root                  string                           `yaml:"root"`
	WorkspaceRel          string                           `yaml:"workspaceRel"`
	GitRemote             string                           `yaml:"gitRemote"`
	GitBranch             string                           `yaml:"gitBranch"`
	Sessions              []antigravityCLIDiscoverySession `yaml:"sessions"`
	ExtraFiles            map[string]string                `yaml:"extraFiles"`
	DBSetupSQL            string                           `yaml:"dbSetupSQL"`
	WantSessionCount      int                              `yaml:"wantSessionCount"`
	WantListingID         string                           `yaml:"wantListingID"`
	WantTitle             string                           `yaml:"wantTitle"`
	WantProjectName       string                           `yaml:"wantProjectName"`
	WantBranch            string                           `yaml:"wantBranch"`
	WantSourceSuffix      string                           `yaml:"wantSourceSuffix"`
	WantSourceOrigin      string                           `yaml:"wantSourceOrigin"`
	WantSubagentIDs       []string                         `yaml:"wantSubagentIDs"`
	WantProjectRoots      int                              `yaml:"wantProjectRoots"`
	WantProjectLabel      string                           `yaml:"wantProjectLabel"`
	WantSessionChildCount int                              `yaml:"wantSessionChildCount"`
}

func TestAntigravityCLIDiscoveryAndRootResolution(t *testing.T) {
	t.Parallel()
	var doc struct {
		Cases []antigravityCLIDiscoveryCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(antigravityCLIDiscoveryYAML, &doc); err != nil {
		t.Fatalf("decode antigravity_cli.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(antigravityCLIDiscoveryManifestYAML, "antigravity cli discovery")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(doc.Cases))
	seen := make(map[string]bool, len(doc.Cases))
	for _, tc := range doc.Cases {
		if tc.Name == "" || seen[tc.Name] {
			t.Fatalf("empty or duplicate case %q", tc.Name)
		}
		seen[tc.Name] = true
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "antigravity cli discovery"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			switch tc.Op {
			case "scan-states":
				runAntigravityCLIScanStatesCase(t, ctx)
			case "listing-source":
				runAntigravityCLIListingSourceCase(t, tc)
			default:
				runAntigravityCLIScanCase(t, ctx, tc)
			}
		})
	}
}

func runAntigravityCLIScanStatesCase(t *testing.T, ctx context.Context) {
	t.Helper()
	emptyCfg := &config.Config{
		Sources: config.SourcesConfig{
			AntigravityCLI: config.SourceProviderConfig{Enabled: true, Paths: nil},
		},
	}
	inv, listings, subagents := discovery.Scan(ctx, emptyCfg, testutil.NewMemFS(), testutil.NoGitResolver(), nil, nil, nil)
	gotEmpty, ok := inv[defaults.HarnessAntigravityCLI]
	if !ok || gotEmpty.State != discovery.DiscoveryUnavailable || gotEmpty.SessionCount != 0 {
		t.Fatalf("empty paths inventory = %+v (ok=%v), want unavailable with 0 sessions", gotEmpty, ok)
	}
	if len(listings) != 0 || len(subagents) != 0 {
		t.Fatalf("empty paths returned listings=%d subagents=%d, want 0/0", len(listings), len(subagents))
	}

	missingRoot := filepath.Join(t.TempDir(), "absent-antigravity-cli")
	missingCfg := &config.Config{
		Sources: config.SourcesConfig{
			AntigravityCLI: config.SourceProviderConfig{Enabled: true, Paths: []string{missingRoot}},
		},
	}
	inv, listings, subagents = discovery.Scan(ctx, missingCfg, &ingest.OSFileSystem{}, testutil.NoGitResolver(), nil, nil, nil)
	gotMissing, ok := inv[defaults.HarnessAntigravityCLI]
	if !ok || gotMissing.State != discovery.DiscoveryReady || gotMissing.SessionCount != 0 || !gotMissing.Absent {
		t.Fatalf("missing root inventory = %+v (ok=%v), want ready and absent with 0 sessions", gotMissing, ok)
	}
	if len(listings) != 0 || len(subagents) != 0 {
		t.Fatalf("missing root returned listings=%d subagents=%d, want 0/0", len(listings), len(subagents))
	}
}

func runAntigravityCLIListingSourceCase(t *testing.T, tc antigravityCLIDiscoveryCase) {
	t.Helper()
	sourcePath := filepath.Join(tc.Root, filepath.FromSlash(tc.WantSourceSuffix))
	session := ingest.DiscoveredSession{
		SessionID:        ingest.SessionID("11111111-1111-4111-8111-111111111111"),
		Harness:          defaults.HarnessAntigravityCLI,
		SourcePath:       ingest.ResolvedPath(sourcePath),
		OriginalRoot:     ingest.ResolvedPath(tc.Root),
		TranscriptOrigin: ingest.TranscriptOriginFile,
	}
	got := discovery.ListingSource(session)
	if got.Path != sourcePath || got.Root != tc.Root || got.Origin.String() != tc.WantSourceOrigin {
		t.Fatalf("ListingSource = %+v, want path=%q root=%q origin=%q", got, sourcePath, tc.Root, tc.WantSourceOrigin)
	}
	if err := got.Origin.Validate(); err != nil {
		t.Fatalf("ListingSource origin validation failed: %v", err)
	}
}

func runAntigravityCLIScanCase(t *testing.T, ctx context.Context, tc antigravityCLIDiscoveryCase) {
	t.Helper()
	root := tc.Root
	var workspaceDir string
	var fs ingest.FileSystem
	if tc.UseMemFS {
		if tc.DBSetupSQL != "" {
			t.Fatalf("case %q sets dbSetupSQL with useMemFS=true; SQLite sidecar setup requires OSFileSystem", tc.Name)
		}
		mem := testutil.NewMemFS()
		fs = mem
		workspaceDir = filepath.ToSlash(filepath.Join("/synthetic", tc.WorkspaceRel))
		writeFile := func(rel, content string) {
			abs := filepath.ToSlash(filepath.Join(root, rel))
			if err := mem.WriteFile(abs, []byte(content), 0o600); err != nil {
				t.Fatalf("write MemFS %s: %v", abs, err)
			}
		}
		for _, ses := range tc.Sessions {
			logsRel := filepath.ToSlash(filepath.Join("brain", ses.ID, ".system_generated", "logs"))
			if ses.TranscriptFull != "" {
				writeFile(logsRel+"/transcript_full.jsonl", strings.ReplaceAll(ses.TranscriptFull, "{{WORKSPACE_DIR}}", workspaceDir))
			}
			if ses.Transcript != "" {
				writeFile(logsRel+"/transcript.jsonl", strings.ReplaceAll(ses.Transcript, "{{WORKSPACE_DIR}}", workspaceDir))
			}
		}
		for rel, body := range tc.ExtraFiles {
			writeFile(rel, strings.ReplaceAll(body, "{{WORKSPACE_DIR}}", workspaceDir))
		}
	} else {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(base, "antigravity-cli")
		workspaceDir = filepath.Join(base, filepath.FromSlash(tc.WorkspaceRel))
		if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
			t.Fatal(err)
		}
		fs = &ingest.OSFileSystem{}
		writeFile := func(rel, content string) {
			abs := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", abs, err)
			}
			if err := os.WriteFile(abs, []byte(content), 0o600); err != nil {
				t.Fatalf("write %s: %v", abs, err)
			}
		}
		for _, ses := range tc.Sessions {
			logsRel := filepath.Join("brain", ses.ID, ".system_generated", "logs")
			if ses.TranscriptFull != "" {
				writeFile(filepath.Join(logsRel, "transcript_full.jsonl"), strings.ReplaceAll(ses.TranscriptFull, "{{WORKSPACE_DIR}}", workspaceDir))
			}
			if ses.Transcript != "" {
				writeFile(filepath.Join(logsRel, "transcript.jsonl"), strings.ReplaceAll(ses.Transcript, "{{WORKSPACE_DIR}}", workspaceDir))
			}
		}
		for rel, body := range tc.ExtraFiles {
			writeFile(rel, strings.ReplaceAll(body, "{{WORKSPACE_DIR}}", workspaceDir))
		}
		if tc.DBSetupSQL != "" {
			dbPath := filepath.Join(root, "conversation_summaries.db")
			conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
			if err != nil {
				t.Fatalf("create summaries db: %v", err)
			}
			sqlBody := strings.ReplaceAll(tc.DBSetupSQL, "{{WORKSPACE_DIR}}", filepath.ToSlash(workspaceDir))
			if err := sqlitex.ExecuteScript(conn, sqlBody, nil); err != nil {
				_ = conn.Close()
				t.Fatalf("seed summaries db: %v", err)
			}
			if err := conn.Close(); err != nil {
				t.Fatalf("close summaries db: %v", err)
			}
		}
	}

	git := &testutil.StubGitResolver{
		Remote:      tc.GitRemote,
		BranchName:  tc.GitBranch,
		WorktreeDir: workspaceDir,
	}
	cfg := &config.Config{
		Sources: config.SourcesConfig{
			AntigravityCLI: config.SourceProviderConfig{
				Enabled: true,
				Paths:   []string{root},
			},
		},
	}

	inv, listings, subagents := discovery.Scan(ctx, cfg, fs, git, nil, nil, nil)
	entry, ok := inv[defaults.HarnessAntigravityCLI]
	if !ok {
		t.Fatalf("inventory missing %q", defaults.HarnessAntigravityCLI)
	}
	if !entry.Enabled || entry.State != discovery.DiscoveryReady || entry.SessionCount != tc.WantSessionCount {
		t.Fatalf("inventory[antigravity-cli] = %+v, want enabled=true ready count=%d", entry, tc.WantSessionCount)
	}
	if len(listings) != tc.WantSessionCount {
		t.Fatalf("listings len = %d, want %d: %+v", len(listings), tc.WantSessionCount, listings)
	}

	listing := listings[0]
	if listing.Harness != defaults.HarnessAntigravityCLI.String() {
		t.Errorf("listing.Harness = %q, want %q", listing.Harness, defaults.HarnessAntigravityCLI)
	}
	if listing.SessionID != tc.WantListingID {
		t.Errorf("listing.SessionID = %q, want %q", listing.SessionID, tc.WantListingID)
	}
	if listing.Title != tc.WantTitle {
		t.Errorf("listing.Title = %q, want %q", listing.Title, tc.WantTitle)
	}
	if tc.WantProjectName != "" && listing.ProjectName != tc.WantProjectName {
		t.Errorf("listing.ProjectName = %q, want %q", listing.ProjectName, tc.WantProjectName)
	}
	if tc.WantBranch != "" && listing.Branch != tc.WantBranch {
		t.Errorf("listing.Branch = %q, want %q", listing.Branch, tc.WantBranch)
	}
	wantSuffix := filepath.FromSlash(tc.WantSourceSuffix)
	if !strings.HasSuffix(listing.Source.Path, wantSuffix) {
		t.Errorf("listing.Source.Path = %q, want suffix %q", listing.Source.Path, wantSuffix)
	}
	if listing.Source.Root != root {
		t.Errorf("listing.Source.Root = %q, want %q", listing.Source.Root, root)
	}
	if listing.Source.Origin.String() != tc.WantSourceOrigin {
		t.Errorf("listing.Source.Origin = %q, want %q", listing.Source.Origin, tc.WantSourceOrigin)
	}
	if !reflect.DeepEqual(listing.SubagentIDs, tc.WantSubagentIDs) {
		t.Errorf("listing.SubagentIDs = %v, want %v", listing.SubagentIDs, tc.WantSubagentIDs)
	}
	if !reflect.DeepEqual(subagents[tc.WantListingID], tc.WantSubagentIDs) {
		t.Errorf("subagents[%q] = %v, want %v", tc.WantListingID, subagents[tc.WantListingID], tc.WantSubagentIDs)
	}
	for _, childID := range tc.WantSubagentIDs {
		children, exists := subagents[childID]
		if !exists || len(children) != 0 {
			t.Errorf("subagents[%q] = %v (exists=%v), want discovered leaf with 0 children", childID, children, exists)
		}
		for _, row := range listings {
			if row.SessionID == childID {
				t.Errorf("child subagent %q leaked into root listings", childID)
			}
		}
	}

	if tc.WantProjectRoots > 0 {
		if listing.WorkingDir != workspaceDir {
			t.Fatalf("listing.WorkingDir = %q, want %q", listing.WorkingDir, workspaceDir)
		}
		prepared := discovery.PrepareSessionListingsWith(ctx, listings, ingest.NewPhysicalPathResolver(), nil)
		forest := discovery.BuildForest(prepared, nil, subagents)
		var projects, sessionNodes []onboarding.Node
		for _, node := range forest.Nodes {
			switch node.Kind {
			case onboarding.NodeKindProject:
				projects = append(projects, node)
			case onboarding.NodeKindSession:
				sessionNodes = append(sessionNodes, node)
			}
		}
		if len(projects) != tc.WantProjectRoots {
			t.Fatalf("resolved project roots = %d, want %d (%+v)", len(projects), tc.WantProjectRoots, projects)
		}
		if projects[0].Label != tc.WantProjectLabel {
			t.Errorf("project root label = %q, want %q", projects[0].Label, tc.WantProjectLabel)
		}
		if len(sessionNodes) != 1 || sessionNodes[0].ID != tc.WantListingID || sessionNodes[0].ChildCount != tc.WantSessionChildCount {
			t.Errorf("forest session nodes = %+v, want 1 root session %q with ChildCount=%d", sessionNodes, tc.WantListingID, tc.WantSessionChildCount)
		}
	}
}
