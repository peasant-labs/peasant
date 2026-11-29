package store_test

import (
	"context"
	_ "embed"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/harvester_stale.yaml
var harvesterStaleYAML []byte

type harvesterStaleFixtures struct {
	Cases []struct {
		Name     string                 `yaml:"name"`
		Targets  map[ingest.Harness]int `yaml:"targets"`
		Expected []string               `yaml:"expected"`
	} `yaml:"cases"`
	Sessions []struct {
		Name    string           `yaml:"name"`
		ID      ingest.SessionID `yaml:"id"`
		Harness ingest.Harness   `yaml:"harness"`
		Version int              `yaml:"version"`
	} `yaml:"sessions"`
	Writes []struct {
		Name     string `yaml:"name"`
		Previous int    `yaml:"previous"`
		Next     int    `yaml:"next"`
		Error    bool   `yaml:"error"`
	} `yaml:"writes"`
	ManagedOpenCodeCases        []managedOpenCodeCase `yaml:"managed_opencode_cases"`
	ManagedOpenCodeAdapterCases []managedOpenCodeCase `yaml:"managed_opencode_adapter_cases"`
	IncompleteNewCases          []struct {
		Name     string `yaml:"name"`
		Sessions []struct {
			Name             string           `yaml:"name"`
			ID               ingest.SessionID `yaml:"id"`
			Version          int              `yaml:"version"`
			Completeness     string           `yaml:"completeness"`
			TranscriptOrigin int              `yaml:"transcript_origin"`
		} `yaml:"sessions"`
		Expected []string `yaml:"expected"`
	} `yaml:"incomplete_new_cases"`
}

type managedOpenCodeCase struct {
	Name     string `yaml:"name"`
	Sessions []struct {
		Name             string           `yaml:"name"`
		ID               ingest.SessionID `yaml:"id"`
		Version          int              `yaml:"version"`
		TranscriptOrigin int              `yaml:"transcript_origin"`
		// NoCaptureRow stores the session without a session_content_captures row.
		NoCaptureRow bool `yaml:"no_capture_row"`
	} `yaml:"sessions"`
	Expected []string `yaml:"expected"`
}

func loadHarvesterStaleFixtures(t *testing.T) harvesterStaleFixtures {
	t.Helper()
	var fixtures harvesterStaleFixtures
	if err := yaml.Unmarshal(harvesterStaleYAML, &fixtures); err != nil {
		t.Fatal(err)
	}
	names := make(map[string]bool)
	for _, fixture := range fixtures.Cases {
		names[fixture.Name] = true
	}
	for _, fixture := range fixtures.Writes {
		names[fixture.Name] = true
	}
	for _, fixture := range fixtures.ManagedOpenCodeCases {
		names[fixture.Name] = true
		for _, session := range fixture.Sessions {
			if _, err := ingest.NewTranscriptOrigin(session.TranscriptOrigin); err != nil {
				t.Fatalf("harvester stale fixture %q invalid transcript_origin %d: %v", fixture.Name, session.TranscriptOrigin, err)
			}
		}
	}
	for _, fixture := range fixtures.ManagedOpenCodeAdapterCases {
		names[fixture.Name] = true
		for _, session := range fixture.Sessions {
			if _, err := ingest.NewTranscriptOrigin(session.TranscriptOrigin); err != nil {
				t.Fatalf("harvester stale fixture %q invalid transcript_origin %d: %v", fixture.Name, session.TranscriptOrigin, err)
			}
		}
	}
	for _, fixture := range fixtures.IncompleteNewCases {
		names[fixture.Name] = true
		for _, session := range fixture.Sessions {
			if _, err := ingest.NewTranscriptOrigin(session.TranscriptOrigin); err != nil {
				t.Fatalf("harvester stale fixture %q invalid transcript_origin %d: %v", fixture.Name, session.TranscriptOrigin, err)
			}
		}
	}
	for _, name := range []string{"bump_only_opencode", "baseline_preserves_current", "explicit_claude_scope", "no_registered_indexers", "refuse_older_parser", "preserve_equal_parser", "advance_current_parser", "legacy_sorts_ahead_of_current_at_21", "legacy_behind_baseline_selected", "unknown_origin_settles_at_baseline", "current_at_managed_target_settles", "adapter_legacy_settles_at_baseline_5_current_needs_6", "adapter_legacy_behind_baseline_selected", "adapter_unknown_origin_settles_at_baseline", "running_incomplete_new_excluded"} {
		if !names[name] {
			t.Fatalf("missing required harvester store fixture %q", name)
		}
	}
	return fixtures
}

func TestStore_HarvesterStaleSelection(t *testing.T) {
	t.Parallel()
	fixtures := loadHarvesterStaleFixtures(t)
	for _, fixture := range fixtures.Cases {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := context.Background()
			byID := make(map[ingest.SessionID]string)
			for _, session := range fixtures.Sessions {
				entry := makeStoreEntry(t, string(session.ID), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "fixture-project", session.Harness, 1700000000000, 0, 0)
				if err := s.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
					t.Fatal(err)
				}
				if err := s.UpdateIndexState(ctx, session.ID, session.Version, 1700000001000); err != nil {
					t.Fatal(err)
				}
				byID[session.ID] = session.Name
			}
			targets := make(map[ingest.Harness]ingest.HarvesterVersions)
			for harness, version := range fixture.Targets {
				targets[harness] = ingest.HarvesterVersions{AdapterVersion: 1, IndexerVersion: version, IndexVersion: 1}
			}
			ids, err := s.ListStaleIndexSessions(ctx, targets, ingest.AllStoredSessions())
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(ids))
			for _, id := range ids {
				got = append(got, byID[id])
			}
			slices.Sort(got)
			if !slices.Equal(got, fixture.Expected) {
				t.Fatalf("stale sessions = %v, want %v", got, fixture.Expected)
			}
		})
	}
}

func TestStore_HarvesterWriterPreservesFutureParser(t *testing.T) {
	t.Parallel()
	for _, fixture := range loadHarvesterStaleFixtures(t).Writes {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := context.Background()
			sid := ingest.SessionID("99999999-9999-4999-8999-999999999999")
			seedSession(t, s, string(sid))
			before := s.IndexSessionEntryBatch(ctx, []ingest.SessionEntryWrite{{SessionID: sid, Result: indexformat.V1{Entries: batchTestEntries(sid, "last-good", 1)}, IndexVersion: 1, IndexerVersion: fixture.Previous, IndexedAtMs: 1700000001000}})
			assertBatchResult(t, before, 0, sid, true)
			hash := sessionEntriesHash(t, s, sid)
			after := s.IndexSessionEntryBatch(ctx, []ingest.SessionEntryWrite{{SessionID: sid, Result: indexformat.V1{Entries: batchTestEntries(sid, "replacement", 1)}, IndexVersion: 1, IndexerVersion: fixture.Next, IndexedAtMs: 1700000002000}})
			assertBatchResult(t, after, 0, sid, !fixture.Error)
			if fixture.Error {
				assertIndexState(t, s, sid, fixture.Previous, 1700000001000)
				assertEntryContent(t, s, sid, "last-good-0")
				if sessionEntriesHash(t, s, sid) != hash {
					t.Fatal("refused downgrade changed entry hash")
				}
			} else {
				assertIndexState(t, s, sid, fixture.Next, 1700000002000)
				assertEntryContent(t, s, sid, "replacement-0")
			}
		})
	}
}

func TestStore_ListStaleIndexSessions_ManagedOpenCodeOrigin(t *testing.T) {
	t.Parallel()
	fixtures := loadHarvesterStaleFixtures(t)
	targets := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
	for _, fixture := range fixtures.ManagedOpenCodeCases {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := context.Background()
			byID := make(map[ingest.SessionID]string, len(fixture.Sessions))
			conn, err := s.Pool().Take(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Pool().Put(conn)
			for _, session := range fixture.Sessions {
				entry := makeStoreEntry(t, string(session.ID), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "fixture-project", ingest.HarnessOpenCode, 1700000000000, 0, 0)
				if err := s.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
					t.Fatal(err)
				}
				if err := s.UpdateIndexState(ctx, session.ID, session.Version, 1700000001000); err != nil {
					t.Fatal(err)
				}
				if session.NoCaptureRow {
					byID[session.ID] = session.Name
					continue
				}
				if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_content_captures(session_id, status, source_authority, transcript_origin, capture_format, entry_count, content_row_count, full_capture_sha256, captured_at_ms, publication_capture_revision) VALUES (?, 'complete', 'new_ingest', ?, 'full', 0, 0, ?, 1, 1)`, &sqlitex.ExecOptions{
					Args: []any{string(session.ID), session.TranscriptOrigin, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
				}); err != nil {
					t.Fatal(err)
				}
				byID[session.ID] = session.Name
			}
			ids, err := s.ListStaleIndexSessions(ctx, targets, ingest.AllStoredSessions())
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(ids))
			for _, id := range ids {
				got = append(got, byID[id])
			}
			if !slices.Equal(got, fixture.Expected) {
				t.Fatalf("stale sessions = %v, want %v", got, fixture.Expected)
			}
		})
	}
}

func TestStore_ListStaleAdapterSessions_ManagedOpenCodeOrigin(t *testing.T) {
	t.Parallel()
	fixtures := loadHarvesterStaleFixtures(t)
	targets := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
	for _, fixture := range fixtures.ManagedOpenCodeAdapterCases {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := context.Background()
			byID := make(map[ingest.SessionID]string, len(fixture.Sessions))
			conn, err := s.Pool().Take(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Pool().Put(conn)
			for _, session := range fixture.Sessions {
				entry := makeStoreEntry(t, string(session.ID), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "fixture-project", ingest.HarnessOpenCode, 1700000000000, 0, 0)
				if err := s.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
					t.Fatal(err)
				}
				if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET adapter_version = ? WHERE session_id = ?`, &sqlitex.ExecOptions{
					Args: []any{session.Version, string(session.ID)},
				}); err != nil {
					t.Fatal(err)
				}
				if !session.NoCaptureRow {
					if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_content_captures(session_id, status, source_authority, transcript_origin, capture_format, entry_count, content_row_count, full_capture_sha256, captured_at_ms, publication_capture_revision) VALUES (?, 'complete', 'new_ingest', ?, 'full', 0, 0, ?, 1, 1)`, &sqlitex.ExecOptions{
						Args: []any{string(session.ID), session.TranscriptOrigin, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
					}); err != nil {
						t.Fatal(err)
					}
				}
				byID[session.ID] = session.Name
			}
			ids, err := s.ListStaleAdapterSessions(ctx, targets, nil, ingest.AllStoredSessions())
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(ids))
			for _, id := range ids {
				got = append(got, byID[id])
			}
			slices.Sort(got)
			expected := append([]string(nil), fixture.Expected...)
			slices.Sort(expected)
			if !slices.Equal(got, expected) {
				t.Fatalf("stale adapter sessions = %v, want %v", got, expected)
			}
		})
	}
}

func TestStore_ListStaleIndexSessions_IncompleteNew(t *testing.T) {
	t.Parallel()
	fixtures := loadHarvesterStaleFixtures(t)
	targets := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
	for _, fixture := range fixtures.IncompleteNewCases {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			ctx := context.Background()
			byID := make(map[ingest.SessionID]string, len(fixture.Sessions))
			conn, err := s.Pool().Take(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Pool().Put(conn)
			for _, session := range fixture.Sessions {
				entry := makeStoreEntry(t, string(session.ID), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "fixture-project", ingest.HarnessOpenCode, 1700000000000, 0, 0)
				if err := s.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
					t.Fatal(err)
				}
				genID := "gen_" + session.Name
				digest := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
				if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_generations(session_id, generation_id, schema_version, harness, model, version, ts_start, ts_end, source_format, project_hash, project_name, host_slug, content_hash, metadata_hash, redaction_applied, completeness, source_evidence_digest, index_format_version, candidate_digest, installed_at_ms) VALUES (?, ?, 9, 'opencode', 'm', 'v', 1, 2, 'opencode_sqlite', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'fixture-project', 'host', ?, ?, 0, ?, ?, 2, ?, 1)`, &sqlitex.ExecOptions{
					Args: []any{string(session.ID), genID, digest, digest, session.Completeness, digest, digest},
				}); err != nil {
					t.Fatal(err)
				}
				if err := sqlitex.ExecuteTransient(conn, `UPDATE sessions SET index_version = ?, active_generation_id = ?, artifact_hash = ? WHERE session_id = ?`, &sqlitex.ExecOptions{
					Args: []any{session.Version, genID, digest, string(session.ID)},
				}); err != nil {
					t.Fatal(err)
				}
				if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_content_captures(session_id, status, source_authority, transcript_origin, capture_format, entry_count, content_row_count, full_capture_sha256, captured_at_ms, publication_capture_revision) VALUES (?, 'incomplete', 'new_ingest', ?, 'preview_only', 0, 0, NULL, 1, 1)`, &sqlitex.ExecOptions{
					Args: []any{string(session.ID), session.TranscriptOrigin},
				}); err != nil {
					t.Fatal(err)
				}
				byID[session.ID] = session.Name
			}
			expected := append([]string(nil), fixture.Expected...)
			slices.Sort(expected)

			staleIDs, err := s.ListStaleIndexSessions(ctx, targets, ingest.AllStoredSessions())
			if err != nil {
				t.Fatal(err)
			}
			gotStale := make([]string, 0, len(staleIDs))
			for _, id := range staleIDs {
				gotStale = append(gotStale, byID[id])
			}
			slices.Sort(gotStale)
			if !slices.Equal(gotStale, expected) {
				t.Fatalf("stale index sessions = %v, want %v", gotStale, expected)
			}

			repairIDs, err := s.ListSessionsNeedingRepair(ctx, targets, ingest.AllStoredSessions())
			if err != nil {
				t.Fatal(err)
			}
			gotRepair := make([]string, 0, len(repairIDs))
			for _, id := range repairIDs {
				gotRepair = append(gotRepair, byID[id])
			}
			slices.Sort(gotRepair)
			if !slices.Equal(gotRepair, expected) {
				t.Fatalf("repair sessions = %v, want %v", gotRepair, expected)
			}
		})
	}
}
