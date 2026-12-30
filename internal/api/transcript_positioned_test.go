package api_test

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/transcript_positioned.yaml
var transcriptPositionedYAML []byte

type transcriptPositionedFixture struct {
	RequiredNames []string                   `yaml:"required_names"`
	Cases         []transcriptPositionedCase `yaml:"cases"`
}

type testStorageMode string

const (
	testStorageModeV1 testStorageMode = "v1"
	testStorageModeV2 testStorageMode = "v2"
)

// linkedEntry is a recorded entry a link or a search result names, and the row
// it is drawn in. A nil Position means no row of the transcript holds it.
type linkedEntry struct {
	Name     string `yaml:"name"`
	Entry    int    `yaml:"entry"`
	Position *int   `yaml:"position"`
}

type transcriptPositionedCase struct {
	Name               string          `yaml:"name"`
	Harness            string          `yaml:"harness"`
	Mode               testStorageMode `yaml:"mode"`
	EarlierState       string          `yaml:"earlier_state"`
	EarlierTurns       int             `yaml:"earlier_turns"`
	TurnCount          int             `yaml:"turn_count"`
	ChildCount         int             `yaml:"child_count"`
	DiagnosticsPartial bool            `yaml:"diagnostics_partial"`
	ThinkingRow        bool            `yaml:"thinking_row"`
	LinkedEntries      []linkedEntry   `yaml:"linked_entries"`
	CompactionAt       int             `yaml:"compaction_at"`
	OutlineLimit       int             `yaml:"outline_limit"`
	LargeTurnBytes     int             `yaml:"large_turn_bytes"`
	FoldedToolPattern  bool            `yaml:"folded_tool_pattern"`
	// ReplyThinkingPattern seeds a reply whose thinking child is served as its
	// own turn inside the entry span of the reply that owns the later tool call.
	ReplyThinkingPattern bool `yaml:"reply_thinking_pattern"`
}

func TestTranscriptPositionedHTTP(t *testing.T) {
	var fixture transcriptPositionedFixture
	if err := yaml.Unmarshal(transcriptPositionedYAML, &fixture); err != nil {
		t.Fatalf("decode transcript_positioned.yaml: %v", err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, c := range fixture.Cases {
		present[c.Name] = true
	}
	for _, req := range fixture.RequiredNames {
		if !present[req] {
			t.Fatalf("required fixture case %q missing from transcript_positioned.yaml", req)
		}
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "analytics.db")
			s, err := store.Open(dbPath)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer func() { _ = s.Close() }()

			sid := ingest.SessionID("99d59925-36bc-424c-a789-8be54d9702ba")
			seedAPITestSession(t, dbPath, sid, tc)

			srv := api.NewServer(api.ServerConfig{
				Port:     0,
				Provider: api.NewStoreDataProvider(s, sessionvisibility.Browsing()),
				Store:    s,
			})
			if err := srv.Listen(ctx); err != nil {
				t.Fatalf("server listen: %v", err)
			}
			go func() { _ = srv.Serve(ctx) }()
			defer func() { _ = srv.Shutdown(context.Background()) }()

			baseURL := "http://" + srv.Addr().String()
			getJSON := func(path string, wantStatus int) []byte {
				t.Helper()
				resp, err := http.Get(baseURL + path)
				if err != nil {
					t.Fatalf("GET %s: %v", path, err)
				}
				defer func() { _ = resp.Body.Close() }()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("read %s: %v", path, err)
				}
				if resp.StatusCode != wantStatus {
					t.Fatalf("GET %s status = %d, want %d; body=%s", path, resp.StatusCode, wantStatus, string(body))
				}
				return body
			}

			segmentsPath, _ := schemaroute.LocalGetSessionTranscriptSegmentsPath(string(sid))
			windowPath, _ := schemaroute.LocalGetSessionTranscriptWindowPath(string(sid))
			outlinePath, _ := schemaroute.LocalGetSessionTranscriptOutlinePath(string(sid))
			childrenPath, _ := schemaroute.LocalListSessionChildrenPath(string(sid))
			seg0Path, _ := schemaroute.LocalGetSessionTranscriptSegmentPath(string(sid), 0)

			switch tc.Name {
			case "header_outline_and_directory_open_zero_content_blobs":
				s.ResetBlobReadCount()
				header, err := s.ReadSessionDetailHeader(ctx, sid)
				if err != nil {
					t.Fatalf("ReadSessionDetailHeader: %v", err)
				}
				if header.Diagnostics == nil || !header.Diagnostics.Partial || header.RetainedUnknown != nil {
					t.Fatalf("header partial/retained = %+v / %v", header.Diagnostics, header.RetainedUnknown)
				}
				rawOutline := getJSON(fmt.Sprintf("%s?limit=%d", outlinePath, tc.OutlineLimit), http.StatusOK)
				var outline schema.TranscriptPageOutline
				if err := json.Unmarshal(rawOutline, &outline); err != nil {
					t.Fatalf("unmarshal outline: %v", err)
				}
				if err := outline.Validate(); err != nil {
					t.Fatalf("outline.Validate: %v", err)
				}
				if len(outline.Rows) != tc.OutlineLimit || !outline.HasMore {
					t.Fatalf("outline rows=%d hasMore=%t", len(outline.Rows), outline.HasMore)
				}
				rawDir := getJSON(segmentsPath+"?v=2", http.StatusOK)
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(rawDir, &dir); err != nil {
					t.Fatalf("unmarshal directory: %v", err)
				}
				if err := dir.Validate(); err != nil {
					t.Fatalf("dir.Validate: %v", err)
				}
				if got := s.BlobReadCount(); got != 0 {
					t.Fatalf("BlobReadCount = %d, want 0", got)
				}

			case "claude_compacted_session_opens_on_pre_compaction_first_turn":
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2", http.StatusOK), &dir); err != nil {
					t.Fatalf("unmarshal dir: %v", err)
				}
				if len(dir.History) != 0 {
					t.Fatalf("compacted session must omit directory.history, got %d", len(dir.History))
				}
				var win schema.PositionedWindow
				if err := json.Unmarshal(getJSON(windowPath+"?v=2", http.StatusOK), &win); err != nil {
					t.Fatalf("unmarshal window: %v", err)
				}
				if win.AnchorPosition != 0 || win.FirstPosition != 0 {
					t.Fatalf("compacted window anchor=%d first=%d, want 0/0 (pre-compaction turn 1)", win.AnchorPosition, win.FirstPosition)
				}
				var seg schema.PositionedSegment
				if err := json.Unmarshal(getJSON(seg0Path+"?v=2", http.StatusOK), &seg); err != nil {
					t.Fatalf("unmarshal seg 0: %v", err)
				}
				if err := seg.Validate(); err != nil {
					t.Fatalf("seg.Validate: %v", err)
				}
				if len(seg.Rows) <= tc.CompactionAt || seg.Rows[0].DisplayNumber != strconv.Itoa(1) || seg.Rows[tc.CompactionAt].DisplayNumber == "" {
					t.Fatalf("unexpected display numbers across compaction boundary")
				}

			case "codex_resumed_session_is_one_timeline_with_inline_resume_marker":
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2", http.StatusOK), &dir); err != nil {
					t.Fatalf("unmarshal dir: %v", err)
				}
				if len(dir.History) != 0 {
					t.Fatalf("Codex resumed session must omit directory.history, got %d", len(dir.History))
				}
				if dir.Context.TotalTurns != tc.EarlierTurns+tc.TurnCount {
					t.Fatalf("TotalTurns = %d, want %d", dir.Context.TotalTurns, tc.EarlierTurns+tc.TurnCount)
				}
				var win schema.PositionedWindow
				if err := json.Unmarshal(getJSON(windowPath+"?v=2", http.StatusOK), &win); err != nil {
					t.Fatalf("unmarshal window: %v", err)
				}
				if win.AnchorPosition != 0 {
					t.Fatalf("Codex resumed window anchor=%d, want 0 (pre-resume first user turn)", win.AnchorPosition)
				}
				var seg schema.PositionedSegment
				if err := json.Unmarshal(getJSON(seg0Path+"?v=2", http.StatusOK), &seg); err != nil {
					t.Fatalf("unmarshal seg 0: %v", err)
				}
				if seg.Rows[tc.EarlierTurns].ResumeBoundary != schema.EarlierHistoryUncertainMigrated {
					t.Fatalf("row[%d].ResumeBoundary = %q, want uncertain_migrated", tc.EarlierTurns, seg.Rows[tc.EarlierTurns].ResumeBoundary)
				}
				if seg.Rows[0].DisplayNumber != strconv.Itoa(1) {
					t.Fatalf("row[0].DisplayNumber = %q, want 1", seg.Rows[0].DisplayNumber)
				}

			case "opencode_fork_opens_at_fork_turn_with_history_partition_for_parent_prefix":
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2", http.StatusOK), &dir); err != nil {
					t.Fatalf("unmarshal dir: %v", err)
				}
				if dir.Context.TotalTurns != tc.TurnCount {
					t.Fatalf("main TotalTurns = %d, want %d (fork turns only)", dir.Context.TotalTurns, tc.TurnCount)
				}
				if len(dir.History) != 1 || dir.History[0].State != string(schema.EarlierHistoryUncertainUnresolved) || dir.History[0].TotalTurns != tc.EarlierTurns {
					t.Fatalf("directory.history = %+v, want 1 uncertain_unresolved section with %d turns", dir.History, tc.EarlierTurns)
				}
				var win schema.PositionedWindow
				if err := json.Unmarshal(getJSON(windowPath+"?v=2", http.StatusOK), &win); err != nil {
					t.Fatalf("unmarshal fork window: %v", err)
				}
				if err := win.Validate(); err != nil {
					t.Fatalf("fork window.Validate: %v", err)
				}
				if win.Partition.Kind != schema.TranscriptPartitionMain || win.AnchorPosition != 0 || win.FirstPosition != 0 {
					t.Fatalf("OpenCode fork window = %+v, want partition=main anchor=0 first=0 (fork turn)", win)
				}
				var histDir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2&partition=history&section=0", http.StatusOK), &histDir); err != nil {
					t.Fatalf("unmarshal history dir: %v", err)
				}
				if histDir.Partition.Kind != schema.TranscriptPartitionHistory || histDir.Context.TotalTurns != tc.EarlierTurns {
					t.Fatalf("history dir = %+v", histDir)
				}
				var histSeg schema.PositionedSegment
				if err := json.Unmarshal(getJSON(seg0Path+"?v=2&partition=history&section=0", http.StatusOK), &histSeg); err != nil {
					t.Fatalf("unmarshal history seg 0: %v", err)
				}
				if len(histSeg.Rows) != tc.EarlierTurns {
					t.Fatalf("history seg 0 rows = %d, want %d", len(histSeg.Rows), tc.EarlierTurns)
				}

			case "zero_blob_directory_cut_matches_segment_hydration_bytes":
				s.ResetBlobReadCount()
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2", http.StatusOK), &dir); err != nil {
					t.Fatalf("unmarshal dir: %v", err)
				}
				if s.BlobReadCount() != 0 {
					t.Fatalf("directory cut opened %d blobs, want 0", s.BlobReadCount())
				}
				if len(dir.Segments) < 2 {
					t.Fatalf("expected multi-segment cut, got %d segment(s)", len(dir.Segments))
				}
				for _, ref := range dir.Segments {
					segPath, _ := schemaroute.LocalGetSessionTranscriptSegmentPath(string(sid), ref.Index)
					var seg schema.PositionedSegment
					if err := json.Unmarshal(getJSON(segPath+"?v=2", http.StatusOK), &seg); err != nil {
						t.Fatalf("unmarshal seg %d: %v", ref.Index, err)
					}
					if err := schema.ValidatePositionedSegmentBoundaries(seg, ref); err != nil {
						t.Fatalf("ValidatePositionedSegmentBoundaries(%d): %v", ref.Index, err)
					}
				}

			case "paged_child_sessions_order_and_validation":
				var p1 schema.ChildSessionPage
				if err := json.Unmarshal(getJSON(childrenPath+"?page=1&perPage=25", http.StatusOK), &p1); err != nil {
					t.Fatalf("unmarshal p1: %v", err)
				}
				if len(p1.Items) != 25 || p1.Total != 60 || !p1.HasMore {
					t.Fatalf("p1 = %+v", p1)
				}
				var p2 schema.ChildSessionPage
				if err := json.Unmarshal(getJSON(childrenPath+"?page=2&perPage=25", http.StatusOK), &p2); err != nil {
					t.Fatalf("unmarshal p2: %v", err)
				}
				if len(p2.Items) != 25 || !p2.HasMore {
					t.Fatalf("p2 = %+v", p2)
				}
				var p3 schema.ChildSessionPage
				if err := json.Unmarshal(getJSON(childrenPath+"?page=3&perPage=25", http.StatusOK), &p3); err != nil {
					t.Fatalf("unmarshal p3: %v", err)
				}
				if len(p3.Items) != 10 || p3.HasMore {
					t.Fatalf("p3 = %+v", p3)
				}
				all := make([]schema.ChildSessionSummary, 0, 60)
				all = append(all, p1.Items...)
				all = append(all, p2.Items...)
				all = append(all, p3.Items...)
				if len(all) != 60 {
					t.Fatalf("combined pages = %d items, want 60", len(all))
				}
				for i, item := range all {
					wantID := schema.SessionID(fmt.Sprintf("agent-%06x", i+1))
					if item.ID != wantID {
						t.Fatalf("child item[%d].ID = %q, want %q (deterministic ascending order)", i, item.ID, wantID)
					}
					if i > 0 {
						prev := all[i-1]
						if item.StartTime.Before(prev.StartTime) || (item.StartTime.Equal(prev.StartTime) && item.ID <= prev.ID) {
							t.Fatalf("child order violated between [%d]=%s (%s) and [%d]=%s (%s)", i-1, prev.ID, prev.StartTime, i, item.ID, item.StartTime)
						}
					}
				}
				_ = getJSON(childrenPath+"?page=1&perPage=10", http.StatusBadRequest)

			case "session_scoped_representation_coherence_ignores_unrelated_writes":
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2", http.StatusOK), &dir); err != nil {
					t.Fatalf("unmarshal dir: %v", err)
				}
				repG1 := dir.Context.Representation

				// Advance global store_state.revision by inserting an unrelated session B.
				bumpUnrelatedSession(t, dbPath)

				// Fetching session A with representation=G1 MUST still return 200 OK.
				_ = getJSON(seg0Path+"?v=2&representation="+repG1, http.StatusOK)

				// Re-index session A to G2.
				updateSessionGeneration(t, dbPath, sid, "gen-test-002")

				// Fetching session A with stale representation=G1 MUST return 409 Conflict.
				_ = getJSON(seg0Path+"?v=2&representation="+repG1, http.StatusConflict)

			case "v1_endpoints_and_full_durable_read_remain_byte_compatible":
				var v1Dir schema.TranscriptSegmentDirectory
				if err := json.Unmarshal(getJSON(segmentsPath, http.StatusOK), &v1Dir); err != nil {
					t.Fatalf("unmarshal v1 dir: %v", err)
				}
				if err := v1Dir.Validate(); err != nil {
					t.Fatalf("v1 dir validate: %v", err)
				}
				var v1DirExplicit schema.TranscriptSegmentDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=1", http.StatusOK), &v1DirExplicit); err != nil {
					t.Fatalf("unmarshal v=1 dir: %v", err)
				}
				if v1DirExplicit.TotalTurns != v1Dir.TotalTurns {
					t.Fatalf("v=1 totalTurns=%d != omitted v totalTurns=%d", v1DirExplicit.TotalTurns, v1Dir.TotalTurns)
				}
				var v2Dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2", http.StatusOK), &v2Dir); err != nil {
					t.Fatalf("unmarshal v=2 dir: %v", err)
				}
				if v2Dir.Context.TotalTurns != v1Dir.TotalTurns {
					t.Fatalf("v=2 totalTurns=%d != v=1 totalTurns=%d", v2Dir.Context.TotalTurns, v1Dir.TotalTurns)
				}
				sessionPath, _ := schemaroute.LocalGetSessionPath(string(sid))
				_ = getJSON(sessionPath, http.StatusOK)

			case "claude_folded_tool_wrappers_and_represented_text_hydrate_200":
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2", http.StatusOK), &dir); err != nil {
					t.Fatalf("unmarshal dir: %v", err)
				}
				if dir.Context.TotalTurns != tc.TurnCount {
					t.Fatalf("folded TotalTurns = %d, want %d", dir.Context.TotalTurns, tc.TurnCount)
				}
				var outline schema.TranscriptPageOutline
				if err := json.Unmarshal(getJSON(outlinePath+"?limit=10", http.StatusOK), &outline); err != nil {
					t.Fatalf("unmarshal outline: %v", err)
				}
				if len(outline.Rows) != tc.TurnCount {
					t.Fatalf("folded outline rows = %d, want %d", len(outline.Rows), tc.TurnCount)
				}
				var seg schema.PositionedSegment
				if err := json.Unmarshal(getJSON(seg0Path+"?v=2", http.StatusOK), &seg); err != nil {
					t.Fatalf("unmarshal seg 0: %v", err)
				}
				if err := seg.Validate(); err != nil {
					t.Fatalf("folded seg.Validate: %v", err)
				}
				if len(seg.Rows) != tc.TurnCount {
					t.Fatalf("folded seg 0 rows = %d, want %d", len(seg.Rows), tc.TurnCount)
				}

			case "claude_reply_thinking_past_a_segment_cut_stays_in_its_own_segment":
				var dir schema.PositionedDirectory
				if err := json.Unmarshal(getJSON(segmentsPath+"?v=2&partition=main", http.StatusOK), &dir); err != nil {
					t.Fatalf("unmarshal directory: %v", err)
				}
				// Without a cut between turn 1 and its thinking (turn 2) the case proves nothing.
				cut := false
				for i := 1; i < len(dir.Segments); i++ {
					cut = cut || (*dir.Segments[i-1].LastTurn == 1 && *dir.Segments[i].FirstTurn == 2)
				}
				if !cut {
					t.Fatalf("no segment ends at turn 1 with the next starting at turn 2: %+v", dir.Segments)
				}
				served := make([]int, 0, tc.TurnCount)
				results := make(map[int][]string)
				for _, ref := range dir.Segments {
					path, _ := schemaroute.LocalGetSessionTranscriptSegmentPath(string(sid), ref.Index)
					var seg schema.PositionedSegment
					if err := json.Unmarshal(getJSON(path+"?v=2&partition=main", http.StatusOK), &seg); err != nil {
						t.Fatalf("unmarshal segment %d: %v", ref.Index, err)
					}
					if err := seg.Validate(); err != nil {
						t.Fatalf("segment %d Validate: %v", ref.Index, err)
					}
					for _, row := range seg.Rows {
						raw, err := json.Marshal(row.Turn)
						if err != nil {
							t.Fatalf("encode served turn: %v", err)
						}
						var turn schema.TurnDetail
						if err := json.Unmarshal(raw, &turn); err != nil {
							t.Fatalf("decode served turn: %v", err)
						}
						served = append(served, turn.Index)
						for _, call := range turn.ToolCalls {
							results[turn.Index] = append(results[turn.Index], call.Result)
						}
					}
				}
				if want := []int{0, 1, 2, 6}; !slices.Equal(served, want) {
					t.Fatalf("served turns = %v, want %v, each once and in order", served, want)
				}
				// The result is stored after the thinking, so past the cut.
				if len(results) != 1 || !slices.Equal(results[1], []string{"file body"}) {
					t.Fatalf("tool results by turn = %v, want the one call on the reply (turn 1) with its result", results)
				}

			case "unknown_session_returns_404_across_all_progressive_endpoints":
				unknownID := "00000000-0000-4000-8000-000000000000"
				uSegs, _ := schemaroute.LocalGetSessionTranscriptSegmentsPath(unknownID)
				uSeg0, _ := schemaroute.LocalGetSessionTranscriptSegmentPath(unknownID, 0)
				uWin, _ := schemaroute.LocalGetSessionTranscriptWindowPath(unknownID)
				uOutline, _ := schemaroute.LocalGetSessionTranscriptOutlinePath(unknownID)
				uChildren, _ := schemaroute.LocalListSessionChildrenPath(unknownID)
				_ = getJSON(uSegs+"?v=2", http.StatusNotFound)
				_ = getJSON(uSeg0+"?v=2", http.StatusNotFound)
				_ = getJSON(uWin+"?v=2", http.StatusNotFound)
				_ = getJSON(uOutline, http.StatusNotFound)
				_ = getJSON(uChildren, http.StatusNotFound)

			case "bad_params_and_out_of_range_indices_return_400_and_404":
				// Bad v selector.
				_ = getJSON(segmentsPath+"?v=0", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=3", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=abc", http.StatusBadRequest)
				_ = getJSON(seg0Path+"?v=3", http.StatusBadRequest)
				_ = getJSON(windowPath+"?v=3", http.StatusBadRequest)

				// Bad partition / section.
				_ = getJSON(segmentsPath+"?v=2&partition=bogus", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=2&partition=main&section=0", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=2&partition=history", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=2&partition=history&section=-1", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=2&partition=history&section=abc", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=2&partition=history&section=99", http.StatusNotFound)
				_ = getJSON(windowPath+"?v=2&partition=history&section=99", http.StatusNotFound)
				_ = getJSON(seg0Path+"?v=2&partition=history&section=99", http.StatusNotFound)

				// Bad page & page overflow (A3).
				_ = getJSON(segmentsPath+"?v=2&page=0", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=2&page=-1", http.StatusBadRequest)
				_ = getJSON(segmentsPath+"?v=2&page=abc", http.StatusBadRequest)
				_ = getJSON(childrenPath+"?page=0", http.StatusBadRequest)
				_ = getJSON(childrenPath+"?page=-1", http.StatusBadRequest)
				_ = getJSON(childrenPath+"?page=abc", http.StatusBadRequest)
				_ = getJSON(childrenPath+"?page=999999999999999999&perPage=25", http.StatusBadRequest)

				// Bad limit.
				_ = getJSON(outlinePath+"?limit=0", http.StatusBadRequest)
				_ = getJSON(outlinePath+"?limit=-1", http.StatusBadRequest)
				_ = getJSON(outlinePath+"?limit=abc", http.StatusBadRequest)
				_ = getJSON(outlinePath+"?limit=999999", http.StatusBadRequest)

				// Bad anchor / span.
				_ = getJSON(windowPath+"?v=2&anchor=-1", http.StatusBadRequest)
				_ = getJSON(windowPath+"?v=2&anchor=abc", http.StatusBadRequest)
				_ = getJSON(windowPath+"?v=2&span=0", http.StatusBadRequest)
				_ = getJSON(windowPath+"?v=2&span=999999", http.StatusBadRequest)
				_ = getJSON(windowPath+"?v=2&span=abc", http.StatusBadRequest)

				// Out-of-range & bad segments/{index}.
				segOOB, _ := schemaroute.LocalGetSessionTranscriptSegmentPath(string(sid), 999)
				_ = getJSON(segOOB+"?v=2", http.StatusNotFound)
				_ = getJSON(strings.Replace(seg0Path, "/0", "/-1", 1)+"?v=2", http.StatusBadRequest)
				_ = getJSON(strings.Replace(seg0Path, "/0", "/abc", 1)+"?v=2", http.StatusBadRequest)
			}

			for _, linked := range tc.LinkedEntries {
				t.Run("link to "+linked.Name, func(t *testing.T) {
					s.ResetBlobReadCount()
					var win schema.PositionedWindow
					if err := json.Unmarshal(getJSON(fmt.Sprintf("%s?v=2&anchor=%d", windowPath, linked.Entry), http.StatusOK), &win); err != nil {
						t.Fatalf("unmarshal window: %v", err)
					}
					if err := win.Validate(); err != nil {
						t.Fatalf("window.Validate: %v", err)
					}
					if win.RequestedAnchor == nil || *win.RequestedAnchor != linked.Entry {
						t.Fatalf("requestedAnchor = %v, want the entry the link names, %d", win.RequestedAnchor, linked.Entry)
					}
					switch {
					case linked.Position == nil && win.RequestedPosition != nil:
						t.Fatalf("requestedPosition = %d, want none", *win.RequestedPosition)
					case linked.Position != nil && (win.RequestedPosition == nil || *win.RequestedPosition != *linked.Position):
						t.Fatalf("requestedPosition = %v, want %d", win.RequestedPosition, *linked.Position)
					}
					if got := s.BlobReadCount(); got != 0 {
						t.Fatalf("the lookup opened %d blobs, want 0", got)
					}
				})
			}
		})
	}
}

func seedAPITestSession(t *testing.T, dbPath string, sid ingest.SessionID, tc transcriptPositionedCase) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open sqlite conn: %v", err)
	}
	defer func() { _ = conn.Close() }()

	exec := func(q string, args ...any) {
		t.Helper()
		if err := sqlitex.ExecuteTransient(conn, q, &sqlitex.ExecOptions{Args: args}); err != nil {
			t.Fatalf("sql %q failed: %v", q, err)
		}
	}
	exec(`BEGIN`)
	defer exec(`COMMIT`)

	projHash := strings.Repeat("a", 64)
	exec(`INSERT OR IGNORE INTO host_slugs(opaque_id, host_slug, git_remote) VALUES('host-1', 'local--repo', 'github.com/peasant-labs/peasant')`)
	exec(`INSERT OR IGNORE INTO projects(project_hash, canonical_cwd, canonical_remote) VALUES(?, '/repo/peasant', 'github.com/peasant-labs/peasant')`, projHash)
	genID := "gen-test-001"
	activeGen := any(genID)
	indexFmt := 2
	if tc.Mode == testStorageModeV1 {
		activeGen = nil
		indexFmt = 1
	}
	exec(`INSERT INTO sessions(session_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, active_generation_id, session_entries_hash, indexed_at, index_format_version)
VALUES(?, ?, 'host-1', ?, 'claude-opus-4-6', 1764000000000, 1764000060000, 1764000060000, '/tmp/test.jsonl', 'jsonl', ?, ?, 1764000060000, ?)`,
		string(sid), projHash, tc.Harness, activeGen, strings.Repeat("c", 64), indexFmt)
	exec(`INSERT INTO session_captured_stats(session_id, turn_count, conversation_turn_count, tool_call_count, tokens_in, tokens_out, duration_ms, source, updated_at_ms)
VALUES(?, ?, ?, 0, 100, 50, 60000, 'derived', 1764000060000)`, string(sid), tc.TurnCount, tc.TurnCount)
	exec(`INSERT INTO session_metrics(session_id, turn_count, title, total_tokens, input_tokens, output_tokens, tool_calls, duration_minutes)
VALUES(?, ?, 'Test session', 150, 100, 50, 0, 1.0)`, string(sid), tc.TurnCount)

	if tc.Mode == testStorageModeV2 {
		diagPartial := 0
		if tc.DiagnosticsPartial {
			diagPartial = 1
		}
		exec(`INSERT INTO session_generations(session_id, generation_id, schema_version, harness, model, version, ts_start, ts_end, source_format, project_hash, project_name, host_slug, content_hash, metadata_hash, redaction_applied, diagnostics_partial, completeness, source_evidence_digest, index_format_version, candidate_digest, installed_at_ms)
VALUES(?, ?, 2, ?, 'claude-opus-4-6', '1.0', 1764000000000, 1764000060000, 'jsonl', ?, 'peasant', 'local--repo', ?, ?, 1, ?, 'complete', ?, 2, ?, 1764000060000)`,
			string(sid), genID, tc.Harness, projHash, strings.Repeat("c", 64), strings.Repeat("d", 64), diagPartial, strings.Repeat("e", 64), strings.Repeat("f", 64))
		exec(`INSERT INTO session_projection_sections(session_id, generation_id, partition_id, earlier_state) VALUES(?, ?, 0, NULL)`, string(sid), genID)

		bodyID := int64(store.BodyRowIDBase)
		insertEntry := func(partID int, e schema.SessionEntry) {
			if e.Provenance != nil && e.Provenance.Origin != "" {
				p := *e.Provenance
				if p.Actor == "" {
					p.Actor = schema.ActorOriginUnknown
				}
				if p.Delivery == "" {
					p.Delivery = schema.DeliveryOriginUnknown
				}
				if p.Ownership == "" {
					p.Ownership = schema.ContentOwnershipLocal
				}
				if p.Evidence == "" {
					p.Evidence = schema.EvidenceNativeTyped
				}
				if p.InputModality == "" {
					p.InputModality = schema.InputModalityNone
				}
				e.Provenance = &p
			}
			bodyID++
			encoded, mErr := json.Marshal(e)
			if mErr != nil {
				t.Fatalf("marshal entry: %v", mErr)
			}
			sum := sha256.Sum256(encoded)
			digest := hex.EncodeToString(sum[:])

			var tsVal, previewVal, toolKindVal, toolNamesVal, rawLenVal, toolCallIDVal, entryIDVal, parentIdxVal, toolInputVal, toolOutputVal, partTypeVal any
			var provOriginVal, provActorVal, provDeliveryVal, provOwnershipVal, provEvidenceVal, provModalityVal any
			if e.TimestampMs != nil {
				tsVal = *e.TimestampMs
			}
			if e.ContentPreview != nil {
				previewVal = *e.ContentPreview
			}
			if e.ToolKind != nil {
				toolKindVal = string(*e.ToolKind)
			}
			if e.ToolNamesCSV != nil {
				toolNamesVal = *e.ToolNamesCSV
			}
			if e.RawByteLength != nil {
				rawLenVal = *e.RawByteLength
			}
			if e.ToolCallID != nil {
				toolCallIDVal = *e.ToolCallID
			}
			if e.EntryID != nil {
				entryIDVal = *e.EntryID
			}
			if e.ParentIndex != nil {
				parentIdxVal = *e.ParentIndex
			}
			if e.ToolInput != nil {
				toolInputVal = *e.ToolInput
			}
			if e.ToolOutput != nil {
				toolOutputVal = *e.ToolOutput
			}
			if e.PartType != nil {
				partTypeVal = *e.PartType
			}
			if e.Provenance != nil && e.Provenance.Origin != "" {
				provOriginVal = string(e.Provenance.Origin)
				provActorVal = string(e.Provenance.Actor)
				provDeliveryVal = string(e.Provenance.Delivery)
				provOwnershipVal = string(e.Provenance.Ownership)
				provEvidenceVal = string(e.Provenance.Evidence)
				provModalityVal = string(e.Provenance.InputModality)
			}
			hasToolUseInt := 0
			if e.HasToolUse {
				hasToolUseInt = 1
			}
			exec(`INSERT INTO session_entry_bodies(body_id, session_id, body_digest, entry_index, harness, entry_type, role, timestamp_ms, content_preview, has_tool_use, tool_kind, tool_names_csv, has_thinking, is_error, raw_byte_length, tool_call_id, entry_id, depth, parent_index, tool_input, tool_output, part_type, source_entry_ref, prov_origin, prov_actor, prov_delivery, prov_ownership, prov_evidence, prov_input_modality)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				bodyID, string(sid), digest, e.EntryIndex, string(e.Harness), string(e.EntryType), string(e.Role),
				tsVal, previewVal, hasToolUseInt, toolKindVal, toolNamesVal, rawLenVal, toolCallIDVal, entryIDVal,
				e.Depth, parentIdxVal, toolInputVal, toolOutputVal, partTypeVal, string(e.SourceEntryRef),
				provOriginVal, provActorVal, provDeliveryVal, provOwnershipVal, provEvidenceVal, provModalityVal)
			exec(`INSERT INTO session_generation_entries(session_id, generation_id, partition_id, entry_index, source_entry_ref, body_digest)
VALUES(?, ?, ?, ?, ?, ?)`, string(sid), genID, partID, e.EntryIndex, string(e.SourceEntryRef), digest)

			contentField := ""
			switch e.EntryType {
			case schema.EntryTypeToolUse:
				if e.ToolInput != nil {
					contentField = *e.ToolInput
				}
			case schema.EntryTypeToolResult:
				if e.ToolOutput != nil {
					contentField = *e.ToolOutput
				}
			default:
				if e.ContentPreview != nil {
					contentField = *e.ContentPreview
				}
			}
			contentSum := sha256.Sum256([]byte(contentField))
			contentDigest := hex.EncodeToString(contentSum[:])
			exec(`INSERT OR IGNORE INTO session_content(session_id, digest, byte_length) VALUES(?, ?, ?)`, string(sid), contentDigest, len(contentField))
			exec(`INSERT OR IGNORE INTO session_content_chunks(session_id, digest, chunk_index, data) VALUES(?, ?, 0, ?)`, string(sid), contentDigest, []byte(contentField))
			exec(`INSERT INTO session_generation_content(session_id, generation_id, source_entry_ref, digest) VALUES(?, ?, ?, ?)`, string(sid), genID, string(e.SourceEntryRef), contentDigest)
		}

		strPtr := func(v string) *string { return &v }
		intPtr := func(v int) *int { return &v }
		int64Ptr := func(v int64) *int64 { return &v }
		kindPtr := func(v schema.ToolCallKind) *schema.ToolCallKind { return &v }

		insertPart := func(partID, count int) {
			for i := 0; i < count; i++ {
				role := schema.RoleUser
				if i%2 == 1 {
					role = schema.RoleAssistant
				}
				provOrigin := schema.ContentOriginSubmittedInput
				if role == schema.RoleAssistant {
					provOrigin = schema.ContentOriginAgentOutput
				}
				if partID == 0 && tc.CompactionAt > 0 && i == tc.CompactionAt {
					role = schema.RoleSystem
					provOrigin = schema.ContentOriginGeneratedSummary
				}
				text := fmt.Sprintf("turn-%d-%d content body", partID, i)
				if tc.LargeTurnBytes > 0 {
					text = strings.Repeat("x", tc.LargeTurnBytes)
				}
				insertEntry(partID, schema.SessionEntry{
					SessionID:      schema.SessionID(sid),
					EntryIndex:     i,
					Harness:        schema.Harness(tc.Harness),
					EntryType:      schema.EntryTypeText,
					Role:           role,
					TimestampMs:    int64Ptr(int64(1764000000000 + i*1000)),
					ContentPreview: strPtr(text),
					RawByteLength:  intPtr(len(text)),
					EntryID:        strPtr(fmt.Sprintf("entry-%d", i)),
					Depth:          0,
					SourceEntryRef: schema.SourceEntryRef(fmt.Sprintf("ref-%d-%d", partID, i)),
					Provenance:     &schema.ContentProvenance{Origin: provOrigin},
				})
			}
		}

		if tc.EarlierState != "" && tc.EarlierTurns > 0 {
			exec(`INSERT INTO session_projection_sections(session_id, generation_id, partition_id, earlier_state) VALUES(?, ?, 1, ?)`, string(sid), genID, tc.EarlierState)
			insertPart(1, tc.EarlierTurns)
		}
		if tc.FoldedToolPattern {
			insertEntry(0, schema.SessionEntry{
				SessionID: schema.SessionID(sid), EntryIndex: 0, Harness: schema.Harness(tc.Harness),
				EntryType: schema.EntryTypeText, Role: schema.RoleUser, TimestampMs: int64Ptr(1764000000000),
				ContentPreview: strPtr("Check file"), RawByteLength: intPtr(10), EntryID: strPtr("entry-0"),
				Depth: 0, SourceEntryRef: "ref-0-0", Provenance: &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
			})
			insertEntry(0, schema.SessionEntry{
				SessionID: schema.SessionID(sid), EntryIndex: 1, Harness: schema.Harness(tc.Harness),
				EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, TimestampMs: int64Ptr(1764000001000),
				ContentPreview: strPtr("Reading file"), HasToolUse: true, RawByteLength: intPtr(12), EntryID: strPtr("entry-1"),
				Depth: 0, SourceEntryRef: "ref-0-1", Provenance: &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			})
			second := schema.SessionEntry{
				SessionID: schema.SessionID(sid), EntryIndex: 2, Harness: schema.Harness(tc.Harness),
				EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, TimestampMs: int64Ptr(1764000001001),
				ContentPreview: strPtr("Reading file"), RawByteLength: intPtr(12), Depth: 1, ParentIndex: intPtr(1),
				PartType: strPtr("text"), SourceEntryRef: "ref-0-2", Provenance: &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			}
			if tc.ThinkingRow {
				second.EntryType, second.PartType, second.HasThinking = schema.EntryTypeThinking, strPtr("thinking"), true
				second.ContentPreview = strPtr("The file should say what the reader does")
			}
			insertEntry(0, second)
			insertEntry(0, schema.SessionEntry{
				SessionID: schema.SessionID(sid), EntryIndex: 3, Harness: schema.Harness(tc.Harness),
				EntryType: schema.EntryTypeToolUse, Role: schema.RoleAssistant, TimestampMs: int64Ptr(1764000001002),
				HasToolUse: true, ToolKind: kindPtr(schema.ToolCallKindRead), ToolNamesCSV: strPtr("Read"),
				ToolCallID: strPtr("call-1"), ToolInput: strPtr(`{"file_path":"a.go"}`), RawByteLength: intPtr(20),
				Depth: 1, ParentIndex: intPtr(1), SourceEntryRef: "ref-0-3", Provenance: &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			})
			insertEntry(0, schema.SessionEntry{
				SessionID: schema.SessionID(sid), EntryIndex: 4, Harness: schema.Harness(tc.Harness),
				EntryType: schema.EntryTypeText, Role: schema.RoleUser, TimestampMs: int64Ptr(1764000002000),
				ContentPreview: strPtr(""), RawByteLength: intPtr(2), Depth: 0, SourceEntryRef: "ref-0-4",
				Provenance: &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
			})
			insertEntry(0, schema.SessionEntry{
				SessionID: schema.SessionID(sid), EntryIndex: 5, Harness: schema.Harness(tc.Harness),
				EntryType: schema.EntryTypeToolResult, Role: schema.RoleUser, TimestampMs: int64Ptr(1764000002001),
				ToolCallID: strPtr("call-1"), ToolOutput: strPtr("file body"), RawByteLength: intPtr(9),
				Depth: 1, ParentIndex: intPtr(4), SourceEntryRef: "ref-0-5", Provenance: &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
			})
			insertEntry(0, schema.SessionEntry{
				SessionID: schema.SessionID(sid), EntryIndex: 6, Harness: schema.Harness(tc.Harness),
				EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, TimestampMs: int64Ptr(1764000003000),
				ContentPreview: strPtr("Done."), RawByteLength: intPtr(5), EntryID: strPtr("entry-6"),
				Depth: 0, SourceEntryRef: "ref-0-6", Provenance: &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			})
		} else if tc.ReplyThinkingPattern {
			large := strings.Repeat("x", tc.LargeTurnBytes)
			agent := &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput}
			submitted := &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput}
			for entryIndex, e := range []schema.SessionEntry{
				{EntryType: schema.EntryTypeText, Role: schema.RoleUser, ContentPreview: strPtr("Check file"), EntryID: strPtr("entry-0"), Provenance: submitted},
				{EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, ContentPreview: &large, HasToolUse: true, EntryID: strPtr("entry-1"), Provenance: agent},
				{EntryType: schema.EntryTypeThinking, Role: schema.RoleAssistant, ContentPreview: strPtr(strings.Repeat("y", tc.LargeTurnBytes)), Depth: 1, ParentIndex: intPtr(1), Provenance: agent},
				{EntryType: schema.EntryTypeToolUse, Role: schema.RoleAssistant, HasToolUse: true, ToolKind: kindPtr(schema.ToolCallKindRead), ToolNamesCSV: strPtr("Read"), ToolCallID: strPtr("call-1"), ToolInput: strPtr(`{"file_path":"a.go"}`), Depth: 1, ParentIndex: intPtr(1), Provenance: agent},
				{EntryType: schema.EntryTypeText, Role: schema.RoleUser, ContentPreview: strPtr(""), Provenance: submitted},
				{EntryType: schema.EntryTypeToolResult, Role: schema.RoleUser, ToolCallID: strPtr("call-1"), ToolOutput: strPtr("file body"), Depth: 1, ParentIndex: intPtr(4), Provenance: submitted},
				{EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, ContentPreview: strPtr("Done."), EntryID: strPtr("entry-6"), Provenance: agent},
			} {
				e.SessionID, e.Harness = schema.SessionID(sid), schema.Harness(tc.Harness)
				e.TimestampMs = int64Ptr(int64(1764000000000 + entryIndex*1000))
				e.EntryIndex = entryIndex
				e.SourceEntryRef = schema.SourceEntryRef(fmt.Sprintf("ref-0-%d", entryIndex))
				size := 0
				for _, text := range []*string{e.ContentPreview, e.ToolInput, e.ToolOutput} {
					if text != nil {
						size += len(*text)
					}
				}
				e.RawByteLength = &size
				insertEntry(0, e)
			}
		} else {
			insertPart(0, tc.TurnCount)
		}
	} else {
		for i := 0; i < tc.TurnCount; i++ {
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			text := fmt.Sprintf("v1-turn-%d content body", i)
			exec(`INSERT INTO session_entries(session_id, entry_index, provider, entry_type, role, timestamp_ms, content_preview, has_tool_use, has_thinking, is_error, raw_byte_length, depth)
VALUES(?, ?, ?, 'text', ?, ?, ?, 0, 0, 0, ?, 0)`,
				string(sid), i, tc.Harness, role, int64(1764000000000+i*1000), text, len(text))
			sum := sha256.Sum256([]byte(text))
			h := hex.EncodeToString(sum[:])
			exec(`INSERT INTO session_entry_full_content(session_id, entry_index, full_byte_length, full_sha256, preview_byte_length, preview_sha256, preview_is_full, chunk_count, captured_at_ms)
VALUES(?, ?, ?, ?, ?, ?, 1, 1, 1764000000000)`, string(sid), i, len(text), h, len(text), h)
			exec(`INSERT INTO session_entry_full_content_chunks(session_id, entry_index, chunk_index, byte_offset, byte_length, chunk_sha256, data)
VALUES(?, ?, 0, 0, ?, ?, ?)`, string(sid), i, len(text), h, []byte(text))
		}
	}

	for i := 0; i < tc.ChildCount; i++ {
		childID := fmt.Sprintf("agent-%06x", i+1)
		exec(`INSERT INTO sessions(session_id, parent_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, indexed_at)
VALUES(?, ?, ?, 'host-1', ?, 'claude-opus-4-6', ?, ?, 1764000060000, '/tmp/child.jsonl', 'jsonl', 1764000060000)`,
			childID, string(sid), projHash, tc.Harness, int64(1764000000000+i*100), int64(1764000030000+i*100))
		exec(`INSERT INTO session_captured_stats(session_id, turn_count, conversation_turn_count, tool_call_count, tokens_in, tokens_out, duration_ms, source, updated_at_ms)
VALUES(?, 4, 4, 0, 10, 10, 30000, 'derived', 1764000060000)`, childID)
	}
}

func bumpUnrelatedSession(t *testing.T, dbPath string) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open sqlite conn: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := sqlitex.ExecuteTransient(conn, `UPDATE store_state SET revision = revision + 1 WHERE id = 1`, nil); err != nil {
		t.Fatalf("bump revision: %v", err)
	}
}

func updateSessionGeneration(t *testing.T, dbPath string, sid ingest.SessionID, newGenID string) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open sqlite conn: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET active_generation_id = ? WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{newGenID, string(sid)},
	}); err != nil {
		t.Fatalf("update active_generation_id: %v", err)
	}
}
