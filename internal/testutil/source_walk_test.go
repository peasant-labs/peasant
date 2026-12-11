package testutil_test

import (
	_ "embed"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/go_tool_ignored_dirs.yaml
var goToolIgnoredDirsYAML []byte

//go:embed testdata/go_tool_ignored_dirs.manifest.yaml
var goToolIgnoredDirsManifestYAML []byte

func TestGoToolIgnoresDir(t *testing.T) {
	const label = "go tool ignored dirs"
	var fixture struct {
		Cases []struct {
			Name    string `yaml:"name"`
			Dir     string `yaml:"dir"`
			Ignored bool   `yaml:"ignored"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(goToolIgnoredDirsYAML, &fixture); err != nil {
		t.Fatalf("decode %s fixture: %v", label, err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(goToolIgnoredDirsManifestYAML, label)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, label); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if got := testutil.GoToolIgnoresDir(c.Dir); got != c.Ignored {
				t.Fatalf("GoToolIgnoresDir(%q) = %v, want %v", c.Dir, got, c.Ignored)
			}
		})
	}
}
