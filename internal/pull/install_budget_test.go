package pull_test

import (
	"context"
	_ "embed"
	"path/filepath"
	"testing"

	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/pull"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/install-durability-budget.yaml
var installDurabilityBudgetYAML []byte

// durabilityBudgetCase is one scenario of the install-path durability contract:
// a bounded pull run whose barrier, ancestor-flush, and digest counts must stay
// within the measured derivation recorded in the fixture.
type durabilityBudgetCase struct {
	Name          string `yaml:"name"`
	Pulls         int    `yaml:"pulls"`
	ForcedOn      []int  `yaml:"forcedOn"`
	MaxBarriers   int    `yaml:"maxBarriers"`
	MaxBlobHashes int    `yaml:"maxBlobHashes"`
}

type durabilityBudget struct {
	RequiredNames                []string               `yaml:"requiredNames"`
	Cases                        []durabilityBudgetCase `yaml:"cases"`
	MaxAncestorChainBarriers     int                    `yaml:"maxAncestorChainBarriers"`
	StagedFileBarriersPerInstall int                    `yaml:"stagedFileBarriersPerInstall"`
}

func loadDurabilityBudget(t *testing.T) durabilityBudget {
	t.Helper()
	var corpus durabilityBudget
	if err := yaml.Unmarshal(installDurabilityBudgetYAML, &corpus); err != nil {
		t.Fatal(err)
	}
	if corpus.MaxAncestorChainBarriers < 1 || corpus.StagedFileBarriersPerInstall < 1 {
		t.Fatal("durability budget fixture must bound the ancestor chain and the per-file barriers")
	}
	seen := make(map[string]bool)
	for _, c := range corpus.Cases {
		if c.Name == "" || seen[c.Name] {
			t.Fatalf("empty/duplicate durability budget case name: %q", c.Name)
		}
		if c.Pulls < 1 || c.MaxBarriers < 1 || c.MaxBlobHashes < 1 {
			t.Fatalf("incomplete durability budget case: %q", c.Name)
		}
		for _, index := range c.ForcedOn {
			if index < 0 || index >= c.Pulls {
				t.Fatalf("forced pull index %d outside the %d pulls of case %q", index, c.Pulls, c.Name)
			}
		}
		seen[c.Name] = true
	}
	for _, name := range corpus.RequiredNames {
		if !seen[name] {
			t.Fatalf("required durability budget case missing: %s", name)
		}
	}
	return corpus
}

// countingSync records every durability barrier the pipeline takes, classified
// by where in the install namespace it lands.
type countingSync struct {
	barriers       int
	ancestor       int
	stagedBlob     int
	stagedMeta     int
	stagedManifest int
}

func (c *countingSync) sync(path string) error {
	c.barriers++
	switch filepath.Base(path) {
	case pull.TranscriptFilename:
		c.stagedBlob++
	case pull.MetadataFilename:
		c.stagedMeta++
	case pull.ManifestFilename:
		c.stagedManifest++
	default:
		// The ancestor chain: the pulls root and the data anchor above it (the
		// host namespace below the root is the publish move's own barrier). The
		// chain has exactly three directories; see the fixture's derivation.
		if path == testPullsRoot || path == filepath.Dir(testPullsRoot) {
			c.ancestor++
		}
	}
	return nil
}

func countCounter(events []perf.Event, name perf.CounterName) int64 {
	var total int64
	for _, event := range events {
		if event.Kind == perf.EventKindCounter && event.CounterName == name {
			total += event.CounterValue
		}
	}
	return total
}

// TestContentInstallDurabilityBudget gates the install path's durability
// protocol: a successful pull run may take no more barriers and blob digest
// passes than the measured contract in testdata/install-durability-budget.yaml,
// must flush the ancestor chain once per run (not once per transcript), and
// must barrier every staged file before the journal names its bytes. The gate
// asserts the invariants, not wall times: a change to the protocol must update
// the contract consciously.
func TestContentInstallDurabilityBudget(t *testing.T) {
	t.Parallel()
	corpus := loadDurabilityBudget(t)
	for _, budgetCase := range corpus.Cases {
		t.Run(budgetCase.Name, func(t *testing.T) {
			t.Parallel()
			fs := testutil.NewMemFS()
			counts := &countingSync{}
			reader := happyReader()
			st := &testutil.StubPullStore{}
			p := pull.NewPipeline(reader, treeRenameFS{fs}, st, testutil.NewFixedClock(), testCreds(), testPullsRoot,
				pull.WithInstallSync(counts.sync),
				// In-memory filesystem: no cross-process lock file exists to take.
				pull.WithInstallLock(func(context.Context, string, schema.TranscriptID) (func() error, error) {
					return func() error { return nil }, nil
				}))
			collector := perf.NewCollector()
			ctx := perf.ContextWithRecorder(context.Background(), collector)

			forced := make(map[int]bool, len(budgetCase.ForcedOn))
			for _, index := range budgetCase.ForcedOn {
				forced[index] = true
			}
			installs := 0
			for index := 0; index < budgetCase.Pulls; index++ {
				result, err := p.PullTranscript(ctx, newRef(t), pull.PullOptions{Force: forced[index]})
				if err != nil {
					t.Fatalf("pull %d: %v", index, err)
				}
				switch result.Status {
				case pull.PullStatusPulled:
					installs++
				case pull.PullStatusUpToDate:
					// Already current: installs nothing, barriers nothing.
				default:
					t.Fatalf("pull %d: unexpected status %v", index, result.Status)
				}
			}

			if counts.barriers > budgetCase.MaxBarriers {
				t.Errorf("durability barriers = %d, want <= %d (install-durability-budget contract)", counts.barriers, budgetCase.MaxBarriers)
			}
			if hashes := int(countCounter(collector.Events(), perf.CounterPullBlobHashes)); hashes > budgetCase.MaxBlobHashes {
				t.Errorf("blob read+hash passes = %d, want <= %d (install-durability-budget contract)", hashes, budgetCase.MaxBlobHashes)
			}
			// The ancestor chain is a run-wide durability point: it must not be
			// re-flushed per transcript, whatever the transcript count.
			if counts.ancestor > corpus.MaxAncestorChainBarriers {
				t.Errorf("ancestor-chain barriers = %d, want <= %d for %d transcripts (one flush per run)", counts.ancestor, corpus.MaxAncestorChainBarriers, budgetCase.Pulls)
			}
			// Every staged file must reach durability before the journal names
			// its bytes: exactly one barrier per staged file per content install.
			want := installs * corpus.StagedFileBarriersPerInstall
			for name, got := range map[string]int{
				"staged transcript blob": counts.stagedBlob,
				"staged metadata":        counts.stagedMeta,
				"staged manifest":        counts.stagedManifest,
			} {
				if got != want {
					t.Errorf("%s barriers = %d, want %d for %d installs", name, got, want, budgetCase.Pulls)
				}
			}
		})
	}
}
