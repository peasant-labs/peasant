package ingest

import (
	_ "embed"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/checkouts_around.yaml
var checkoutsAroundYAML []byte

func TestCheckoutsAroundAFolderThatIsGone(t *testing.T) {
	var fixture struct {
		Required []string `yaml:"required"`
		Cases    []struct {
			Name         string   `yaml:"name"`
			Repositories []string `yaml:"repositories"`
			Bare         []string `yaml:"bare"`
			Folders      []string `yaml:"folders"`
			Gone         string   `yaml:"gone"`
			Want         []string `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := yaml.Unmarshal(checkoutsAroundYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, test := range fixture.Cases {
		names = append(names, test.Name)
		t.Run(test.Name, func(t *testing.T) {
			users := PhysicalFolder(t.TempDir())
			// The home folder is me-too, beside what a case calls /me.
			home := filepath.Join(users, "me-too")
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			at := func(folder string) string {
				if folder[0] == '/' {
					return filepath.Join(users, filepath.FromSlash(folder))
				}
				return filepath.Join(home, filepath.FromSlash(folder))
			}
			make := func(folders ...string) {
				for _, folder := range folders {
					if err := os.MkdirAll(folder, 0o700); err != nil {
						t.Fatal(err)
					}
				}
			}
			make(home)
			for _, folder := range test.Folders {
				make(at(folder))
			}
			for _, folder := range test.Repositories {
				make(filepath.Join(at(folder), ".git"))
			}
			for _, folder := range test.Bare {
				make(filepath.Join(at(folder), "objects"), filepath.Join(at(folder), "refs"))
				if err := os.WriteFile(filepath.Join(at(folder), "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var want []string
			for _, folder := range test.Want {
				want = append(want, at(folder))
			}
			if got := CheckoutsAround(at(test.Gone)); !slices.Equal(got, want) {
				t.Errorf("around %s: %v, want %v", test.Gone, got, want)
			}
		})
	}
	for _, name := range fixture.Required {
		if !slices.Contains(names, name) {
			t.Errorf("the case %q is missing", name)
		}
	}
}
