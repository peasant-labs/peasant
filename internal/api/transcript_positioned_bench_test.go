package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	schemaroute "github.com/peasant-labs/schema/route"
)

func seedBenchSession(b *testing.B, turnCount, childCount int) (*store.Store, *api.Server, ingest.SessionID) {
	b.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(b.TempDir(), "bench.db")
	s, err := store.Open(dbPath)
	if err != nil {
		b.Fatalf("open bench store: %v", err)
	}
	b.Cleanup(func() { _ = s.Close() })

	sid := ingest.SessionID("99d59925-36bc-424c-a789-8be54d9702ba")
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		b.Fatalf("open sqlite conn: %v", err)
	}
	exec := func(q string, args ...any) {
		b.Helper()
		if err := sqlitex.ExecuteTransient(conn, q, &sqlitex.ExecOptions{Args: args}); err != nil {
			b.Fatalf("sql %q failed: %v", q, err)
		}
	}
	exec(`BEGIN`)
	projHash := strings.Repeat("a", 64)
	genID := "gen-bench-001"
	exec(`INSERT OR IGNORE INTO host_slugs(opaque_id, host_slug, git_remote) VALUES('host-1', 'local--repo', 'github.com/peasant-labs/peasant')`)
	exec(`INSERT OR IGNORE INTO projects(project_hash, canonical_cwd, canonical_remote) VALUES(?, '/repo/peasant', 'github.com/peasant-labs/peasant')`, projHash)
	exec(`INSERT INTO sessions(session_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, active_generation_id, session_entries_hash, indexed_at, index_format_version)
VALUES(?, ?, 'host-1', 'claude-code', 'claude-opus-4-6', 1764000000000, 1764000060000, 1764000060000, '/tmp/bench.jsonl', 'jsonl', ?, ?, 1764000060000, 2)`,
		string(sid), projHash, genID, strings.Repeat("c", 64))
	exec(`INSERT INTO session_captured_stats(session_id, turn_count, conversation_turn_count, tool_call_count, tokens_in, tokens_out, duration_ms, source, updated_at_ms)
VALUES(?, ?, ?, 0, 100000, 50000, 600000, 'derived', 1764000060000)`, string(sid), turnCount, turnCount)
	exec(`INSERT INTO session_metrics(session_id, turn_count, title, total_tokens, input_tokens, output_tokens, tool_calls, duration_minutes)
VALUES(?, ?, 'Large synthetic session', 150000, 100000, 50000, 0, 10.0)`, string(sid), turnCount)
	exec(`INSERT INTO session_generations(session_id, generation_id, schema_version, harness, model, version, ts_start, ts_end, source_format, project_hash, project_name, host_slug, content_hash, metadata_hash, redaction_applied, diagnostics_partial, completeness, source_evidence_digest, index_format_version, candidate_digest, installed_at_ms)
VALUES(?, ?, 2, 'claude-code', 'claude-opus-4-6', '1.0', 1764000000000, 1764000060000, 'jsonl', ?, 'peasant', 'local--repo', ?, ?, 1, 1, 'complete', ?, 2, ?, 1764000060000)`,
		string(sid), genID, projHash, strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64), strings.Repeat("f", 64))
	exec(`INSERT INTO session_projection_sections(session_id, generation_id, partition_id, earlier_state) VALUES(?, ?, 0, NULL)`, string(sid), genID)

	bodyText := strings.Repeat("synthetic transcript turn content ", 25) // ~850 bytes per turn -> ~8.5 MB for 10k turns
	contentSum := sha256.Sum256([]byte(bodyText))
	contentDigest := hex.EncodeToString(contentSum[:])
	exec(`INSERT OR IGNORE INTO session_content(session_id, digest, byte_length) VALUES(?, ?, ?)`, string(sid), contentDigest, len(bodyText))
	exec(`INSERT OR IGNORE INTO session_content_chunks(session_id, digest, chunk_index, data) VALUES(?, ?, 0, ?)`, string(sid), contentDigest, []byte(bodyText))

	bodyStmt, _, err := conn.PrepareTransient(`INSERT INTO session_entry_bodies(body_id, session_id, body_digest, entry_index, harness, entry_type, role, timestamp_ms, content_preview, has_tool_use, has_thinking, is_error, raw_byte_length, entry_id, depth, source_entry_ref, prov_origin)
VALUES(?, ?, ?, ?, 'claude-code', 'text', ?, ?, ?, 0, 0, 0, ?, ?, 0, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare body stmt: %v", err)
	}
	mapStmt, _, err := conn.PrepareTransient(`INSERT INTO session_generation_entries(session_id, generation_id, partition_id, entry_index, source_entry_ref, body_digest)
VALUES(?, ?, 0, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare map stmt: %v", err)
	}
	gcStmt, _, err := conn.PrepareTransient(`INSERT INTO session_generation_content(session_id, generation_id, source_entry_ref, digest) VALUES(?, ?, ?, ?)`)
	if err != nil {
		b.Fatalf("prepare gc stmt: %v", err)
	}

	for i := 0; i < turnCount; i++ {
		role := "user"
		prov := "submitted_input"
		if i%2 == 1 {
			role = "assistant"
			prov = "agent_output"
		}
		digest := fmt.Sprintf("%064x", i+1)
		ref := fmt.Sprintf("ref-%d", i)
		entryID := fmt.Sprintf("entry-%d", i)

		bodyStmt.Reset()
		bodyStmt.BindInt64(1, int64(store.BodyRowIDBase)+int64(i)+1)
		bodyStmt.BindText(2, string(sid))
		bodyStmt.BindText(3, digest)
		bodyStmt.BindInt64(4, int64(i))
		bodyStmt.BindText(5, role)
		bodyStmt.BindInt64(6, int64(1764000000000+i*1000))
		bodyStmt.BindText(7, bodyText[:120])
		bodyStmt.BindInt64(8, int64(len(bodyText)))
		bodyStmt.BindText(9, entryID)
		bodyStmt.BindText(10, ref)
		bodyStmt.BindText(11, prov)
		if _, err := bodyStmt.Step(); err != nil {
			b.Fatalf("insert body %d: %v", i, err)
		}

		mapStmt.Reset()
		mapStmt.BindText(1, string(sid))
		mapStmt.BindText(2, genID)
		mapStmt.BindInt64(3, int64(i))
		mapStmt.BindText(4, ref)
		mapStmt.BindText(5, digest)
		if _, err := mapStmt.Step(); err != nil {
			b.Fatalf("insert map %d: %v", i, err)
		}

		gcStmt.Reset()
		gcStmt.BindText(1, string(sid))
		gcStmt.BindText(2, genID)
		gcStmt.BindText(3, ref)
		gcStmt.BindText(4, contentDigest)
		if _, err := gcStmt.Step(); err != nil {
			b.Fatalf("insert gc %d: %v", i, err)
		}
	}
	_ = bodyStmt.Finalize()
	_ = mapStmt.Finalize()
	_ = gcStmt.Finalize()

	for i := 0; i < childCount; i++ {
		childID := fmt.Sprintf("agent-%06x", i+1)
		exec(`INSERT INTO sessions(session_id, parent_id, project_hash, opaque_host_id, model_harness, model_id, start_ms, end_ms, ingested_ms, source_path, source_format, indexed_at, index_format_version)
VALUES(?, ?, ?, 'host-1', 'claude-code', 'claude-opus-4-6', ?, ?, 1764000060000, '/tmp/child.jsonl', 'jsonl', 1764000060000, 2)`,
			childID, string(sid), projHash, int64(1764000000000+i*100), int64(1764000030000+i*100))
		exec(`INSERT INTO session_captured_stats(session_id, turn_count, conversation_turn_count, tool_call_count, tokens_in, tokens_out, duration_ms, source, updated_at_ms)
VALUES(?, 4, 4, 0, 10, 10, 30000, 'derived', 1764000060000)`, childID)
	}
	exec(`COMMIT`)
	_ = conn.Close()

	srv := api.NewServer(api.ServerConfig{
		Port:     0,
		Provider: api.NewStoreDataProvider(s, sessionvisibility.Browsing()),
		Store:    s,
	})
	if err := srv.Listen(ctx); err != nil {
		b.Fatalf("bench server listen: %v", err)
	}
	go func() { _ = srv.Serve(ctx) }()
	b.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	return s, srv, sid
}

func BenchmarkSessionDetailHeader(b *testing.B) {
	s, _, sid := seedBenchSession(b, 10000, 50)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		header, err := s.ReadSessionDetailHeader(ctx, sid)
		if err != nil || header == nil {
			b.Fatalf("ReadSessionDetailHeader: %v", err)
		}
	}
}

func BenchmarkFirstPageOutlines(b *testing.B) {
	_, srv, sid := seedBenchSession(b, 10000, 50)
	outlinePath, _ := schemaroute.LocalGetSessionTranscriptOutlinePath(string(sid))
	url := "http://" + srv.Addr().String() + outlinePath + "?limit=50"
	client := &http.Client{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := client.Get(url)
		if err != nil {
			b.Fatalf("GET outline: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("GET outline status = %d", resp.StatusCode)
		}
	}
}

func BenchmarkPositionedDirectory(b *testing.B) {
	_, srv, sid := seedBenchSession(b, 10000, 50)
	segmentsPath, _ := schemaroute.LocalGetSessionTranscriptSegmentsPath(string(sid))
	url := "http://" + srv.Addr().String() + segmentsPath + "?v=2"
	client := &http.Client{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := client.Get(url)
		if err != nil {
			b.Fatalf("GET directory: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("GET directory status = %d", resp.StatusCode)
		}
	}
}

func BenchmarkPositionedSegment0(b *testing.B) {
	_, srv, sid := seedBenchSession(b, 10000, 50)
	seg0Path, _ := schemaroute.LocalGetSessionTranscriptSegmentPath(string(sid), 0)
	url := "http://" + srv.Addr().String() + seg0Path + "?v=2"
	client := &http.Client{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := client.Get(url)
		if err != nil {
			b.Fatalf("GET segment 0: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("GET segment 0 status = %d", resp.StatusCode)
		}
	}
}
