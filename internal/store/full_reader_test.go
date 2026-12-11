package store_test

import (
	"context"
	_ "embed"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/full_read_budget_policy.yaml
var fullReadBudgetYAML []byte

//go:embed testdata/full_read_consistency.yaml
var fullReadConsistencyYAML []byte

type fullReadAction string

const (
	fullReadSnapshot         fullReadAction = "snapshot"
	fullReadCorruptChunk     fullReadAction = "corrupt_chunk"
	fullReadCancelChunk      fullReadAction = "cancel_chunk"
	fullReadCancelProjection fullReadAction = "cancel_projection"
	fullReadNegative         fullReadAction = "negative"
)

type fullReadFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name           string
		Action         fullReadAction
		Entries, Bytes int
		Budget         int64
		Pages          []int
	}
}

func loadFullReadFixtures(t *testing.T, data []byte) fullReadFixture {
	t.Helper()
	var f fullReadFixture
	if err := yaml.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, c := range f.Cases {
		if c.Name == "" || names[c.Name] {
			t.Fatal("empty or duplicate fixture name")
		}
		names[c.Name] = true
	}
	for _, name := range f.RequiredNames {
		if !names[name] {
			t.Fatalf("missing fixture %s", name)
		}
	}
	return f
}

func seedFullRead(t *testing.T, n, bytes int) (*store.Store, ingest.SessionID, []schema.SessionEntry, string) {
	t.Helper()
	path := storetest.CopyGoldenDB(t)
	s, err := store.Open(path, store.WithPoolSize(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Close()
	})
	id := ingest.SessionID("aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa")
	seedSession(t, s, string(id))
	text := strings.Repeat("x", bytes)
	entries := make([]schema.SessionEntry, n)
	for i := range entries {
		entries[i] = schema.SessionEntry{SessionID: id, EntryIndex: i, Role: schema.RoleAssistant, Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeText, ContentPreview: &text}
	}
	writeFull(t, s, id, entries, ingest.SessionEntryWriteReplaceAll)
	return s, id, entries, path
}

// The SQLite authorizer observes actual production SELECT compilation, without
// replacing the reader. entry_type identifies projection/page preparations
// (including SQLite range-query reauthorization). It cannot count executions
// of cached chunk statements; observeFullReadChunks observes those rows instead.
func observeFullReads(t *testing.T, s *store.Store, observe func(sqlite.Action)) {
	t.Helper()
	conn := takeConn(t, s.PoolForTest())
	if err := conn.SetAuthorizer(sqlite.AuthorizeFunc(func(a sqlite.Action) sqlite.AuthResult {
		observe(a)
		return sqlite.AuthResultOK
	})); err != nil {
		t.Fatal(err)
	}
	s.PoolForTest().Put(conn)
	t.Cleanup(func() {
		conn := takeConn(t, s.PoolForTest())
		_ = conn.SetAuthorizer(nil)
		s.PoolForTest().Put(conn)
	})
}

// observeFullReadChunks adds a transparent view over the fixture's real chunk
// table. Its scalar callback runs when SQLite reads each chunk's bytes, not
// when it prepares a statement. The reader, predicates, bytes and digests are
// unchanged, so caching cannot hide repeated hydration or later cancellation.
func observeFullReadChunks(t *testing.T, s *store.Store, observe func(int), observeManifest func()) {
	t.Helper()
	conn := takeConn(t, s.PoolForTest())
	defer s.PoolForTest().Put(conn)
	if err := conn.CreateFunction("observe_full_read_chunk", &sqlite.FunctionImpl{
		NArgs: 2, AllowIndirect: true,
		Scalar: func(_ sqlite.Context, args []sqlite.Value) (sqlite.Value, error) {
			observe(int(args[1].Int64()))
			return args[0], nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `ALTER TABLE session_entry_full_content_chunks RENAME TO full_read_observed_chunks`, nil); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `CREATE VIEW session_entry_full_content_chunks AS
SELECT session_id, entry_index, chunk_index, byte_offset, byte_length, chunk_sha256,
observe_full_read_chunk(data, chunk_index) AS data FROM full_read_observed_chunks`, nil); err != nil {
		t.Fatal(err)
	}
	if observeManifest == nil {
		return
	}
	if err := conn.CreateFunction("observe_full_read_manifest", &sqlite.FunctionImpl{
		NArgs: 1, AllowIndirect: true,
		Scalar: func(_ sqlite.Context, args []sqlite.Value) (sqlite.Value, error) {
			observeManifest()
			return args[0], nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `ALTER TABLE session_entry_full_content RENAME TO full_read_observed_manifests`, nil); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `CREATE VIEW session_entry_full_content AS
SELECT session_id, entry_index, full_byte_length, full_sha256, preview_byte_length, preview_sha256,
observe_full_read_manifest(preview_is_full) AS preview_is_full, chunk_count FROM full_read_observed_manifests`, nil); err != nil {
		t.Fatal(err)
	}
}

func TestFullReaderBudgetAndLinearVerification(t *testing.T) {
	t.Parallel()
	for _, f := range loadFullReadFixtures(t, fullReadBudgetYAML).Cases {
		t.Run(f.Name, func(t *testing.T) {
			s, id, want, _ := seedFullRead(t, f.Entries, f.Bytes)
			manifests, chunks := 0, 0
			observeFullReadChunks(t, s, func(index int) {
				if index == 0 {
					chunks++
				}
			}, func() {
				manifests++
			})
			got, capture, err := s.LoadFullSessionEntries(t.Context(), id, f.Budget)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) || capture.EntryCount != len(want) {
				t.Fatal("full entries changed")
			}
			// Each entry is verified, measured for paging, then hydrated.
			// A byte-limited page inspects the next manifest too; an entry-cap
			// boundary stops before that lookup. These are executed row reads,
			// so repeated verification cannot hide behind a cached statement.
			lookaheads := 0
			for _, size := range f.Pages[:len(f.Pages)-1] {
				if size < 100 {
					lookaheads++
				}
			}
			wantManifests := 3*len(want) + lookaheads
			if manifests != wantManifests {
				t.Fatalf("manifest inspections = %d, want %d (verification, page sizing, hydration and boundary lookahead)", manifests, wantManifests)
			}
			if chunks != len(want) {
				t.Fatalf("chunk hydrations = %d, want %d", chunks, len(want))
			}
			manifests, chunks = 0, 0
			from := 0
			var sizes []int
			for {
				page, err := s.ReadSessionEntries(t.Context(), id, ingest.SessionEntryReadOptions{Mode: ingest.SessionEntryReadFullContent, FromIndex: from, SoftMaxBytes: f.Budget})
				if err != nil {
					t.Fatal(err)
				}
				sizes = append(sizes, len(page.Entries))
				if page.NextIndex == nil {
					break
				}
				if *page.NextIndex <= from {
					t.Fatal("cursor failed to advance")
				}
				from = *page.NextIndex
			}
			if !reflect.DeepEqual(sizes, f.Pages) {
				t.Fatalf("page sizes %v, want %v", sizes, f.Pages)
			}
			wantManifests = len(want)*(len(f.Pages)+2) + lookaheads
			if manifests != wantManifests {
				t.Fatalf("standalone pages must each verify the session once, size their page, and hydrate their own entries: manifest inspections %d, want %d", manifests, wantManifests)
			}
			if chunks != len(want) {
				t.Fatalf("standalone pages repeated or omitted chunk hydration: %d, want %d", chunks, len(want))
			}
		})
	}
}

func TestFullReaderSnapshotCancellationAndRelease(t *testing.T) {
	for _, f := range loadFullReadFixtures(t, fullReadConsistencyYAML).Cases {
		t.Run(f.Name, func(t *testing.T) {
			s, id, want, path := seedFullRead(t, 3, 270000)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var writer *sqlite.Conn
			if f.Action == fullReadSnapshot {
				var err error
				writer, err = sqlite.OpenConn(path, sqlite.OpenReadWrite)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Close()
			}
			if f.Action == fullReadCorruptChunk {
				execContentSQL(t, s, `UPDATE session_entry_full_content_chunks SET chunk_sha256='0000000000000000000000000000000000000000000000000000000000000000' WHERE entry_index=2 AND chunk_index=1`)
			}
			triggered := false
			chunkQueries := 0
			observeFullReadChunks(t, s, func(index int) {
				if index == 0 {
					chunkQueries++
					if f.Action == fullReadCancelChunk && chunkQueries == 2 {
						triggered = true
						cancel()
					}
				}
			}, nil)
			observeFullReads(t, s, func(a sqlite.Action) {
				if a.Type() != sqlite.OpRead {
					return
				}
				if a.Table() == "session_entries" && a.Column() == "entry_type" && !triggered {
					// Capture SELECT has already executed, establishing the snapshot.
					if f.Action == fullReadSnapshot {
						triggered = true
						if err := sqlitex.ExecuteTransient(writer, `UPDATE session_entries SET tool_output='changed' WHERE session_id=?`, &sqlitex.ExecOptions{Args: []any{string(id)}}); err != nil {
							t.Error(err)
						}
					}
				}
				// Manifest preparation occurs inside the projection row callback,
				// after the semantic SELECT has begun stepping.
				if a.Table() == "session_entry_full_content" && f.Action == fullReadCancelProjection && !triggered {
					triggered = true
					cancel()
				}
			})
			budget := int64(1)
			if f.Action == fullReadNegative {
				budget = -1
			}
			got, _, err := s.LoadFullSessionEntries(ctx, id, budget)
			if f.Action == fullReadSnapshot {
				if !triggered || err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("snapshot mixed concurrent state: triggered=%v err=%v", triggered, err)
				}
				if _, _, err := s.LoadFullSessionEntries(t.Context(), id, 0); err == nil {
					t.Fatal("later read missed changed semantic projection")
				}
			} else {
				if err == nil || got != nil {
					t.Fatal("failure returned usable partial entries")
				}
				if strings.HasPrefix(string(f.Action), "cancel_") && (!triggered || !errors.Is(err, context.Canceled)) {
					t.Fatalf("expected cancellation: %v", err)
				}
			}
			// A bounded follow-up on a one-connection pool proves transaction cleanup.
			followup, stop := context.WithTimeout(t.Context(), time.Second)
			defer stop()
			if _, _, err := s.GetSessionContentCapture(followup, id); err != nil {
				t.Fatalf("connection was not released: %v", err)
			}
		})
	}
}

func TestFullReaderRejectsCorruptionAndReleasesPool(t *testing.T) {
	for _, f := range loadContentFixtures(t).Corruptions {
		t.Run(f.Name, func(t *testing.T) {
			s, id, _, _ := seedFullRead(t, 3, 270000)
			execContentSQL(t, s, f.SQL)
			entries, _, err := s.LoadFullSessionEntries(t.Context(), id, 1)
			if err == nil || entries != nil {
				t.Fatal("corrupt capture returned usable full entries")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, _, err := s.GetSessionContentCapture(ctx, id); err != nil {
				t.Fatalf("connection not released after corruption: %v", err)
			}
		})
	}
}
