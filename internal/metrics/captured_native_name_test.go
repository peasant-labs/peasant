package metrics_test

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/captured_native_name.yaml
var capturedNativeNameYAML []byte

//go:embed testdata/antigravity_subagent_title.yaml
var antigravitySubagentTitleYAML []byte

// nativeNameArm names what the indexed rows record about the harness-native
// session name. It is the axis the fixture varies; every arm must appear.
type nativeNameArm string

const (
	// nativeNameAbsent: no row records a name, so generated prose stands.
	nativeNameAbsent nativeNameArm = "absent"
	// nativeNameApplied: a row records a name that needs no redaction.
	nativeNameApplied nativeNameArm = "applied"
	// nativeNameCleared: a row records an empty name, an explicit removal.
	nativeNameCleared nativeNameArm = "cleared"
	// nativeNameSanitized: a row records a name holding a real project path.
	nativeNameSanitized nativeNameArm = "sanitized"
	// nativeNameSanitizedFallback: a whitespace/blank non-Pi native name falls back to generated prose.
	nativeNameSanitizedFallback nativeNameArm = "sanitized_fallback"
)

type capturedNativeNameCase struct {
	Name              string         `yaml:"name"`
	Harness           schema.Harness `yaml:"harness"`
	Arm               nativeNameArm  `yaml:"arm"`
	UserProse         string         `yaml:"userProse"`
	NativeName        *string        `yaml:"nativeName"`
	EntryPartType     string         `yaml:"entryPartType"`
	EntryExtra        string         `yaml:"entryExtra"`
	SecondaryPartType string         `yaml:"secondaryPartType"`
	SecondaryExtra    string         `yaml:"secondaryExtra"`
	ExpectedTitle     string         `yaml:"expectedTitle"`
}

func loadCapturedNativeNameCases(t *testing.T) []capturedNativeNameCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string                 `yaml:"requiredNames"`
		Cases         []capturedNativeNameCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(capturedNativeNameYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) != len(fixture.RequiredNames) {
		t.Fatalf("fixture case count %d differs from requiredNames %d", len(fixture.Cases), len(fixture.RequiredNames))
	}
	seen := make(map[string]bool, len(fixture.Cases))
	arms := map[nativeNameArm]bool{
		nativeNameAbsent:            false,
		nativeNameApplied:           false,
		nativeNameCleared:           false,
		nativeNameSanitized:         false,
		nativeNameSanitizedFallback: false,
	}
	for _, tc := range fixture.Cases {
		if seen[tc.Name] {
			t.Fatalf("duplicate fixture case %q", tc.Name)
		}
		seen[tc.Name] = true
		if _, known := arms[tc.Arm]; !known {
			t.Fatalf("fixture case %q names the unknown arm %q; add the arm to nativeNameArm and its assertion, or correct the fixture", tc.Name, tc.Arm)
		}
		arms[tc.Arm] = true
		if tc.UserProse == "" {
			t.Fatalf("fixture case %q records no user prose; every case needs prose so that a title equal to it proves the native name was not applied", tc.Name)
		}
		if (tc.Arm == nativeNameAbsent) != (tc.NativeName == nil) {
			t.Fatalf("fixture case %q disagrees with itself: arm %q against recorded name %s; the absent arm records no name and every other arm records one", tc.Name, tc.Arm, describeNativeName(tc.NativeName))
		}
	}
	for _, req := range fixture.RequiredNames {
		if !seen[req] {
			t.Fatalf("missing required fixture case %q", req)
		}
	}
	for arm, present := range arms {
		if !present {
			t.Fatalf("no fixture case exercises the %q arm of the harness-native session name; the rule would go untested on that arm", arm)
		}
	}
	return fixture.Cases
}

// describeNativeName reports a recorded name so a failure tells an absent name
// apart from an explicit clear, which are different inputs with different rules.
func describeNativeName(name *string) string {
	if name == nil {
		return "absent"
	}
	return fmt.Sprintf("recorded as %q", *name)
}

// piRow builds one indexed Pi row carrying the typed evidence every Pi row must
// carry. name is the harness-native session name the row records, or nil.
func piRow(t *testing.T, sid ingest.SessionID, index int, role schema.Role, preview string, name *string) schema.SessionEntry {
	t.Helper()
	extra, err := ingest.EncodePiExtra(ingest.PiExtra{Kind: ingest.PiExtraCarrier, Harness: schema.HarnessPi, SessionName: name})
	if err != nil {
		t.Fatal(err)
	}
	text := preview
	return schema.SessionEntry{SessionID: sid, Harness: schema.HarnessPi, EntryIndex: index,
		EntryType: ingest.EntryTypeText, Role: role, Depth: 0, ContentPreview: &text, Extra: extra}
}

// TestCapturedInputAppliesTheRecordedNativeSessionName pins the harness-native
// session name on the stored-input path, which is the path a harvest runs. A
// Pi session must show the name its harness recorded, an explicit clear must
// remove the title, and a recorded name must pass the title privacy policy
// before it is stored.
func TestCapturedInputAppliesTheRecordedNativeSessionName(t *testing.T) {
	t.Parallel()
	for _, tc := range loadCapturedNativeNameCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			db := storetest.OpenWith(t, store.WithPoolSize(1))
			if _, isCaptured := any(db).(ingest.MetricInputStore); !isCaptured {
				t.Fatal("the production store no longer offers the stored-input path, so this test would silently measure the older list-entries path")
			}
			sid := mustSessionID(t, testutil.TestSessionUUID)
			harness := schema.HarnessPi
			if tc.Harness != "" {
				if !slices.Contains(schema.AllHarnesses, tc.Harness) {
					t.Fatalf("unknown harness %q in fixture", tc.Harness)
				}
				harness = tc.Harness
			}
			seedSessionForHarness(t, t.Context(), db, sid, harness)
			var entries []schema.SessionEntry
			if harness == schema.HarnessPi {
				entries = []schema.SessionEntry{piRow(t, sid, 0, ingest.RoleUser, tc.UserProse, nil)}
				if tc.NativeName != nil {
					entries = append(entries, piRow(t, sid, 1, ingest.RoleAssistant, "acknowledged", tc.NativeName))
				}
			} else {
				entries = []schema.SessionEntry{harnessRow(sid, harness, 0, ingest.RoleUser, ingest.EntryTypeText, tc.UserProse, tc.EntryPartType, tc.EntryExtra)}
				if tc.SecondaryExtra != "" {
					entries = append(entries, harnessRow(sid, harness, 1, ingest.RoleSystem, ingest.EntryTypeSystem, "", tc.SecondaryPartType, tc.SecondaryExtra))
				}
			}
			if err := db.IndexSessionEntries(t.Context(), sid, entries); err != nil {
				t.Fatal(err)
			}
			if tc.Arm != nativeNameAbsent {
				preInput, readErr := db.ReadMetricInput(t.Context(), sid, false)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if preInput.SessionNames == nil || preInput.SessionNames.IsEmpty() {
					t.Fatalf("case %q (%s) produced empty pre-compute SessionNames; test would be vacuous", tc.Name, tc.Arm)
				}
			}
			engine := metrics.NewEngine(db)
			if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
				t.Fatalf("stored-input computation: count=%d error=%v", count, err)
			}
			computed, err := db.GetMetrics(t.Context(), sid)
			if err != nil || computed == nil {
				t.Fatalf("metrics were not stored: %+v %v", computed, err)
			}
			if computed.TitleGenerated == nil {
				t.Fatalf("case %q stored no title at all; want %q", tc.Name, tc.ExpectedTitle)
			}
			if *computed.TitleGenerated != tc.ExpectedTitle {
				t.Fatalf("case %q stored the title %q, want %q (the recorded native name is %s and the user prose is %q)", tc.Name, *computed.TitleGenerated, tc.ExpectedTitle, describeNativeName(tc.NativeName), tc.UserProse)
			}
			if tc.Arm == nativeNameSanitized && *computed.TitleGenerated == *tc.NativeName {
				t.Fatalf("case %q stored the recorded native name unchanged; the title privacy policy never saw it", tc.Name)
			}
		})
	}
}

func harnessRow(sid ingest.SessionID, harness schema.Harness, index int, role schema.Role, entryType schema.EntryType, preview, partType, extra string) schema.SessionEntry {
	entry := schema.SessionEntry{
		SessionID:  sid,
		Harness:    harness,
		EntryIndex: index,
		EntryType:  entryType,
		Role:       role,
		Depth:      0,
	}
	if preview != "" {
		text := preview
		entry.ContentPreview = &text
	}
	if partType != "" {
		pt := partType
		entry.PartType = &pt
	}
	if extra != "" {
		ex := extra
		entry.Extra = &ex
	}
	return entry
}

// seedSessionForHarness records one session so the stored-input path can read its
// harness and project path, which are the title privacy policy's context.
func seedSessionForHarness(t *testing.T, ctx context.Context, s *store.Store, sid ingest.SessionID, harness schema.Harness) {
	t.Helper()
	sourcePath, err := ingest.NewResolvedPath(testutil.PlatformAbsPath("/test/path/recording.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	seedSessionAtPath(t, ctx, s, sid, harness, string(sourcePath))
}

func seedSessionAtPath(t *testing.T, ctx context.Context, s *store.Store, sid ingest.SessionID, harness schema.Harness, rawSourcePath string) {
	t.Helper()
	projectHash, err := ingest.NewProjectHash("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	hostSlug, err := ingest.NewHostSlug(testutil.TestHostSlug)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath, err := ingest.NewResolvedPath(rawSourcePath)
	if err != nil {
		t.Fatal(err)
	}
	entry := ingest.StoreEntry{
		Metadata: &ingest.UnifiedMetadata{
			SchemaVersion: ingest.CurrentSchemaVersion,
			SessionID:     sid,
			ModelHarness:  harness,
			HostSlug:      hostSlug,
			Timestamp:     ingest.TimestampInfo{Start: 1000, End: 2000, Ingested: ptrInt64(3000)},
			Source:        ingest.SourceInfo{FilePath: string(sourcePath), Format: ingest.SourceFormatJSONL},
			Project:       ingest.ProjectInfo{Hash: projectHash, Name: "test-project", FilePath: seededProjectPath},
			Stats:         ingest.StatsInfo{TurnCount: 2, ToolCallCount: 0},
		},
		Session: ingest.DiscoveredSession{SessionID: sid, Harness: harness, SourceFormat: ingest.SourceFormatJSONL},
	}
	if err := s.InsertSessions(ctx, []ingest.StoreEntry{entry}); err != nil {
		t.Fatal(err)
	}
}

func TestCapturedInputResolvesExternalAdapterSessionNamesAndRecomputesOnChange(t *testing.T) {
	t.Parallel()

	t.Run("codex_session_index_recomputes_when_external_index_changes", func(t *testing.T) {
		t.Parallel()
		db := storetest.OpenWith(t, store.WithPoolSize(1))
		sid := mustSessionID(t, testutil.TestCodexSessionID)
		tmpDir := t.TempDir()
		rolloutDir := filepath.Join(tmpDir, "sessions", "2026", "12", "01")
		if err := os.MkdirAll(rolloutDir, 0o755); err != nil {
			t.Fatal(err)
		}
		rolloutPath := filepath.Join(rolloutDir, "rollout-1-"+sid.String()+".jsonl")
		if err := os.WriteFile(rolloutPath, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		indexPath := filepath.Join(tmpDir, "session_index.jsonl")
		if err := os.WriteFile(indexPath, []byte(`{"id":"`+sid.String()+`","thread_name":"Initial Codex Index Title"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		seedSessionAtPath(t, t.Context(), db, sid, schema.HarnessCodex, rolloutPath)
		if err := db.IndexSessionEntries(t.Context(), sid, []schema.SessionEntry{
			harnessRow(sid, schema.HarnessCodex, 0, ingest.RoleUser, ingest.EntryTypeText, "plan the release", "", ""),
		}); err != nil {
			t.Fatal(err)
		}

		engine := metrics.NewEngine(db)
		if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
			t.Fatalf("initial ComputeMetrics = (%d, %v), want (1, nil)", count, err)
		}
		computed, err := db.GetMetrics(t.Context(), sid)
		if err != nil || computed == nil || computed.TitleGenerated == nil || *computed.TitleGenerated != "Initial Codex Index Title" {
			t.Fatalf("initial TitleGenerated = %+v, err=%v; want Initial Codex Index Title", computed, err)
		}
		input, err := db.ReadMetricInput(t.Context(), sid, false)
		if err != nil {
			t.Fatal(err)
		}
		if !metrics.MetricsCurrentForInput(input) {
			t.Fatalf("MetricsCurrentForInput = false immediately after initial external name computation")
		}

		if err := os.WriteFile(indexPath, []byte(`{"id":"`+sid.String()+`","thread_name":"Renamed Codex Index Title"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if metrics.MetricsCurrentForInput(input) {
			t.Fatalf("MetricsCurrentForInput = true after external session_index.jsonl title changed")
		}
		if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
			t.Fatalf("second ComputeMetrics = (%d, %v), want (1, nil) on external change", count, err)
		}
		recomputed, err := db.GetMetrics(t.Context(), sid)
		if err != nil || recomputed == nil || recomputed.TitleGenerated == nil || *recomputed.TitleGenerated != "Renamed Codex Index Title" {
			t.Fatalf("recomputed TitleGenerated = %+v, err=%v; want Renamed Codex Index Title", recomputed, err)
		}
	})

	t.Run("opencode_json_and_sqlite_external_names", func(t *testing.T) {
		t.Parallel()
		for _, useSQLite := range []bool{false, true} {
			name := "json-storage"
			if useSQLite {
				name = "sqlite-storage"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := storetest.OpenWith(t, store.WithPoolSize(1))
				sid := mustSessionID(t, testutil.TestOpenCodeSesID)
				tmpDir := t.TempDir()
				var sourcePath string
				if useSQLite {
					sourcePath = filepath.Join(tmpDir, "opencode.db")
					conn, err := sqlite.OpenConn(sourcePath, sqlite.OpenReadWrite|sqlite.OpenCreate)
					if err != nil {
						t.Fatal(err)
					}
					if err := sqlitex.ExecuteScript(conn, `CREATE TABLE session (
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
					);`, nil); err != nil {
						_ = conn.Close()
						t.Fatal(err)
					}
					if err := sqlitex.Execute(conn, `INSERT INTO session (id, directory, title, time_created, time_updated, slug) VALUES (?, ?, ?, ?, ?, ?)`, &sqlitex.ExecOptions{Args: []any{sid.String(), tmpDir, "OpenCode SQLite Curated Title", 1000, 2000, "calm-fox"}}); err != nil {
						_ = conn.Close()
						t.Fatal(err)
					}
					if err := conn.Close(); err != nil {
						t.Fatal(err)
					}
				} else {
					sourcePath = filepath.Join(tmpDir, sid.String()+".json")
					if err := os.WriteFile(sourcePath, []byte(`{"id":"`+sid.String()+`","title":"OpenCode JSON Curated Title","slug":"calm-fox"}`), 0o600); err != nil {
						t.Fatal(err)
					}
				}

				seedSessionAtPath(t, t.Context(), db, sid, schema.HarnessOpenCode, sourcePath)
				if err := db.IndexSessionEntries(t.Context(), sid, []schema.SessionEntry{
					harnessRow(sid, schema.HarnessOpenCode, 0, ingest.RoleUser, ingest.EntryTypeText, "plan the release", "", ""),
				}); err != nil {
					t.Fatal(err)
				}
				engine := metrics.NewEngine(db)
				if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
					t.Fatalf("ComputeMetrics = (%d, %v), want (1, nil)", count, err)
				}
				want := "OpenCode JSON Curated Title"
				if useSQLite {
					want = "OpenCode SQLite Curated Title"
				}
				computed, err := db.GetMetrics(t.Context(), sid)
				if err != nil || computed == nil || computed.TitleGenerated == nil || *computed.TitleGenerated != want {
					t.Fatalf("TitleGenerated = %+v, err=%v; want %q", computed, err, want)
				}
				input, err := db.ReadMetricInput(t.Context(), sid, false)
				if err != nil {
					t.Fatal(err)
				}
				if !metrics.MetricsCurrentForInput(input) {
					t.Fatalf("MetricsCurrentForInput = false for OpenCode %s session", name)
				}
			})
		}
	})

	t.Run("strike_sidecar_override_and_explicit_clear", func(t *testing.T) {
		t.Parallel()
		db := storetest.OpenWith(t, store.WithPoolSize(1))
		sid := mustSessionID(t, "44444444-4444-4444-8444-444444444444")
		tmpDir := t.TempDir()
		eventsPath := filepath.Join(tmpDir, sid.String()+".jsonl")
		metaPath := filepath.Join(tmpDir, sid.String()+".meta.json")
		if err := os.WriteFile(metaPath, []byte(`{"title":"Strike Sidecar Title"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(eventsPath, []byte(`{"type":"user.message","time":"2026-12-01T10:00:00Z","data":{"text":"plan the release"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		seedSessionAtPath(t, t.Context(), db, sid, schema.HarnessStrike, eventsPath)
		if err := db.IndexSessionEntries(t.Context(), sid, []schema.SessionEntry{
			harnessRow(sid, schema.HarnessStrike, 0, ingest.RoleUser, ingest.EntryTypeText, "plan the release", "", ""),
		}); err != nil {
			t.Fatal(err)
		}

		engine := metrics.NewEngine(db)
		if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
			t.Fatalf("initial Strike ComputeMetrics = (%d, %v)", count, err)
		}
		computed, err := db.GetMetrics(t.Context(), sid)
		if err != nil || computed == nil || computed.TitleGenerated == nil || *computed.TitleGenerated != "Strike Sidecar Title" {
			t.Fatalf("initial Strike TitleGenerated = %+v, err=%v; want Strike Sidecar Title", computed, err)
		}

		if err := os.WriteFile(eventsPath, []byte(
			`{"type":"user.message","time":"2026-12-01T10:00:00Z","data":{"text":"plan the release"}}`+"\n"+
				`{"type":"session.titled","time":"2026-12-01T10:00:01Z","data":{"title":"Strike Event Title"}}`+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
			t.Fatalf("event override Strike ComputeMetrics = (%d, %v)", count, err)
		}
		overridden, err := db.GetMetrics(t.Context(), sid)
		if err != nil || overridden == nil || overridden.TitleGenerated == nil || *overridden.TitleGenerated != "Strike Event Title" {
			t.Fatalf("overridden Strike TitleGenerated = %+v, err=%v; want Strike Event Title", overridden, err)
		}

		if err := os.WriteFile(eventsPath, []byte(
			`{"type":"user.message","time":"2026-12-01T10:00:00Z","data":{"text":"plan the release"}}`+"\n"+
				`{"type":"session.titled","time":"2026-12-01T10:00:01Z","data":{"title":"Strike Event Title"}}`+"\n"+
				`{"type":"session.titled","time":"2026-12-01T10:00:02Z","data":{"title":""}}`+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
			t.Fatalf("explicit clear Strike ComputeMetrics = (%d, %v)", count, err)
		}
		cleared, err := db.GetMetrics(t.Context(), sid)
		if err != nil || cleared == nil || cleared.TitleGenerated == nil || *cleared.TitleGenerated != "" {
			t.Fatalf("cleared Strike TitleGenerated = %+v, err=%v; want empty string", cleared, err)
		}
	})
}

type antigravitySubagentTitleArm string

const (
	subagentRoleAbsent    antigravitySubagentTitleArm = "absent"
	subagentRoleApplied   antigravitySubagentTitleArm = "applied"
	subagentRoleSanitized antigravitySubagentTitleArm = "sanitized"
	subagentRoleMalformed antigravitySubagentTitleArm = "malformed"
)

type antigravitySubagentTitleCase struct {
	Name          string                      `yaml:"name"`
	Arm           antigravitySubagentTitleArm `yaml:"arm"`
	UserProse     string                      `yaml:"userProse"`
	Extra         *string                     `yaml:"extra"`
	ExpectedTitle string                      `yaml:"expectedTitle"`
}

func loadAntigravitySubagentTitleCases(t *testing.T) []antigravitySubagentTitleCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string                       `yaml:"requiredNames"`
		Cases         []antigravitySubagentTitleCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(antigravitySubagentTitleYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	arms := map[antigravitySubagentTitleArm]bool{
		subagentRoleAbsent: false, subagentRoleApplied: false,
		subagentRoleSanitized: false, subagentRoleMalformed: false,
	}
	for _, tc := range fixture.Cases {
		if _, known := arms[tc.Arm]; !known {
			t.Fatalf("fixture case %q names unknown arm %q", tc.Name, tc.Arm)
		}
		arms[tc.Arm] = true
		if tc.UserProse == "" {
			t.Fatalf("fixture case %q records no userProse; every case needs userProse to prove override or fallback", tc.Name)
		}
		if (tc.Arm == subagentRoleAbsent) != (tc.Extra == nil) {
			t.Fatalf("fixture case %q disagrees: arm %q against Extra=%v", tc.Name, tc.Arm, tc.Extra)
		}
	}
	for arm, seen := range arms {
		if !seen {
			t.Fatalf("antigravity_subagent_title.yaml covers no case for arm %q", arm)
		}
	}
	return fixture.Cases
}

func antigravitySubagentEntries(sid ingest.SessionID, userProse string, extra *string) []schema.SessionEntry {
	sysPrompt := "You are a subagent checking tests."
	assistantReply := "Checked."
	userText := userProse
	return []schema.SessionEntry{
		{
			SessionID:      sid,
			EntryIndex:     0,
			Harness:        schema.HarnessAntigravityCLI,
			EntryType:      ingest.EntryTypeSystem,
			Role:           ingest.RoleSystem,
			ContentPreview: &sysPrompt,
			Extra:          extra,
		},
		{
			SessionID:      sid,
			EntryIndex:     1,
			Harness:        schema.HarnessAntigravityCLI,
			EntryType:      ingest.EntryTypeText,
			Role:           ingest.RoleUser,
			ContentPreview: &userText,
		},
		{
			SessionID:      sid,
			EntryIndex:     2,
			Harness:        schema.HarnessAntigravityCLI,
			EntryType:      ingest.EntryTypeText,
			Role:           ingest.RoleAssistant,
			ContentPreview: &assistantReply,
		},
	}
}

func TestAntigravityCLISubagentRoleAppliesAndSanitizesTitle(t *testing.T) {
	t.Parallel()
	cases := loadAntigravitySubagentTitleCases(t)

	for _, tc := range cases {
		var resolvedExtra *string
		if tc.Extra != nil {
			rendered := strings.ReplaceAll(*tc.Extra, "{{PROJECT_PATH}}", seededProjectPath)
			resolvedExtra = &rendered
		}

		t.Run("stored_"+tc.Name, func(t *testing.T) {
			t.Parallel()
			db := storetest.OpenWith(t, store.WithPoolSize(1))
			sid := mustSessionID(t, testutil.TestSessionUUID)
			seedHarnessSessionForNativeTitle(t, t.Context(), db, sid, schema.HarnessAntigravityCLI)
			engine := metrics.NewEngine(db)
			if tc.Arm == subagentRoleMalformed {
				if err := db.IndexSessionEntries(t.Context(), sid, antigravitySubagentEntries(sid, tc.UserProse, nil)); err != nil {
					t.Fatal(err)
				}
				if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
					t.Fatalf("baseline ComputeMetrics: count=%d err=%v", count, err)
				}
				engine.SetForce(true)
			}
			if err := db.IndexSessionEntries(t.Context(), sid, antigravitySubagentEntries(sid, tc.UserProse, resolvedExtra)); err != nil {
				t.Fatal(err)
			}
			count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid})
			if tc.Arm == subagentRoleMalformed {
				if err == nil || count != 0 {
					t.Fatalf("malformed subagent_role ComputeMetrics = (count=%d, err=%v), want failure", count, err)
				}
			} else if err != nil || count != 1 {
				t.Fatalf("ComputeMetrics: count=%d err=%v", count, err)
			}
			computed, err := db.GetMetrics(t.Context(), sid)
			if err != nil || computed == nil {
				t.Fatalf("GetMetrics = (%+v, %v)", computed, err)
			}
			if computed.TitleGenerated == nil || *computed.TitleGenerated != tc.ExpectedTitle {
				t.Errorf("TitleGenerated = %v, want %q", computed.TitleGenerated, tc.ExpectedTitle)
			}
			if tc.Arm == subagentRoleSanitized && strings.Contains(*computed.TitleGenerated, seededProjectPath) {
				t.Errorf("TitleGenerated %q retained raw project path %q", *computed.TitleGenerated, seededProjectPath)
			}
		})

		t.Run("noncaptured_"+tc.Name, func(t *testing.T) {
			t.Parallel()
			stub := testutil.NewStubMetricsStore()
			stub.TitleHarness = schema.HarnessAntigravityCLI
			stub.TitleProjectPath = seededProjectPath
			sid := mustSessionID(t, testutil.TestSessionUUID)
			engine := metrics.NewEngine(stub)
			if tc.Arm == subagentRoleMalformed {
				stub.IndexedEntries[sid] = antigravitySubagentEntries(sid, tc.UserProse, nil)
				if count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid}); err != nil || count != 1 {
					t.Fatalf("baseline non-captured ComputeMetrics: count=%d err=%v", count, err)
				}
				engine.SetForce(true)
			}
			stub.IndexedEntries[sid] = antigravitySubagentEntries(sid, tc.UserProse, resolvedExtra)
			count, err := engine.ComputeMetrics(t.Context(), []ingest.SessionID{sid})
			if tc.Arm == subagentRoleMalformed {
				if err == nil || count != 0 {
					t.Fatalf("malformed non-captured ComputeMetrics = (count=%d, err=%v), want failure", count, err)
				}
			} else if err != nil || count != 1 {
				t.Fatalf("non-captured ComputeMetrics: count=%d err=%v", count, err)
			}
			computed := stub.SavedMetrics[sid]
			if computed == nil {
				t.Fatal("missing saved metrics")
			}
			if computed.TitleGenerated == nil || *computed.TitleGenerated != tc.ExpectedTitle {
				t.Errorf("TitleGenerated = %v, want %q", computed.TitleGenerated, tc.ExpectedTitle)
			}
		})
	}
}
