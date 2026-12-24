package ingest_test

import (
	_ "embed"
	"errors"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/written_counts.yaml
var writtenCountsData []byte

type writtenCountsSession struct {
	ID       string `yaml:"id"`
	Status   string `yaml:"status"`
	Failed   bool   `yaml:"failed"`
	Excluded bool   `yaml:"excluded"`
	// NotStored is a session the store did not take, and Indexed one whose
	// transcript this run stored.
	NotStored bool `yaml:"notStored"`
	Indexed   bool `yaml:"indexed"`
}

type writtenCountsCase struct {
	Name    string `yaml:"name"`
	Summary struct {
		New     int `yaml:"new"`
		Updated int `yaml:"updated"`
		// Unchanged is what the summary counts, WantUnchanged what is left of it.
		Unchanged int `yaml:"unchanged"`
	} `yaml:"summary"`
	Existed       []string               `yaml:"existed"`
	Sessions      []writtenCountsSession `yaml:"sessions"`
	NoResult      bool                   `yaml:"noResult"`
	WantNew       int                    `yaml:"wantNew"`
	WantUpdated   int                    `yaml:"wantUpdated"`
	WantUnchanged int                    `yaml:"wantUnchanged"`
}

type writtenCountsDocument struct {
	RequiredNames []string            `yaml:"requiredNames"`
	Cases         []writtenCountsCase `yaml:"cases"`
}

// TestPipelineResultWritten runs the written-counts fixture: a session that was
// still being written when the run read it counts as written, new or updated by
// whether the store held its row before.
func TestPipelineResultWritten(t *testing.T) {
	t.Parallel()
	var document writtenCountsDocument
	if err := testutil.DecodeFixtureYAML(writtenCountsData, &document); err != nil {
		t.Fatalf("decode written_counts.yaml: %v", err)
	}
	present := make(map[string]bool, len(document.Cases))
	for _, row := range document.Cases {
		present[row.Name] = true
	}
	if err := testutil.RequireFixtureNames("internal/ingest/testdata/written_counts.yaml", "case", document.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
	statuses := map[string]ingest.DiffStatus{
		"new": ingest.DiffNew, "updated": ingest.DiffUpdated, "unchanged": ingest.DiffUnchanged, "active": ingest.DiffActive,
	}
	for _, row := range document.Cases {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			var result *ingest.PipelineResult
			if !row.NoResult {
				result = &ingest.PipelineResult{}
				result.Summary.New, result.Summary.Updated, result.Summary.Unchanged = row.Summary.New, row.Summary.Updated, row.Summary.Unchanged
				for _, session := range row.Sessions {
					status, ok := statuses[session.Status]
					if !ok {
						t.Fatalf("fixture session %q has status %q, want new, updated, unchanged, or active", session.ID, session.Status)
					}
					id, err := ingest.NewSessionID(session.ID)
					if err != nil {
						t.Fatalf("fixture session id %q: %v", session.ID, err)
					}
					entry := ingest.SessionResult{SessionID: id, Status: status, ExcludedBySelection: session.Excluded, Indexed: session.Indexed}
					if session.Failed {
						entry.Error = errors.New("the fixture session failed")
					}
					if session.NotStored {
						entry.NotStored = errors.New("the store did not take it")
					}
					result.Sessions = append(result.Sessions, entry)
				}
			}
			existed := make(map[string]bool, len(row.Existed))
			for _, id := range row.Existed {
				existed[id] = true
			}
			got := result.Written(func(id ingest.SessionID) bool { return existed[id.String()] })
			want := ingest.WrittenCounts{New: row.WantNew, Updated: row.WantUpdated, Unchanged: row.WantUnchanged}
			if got != want {
				t.Fatalf("Written = %+v, want %+v", got, want)
			}
		})
	}
}
