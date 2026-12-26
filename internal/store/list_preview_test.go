package store

import (
	_ "embed"
	"slices"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/defaults"
)

//go:embed testdata/list_preview.yaml
var listPreviewYAML []byte

type listPreviewFixture struct {
	RequiredNames []string `yaml:"required_names"`
	Cases         []struct {
		Name    string `yaml:"name"`
		Message string `yaml:"message"`
		Preview string `yaml:"preview"`
	} `yaml:"cases"`
}

// TestListPreview pins what a list shows of a first message: a shortened one
// says so, ends between words where it can, and never passes the cap.
func TestListPreview(t *testing.T) {
	t.Parallel()
	var fixture listPreviewFixture
	if err := yaml.Unmarshal(listPreviewYAML, &fixture); err != nil {
		t.Fatalf("decode the list preview fixture: %v", err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
		t.Run(c.Name, func(t *testing.T) {
			got := listPreview(c.Message)
			if got != c.Preview {
				t.Errorf("listPreview(%q) = %q, want %q", c.Message, got, c.Preview)
			}
			if n := utf8.RuneCountInString(got); n > defaults.SessionPreviewMaxChars {
				t.Errorf("listPreview(%q) is %d runes, over the cap of %d", c.Message, n, defaults.SessionPreviewMaxChars)
			}
		})
	}
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Errorf("the list preview fixture holds %q, want exactly %q", names, fixture.RequiredNames)
	}
}
