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
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/sync_broken_settings.yaml
var syncBrokenSettingsYAML []byte

// TestSyncStopsOnBrokenSettings breaks config.yaml by hand while the server
// runs. The scan and the publish both refuse, and nothing is sent.
func TestSyncStopsOnBrokenSettings(t *testing.T) {
	t.Parallel()
	var fixture struct {
		OwnWords      string   `yaml:"ownWords"`
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Document string `yaml:"document"`
			Folder   bool   `yaml:"folder"`
			Absent   bool   `yaml:"absent"`
			Refused  string `yaml:"refused"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(syncBrokenSettingsYAML, &fixture); err != nil {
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
			var err error
			switch {
			case tc.Folder:
				err = os.Mkdir(handler.configPath, 0o700)
			case !tc.Absent:
				err = os.WriteFile(handler.configPath, []byte(tc.Document), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}

			scan := httptest.NewRecorder()
			handler.handleSyncRedactions(scan, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id="+insideSessionID, nil))
			body, err := json.Marshal(schema.SyncPushRequest{SessionIDs: []string{insideSessionID}, Collectives: &schema.SyncPushCollectives{Add: []schema.VillageUUID{publishingCollectives["platform"].ID}}})
			if err != nil {
				t.Fatal(err)
			}
			publish := httptest.NewRecorder()
			handler.handleSyncPush(publish, httptest.NewRequest(http.MethodPost, defaults.RouteSyncPush.String(), bytes.NewReader(body)))
			uploads := world.village.Publishes()

			if tc.Refused != "" {
				// Both answers are ones the contract has: the scan's failure
				// code, and a publish whose content step failed.
				var pushed schema.SyncPushResponse
				decodeContract(t, publish.Code, publish.Body.Bytes(), &pushed)
				if pushed.Errors != 1 || len(pushed.Sessions) != 1 || len(pushed.Sessions[0].Steps) != 2 || pushed.Sessions[0].Steps[0].Outcome != schema.SyncPushStepFailed || pushed.Sessions[0].Steps[1].Outcome != schema.SyncPushStepNotAttempted {
					t.Fatalf("publish = %s, want its content step failed and the collective not asked", publish.Body)
				}
				help := " This usually happens when you or your agent edited the file by hand. Fix it in " + handler.configPath + ", or ask your agent to, then try again."
				if tc.Folder {
					help = " Fix it in " + handler.configPath + ", or ask your agent to, then try again."
				}
				for door, said := range map[string]string{
					"scan":    decodeRefusal(t, scan.Code, scan.Body.Bytes(), http.StatusInternalServerError, schema.SyncRedactionsErrorScanFailed.String()).Error,
					"publish": pushed.Sessions[0].Error,
				} {
					if tc.Folder && strings.Contains(said, "This usually happens") {
						t.Errorf("the %s blames an edit for a file that cannot be read: %s", door, said)
					}
					for _, want := range []string{tc.Refused, "Nothing was published. There's a mistake in your settings file: ", help} {
						if !strings.Contains(said, want) {
							t.Errorf("the %s does not say %q: %s", door, want, said)
						}
					}
					if strings.Contains(said, fixture.OwnWords) {
						t.Errorf("the %s quotes the settings file: %s", door, said)
					}
				}
				if len(uploads) != 0 {
					t.Errorf("a refused publish sent %d transcripts", len(uploads))
				}
				return
			}
			if scan.Code != http.StatusOK || publish.Code != http.StatusOK || len(uploads) != 1 {
				t.Fatalf("scan = %d %s\npublish = %d %s\nuploads = %d", scan.Code, scan.Body, publish.Code, publish.Body, len(uploads))
			}
		})
	}
}
