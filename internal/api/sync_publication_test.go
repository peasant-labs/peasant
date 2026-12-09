package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/collectiveobservations"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

// syncDoorSecret is planted in an indexed entry, the field the outward redaction
// exists to protect.
const syncDoorSecret = "sk-ant-api03-SYNCDOORKEY00000000000x"
const publicationFixtureClose = "close"

//go:embed testdata/sync_publication_validation.yaml
var syncPublicationValidationYAML []byte

func TestHandleSyncRedactionsRefusesUnpublishableCapture(t *testing.T) {
	var cases []struct {
		Name          string `yaml:"name"`
		Action        string `yaml:"action"`
		Status        int    `yaml:"status"`
		Code          string `yaml:"code"`
		ExpectedError string `yaml:"expectedError"`
	}
	if err := yaml.Unmarshal(syncPublicationValidationYAML, &cases); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, tc := range cases {
		seen[tc.Name] = true
	}
	if err := testutil.RequireFixtureNames("Share publication validation", "case", strings.Fields("incomplete-capture missing-model no-model-reply database-unavailable"), seen); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			hs := newTestXDGHomes(t)
			db := seedSyncDoorSession(t, hs.dbPath(), testutil.TestSessionUUID, filepath.Join(hs.Data, "output"))
			defer db.Close()
			input, err := db.LoadPublicationInput(t.Context(), testutil.TestSessionUUID)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.Action {
			case "invalidate":
				if err := db.IndexSessionEntries(t.Context(), input.Metadata.SessionID, input.Entries); err != nil {
					t.Fatal(err)
				}
			case "missing-model":
				input.Metadata.Model = ""
				reply := input.Entries[0]
				reply.EntryIndex, reply.Role = reply.EntryIndex+1, schema.RoleAssistant
				testutil.SeedReadyPublication(t, db, &input.Metadata, append(input.Entries, reply))
			case "no-model-reply":
				input.Metadata.Model = ""
				testutil.SeedReadyPublication(t, db, &input.Metadata, input.Entries)
			case publicationFixtureClose:
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatalf("unknown fixture action %q", tc.Action)
			}
			handler := hs.handler(db, config.BaseConfig())
			response := httptest.NewRecorder()
			handler.handleSyncRedactions(response, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id="+testutil.TestSessionUUID, nil))
			var failure map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
				t.Fatalf("scan did not return an error response: %v; body=%s", err, response.Body)
			}
			refusedAsExpected := response.Code == tc.Status && failure["code"] == tc.Code
			namesTheCause := tc.ExpectedError != "" && strings.Contains(failure["error"], tc.ExpectedError)
			if !refusedAsExpected || !namesTheCause {
				t.Fatalf("scan status=%d code=%q error=%q, want %d %q containing %q", response.Code, failure["code"], failure["error"], tc.Status, tc.Code, tc.ExpectedError)
			}
			if strings.Contains(response.Body.String(), syncDoorSecret) {
				t.Fatal("refused scan included transcript content")
			}
		})
	}
}

// TestHandleSyncPush_TheShareDoorGivesThePipelineARedactor pins the second
// production push door — the one the /share wizard drives.
//
// There are two doors into push.NewPipeline and neither had its redactor
// argument pinned. Measured on this tree before this test existed: replacing the
// redactor here with a nil ingest.TextRedactor left all 37 packages green, and
// every push through the web wizard would have published as recorded.
//
// It drives the real handler against a village that captures the multipart
// request, and sweeps EVERY part rather than the one called "metadata", because
// the transcript text leaves in more than one of them.
func TestHandleSyncPush_TheShareDoorGivesThePipelineARedactor(t *testing.T) {
	t.Parallel()
	captured := &syncCapturedPublish{parts: map[string]string{}}
	var publications atomic.Int32
	village := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/auth/me" {
			_ = json.NewEncoder(w).Encode(schema.VillageUser{ID: testutil.VillageFixtureAccountID})
			return
		}
		if !strings.Contains(r.URL.Path, "/transcripts/publish") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		captured.record(r)
		created := publications.Add(1) == 1
		receipt, err := testutil.AuthoritativePublishReceipt([]byte(captured.snapshot()["metadata"]), created)
		if err != nil {
			t.Errorf("build authoritative receipt: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if created {
			w.WriteHeader(http.StatusCreated)
		} else {
			w.WriteHeader(http.StatusOK)
		}
		_, _ = w.Write(receipt)
	}))
	t.Cleanup(village.Close)

	hs := newTestXDGHomes(t)
	writeSyncDoorCredentials(t, hs.Config, village.URL)

	const sessionID = "eeee5555-eeee-4eee-8eee-eeeeeeeeeeee"
	basePath := filepath.Join(hs.Data, "peasant-sync")
	db := seedSyncDoorSession(t, hs.dbPath(), sessionID, basePath)
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.BaseConfig()
	cfg.Output.BasePath = basePath
	ctx, cancel := context.WithCancel(context.Background())
	server := NewServer(hs.config(ServerConfig{Port: 0, Store: db, Config: cfg}))
	if err := server.Listen(ctx); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-errCh; err != nil {
			t.Error(err)
		}
	})
	baseURL := "http://" + server.Addr().String()
	status, err := http.Get(baseURL + defaults.RouteSyncSessions.String())
	if err != nil {
		t.Fatal(err)
	}
	statusBody, _ := io.ReadAll(status.Body)
	status.Body.Close()
	if status.StatusCode != http.StatusOK || !bytes.Contains(statusBody, []byte(`"syncStatus":"new"`)) {
		t.Fatalf("DB-ready session held without sidecar: %s", statusBody)
	}
	scan, err := http.Get(baseURL + defaults.RouteSyncRedactions.String() + "?session_id=" + sessionID)
	if err != nil {
		t.Fatal(err)
	}
	scanBody, _ := io.ReadAll(scan.Body)
	scan.Body.Close()
	if scan.StatusCode != http.StatusOK || !bytes.Contains(scanBody, []byte(syncDoorSecret)) {
		t.Fatalf("registered scan missed stored entry: status=%d %s", scan.StatusCode, scanBody)
	}

	body, err := json.Marshal(schema.SyncPushRequest{SessionIDs: []string{sessionID}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(baseURL+defaults.RouteSyncPush.String(), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	responseBody, _ := io.ReadAll(response.Body)
	response.Body.Close()

	parts := captured.snapshot()
	if len(parts) == 0 {
		t.Fatalf("the village received no publish, so this test cannot say anything about what the door sends. "+
			"status=%d body=%s", response.StatusCode, responseBody)
	}
	sawContent := false
	for name, part := range parts {
		// Non-vacuity keyed on the REDACTED FORM OF THE PLANT. The previous marker
		// ("sessionDetail") is in every publish, so this passed over a body with
		// no entries in it - which pipeline.go produces whenever ListEntries
		// errors. The placeholder appears only if the planted content reached the
		// wire and was redacted.
		if strings.Contains(part, "ANTHROPIC_KEY") {
			sawContent = true
		}
		if strings.Contains(part, syncDoorSecret) {
			t.Errorf("the %q part of the real publish carries the planted secret VERBATIM. The /share door built its "+
				"pipeline without a redactor, so a wizard push publishes as recorded while the wizard's own copy says "+
				"content is redacted.\n%s:\n%s", name, name, part)
		}
	}
	if !sawContent {
		t.Errorf("no captured part carries a redacted placeholder, so the planted content never reached the wire and the " +
			"sweep above ran over a body that could not leak")
	}
	for _, name := range []string{"metadata", "transcript_file"} {
		if !strings.Contains(parts[name], "ANTHROPIC_KEY") {
			t.Fatalf("%s missing redacted stored entry: %v", name, parts)
		}
	}
	first, err := db.Publication(ctx, village.URL, testutil.VillageFixtureAccountID.String(), testutil.TestProjectHash, sessionID)
	if err != nil || first == nil {
		t.Fatalf("receipt missing: %v", err)
	}
	observations := collectiveobservations.New(collectiveobservations.Dependencies{Store: db, ConfigHome: hs.Config})
	history, err := observations.History(ctx, schema.LocalContributionHistoryQuery{Kind: schema.LocalContributionEvidenceReceipts, Page: 1, Limit: 1})
	if err != nil || history.Total != 1 || len(history.Receipts) != 1 {
		t.Fatalf("mounted publish did not record its actual confirmed effect: %+v %v", history, err)
	}
	observed := history.Receipts[0]
	if observed.Operation != schema.CollectiveOperationPublish || observed.Outcome != schema.LocalConfirmedContributionPublished || observed.TranscriptID != first.Receipt.TranscriptID || observed.CollectiveID != nil || observed.SourceReceiptID == nil || *observed.SourceReceiptID != string(first.Receipt.RequestOperationFingerprint) {
		t.Fatalf("mounted publication evidence does not refer to its authoritative receipt: %+v", observed)
	}
	response, err = http.Post(baseURL+defaults.RouteSyncPush.String(), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	repeated, _ := io.ReadAll(response.Body)
	response.Body.Close()
	second, err := db.Publication(ctx, village.URL, testutil.VillageFixtureAccountID.String(), testutil.TestProjectHash, sessionID)
	if err != nil || !reflect.DeepEqual(second, first) || publications.Load() != 1 || !bytes.Contains(repeated, []byte(`"skipped":1`)) {
		t.Fatalf("repeat publication failed: count=%d receipt=%+v err=%v", publications.Load(), second, err)
	}
	if second.Receipt.RequestOperationFingerprint != first.Receipt.RequestOperationFingerprint {
		t.Fatal("repeat changed publication identity")
	}
	again, err := observations.History(ctx, schema.LocalContributionHistoryQuery{Kind: schema.LocalContributionEvidenceReceipts, Page: 1, Limit: 1})
	if err != nil || again.Total != history.Total || again.TraversalRevision != history.TraversalRevision {
		t.Fatalf("unchanged content fabricated another successful action: %+v %v", again, err)
	}
}

type syncCapturedPublish struct {
	mu    sync.Mutex
	parts map[string]string
}

func (c *syncCapturedPublish) record(r *http.Request) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
		data, _ := io.ReadAll(r.Body)
		c.parts["body"] = string(data)
		return
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	for {
		part, partErr := reader.NextPart()
		if partErr != nil {
			return
		}
		data, _ := io.ReadAll(part)
		name := part.FormName()
		if name == "" {
			name = part.FileName()
		}
		c.parts[name] = string(data)
	}
}

func (c *syncCapturedPublish) snapshot() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]string, len(c.parts))
	for k, v := range c.parts {
		out[k] = v
	}
	return out
}

func writeSyncDoorCredentials(t *testing.T, configHome, villageURL string) {
	t.Helper()
	dir := string(defaults.ResolveConfigDirPathWith(configHome))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	creds := map[string]any{
		"village_url": villageURL,
		"api_key":     "test-key",
		"username":    "tester",
		"user_id":     testutil.VillageFixtureAccountID.String(),
		"key_id":      "key-1",
	}
	raw, err := json.Marshal(creds)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, string(defaults.CredentialsFile)), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedSyncDoorSession(t *testing.T, dbPath, sessionID, basePath string) *store.Store {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	storetest.CopyGoldenTo(t, dbPath)
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	const startMs int64 = 1700000000000
	ingested := startMs + 120000
	remote, branch := "git@github.com:user/repo.git", "main"
	meta := ingest.NewUnifiedMetadata()
	meta.SessionID = schema.SessionID(sessionID)
	meta.HostSlug = schema.HostSlug("github.com-user-repo")
	meta.ModelHarness = defaults.HarnessClaudeCode
	meta.Model = schema.ModelID("claude-opus-4-6")
	meta.Timestamp = ingest.TimestampInfo{Start: startMs, End: startMs + 60000, Ingested: &ingested}
	meta.Source = ingest.SourceInfo{FilePath: testutil.PlatformAbsPath("/test/path/" + sessionID + ".jsonl"), Format: ingest.SourceFormatJSONL}
	meta.Project = ingest.ProjectInfo{Hash: testutil.TestProjectHash, Name: "myapp", FilePath: "/home/test/myapp"}
	meta.Stats = ingest.StatsInfo{TurnCount: 5, ToolCallCount: 3, DurationMs: 60000, TokensIn: 100, TokensOut: 50}
	meta.Git = ingest.GitContext{Remote: &remote, Branch: &branch}
	preview := "here is the key " + syncDoorSecret + " thanks"
	testutil.SeedReadyPublication(t, db, &meta, []schema.SessionEntry{{
		SessionID:      schema.SessionID(sessionID),
		EntryIndex:     1,
		Depth:          0,
		Role:           schema.RoleUser,
		Harness:        schema.Harness(defaults.HarnessClaudeCode),
		EntryType:      schema.EntryTypeText,
		ContentPreview: &preview,
	}})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	return db
}
