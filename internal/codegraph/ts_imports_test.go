package codegraph

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/ts_imports.yaml
var tsImportsYAML []byte

type tsImportsCase struct {
	Name          string   `yaml:"name"`
	TSX           bool     `yaml:"tsx"`
	Source        string   `yaml:"source"`
	ParserDiffers string   `yaml:"parser_differs"`
	Imports       []string `yaml:"imports"`
}

func loadTSImportsCases(t *testing.T) []tsImportsCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string        `yaml:"required_names"`
		Cases         []tsImportsCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(tsImportsYAML, &fixture); err != nil {
		t.Fatalf("decode the import cases: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Fatalf("the import cases are %v, want exactly the required names %v", names, fixture.RequiredNames)
	}
	return fixture.Cases
}

// TestTSImports has no build tag: a release is built without cgo, and it must
// read the same imports as the build the other tests run in.
func TestTSImports(t *testing.T) {
	for _, c := range loadTSImportsCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			if got := tsImports([]byte(c.Source)); !slices.Equal(got, c.Imports) {
				t.Errorf("imports = %q, want %q", got, c.Imports)
			}
		})
	}
}

// FuzzTSImports checks that no input stops the scanner: a repository can hold
// any bytes in a .ts file.
func FuzzTSImports(f *testing.F) {
	for _, seed := range []string{"import a from \"./a\";", "`${`${", "/[", "'\\", "import {", "export * from", "}}`"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		for _, specifier := range tsImports(src) {
			if specifier == "" {
				t.Fatal("an empty specifier was returned")
			}
		}
	})
}
