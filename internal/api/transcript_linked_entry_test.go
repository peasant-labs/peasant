package api

import (
	_ "embed"
	"testing"

	"github.com/peasant-labs/peasant/internal/store"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/transcript_linked_entry.yaml
var transcriptLinkedEntryYAML []byte

// TestRowHoldingEntry covers which row a link to a recorded entry opens at.
func TestRowHoldingEntry(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"required_names"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Entry    int    `yaml:"entry"`
			Position *int   `yaml:"position"`
		} `yaml:"cases"`
		Rows []struct {
			Recorded int `yaml:"recorded"`
			First    int `yaml:"first"`
			Last     int `yaml:"last"`
		} `yaml:"rows"`
	}
	if err := yaml.Unmarshal(transcriptLinkedEntryYAML, &fixture); err != nil {
		t.Fatalf("decode transcript_linked_entry.yaml: %v", err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, c := range fixture.Cases {
		present[c.Name] = true
	}
	for _, name := range fixture.RequiredNames {
		if !present[name] {
			t.Fatalf("required fixture case %q missing from transcript_linked_entry.yaml", name)
		}
	}
	rows := make([]store.PartitionCutRow, len(fixture.Rows))
	for i, row := range fixture.Rows {
		rows[i] = store.PartitionCutRow{Position: i, RecordedIndex: row.Recorded, FirstEntryIndex: row.First, LastEntryIndex: row.Last}
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := rowHoldingEntry(rows, tc.Entry)
			switch {
			case tc.Position == nil && got != nil:
				t.Fatalf("entry %d is in row %d, want no row", tc.Entry, got.Position)
			case tc.Position != nil && (got == nil || got.Position != *tc.Position):
				t.Fatalf("entry %d is in row %+v, want position %d", tc.Entry, got, *tc.Position)
			}
		})
	}
}
