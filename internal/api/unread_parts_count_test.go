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
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/unread_parts_count.yaml
var unreadPartsCountYAML []byte

// TestServedUnreadPartsEqualWhatPublishingLeavesOut pins that the list the
// review counts names exactly the parts a publish leaves out. The web test
// reads the same fixture.
func TestServedUnreadPartsEqualWhatPublishingLeavesOut(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string `yaml:"name"`
			Parts []struct {
				Pointer  string `yaml:"pointer"`
				Attached bool   `yaml:"attached"`
			} `yaml:"parts"`
			LeftOut int              `yaml:"leftOut"`
			Served  []map[string]any `yaml:"served"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(unreadPartsCountYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "unread parts count"); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			homes := newTestXDGHomes(t)
			db := seedSyncMirrorCase(t, syncPublicationMirrorCase{Name: c.Name})
			if len(c.Parts) > 0 {
				input, _, err := push.LoadPublicationInput(t.Context(), db, testutil.TestSessionUUID)
				if err != nil {
					t.Fatal(err)
				}
				entries := input.Entries
				var beside []ingest.RetainedUnknown
				for position, part := range c.Parts {
					record, err := ingest.NewRetainedUnknown(schema.HarnessClaudeCode, "record", "future", ingest.UnknownSourcePosition{
						Line: position + 2, JSONPointer: part.Pointer,
						Public: &ingest.UnknownPublicPosition{SourceRef: "source-0", RecordIndex: int64(position + 1), Position: int64(position + 2)},
					}, json.RawMessage(`{"type":"future"}`))
					if err != nil {
						t.Fatal(err)
					}
					if part.Attached {
						beside = append(beside, record)
						continue
					}
					carrier, err := ingest.RetainedUnknownEntry(input.Metadata.SessionID, len(entries), record)
					if err != nil {
						t.Fatal(err)
					}
					entries = append(entries, carrier)
				}
				if len(beside) > 0 {
					if err := ingest.AttachRetainedUnknown(&entries[0], beside); err != nil {
						t.Fatal(err)
					}
				}
				versions := testutil.HarvesterVersionsForSeed(t, schema.HarnessClaudeCode)
				written := db.IndexSessionEntryBatch(t.Context(), []ingest.SessionEntryWrite{{
					SessionID: input.Metadata.SessionID, Result: indexformat.V1{Entries: entries},
					IndexVersion: versions.IndexVersion, IndexerVersion: versions.IndexerVersion,
					CaptureRevision: input.CaptureRevision, RequireFullContent: true,
					ContentCapture: ingest.SessionContentCaptureWrite{Status: ingest.ContentCaptureIncomplete, FailureCode: ingest.ContentCaptureUnknownDataRetained, CaptureFormat: ingest.ContentCaptureFormatFull, SourceAuthority: ingest.ContentSourceNewIngest},
				}})
				if len(written) != 1 || written[0].Err != nil {
					t.Fatalf("seed the parts: %+v", written)
				}
			}

			published, _, err := push.LoadPublicationInput(t.Context(), db, testutil.TestSessionUUID)
			if err != nil {
				t.Fatal(err)
			}
			if published.UnreadParts != c.LeftOut {
				t.Fatalf("a publish leaves out %d parts, want %d", published.UnreadParts, c.LeftOut)
			}

			cfg := config.BaseConfig()
			cfg.Output.BasePath = filepath.Join(homes.Data, "peasant-sync")
			server := NewServer(homes.config(ServerConfig{Port: 0, Store: db, Config: cfg, Provider: NewStoreDataProvider(db, sessionvisibility.Browsing(), cfg.Output.BasePath)}))
			if err := server.Listen(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				for _, listener := range server.lns {
					_ = listener.Close()
				}
			})
			request := httptest.NewRequest(http.MethodGet, "http://localhost"+strings.Replace(defaults.RouteSessionDetail.String(), "{id}", testutil.TestSessionUUID, 1), nil)
			response := httptest.NewRecorder()
			server.server.Handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("read the session: %d %s", response.Code, response.Body)
			}
			var served struct {
				RetainedUnknown []map[string]any `json:"retainedUnknown"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &served); err != nil {
				t.Fatal(err)
			}
			if len(served.RetainedUnknown) != c.LeftOut {
				t.Fatalf("the review counts %d parts, a publish leaves out %d", len(served.RetainedUnknown), c.LeftOut)
			}
			got, _ := json.Marshal(served.RetainedUnknown)
			want, _ := json.Marshal(c.Served)
			if !bytes.Equal(got, want) {
				t.Fatalf("served parts\n got %s\nwant %s", got, want)
			}
		})
	}
}
