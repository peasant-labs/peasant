package redactchoice_test

import (
	_ "embed"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/testutil"
)

var (
	//go:embed testdata/places.yaml
	placesYAML []byte
	//go:embed testdata/places.manifest.yaml
	placesManifestYAML []byte
)

// TestSinglePlaces proves what readers see of a text around a single place that
// the person left in. What the review says of the place, and a second and a third
// redaction of the result, agree with it.
func TestSinglePlaces(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name    string   `yaml:"name"`
			Text    string   `yaml:"text"`
			Redact  []string `yaml:"redact"`
			Leave   []int    `yaml:"leave"`
			Want    string   `yaml:"want"`
			Refused bool     `yaml:"refused"`
			Hidden  []int    `yaml:"hidden"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(placesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(placesManifestYAML, "single places")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			set := redactchoice.Set{Key: testKey}
			for _, text := range tc.Redact {
				set.Redact = append(set.Redact, testKey.Text(text, false))
			}
			places := testKey.Places(set.Redact[0], []string{tc.Text})
			left := redactchoice.LeftPlaces{Name: set.Redact[0].Name}
			for _, n := range tc.Leave {
				left.At = append(left.At, places[n].Anchor)
			}
			set.Places = []redactchoice.LeftPlaces{left}
			redactor, err := redactchoice.NewRedactor(newEngine(t), set.In([]string{tc.Text}))
			if err != nil {
				t.Fatal(err)
			}
			got := redactor.Text(tc.Text)
			if got != tc.Want {
				t.Errorf("readers see\n%s\nwant\n%s", got, tc.Want)
			}
			if json.Valid([]byte(tc.Text)) && !json.Valid([]byte(got)) {
				t.Errorf("the result is no JSON any more: %s", got)
			}
			document := redactor.RedactJSON(redactor.RedactJSON([]any{tc.Text}))
			if !reflect.DeepEqual(document, []any{got}) {
				t.Errorf("a document has\n%s\nand the text is\n%s", document, got)
			}
			raw, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			if err := redactor.Verify(raw); err != nil {
				t.Errorf("the publish refuses its own result: %v", err)
			}
			reading := redactor.Read(tc.Text)
			for n := range places {
				hidden, leftIn := reading.At(testKey, tc.Text, tc.Redact[0], places, n)
				if want := slices.Contains(tc.Leave, n) && !tc.Refused && !slices.Contains(tc.Hidden, n); leftIn != want || hidden == want {
					t.Errorf("the review says of place %d: hidden %t, left in %t", n, hidden, leftIn)
				}
			}
			if readable := strings.Count(got, tc.Redact[0]); tc.Refused && readable > 0 {
				t.Errorf("%q is readable %d times", tc.Redact[0], readable)
			}
		})
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "single places"); err != nil {
		t.Fatal(err)
	}
}
