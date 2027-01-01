package redactchoice_test

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
)

//go:embed testdata/choices.yaml
var choicesYAML []byte

//go:embed testdata/choices.manifest.yaml
var choicesManifestYAML []byte

type choiceCase struct {
	Name    string   `yaml:"name"`
	Redact  []string `yaml:"redact"`
	LeaveIn []struct {
		Text string `yaml:"text"`
		Rule string `yaml:"rule"`
	} `yaml:"leaveIn"`
	Patterns     []string `yaml:"patterns"`
	RedactWhole  []string `yaml:"redactWhole"`
	RedactImages []string `yaml:"redactImages"`
	KeepImages   []string `yaml:"keepImages"`
	AllImages    bool     `yaml:"allImages"`
	Document     string   `yaml:"document"`
	Want         string   `yaml:"want"`
	Broken       string   `yaml:"broken"`
}

var testKey = redactchoice.NewKey([]byte("a made-up salt"))

func loadChoiceCases(t *testing.T) []choiceCase {
	t.Helper()
	var fixture struct {
		Cases []choiceCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(choicesYAML, &fixture); err != nil {
		t.Fatalf("decode choices.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(choicesManifestYAML, "redaction choices")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(fixture.Cases))
	for i, c := range fixture.Cases {
		names[i] = c.Name
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "redaction choices"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

func imageIDs(t *testing.T, data []string) []redactchoice.ImageID {
	t.Helper()
	var ids []redactchoice.ImageID
	for _, image := range data {
		image = testutil.FillImages(image)
		if _, err := base64.StdEncoding.DecodeString(image); err != nil {
			t.Fatalf("the fixture image is not base64: %v", err)
		}
		_, found := sessionreview.TakeImages("data:image/png;base64," + image)
		if len(found) != 1 {
			t.Fatalf("the fixture image was read as %d images", len(found))
		}
		ids = append(ids, redactchoice.ImageID(found[0].Digest))
	}
	return ids
}

func (c choiceCase) set(t *testing.T) redactchoice.Set {
	t.Helper()
	var redacted []redactchoice.Text
	for _, text := range c.Redact {
		redacted = append(redacted, testKey.Text(text, false))
	}
	for _, text := range c.RedactWhole {
		redacted = append(redacted, testKey.Text(text, true))
	}
	var left []redactchoice.LeftIn
	for _, one := range c.LeaveIn {
		left = append(left, redactchoice.LeftIn{Text: testKey.Text(one.Text, false), Rule: one.Rule})
	}
	return redactchoice.Set{
		Key: testKey, Redact: redacted, LeaveIn: left, AllImages: c.AllImages,
		Images: imageIDs(t, c.RedactImages), KeepImages: imageIDs(t, c.KeepImages),
	}
}

func (c choiceCase) leftTexts() (texts []string) {
	for _, one := range c.LeaveIn {
		texts = append(texts, one.Text)
	}
	return texts
}

func textsIn(value any) (texts []string) {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []any:
		for _, element := range v {
			texts = append(texts, textsIn(element)...)
		}
	case map[string]any:
		for _, element := range v {
			texts = append(texts, textsIn(element)...)
		}
	}
	return texts
}

func decode(t *testing.T, document string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(testutil.FillImages(document)), &value); err != nil {
		t.Fatalf("the fixture document is not JSON: %v", err)
	}
	return value
}

// newEngine returns the rules, with patterns the person wrote.
func newEngine(t *testing.T, patterns ...string) redact.Redactor {
	t.Helper()
	var own []redact.UserPattern
	for i, pattern := range patterns {
		own = append(own, redact.UserPattern{ID: fmt.Sprintf("own-%d", i+1), Category: redact.CategoryPII, Pattern: pattern, Replacement: "[own]"})
	}
	engine, err := redact.NewRedactor(redact.Standard, own, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func TestChoices(t *testing.T) {
	t.Parallel()
	for _, tc := range loadChoiceCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			redactor, err := redactchoice.NewRedactor(newEngine(t, tc.Patterns...), tc.set(t))
			if err != nil {
				t.Fatal(err)
			}
			got, want := redactor.RedactJSON(decode(t, tc.Document)), decode(t, tc.Want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got  %v\nwant %v", got, want)
			}
			// Seen agrees with what is really left.
			for _, text := range textsIn(decode(t, tc.Document)) {
				if redactor.TakeImages(text) != text {
					continue
				}
				for _, value := range slices.Concat(tc.Redact, tc.leftTexts(), []string{text}) {
					sight := redactor.Read(text).Of(value)
					if (sight != redactchoice.NotThere) != redactchoice.Holds(text, value) {
						t.Errorf("%q in %q is %d", value, text, sight)
					}
					if result := redactor.Text(text); (sight == redactchoice.Seen) != redactchoice.Holds(result, value) {
						t.Errorf("%q is %d, and the result is %q", value, sight, result)
					}
				}
			}
			// A publish redacts the same text more than once.
			if again := redactor.RedactJSON(got); !reflect.DeepEqual(again, want) {
				t.Errorf("a second pass gives %v", again)
			}
			if err := redactor.Verify([]byte(testutil.FillImages(tc.Want))); err != nil {
				t.Errorf("the redacted document is refused: %v", err)
			}
			if tc.Broken == "" {
				return
			}
			if err := redactor.Verify([]byte(testutil.FillImages(tc.Broken))); !errors.Is(err, redactchoice.ErrNotApplied) {
				t.Errorf("a document that holds a redacted item gives %v, want ErrNotApplied", err)
			}
		})
	}
}

// TestSetDigest proves that every part of a set changes its digest, and that the
// order of the choices does not.
func TestSetDigest(t *testing.T) {
	t.Parallel()
	const none = "none"
	if got := (redactchoice.Set{}).Digest(none); got != none {
		t.Errorf("no choice has the digest %q", got)
	}
	image := redactchoice.ImageID{1}
	names := func(texts ...string) (named []redactchoice.Text) {
		for _, text := range texts {
			named = append(named, testKey.Text(text, false))
		}
		return named
	}
	left := func(text, rule string) []redactchoice.LeftIn {
		return []redactchoice.LeftIn{{Text: testKey.Text(text, false), Rule: rule}}
	}
	sets := []redactchoice.Set{
		{}, {Redact: names("a")}, {LeaveIn: left("a", "")}, {LeaveIn: left("a", "email")}, {Redact: names("a", "b")}, {Redact: names("ab")}, {Secrets: names("a")}, {Secrets: names("b")},
		{Redact: []redactchoice.Text{testKey.Text("a", true)}}, {LeaveIn: []redactchoice.LeftIn{{Text: testKey.Text("a", true)}}},
		{Images: []redactchoice.ImageID{image}}, {KeepImages: []redactchoice.ImageID{image}}, {AllImages: true},
		{Redact: names("a"), Places: []redactchoice.LeftPlaces{{Name: testKey.Name("a"), At: []redactchoice.Anchor{{1}}}}},
		{Redact: names("a"), Places: []redactchoice.LeftPlaces{{Name: testKey.Name("a"), At: []redactchoice.Anchor{{2}}}}},
		{Include: []string{"memory"}}, {LeaveOut: []string{"memory"}}, {LeaveOut: []string{"instructions"}},
	}
	var digests []string
	for _, set := range sets {
		digests = append(digests, set.Digest(none))
	}
	slices.Sort(digests)
	if len(slices.Compact(digests)) != len(sets) {
		t.Error("two different sets of choices share a digest")
	}
	forward, backward := redactchoice.Set{Redact: names("a", "b")}, redactchoice.Set{Redact: names("b", "a")}
	if forward.Digest(none) != backward.Digest(none) {
		t.Error("the order of the choices changes the digest")
	}
}

// TestNoRulesNoRedactor proves that the choices are refused, and not skipped,
// for a redactor they cannot be applied to.
func TestNoRulesNoRedactor(t *testing.T) {
	t.Parallel()
	closed := struct{ redactchoice.Rules }{newEngine(t)}
	if _, err := redactchoice.NewRedactor(closed, redactchoice.Set{}); err == nil {
		t.Error("a redactor without its rules was accepted")
	}
}
