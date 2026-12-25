package ingest_test

import (
	_ "embed"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/testutil"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/progress_groups.yaml
var progressGroupsYAML []byte

type progressGroupsFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Rest          string   `yaml:"rest"`
	Cases         []struct {
		Name     string `yaml:"name"`
		Sessions []struct {
			ID     string `yaml:"id"`
			Parent string `yaml:"parent"`
		} `yaml:"sessions"`
		Groups []struct {
			Label string   `yaml:"label"`
			Of    []string `yaml:"of"`
		} `yaml:"groups"`
		Want []struct {
			Label string `yaml:"label"`
			Total int    `yaml:"total"`
		} `yaml:"want"`
	} `yaml:"cases"`
}

// groupSessionID spells a fixture's two-character name as a session id.
func groupSessionID(t testing.TB, name string) ingest.SessionID {
	t.Helper()
	id, err := ingest.NewSessionID(fmt.Sprintf("%s000000-0000-4000-8000-000000000000", name))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestPipelineCountsReadsByGroup runs the pipeline over sessions whose reading
// fails, which still counts them as read, and checks the groups it reports.
func TestPipelineCountsReadsByGroup(t *testing.T) {
	var fixture progressGroupsFixture
	if err := yaml.Unmarshal(progressGroupsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, row := range fixture.Cases {
		names = append(names, row.Name)
		t.Run(row.Name, func(t *testing.T) {
			fs := &noDeleteFileSystem{FileSystem: testutil.NewMemFS()}
			adapter := &failingCandidateAdapter{}
			for _, session := range row.Sessions {
				id := groupSessionID(t, session.ID)
				path := "/synthetic/" + id.String() + ".jsonl"
				if err := fs.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				found := ingest.DiscoveredSession{SessionID: id, Harness: ingest.HarnessClaudeCode, SourcePath: ingest.ResolvedPath(path), SourceFormat: ingest.SourceFormatJSONL, ModTime: time.Unix(1, 0)}
				if session.Parent != "" {
					parent := groupSessionID(t, session.Parent)
					found.ParentUUID = &parent
				}
				adapter.sessions = append(adapter.sessions, found)
			}
			progress := ingest.NewProgressState()
			if row.Groups != nil {
				groups := ingest.ReadGroups{Of: map[ingest.SessionID]int{}, Rest: fixture.Rest}
				for i, group := range row.Groups {
					groups.Labels = append(groups.Labels, group.Label)
					for _, name := range group.Of {
						groups.Of[groupSessionID(t, name)] = i
					}
				}
				progress.GroupReads(groups)
			}
			cfg := ingest.PipelineConfig{OutputDir: "/synthetic-output", Progress: progress, Parallelism: 2, Sources: map[ingest.Harness]ingest.SourceConfig{ingest.HarnessClaudeCode: {Enabled: true}}}
			adapters := map[ingest.Harness]ingest.AdapterFactory{ingest.HarnessClaudeCode: func(ingest.FileSystem, ingest.GitResolver, salt.Salt) ingest.SourceAdapter { return adapter }}
			pipeline, err := newTestPipeline(fs, testutil.NoGitResolver(), adapters, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, groups := progress.SnapshotReads(); groups != nil {
				t.Fatalf("groups before the run found its sessions = %+v, want none", groups)
			}
			if _, err := pipeline.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			stages, got := progress.SnapshotReads()
			want := []ingest.GroupProgress{}
			sum := 0
			for _, group := range row.Want {
				want = append(want, ingest.GroupProgress{Label: group.Label, Total: group.Total, Done: group.Total})
				sum += group.Total
			}
			if !slices.Equal(got, want) {
				t.Fatalf("groups = %+v, want %+v", got, want)
			}
			reading := stages[ingest.StageExtract]
			if row.Groups != nil && (reading.Total != sum || reading.Done != sum) {
				t.Fatalf("the groups add up to %d, the reading stage has %d of %d", sum, reading.Done, reading.Total)
			}
		})
	}
	slices.Sort(names)
	required := slices.Clone(fixture.RequiredNames)
	slices.Sort(required)
	if !slices.Equal(names, required) {
		t.Fatalf("cases = %v, want %v", names, required)
	}
}

// BenchmarkReadAdvance is what counting one session as read costs, with and
// without groups.
func BenchmarkReadAdvance(b *testing.B) {
	for _, grouped := range []bool{false, true} {
		b.Run(fmt.Sprintf("grouped=%t", grouped), func(b *testing.B) {
			progress, id := ingest.NewGroupedProgressForTest(b, grouped, 10_000)
			b.ResetTimer()
			for range b.N {
				progress.Update(ingest.ProgressEvent{Kind: ingest.KindAdvance, Stage: ingest.StageExtract, Delta: 1, Session: id})
			}
		})
	}
}

// BenchmarkPlanReads is what sorting ten thousand sessions into groups costs, once a run.
func BenchmarkPlanReads(b *testing.B) {
	for range b.N {
		ingest.NewGroupedProgressForTest(b, true, 10_000)
	}
}
