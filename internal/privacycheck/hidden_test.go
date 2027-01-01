package privacycheck

import (
	_ "embed"
	"encoding/json"
	"maps"
	"reflect"
	"testing"

	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
)

var (
	//go:embed testdata/place_counts.yaml
	placeCountsYAML []byte
	//go:embed testdata/place_counts.manifest.yaml
	placeCountsManifestYAML []byte
)

// TestCountingRedactorChangesNothing proves that the redactor of a check returns
// what the redactor of a publish returns, and that a value hidden because its
// member names a secret counts as a key although no rule matches it.
func TestCountingRedactorChangesNothing(t *testing.T) {
	t.Parallel()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal([]byte(`{"password": "FAKEcanary-99", "notes": ["mail first@example.org", "nothing here"]}`), &document); err != nil {
		t.Fatal(err)
	}
	counting := newCountingRedactor(redactor)
	if got, want := counting.RedactJSON(document), redactor.RedactJSON(document); !reflect.DeepEqual(got, want) {
		t.Errorf("redacted = %v, want %v", got, want)
	}
	kinds := map[HiddenKind]int{}
	for value := range counting.values {
		kinds[value.kind]++
	}
	if want := map[HiddenKind]int{HiddenKeys: 1, HiddenEmails: 1}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("hidden = %v, want %v", kinds, want)
	}
}

// TestCountsAMatchAroundAPlaceOnce proves that a password of which the person left
// in one part still counts as one, and one that they left in whole as none.
func TestCountsAMatchAroundAPlaceOnce(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name  string             `yaml:"name"`
			Text  string             `yaml:"text"`
			Leave string             `yaml:"leave"`
			Want  map[HiddenKind]int `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(placeCountsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(placeCountsManifestYAML, "counts around a single place")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
		key := redactchoice.NewKey([]byte("a made-up salt"))
		text := key.Text(tc.Leave, false)
		set := redactchoice.Set{Key: key, Redact: []redactchoice.Text{text}}
		set.Places = []redactchoice.LeftPlaces{{Name: text.Name, At: []redactchoice.Anchor{key.Places(text, []string{tc.Text})[0].Anchor}}}
		counting := newCountingRedactor(engine)
		redactor, err := redactchoice.NewRedactor(counting, set.In([]string{tc.Text}))
		if err != nil {
			t.Fatal(err)
		}
		redactor.RedactJSON([]any{tc.Text})
		got := map[HiddenKind]int{}
		for value := range counting.values {
			got[value.kind]++
		}
		if !maps.Equal(got, tc.Want) {
			t.Errorf("%s: hidden = %v, want %v", tc.Name, got, tc.Want)
		}
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "counts around a single place"); err != nil {
		t.Fatal(err)
	}
}

// TestHiddenKindRefusesUnknownCategory proves the count fails closed.
func TestHiddenKindRefusesUnknownCategory(t *testing.T) {
	t.Parallel()
	if kind, err := hiddenKindOf(redact.Match{Rule: "custom", Category: "unheard_of"}); err == nil {
		t.Errorf("kind = %q, want an error", kind)
	}
	for _, kind := range AllHiddenKinds {
		if err := kind.Category().Validate(); err != nil {
			t.Errorf("kind %s has no category: %v", kind, err)
		}
	}
}
