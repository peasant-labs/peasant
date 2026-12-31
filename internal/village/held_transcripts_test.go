package village_test

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/held_transcripts.yaml
var heldTranscriptsYAML []byte

// TestHeldTranscripts proves that only a complete answer says a transcript is
// gone, and that many transcripts take few requests.
func TestHeldTranscripts(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Asked    int    `yaml:"asked"`
			Gone     int    `yaml:"gone"`
			Status   int    `yaml:"status"`
			Body     string `yaml:"body"`
			Closed   bool   `yaml:"closed"`
			Requests int32  `yaml:"requests"`
			WantErr  bool   `yaml:"wantErr"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(heldTranscriptsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			ids := make([]schema.TranscriptID, tc.Asked)
			gone := map[schema.TranscriptID]bool{}
			for i := range ids {
				ids[i] = schema.TranscriptID(fmt.Sprintf("00000000-0000-4000-8000-%012d", i))
				if i < tc.Gone {
					gone[ids[i]] = true
				}
			}
			var requests atomic.Int32
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if tc.Status != 0 {
					w.WriteHeader(tc.Status)
					_, _ = w.Write([]byte(tc.Body))
					return
				}
				var request schema.PullSkipGateRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				results := []schema.PullSkipGateResult{}
				for _, item := range request.Items {
					if !gone[item.TranscriptID] {
						results = append(results, schema.PullSkipGateResult{TranscriptID: item.TranscriptID})
					}
				}
				_ = json.NewEncoder(w).Encode(schema.NewPullSkipGateResponse(results))
			}))
			defer site.Close()
			if tc.Closed {
				site.Close()
			}
			held, err := village.NewVillageClient(site.URL, "key", nil).HeldTranscripts(t.Context(), ids)
			if (err != nil) != tc.WantErr {
				t.Fatalf("err = %v, want an error: %v", err, tc.WantErr)
			}
			if requests.Load() != tc.Requests {
				t.Errorf("requests = %d, want %d", requests.Load(), tc.Requests)
			}
			if tc.WantErr {
				if held != nil {
					t.Errorf("a failed read names transcripts: %v", held)
				}
				return
			}
			for _, id := range ids {
				if held[id] == gone[id] {
					t.Errorf("held[%s] = %v, gone = %v", id, held[id], gone[id])
				}
			}
		})
	}
}
