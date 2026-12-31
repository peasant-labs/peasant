package api

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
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

// TestSyncFollowsTheSettingsFile edits config.yaml by hand under a running
// server. Each scan and each publish uses the file as it is at that moment, and a
// publish under other settings than its scan's waits for a new scan.
func TestSyncFollowsTheSettingsFile(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name        string   `yaml:"name"`
			AtScan      string   `yaml:"atScan"`
			AtPublish   string   `yaml:"atPublish"`
			ScanShows   []string `yaml:"scanShows"`
			ScanHides   []string `yaml:"scanHides"`
			Sent        []string `yaml:"sent"`
			NotSent     []string `yaml:"notSent"`
			NothingSent bool     `yaml:"nothingSent"`
			NotScanned  bool     `yaml:"notScanned"`
			Refused     bool     `yaml:"refused"`
			Turn        string   `yaml:"turn"`
			Held        string   `yaml:"held"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(syncSettingsChangedYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			world := newPublishingWorld(t)
			if tc.Turn != "" {
				input, err := world.db.LoadPublicationInput(t.Context(), ingest.SessionID(insideSessionID))
				if err != nil {
					t.Fatal(err)
				}
				input.Entries[0].ContentPreview = &tc.Turn
				testutil.SeedReadyPublication(t, world.db, &input.Metadata, input.Entries)
			}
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

			edit(tc.AtScan)
			scan := httptest.NewRecorder()
			handler.handleSyncRedactions(scan, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id="+insideSessionID, nil))
			if scan.Code != http.StatusOK {
				t.Fatalf("scan = %d %s", scan.Code, scan.Body)
			}
			shown := map[string]bool{}
			var preview schema.SyncRedactionsResponse
			if err := json.Unmarshal(scan.Body.Bytes(), &preview); err != nil {
				t.Fatal(err)
			}
			for _, category := range preview.Categories {
				for _, rule := range category.Rules {
					for _, item := range rule.Items {
						shown[item.OriginalText] = true
					}
				}
			}
			for want, texts := range map[bool][]string{true: tc.ScanShows, false: tc.ScanHides} {
				for _, text := range texts {
					if shown[text] != want {
						t.Errorf("the scan lists %q = %t, want %t: %s", text, shown[text], want, scan.Body)
					}
				}
			}

			if tc.NotScanned {
				handler.reviewed = reviewedSessions{}
			}
			edit(tc.AtPublish)
			body, err := json.Marshal(schema.SyncPushRequest{SessionIDs: []string{insideSessionID}})
			if err != nil {
				t.Fatal(err)
			}
			answer := httptest.NewRecorder()
			handler.handleSyncPush(answer, httptest.NewRequest(http.MethodPost, defaults.RouteSyncPush.String(), bytes.NewReader(body)))
			if tc.Refused {
				refusal := decodeRefusal(t, answer.Code, answer.Body.Bytes(), http.StatusConflict, "")
				if want := "this session was not checked with the settings you have now, so nothing was published; re-scan it, then publish"; refusal.Error != want || len(world.village.Publishes()) != 0 {
					t.Fatalf("refusal = %q after %d uploads, want %q", refusal.Error, len(world.village.Publishes()), want)
				}
				scanForPublish(t, handler, insideSessionID)
				answer = httptest.NewRecorder()
				handler.handleSyncPush(answer, httptest.NewRequest(http.MethodPost, defaults.RouteSyncPush.String(), bytes.NewReader(body)))
			}
			var response schema.SyncPushResponse
			decodeContract(t, answer.Code, answer.Body.Bytes(), &response)
			uploads := world.village.Publishes()
			if tc.Held != "" {
				if len(uploads) != 0 || len(response.Sessions) != 1 || response.Sessions[0].Status != schema.SyncPushSessionHeld || !strings.Contains(answer.Body.String(), tc.Held) {
					t.Fatalf("the publish of a possible password = %s after %d uploads", answer.Body, len(uploads))
				}
				if strings.Contains(answer.Body.String(), "FAKEcanary") {
					t.Fatalf("the refusal prints the possible password: %s", answer.Body)
				}
				return
			}
			if tc.NothingSent {
				if len(uploads) != 0 {
					t.Fatalf("the publish sent a session the settings leave out: %s", answer.Body)
				}
				return
			}
			if len(uploads) != 1 || response.New != 1 {
				t.Fatalf("publish = %s, uploads = %d", answer.Body, len(uploads))
			}
			sent, err := json.Marshal(uploads[0])
			if err != nil {
				t.Fatal(err)
			}
			for want, texts := range map[bool][]string{true: tc.Sent, false: tc.NotSent} {
				for _, text := range texts {
					if got := bytes.Contains(sent, []byte(text)); got != want {
						t.Errorf("%q was sent = %t, want %t: %s", text, got, want, sent)
					}
				}
			}
		})
	}
}
