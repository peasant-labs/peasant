package sessionreview_test

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/written_values.yaml
var writtenValuesYAML []byte

//go:embed testdata/written_values.manifest.yaml
var writtenValuesManifestYAML []byte

func TestWrittenValues(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name     string   `yaml:"name"`
			Text     string   `yaml:"text"`
			Texts    []string `yaml:"texts"`
			Messages int      `yaml:"messages"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(writtenValuesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(writtenValuesManifestYAML, "written values")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			reviewer := sessionreview.NewReviewer(sessionreview.Options{})
			reviewer.Text(sessionreview.Place{Part: sessionreview.PartTranscript}, "", "", tc.Text)
			var texts []string
			messages := 0
			for _, finding := range reviewer.Findings() {
				if finding.Advisory {
					continue
				}
				if len(finding.Texts) == 0 {
					messages++
				}
				for _, text := range finding.Texts {
					if !slices.Contains(texts, text) {
						texts = append(texts, text)
					}
				}
			}
			if !slices.Equal(texts, tc.Texts) || messages != tc.Messages {
				t.Errorf("found %q and %d whole messages, want %q and %d", texts, messages, tc.Texts, tc.Messages)
			}
		})
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "written values"); err != nil {
		t.Fatal(err)
	}
}
