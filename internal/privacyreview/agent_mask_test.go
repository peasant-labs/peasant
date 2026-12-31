package privacyreview

import (
	_ "embed"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/password_masks.yaml
var passwordMasksYAML []byte

//go:embed testdata/password_masks.manifest.yaml
var passwordMasksManifestYAML []byte

func TestPasswordMask(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name   string   `yaml:"name"`
			Known  []string `yaml:"known"`
			Text   string   `yaml:"text"`
			Input  string   `yaml:"input"`
			Output string   `yaml:"output"`
			Want   string   `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(passwordMasksYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(passwordMasksManifestYAML, "password masks")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "password masks"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			if got := newPasswordMask(tc.Known).tool(tc.Text, tc.Input, tc.Output); got != tc.Want {
				t.Errorf("got  %s\nwant %s", got, tc.Want)
			}
		})
	}
}
