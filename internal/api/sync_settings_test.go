package api

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/sync_settings_changed.yaml
var syncSettingsChangedYAML []byte

// scanForPublish runs the scan the page shows before it offers a publish. A
// publish of a session the server has not scanned is refused.
func scanForPublish(t *testing.T, handler *syncHandler, sessionID string) {
	t.Helper()
	scan := httptest.NewRecorder()
	handler.handleSyncRedactions(scan, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id="+sessionID, nil))
	if scan.Code != http.StatusOK {
		t.Fatalf("scan %s = %d %s", sessionID, scan.Code, scan.Body)
	}
}

// TestSyncPublishesOnlyWhatTheScanShowed edits config.yaml by hand around the
// scan. The scan and the publish use the file as it is then, and a publish
// under other settings than its scan's waits for a new scan.
func TestSyncPublishesOnlyWhatTheScanShowed(t *testing.T) {
	t.Parallel()
	var fixture struct {
		OwnWords      string   `yaml:"ownWords"`
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name       string `yaml:"name"`
			AtScan     string `yaml:"atScan"`
			AtPublish  string `yaml:"atPublish"`
			NotScanned bool   `yaml:"notScanned"`
			Second     bool   `yaml:"second"`
			Refused    string `yaml:"refused"`
			Hidden     bool   `yaml:"hidden"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(syncSettingsChangedYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			world := newPublishingWorld(t)
			cfg := config.BaseConfig()
			cfg.Output.BasePath = filepath.Join(world.hs.Data, "peasant-sync")
			handler := world.hs.handler(world.db, cfg)
			handler.configPath = filepath.Join(t.TempDir(), "config.yaml")
			edit := func(document string) {
				if document == "" {
					return
				}
				if err := os.WriteFile(handler.configPath, []byte(document), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			sessions := []string{insideSessionID}
			if tc.Second {
				sessions = append(sessions, outsideSessionID)
			}
			publish := func() *httptest.ResponseRecorder {
				body, err := json.Marshal(schema.SyncPushRequest{SessionIDs: sessions})
				if err != nil {
					t.Fatal(err)
				}
				answer := httptest.NewRecorder()
				handler.handleSyncPush(answer, httptest.NewRequest(http.MethodPost, defaults.RouteSyncPush.String(), bytes.NewReader(body)))
				return answer
			}

			edit(tc.AtScan)
			if !tc.NotScanned {
				scanForPublish(t, handler, insideSessionID)
			}
			edit(tc.AtPublish)
			answer := publish()
			if tc.Refused != "" {
				refusal := decodeRefusal(t, answer.Code, answer.Body.Bytes(), http.StatusConflict, "")
				if refusal.Error != tc.Refused {
					t.Errorf("refusal = %q, want %q", refusal.Error, tc.Refused)
				}
				if sent := len(world.village.Publishes()); sent != 0 {
					t.Fatalf("a refused publish sent %d transcripts", sent)
				}
				for _, id := range sessions {
					scanForPublish(t, handler, id)
				}
				answer = publish()
			}
			uploads := world.village.Publishes()
			if answer.Code != http.StatusOK || len(uploads) != len(sessions) {
				t.Fatalf("publish = %d %s, uploads = %d", answer.Code, answer.Body, len(uploads))
			}
			for _, upload := range uploads {
				sent, err := json.Marshal(upload)
				if err != nil {
					t.Fatal(err)
				}
				if hidden := !bytes.Contains(sent, []byte(fixture.OwnWords)); hidden != tc.Hidden {
					t.Errorf("words hidden = %t, want %t: %s", hidden, tc.Hidden, sent)
				}
			}
		})
	}
}
