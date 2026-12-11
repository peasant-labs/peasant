package api_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/session_detail_frame_bounds.yaml
var sessionDetailFrameBoundsYAML []byte

//go:embed testdata/session_detail_frame_bounds.manifest.yaml
var sessionDetailFrameBoundsManifestYAML []byte

type sessionDetailFrameBoundsManifest struct {
	RequiredNames []string `yaml:"requiredNames"`
}

type sessionDetailFrameBoundsFixture struct {
	Cases []sessionDetailFrameBoundsCase `yaml:"cases"`
}

type sessionDetailFrameBoundsEarlierSection struct {
	State                 string `yaml:"state"`
	TurnCount             int    `yaml:"turn_count"`
	IncludeNativeMetadata bool   `yaml:"include_native_metadata"`
}

type sessionDetailFrameBoundsCase struct {
	Name                     string                                   `yaml:"name"`
	SessionID                string                                   `yaml:"session_id"`
	RetainedCount            int                                      `yaml:"retained_count"`
	RetainedPayloadBytes     int                                      `yaml:"retained_payload_bytes"`
	EarlierSections          []sessionDetailFrameBoundsEarlierSection `yaml:"earlier_sections"`
	ChildSessionIDs          []string                                 `yaml:"child_session_ids"`
	ChildSessionCount        int                                      `yaml:"child_session_count"`
	ChildTitleBytes          int                                      `yaml:"child_title_bytes"`
	TitleBytes               int                                      `yaml:"title_bytes"`
	CanaryValue              string                                   `yaml:"canary_value"`
	ExpectFrameUnderLimit    bool                                     `yaml:"expect_frame_under_limit"`
	ExpectDiagnosticsPartial bool                                     `yaml:"expect_diagnostics_partial"`
	ExpectOversizeWarning    bool                                     `yaml:"expect_oversize_warning"`
}

func loadSessionDetailFrameBoundsFixture(t *testing.T) []sessionDetailFrameBoundsCase {
	t.Helper()
	var manifest sessionDetailFrameBoundsManifest
	if err := yaml.Unmarshal(sessionDetailFrameBoundsManifestYAML, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	var fixture sessionDetailFrameBoundsFixture
	if err := yaml.Unmarshal(sessionDetailFrameBoundsYAML, &fixture); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, c := range fixture.Cases {
		present[c.Name] = true
	}
	for _, req := range manifest.RequiredNames {
		if !present[req] {
			t.Fatalf("fixture missing required case %q", req)
		}
	}
	return fixture.Cases
}

func TestSessionDetailFrameBounds(t *testing.T) {
	cases := loadSessionDetailFrameBoundsFixture(t)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			runSessionDetailFrameBoundsCase(t, tc)
		})
	}
}

func openManagedSessionDetailTestStore(t *testing.T) (*store.Store, string, string) {
	t.Helper()
	root := t.TempDir()
	dbPath := root + "/peasant.db"
	managedBase := root + "/managed"
	storetest.CopyGoldenTo(t, dbPath)
	storeOpts, err := store.ManagedGenerationOptions(managedBase)
	if err != nil {
		t.Fatalf("ManagedGenerationOptions: %v", err)
	}
	db, err := store.Open(dbPath, storeOpts...)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, root, managedBase
}

func activateAuthoritativeV2Generation(t *testing.T, ctx context.Context, db *store.Store, harness schema.Harness, v2 indexformat.V2, blobs map[schema.SourceEntryRef][]byte) {
	t.Helper()
	assessment, err := ingest.AssessCapture(ingest.CaptureFacts{
		Harness:       harness,
		Result:        v2,
		Policy:        ingest.CaptureFreshCandidate,
		Authoritative: true,
	})
	if err != nil {
		t.Fatalf("AssessCapture: %v", err)
	}
	capture, err := assessment.ContentCapture(ingest.ContentSourceNewIngest, ingest.TranscriptOriginFile, 1)
	if err != nil {
		t.Fatalf("ContentCapture: %v", err)
	}
	outcome, err := db.ActivateGenerationCandidate(ctx, ingest.GenerationActivation{
		Generation:     v2,
		Blobs:          blobs,
		IndexerVersion: 1,
		IndexedAtMs:    1,
		ContentCapture: capture,
	})
	if err != nil || outcome.Disposition != ingest.ActivationCommittedNow {
		t.Fatalf("ActivateGenerationCandidate: outcome=%+v err=%v", outcome, err)
	}
}

func startSessionDetailTestServer(t *testing.T, ctx context.Context, db *store.Store, root, managedBase string) string {
	t.Helper()
	prov := api.NewStoreDataProvider(db, sessionvisibility.Browsing(), managedBase)
	hub := api.NewHub(prov)
	cfg := config.BaseConfig()
	cfg.Output.BasePath = managedBase
	srv := api.NewServer(api.ServerConfig{
		Port:       0,
		Store:      db,
		Config:     cfg,
		ConfigHome: root + "/config",
		Provider:   prov,
		Hub:        hub,
	})
	if err := srv.Listen(ctx); err != nil {
		t.Fatalf("srv.Listen: %v", err)
	}
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return srv.Addr().String()
}

func subscribeSessionDetailWSFrame(t *testing.T, ctx context.Context, addr, sessionID string, readLimit int64) ([]byte, json.RawMessage, map[string]json.RawMessage) {
	t.Helper()
	conn, _, err := websocket.Dial(ctx, "ws://"+addr+defaults.RouteWS.String(), nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(readLimit)

	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatalf("websocket.Read (connected): %v", err)
	}
	subMsg := api.ClientMessage{
		Type:     api.MsgSubscribe,
		Channels: []api.ChannelSubscription{{Topic: api.TopicSessionDetail, ID: sessionID}},
	}
	if err := conn.Write(ctx, websocket.MessageText, mustMarshalJSON(subMsg)); err != nil {
		t.Fatalf("websocket.Write: %v", err)
	}
	_, frameBytes, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("websocket.Read (session_detail): %v", err)
	}

	var frame struct {
		Type    api.MessageType `json:"type"`
		Data    json.RawMessage `json:"data"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(frameBytes, &frame); err != nil {
		t.Fatalf("json.Unmarshal frame: %v", err)
	}
	if frame.Type != api.MsgSessionDetail {
		t.Fatalf("frame type = %q (message=%q), want %q", frame.Type, frame.Message, api.MsgSessionDetail)
	}
	var dataKeys map[string]json.RawMessage
	if err := json.Unmarshal(frame.Data, &dataKeys); err != nil {
		t.Fatalf("unmarshal frame.Data keys: %v", err)
	}
	return frameBytes, frame.Data, dataKeys
}

func runSessionDetailFrameBoundsCase(t *testing.T, tc sessionDetailFrameBoundsCase) {
	t.Helper()

	var logBuf bytes.Buffer
	if tc.ExpectOversizeWarning {
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(prev) })
	}

	db, root, managedBase := openManagedSessionDetailTestStore(t)

	ctx := context.Background()
	sid, err := schema.NewSessionID(tc.SessionID)
	if err != nil {
		t.Fatalf("NewSessionID: %v", err)
	}

	projectName := "project-bounds"
	if tc.TitleBytes > 0 {
		projectName = tc.CanaryValue + strings.Repeat("p", tc.TitleBytes)
	}
	parentEntry := makeStoreEntry(t, tc.SessionID, hash1, "github.com-test",
		defaults.HarnessClaudeCode, day1Ms, 1000, 500, projectName, 2, 1, 60000)
	entriesToInsert := []ingest.StoreEntry{parentEntry}
	expectedChildCount := len(tc.ChildSessionIDs) + tc.ChildSessionCount
	for i, childID := range tc.ChildSessionIDs {
		childEntry := makeStoreEntry(t, childID, hash1, "github.com-test",
			defaults.HarnessClaudeCode, day1Ms+int64(i+1)*1000, 100, 50, "project-bounds", 1, 1, 10000)
		parent := sid
		childEntry.Metadata.ParentUUID = &parent
		childEntry.SchedulingParentID = &parent
		childEntry.SchedulingParentResolved = true
		entriesToInsert = append(entriesToInsert, childEntry)
	}
	if tc.ChildSessionCount > 0 {
		projectPad := tc.CanaryValue + strings.Repeat("c", tc.ChildTitleBytes)
		for i := 0; i < tc.ChildSessionCount; i++ {
			childID := fmt.Sprintf("88888888-8888-4888-9000-%012d", i+1)
			projectName := fmt.Sprintf("%s-%d", projectPad, i)
			childEntry := makeStoreEntry(t, childID, fmt.Sprintf("%064x", i+1), "github.com-test",
				defaults.HarnessClaudeCode, day1Ms+int64(i+1)*10, 100, 50, projectName, 1, 1, 10000)
			parent := sid
			childEntry.Metadata.ParentUUID = &parent
			childEntry.SchedulingParentID = &parent
			childEntry.SchedulingParentResolved = true
			entriesToInsert = append(entriesToInsert, childEntry)
		}
	}
	if err := db.InsertSessions(ctx, entriesToInsert); err != nil {
		t.Fatalf("InsertSessions: %v", err)
	}

	v2, blobs := buildFrameBoundsV2(t, sid, tc)
	activateAuthoritativeV2Generation(t, ctx, db, ingest.HarnessClaudeCode, v2, blobs)

	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	addr := startSessionDetailTestServer(t, srvCtx, db, root, managedBase)

	// 1. Connect over WebSocket and receive the opening session_detail frame.
	frameBytes, frameData, dataKeys := subscribeSessionDetailWSFrame(t, srvCtx, addr, tc.SessionID, int64(defaults.SessionDetailDocumentCapBytes))
	decoded, err := schema.DecodeSessionDetailPayloadRaw(frameData)
	if err != nil {
		t.Fatalf("frame data failed schema validation: %v", err)
	}

	// 2. Fetch full detail via GET /api/v1/sessions/{id}.
	detailPath, err := route.LocalGetSessionPath(tc.SessionID)
	if err != nil {
		t.Fatalf("LocalGetSessionPath: %v", err)
	}
	httpResp, err := http.Get("http://" + addr + detailPath)
	if err != nil {
		t.Fatalf("HTTP GET session detail: %v", err)
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP GET status = %d, want 200", httpResp.StatusCode)
	}
	httpBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		t.Fatalf("read HTTP body: %v", err)
	}
	var httpRead schema.SessionDetailReadPayload
	if err := json.Unmarshal(httpBody, &httpRead); err != nil {
		t.Fatalf("unmarshal HTTP detail: %v", err)
	}
	if err := httpRead.Validate(); err != nil {
		t.Fatalf("HTTP detail failed schema validation: %v", err)
	}

	// Log measured sizes for verification.
	unboundedNoMainTurns := httpRead
	unboundedNoMainTurns.Turns = []schema.TurnDetail{}
	unboundedBytes, err := json.Marshal(api.ServerMessage{Type: api.MsgSessionDetail, Data: &unboundedNoMainTurns})
	if err != nil {
		t.Fatalf("marshal unbounded reference frame: %v", err)
	}
	t.Logf("case=%s unbounded_no_main_turns_bytes=%d bounded_ws_frame_bytes=%d limit_bytes=%d",
		tc.Name, len(unboundedBytes), len(frameBytes), defaults.WebSocketFrameCapBytes)

	if tc.ExpectFrameUnderLimit {
		if len(frameBytes) >= defaults.WebSocketFrameCapBytes {
			t.Fatalf("bounded frame is %d bytes, want < %d", len(frameBytes), defaults.WebSocketFrameCapBytes)
		}
		if len(unboundedBytes) <= defaults.WebSocketFrameCapBytes {
			t.Fatalf("unbounded frame was only %d bytes, expected > %d to exercise the bound", len(unboundedBytes), defaults.WebSocketFrameCapBytes)
		}
	} else {
		if len(frameBytes) <= defaults.WebSocketFrameCapBytes {
			t.Fatalf("oversize frame was %d bytes, expected > %d", len(frameBytes), defaults.WebSocketFrameCapBytes)
		}
	}

	// Verify retainedUnknown, earlierHistory, and childSessions are omitted from the opening WS frame.
	for _, omitted := range []string{"retainedUnknown", "earlierHistory", "childSessions"} {
		if _, exists := dataKeys[omitted]; exists {
			t.Fatalf("%s should be absent from WebSocket frame", omitted)
		}
	}
	if tc.ExpectDiagnosticsPartial {
		if decoded.Diagnostics == nil || !decoded.Diagnostics.Partial {
			t.Fatalf("frame diagnostics = %+v, want partial=true", decoded.Diagnostics)
		}
	} else if decoded.Diagnostics != nil && decoded.Diagnostics.Partial {
		t.Fatalf("frame diagnostics = %+v, want partial=false (or omitted)", decoded.Diagnostics)
	}
	var gotChildCount int
	if rawCount, ok := dataKeys["childSessionCount"]; !ok {
		t.Fatalf("childSessionCount missing from WebSocket frame")
	} else if err := json.Unmarshal(rawCount, &gotChildCount); err != nil {
		t.Fatalf("unmarshal childSessionCount: %v", err)
	}
	if gotChildCount != expectedChildCount {
		t.Fatalf("frame childSessionCount = %d, want %d", gotChildCount, expectedChildCount)
	}

	// Verify GET /api/v1/sessions/{id} still returns full retainedUnknown and earlierHistory turns.
	if len(httpRead.RetainedUnknown) != tc.RetainedCount {
		t.Fatalf("HTTP retainedUnknown len = %d, want %d", len(httpRead.RetainedUnknown), tc.RetainedCount)
	}
	if len(httpRead.EarlierHistory) != len(tc.EarlierSections) {
		t.Fatalf("HTTP earlierHistory len = %d, want %d", len(httpRead.EarlierHistory), len(tc.EarlierSections))
	}
	for i, wantSec := range tc.EarlierSections {
		if len(httpRead.EarlierHistory[i].Turns) != wantSec.TurnCount {
			t.Fatalf("HTTP earlierHistory[%d].turns len = %d, want %d", i, len(httpRead.EarlierHistory[i].Turns), wantSec.TurnCount)
		}
	}

	// Verify oversize warning logging (members and sizes, never values/ids).
	if tc.ExpectOversizeWarning {
		logText := logBuf.String()
		if tc.CanaryValue != "" && strings.Contains(logText, tc.CanaryValue) {
			t.Fatalf("oversize warning leaked canary value in log: %s", logText)
		}
		if strings.Contains(logText, tc.SessionID) {
			t.Fatalf("oversize warning leaked session_id in log: %s", logText)
		}
		type oversizeWarningLog struct {
			Level           string         `json:"level"`
			Msg             string         `json:"msg"`
			FrameBytes      int            `json:"frame_bytes"`
			LimitBytes      int            `json:"limit_bytes"`
			DataMemberBytes map[string]int `json:"data_member_bytes"`
			Counts          map[string]int `json:"counts"`
		}
		var foundWarning *oversizeWarningLog
		for _, line := range strings.Split(strings.TrimSpace(logText), "\n") {
			if line == "" {
				continue
			}
			var entry oversizeWarningLog
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("unmarshal log line %q: %v", line, err)
			}
			if entry.Msg == "ws: session_detail frame exceeds browser limit" {
				foundWarning = &entry
				break
			}
		}
		if foundWarning == nil {
			t.Fatalf("expected oversize warning log, got:\n%s", logText)
		}
		if foundWarning.Level != "WARN" {
			t.Fatalf("warning level = %q, want WARN", foundWarning.Level)
		}
		if foundWarning.FrameBytes != len(frameBytes) {
			t.Fatalf("warning frame_bytes = %d, want %d", foundWarning.FrameBytes, len(frameBytes))
		}
		if foundWarning.LimitBytes != defaults.WebSocketFrameCapBytes {
			t.Fatalf("warning limit_bytes = %d, want %d", foundWarning.LimitBytes, defaults.WebSocketFrameCapBytes)
		}
		if len(foundWarning.DataMemberBytes) != len(dataKeys) {
			t.Fatalf("data_member_bytes has %d keys, want %d matching top-level frame members", len(foundWarning.DataMemberBytes), len(dataKeys))
		}
		for k, rawVal := range dataKeys {
			gotBytes, ok := foundWarning.DataMemberBytes[k]
			if !ok {
				t.Fatalf("data_member_bytes missing top-level member %q", k)
			}
			if gotBytes != len(rawVal) {
				t.Fatalf("data_member_bytes[%q] = %d, want %d", k, gotBytes, len(rawVal))
			}
		}
		if projectBytes := foundWarning.DataMemberBytes["project"]; projectBytes <= defaults.WebSocketFrameCapBytes {
			t.Fatalf("data_member_bytes.project = %d, want > %d", projectBytes, defaults.WebSocketFrameCapBytes)
		}
		wantCounts := map[string]int{
			"turns":             0,
			"earlierHistory":    0,
			"childSessions":     0,
			"relationships":     0,
			"nativeMetadata":    0,
			"retainedUnknown":   0,
			"childSessionCount": expectedChildCount,
		}
		if len(foundWarning.Counts) != len(wantCounts) {
			t.Fatalf("counts = %+v, want %+v", foundWarning.Counts, wantCounts)
		}
		for k, wantVal := range wantCounts {
			if gotVal, ok := foundWarning.Counts[k]; !ok || gotVal != wantVal {
				t.Fatalf("counts[%q] = %d (present=%t), want %d", k, gotVal, ok, wantVal)
			}
		}
	}
}

func buildFrameBoundsV2(t *testing.T, sid schema.SessionID, tc sessionDetailFrameBoundsCase) (indexformat.V2, map[schema.SourceEntryRef][]byte) {
	t.Helper()

	userText := "inspect the session"
	assistantText := "done"
	mainEntries := []schema.SessionEntry{
		{
			SessionID:      sid,
			EntryIndex:     0,
			Harness:        defaults.HarnessClaudeCode,
			EntryType:      ingest.EntryTypeText,
			Role:           ingest.RoleUser,
			ContentPreview: &userText,
			SourceEntryRef: "main_u0",
		},
		{
			SessionID:      sid,
			EntryIndex:     1,
			Harness:        defaults.HarnessClaudeCode,
			EntryType:      ingest.EntryTypeText,
			Role:           ingest.RoleAssistant,
			ContentPreview: &assistantText,
			SourceEntryRef: "main_a1",
		},
	}
	blobs := map[schema.SourceEntryRef][]byte{
		"main_u0": []byte(userText),
		"main_a1": []byte(assistantText),
	}

	if tc.RetainedCount > 0 {
		pad := strings.Repeat("r", tc.RetainedPayloadBytes)
		type retainedPayload struct {
			Idx  int    `json:"idx"`
			Blob string `json:"blob"`
		}
		for i := 0; i < tc.RetainedCount; i++ {
			payload, err := json.Marshal(retainedPayload{Idx: i, Blob: pad})
			if err != nil {
				t.Fatalf("marshal retained payload: %v", err)
			}
			rec, err := ingest.NewRetainedUnknown(
				schema.HarnessClaudeCode,
				"record",
				fmt.Sprintf("custom_unknown_%d", i%5),
				ingest.UnknownSourcePosition{
					Line:        i + 10,
					JSONPointer: fmt.Sprintf("/%d", i),
					Public: &ingest.UnknownPublicPosition{
						SourceRef:   "source-0",
						RecordIndex: int64(i + 10),
						Position:    int64(i + 10),
					},
				},
				payload,
			)
			if err != nil {
				t.Fatalf("NewRetainedUnknown(%d): %v", i, err)
			}
			entry, err := ingest.RetainedUnknownEntry(sid, len(mainEntries), rec)
			if err != nil {
				t.Fatalf("RetainedUnknownEntry(%d): %v", i, err)
			}
			ref := schema.SourceEntryRef(fmt.Sprintf("unknown_%d", i))
			entry.SourceEntryRef = ref
			mainEntries = append(mainEntries, entry)
		}
	}

	var earlier []indexformat.EarlierPartition
	for sIdx, sec := range tc.EarlierSections {
		secEntries := make([]schema.SessionEntry, 0, sec.TurnCount)
		for tIdx := 0; tIdx < sec.TurnCount; tIdx++ {
			body := fmt.Sprintf("earlier section %d turn %d", sIdx, tIdx)
			ref := schema.SourceEntryRef(fmt.Sprintf("earlier_%d_%d", sIdx, tIdx))
			role := ingest.RoleUser
			if sec.IncludeNativeMetadata && tIdx == 0 {
				role = ingest.RoleSystem
			}
			secEntries = append(secEntries, schema.SessionEntry{
				SessionID:      sid,
				EntryIndex:     tIdx,
				Harness:        defaults.HarnessClaudeCode,
				EntryType:      ingest.EntryTypeText,
				Role:           role,
				ContentPreview: &body,
				SourceEntryRef: ref,
			})
			blobs[ref] = []byte(body)
		}
		var secNative []schema.NativeMetadataRecord
		if sec.IncludeNativeMetadata {
			turn0 := 0
			secNative = []schema.NativeMetadataRecord{{
				ID:         fmt.Sprintf("sec-meta-%d", sIdx),
				Kind:       schema.NativeMetadataClaudeCodeCompactionDetails,
				Source:     schema.NativeSourceRef{EntryRef: schema.SourceEntryRef(fmt.Sprintf("earlier_%d_0", sIdx)), SourceType: schema.NativeSourceClaudeCodeCompaction},
				Attachment: &schema.NativeAttachmentRef{TurnIndex: &turn0},
				Data:       json.RawMessage(`{"trigger":"auto"}`),
			}}
		}
		earlier = append(earlier, indexformat.EarlierPartition{
			State:   schema.EarlierHistoryState(sec.State),
			Content: indexformat.Partition{Entries: secEntries, NativeMetadata: secNative},
		})
	}

	contentRecords := make([]indexformat.ContentRecord, 0, len(blobs))
	for ref := range blobs {
		contentRecords = append(contentRecords, indexformat.ContentRecord{Ref: ref})
	}

	inputCount := int64(1)
	var diag schema.DiagnosticsInfo
	if tc.RetainedCount > 0 {
		partial := true
		diag.Partial = &partial
	}
	generation := indexformat.Generation{
		ID:           "g-frame-bounds",
		Completeness: indexformat.GenerationCompletenessComplete,
		Metadata: schema.UnifiedMetadata{
			SchemaVersion: ingest.CurrentSchemaVersion,
			SessionID:     sid,
			ModelHarness:  defaults.HarnessClaudeCode,
			Stats:         schema.SessionStats{TurnCount: 2, InputSubmissionCount: &inputCount},
			Purpose:       schema.SessionPurposeInteraction,
			Diagnostics:   diag,
		},
		Main: indexformat.Partition{
			Entries: mainEntries,
		},
		Earlier:              earlier,
		Content:              contentRecords,
		SourceEvidenceDigest: strings.Repeat("c", 64),
		TitleRefs:            []schema.SourceEntryRef{"main_u0"},
	}
	return indexformat.V2{Generation: generation}, blobs
}
