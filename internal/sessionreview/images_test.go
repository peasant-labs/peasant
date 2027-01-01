package sessionreview_test

import (
	_ "embed"
	"testing"

	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/images.yaml
var imagesYAML []byte

//go:embed testdata/images.manifest.yaml
var imagesManifestYAML []byte

type imageCase struct {
	Name   string `yaml:"name"`
	Text   string `yaml:"text"`
	Rest   string `yaml:"rest"`
	Images []struct {
		Type  string `yaml:"type"`
		Bytes int    `yaml:"bytes"`
	} `yaml:"images"`
}

func loadImageCases(t *testing.T) []imageCase {
	t.Helper()
	var fixture struct {
		Cases []imageCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(imagesYAML, &fixture); err != nil {
		t.Fatalf("decode images.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(imagesManifestYAML, "images")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "images"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

func TestTakeImages(t *testing.T) {
	t.Parallel()
	for _, tc := range loadImageCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			text := testutil.FillImages(tc.Text)
			want := tc.Rest
			if len(tc.Images) == 0 {
				want = text
			}
			rest, images := sessionreview.TakeImages(text)
			if rest != want {
				t.Errorf("rest = %.300q, want %.300q", rest, want)
			}
			if len(images) != len(tc.Images) {
				t.Fatalf("images = %+v, want %+v", images, tc.Images)
			}
			for i, image := range images {
				if image.MediaType != tc.Images[i].Type || image.Bytes != tc.Images[i].Bytes {
					t.Errorf("image %d = %s of %d bytes, want %+v", i, image.MediaType, image.Bytes, tc.Images[i])
				}
			}
		})
	}
}
