package ingest_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/opencode_running_session_recovery.yaml
var openCodeRunningSessionRecoveryYAML []byte

type openCodeRunningRecoveryCase struct {
	Name                 string `yaml:"name"`
	SessionID            string `yaml:"session_id"`
	SettledUserText      string `yaml:"settled_user_text"`
	SettledAssistantText string `yaml:"settled_assistant_text"`
	RunningToolName      string `yaml:"running_tool_name"`
	RunningToolInput     string `yaml:"running_tool_input"`
	SettledToolOutput    string `yaml:"settled_tool_output"`
	WantFirstStatus      string `yaml:"want_first_status"`
	WantFirstFormat      string `yaml:"want_first_format"`
	WantSettledStatus    string `yaml:"want_settled_status"`
	WantSettledFormat    string `yaml:"want_settled_format"`
}

type openCodeRecoveryTime struct {
	Created   int64 `json:"created"`
	Completed int64 `json:"completed,omitempty"`
}

type openCodeRecoveryModel struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
}

type openCodeRecoveryTokens struct {
	Input  int `json:"input"`
	Output int `json:"output"`
}

type openCodeRecoveryUserMessage struct {
	ID   string               `json:"id"`
	Type string               `json:"type"`
	Text string               `json:"text"`
	Time openCodeRecoveryTime `json:"time"`
}

type openCodeRecoveryAssistantMessage struct {
	ID      string                 `json:"id"`
	Type    string                 `json:"type"`
	Agent   string                 `json:"agent"`
	Model   openCodeRecoveryModel  `json:"model"`
	Tokens  openCodeRecoveryTokens `json:"tokens"`
	Content []any                  `json:"content"`
	Time    openCodeRecoveryTime   `json:"time"`
}

type openCodeRecoveryTextPart struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

type openCodeRecoveryToolTime struct {
	Start int64 `json:"start"`
}

type openCodeRecoveryToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type openCodeRecoveryToolState struct {
	Status   string                        `json:"status"`
	Input    json.RawMessage               `json:"input"`
	Content  []openCodeRecoveryToolContent `json:"content,omitempty"`
	Metadata json.RawMessage               `json:"metadata"`
}

type openCodeRecoveryToolPart struct {
	Type  string                    `json:"type"`
	ID    string                    `json:"id"`
	Name  string                    `json:"name"`
	Time  openCodeRecoveryToolTime  `json:"time"`
	State openCodeRecoveryToolState `json:"state"`
}

func loadOpenCodeRunningRecoveryCases(t *testing.T) []openCodeRunningRecoveryCase {
	t.Helper()
	var doc struct {
		Cases []openCodeRunningRecoveryCase `yaml:"cases"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(openCodeRunningSessionRecoveryYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode opencode_running_session_recovery.yaml: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("opencode_running_session_recovery.yaml has no cases")
	}
	return doc.Cases
}

// TestOpenCodeRunningSessionRecoveryPipeline drives a running OpenCode session
// (last assistant message unsettled, split tool part in state "running")
// through two harvests with an unchanged source, then settles the message and
// runs a third harvest.
func TestOpenCodeRunningSessionRecoveryPipeline(t *testing.T) {
	for _, tc := range loadOpenCodeRunningRecoveryCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			root := t.TempDir()
			repoDir := filepath.Join(root, "repo")
			nativeDBPath := filepath.Join(root, "native", "opencode.db")
			peasantDBDir := filepath.Join(root, "peasant-db")
			managedDir := filepath.Join(root, "managed")
			mustMkdir(t, repoDir)
			mustMkdir(t, filepath.Dir(nativeDBPath))
			mustMkdir(t, peasantDBDir)
			mustMkdir(t, managedDir)

			seedRunningOpenCodeSQLiteDB(t, nativeDBPath, repoDir, tc, false)

			db := openManagedRefreshPipelineStore(t, filepath.Join(peasantDBDir, "peasant.db"), managedDir)

			runHarvest := func(label string) (*ingest.PipelineResult, string) {
				t.Helper()
				var logBuf bytes.Buffer
				prev := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
				defer slog.SetDefault(prev)

				fs := &ingest.OSFileSystem{}
				cfg := makePipelineConfig(managedDir)
				cfg.Validator = db
				cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
					ingest.HarnessOpenCode: {Paths: []ingest.ResolvedPath{ingest.ResolvedPath(filepath.Dir(nativeDBPath))}, Enabled: true},
				}
				cfg.StalenessThreshold = 0
				adapters := map[ingest.Harness]ingest.AdapterFactory{
					ingest.HarnessOpenCode: func(f ingest.FileSystem, g ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
						adapter, err := ingest.NewOpenCodeAdapterWithCandidateProbe(
							f, g, s, "latest", mountedCurrentEnvironment{"OPENCODE_DB": nativeDBPath}, fs, ingest.OpenOpenCodeSQLiteSource, ingest.DefaultOpenCodeSQLiteSourceOptions(),
						)
						if err != nil {
							t.Fatalf("%s: NewOpenCodeAdapterWithCandidateProbe: %v", label, err)
						}
						return adapter
					},
				}
				indexers := ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})
				git := &openCodeOracleGitResolver{
					remote:   openCodeOracleDefaultRemote,
					branch:   openCodeOracleDefaultBranch,
					tracking: openCodeOracleDefaultTracking,
				}
				versions := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)
				p, err := newTestPipeline(fs, git, adapters, cfg,
					ingest.WithStore(db),
					ingest.WithMetricsStore(db),
					ingest.WithSalt(db.InstallationSalt()),
					ingest.WithIndexers(indexers),
					ingest.WithLogger(db),
					ingest.WithIndexLogger(db),
					ingest.WithHarvesterVersions(versions),
				)
				if err != nil {
					t.Fatalf("%s: build pipeline: %v", label, err)
				}
				res, err := p.Run(t.Context())
				if err != nil {
					t.Fatalf("%s: run pipeline: %v", label, err)
				}
				return res, logBuf.String()
			}

			// Harvest 1: running session (last assistant message unsettled).
			res1, logs1 := runHarvest("harvest-1")
			if res1.Summary.New != 1 || res1.Summary.Indexed != 1 {
				t.Fatalf("harvest-1 summary = %+v, want New=1 Indexed=1\nsessions=%+v\ndiags=%+v\nlogs:\n%s", res1.Summary, res1.Sessions, res1.Diagnostics, logs1)
			}
			assertNoContentBackfillWarning(t, "harvest-1", res1, logs1)

			// Stored state: format 2, incomplete_new (index_version=0, indexed_at=NULL),
			// capture incomplete/preview_only, viewable via active generation, preview served.
			assertCaptureState(t, db, tc.SessionID, tc.WantFirstStatus, tc.WantFirstFormat, 0, true)

			row1, err := db.SessionByID(t.Context(), tc.SessionID)
			if err != nil || row1 == nil {
				t.Fatalf("harvest-1 SessionByID: row=%v err=%v", row1, err)
			}
			if !row1.Viewable() {
				t.Fatalf("harvest-1 SessionRow.Viewable() = false, want true for active incomplete_new generation")
			}
			_, preview1, err := transcript.BuildSnapshotPreviewBytes(t.Context(), db, schema.SessionID(tc.SessionID))
			if err != nil {
				t.Fatalf("harvest-1 BuildSnapshotPreviewBytes: %v", err)
			}
			if preview1.Diagnostics == nil || !preview1.Diagnostics.Partial {
				t.Fatalf("harvest-1 preview diagnostics = %+v, want Partial=true", preview1.Diagnostics)
			}
			if len(preview1.Turns) < 2 {
				t.Fatalf("harvest-1 preview turns = %d, want at least 2 (settled user + settled assistant prefix)", len(preview1.Turns))
			}

			indexLogCount1 := queryIndexLogCount(t, db, tc.SessionID)
			if indexLogCount1 != 1 {
				t.Fatalf("harvest-1 index_log count = %d, want 1", indexLogCount1)
			}

			// Harvest 2: unchanged source must change nothing and log nothing new.
			res2, logs2 := runHarvest("harvest-2")
			unchangedOnly := res2.Summary.New == 0 && res2.Summary.Updated == 0
			noReindex := res2.Summary.Unchanged == 1 && res2.Summary.Indexed == 0
			if !unchangedOnly || !noReindex {
				t.Fatalf("harvest-2 summary = %+v, want New=0 Updated=0 Unchanged=1 Indexed=0", res2.Summary)
			}
			assertNoContentBackfillWarning(t, "harvest-2", res2, logs2)
			if strings.Contains(logs2, "refresh proof") {
				t.Fatalf("harvest-2 logged unexpected refresh proof on unchanged source:\n%s", logs2)
			}
			indexLogCount2 := queryIndexLogCount(t, db, tc.SessionID)
			if indexLogCount2 != indexLogCount1 {
				t.Fatalf("harvest-2 index_log count = %d, want %d (no new index_log row)", indexLogCount2, indexLogCount1)
			}
			assertCaptureState(t, db, tc.SessionID, tc.WantFirstStatus, tc.WantFirstFormat, 0, true)

			// Settle the last assistant message in the source DB, then run Harvest 3.
			seedRunningOpenCodeSQLiteDB(t, nativeDBPath, repoDir, tc, true)
			future := time.Now().Add(time.Minute)
			if err := os.Chtimes(nativeDBPath, future, future); err != nil {
				t.Fatal(err)
			}
			res3, logs3 := runHarvest("harvest-3")
			if res3.Summary.Updated != 1 || res3.Summary.Indexed != 1 {
				t.Fatalf("harvest-3 summary = %+v, want Updated=1 Indexed=1\nsessions=%+v\nlogs:\n%s", res3.Summary, res3.Sessions, logs3)
			}
			assertNoContentBackfillWarning(t, "harvest-3", res3, logs3)

			targetIndexer := ingest.GenerationTargets(ingest.HarvesterVersionRegistry)[ingest.HarnessOpenCode].IndexerVersion
			assertCaptureState(t, db, tc.SessionID, tc.WantSettledStatus, tc.WantSettledFormat, targetIndexer, false)

			_, full3, err := transcript.BuildSnapshotDetailBytes(t.Context(), db, db, schema.SessionID(tc.SessionID))
			if err != nil {
				t.Fatalf("harvest-3 BuildSnapshotDetailBytes: %v", err)
			}
			if full3.Diagnostics != nil && full3.Diagnostics.Partial {
				t.Fatalf("harvest-3 full detail diagnostics = %+v, want non-partial", full3.Diagnostics)
			}
			if len(full3.Turns) <= len(preview1.Turns) {
				t.Fatalf("harvest-3 full turns = %d, want more than settled prefix %d", len(full3.Turns), len(preview1.Turns))
			}
		})
	}
}

func assertNoContentBackfillWarning(t *testing.T, label string, res *ingest.PipelineResult, logs string) {
	t.Helper()
	if strings.Contains(logs, "content backfill failed") {
		t.Fatalf("%s logged content backfill warning:\n%s", label, logs)
	}
	for _, diag := range res.Diagnostics {
		if diag.ErrorType == "content_recovery_unavailable" || diag.ErrorType == "content_recovery_refused" {
			t.Fatalf("%s emitted content recovery diagnostic: %+v", label, diag)
		}
	}
}

func assertCaptureState(t *testing.T, db *store.Store, sid, wantStatus, wantFormat string, wantIndexerVersion int, wantIndexedAtNil bool) {
	t.Helper()
	conn, err := db.Pool().Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool().Put(conn)

	var status, captureFormat string
	if err := sqlitex.ExecuteTransient(conn, `SELECT status, capture_format FROM session_content_captures WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{sid},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			status = stmt.ColumnText(0)
			captureFormat = stmt.ColumnText(1)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if status != wantStatus || captureFormat != wantFormat {
		t.Fatalf("session_content_captures = (%q, %q), want (%q, %q)", status, captureFormat, wantStatus, wantFormat)
	}

	var indexVersion, indexFormatVersion int
	var indexedAtIsNull bool
	if err := sqlitex.ExecuteTransient(conn, `SELECT index_version, COALESCE(index_format_version, 0), indexed_at IS NULL FROM sessions WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{sid},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			indexVersion = stmt.ColumnInt(0)
			indexFormatVersion = stmt.ColumnInt(1)
			indexedAtIsNull = stmt.ColumnInt(2) == 1
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if indexFormatVersion != 2 {
		t.Fatalf("sessions.index_format_version = %d, want 2", indexFormatVersion)
	}
	if indexVersion != wantIndexerVersion {
		t.Fatalf("sessions.index_version = %d, want %d", indexVersion, wantIndexerVersion)
	}
	if indexedAtIsNull != wantIndexedAtNil {
		t.Fatalf("sessions.indexed_at IS NULL = %v, want %v", indexedAtIsNull, wantIndexedAtNil)
	}
}

func queryIndexLogCount(t *testing.T, db *store.Store, sid string) int {
	t.Helper()
	conn, err := db.Pool().Take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool().Put(conn)
	var count int
	if err := sqlitex.ExecuteTransient(conn, `SELECT COUNT(*) FROM index_log WHERE session_id = ?`, &sqlitex.ExecOptions{
		Args: []any{sid},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			count = stmt.ColumnInt(0)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func seedRunningOpenCodeSQLiteDB(t *testing.T, dbPath, repoDir string, tc openCodeRunningRecoveryCase, settled bool) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("open synthetic opencode db: %v", err)
	}
	defer conn.Close()

	if err := sqlitex.ExecuteScript(conn, `
		CREATE TABLE IF NOT EXISTS project (id TEXT PRIMARY KEY, worktree TEXT, vcs TEXT, name TEXT);
		CREATE TABLE IF NOT EXISTS project_directory (project_id TEXT NOT NULL, directory TEXT NOT NULL, type TEXT);
		CREATE TABLE IF NOT EXISTS session_v2 (
			id TEXT PRIMARY KEY, parent_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL,
			directory TEXT, title TEXT, agent TEXT, tokens_input INTEGER, tokens_output INTEGER,
			tokens_reasoning INTEGER, tokens_cache_read INTEGER, tokens_cache_write INTEGER,
			cost REAL, version TEXT, slug TEXT, revert TEXT, project_id TEXT,
			fork_session_id TEXT, fork_boundary TEXT, model TEXT
		);
		CREATE TABLE IF NOT EXISTS session_message (
			id TEXT NOT NULL, session_id TEXT NOT NULL, type TEXT NOT NULL,
			time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL,
			data TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (session_id, id)
		);
		CREATE INDEX IF NOT EXISTS session_message_seq_idx ON session_message(seq);
		CREATE UNIQUE INDEX IF NOT EXISTS session_message_session_seq_idx ON session_message(session_id, seq);
		DELETE FROM session_message;
		DELETE FROM session_v2;
		DELETE FROM project_directory;
		DELETE FROM project;
	`, nil); err != nil {
		t.Fatalf("init synthetic opencode db schema: %v", err)
	}

	timeUpdated := int64(3000)
	if settled {
		timeUpdated = 4000
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO project(id, worktree, vcs, name) VALUES ('proj_1', ?, 'git', 'repo')`, &sqlitex.ExecOptions{
		Args: []any{repoDir},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO project_directory(project_id, directory, type) VALUES ('proj_1', ?, 'git_worktree')`, &sqlitex.ExecOptions{
		Args: []any{repoDir},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_v2(id, parent_id, time_created, time_updated, directory, title, agent, tokens_input, tokens_output, cost, version, slug, project_id) VALUES (?, NULL, 1000, ?, ?, 'Running Session', 'build', 25, 45, 0.01, '2.4.2', 'running-session', 'proj_1')`, &sqlitex.ExecOptions{
		Args: []any{tc.SessionID, timeUpdated, repoDir},
	}); err != nil {
		t.Fatal(err)
	}

	// Settled user message (seq 0) + settled assistant message (seq 1).
	userJSON, _ := json.Marshal(openCodeRecoveryUserMessage{
		ID:   "msg_1",
		Type: "user",
		Text: tc.SettledUserText,
		Time: openCodeRecoveryTime{Created: 1000},
	})
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_message(id, session_id, type, time_created, time_updated, data, seq) VALUES ('msg_1', ?, 'user', 1000, 1000, ?, 0)`, &sqlitex.ExecOptions{Args: []any{tc.SessionID, string(userJSON)}}); err != nil {
		t.Fatal(err)
	}

	asst1JSON, _ := json.Marshal(openCodeRecoveryAssistantMessage{
		ID:     "msg_2",
		Type:   "assistant",
		Agent:  "build",
		Model:  openCodeRecoveryModel{ID: "synthetic-model", ProviderID: "synthetic-provider"},
		Tokens: openCodeRecoveryTokens{Input: 10, Output: 20},
		Content: []any{
			openCodeRecoveryTextPart{Type: "text", ID: "prt_2", Text: tc.SettledAssistantText},
		},
		Time: openCodeRecoveryTime{Created: 1500, Completed: 2000},
	})
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_message(id, session_id, type, time_created, time_updated, data, seq) VALUES ('msg_2', ?, 'assistant', 1500, 2000, ?, 1)`, &sqlitex.ExecOptions{Args: []any{tc.SessionID, string(asst1JSON)}}); err != nil {
		t.Fatal(err)
	}

	// Last assistant message: unsettled while running, settled when settled=true.
	asst2Time := openCodeRecoveryTime{Created: 2500}
	toolState := openCodeRecoveryToolState{
		Status:   "running",
		Input:    json.RawMessage(tc.RunningToolInput),
		Metadata: json.RawMessage("{}"),
	}
	if settled {
		asst2Time.Completed = 4000
		toolState = openCodeRecoveryToolState{
			Status: "completed",
			Input:  json.RawMessage(tc.RunningToolInput),
			Content: []openCodeRecoveryToolContent{
				{Type: "text", Text: tc.SettledToolOutput},
			},
			Metadata: json.RawMessage("{}"),
		}
	}
	asst2JSON, _ := json.Marshal(openCodeRecoveryAssistantMessage{
		ID:     "msg_3",
		Type:   "assistant",
		Agent:  "build",
		Model:  openCodeRecoveryModel{ID: "synthetic-model", ProviderID: "synthetic-provider"},
		Tokens: openCodeRecoveryTokens{Input: 15, Output: 25},
		Content: []any{
			openCodeRecoveryToolPart{
				Type:  "tool",
				ID:    "prt_3",
				Name:  tc.RunningToolName,
				Time:  openCodeRecoveryToolTime{Start: 2600},
				State: toolState,
			},
		},
		Time: asst2Time,
	})
	if err := sqlitex.ExecuteTransient(conn, `INSERT INTO session_message(id, session_id, type, time_created, time_updated, data, seq) VALUES ('msg_3', ?, 'assistant', 2500, ?, ?, 2)`, &sqlitex.ExecOptions{Args: []any{tc.SessionID, timeUpdated, string(asst2JSON)}}); err != nil {
		t.Fatal(err)
	}
}
