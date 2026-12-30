package ingest

import (
	_ "embed"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/salt"
)

//go:embed testdata/folder_from_a_name.yaml
var folderFromANameYAML []byte

//go:embed testdata/cwd_provenance_kinds.yaml
var cwdProvenanceKindsYAML []byte

// TestEveryProvenanceKindIsPlaced pins the exact set of kinds and whether each
// names a folder. A value outside the set names none.
func TestEveryProvenanceKindIsPlaced(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Kinds []struct {
			Kind        CWDProvenanceKind `yaml:"kind"`
			NamesFolder bool              `yaml:"namesFolder"`
		} `yaml:"kinds"`
	}
	if err := yaml.Unmarshal(cwdProvenanceKindsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var placed []CWDProvenanceKind
	for _, row := range fixture.Kinds {
		placed = append(placed, row.Kind)
		if got := row.Kind.NamesFolder(); got != row.NamesFolder {
			t.Errorf("%s names a folder = %t, want %t", row.Kind, got, row.NamesFolder)
		}
	}
	want := slices.Clone(AllCWDProvenanceKinds)
	slices.Sort(placed)
	slices.Sort(want)
	if !slices.Equal(placed, want) {
		t.Errorf("the fixture places %v, and the closed set is %v", placed, want)
	}
	for _, unknown := range []CWDProvenanceKind{"", "source_added_later"} {
		if unknown.NamesFolder() {
			t.Errorf("%q names a folder", unknown)
		}
	}
}

// TestFolderFromANameIsKnownOnlyWhenTheWholeNameLeadsToIt runs
// testdata/folder_from_a_name.yaml through each adapter's own discovery and
// extraction over a repository on the disk, because both decode the name against
// the folders that exist.
func TestFolderFromANameIsKnownOnlyWhenTheWholeNameLeadsToIt(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string            `yaml:"name"`
			Harness   Harness           `yaml:"harness"`
			Folder    string            `yaml:"folder"`
			Workspace string            `yaml:"workspace"`
			Present   bool              `yaml:"present"`
			Also      string            `yaml:"also"`
			Want      CWDProvenanceKind `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := yaml.Unmarshal(folderFromANameYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{}
	for _, name := range fixture.RequiredNames {
		required[name] = true
	}
	const id = "00000000-0000-4000-8000-000000000020"
	for _, c := range fixture.Cases {
		if !required[c.Name] {
			t.Fatalf("case %q is not required by name, or is listed twice", c.Name)
		}
		delete(required, c.Name)
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			base := folderWithAPlainPath(t)
			repository := filepath.Join(base, "tools")
			folder := filepath.Join(repository, c.Folder)
			if err := os.MkdirAll(filepath.Join(repository, ".git"), 0o700); err != nil {
				t.Fatal(err)
			}
			if c.Present {
				if err := os.MkdirAll(folder, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if c.Also != "" {
				if err := os.MkdirAll(filepath.Join(repository, c.Also), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			root := filepath.Join(repository, "transcripts")
			var path, body string
			var adapter SourceAdapter
			switch c.Harness {
			case HarnessClaudeCode:
				workspace := c.Workspace
				if workspace == "" {
					workspace = claudeSlugName(folder)
				}
				path = filepath.Join(root, workspace, id+".jsonl")
				body = `{"type":"user","sessionId":"` + id + `","timestamp":"2024-01-02T03:12:00Z","message":{"role":"user","content":"synthetic request"}}`
				adapter = NewClaudeAdapter(&OSFileSystem{}, &ExecGitResolver{}, salt.Salt{})
			case HarnessCursor:
				workspace := c.Workspace
				if workspace == "" {
					workspace = cursorSlug(folder)
				}
				path = filepath.Join(root, workspace, cursorAgentTranscriptsDir, id, id+".jsonl")
				body = `{"role":"user","message":{"content":[{"type":"text","text":"synthetic request"}]}}`
				adapter = NewCursorAdapter(&OSFileSystem{}, &ExecGitResolver{}, salt.Salt{})
			default:
				t.Fatalf("unknown harness %q", c.Harness)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			sessions, err := adapter.Discover(t.Context(), SourceConfig{Enabled: true, Paths: []ResolvedPath{ResolvedPath(root)}})
			if err != nil || len(sessions) != 1 {
				t.Fatalf("discovery = %+v, %v", sessions, err)
			}
			meta, err := adapter.ExtractMetadata(t.Context(), sessions[0])
			if err != nil {
				t.Fatal(err)
			}
			if got := publicationCWDProvenance(meta, sessions[0]); got != c.Want {
				t.Errorf("provenance = %s, want %s; discovery gave the folder %q", got, c.Want, sessions[0].CWD)
			}
		})
	}
	if len(required) != 0 {
		t.Fatalf("missing cases: %v", required)
	}
}

// folderWithAPlainPath is a folder of this test whose whole path is letters,
// digits and separators. Claude Code writes every other character as a dash, and
// the adapter reads a dash back only as a separator or a dash.
func folderWithAPlainPath(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the temporary folders of a Windows account have no plain path")
	}
	made, err := os.MkdirTemp("/tmp", "folders")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(made) })
	base, err := filepath.EvalSymlinks(made)
	if err != nil {
		t.Fatal(err)
	}
	return base
}

// TestProvenanceOfAStoredCopyComesFromTheRecordedTranscript reads a session
// through Peasant's own copy: a Strike session without a worktree still has no
// known folder, although the copy lies elsewhere than its stored worktree.
func TestProvenanceOfAStoredCopyComesFromTheRecordedTranscript(t *testing.T) {
	t.Parallel()
	storage := "/data/sessions"
	meta := UnifiedMetadata{ModelHarness: HarnessStrike, Source: SourceInfo{FilePath: storage + "/one.jsonl"}, Git: GitContext{Worktree: &storage}}
	session := DiscoveredSession{Harness: HarnessStrike, SourcePath: "/data/peasant-sync/host/one/one--transcript.jsonl"}
	if got := publicationCWDProvenance(&meta, session); got != CWDSourceAbsent {
		t.Errorf("provenance = %s, want %s", got, CWDSourceAbsent)
	}
}
