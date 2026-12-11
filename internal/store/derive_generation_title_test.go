package store

import (
	"bytes"
	_ "embed"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/derive_generation_title.yaml
var deriveGenerationTitleYAML []byte

func TestDeriveGenerationTitleStripsLeadingSystemReminders(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name       string   `yaml:"name"`
			TitleTexts []string `yaml:"titleTexts"`
			WantTitle  string   `yaml:"wantTitle"`
		} `yaml:"cases"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(deriveGenerationTitleYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) != len(fixture.RequiredNames) {
		t.Fatalf("cases=%d want=%d", len(fixture.Cases), len(fixture.RequiredNames))
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	for _, req := range fixture.RequiredNames {
		if !slices.Contains(names, req) {
			t.Fatalf("missing required case %q", req)
		}
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			entries := make([]schema.SessionEntry, 0, len(tc.TitleTexts))
			refs := make([]schema.SourceEntryRef, 0, len(tc.TitleTexts))
			for idx, text := range tc.TitleTexts {
				ref := schema.SourceEntryRef("ref-" + string(rune('a'+idx)))
				refs = append(refs, ref)
				preview := text
				entries = append(entries, schema.SessionEntry{
					EntryIndex:     idx,
					SourceEntryRef: ref,
					ContentPreview: &preview,
				})
			}
			got := deriveGenerationTitle(indexformat.Generation{
				TitleRefs: refs,
				Main:      indexformat.Partition{Entries: entries},
			})
			if got != tc.WantTitle {
				t.Fatalf("deriveGenerationTitle() = %q, want %q", got, tc.WantTitle)
			}
		})
	}
}
