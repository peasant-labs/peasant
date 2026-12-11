package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

const (
	codexSessionIndexFilename = "session_index.jsonl"
	strikeMetaSidecarSuffix   = ".meta.json"
)

//go:embed testdata/session_native_name.yaml
var sessionNativeNameYAML []byte

type stripReminderCase struct {
	Name  string `yaml:"name"`
	Input string `yaml:"input"`
	Want  string `yaml:"want"`
}

type claudeReminderCase struct {
	Name                     string   `yaml:"name"`
	LongReminderPaddingBytes int      `yaml:"longReminderPaddingBytes"`
	Blocks                   []string `yaml:"blocks"`
	WantRole                 string   `yaml:"wantRole"`
	WantPreviewContains      string   `yaml:"wantPreviewContains"`
}

type nativeTitleCase struct {
	Name            string `yaml:"name"`
	Harness         string `yaml:"harness"`
	OpenCodeSQLite  bool   `yaml:"openCodeSqlite"`
	Transcript      string `yaml:"transcript"`
	DiscoveredTitle string `yaml:"discoveredTitle"`
	DiscoveredSlug  string `yaml:"discoveredSlug"`
	CodexThreadName string `yaml:"codexThreadName"`
	WantPresent     bool   `yaml:"wantPresent"`
	WantName        string `yaml:"wantName"`
	WantMaxEntries  int    `yaml:"wantMaxEntries"`
}

func loadSessionNativeNameFixture(t *testing.T) (
	[]stripReminderCase,
	[]claudeReminderCase,
	[]nativeTitleCase,
) {
	t.Helper()
	var doc struct {
		RequiredNames               []string             `yaml:"requiredNames"`
		Cases                       []stripReminderCase  `yaml:"cases"`
		RequiredClaudeReminderNames []string             `yaml:"requiredClaudeReminderNames"`
		ClaudeReminderCases         []claudeReminderCase `yaml:"claudeReminderCases"`
		RequiredNativeTitleNames    []string             `yaml:"requiredNativeTitleNames"`
		NativeTitleCases            []nativeTitleCase    `yaml:"nativeTitleCases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(sessionNativeNameYAML, &doc); err != nil {
		t.Fatal(err)
	}
	assertExactCaseSet := func(names []string, required []string, label string) {
		if len(names) != len(required) {
			t.Fatalf("%s count=%d want=%d", label, len(names), len(required))
		}
		seen := make(map[string]bool, len(names))
		for _, name := range names {
			if seen[name] {
				t.Fatalf("%s duplicate case %q", label, name)
			}
			seen[name] = true
		}
		for _, req := range required {
			if !seen[req] {
				t.Fatalf("%s missing required case %q", label, req)
			}
		}
	}
	stripNames := make([]string, 0, len(doc.Cases))
	for _, tc := range doc.Cases {
		stripNames = append(stripNames, tc.Name)
	}
	assertExactCaseSet(stripNames, doc.RequiredNames, "cases")
	claudeNames := make([]string, 0, len(doc.ClaudeReminderCases))
	for _, tc := range doc.ClaudeReminderCases {
		claudeNames = append(claudeNames, tc.Name)
	}
	assertExactCaseSet(claudeNames, doc.RequiredClaudeReminderNames, "claudeReminderCases")
	nativeNames := make([]string, 0, len(doc.NativeTitleCases))
	for _, tc := range doc.NativeTitleCases {
		nativeNames = append(nativeNames, tc.Name)
	}
	assertExactCaseSet(nativeNames, doc.RequiredNativeTitleNames, "nativeTitleCases")
	return doc.Cases, doc.ClaudeReminderCases, doc.NativeTitleCases
}

func TestStripLeadingSystemRemindersAndNativeSessionNames(t *testing.T) {
	t.Parallel()
	stripCases, claudeCases, nativeCases := loadSessionNativeNameFixture(t)

	t.Run("strip_leading_system_reminders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range stripCases {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				if got := ingest.StripLeadingSystemReminders(tc.Input); got != tc.Want {
					t.Fatalf("StripLeadingSystemReminders(%q) = %q, want %q", tc.Input, got, tc.Want)
				}
			})
		}
	})

	t.Run("claude_multi_block_system_reminders", func(t *testing.T) {
		t.Parallel()
		type claudeBlockFixture struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		type claudeMessageFixture struct {
			Role    string               `json:"role"`
			Content []claudeBlockFixture `json:"content"`
		}
		type claudeUserLineFixture struct {
			Type    string               `json:"type"`
			UUID    string               `json:"uuid"`
			Message claudeMessageFixture `json:"message"`
		}
		for _, tc := range claudeCases {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				blocks := make([]claudeBlockFixture, 0, len(tc.Blocks))
				for _, raw := range tc.Blocks {
					text := raw
					if text == "LONG_REMINDER" {
						text = ingest.TagSystemReminder + strings.Repeat("r", tc.LongReminderPaddingBytes) + ingest.TagSystemReminderClose
					}
					blocks = append(blocks, claudeBlockFixture{Type: "text", Text: text})
				}
				payload, err := json.Marshal(claudeUserLineFixture{
					Type:    "user",
					UUID:    "u-1",
					Message: claudeMessageFixture{Role: "user", Content: blocks},
				})
				if err != nil {
					t.Fatal(err)
				}
				sid := ingest.SessionID(testutil.TestSessionUUID)
				idx := ingest.NewClaudeIndexer(testutil.NewMemFS())
				entries, err := idx.IndexTranscriptBytes(t.Context(), ingest.DiscoveredSession{SessionID: sid, Harness: ingest.HarnessClaudeCode}, payload)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 1 {
					t.Fatalf("entries len=%d want 1", len(entries))
				}
				if string(entries[0].Role) != tc.WantRole {
					t.Fatalf("role=%s want %s", entries[0].Role, tc.WantRole)
				}
				if tc.WantPreviewContains != "" {
					if entries[0].ContentPreview == nil || !strings.Contains(*entries[0].ContentPreview, tc.WantPreviewContains) {
						t.Fatalf("preview=%v does not contain %q", entries[0].ContentPreview, tc.WantPreviewContains)
					}
				}
			})
		}
	})

	t.Run("recorded_native_session_names", func(t *testing.T) {
		t.Parallel()
		type openCodeSessionFixture struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Slug  string `json:"slug"`
		}
		type codexIndexRowFixture struct {
			ID         string `json:"id"`
			ThreadName string `json:"thread_name"`
		}
		type strikeMetaFixture struct {
			Title string `json:"title"`
		}
		for _, tc := range nativeCases {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				mfs := testutil.NewMemFS()
				var candidates ingest.SessionNameCandidates
				var err error
				switch ingest.Harness(tc.Harness) {
				case ingest.HarnessClaudeCode:
					sid := ingest.SessionID(testutil.TestSessionUUID)
					entries, idxErr := ingest.NewClaudeIndexer(mfs).IndexTranscriptBytes(t.Context(), ingest.DiscoveredSession{SessionID: sid, Harness: ingest.HarnessClaudeCode}, []byte(tc.Transcript))
					if idxErr != nil {
						t.Fatal(idxErr)
					}
					candidates, err = ingest.CollectSessionNames(t.Context(), ingest.HarnessClaudeCode, sid, "", entries)
					if err != nil {
						t.Fatal(err)
					}
				case ingest.HarnessOpenCode:
					sid := ingest.SessionID(testutil.TestOpenCodeSesID)
					tmpDir := t.TempDir()
					if tc.OpenCodeSQLite {
						dbPath := filepath.Join(tmpDir, "opencode.db")
						conn, openErr := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
						if openErr != nil {
							t.Fatal(openErr)
						}
						if execErr := sqlitex.ExecuteScript(conn, `CREATE TABLE session (
							id TEXT PRIMARY KEY,
							parent_id TEXT,
							directory TEXT,
							title TEXT,
							time_created INTEGER,
							time_updated INTEGER,
							agent TEXT,
							tokens_input INTEGER,
							tokens_output INTEGER,
							tokens_reasoning INTEGER,
							tokens_cache_read INTEGER,
							tokens_cache_write INTEGER,
							cost REAL,
							version TEXT,
							slug TEXT,
							revert TEXT
						);`, nil); execErr != nil {
							_ = conn.Close()
							t.Fatal(execErr)
						}
						if execErr := sqlitex.Execute(conn, `INSERT INTO session (id, directory, title, time_created, time_updated, slug) VALUES (?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{Args: []any{sid.String(), tmpDir, tc.DiscoveredTitle, 1000, 2000, tc.DiscoveredSlug}}); execErr != nil {
							_ = conn.Close()
							t.Fatal(execErr)
						}
						if closeErr := conn.Close(); closeErr != nil {
							t.Fatal(closeErr)
						}
						candidates, err = ingest.CollectSessionNames(t.Context(), ingest.HarnessOpenCode, sid, dbPath, nil)
						if err != nil {
							t.Fatal(err)
						}
					} else {
						sesPath := filepath.Join(tmpDir, sid.String()+".json")
						raw, marshalErr := json.Marshal(openCodeSessionFixture{ID: sid.String(), Title: tc.DiscoveredTitle, Slug: tc.DiscoveredSlug})
						if marshalErr != nil {
							t.Fatal(marshalErr)
						}
						if writeErr := os.WriteFile(sesPath, raw, 0o600); writeErr != nil {
							t.Fatal(writeErr)
						}
						candidates, err = ingest.CollectSessionNames(t.Context(), ingest.HarnessOpenCode, sid, sesPath, nil)
						if err != nil {
							t.Fatal(err)
						}
					}
				case ingest.HarnessCodex:
					sid := ingest.SessionID(testutil.TestCodexSessionID)
					tmpDir := t.TempDir()
					rolloutDir := filepath.Join(tmpDir, "sessions", "2026", "12", "01")
					if mkErr := os.MkdirAll(rolloutDir, 0o755); mkErr != nil {
						t.Fatal(mkErr)
					}
					rolloutPath := filepath.Join(rolloutDir, "rollout-1-"+sid.String()+".jsonl")
					indexPath := filepath.Join(tmpDir, codexSessionIndexFilename)
					rawIndex, marshalErr := json.Marshal(codexIndexRowFixture{ID: sid.String(), ThreadName: tc.CodexThreadName})
					if marshalErr != nil {
						t.Fatal(marshalErr)
					}
					if writeErr := os.WriteFile(indexPath, append(rawIndex, '\n'), 0o600); writeErr != nil {
						t.Fatal(writeErr)
					}
					if writeErr := os.WriteFile(rolloutPath, []byte(tc.Transcript), 0o600); writeErr != nil {
						t.Fatal(writeErr)
					}
					candidates, err = ingest.CollectSessionNames(t.Context(), ingest.HarnessCodex, sid, rolloutPath, nil)
					if err != nil {
						t.Fatal(err)
					}
				case ingest.HarnessStrike:
					sid := ingest.SessionID("44444444-4444-4444-8444-444444444444")
					tmpDir := t.TempDir()
					eventsPath := filepath.Join(tmpDir, sid.String()+".jsonl")
					if tc.DiscoveredTitle != "" {
						rawMeta, marshalErr := json.Marshal(strikeMetaFixture{Title: tc.DiscoveredTitle})
						if marshalErr != nil {
							t.Fatal(marshalErr)
						}
						metaPath := filepath.Join(tmpDir, sid.String()+strikeMetaSidecarSuffix)
						if writeErr := os.WriteFile(metaPath, rawMeta, 0o600); writeErr != nil {
							t.Fatal(writeErr)
						}
					}
					if writeErr := os.WriteFile(eventsPath, []byte(tc.Transcript), 0o600); writeErr != nil {
						t.Fatal(writeErr)
					}
					entries, idxErr := ingest.NewStrikeIndexer(mfs).IndexTranscriptBytes(t.Context(), ingest.DiscoveredSession{
						SessionID: sid,
						Harness:   ingest.HarnessStrike,
						Title:     tc.DiscoveredTitle,
					}, []byte(tc.Transcript))
					if idxErr != nil {
						t.Fatal(idxErr)
					}
					if tc.WantMaxEntries > 0 && len(entries) > tc.WantMaxEntries {
						t.Fatalf("entries len=%d want <= %d", len(entries), tc.WantMaxEntries)
					}
					candidates, err = ingest.CollectSessionNames(t.Context(), ingest.HarnessStrike, sid, eventsPath, entries)
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatalf("unexpected harness %q", tc.Harness)
				}
				if tc.WantPresent {
					if candidates.IsEmpty() {
						t.Fatalf("session name candidates empty, want %q", tc.WantName)
					}
					firstTurnFallback := "First turn fallback"
					candidatesWithTurn := candidates
					if candidatesWithTurn.FirstTurnName == nil {
						candidatesWithTurn.FirstTurnName = &firstTurnFallback
					}
					gotName, gotSource := ingest.ResolveSessionName(candidatesWithTurn, "")
					if gotName != tc.WantName {
						t.Fatalf("resolved session name = %q (source=%s), want %q (candidates=%+v)", gotName, gotSource, tc.WantName, candidates)
					}
					wantSource := ingest.SessionNameSourceHarness
					if candidates.CustomName != nil {
						wantSource = ingest.SessionNameSourceCustom
					}
					if gotSource != wantSource {
						t.Fatalf("resolved session source = %q, want %q (candidates=%+v)", gotSource, wantSource, candidates)
					}
				} else if !candidates.IsEmpty() {
					gotName, gotSource := ingest.ResolveSessionName(candidates, "")
					t.Fatalf("session name candidates non-empty (%q via %s), want empty", gotName, gotSource)
				}
			})
		}
	})

	t.Run("unified_session_name_priority_and_namers", func(t *testing.T) {
		t.Parallel()
		strPtr := func(s string) *string { return &s }

		cases := []struct {
			name       string
			candidates ingest.SessionNameCandidates
			fallback   string
			wantName   string
			wantSource ingest.SessionNameSource
		}{
			{
				name: "custom_beats_all_lower_tiers",
				candidates: ingest.SessionNameCandidates{
					CustomName:    strPtr("  Custom Session  "),
					HarnessName:   strPtr("Harness Title"),
					FirstTurnName: strPtr("First turn prompt"),
				},
				wantName:   "Custom Session",
				wantSource: ingest.SessionNameSourceCustom,
			},
			{
				name: "explicit_empty_custom_clears_over_harness_and_turn",
				candidates: ingest.SessionNameCandidates{
					CustomName:    strPtr(""),
					HarnessName:   strPtr("Sidecar Title"),
					FirstTurnName: strPtr("First turn prompt"),
				},
				wantName:   "",
				wantSource: ingest.SessionNameSourceCustom,
			},
			{
				name: "harness_beats_first_turn_and_fallback",
				candidates: ingest.SessionNameCandidates{
					HarnessName:   strPtr("AI Title"),
					FirstTurnName: strPtr("First turn prompt"),
				},
				wantName:   "AI Title",
				wantSource: ingest.SessionNameSourceHarness,
			},
			{
				name: "first_turn_beats_fallback",
				candidates: ingest.SessionNameCandidates{
					FirstTurnName: strPtr("Fix sticky header"),
				},
				wantName:   "Fix sticky header",
				wantSource: ingest.SessionNameSourceFirstTurn,
			},
			{
				name:       "empty_candidates_uses_default_fallback",
				candidates: ingest.SessionNameCandidates{},
				wantName:   ingest.DefaultFallbackSessionName,
				wantSource: ingest.SessionNameSourceFallback,
			},
			{
				name:       "empty_candidates_uses_explicit_fallback",
				candidates: ingest.SessionNameCandidates{},
				fallback:   "Custom placeholder",
				wantName:   "Custom placeholder",
				wantSource: ingest.SessionNameSourceFallback,
			},
		}

		for _, tc := range cases {
			gotName, gotSource := ingest.ResolveSessionName(tc.candidates, tc.fallback)
			if gotName != tc.wantName || gotSource != tc.wantSource {
				t.Fatalf("%s: ResolveSessionName = (%q, %q), want (%q, %q)", tc.name, gotName, gotSource, tc.wantName, tc.wantSource)
			}
		}

		// Verify Pi session_info entry extracts CustomName via IndexerSessionNamer and
		// AdapterSessionNamer works through injected MemFS without disk access.
		mfs := testutil.NewMemFS()
		piIndexer := ingest.NewPiIndexer(mfs)
		piExtra, err := ingest.EncodePiExtra(ingest.PiExtra{
			Kind:        ingest.PiExtraCarrier,
			Harness:     ingest.HarnessPi,
			SessionName: strPtr("Pi Custom Title"),
		})
		if err != nil {
			t.Fatal(err)
		}
		piCandidates, err := piIndexer.ExtractIndexedSessionNames([]schema.SessionEntry{{
			Harness: schema.HarnessPi,
			Extra:   piExtra,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if piCandidates.CustomName == nil || *piCandidates.CustomName != "Pi Custom Title" {
			t.Fatalf("Pi ExtractIndexedSessionNames = %+v, want CustomName=Pi Custom Title", piCandidates)
		}

		codexID := ingest.SessionID(testutil.TestCodexSessionID)
		codexIndex := filepath.Join("/virtual-codex", codexSessionIndexFilename)
		if err := mfs.MkdirAll(filepath.Join("/virtual-codex", "sessions", "2026", "12", "01"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := mfs.WriteFile(codexIndex, []byte(`{"id":"`+codexID.String()+`","thread_name":"MemFS Codex Title"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		codexAdapter := ingest.NewCodexAdapter(mfs, nil, salt.Salt{})
		codexNames, err := codexAdapter.ResolveSessionNames(t.Context(), codexID, filepath.Join("/virtual-codex", "sessions", "2026", "12", "01", "rollout.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if codexNames.HarnessName == nil || *codexNames.HarnessName != "MemFS Codex Title" {
			t.Fatalf("Codex ResolveSessionNames = %+v, want HarnessName=MemFS Codex Title", codexNames)
		}

		// Verify PiIndexer.IndexTranscriptBytes handles session_info name,
		// ignores omitted/null name fields, and treats whitespace/"" as clears.
		piSessionID := ingest.SessionID("11111111-1111-4111-8111-111111111111")
		piHeader := `{"type":"session","version":3,"id":"11111111-1111-4111-8111-111111111111","timestamp":"2026-12-01T10:00:00Z","cwd":"/repo"}` + "\n"
		piMsg := `{"type":"message","id":"m1","parentId":null,"timestamp":"2026-12-01T10:00:01Z","message":{"role":"user","content":"plan the release"}}` + "\n"
		piNamedBytes := []byte(piHeader + piMsg +
			`{"type":"session_info","id":"s1","parentId":"m1","timestamp":"2026-12-01T10:00:02Z","name":"  Pi Stream Name  "}` + "\n" +
			`{"type":"session_info","id":"s2","parentId":"s1","timestamp":"2026-12-01T10:00:03Z","name":null}` + "\n" +
			`{"type":"session_info","id":"s3","parentId":"s2","timestamp":"2026-12-01T10:00:04Z"}` + "\n")
		piEntries, err := piIndexer.IndexTranscriptBytes(t.Context(), ingest.DiscoveredSession{
			SessionID: piSessionID,
			Harness:   ingest.HarnessPi,
		}, piNamedBytes)
		if err != nil {
			t.Fatal(err)
		}
		piFromStream, err := ingest.CollectIndexedSessionNames(ingest.HarnessPi, piEntries)
		if err != nil {
			t.Fatal(err)
		}
		if piFromStream.CustomName == nil || *piFromStream.CustomName != "Pi Stream Name" {
			t.Fatalf("Pi IndexTranscriptBytes -> CollectIndexedSessionNames = %+v, want CustomName=Pi Stream Name", piFromStream)
		}

		piClearedBytes := []byte(piHeader + piMsg +
			`{"type":"session_info","id":"s1","parentId":"m1","timestamp":"2026-12-01T10:00:02Z","name":"Pi Stream Name"}` + "\n" +
			`{"type":"session_info","id":"s2","parentId":"s1","timestamp":"2026-12-01T10:00:03Z","name":""}` + "\n")
		piClearedEntries, err := piIndexer.IndexTranscriptBytes(t.Context(), ingest.DiscoveredSession{
			SessionID: piSessionID,
			Harness:   ingest.HarnessPi,
		}, piClearedBytes)
		if err != nil {
			t.Fatal(err)
		}
		piClearedNames, err := ingest.CollectIndexedSessionNames(ingest.HarnessPi, piClearedEntries)
		if err != nil {
			t.Fatal(err)
		}
		if piClearedNames.CustomName == nil || *piClearedNames.CustomName != "" {
			t.Fatalf("Pi explicit clear = %+v, want non-nil empty CustomName", piClearedNames)
		}

		// Verify StrikeAdapter ignores whitespace-only session.titled over sidecar
		// while preserving explicit "" clears.
		strikeID := ingest.SessionID("55555555-5555-4555-8555-555555555555")
		strikeEventsPath := filepath.Join("/virtual-strike", strikeID.String()+".jsonl")
		strikeMetaPath := filepath.Join("/virtual-strike", strikeID.String()+strikeMetaSidecarSuffix)
		if err := mfs.MkdirAll("/virtual-strike", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := mfs.WriteFile(strikeMetaPath, []byte(`{"title":"Sidecar Preserved"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := mfs.WriteFile(strikeEventsPath, []byte(`{"type":"session.titled","time":"2026-12-01T10:00:01Z","data":{"title":"   "}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		strikeAdapter := ingest.NewStrikeAdapter(mfs, nil, salt.Salt{})
		strikeBlank, err := strikeAdapter.ResolveSessionNames(t.Context(), strikeID, strikeEventsPath)
		if err != nil {
			t.Fatal(err)
		}
		if strikeBlank.CustomName != nil || strikeBlank.HarnessName == nil || *strikeBlank.HarnessName != "Sidecar Preserved" {
			t.Fatalf("Strike whitespace session.titled = %+v, want CustomName=nil, HarnessName=Sidecar Preserved", strikeBlank)
		}

		// Verify CursorIndexer and StrikeIndexer implement IndexerSessionNamer.
		cursorExtra := `{"session_name":"Cursor Session Name"}`
		cursorNames, err := ingest.NewCursorIndexer(mfs).ExtractIndexedSessionNames([]schema.SessionEntry{{Harness: schema.HarnessCursor, Extra: &cursorExtra}})
		if err != nil || cursorNames.HarnessName == nil || *cursorNames.HarnessName != "Cursor Session Name" {
			t.Fatalf("Cursor ExtractIndexedSessionNames = (%+v, %v)", cursorNames, err)
		}
		emptyExtra := `{"session_name":""}`
		strikeIdxNames, err := ingest.NewStrikeIndexer(mfs).ExtractIndexedSessionNames([]schema.SessionEntry{{Harness: schema.HarnessStrike, Extra: &emptyExtra}})
		if err != nil || strikeIdxNames.CustomName == nil || *strikeIdxNames.CustomName != "" {
			t.Fatalf("Strike ExtractIndexedSessionNames = (%+v, %v)", strikeIdxNames, err)
		}

		// Verify MemFS (non-fileHeaderReader) SQLite magic detection in OpenCode
		// ResolveSessionNames triggers SQLite resolution rather than JSON fallback.
		memDBPath := "/virtual-opencode/mem.db"
		if err := mfs.MkdirAll("/virtual-opencode", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := mfs.WriteFile(memDBPath, []byte("SQLite format 3\x00not-a-real-db"), 0o600); err != nil {
			t.Fatal(err)
		}
		openCodeMem := ingest.NewOpenCodeAdapter(mfs, nil, salt.Salt{})
		if _, err := openCodeMem.ResolveSessionNames(t.Context(), ingest.SessionID(testutil.TestOpenCodeSesID), memDBPath); err == nil {
			t.Fatalf("OpenCodeAdapter.ResolveSessionNames on corrupt MemFS SQLite header returned nil error, want SQLite error")
		}

		// Verify CollectExternalSessionNamesWith propagates adapter errors when ctx is active.
		wantErr := errors.New("adapter probe failed")
		adaptersWithErr := map[ingest.Harness]ingest.AdapterFactory{
			ingest.HarnessCodex: func(fs ingest.FileSystem, git ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
				return &failingNamerAdapter{CodexAdapter: ingest.NewCodexAdapter(fs, git, s), err: wantErr}
			},
		}
		if _, err := ingest.CollectExternalSessionNamesWith(t.Context(), ingest.HarnessCodex, codexID, "/some/source.jsonl", adaptersWithErr, mfs); !errors.Is(err, wantErr) {
			t.Fatalf("CollectExternalSessionNamesWith error = %v, want %v", err, wantErr)
		}
	})
}

type failingNamerAdapter struct {
	*ingest.CodexAdapter
	err error
}

func (f *failingNamerAdapter) ResolveSessionNames(context.Context, ingest.SessionID, string) (ingest.SessionNameCandidates, error) {
	return ingest.SessionNameCandidates{}, f.err
}
