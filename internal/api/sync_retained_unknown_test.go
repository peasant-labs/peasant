package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/sync_retained_unknown.yaml
var syncUnknownYAML []byte

// TestSyncRetainedUnknownConsent pins that the share scan leaves out the parts
// peasant can't read, as the upload does, and still says the session is partial.
func TestSyncRetainedUnknownConsent(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Kind    string `yaml:"kind"`
			Pointer string `yaml:"pointer"`
			Name    string `yaml:"name"`
			Payload string `yaml:"payload"`
		} `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(syncUnknownYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		t.Fatal("expected one YAML document")
	}
	seen := map[string]bool{}
	var actualNames []string
	for _, c := range fixture.Cases {
		if c.Name == "" || seen[c.Name] {
			t.Fatal("blank or duplicate case")
		}
		seen[c.Name] = true
		actualNames = append(actualNames, c.Name)
	}
	if err := testutil.RequireFixtureNames("unknown consent", "case", fixture.RequiredNames, seen); err != nil {
		t.Fatal(err)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, actualNames, "unknown consent"); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			hs := newTestXDGHomes(t)
			db := seedSyncMirrorCase(t, syncPublicationMirrorCase{Name: c.Name})
			input, _, err := push.LoadPublicationInput(t.Context(), db, testutil.TestSessionUUID)
			if err != nil {
				t.Fatal(err)
			}
			kind := c.Kind
			if kind == "" {
				kind = "future"
			}
			record, err := ingest.NewRetainedUnknown(schema.HarnessClaudeCode, "record", kind, ingest.UnknownSourcePosition{Line: 2, JSONPointer: c.Pointer, Public: &ingest.UnknownPublicPosition{SourceRef: "source-0", RecordIndex: 1, Position: 2}}, json.RawMessage(c.Payload))
			if err != nil {
				t.Fatal(err)
			}
			carrier, err := ingest.RetainedUnknownEntry(input.Metadata.SessionID, 1, record)
			if err != nil {
				t.Fatal(err)
			}
			entries := append(input.Entries, carrier)
			versions := testutil.HarvesterVersionsForSeed(t, schema.HarnessClaudeCode)
			written := db.IndexSessionEntryBatch(t.Context(), []ingest.SessionEntryWrite{{SessionID: input.Metadata.SessionID, Result: indexformat.V1{Entries: entries}, IndexVersion: versions.IndexVersion, IndexerVersion: versions.IndexerVersion, CaptureRevision: input.CaptureRevision, RequireFullContent: true, ContentCapture: ingest.SessionContentCaptureWrite{Status: ingest.ContentCaptureIncomplete, FailureCode: ingest.ContentCaptureUnknownDataRetained, CaptureFormat: ingest.ContentCaptureFormatFull, SourceAuthority: ingest.ContentSourceNewIngest}}})
			if len(written) != 1 || written[0].Err != nil {
				t.Fatalf("seed full retained capture: %+v", written)
			}
			cfg := config.BaseConfig()
			cfg.Output.BasePath = filepath.Join(hs.Data, "peasant-sync")
			cfg.Redaction.CustomPatterns = []config.CustomPattern{{ID: "unknown-review", Category: config.CategoryProject, Pattern: "custom-secret", Replacement: "[CUSTOM]"}}
			handler := hs.handler(db, cfg)
			// The scan reads what the upload is built from, so a part peasant
			// can't read is in neither.
			patterns, err := syncUserPatterns(cfg)
			if err != nil {
				t.Fatal(err)
			}
			reviewRedactor, err := redact.NewRedactor(redact.Standard, patterns, redact.XDGPaths{})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := handler.readReviewContent(t.Context(), testutil.TestSessionUUID, reviewRedactor)
			if err != nil {
				t.Fatal(err)
			}
			var metadata struct {
				Diagnostics schema.DiagnosticsInfo `json:"diagnostics"`
			}
			var envelope schema.TranscriptContent
			reader := json.NewDecoder(strings.NewReader(raw))
			if err := reader.Decode(&metadata); err != nil {
				t.Fatal(err)
			}
			if err := reader.Decode(&envelope); err != nil {
				t.Fatal(err)
			}
			if metadata.Diagnostics.Partial == nil || !*metadata.Diagnostics.Partial || !envelope.SessionDetail.Diagnostics.Partial {
				t.Fatal("review partial mirror lost")
			}
			if len(envelope.SessionDetail.RetainedUnknown) != 0 || strings.Contains(raw, "secret") || strings.Contains(raw, "9007199254740993") {
				t.Fatalf("the review text holds a part peasant can't read: %s", raw)
			}
			ctx, cancel := context.WithCancel(t.Context())
			server := NewServer(hs.config(ServerConfig{Port: 0, Store: db, Config: cfg}))
			if err := server.Listen(ctx); err != nil {
				cancel()
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- server.Serve(ctx) }()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			response, err := http.Get("http://" + server.Addr().String() + defaults.RouteSyncRedactions.String() + "?session_id=" + testutil.TestSessionUUID)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusOK {
				t.Fatalf("scan refused: %d %s", response.StatusCode, body)
			}
			var scan schema.SyncRedactionsResponse
			if err := json.Unmarshal(body, &scan); err != nil {
				t.Fatal(err)
			}
			for _, category := range scan.Categories {
				for _, rule := range category.Rules {
					if rule.RuleID == "unknown-review" {
						t.Fatalf("the scan reports a match in a part that is left out: %s", body)
					}
				}
			}
			if strings.Contains(string(body), "secret") {
				t.Fatalf("the scan answer holds a part that is left out: %s", body)
			}
		})
	}
}
