package ingest

import (
	"bytes"
	_ "embed"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/incomplete_active_settle.yaml
var incompleteActiveSettleYAML []byte

//go:embed testdata/incomplete_active_settle.manifest.yaml
var incompleteActiveSettleManifestYAML []byte

type incompleteActiveSettleCase struct {
	Name                     string `yaml:"name"`
	ActiveGenerationID       string `yaml:"activeGenerationId"`
	Completeness             string `yaml:"completeness"`
	ArtifactHash             string `yaml:"artifactHash"`
	IncompleteArtifactHash   string `yaml:"incompleteArtifactHash"`
	IncompleteIndexerVersion *int   `yaml:"incompleteIndexerVersion"`
	ActiveAdapterVersion     *int   `yaml:"activeAdapterVersion"`
	TargetIndexerVersion     int    `yaml:"targetIndexerVersion"`
	TargetAdapterVersion     int    `yaml:"targetAdapterVersion"`
	WantSettled              bool   `yaml:"wantSettled"`
}

type incompleteActiveSettleDocument struct {
	Cases []incompleteActiveSettleCase `yaml:"cases"`
}

type incompleteActiveSettleManifest struct {
	RequiredNames []string `yaml:"requiredNames"`
}

// TestIncompleteActivePreviewSettles covers the settle and invalidation arms
// (source artifact changed, indexer bump, adapter bump, and non-incomplete
// active generation) for incompleteActivePreviewSettles.
func TestIncompleteActivePreviewSettles(t *testing.T) {
	t.Parallel()
	var doc incompleteActiveSettleDocument
	dec := yaml.NewDecoder(bytes.NewReader(incompleteActiveSettleYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode incomplete active settle fixture: %v", err)
	}
	var manifest incompleteActiveSettleManifest
	mdec := yaml.NewDecoder(bytes.NewReader(incompleteActiveSettleManifestYAML))
	mdec.KnownFields(true)
	if err := mdec.Decode(&manifest); err != nil {
		t.Fatalf("decode incomplete active settle manifest: %v", err)
	}
	seen := make(map[string]bool, len(doc.Cases))
	for _, c := range doc.Cases {
		seen[c.Name] = true
	}
	for _, req := range manifest.RequiredNames {
		if !seen[req] {
			t.Fatalf("missing required fixture case %q", req)
		}
	}

	for _, tc := range doc.Cases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			completeness, err := indexformat.NewGenerationCompleteness(tc.Completeness)
			if err != nil {
				t.Fatalf("invalid completeness %q: %v", tc.Completeness, err)
			}
			artifactHash := tc.ArtifactHash
			incompleteHash := tc.IncompleteArtifactHash
			state := &SessionIndexState{
				ActiveGenerationID:             tc.ActiveGenerationID,
				ActiveGenerationCompleteness:   completeness,
				ArtifactHash:                   &artifactHash,
				IncompleteArtifactHash:         &incompleteHash,
				IncompleteIndexerVersion:       tc.IncompleteIndexerVersion,
				ActiveGenerationAdapterVersion: tc.ActiveAdapterVersion,
			}
			target := HarvesterVersions{
				IndexerVersion: tc.TargetIndexerVersion,
				AdapterVersion: tc.TargetAdapterVersion,
			}
			if got := incompleteActivePreviewSettles(state, target); got != tc.WantSettled {
				t.Fatalf("incompleteActivePreviewSettles() = %v, want %v", got, tc.WantSettled)
			}
		})
	}
}
