package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/full_content_consumers.yaml
var fullConsumerYAML []byte

type fullConsumerFixture struct {
	Name, Damage, Prefix, Tail, Secret, PII string
	Harness, Source                         string
	NativeSource, SessionID                 string
	RetainedPayload, KnownSibling           string
	ToolFile                                string
	Backfill                                bool
	// Previewable marks a session whose capture is merely UNFINISHED. Its
	// stored rows are intact, so every mounted previewer must still show them;
	// export, the redaction scan and publication still refuse.
	Previewable bool
	// WantRemedy is the recovery a refused publication must name. It differs by
	// CAUSE: damaged stored content is recovered by re-indexing from retained
	// artifacts, while an unfinished capture is completed by ingesting the
	// source again. Telling a person the wrong one wastes their time.
	WantRemedy string
	// PreviewsTail marks a previewable case whose rows WERE recorded, so the
	// preview has to carry them. A case without it recorded nothing to show.
	PreviewsTail       bool
	StructuredOutput   bool
	IncompleteTail     bool
	Mismatch           bool
	Annotation, Commit string
	Roles              []schema.Role
	Repetitions        int
}

func loadFullConsumerFixtures(t *testing.T) []fullConsumerFixture {
	t.Helper()
	var fixture struct {
		RequiredNames []string              `yaml:"requiredNames"`
		Cases         []fullConsumerFixture `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(fullConsumerYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("trailing full-content fixture document: %v", err)
	}
	seen := map[string]bool{}
	for _, c := range fixture.Cases {
		if c.Name == "" || seen[c.Name] || c.Repetitions <= 0 || c.Tail == "" || c.Secret == "" {
			t.Fatal("invalid full consumer fixture")
		}
		if (c.Damage != "none") != (c.WantRemedy != "") {
			t.Fatalf("fixture %q must name the recovery it expects exactly when it refuses publication", c.Name)
		}
		if c.Previewable && c.Damage == "none" {
			t.Fatalf("fixture %q marks an undamaged capture previewable, which says nothing", c.Name)
		}
		if c.PreviewsTail && !c.Previewable {
			t.Fatalf("fixture %q expects preview content from a refused preview", c.Name)
		}
		seen[c.Name] = true
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "full-content consumers"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// Filesystem reads are forbidden, not merely missing. Both conversation content
// and publication metadata must survive in the database independently.
type deniedTranscriptFS struct {
	*testutil.MemFS
	reads int
}

var _ ingest.FileSystem = (*deniedTranscriptFS)(nil)

func (f *deniedTranscriptFS) ReadFile(string) ([]byte, error) {
	f.reads++
	return nil, fs.ErrPermission
}

func TestFullContentConsumersDatabaseAuthority(t *testing.T) {
	for _, fixture := range loadFullConsumerFixtures(t) {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			hs := newTestXDGHomes(t)
			id := "eeee5555-eeee-4eee-8eee-eeeeeeeeeeee"
			if fixture.SessionID != "" {
				id = fixture.SessionID
			}
			sid := ingest.SessionID(id)
			basePath := filepath.Join(hs.Data, "retained")
			text := strings.Repeat(fixture.Prefix, fixture.Repetitions) + fixture.Tail + " key " + fixture.Secret + " email " + fixture.PII
			var db *store.Store
			if fixture.Source != "" {
				db = ingestConsumerSession(t, hs.dbPath(), fixture, id, basePath, text)
			} else {
				db = seedSyncDoorSession(t, hs.dbPath(), id, basePath)
			}
			entries := []schema.SessionEntry{
				{SessionID: sid, EntryIndex: 0, Role: schema.RoleUser, Harness: defaults.HarnessClaudeCode, EntryType: schema.EntryTypeText, ContentPreview: &text},
				{SessionID: sid, EntryIndex: 1, Role: schema.RoleAssistant, Harness: defaults.HarnessClaudeCode, EntryType: schema.EntryTypeText, ContentPreview: &text},
			}
			if fixture.Source == "" {
				input, err := db.LoadPublicationInput(t.Context(), sid)
				if err != nil {
					t.Fatal(err)
				}
				testutil.SeedReadyPublication(t, db, &input.Metadata, entries)
			}
			switch fixture.Damage {
			case "none", "retained-no-model":
			case "source-omitted":
				written := db.IndexSessionEntryBatch(t.Context(), []ingest.SessionEntryWrite{{SessionID: sid, Result: indexformat.V1{Entries: entries}, IndexVersion: 1, ContentCapture: ingest.SessionContentCaptureWrite{Status: ingest.ContentCaptureIncomplete, FailureCode: ingest.ContentCaptureSourceRecordsOmitted, CaptureFormat: ingest.ContentCaptureFormatPreviewOnly}}})
				if len(written) != 1 || written[0].Err != nil {
					t.Fatalf("seed unaccounted omission: %+v", written)
				}
			case "incomplete":
				if err := db.IndexSessionEntries(t.Context(), sid, entries); err != nil {
					t.Fatal(err)
				}
			case "chunk", "projection", "hash":
				conn, err := db.Pool().Take(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				query := `UPDATE session_entry_full_content_chunks SET data=zeroblob(byte_length) WHERE session_id=? AND entry_index=1 AND chunk_index=0`
				if fixture.Damage == "projection" {
					query = `UPDATE session_entries SET tool_output='damaged' WHERE session_id=? AND entry_index=1`
				}
				if fixture.Damage == "hash" {
					query = `UPDATE session_content_captures SET full_capture_sha256=lower(hex(zeroblob(32))) WHERE session_id=?`
				}
				err = sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{Args: []any{id}})
				db.Pool().Put(conn)
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("unknown fixture damage")
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(hs.dbPath())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if fixture.StructuredOutput {
				page, err := db.ReadSessionEntries(t.Context(), sid, ingest.SessionEntryReadOptions{Mode: ingest.SessionEntryReadFullContent})
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, entry := range page.Entries {
					if entry.ToolOutput == nil {
						continue
					}
					var output map[string]string
					if err := json.Unmarshal([]byte(*entry.ToolOutput), &output); err != nil {
						t.Fatal(err)
					}
					const fixtureToolText = "visible"
					found = output["text"] == fixtureToolText && output["details"] == text
				}
				if !found {
					t.Fatal("structured tool output siblings missing after reopen")
				}
			}
			if fixture.ToolFile != "" {
				assertFullToolSemantics(t, db, sid, fixture.ToolFile, text)
			}
			// Damaged data refuses every consumer. An unfinished capture refuses
			// only the consumers that CERTIFY content; the previewer shows what
			// the database holds, which is the whole point of a preview.
			strictRefused := fixture.Damage != "none"
			previewRefused := strictRefused && !fixture.Previewable
			denied := &deniedTranscriptFS{MemFS: testutil.NewMemFS()}
			provider := NewStoreDataProviderWithFS(db, sessionvisibility.Browsing(), denied)
			session, detailErr := provider.SessionByID(t.Context(), id)
			detail, exportErr := export.ExportSessionWithOptions(t.Context(), db, denied, id, export.Options{FullText: true})
			cfg := config.BaseConfig()
			cfg.Output.BasePath = basePath
			handler := hs.handler(db, cfg)
			scan := httptest.NewRecorder()
			handler.handleSyncRedactions(scan, httptest.NewRequest("GET", "/api/v1/sync/redactions?session_id="+id+"&level=standard", nil))
			captured := &syncCapturedPublish{parts: map[string]string{}}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/auth/me" {
					_ = json.NewEncoder(w).Encode(schema.VillageUser{ID: testutil.VillageFixtureAccountID})
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if !strings.Contains(r.URL.Path, "/transcripts/publish") {
					_ = json.NewEncoder(w).Encode(schema.SchemaVersionResponse{ContentCapabilities: schema.AllContentCapabilities})
					return
				}
				captured.record(r)
				receipt, err := testutil.AuthoritativePublishReceipt([]byte(captured.snapshot()["metadata"]), true)
				if err != nil {
					t.Error(err)
					http.Error(w, "invalid fixture publication", 500)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(receipt)
			}))
			defer remote.Close()
			writeSyncDoorCredentials(t, hs.Config, remote.URL)
			body, _ := json.Marshal(schema.SyncPushRequest{SessionIDs: []string{id}})
			// A refused scan already stops the publish. Count the session as
			// scanned, so the publish has to refuse it by itself.
			settings, err := reviewSettingsOf(config.ResolveRedactionPolicy("").Effective, handler.currentConfig())
			if err != nil {
				t.Fatal(err)
			}
			handler.reviewed.record(id, settings)
			response := httptest.NewRecorder()
			handler.handleSyncPush(response, httptest.NewRequest("POST", "/api/v1/sync/push", bytes.NewReader(body)))
			parts := captured.snapshot()
			if (detailErr != nil) != previewRefused {
				t.Fatalf("mounted previewer outcome=%v, want refused=%t", detailErr, previewRefused)
			}
			if fixture.Damage == "retained-no-model" {
				if exportErr != nil || detail.Diagnostics == nil || !detail.Diagnostics.Partial || len(detail.RetainedUnknown) != 1 || detail.RetainedUnknown[0].Payload != fixture.RetainedPayload {
					t.Fatalf("retained source did not survive partial export: %v", exportErr)
				}
				if len(detail.Turns) != 1 || detail.Turns[0].Content != fixture.KnownSibling || detail.Model != "" {
					t.Fatal("known sibling lost or model invented")
				}
				if scan.Code == http.StatusOK || len(parts) != 0 || !strings.Contains(scan.Body.String(), fixture.WantRemedy) || !strings.Contains(response.Body.String(), fixture.WantRemedy) {
					t.Fatal("publication was not refused specifically for absent source model")
				}
			} else if strictRefused {
				if exportErr == nil || scan.Code == http.StatusOK || len(parts) != 0 {
					t.Fatalf("uncertified capture escaped: export=%v scan=%d uploads=%d", exportErr, scan.Code, len(parts))
				}
				if !strings.Contains(response.Body.String(), fixture.WantRemedy) {
					t.Fatalf("push failure does not name %q as the recovery: %s", fixture.WantRemedy, response.Body.String())
				}
				if fixture.PreviewsTail {
					// The preview is not merely "not an error": where rows were
					// recorded it has to carry the conversation the previewer
					// exists to show.
					if len(session.Turns) == 0 {
						t.Fatal("an unfinished capture previewed no turns at all")
					}
					viewerJSON, _ := json.Marshal(session)
					if !bytes.Contains(viewerJSON, []byte(fixture.Tail)) {
						t.Fatal("the previewer lost the stored content of an unfinished capture")
					}
				}
			} else {
				if exportErr != nil {
					t.Fatalf("export=%v", exportErr)
				}
				if fixture.Harness == schema.HarnessPi.String() {
					assertFullPiWebSocket(t, provider, detail)
				}
				if fixture.Source == "" && (len(session.Turns) != 2 || len(detail.Turns) != 2) {
					t.Fatal("full conversation structure lost")
				}
				viewerJSON, _ := json.Marshal(session)
				exportJSON, _ := json.Marshal(detail)
				encodedText, _ := json.Marshal(text)
				if !fixture.StructuredOutput && (!bytes.Contains(viewerJSON, encodedText) || !bytes.Contains(exportJSON, encodedText)) {
					t.Fatal("full content differs after reopen")
				}
				if fixture.StructuredOutput && (!bytes.Contains(viewerJSON, []byte(fixture.Tail)) || !bytes.Contains(exportJSON, []byte(fixture.Tail))) {
					t.Fatal("structured output lost from viewer/export")
				}
				for _, role := range fixture.Roles {
					viewerFull, exportFull := false, false
					for _, turn := range session.Turns {
						if turn.Role == role && turn.Content == text {
							viewerFull = true
						}
					}
					for _, turn := range detail.Turns {
						if turn.Role == role && turn.Content == text {
							exportFull = true
						}
					}
					if !viewerFull || !exportFull {
						t.Fatalf("full %s turn missing from viewer/export", role)
					}
				}
				if scan.Code != http.StatusOK || !strings.Contains(scan.Body.String(), "anthropic") {
					t.Fatalf("late secret absent from share scan: %d %s", scan.Code, scan.Body.String())
				}
				if len(parts) != 2 {
					t.Fatalf("expected actual transcript and metadata multipart parts: %s", response.Body.String())
				}
				for name, part := range parts {
					if fixture.StructuredOutput && (!strings.Contains(part, "details") || !strings.Contains(part, "visible")) {
						t.Fatalf("multipart %s lost structured output siblings", name)
					}
					if !strings.Contains(part, fixture.Tail) || strings.Contains(part, fixture.Secret) || !strings.Contains(part, "ANTHROPIC_KEY") {
						t.Fatalf("multipart %s lost tail or failed late redaction", name)
					}
					if fixture.PII == "" || strings.Contains(part, fixture.PII) {
						t.Fatalf("multipart %s failed late PII redaction", name)
					}
				}
			}
			if denied.reads != 0 {
				t.Fatalf("authoritative consumers attempted %d denied transcript reads", denied.reads)
			}
		})
	}
}

func assertFullPiWebSocket(t *testing.T, provider *StoreDataProvider, expected *schema.SessionDetailPayload) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	hub := NewHub(provider)
	go hub.Run(ctx)
	server := httptest.NewServer(http.HandlerFunc(hub.HandleUpgrade))
	defer server.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(8 << 20)
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(ClientMessage{Type: MsgSubscribe, Channels: []ChannelSubscription{{Topic: TopicSessionDetail, ID: expected.ID}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageText, request); err != nil {
		t.Fatal(err)
	}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var message struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	if message.Type != string(MsgSessionDetail) {
		t.Fatalf("expected full native detail, got %s", message.Type)
	}
	detail, err := schema.DecodeSessionDetailPayloadRaw(message.Data)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Turns) != 0 {
		t.Fatalf("frame turns = %d, want none; the transcript is served by the segment read", len(detail.Turns))
	}
	if !reflect.DeepEqual(detail.NativeMetadata, sessionLevelNativeMetadata(expected.NativeMetadata)) {
		t.Fatalf("frame native metadata = %+v, want the attachment-free subset of %+v", detail.NativeMetadata, expected.NativeMetadata)
	}
	if detail.ID != expected.ID || !detail.StartTime.Equal(expected.StartTime) || !detail.EndTime.Equal(expected.EndTime) || detail.Model != expected.Model || detail.TurnCount != expected.TurnCount || detail.ToolCallCount != expected.ToolCallCount || detail.TotalTokens != expected.TotalTokens || detail.TokensIn != expected.TokensIn || detail.TokensOut != expected.TokensOut {
		t.Fatalf("frame metadata diverged from the export: id=%s model=%s counts=%d/%d/%d", detail.ID, detail.Model, detail.TurnCount, detail.ToolCallCount, detail.TotalTokens)
	}
	assertConversationOnSegmentReads(t, provider.store, expected)
}

// assertConversationOnSegmentReads proves the export's conversation is still
// reachable after the frame stops carrying turns. It uses the directory and
// segment handlers, not a second copy of the turn list.
//
// Tool calls are not compared here. That is a coverage boundary, not an
// omission: the frame no longer carries them, and folded tool-call fields are
// asserted on the segment read by TestHub_SessionDetail_ToolCallFields.
func assertConversationOnSegmentReads(t *testing.T, db *store.Store, expected *schema.SessionDetailPayload) {
	t.Helper()
	srv := NewServer(ServerConfig{Store: db})
	directoryReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+expected.ID+"/transcript/segments", nil)
	directoryReq.SetPathValue("id", expected.ID)
	directoryRec := httptest.NewRecorder()
	srv.handleTranscriptSegments(directoryRec, directoryReq)
	if directoryRec.Code != http.StatusOK {
		t.Fatalf("directory status = %d, body %s", directoryRec.Code, directoryRec.Body.String())
	}
	var directory schema.TranscriptSegmentDirectory
	if err := json.Unmarshal(directoryRec.Body.Bytes(), &directory); err != nil {
		t.Fatalf("decode directory: %v", err)
	}
	var got []schema.TurnDetail
	for _, ref := range directory.Segments {
		segmentReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%s/transcript/segments/%d", expected.ID, ref.Index), nil)
		segmentReq.SetPathValue("id", expected.ID)
		segmentReq.SetPathValue("index", fmt.Sprintf("%d", ref.Index))
		segmentRec := httptest.NewRecorder()
		srv.handleTranscriptSegment(segmentRec, segmentReq)
		if segmentRec.Code != http.StatusOK {
			t.Fatalf("segment %d status = %d, body %s", ref.Index, segmentRec.Code, segmentRec.Body.String())
		}
		var segment schema.TranscriptSegment
		if err := json.Unmarshal(segmentRec.Body.Bytes(), &segment); err != nil {
			t.Fatalf("decode segment %d: %v", ref.Index, err)
		}
		for _, turn := range segment.Turns {
			if !turn.Timestamp.IsZero() && turn.Timestamp.Location() != time.UTC {
				t.Fatalf("segment turn %d timestamp is not canonical UTC", turn.Index)
			}
			got = append(got, turn.TurnDetail)
		}
	}
	if len(got) != len(expected.Turns) {
		t.Fatalf("segment reads returned %d turns, want the export's %d", len(got), len(expected.Turns))
	}
	for i := range expected.Turns {
		if got[i].Index != expected.Turns[i].Index || got[i].Role != expected.Turns[i].Role || got[i].Content != expected.Turns[i].Content {
			t.Fatalf("segment turn %d = index %d role %s content %q, want index %d role %s content %q", i, got[i].Index, got[i].Role, got[i].Content, expected.Turns[i].Index, expected.Turns[i].Role, expected.Turns[i].Content)
		}
	}
}
