package api_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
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
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/session_detail_progressive_open.yaml
var sessionDetailProgressiveOpenYAML []byte

//go:embed testdata/session_detail_progressive_open.manifest.yaml
var sessionDetailProgressiveOpenManifestYAML []byte

type sessionDetailProgressiveOpenManifest struct {
	RequiredNames []string `yaml:"requiredNames"`
}

type sessionDetailProgressiveOpenFixture struct {
	Cases []sessionDetailProgressiveOpenCase `yaml:"cases"`
}

type sessionDetailProgressiveOpenEarlierSection struct {
	State     string `yaml:"state"`
	TurnCount int    `yaml:"turn_count"`
}

type sessionDetailProgressiveOpenCase struct {
	Name                         string                                       `yaml:"name"`
	SessionID                    string                                       `yaml:"session_id"`
	Harness                      string                                       `yaml:"harness"`
	RetainedCount                int                                          `yaml:"retained_count"`
	RetainedPayloadBytes         int                                          `yaml:"retained_payload_bytes"`
	ChildSessionCount            int                                          `yaml:"child_session_count"`
	IncludeSessionNativeMetadata bool                                         `yaml:"include_session_native_metadata"`
	EarlierSections              []sessionDetailProgressiveOpenEarlierSection `yaml:"earlier_sections"`
	MaxWSFrameBytes              int                                          `yaml:"max_ws_frame_bytes"`
	ExpectDiagnosticsPartial     bool                                         `yaml:"expect_diagnostics_partial"`
	ExpectChildrenPage1          int                                          `yaml:"expect_children_page_1"`
	ExpectChildrenPage2          int                                          `yaml:"expect_children_page_2"`
}

func loadSessionDetailProgressiveOpenFixture(t *testing.T) []sessionDetailProgressiveOpenCase {
	t.Helper()
	var manifest sessionDetailProgressiveOpenManifest
	if err := yaml.Unmarshal(sessionDetailProgressiveOpenManifestYAML, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	var fixture sessionDetailProgressiveOpenFixture
	if err := yaml.Unmarshal(sessionDetailProgressiveOpenYAML, &fixture); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		present[tc.Name] = true
	}
	for _, req := range manifest.RequiredNames {
		if !present[req] {
			t.Fatalf("fixture missing required case %q", req)
		}
	}
	return fixture.Cases
}

func TestSessionDetailProgressiveOpen(t *testing.T) {
	cases := loadSessionDetailProgressiveOpenFixture(t)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			runSessionDetailProgressiveOpenCase(t, tc)
		})
	}
}

func runSessionDetailProgressiveOpenCase(t *testing.T, tc sessionDetailProgressiveOpenCase) {
	t.Helper()

	root := t.TempDir()
	dbPath := root + "/peasant.db"
	managedBase := root + "/managed"
	storeOpts, err := store.ManagedGenerationOptions(managedBase)
	if err != nil {
		t.Fatalf("ManagedGenerationOptions: %v", err)
	}
	db, err := store.Open(dbPath, storeOpts...)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	sid, err := schema.NewSessionID(tc.SessionID)
	if err != nil {
		t.Fatalf("NewSessionID: %v", err)
	}
	harness := schema.Harness(tc.Harness)
	if !slices.Contains(schema.Harnesses(), harness) {
		t.Fatalf("invalid harness %q", tc.Harness)
	}

	parentTitle := "Progressive open session " + tc.Name
	parentEntry := makeStoreEntry(t, tc.SessionID, hash1, "github.com-test",
		harness, day1Ms, 1000, 500, "project-progressive", 2, 1, 60000)
	entriesToInsert := []ingest.StoreEntry{parentEntry}
	childIDs := make([]string, 0, tc.ChildSessionCount)
	for i := 0; i < tc.ChildSessionCount; i++ {
		childID := fmt.Sprintf("99999999-9999-4999-9%03x-%012d", i/4096, i+1)
		childIDs = append(childIDs, childID)
		childEntry := makeStoreEntry(t, childID, hash1, "github.com-test",
			harness, day1Ms+int64(i+1)*1000, 100, 50, "project-progressive", 4, 2, 15000)
		parent := sid
		childEntry.Metadata.ParentUUID = &parent
		childEntry.SchedulingParentID = &parent
		childEntry.SchedulingParentResolved = true
		entriesToInsert = append(entriesToInsert, childEntry)
	}
	if err := db.InsertSessions(ctx, entriesToInsert); err != nil {
		t.Fatalf("InsertSessions: %v", err)
	}
	if err := db.SaveMetrics(ctx, &ingest.SessionMetrics{
		SessionID:      sid,
		QualityMetrics: schema.QualityMetrics{TitleGenerated: &parentTitle},
	}); err != nil {
		t.Fatalf("SaveMetrics parent: %v", err)
	}
	for i, childID := range childIDs {
		childTitle := fmt.Sprintf("Subagent task %02d", i+1)
		if err := db.SaveMetrics(ctx, &ingest.SessionMetrics{
			SessionID:      schema.SessionID(childID),
			QualityMetrics: schema.QualityMetrics{TitleGenerated: &childTitle},
		}); err != nil {
			t.Fatalf("SaveMetrics child %d: %v", i, err)
		}
	}

	v2, blobs := buildProgressiveOpenV2(t, sid, harness, tc)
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

	prov := api.NewStoreDataProvider(db, sessionvisibility.Browsing(), managedBase)
	hub := api.NewHub(prov)
	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()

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
	if err := srv.Listen(srvCtx); err != nil {
		t.Fatalf("srv.Listen: %v", err)
	}
	go func() { _ = srv.Serve(srvCtx) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	addr := srv.Addr().String()

	// 1. Real WebSocket subscribe for TopicSessionDetail.
	conn, _, err := websocket.Dial(srvCtx, "ws://"+addr+defaults.RouteWS.String(), nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	conn.SetReadLimit(int64(defaults.WebSocketFrameCapBytes))

	if _, _, err := conn.Read(srvCtx); err != nil {
		t.Fatalf("websocket.Read (connected): %v", err)
	}
	subMsg := api.ClientMessage{
		Type:     api.MsgSubscribe,
		Channels: []api.ChannelSubscription{{Topic: api.TopicSessionDetail, ID: tc.SessionID}},
	}
	if err := conn.Write(srvCtx, websocket.MessageText, mustMarshalJSON(subMsg)); err != nil {
		t.Fatalf("websocket.Write: %v", err)
	}
	_, frameBytes, err := conn.Read(srvCtx)
	if err != nil {
		t.Fatalf("websocket.Read (session_detail): %v", err)
	}

	t.Logf("case=%s opening_ws_frame_bytes=%d max_ws_frame_bytes=%d retained_count=%d child_count=%d",
		tc.Name, len(frameBytes), tc.MaxWSFrameBytes, tc.RetainedCount, tc.ChildSessionCount)

	if len(frameBytes) >= tc.MaxWSFrameBytes {
		t.Fatalf("opening WS frame = %d bytes, want < %d bytes", len(frameBytes), tc.MaxWSFrameBytes)
	}

	var frame struct {
		Type    api.MessageType `json:"type"`
		Data    json.RawMessage `json:"data"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(frameBytes, &frame); err != nil {
		t.Fatalf("unmarshal frame: %v", err)
	}
	if frame.Type != api.MsgSessionDetail {
		t.Fatalf("frame type = %q (message=%q), want %q", frame.Type, frame.Message, api.MsgSessionDetail)
	}
	var dataKeys map[string]json.RawMessage
	if err := json.Unmarshal(frame.Data, &dataKeys); err != nil {
		t.Fatalf("unmarshal frame.Data keys: %v", err)
	}
	for _, omitted := range []string{"earlierHistory", "retainedUnknown", "childSessions"} {
		if _, exists := dataKeys[omitted]; exists {
			t.Fatalf("opening WS frame unexpectedly included %q", omitted)
		}
	}
	var gotChildCount int
	if err := json.Unmarshal(dataKeys["childSessionCount"], &gotChildCount); err != nil {
		t.Fatalf("unmarshal childSessionCount: %v", err)
	}
	if gotChildCount != tc.ChildSessionCount {
		t.Fatalf("childSessionCount = %d, want %d", gotChildCount, tc.ChildSessionCount)
	}
	decodedWS, err := schema.DecodeSessionDetailPayloadRaw(frame.Data)
	if err != nil {
		t.Fatalf("opening WS frame failed schema validation: %v", err)
	}
	if len(decodedWS.Turns) != 0 {
		t.Fatalf("opening WS frame turns = %d, want 0", len(decodedWS.Turns))
	}
	if tc.ExpectDiagnosticsPartial && (decodedWS.Diagnostics == nil || !decodedWS.Diagnostics.Partial) {
		t.Fatalf("opening WS frame diagnostics = %+v, want partial=true", decodedWS.Diagnostics)
	}
	if tc.IncludeSessionNativeMetadata && len(decodedWS.NativeMetadata) != 1 {
		t.Fatalf("opening WS frame nativeMetadata = %d, want 1 session-level record", len(decodedWS.NativeMetadata))
	}

	// 2. Paged child sessions endpoint.
	childrenPath, err := route.LocalListSessionChildrenPath(tc.SessionID)
	if err != nil {
		t.Fatalf("LocalListSessionChildrenPath: %v", err)
	}
	page1 := fetchChildSessionsPage(t, "http://"+addr+childrenPath+"?page=1&perPage=25")
	if len(page1.Items) != tc.ExpectChildrenPage1 || page1.Total != tc.ChildSessionCount {
		t.Fatalf("children page 1: items=%d total=%d, want items=%d total=%d",
			len(page1.Items), page1.Total, tc.ExpectChildrenPage1, tc.ChildSessionCount)
	}
	if tc.ExpectChildrenPage2 > 0 {
		if !page1.HasMore {
			t.Fatalf("children page 1 hasMore = false, want true")
		}
		page2 := fetchChildSessionsPage(t, "http://"+addr+childrenPath+"?page=2&perPage=25")
		if len(page2.Items) != tc.ExpectChildrenPage2 || page2.HasMore {
			t.Fatalf("children page 2: items=%d hasMore=%v, want items=%d hasMore=false",
				len(page2.Items), page2.HasMore, tc.ExpectChildrenPage2)
		}
	}

	// 3. Lossless GET /api/v1/sessions/{id} preserves all turns, earlierHistory, retainedUnknown, childSessions, and nativeMetadata.
	detailPath, err := route.LocalGetSessionPath(tc.SessionID)
	if err != nil {
		t.Fatalf("LocalGetSessionPath: %v", err)
	}
	httpBody := fetchHTTPBody(t, "http://"+addr+detailPath)
	t.Logf("case=%s lossless_http_detail_bytes=%d", tc.Name, len(httpBody))
	var httpDetail schema.SessionDetailReadPayload
	if err := json.Unmarshal(httpBody, &httpDetail); err != nil {
		t.Fatalf("unmarshal lossless detail: %v", err)
	}
	if err := httpDetail.Validate(); err != nil {
		t.Fatalf("lossless detail validation failed: %v", err)
	}
	if len(httpDetail.RetainedUnknown) != tc.RetainedCount {
		t.Fatalf("lossless detail retainedUnknown = %d, want %d", len(httpDetail.RetainedUnknown), tc.RetainedCount)
	}
	if tc.RetainedCount > 0 {
		type retainedPayload struct {
			Idx  int    `json:"idx"`
			Blob string `json:"blob"`
		}
		wantRetained0, err := json.Marshal(retainedPayload{Idx: 0, Blob: strings.Repeat("x", tc.RetainedPayloadBytes)})
		if err != nil {
			t.Fatalf("marshal expected retainedUnknown[0] payload: %v", err)
		}
		if httpDetail.RetainedUnknown[0].Payload != string(wantRetained0) {
			t.Fatalf("lossless detail retainedUnknown[0].payload mismatch: got %d bytes, want %d bytes",
				len(httpDetail.RetainedUnknown[0].Payload), len(wantRetained0))
		}
	}
	if len(httpDetail.ChildSessions) != tc.ChildSessionCount {
		t.Fatalf("lossless detail childSessions = %d, want %d", len(httpDetail.ChildSessions), tc.ChildSessionCount)
	}
	gotChildIDs := make(map[string]bool, len(httpDetail.ChildSessions))
	for _, ref := range httpDetail.ChildSessions {
		gotChildIDs[ref.ID] = true
	}
	for _, wantID := range childIDs {
		if !gotChildIDs[wantID] {
			t.Fatalf("lossless detail childSessions missing child %q", wantID)
		}
	}
	if len(httpDetail.EarlierHistory) != len(tc.EarlierSections) {
		t.Fatalf("lossless detail earlierHistory = %d, want %d", len(httpDetail.EarlierHistory), len(tc.EarlierSections))
	}
	for i, sec := range tc.EarlierSections {
		if len(httpDetail.EarlierHistory[i].Turns) != sec.TurnCount {
			t.Fatalf("lossless detail earlierHistory[%d].turns = %d, want %d", i, len(httpDetail.EarlierHistory[i].Turns), sec.TurnCount)
		}
	}
	if tc.IncludeSessionNativeMetadata && len(httpDetail.NativeMetadata) != 1 {
		t.Fatalf("lossless detail nativeMetadata = %d, want 1", len(httpDetail.NativeMetadata))
	}

	if len(httpDetail.Turns) != 2 {
		t.Fatalf("lossless detail turns = %d, want 2", len(httpDetail.Turns))
	}
	if httpDetail.Turns[0].Content != progressiveOpenUserText {
		t.Fatalf("lossless detail turns[0].content = %q, want %q", httpDetail.Turns[0].Content, progressiveOpenUserText)
	}
	if httpDetail.Turns[1].Content != progressiveOpenAssistantText {
		t.Fatalf("lossless detail turns[1].content = %q, want %q", httpDetail.Turns[1].Content, progressiveOpenAssistantText)
	}

	// 4. Progressive v=2 outline + segment 0 endpoints succeed on the same session.
	outlinePath, err := route.LocalGetSessionTranscriptOutlinePath(tc.SessionID)
	if err != nil {
		t.Fatalf("LocalGetSessionTranscriptOutlinePath: %v", err)
	}
	outlineBody := fetchHTTPBody(t, "http://"+addr+outlinePath)
	var outline schema.TranscriptPageOutline
	if err := json.Unmarshal(outlineBody, &outline); err != nil {
		t.Fatalf("unmarshal transcript outline: %v", err)
	}
	if err := outline.Validate(); err != nil {
		t.Fatalf("transcript outline validation failed: %v", err)
	}

	if harness != schema.HarnessPi {
		seg0Path, err := route.LocalGetSessionTranscriptSegmentPath(tc.SessionID, 0)
		if err != nil {
			t.Fatalf("LocalGetSessionTranscriptSegmentPath: %v", err)
		}
		seg0Body := fetchHTTPBody(t, "http://"+addr+seg0Path+"?v=2&partition=main")
		var seg0 schema.PositionedSegment
		if err := json.Unmarshal(seg0Body, &seg0); err != nil {
			t.Fatalf("unmarshal segment 0: %v", err)
		}
		if len(seg0.Rows) == 0 {
			t.Fatalf("positioned segment 0 returned 0 rows, want >= 1")
		}
	}
}

func fetchHTTPBody(t *testing.T, url string) []byte {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s body: %v", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200: %s", url, resp.StatusCode, string(body))
	}
	return body
}

func fetchChildSessionsPage(t *testing.T, url string) schema.ChildSessionPage {
	t.Helper()
	body := fetchHTTPBody(t, url)
	var page schema.ChildSessionPage
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("unmarshal child session page from %s: %v", url, err)
	}
	if err := page.Validate(); err != nil {
		t.Fatalf("child session page validation failed: %v", err)
	}
	return page
}

func piMessageExtra(t *testing.T, sid schema.SessionID, harness schema.Harness, key string, isAssistant bool) *string {
	t.Helper()
	if harness != schema.HarnessPi {
		return nil
	}
	pe := ingest.PiExtra{
		Kind:      ingest.PiExtraState,
		Harness:   schema.HarnessPi,
		SourceRef: ingest.PiPublicRef(string(sid), "entry", key),
	}
	if isAssistant {
		pe.Kind = ingest.PiExtraUsage
		pe.Usage = &schema.UsageDetail{
			OwnerID:        schema.UsageOwnerID(pe.SourceRef),
			SourceEntryRef: schema.SourceEntryRef(pe.SourceRef),
			Scope:          schema.UsageScopeAssistant,
			Completeness:   schema.UsageUnknown,
		}
	}
	extra, err := ingest.EncodePiExtra(pe)
	if err != nil {
		t.Fatalf("EncodePiExtra(%s): %v", key, err)
	}
	return extra
}

const (
	progressiveOpenUserText      = "open the large session progressively"
	progressiveOpenAssistantText = "ready"
)

func buildProgressiveOpenV2(t *testing.T, sid schema.SessionID, harness schema.Harness, tc sessionDetailProgressiveOpenCase) (indexformat.V2, map[schema.SourceEntryRef][]byte) {
	t.Helper()
	userText := progressiveOpenUserText
	assistantText := progressiveOpenAssistantText
	mainEntries := []schema.SessionEntry{
		{
			SessionID:      sid,
			EntryIndex:     0,
			Harness:        harness,
			EntryType:      ingest.EntryTypeText,
			Role:           ingest.RoleUser,
			ContentPreview: &userText,
			SourceEntryRef: "main_u0",
			Extra:          piMessageExtra(t, sid, harness, "main_u0", false),
		},
		{
			SessionID:      sid,
			EntryIndex:     1,
			Harness:        harness,
			EntryType:      ingest.EntryTypeText,
			Role:           ingest.RoleAssistant,
			ContentPreview: &assistantText,
			SourceEntryRef: "main_a1",
			Extra:          piMessageExtra(t, sid, harness, "main_a1", true),
		},
	}
	blobs := map[schema.SourceEntryRef][]byte{
		"main_u0": []byte(userText),
		"main_a1": []byte(assistantText),
	}

	if tc.RetainedCount > 0 {
		pad := strings.Repeat("x", tc.RetainedPayloadBytes)
		type retainedPayload struct {
			Idx  int    `json:"idx"`
			Blob string `json:"blob"`
		}
		for i := 0; i < tc.RetainedCount; i++ {
			payload, err := json.Marshal(retainedPayload{Idx: i, Blob: pad})
			if err != nil {
				t.Fatalf("marshal retained payload: %v", err)
			}
			pos := ingest.UnknownSourcePosition{
				Line:        i + 10,
				JSONPointer: fmt.Sprintf("/%d", i),
				Public: &ingest.UnknownPublicPosition{
					SourceRef:   "source-0",
					RecordIndex: int64(i + 10),
					Position:    int64(i + 10),
				},
			}
			var piSourceRef string
			if harness == schema.HarnessPi {
				piSourceRef = ingest.PiPublicRef(string(sid), "entry", fmt.Sprintf("unknown_%d", i))
				pos.SourceEntryRef = schema.SourceEntryRef(piSourceRef)
			}
			rec, err := ingest.NewRetainedUnknown(
				harness,
				"record",
				fmt.Sprintf("custom_unknown_%d", i%5),
				pos,
				payload,
			)
			if err != nil {
				t.Fatalf("NewRetainedUnknown(%d): %v", i, err)
			}
			var entry schema.SessionEntry
			if harness == schema.HarnessPi {
				piUnknownExtra, err := ingest.EncodePiExtra(ingest.PiExtra{
					Kind:            ingest.PiExtraCarrier,
					Harness:         schema.HarnessPi,
					SourceRef:       piSourceRef,
					RetainedUnknown: []ingest.RetainedUnknown{rec},
				})
				if err != nil {
					t.Fatalf("EncodePiExtra retained(%d): %v", i, err)
				}
				entry = schema.SessionEntry{
					SessionID:  sid,
					EntryIndex: len(mainEntries),
					Harness:    harness,
					Role:       ingest.RoleSystem,
					EntryType:  ingest.EntryTypeSystem,
					Extra:      piUnknownExtra,
				}
			} else {
				entry, err = ingest.RetainedUnknownEntry(sid, len(mainEntries), rec)
				if err != nil {
					t.Fatalf("RetainedUnknownEntry(%d): %v", i, err)
				}
			}
			entry.SourceEntryRef = schema.SourceEntryRef(fmt.Sprintf("unknown_%d", i))
			mainEntries = append(mainEntries, entry)
		}
	}

	var mainNative []schema.NativeMetadataRecord
	if tc.IncludeSessionNativeMetadata {
		mainNative = []schema.NativeMetadataRecord{{
			ID:         "session-native-0",
			Kind:       schema.NativeMetadataPiCustomData,
			Source:     schema.NativeSourceRef{EntryRef: "main_u0", SourceType: schema.NativeSourcePiCustom},
			CustomType: "session-meta",
			Data:       json.RawMessage(`{"kept":true}`),
		}}
	}

	var earlier []indexformat.EarlierPartition
	for sIdx, sec := range tc.EarlierSections {
		secEntries := make([]schema.SessionEntry, 0, sec.TurnCount)
		for tIdx := 0; tIdx < sec.TurnCount; tIdx++ {
			body := fmt.Sprintf("earlier section %d turn %d", sIdx, tIdx)
			ref := schema.SourceEntryRef(fmt.Sprintf("earlier_%d_%d", sIdx, tIdx))
			secEntries = append(secEntries, schema.SessionEntry{
				SessionID:      sid,
				EntryIndex:     tIdx,
				Harness:        harness,
				EntryType:      ingest.EntryTypeText,
				Role:           ingest.RoleUser,
				ContentPreview: &body,
				SourceEntryRef: ref,
				Extra:          piMessageExtra(t, sid, harness, string(ref), false),
			})
			blobs[ref] = []byte(body)
		}
		earlier = append(earlier, indexformat.EarlierPartition{
			State:   schema.EarlierHistoryState(sec.State),
			Content: indexformat.Partition{Entries: secEntries},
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
		ID:           "g-progressive-open",
		Completeness: indexformat.GenerationCompletenessComplete,
		Metadata: schema.UnifiedMetadata{
			SchemaVersion: ingest.CurrentSchemaVersion,
			SessionID:     sid,
			ModelHarness:  harness,
			Stats:         schema.SessionStats{TurnCount: 2, InputSubmissionCount: &inputCount},
			Purpose:       schema.SessionPurposeInteraction,
			Diagnostics:   diag,
		},
		Main: indexformat.Partition{
			Entries:        mainEntries,
			NativeMetadata: mainNative,
		},
		Earlier:              earlier,
		Content:              contentRecords,
		SourceEvidenceDigest: strings.Repeat("d", 64),
		TitleRefs:            []schema.SourceEntryRef{"main_u0"},
	}
	return indexformat.V2{Generation: generation}, blobs
}
