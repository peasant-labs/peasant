package redactchoice_test

import (
	_ "embed"
	"reflect"
	"testing"

	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/turns.yaml
var turnsYAML []byte

//go:embed testdata/turns.manifest.yaml
var turnsManifestYAML []byte

type turnEntry struct {
	Role   schema.Role `yaml:"role"`
	Text   *string     `yaml:"text"`
	Input  *string     `yaml:"input"`
	Output *string     `yaml:"output"`
	Extra  *string     `yaml:"extra"`
	Parent *int        `yaml:"parent"`
}

type turnCase struct {
	Name        string          `yaml:"name"`
	Chosen      []int           `yaml:"chosen"`
	Entries     []turnEntry     `yaml:"entries"`
	Want        []turnEntry     `yaml:"want"`
	Earlier     []turnEntry     `yaml:"earlier"`
	WantEarlier []turnEntry     `yaml:"wantEarlier"`
	Titles      map[string]bool `yaml:"titles"`
}

func entriesOf(list []turnEntry) []schema.SessionEntry {
	entries := make([]schema.SessionEntry, len(list))
	for i, e := range list {
		entries[i] = schema.SessionEntry{EntryIndex: i, Role: e.Role, ContentPreview: e.Text, ToolInput: e.Input, ToolOutput: e.Output, Extra: e.Extra, ParentIndex: e.Parent}
	}
	return entries
}

func TestRedactMessages(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []turnCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(turnsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(turnsManifestYAML, "redacted messages")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(fixture.Cases))
	for i, c := range fixture.Cases {
		names[i] = c.Name
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "redacted messages"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			set := redactchoice.Set{Key: testKey}
			entries := entriesOf(tc.Entries)
			for _, chosen := range tc.Chosen {
				for _, text := range redactchoice.TextsOf(entries[chosen]) {
					set.Redact = append(set.Redact, testKey.Text(text, true))
				}
			}
			got, err := set.RedactMessages(entries)
			if err != nil {
				t.Fatal(err)
			}
			if want := entriesOf(tc.Want); !reflect.DeepEqual(got, want) {
				t.Errorf("the entries are %+v, want %+v", got, want)
			}
			earlier, err := set.RedactMessages(entriesOf(tc.Earlier))
			if err != nil {
				t.Fatal(err)
			}
			if want := entriesOf(tc.WantEarlier); !reflect.DeepEqual(earlier, want) {
				t.Errorf("the earlier part is %+v, want %+v", earlier, want)
			}
			for title, want := range tc.Titles {
				if got := redactchoice.MadeFrom(title, *tc.Entries[0].Text); got != want {
					t.Errorf("the title %q was made from a redacted message: %t, want %t", title, got, want)
				}
			}
		})
	}
}
