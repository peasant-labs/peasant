package push_test

import (
	_ "embed"
	"testing"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/redaction_details.yaml
var redactionDetailsYAML []byte

// TestCountDetails: a detail counts once however often it is there, and the
// count is the same from fresh findings and from stored ones.
func TestCountDetails(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string   `yaml:"name"`
			Texts     []string `yaml:"texts"`
			Extra     string   `yaml:"extra"`
			Uncovered bool     `yaml:"uncovered"`
			Want      int      `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(redactionDetailsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	recorder, _ := loadRedactionFindings(t).engines(t)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var entries []schema.SessionEntry
			for i, text := range c.Texts {
				entry := findingsParityCase{Text: text}.entry()
				entry.EntryIndex = i
				entries = append(entries, entry)
			}
			if c.Extra != "" {
				entries = append(entries, findingsParityCase{Extra: c.Extra}.entry())
			}
			fresh, err := recorder.RedactEntries(entries, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(uncoveredEntries(fresh.Records)) > 0; got != c.Uncovered {
				t.Fatalf("uncovered = %v, want %v", got, c.Uncovered)
			}
			stored, _ := throughStorage(t, fresh.Records)
			again, err := recorder.RedactEntries(entries, stored)
			if err != nil {
				t.Fatal(err)
			}
			for name, records := range map[string][]findings.Record{"fresh": fresh.Records, "stored": again.Records} {
				if got, err := recorder.CountDetails(entries, records); err != nil || got != c.Want {
					t.Errorf("%s findings: %d details, %v; want %d", name, got, err, c.Want)
				}
			}
			if _, err := recorder.CountDetails(entries, fresh.Records[1:]); err == nil {
				t.Error("records that do not belong to the entries were counted")
			}
		})
	}
}
