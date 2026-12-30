package store_test

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/metadata_only_reads.yaml
var metadataOnlyReadsYAML []byte

type metadataOnlyReadsFixture struct {
	RequiredNames []string                `yaml:"required_names"`
	Cases         []metadataOnlyReadsCase `yaml:"cases"`
}

type testStorageMode string

const (
	testStorageModeV1 testStorageMode = "v1"
	testStorageModeV2 testStorageMode = "v2"
)

type metadataOnlyChildSeed struct {
	ID      string `yaml:"id"`
	StartMs int64  `yaml:"start_ms"`
}

type metadataOnlyReadsCase struct {
	Name                      string                  `yaml:"name"`
	Harness                   string                  `yaml:"harness"`
	Mode                      testStorageMode         `yaml:"mode"`
	EarlierState              string                  `yaml:"earlier_state"`
	EarlierTurns              int                     `yaml:"earlier_turns"`
	TurnCount                 int                     `yaml:"turn_count"`
	ChildCount                int                     `yaml:"child_count"`
	Children                  []metadataOnlyChildSeed `yaml:"children"`
	WantChildOrder            []string                `yaml:"want_child_order"`
	DiagnosticsPartial        bool                    `yaml:"diagnostics_partial"`
	CompactionAt              int                     `yaml:"compaction_at"`
	SubagentAt                int                     `yaml:"subagent_at"`
	OutlineLimit              int                     `yaml:"outline_limit"`
	FoldedToolPattern         bool                    `yaml:"folded_tool_pattern"`
	HeavyFoldingToolsPerReply int                     `yaml:"heavy_folding_tools_per_reply"`
	EmptyAndDuplicateTurns    bool                    `yaml:"empty_and_duplicate_turns"`
	VerifyBodyIntegrity       bool                    `yaml:"verify_body_integrity"`
	VerifyRelationshipNav     bool                    `yaml:"verify_relationship_nav"`
	CheckUnknownSession       bool                    `yaml:"check_unknown_session"`
	CheckPageOverflow         bool                    `yaml:"check_page_overflow"`
	ExpectHeaderError         bool                    `yaml:"expect_header_error"`
	WantHeaderErrorContains   string                  `yaml:"want_header_error_contains"`
	WantBlobReads             int64                   `yaml:"want_blob_reads"`
	WantMainRows              int                     `yaml:"want_main_rows"`
	WantHistorySections       int                     `yaml:"want_history_sections"`
	WantHistoryRows           int                     `yaml:"want_history_rows"`
	WantResumeBoundaryPos     int                     `yaml:"want_resume_boundary_pos"`
}

func TestMetadataOnlyProgressiveReads(t *testing.T) {
	t.Parallel()
	var fixture metadataOnlyReadsFixture
	if err := yaml.Unmarshal(metadataOnlyReadsYAML, &fixture); err != nil {
		t.Fatalf("decode metadata_only_reads.yaml: %v", err)
	}
	present := make(map[string]bool, len(fixture.Cases))
	for _, c := range fixture.Cases {
		present[c.Name] = true
	}
	for _, req := range fixture.RequiredNames {
		if !present[req] {
			t.Fatalf("required fixture case %q missing from metadata_only_reads.yaml", req)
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
			if tc.CheckUnknownSession {
				unknown := ingest.SessionID("00000000-0000-4000-8000-000000000000")
				if _, err := s.ReadSessionDetailHeader(ctx, unknown); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ReadSessionDetailHeader(unknown) err = %v, want ErrSessionNotFound", err)
				}
				if _, err := s.ReadFirstPageTurnOutlines(ctx, unknown, 20); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ReadFirstPageTurnOutlines(unknown) err = %v, want ErrSessionNotFound", err)
				}
				if _, err := s.ReadPartitionCutMetadata(ctx, unknown, nil); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ReadPartitionCutMetadata(unknown) err = %v, want ErrSessionNotFound", err)
				}
				if _, _, err := s.ReadSessionRepresentation(ctx, unknown); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ReadSessionRepresentation(unknown) err = %v, want ErrSessionNotFound", err)
				}
				if _, err := s.ReadSessionPartitionEntries(ctx, unknown, 0, 0, 10); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ReadSessionPartitionEntries(unknown) err = %v, want ErrSessionNotFound", err)
				}
				if _, err := s.ReadSegmentSubagentStubs(ctx, unknown, nil); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ReadSegmentSubagentStubs(unknown) err = %v, want ErrSessionNotFound", err)
				}
				if _, err := s.ListChildSessionsPage(ctx, unknown, 1, 25); !errors.Is(err, store.ErrSessionNotFound) {
					t.Fatalf("ListChildSessionsPage(unknown) err = %v, want ErrSessionNotFound", err)
				}
				return
			}

			seededEntries := seedProgressiveTestSession(t, dbPath, sid, tc)
			s.ResetBlobReadCount()

			header, err := s.ReadSessionDetailHeader(ctx, sid)
			if tc.ExpectHeaderError {
				if err == nil {
					t.Fatalf("ReadSessionDetailHeader succeeded; expected fail-closed error containing %q", tc.WantHeaderErrorContains)
				}
				if tc.WantHeaderErrorContains != "" && !strings.Contains(err.Error(), tc.WantHeaderErrorContains) {
					t.Fatalf("ReadSessionDetailHeader error = %q, want substring %q", err.Error(), tc.WantHeaderErrorContains)
				}
				if got := s.BlobReadCount(); got != tc.WantBlobReads {
					t.Fatalf("BlobReadCount = %d, want %d (zero blob reads)", got, tc.WantBlobReads)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadSessionDetailHeader: %v", err)
			}
			if err := header.Validate(); err != nil {
				t.Fatalf("header.Validate: %v", err)
			}
			if header.RetainedUnknown != nil {
				t.Fatalf("header.RetainedUnknown must be omitted, got %d items", len(header.RetainedUnknown))
			}
			if tc.DiagnosticsPartial && (header.Diagnostics == nil || !header.Diagnostics.Partial) {
				t.Fatalf("expected header.Diagnostics.Partial == true, got %+v", header.Diagnostics)
			}
			wantChildCount := tc.ChildCount
			if len(tc.Children) > 0 {
				wantChildCount = len(tc.Children)
			}
			if header.ChildSessionCount == nil || *header.ChildSessionCount != wantChildCount {
				t.Fatalf("header.ChildSessionCount = %v, want %d", header.ChildSessionCount, wantChildCount)
			}

			outline, err := s.ReadFirstPageTurnOutlines(ctx, sid, tc.OutlineLimit)
			if err != nil {
				t.Fatalf("ReadFirstPageTurnOutlines: %v", err)
			}
			if err := outline.Validate(); err != nil {
				t.Fatalf("outline.Validate: %v", err)
			}
			wantOutlineLen := min(tc.OutlineLimit, tc.WantMainRows)
			if len(outline.Rows) != wantOutlineLen {
				t.Fatalf("len(outline.Rows) = %d, want %d", len(outline.Rows), wantOutlineLen)
			}
			if outline.HasMore != (tc.WantMainRows > tc.OutlineLimit) {
				t.Fatalf("outline.HasMore = %t, want %t", outline.HasMore, tc.WantMainRows > tc.OutlineLimit)
			}
			if tc.CompactionAt > 0 && tc.CompactionAt < len(outline.Rows) {
				if !outline.Rows[tc.CompactionAt].Compaction {
					t.Fatalf("expected outline row %d to have Compaction=true", tc.CompactionAt)
				}
			}
			if tc.SubagentAt > 0 && tc.SubagentAt < len(outline.Rows) {
				if len(outline.Rows[tc.SubagentAt].SubagentStubs) == 0 {
					t.Fatalf("expected outline row %d to carry subagent stubs", tc.SubagentAt)
				}
			}
			if tc.WantResumeBoundaryPos > 0 && tc.WantResumeBoundaryPos < len(outline.Rows) {
				if !outline.Rows[tc.WantResumeBoundaryPos].ResumeBoundary {
					t.Fatalf("expected outline row %d to have ResumeBoundary=true", tc.WantResumeBoundaryPos)
				}
			}

			cut, err := s.ReadPartitionCutMetadata(ctx, sid, nil)
			if err != nil {
				t.Fatalf("ReadPartitionCutMetadata: %v", err)
			}
			if len(cut.MainRows) != tc.WantMainRows {
				t.Fatalf("len(cut.MainRows) = %d, want %d", len(cut.MainRows), tc.WantMainRows)
			}
			if len(cut.History) != tc.WantHistorySections {
				t.Fatalf("len(cut.History) = %d, want %d", len(cut.History), tc.WantHistorySections)
			}
			if tc.WantHistorySections > 0 && len(cut.History[0].Rows) != tc.WantHistoryRows {
				t.Fatalf("len(cut.History[0].Rows) = %d, want %d", len(cut.History[0].Rows), tc.WantHistoryRows)
			}
			if tc.WantResumeBoundaryPos > 0 {
				if cut.MainRows[tc.WantResumeBoundaryPos].ResumeBoundary != schema.EarlierHistoryUncertainMigrated {
					t.Fatalf("cut.MainRows[%d].ResumeBoundary = %q, want uncertain_migrated", tc.WantResumeBoundaryPos, cut.MainRows[tc.WantResumeBoundaryPos].ResumeBoundary)
				}
			}
			if tc.SubagentAt > 0 && tc.SubagentAt < len(cut.MainRows) {
				segStubs, stubErr := s.ReadSegmentSubagentStubs(ctx, sid, cut.MainRows[tc.SubagentAt:tc.SubagentAt+1])
				if stubErr != nil {
					t.Fatalf("ReadSegmentSubagentStubs: %v", stubErr)
				}
				if len(segStubs[tc.SubagentAt]) == 0 {
					t.Fatalf("expected segment row %d to carry subagent stubs, got %+v", tc.SubagentAt, segStubs)
				}
			}
			if got := s.BlobReadCount(); got != tc.WantBlobReads {
				t.Fatalf("BlobReadCount = %d, want %d (zero blob reads)", got, tc.WantBlobReads)
			}

			// Differential assertion: structural fold (cut + outline) must match ingest.EntriesToTurns
			// and ingest.PartitionDisplayNumbers (the shared CookTranscriptRows rule).
			if tc.FoldedToolPattern || tc.HeavyFoldingToolsPerReply > 0 || tc.EmptyAndDuplicateTurns {
				expectedTurns := ingest.EntriesToTurns(seededEntries)
				if len(cut.MainRows) != len(expectedTurns) {
					t.Fatalf("differential fold mismatch: len(cut.MainRows)=%d != len(EntriesToTurns)=%d", len(cut.MainRows), len(expectedTurns))
				}
				wantNumbers, ok := ingest.PartitionDisplayNumbers(expectedTurns, schema.Harness(tc.Harness))
				if !ok || len(wantNumbers) != len(expectedTurns) {
					t.Fatalf("PartitionDisplayNumbers ok=%t len=%d want %d", ok, len(wantNumbers), len(expectedTurns))
				}
				for i, turn := range expectedTurns {
					if cut.MainRows[i].RecordedIndex != turn.Index {
						t.Fatalf("differential cut row %d RecordedIndex=%d != EntriesToTurns[%d].Index=%d", i, cut.MainRows[i].RecordedIndex, i, turn.Index)
					}
					if cut.MainRows[i].DisplayNumber != wantNumbers[i] {
						t.Fatalf("differential cut row %d DisplayNumber=%q != PartitionDisplayNumbers[%d]=%q", i, cut.MainRows[i].DisplayNumber, i, wantNumbers[i])
					}
					if i < len(outline.Rows) {
						if outline.Rows[i].RecordedIndex == nil || *outline.Rows[i].RecordedIndex != turn.Index {
							t.Fatalf("differential outline row %d RecordedIndex=%v != EntriesToTurns[%d].Index=%d", i, outline.Rows[i].RecordedIndex, i, turn.Index)
						}
						if outline.Rows[i].DisplayNumber != wantNumbers[i] {
							t.Fatalf("differential outline row %d DisplayNumber=%q != PartitionDisplayNumbers[%d]=%q", i, outline.Rows[i].DisplayNumber, i, wantNumbers[i])
						}
					}
				}
			}

			if tc.VerifyBodyIntegrity {
				if _, err := s.ReadSessionPartitionEntries(ctx, sid, 0, 0, tc.TurnCount-1); err != nil {
					t.Fatalf("ReadSessionPartitionEntries on untampered session failed: %v", err)
				}
				corruptSID := ingest.SessionID("88d59925-36bc-424c-a789-8be54d9702ba")
				seedCorruptDigestSession(t, dbPath, corruptSID, tc.Harness)
				if _, err := s.ReadSessionPartitionEntries(ctx, corruptSID, 0, 0, 0); err == nil {
					t.Fatalf("ReadSessionPartitionEntries succeeded on mismatched body_digest; expected integrity verification failure")
				}
			}

			if tc.VerifyRelationshipNav {
				if len(header.RelationshipNavigation) != 2 {
					t.Fatalf("expected 2 relationship navigation entries, got %+v", header.RelationshipNavigation)
				}
				if header.RelationshipNavigation[0].Status != schema.RelationshipNavigationResolved ||
					header.RelationshipNavigation[1].Status != schema.RelationshipNavigationKnownUnavailable {
					t.Fatalf("unexpected relationship navigation statuses: %+v", header.RelationshipNavigation)
				}
				if _, err := store.ResolveRelationshipNavigation([]schema.SessionRelationship{{
					Kind:        schema.SessionRelationshipContextFrom,
					TargetState: schema.RelationshipTargetState("corrupt_unknown_state"),
					Evidence:    schema.EvidenceNativeTyped,
				}}, func(ids []string) (map[string]bool, error) {
					return map[string]bool{}, nil
				}); err == nil {
					t.Fatalf("ResolveRelationshipNavigation succeeded with unknown target_state; expected fail-closed error")
				}
			}

			if tc.CheckPageOverflow {
				if _, err := s.ListChildSessionsPage(ctx, sid, math.MaxInt/2, 25); err == nil {
					t.Fatalf("ListChildSessionsPage(page=MaxInt/2) succeeded; expected overflow rejection error")
				}
			}

			if len(tc.WantChildOrder) > 0 {
				page, err := s.ListChildSessionsPage(ctx, sid, 1, 25)
				if err != nil {
					t.Fatalf("ListChildSessionsPage: %v", err)
				}
				if page.Total != len(tc.WantChildOrder) || page.HasMore || len(page.Items) != len(tc.WantChildOrder) {
					t.Fatalf("ListChildSessionsPage = %+v, want %d items with HasMore=false", page, len(tc.WantChildOrder))
				}
				gotOrder := make([]string, len(page.Items))
				for i, item := range page.Items {
					gotOrder[i] = string(item.ID)
				}
				for i, wantID := range tc.WantChildOrder {
					if gotOrder[i] != wantID {
						t.Fatalf("child order = %v, want %v (mismatch at index %d: got %q, want %q)", gotOrder, tc.WantChildOrder, i, gotOrder[i], wantID)
					}
				}
			}

			if tc.ChildCount == 60 {
				p1, err := s.ListChildSessionsPage(ctx, sid, 1, 25)
				if err != nil || len(p1.Items) != 25 || p1.Total != 60 || !p1.HasMore {
					t.Fatalf("page 1 = %+v, err=%v", p1, err)
				}
				p2, err := s.ListChildSessionsPage(ctx, sid, 2, 25)
				if err != nil || len(p2.Items) != 25 || !p2.HasMore {
					t.Fatalf("page 2 = %+v, err=%v", p2, err)
				}
				p3, err := s.ListChildSessionsPage(ctx, sid, 3, 25)
				if err != nil || len(p3.Items) != 10 || p3.HasMore {
					t.Fatalf("page 3 = %+v, err=%v", p3, err)
				}
				if _, err := s.ListChildSessionsPage(ctx, sid, 1, 10); err == nil {
					t.Fatalf("expected error for invalid perPage=10")
				}
			}
		})
	}
}

func canonicalBodyDigest(t *testing.T, e schema.SessionEntry) string {
	t.Helper()
	encoded, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal entry for digest: %v", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func seedProgressiveTestSession(t *testing.T, dbPath string, sid ingest.SessionID, tc metadataOnlyReadsCase) []schema.SessionEntry {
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
	if tc.Mode == testStorageModeV1 {
		activeGen = nil
	}
	exec(`INSERT INTO sessions(session_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, active_generation_id, session_entries_hash, indexed_at)
VALUES(?, ?, 'host-1', ?, 'claude-opus-4-6', 1764000000000, 1764000060000, 1764000060000, '/tmp/test.jsonl', 'jsonl', ?, ?, 1764000060000)`,
		string(sid), projHash, tc.Harness, activeGen, strings.Repeat("c", 64))
	exec(`INSERT INTO session_captured_stats(session_id, turn_count, conversation_turn_count, tool_call_count, tokens_in, tokens_out, duration_ms, source, updated_at_ms)
VALUES(?, ?, ?, 0, 100, 50, 60000, 'derived', 1764000060000)`, string(sid), tc.TurnCount, tc.TurnCount)
	exec(`INSERT INTO session_metrics(session_id, turn_count, title, total_tokens, input_tokens, output_tokens, tool_calls, duration_minutes)
VALUES(?, ?, 'Test session', 150, 100, 50, 0, 1.0)`, string(sid), tc.TurnCount)

	var seededMain []schema.SessionEntry

	if tc.Mode == testStorageModeV2 {
		diagPartial := 0
		if tc.DiagnosticsPartial {
			diagPartial = 1
		}
		exec(`INSERT INTO session_generations(session_id, generation_id, schema_version, harness, model, version, ts_start, ts_end, source_format, project_hash, project_name, host_slug, content_hash, metadata_hash, redaction_applied, diagnostics_partial, completeness, source_evidence_digest, index_format_version, candidate_digest, installed_at_ms)
VALUES(?, ?, 2, ?, 'claude-opus-4-6', '1.0', 1764000000000, 1764000060000, 'jsonl', ?, 'peasant', 'local--repo', ?, ?, 1, ?, 'complete', ?, 2, ?, 1764000060000)`,
			string(sid), genID, tc.Harness, projHash, strings.Repeat("c", 64), strings.Repeat("d", 64), diagPartial, strings.Repeat("e", 64), strings.Repeat("f", 64))
		exec(`INSERT INTO session_projection_sections(session_id, generation_id, partition_id, earlier_state) VALUES(?, ?, 0, NULL)`, string(sid), genID)

		if tc.SubagentAt > 0 {
			exec(`INSERT INTO session_generation_subagents(session_id, generation_id, ordinal, subagent_session_id, parent_uuid) VALUES(?, ?, 0, 'agent-a3aee4f', ?)`,
				string(sid), genID, fmt.Sprintf("entry-%d", tc.SubagentAt))
		}

		if tc.VerifyRelationshipNav {
			targetExists := "11111111-1111-4111-8111-111111111111"
			targetMissing := "22222222-2222-4222-8222-222222222222"
			exec(`INSERT INTO sessions(session_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, indexed_at)
VALUES(?, ?, 'host-1', ?, 'claude-opus-4-6', 1764000000000, 1764000060000, 1764000060000, '/tmp/parent.jsonl', 'jsonl', 1764000060000)`,
				targetExists, projHash, tc.Harness)
			exec(`INSERT INTO session_relationship_evidence(session_id, generation_id, ordinal, kind, target_state, target_local_id, evidence)
VALUES(?, ?, 0, ?, ?, ?, ?)`, string(sid), genID, string(schema.SessionRelationshipStartedBy), string(schema.RelationshipTargetKnown), targetExists, string(schema.EvidenceNativeTyped))
			exec(`INSERT INTO session_relationship_evidence(session_id, generation_id, ordinal, kind, target_state, target_local_id, evidence)
VALUES(?, ?, 1, ?, ?, ?, ?)`, string(sid), genID, string(schema.SessionRelationshipContextFrom), string(schema.RelationshipTargetKnown), targetMissing, string(schema.EvidenceNativeTyped))
		}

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
			digest := canonicalBodyDigest(t, e)
			var tsVal any
			if e.TimestampMs != nil {
				tsVal = *e.TimestampMs
			}
			var previewVal any
			if e.ContentPreview != nil {
				previewVal = *e.ContentPreview
			}
			var toolKindVal any
			if e.ToolKind != nil {
				toolKindVal = string(*e.ToolKind)
			}
			var toolNamesVal any
			if e.ToolNamesCSV != nil {
				toolNamesVal = *e.ToolNamesCSV
			}
			var rawLenVal any
			if e.RawByteLength != nil {
				rawLenVal = *e.RawByteLength
			}
			var toolCallIDVal any
			if e.ToolCallID != nil {
				toolCallIDVal = *e.ToolCallID
			}
			var entryIDVal any
			if e.EntryID != nil {
				entryIDVal = *e.EntryID
			}
			var parentIdxVal any
			if e.ParentIndex != nil {
				parentIdxVal = *e.ParentIndex
			}
			var toolInputVal any
			if e.ToolInput != nil {
				toolInputVal = *e.ToolInput
			}
			var toolOutputVal any
			if e.ToolOutput != nil {
				toolOutputVal = *e.ToolOutput
			}
			var partTypeVal any
			if e.PartType != nil {
				partTypeVal = *e.PartType
			}
			var provOriginVal, provActorVal, provDeliveryVal, provOwnershipVal, provEvidenceVal, provModalityVal any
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
			hasThinkingInt := 0
			if e.HasThinking {
				hasThinkingInt = 1
			}
			isErrorInt := 0
			if e.IsError {
				isErrorInt = 1
			}
			exec(`INSERT INTO session_entry_bodies(body_id, session_id, body_digest, entry_index, harness, entry_type, role, timestamp_ms, content_preview, has_tool_use, tool_kind, tool_names_csv, has_thinking, is_error, raw_byte_length, tool_call_id, entry_id, depth, parent_index, tool_input, tool_output, part_type, source_entry_ref, prov_origin, prov_actor, prov_delivery, prov_ownership, prov_evidence, prov_input_modality)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				bodyID, string(sid), digest, e.EntryIndex, string(e.Harness), string(e.EntryType), string(e.Role),
				tsVal, previewVal, hasToolUseInt, toolKindVal, toolNamesVal, hasThinkingInt, isErrorInt,
				rawLenVal, toolCallIDVal, entryIDVal, e.Depth, parentIdxVal, toolInputVal, toolOutputVal,
				partTypeVal, string(e.SourceEntryRef), provOriginVal, provActorVal, provDeliveryVal, provOwnershipVal, provEvidenceVal, provModalityVal)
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
			if partID == 0 {
				seededMain = append(seededMain, e)
			}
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
				rawLen := len(text)
				insertEntry(partID, schema.SessionEntry{
					SessionID:      schema.SessionID(sid),
					EntryIndex:     i,
					Harness:        schema.Harness(tc.Harness),
					EntryType:      schema.EntryTypeText,
					Role:           role,
					TimestampMs:    int64Ptr(int64(1764000000000 + i*1000)),
					ContentPreview: strPtr(text),
					RawByteLength:  intPtr(rawLen),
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

		switch {
		case tc.EmptyAndDuplicateTurns:
			specs := []struct {
				role   schema.Role
				text   string
				origin schema.ContentOrigin
			}{
				{schema.RoleUser, "First user prompt with enough text", schema.ContentOriginSubmittedInput},
				{schema.RoleAssistant, "   ", schema.ContentOriginAgentOutput},
				{schema.RoleAssistant, "Working on the first task now", schema.ContentOriginAgentOutput},
				{schema.RoleAssistant, "Working on the first task now", schema.ContentOriginAgentOutput},
				{schema.RoleSystem, "ok", schema.ContentOriginAgentOutput},
				{schema.RoleUser, "Second user prompt with enough text", schema.ContentOriginSubmittedInput},
				{schema.RoleUser, "Second user prompt with enough text", schema.ContentOriginSubmittedInput},
				{schema.RoleAssistant, "Finished the second task cleanly", schema.ContentOriginAgentOutput},
			}
			for i, sp := range specs {
				rawLen := len(sp.text)
				insertEntry(0, schema.SessionEntry{
					SessionID:      schema.SessionID(sid),
					EntryIndex:     i,
					Harness:        schema.Harness(tc.Harness),
					EntryType:      schema.EntryTypeText,
					Role:           sp.role,
					TimestampMs:    int64Ptr(int64(1764000000000 + i*1000)),
					ContentPreview: strPtr(sp.text),
					RawByteLength:  intPtr(rawLen),
					EntryID:        strPtr(fmt.Sprintf("entry-%d", i)),
					Depth:          0,
					SourceEntryRef: schema.SourceEntryRef(fmt.Sprintf("ref-0-%d", i)),
					Provenance:     &schema.ContentProvenance{Origin: sp.origin},
				})
			}
		case tc.FoldedToolPattern:
			// 0: depth-0 user prompt (kept)
			insertEntry(0, schema.SessionEntry{
				SessionID:      schema.SessionID(sid),
				EntryIndex:     0,
				Harness:        schema.Harness(tc.Harness),
				EntryType:      schema.EntryTypeText,
				Role:           schema.RoleUser,
				TimestampMs:    int64Ptr(1764000000000),
				ContentPreview: strPtr("Please inspect the file"),
				RawByteLength:  intPtr(23),
				EntryID:        strPtr("entry-0"),
				Depth:          0,
				SourceEntryRef: "ref-0-0",
				Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
			})
			// 1: depth-0 assistant message with prose + tool_use child + representedClaudeTextBlock child (kept)
			insertEntry(0, schema.SessionEntry{
				SessionID:      schema.SessionID(sid),
				EntryIndex:     1,
				Harness:        schema.Harness(tc.Harness),
				EntryType:      schema.EntryTypeText,
				Role:           schema.RoleAssistant,
				TimestampMs:    int64Ptr(1764000001000),
				ContentPreview: strPtr("Checking the file now"),
				HasToolUse:     true,
				RawByteLength:  intPtr(21),
				EntryID:        strPtr("entry-1"),
				Depth:          0,
				SourceEntryRef: "ref-0-1",
				Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			})
			// 2: depth-1 assistant text sibling matching parent's ContentPreview (representedClaudeTextBlock -> SUPPRESSED)
			insertEntry(0, schema.SessionEntry{
				SessionID:      schema.SessionID(sid),
				EntryIndex:     2,
				Harness:        schema.Harness(tc.Harness),
				EntryType:      schema.EntryTypeText,
				Role:           schema.RoleAssistant,
				TimestampMs:    int64Ptr(1764000001001),
				ContentPreview: strPtr("Checking the file now"),
				RawByteLength:  intPtr(21),
				Depth:          1,
				ParentIndex:    intPtr(1),
				PartType:       strPtr("text"),
				SourceEntryRef: "ref-0-2",
				Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			})
			// 3: depth-1 assistant tool_use (FOLDED into 1)
			insertEntry(0, schema.SessionEntry{
				SessionID:      schema.SessionID(sid),
				EntryIndex:     3,
				Harness:        schema.Harness(tc.Harness),
				EntryType:      schema.EntryTypeToolUse,
				Role:           schema.RoleAssistant,
				TimestampMs:    int64Ptr(1764000001002),
				HasToolUse:     true,
				ToolKind:       kindPtr(schema.ToolCallKindRead),
				ToolNamesCSV:   strPtr("Read"),
				ToolCallID:     strPtr("call-1"),
				ToolInput:      strPtr(`{"file_path":"README.md"}`),
				RawByteLength:  intPtr(25),
				Depth:          1,
				ParentIndex:    intPtr(1),
				SourceEntryRef: "ref-0-3",
				Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			})
			// 4: depth-0 user wrapper of depth-1 tool_result (SUPPRESSED by foldEntries Pass 2)
			insertEntry(0, schema.SessionEntry{
				SessionID:      schema.SessionID(sid),
				EntryIndex:     4,
				Harness:        schema.Harness(tc.Harness),
				EntryType:      schema.EntryTypeText,
				Role:           schema.RoleUser,
				TimestampMs:    int64Ptr(1764000002000),
				ContentPreview: strPtr(""),
				RawByteLength:  intPtr(2),
				Depth:          0,
				SourceEntryRef: "ref-0-4",
				Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
			})
			// 5: depth-1 user tool_result (FOLDED)
			insertEntry(0, schema.SessionEntry{
				SessionID:      schema.SessionID(sid),
				EntryIndex:     5,
				Harness:        schema.Harness(tc.Harness),
				EntryType:      schema.EntryTypeToolResult,
				Role:           schema.RoleUser,
				TimestampMs:    int64Ptr(1764000002001),
				ToolCallID:     strPtr("call-1"),
				ToolOutput:     strPtr("README contents"),
				RawByteLength:  intPtr(15),
				Depth:          1,
				ParentIndex:    intPtr(4),
				SourceEntryRef: "ref-0-5",
				Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
			})
			// 6: depth-0 assistant final reply (kept)
			insertEntry(0, schema.SessionEntry{
				SessionID:      schema.SessionID(sid),
				EntryIndex:     6,
				Harness:        schema.Harness(tc.Harness),
				EntryType:      schema.EntryTypeText,
				Role:           schema.RoleAssistant,
				TimestampMs:    int64Ptr(1764000003000),
				ContentPreview: strPtr("All done."),
				RawByteLength:  intPtr(9),
				EntryID:        strPtr("entry-6"),
				Depth:          0,
				SourceEntryRef: "ref-0-6",
				Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
			})

		case tc.HeavyFoldingToolsPerReply > 0:
			idx := 0
			for turn := 0; turn < tc.TurnCount; turn++ {
				if turn%2 == 0 {
					text := fmt.Sprintf("user turn %d", turn)
					insertEntry(0, schema.SessionEntry{
						SessionID:      schema.SessionID(sid),
						EntryIndex:     idx,
						Harness:        schema.Harness(tc.Harness),
						EntryType:      schema.EntryTypeText,
						Role:           schema.RoleUser,
						TimestampMs:    int64Ptr(int64(1764000000000 + idx*100)),
						ContentPreview: strPtr(text),
						RawByteLength:  intPtr(len(text)),
						Depth:          0,
						SourceEntryRef: schema.SourceEntryRef(fmt.Sprintf("ref-0-%d", idx)),
						Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
					})
					idx++
					continue
				}
				parentIdx := idx
				text := fmt.Sprintf("assistant turn %d", turn)
				insertEntry(0, schema.SessionEntry{
					SessionID:      schema.SessionID(sid),
					EntryIndex:     idx,
					Harness:        schema.Harness(tc.Harness),
					EntryType:      schema.EntryTypeText,
					Role:           schema.RoleAssistant,
					TimestampMs:    int64Ptr(int64(1764000000000 + idx*100)),
					ContentPreview: strPtr(text),
					HasToolUse:     true,
					RawByteLength:  intPtr(len(text)),
					Depth:          0,
					SourceEntryRef: schema.SourceEntryRef(fmt.Sprintf("ref-0-%d", idx)),
					Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
				})
				idx++
				for k := 0; k < tc.HeavyFoldingToolsPerReply; k++ {
					callID := fmt.Sprintf("call-%d-%d", turn, k)
					insertEntry(0, schema.SessionEntry{
						SessionID:      schema.SessionID(sid),
						EntryIndex:     idx,
						Harness:        schema.Harness(tc.Harness),
						EntryType:      schema.EntryTypeToolUse,
						Role:           schema.RoleAssistant,
						TimestampMs:    int64Ptr(int64(1764000000000 + idx*100)),
						HasToolUse:     true,
						ToolKind:       kindPtr(schema.ToolCallKindRead),
						ToolNamesCSV:   strPtr("Read"),
						ToolCallID:     strPtr(callID),
						ToolInput:      strPtr(`{"file_path":"a.go"}`),
						RawByteLength:  intPtr(20),
						Depth:          1,
						ParentIndex:    intPtr(parentIdx),
						SourceEntryRef: schema.SourceEntryRef(fmt.Sprintf("ref-0-%d", idx)),
						Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginAgentOutput},
					})
					idx++
					wrapperIdx := idx
					insertEntry(0, schema.SessionEntry{
						SessionID:      schema.SessionID(sid),
						EntryIndex:     idx,
						Harness:        schema.Harness(tc.Harness),
						EntryType:      schema.EntryTypeText,
						Role:           schema.RoleUser,
						TimestampMs:    int64Ptr(int64(1764000000000 + idx*100)),
						ContentPreview: strPtr(""),
						RawByteLength:  intPtr(2),
						Depth:          0,
						SourceEntryRef: schema.SourceEntryRef(fmt.Sprintf("ref-0-%d", idx)),
						Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
					})
					idx++
					insertEntry(0, schema.SessionEntry{
						SessionID:      schema.SessionID(sid),
						EntryIndex:     idx,
						Harness:        schema.Harness(tc.Harness),
						EntryType:      schema.EntryTypeToolResult,
						Role:           schema.RoleUser,
						TimestampMs:    int64Ptr(int64(1764000000000 + idx*100)),
						ToolCallID:     strPtr(callID),
						ToolOutput:     strPtr("ok"),
						RawByteLength:  intPtr(2),
						Depth:          1,
						ParentIndex:    intPtr(wrapperIdx),
						SourceEntryRef: schema.SourceEntryRef(fmt.Sprintf("ref-0-%d", idx)),
						Provenance:     &schema.ContentProvenance{Origin: schema.ContentOriginSubmittedInput},
					})
					idx++
				}
			}

		default:
			insertPart(0, tc.TurnCount)
		}
	} else {
		for i := 0; i < tc.TurnCount; i++ {
			role := schema.RoleUser
			if i%2 == 1 {
				role = schema.RoleAssistant
			}
			text := fmt.Sprintf("v1-turn-%d content body", i)
			exec(`INSERT INTO session_entries(session_id, entry_index, provider, entry_type, role, timestamp_ms, content_preview, has_tool_use, has_thinking, is_error, raw_byte_length, depth)
VALUES(?, ?, ?, 'text', ?, ?, ?, 0, 0, 0, ?, 0)`,
				string(sid), i, tc.Harness, string(role), int64(1764000000000+i*1000), text, len(text))
			sum := sha256.Sum256([]byte(text))
			h := hex.EncodeToString(sum[:])
			exec(`INSERT INTO session_entry_full_content(session_id, entry_index, full_byte_length, full_sha256, preview_byte_length, preview_sha256, preview_is_full, chunk_count, captured_at_ms)
VALUES(?, ?, ?, ?, ?, ?, 1, 1, 1764000000000)`, string(sid), i, len(text), h, len(text), h)
			exec(`INSERT INTO session_entry_full_content_chunks(session_id, entry_index, chunk_index, byte_offset, byte_length, chunk_sha256, data)
VALUES(?, ?, 0, 0, ?, ?, ?)`, string(sid), i, len(text), h, []byte(text))
		}
	}

	if len(tc.Children) > 0 {
		for _, child := range tc.Children {
			exec(`INSERT INTO sessions(session_id, parent_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, indexed_at)
VALUES(?, ?, ?, 'host-1', ?, 'claude-opus-4-6', ?, ?, 1764000060000, '/tmp/child.jsonl', 'jsonl', 1764000060000)`,
				child.ID, string(sid), projHash, tc.Harness, child.StartMs, child.StartMs+30000)
			exec(`INSERT INTO session_captured_stats(session_id, turn_count, conversation_turn_count, tool_call_count, tokens_in, tokens_out, duration_ms, source, updated_at_ms)
VALUES(?, 4, 4, 0, 10, 10, 30000, 'derived', 1764000060000)`, child.ID)
		}
	} else {
		for i := 0; i < tc.ChildCount; i++ {
			childID := fmt.Sprintf("agent-%06x", i+1)
			exec(`INSERT INTO sessions(session_id, parent_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, indexed_at)
VALUES(?, ?, ?, 'host-1', ?, 'claude-opus-4-6', ?, ?, 1764000060000, '/tmp/child.jsonl', 'jsonl', 1764000060000)`,
				childID, string(sid), projHash, tc.Harness, int64(1764000000000+i*100), int64(1764000030000+i*100))
			exec(`INSERT INTO session_captured_stats(session_id, turn_count, conversation_turn_count, tool_call_count, tokens_in, tokens_out, duration_ms, source, updated_at_ms)
VALUES(?, 4, 4, 0, 10, 10, 30000, 'derived', 1764000060000)`, childID)
		}
	}
	return seededMain
}

func seedCorruptDigestSession(t *testing.T, dbPath string, sid ingest.SessionID, harness string) {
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
	genID := "gen-corrupt-001"
	badDigest := strings.Repeat("9", 64)
	exec(`INSERT INTO sessions(session_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, active_generation_id, session_entries_hash, indexed_at)
VALUES(?, ?, 'host-1', ?, 'claude-opus-4-6', 1764000000000, 1764000060000, 1764000060000, '/tmp/corrupt.jsonl', 'jsonl', ?, ?, 1764000060000)`,
		string(sid), projHash, harness, genID, strings.Repeat("c", 64))
	exec(`INSERT INTO session_generations(session_id, generation_id, schema_version, harness, model, version, ts_start, ts_end, source_format, project_hash, project_name, host_slug, content_hash, metadata_hash, redaction_applied, diagnostics_partial, completeness, source_evidence_digest, index_format_version, candidate_digest, installed_at_ms)
VALUES(?, ?, 2, ?, 'claude-opus-4-6', '1.0', 1764000000000, 1764000060000, 'jsonl', ?, 'peasant', 'local--repo', ?, ?, 1, 0, 'complete', ?, 2, ?, 1764000060000)`,
		string(sid), genID, harness, projHash, strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64), strings.Repeat("f", 64))
	exec(`INSERT INTO session_projection_sections(session_id, generation_id, partition_id, earlier_state) VALUES(?, ?, 0, NULL)`, string(sid), genID)
	exec(`INSERT INTO session_entry_bodies(body_id, session_id, body_digest, entry_index, harness, entry_type, role, timestamp_ms, content_preview, has_tool_use, has_thinking, is_error, raw_byte_length, depth, source_entry_ref)
VALUES((SELECT COALESCE(MAX(body_id), 1000000000) + 1 FROM session_entry_bodies), ?, ?, 0, ?, 'text', 'user', 1764000000000, 'corrupt text', 0, 0, 0, 12, 0, 'ref-0-0')`,
		string(sid), badDigest, harness)
	exec(`INSERT INTO session_generation_entries(session_id, generation_id, partition_id, entry_index, source_entry_ref, body_digest)
VALUES(?, ?, 0, 0, 'ref-0-0', ?)`, string(sid), genID, badDigest)
}
