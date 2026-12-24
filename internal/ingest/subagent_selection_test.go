package ingest_test

import (
	_ "embed"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/selectionfilter"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/subagent_selection.yaml
var subagentSelectionYAML []byte

type subagentSelectionCase struct {
	Name           string                    `yaml:"name"`
	NewBranches    bool                      `yaml:"newBranches"`
	Projects       []config.ProjectSelection `yaml:"projects"`
	Sessions       []string                  `yaml:"sessions"`
	Exclude        []string                  `yaml:"exclude"`
	LeftOutBranch  string                    `yaml:"leftOutBranch"`
	SubagentBranch string                    `yaml:"subagentBranch"`
	WantImported   []string                  `yaml:"wantImported"`
	WantInherited  []string                  `yaml:"wantInherited"`
}

// subagentSelectionNames are the sessions of the fixture, in ID order, and the
// position of the one that started each. The last parent is not discovered.
var subagentSelectionNames = []struct {
	name   string
	parent int
}{{"chosen", 0}, {"chosen-subagent", 1}, {"left-out", 0}, {"left-out-subagent", 3}, {"orphan", 9}}

func subagentSelectionID(position int) string {
	return fmt.Sprintf("84000000-0000-4000-8000-%012d", position)
}

func TestSubagentSessionsFollowALeftOutParent(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string                `yaml:"requiredNames"`
		Harnesses     []ingest.Harness        `yaml:"harnesses"`
		Cases         []subagentSelectionCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(subagentSelectionYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		for _, harness := range fixture.Harnesses {
			t.Run(test.Name+"/"+harness.String(), func(t *testing.T) {
				t.Parallel()
				mfs := testutil.NewMemFS()
				ids := map[string]string{}
				var sessions []ingest.DiscoveredSession
				metadata := map[ingest.SessionID]*ingest.UnifiedMetadata{}
				for index, row := range subagentSelectionNames {
					id := subagentSelectionID(index + 1)
					ids[row.name] = id
					source := fmt.Sprintf("%s/%s.jsonl", testSourceDir, id)
					setupSourceFile(t, mfs, source)
					session := makeDiscoveredSession(t, id, source, time.Now().Add(-time.Hour))
					session.Harness, session.CWD, session.Branch = harness, "/work/tool", "main"
					if row.name == "left-out" && test.LeftOutBranch != "" {
						session.Branch = test.LeftOutBranch
					}
					if row.parent != 0 {
						parent := ingest.SessionID(subagentSelectionID(row.parent))
						session.ParentUUID, session.Branch = &parent, test.SubagentBranch
					}
					sessions = append(sessions, session)
					metadata[session.SessionID] = makeMinimalMeta(t, id)
					metadata[session.SessionID].ModelHarness = harness
				}
				named := func(names []string) []string {
					var out []string
					for _, name := range names {
						out = append(out, ids[name])
					}
					return out
				}
				saved := config.BaseConfig()
				saved.Selection = config.SelectionConfig{
					Mode: config.SelectionModeSelected, AutoIngestNewBranches: test.NewBranches,
					Harnesses: map[string]config.SelectionHarnessConfig{harness.String(): {
						Projects: test.Projects, Sessions: named(test.Sessions),
						Exclusions: config.SelectionExclusions{Sessions: named(test.Exclude)},
					}},
				}
				git := &testutil.StubGitResolver{Remote: "https://github.com/acme/tool.git"}
				filter, _ := selectionfilter.New(saved, git, subagentSelectionPaths{})
				pipeline, err := newTestPipeline(mfs, git,
					map[ingest.Harness]ingest.AdapterFactory{harness: makeStubAdapter(sessions, metadata)},
					makePipelineConfig(testOutputDir, func(cfg *ingest.PipelineConfig) {
						cfg.DryRun = true
						cfg.Sources = map[ingest.Harness]ingest.SourceConfig{harness: {Enabled: true, Paths: []ingest.ResolvedPath{testSourceDir}}}
						cfg.PrepareSessionFilter, cfg.SessionFilter, cfg.SessionExclusionFilter = filter.Prepare, filter.Match, filter.Excludes
					}))
				if err != nil {
					t.Fatal(err)
				}
				result, err := pipeline.Run(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				var imported []string
				for _, session := range result.Sessions {
					if !session.ExcludedBySelection {
						imported = append(imported, session.SessionID.String())
					}
				}
				want := named(test.WantImported)
				if !ingest.IndependentAdmissionHarness(harness) {
					want = named(test.WantInherited)
				}
				slices.Sort(imported)
				slices.Sort(want)
				if !slices.Equal(imported, want) {
					t.Errorf("imported %v, want %v", imported, want)
				}
			})
		}
	}
}

// subagentSelectionPaths takes a folder for what it is called.
type subagentSelectionPaths struct{}

func (subagentSelectionPaths) Resolve(dir string) (ingest.ClonePath, error) {
	return ingest.ClonePath(dir), nil
}
