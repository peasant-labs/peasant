package ingest

import (
	_ "embed"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/opencode_reharvest.yaml
var openCodeReharvestYAML []byte

//go:embed testdata/opencode_reharvest.manifest.yaml
var openCodeReharvestManifestYAML []byte

// TestOpenCodeStoredVersionsAreStaleForReharvest proves a stored OpenCode row
// written by the pre-split-parts build (adapter 4, indexer 20) is stale against
// both the baseline registry and the managed generation repair target, and that
// the production refresh decision sends it to the native re-materialization
// step. This is the observable consequence of the version bump: the ordinary
// harvest re-reads and re-indexes the existing broken session instead of
// trusting its stored empty assistant turns.
func TestOpenCodeStoredVersionsAreStaleForReharvest(t *testing.T) {
	var document struct {
		Cases []struct {
			Name              string `yaml:"name"`
			StoredAdapter     int    `yaml:"stored_adapter_version"`
			StoredIndexer     int    `yaml:"stored_indexer_version"`
			Managed           bool   `yaml:"managed"`
			WantAdapterBehind bool   `yaml:"want_adapter_behind"`
			WantIndexerBehind bool   `yaml:"want_indexer_behind"`
			WantReason        string `yaml:"want_reason"`
			WantLane          string `yaml:"want_lane"`
		} `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(openCodeReharvestYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode OpenCode reharvest fixture: %v", err)
	}
	var manifest struct {
		RequiredNames []string `yaml:"requiredNames"`
	}
	if err := yaml.Unmarshal(openCodeReharvestManifestYAML, &manifest); err != nil {
		t.Fatalf("decode OpenCode reharvest manifest: %v", err)
	}
	present := make(map[string]bool, len(document.Cases))
	for _, testCase := range document.Cases {
		present[testCase.Name] = true
	}
	for _, required := range manifest.RequiredNames {
		if !present[required] {
			t.Fatalf("OpenCode reharvest fixture is missing required case %q", required)
		}
	}
	if len(manifest.RequiredNames) != len(document.Cases) {
		t.Fatalf("OpenCode reharvest manifest names %d cases but the fixture declares %d", len(manifest.RequiredNames), len(document.Cases))
	}

	for _, testCase := range document.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			targets := HarvesterVersionRegistry
			if testCase.Managed {
				targets = GenerationTargets(HarvesterVersionRegistry)
			}
			target := targets[HarnessOpenCode]
			adapter := testCase.StoredAdapter
			indexer := testCase.StoredIndexer
			if got := adapterRevisionBehind(&adapter, target); got != testCase.WantAdapterBehind {
				t.Errorf("stored adapter %d stale = %t, want %t (target %d)", adapter, got, testCase.WantAdapterBehind, target.AdapterVersion)
			}
			if got := indexer < target.IndexerVersion; got != testCase.WantIndexerBehind {
				t.Errorf("stored indexer %d stale = %t, want %t (target %d)", indexer, got, testCase.WantIndexerBehind, target.IndexerVersion)
			}
			decision := DecideRefresh(RefreshEvidence{
				StoredRow:           true,
				AdapterVersion:      adapter,
				AdapterTarget:       target.AdapterVersion,
				AdapterStampPresent: true,
				AdapterCanExtract:   false,
				AdapterUndeclared:   true,
				IndexerVersion:      indexer,
				IndexerTarget:       target.IndexerVersion,
				IndexProofPresent:   true,
			})
			if string(decision.Reason) != testCase.WantReason {
				t.Errorf("refresh reason = %q, want %q", decision.Reason, testCase.WantReason)
			}
			if string(decision.Lane) != testCase.WantLane {
				t.Errorf("refresh lane = %q, want %q", decision.Lane, testCase.WantLane)
			}
		})
	}
}
