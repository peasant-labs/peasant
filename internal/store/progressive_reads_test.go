package store_test

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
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

type metadataOnlyReadsCase struct {
	Name                  string          `yaml:"name"`
	Harness               string          `yaml:"harness"`
	Mode                  testStorageMode `yaml:"mode"`
	EarlierState          string          `yaml:"earlier_state"`
	EarlierTurns          int             `yaml:"earlier_turns"`
	TurnCount             int             `yaml:"turn_count"`
	ChildCount            int             `yaml:"child_count"`
	DiagnosticsPartial    bool            `yaml:"diagnostics_partial"`
	CompactionAt          int             `yaml:"compaction_at"`
	SubagentAt            int             `yaml:"subagent_at"`
	OutlineLimit          int             `yaml:"outline_limit"`
	WantBlobReads         int64           `yaml:"want_blob_reads"`
	WantMainRows          int             `yaml:"want_main_rows"`
	WantHistorySections   int             `yaml:"want_history_sections"`
	WantHistoryRows       int             `yaml:"want_history_rows"`
	WantResumeBoundaryPos int             `yaml:"want_resume_boundary_pos"`
}

func TestMetadataOnlyProgressiveReads(t *testing.T) {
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
			seedProgressiveTestSession(t, dbPath, sid, tc)
			s.ResetBlobReadCount()

			header, err := s.ReadSessionDetailHeader(ctx, sid)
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
			if header.ChildSessionCount == nil || *header.ChildSessionCount != tc.ChildCount {
				t.Fatalf("header.ChildSessionCount = %v, want %d", header.ChildSessionCount, tc.ChildCount)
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

			cut, err := s.ReadPartitionCutMetadata(ctx, sid)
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
			if got := s.BlobReadCount(); got != tc.WantBlobReads {
				t.Fatalf("BlobReadCount = %d, want %d (zero blob reads)", got, tc.WantBlobReads)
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

func seedProgressiveTestSession(t *testing.T, dbPath string, sid ingest.SessionID, tc metadataOnlyReadsCase) {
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

		bodyID := int64(store.BodyRowIDBase)
		insertPart := func(partID, count int) {
			for i := 0; i < count; i++ {
				bodyID++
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
				sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s", partID, i, text)))
				digest := hex.EncodeToString(sum[:])
				ref := fmt.Sprintf("ref-%d-%d", partID, i)
				exec(`INSERT INTO session_entry_bodies(body_id, session_id, body_digest, entry_index, harness, entry_type, role, timestamp_ms, content_preview, has_tool_use, has_thinking, is_error, raw_byte_length, entry_id, depth, source_entry_ref, prov_origin)
VALUES(?, ?, ?, ?, ?, 'text', ?, ?, ?, 0, 0, 0, ?, ?, 0, ?, ?)`,
					bodyID, string(sid), digest, i, tc.Harness, string(role), int64(1764000000000+i*1000), text, len(text), fmt.Sprintf("entry-%d", i), ref, string(provOrigin))
				exec(`INSERT INTO session_generation_entries(session_id, generation_id, partition_id, entry_index, source_entry_ref, body_digest)
VALUES(?, ?, ?, ?, ?, ?)`, string(sid), genID, partID, i, ref, digest)
				contentSum := sha256.Sum256([]byte(text))
				contentDigest := hex.EncodeToString(contentSum[:])
				exec(`INSERT OR IGNORE INTO session_content(session_id, digest, byte_length) VALUES(?, ?, ?)`, string(sid), contentDigest, len(text))
				exec(`INSERT OR IGNORE INTO session_content_chunks(session_id, digest, chunk_index, data) VALUES(?, ?, 0, ?)`, string(sid), contentDigest, []byte(text))
				exec(`INSERT INTO session_generation_content(session_id, generation_id, source_entry_ref, digest) VALUES(?, ?, ?, ?)`, string(sid), genID, ref, contentDigest)
			}
		}

		if tc.EarlierState != "" && tc.EarlierTurns > 0 {
			exec(`INSERT INTO session_projection_sections(session_id, generation_id, partition_id, earlier_state) VALUES(?, ?, 1, ?)`, string(sid), genID, tc.EarlierState)
			insertPart(1, tc.EarlierTurns)
		}
		insertPart(0, tc.TurnCount)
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
