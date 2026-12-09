package pull_test

import (
	"context"
	_ "embed"
	"errors"
	"path/filepath"
	"strings"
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
	MinBarriersPerInstall        barrierMinima          `yaml:"minBarriersPerInstall"`
}

// barrierMinima are exact per-install floors for the load-bearing durability
// points of the install protocol. Deleting any of them lowers its class below
// the floor even though the per-case total ceiling would still pass.
type barrierMinima struct {
	// JournalFile is the journal.tmp flush that makes the journal bytes
	// durable before the journal rename.
	JournalFile int `yaml:"journalFile"`
	// InstallRoot is the install-namespace directory ({pullsRoot}/{host}/
	// .install-<id>): the post-rename journal flush, the publish move's root
	// flush, the recovery move's root flush, and the backup/journal cleanup
	// flushes.
	InstallRoot int `yaml:"installRoot"`
	// HostDir is the host namespace ({pullsRoot}/{host}), flushed by the
	// publish move and the recovery move of every install.
	HostDir int `yaml:"hostDir"`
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
	if corpus.MinBarriersPerInstall.JournalFile < 1 || corpus.MinBarriersPerInstall.InstallRoot < 1 || corpus.MinBarriersPerInstall.HostDir < 1 {
		t.Fatal("durability budget fixture must floor the journal, install-root, and host-dir barriers")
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
	hostDir string // {pullsRoot}/{villageHost}: the parent every publish move flushes

	barriers        int
	ancestor        int // the chain levels only the run-wide flush touches (see sync)
	hostDirBarriers int
	stagedBlob      int
	stagedMeta      int
	stagedManifest  int
	installRootDir  int
	journalFile     int
}

func (c *countingSync) sync(path string) error {
	c.barriers++
	// The ancestor chain, classified structurally rather than by basename:
	// the run-wide flush walks {pullsRoot}/{host}, {pullsRoot}, and the data
	// anchor once per run. The host namespace is re-flushed by every publish
	// move, so the once-per-run invariant is carried by the two chain levels
	// ONLY the chain flush touches ({pullsRoot} and the data anchor); the
	// fixture's derivation names all three.
	if path == testPullsRoot || path == filepath.Dir(testPullsRoot) {
		c.ancestor++
		return nil
	}
	// The host namespace is the publish/recovery moves' parent barrier target.
	if path == c.hostDir {
		c.hostDirBarriers++
		return nil
	}
	// Only a path inside an install namespace can be a staged file, an owner
	// marker, a journal file, or an install root: assert the namespace
	// membership BEFORE the basename switch, so a same-named file elsewhere in
	// the tree can never be misclassified as install-path work.
	if !strings.HasPrefix(path, c.hostDir+string(filepath.Separator)+".install-") {
		return nil
	}
	switch base := filepath.Base(path); {
	case base == pull.TranscriptFilename:
		c.stagedBlob++
	case base == pull.MetadataFilename:
		c.stagedMeta++
	case base == pull.ManifestFilename:
		c.stagedManifest++
	case base == "journal.json.tmp":
		c.journalFile++
	case filepath.Dir(path) == c.hostDir && strings.HasPrefix(base, ".install-"):
		c.installRootDir++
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
			counts := &countingSync{hostDir: filepath.Join(testPullsRoot, testutil.TestVillageHost)}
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
			// Cross-check the pull.fsyncs counter against the injected
			// reality: every barrier the pipeline took must be recorded in the
			// profile counter exactly once, so a shared profile's headline
			// number can never silently diverge from the protocol.
			if counted := countCounter(collector.Events(), perf.CounterPullFsyncs); counted != int64(counts.barriers) {
				t.Errorf("pull.fsyncs counter = %d, want %d (every injected barrier must be counted once)", counted, counts.barriers)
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
			// Per-point minima: deleting a load-bearing durability point — the
			// journal flush, the post-rename journal flush, a publish/recovery
			// move flush, or a cleanup flush — lowers its class below the floor
			// even though the total ceiling above would still pass.
			minima := map[string]int{
				"journal file":     corpus.MinBarriersPerInstall.JournalFile * installs,
				"install-root dir": corpus.MinBarriersPerInstall.InstallRoot * installs,
				"host dir (moves)": corpus.MinBarriersPerInstall.HostDir * installs,
			}
			for name, floor := range minima {
				var got int
				switch name {
				case "journal file":
					got = counts.journalFile
				case "install-root dir":
					got = counts.installRootDir
				case "host dir (moves)":
					got = counts.hostDirBarriers
				}
				if got < floor {
					t.Errorf("%s barriers = %d, want >= %d for %d installs (a durability point was dropped)", name, got, floor, installs)
				}
			}
		})
	}
}

// errInjectedSyncFailure is the fault the failure-path budget case injects: a
// durability barrier that refuses to complete.
var errInjectedSyncFailure = errors.New("injected sync failure")

// faultSync wraps countingSync and fails a chosen class of barrier, so the
// failure path's counter semantics can be pinned next to the clean runs'.
type faultSync struct {
	countingSync
	failOn func(path string) bool
}

func (f *faultSync) sync(path string) error {
	err := f.countingSync.sync(path)
	if err == nil && f.failOn(path) {
		return errInjectedSyncFailure
	}
	return err
}

// TestContentInstallDurabilityBudgetSyncFailure extends the budget gate to the
// failure path: syncBarrier records pull.fsyncs BEFORE the barrier executes, so
// an injected sync failure must still leave the counter exactly equal to the
// number of barriers the pipeline attempted. This pins the documented
// counted-as-attempted semantics (round-1 finding 7) on the path where a
// clean-run equality check never reaches.
func TestContentInstallDurabilityBudgetSyncFailure(t *testing.T) {
	t.Parallel()
	fs := testutil.NewMemFS()
	counts := &faultSync{
		countingSync: countingSync{hostDir: filepath.Join(testPullsRoot, testutil.TestVillageHost)},
		// Fail the first staged-blob flush, so the fault fires mid-install
		// after the run-wide ancestor chain has already taken its barriers.
		failOn: func(path string) bool {
			return filepath.Base(path) == pull.TranscriptFilename
		},
	}
	st := &testutil.StubPullStore{}
	p := pull.NewPipeline(happyReader(), treeRenameFS{fs}, st, testutil.NewFixedClock(), testCreds(), testPullsRoot,
		pull.WithInstallSync(counts.sync),
		// In-memory filesystem: no cross-process lock file exists to take.
		pull.WithInstallLock(func(context.Context, string, schema.TranscriptID) (func() error, error) {
			return func() error { return nil }, nil
		}))
	collector := perf.NewCollector()
	ctx := perf.ContextWithRecorder(context.Background(), collector)

	result, err := p.PullTranscript(ctx, newRef(t), pull.PullOptions{})
	if err == nil {
		t.Fatalf("an injected sync failure must fail the pull, got result %+v", result)
	}
	// The fault must actually have fired mid-install: the staged blob barrier
	// was attempted (and failed), after earlier barriers succeeded.
	if counts.stagedBlob == 0 {
		t.Fatal("the staged-blob barrier was never attempted; the injected fault never fired")
	}
	if counted := countCounter(collector.Events(), perf.CounterPullFsyncs); counted != int64(counts.barriers) {
		t.Errorf("pull.fsyncs counter = %d, want %d (a failed barrier is still counted as attempted work)", counted, counts.barriers)
	}
}
