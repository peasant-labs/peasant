package store_test

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/file_choices.yaml
var fileChoicesYAML []byte

func TestChoicesAboutLoadedFiles(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string                      `yaml:"name"`
			Chosen []map[string]store.Decision `yaml:"chosen"`
			Pruned []string                    `yaml:"pruned"`
			Want   map[string]store.Decision   `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(fileChoicesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	ids := map[string]ingest.SessionID{
		"main": "7c7c7c7c-0000-4000-8000-000000000001", "subagent": "7c7c7c7c-0000-4000-8000-000000000002",
		"nested": "7c7c7c7c-0000-4000-8000-000000000003", "other": "7c7c7c7c-0000-4000-8000-000000000004",
	}
	parents := map[string]string{"subagent": "main", "nested": "subagent"}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			db := openTestStore(t)
			for _, name := range []string{"main", "subagent", "nested", "other"} {
				entry := ingest.StoreEntry{Metadata: &schema.UnifiedMetadata{
					SchemaVersion: ingest.CurrentSchemaVersion, SessionID: ids[name], ModelHarness: schema.HarnessClaudeCode, Model: "claude-opus-4-6", HostSlug: "github.com__owner--repo",
					Project:   schema.ProjectContext{Hash: "abababababababababababababababababababababababababababababababab", Name: "desk", FilePath: "/workspace"},
					Timestamp: schema.TimestampInfo{Start: 1700000000000, End: 1700000060000, Ingested: new(int64(1700000120000))},
					Source:    schema.SourceInfo{FilePath: "/workspace/session.jsonl", Format: schema.SourceFormatJSONL},
				}}
				if parent, has := parents[name]; has {
					entry.Metadata.ParentUUID = new(ids[parent])
				}
				if err := db.InsertSessions(t.Context(), []ingest.StoreEntry{entry}); err != nil {
					t.Fatal(err)
				}
			}
			for i, answers := range c.Chosen {
				for name, decision := range answers {
					decided := []store.SessionChoices{{SessionID: ids[name], Chosen: []store.RedactionChoice{{Kind: store.ChoiceInstructions, Decision: decision}}}}
					want := map[string][2][]string{}
					for _, of := range []string{"main", "subagent", "nested"} {
						choices := fileChoicesOf(t, db, ids[of])
						set := choices.With(ids[of], decided).Set(db.RedactionKey())
						want[of] = [2][]string{set.Include, set.LeaveOut}
					}
					if err := db.SaveRedactionChoices(t.Context(), decided, int64(i+1)); err != nil {
						t.Fatal(err)
					}
					for of, forecast := range want {
						set := fileChoicesOf(t, db, ids[of]).Set(db.RedactionKey())
						if !slices.Equal(set.Include, forecast[0]) || !slices.Equal(set.LeaveOut, forecast[1]) {
							t.Errorf("before answer %d is saved, %s expects %v, and then it has %v and %v", i, of, forecast, set.Include, set.LeaveOut)
						}
					}
				}
			}
			for _, name := range c.Pruned {
				if pruned, err := db.PruneSessions(t.Context(), []ingest.SessionID{ids[name]}); err != nil || pruned.Deleted != 1 {
					t.Fatalf("pruned %+v: %v", pruned, err)
				}
			}
			for name, id := range ids {
				if slices.Contains(c.Pruned, name) {
					continue
				}
				set := fileChoicesOf(t, db, id).Set(db.RedactionKey())
				var got store.Decision
				switch {
				case len(set.LeaveOut) > 0:
					got = store.DecisionRedact
				case len(set.Include) > 0:
					got = store.DecisionLeaveIn
				}
				if got != c.Want[name] {
					t.Errorf("in %s %q counts, want %q", name, got, c.Want[name])
				}
			}
		})
	}
}

func fileChoicesOf(t *testing.T, db *store.Store, id ingest.SessionID) store.RedactionChoices {
	t.Helper()
	choices, err := db.RedactionChoices(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return choices
}
