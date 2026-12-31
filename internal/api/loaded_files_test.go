package api

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/loaded_files.yaml
var loadedFilesYAML []byte

// TestReviewAndPublishAgreeOnLoadedFiles holds the browser's review to what its
// publish sends: the same files, whoever decided about them.
func TestReviewAndPublishAgreeOnLoadedFiles(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string                  `yaml:"name"`
			Setting config.LoadedFileChoice `yaml:"setting"`
			Saved   config.LoadedFileChoice `yaml:"saved"`
			Holds   bool                    `yaml:"holds"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(loadedFilesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	const id = "eeee5555-eeee-4eee-8eee-eeeeeeeeeeee"
	text := "<system-reminder>\nContents of /home/someone/CLAUDE.md (project instructions):\n\nthe word heliotrope\n</system-reminder>\ntidy the desk"
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			hs := newTestXDGHomes(t)
			basePath := filepath.Join(hs.Data, "retained")
			db := seedSyncDoorSession(t, hs.dbPath(), id, basePath)
			input, err := db.LoadPublicationInput(t.Context(), ingest.SessionID(id))
			if err != nil {
				t.Fatal(err)
			}
			testutil.SeedReadyPublication(t, db, &input.Metadata, []schema.SessionEntry{{
				SessionID: id, Role: schema.RoleUser, Harness: defaults.HarnessClaudeCode, EntryType: schema.EntryTypeText, ContentPreview: &text,
			}})
			captured := &syncCapturedPublish{parts: map[string]string{}}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/auth/me"):
					_ = json.NewEncoder(w).Encode(schema.VillageUser{ID: testutil.VillageFixtureAccountID})
				case !strings.Contains(r.URL.Path, "/transcripts/publish"):
					_ = json.NewEncoder(w).Encode(schema.SchemaVersionResponse{ContentCapabilities: schema.AllContentCapabilities})
				default:
					captured.record(r)
					receipt, err := testutil.AuthoritativePublishReceipt([]byte(captured.snapshot()["metadata"]), true)
					if err != nil {
						t.Error(err)
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write(receipt)
				}
			}))
			t.Cleanup(remote.Close)
			writeSyncDoorCredentials(t, hs.Config, remote.URL)
			if c.Saved != "" {
				choice := store.RedactionChoice{Kind: store.ChoiceInstructions, Decision: store.DecisionRedact}
				if c.Saved == config.LoadedFileInclude {
					choice.Decision = store.DecisionLeaveIn
				}
				if err := db.SaveRedactionChoices(t.Context(), []store.SessionChoices{{SessionID: id, Chosen: []store.RedactionChoice{choice}}}, 1); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config.BaseConfig()
			cfg.Output.BasePath, cfg.Push.InstructionFiles = basePath, c.Setting
			handler := hs.handler(db, cfg)

			scan := httptest.NewRecorder()
			handler.handleSyncRedactions(scan, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id="+id+"&level=standard", nil))
			if scan.Code != http.StatusOK || strings.Contains(scan.Body.String(), "/home/someone") != c.Holds {
				t.Errorf("the review (status %d) holds the file: %t, want %t\n%s", scan.Code, !c.Holds, c.Holds, scan.Body)
			}
			body, err := json.Marshal(schema.SyncPushRequest{SessionIDs: []string{id}})
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			handler.handleSyncPush(response, httptest.NewRequest(http.MethodPost, defaults.RouteSyncPush.String(), bytes.NewReader(body)))
			parts := captured.snapshot()
			sent := parts["metadata"] + parts["transcript"]
			if !strings.Contains(sent, "tidy the desk") || strings.Contains(sent, "heliotrope") != c.Holds {
				t.Errorf("the publish (status %d) holds the file: %t, want %t", response.Code, strings.Contains(sent, "heliotrope"), c.Holds)
			}
		})
	}
}
