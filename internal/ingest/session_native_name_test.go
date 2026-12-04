package ingest_test

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
		for _, req := range required {
			if !slices.Contains(names, req) {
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
					gotName, _ := ingest.ResolveSessionName(candidates, "")
					if gotName != tc.WantName {
						t.Fatalf("resolved session name = %q, want %q (candidates=%+v)", gotName, tc.WantName, candidates)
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
	})
}
