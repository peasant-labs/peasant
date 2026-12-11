package ingest_test

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/opencode_running_session.yaml
var openCodeRunningSessionYAML []byte

type openCodeRunningSessionCase struct {
	Name                       string `yaml:"name"`
	SessionID                  string `yaml:"session_id"`
	Title                      string `yaml:"title"`
	HarvestCount               int    `yaml:"harvest_count"`
	SettleOnSecondHarvest      bool   `yaml:"settle_on_second_harvest"`
	SimulateIncompleteCapture  bool   `yaml:"simulate_incomplete_capture"`
	ExpectedCaptureStatus      string `yaml:"expected_capture_status"`
	ExpectedCaptureFormat      string `yaml:"expected_capture_format"`
	ExpectedIndexVersionZero   bool   `yaml:"expected_index_version_zero"`
	ExpectedIndexFormatVersion int    `yaml:"expected_index_format_version"`
	ExpectedIncompleteListed   bool   `yaml:"expected_incomplete_listed"`
	ExpectedDetailServed       bool   `yaml:"expected_detail_served"`
	ExpectedDetailPartial      bool   `yaml:"expected_detail_partial"`
	ExpectedDetailTurnCount    int    `yaml:"expected_detail_turn_count"`
	ExpectedExportSucceeds     bool   `yaml:"expected_export_succeeds"`
	ExpectedExportTurnCount    int    `yaml:"expected_export_turn_count"`
}

// openCodeRunningState is what a harvest stores for a session whose last
// assistant message has not settled.
type openCodeRunningState struct {
	CaptureStatus      string `yaml:"capture_status"`
	CaptureFormat      string `yaml:"capture_format"`
	IndexVersion       int    `yaml:"index_version"`
	IndexFormatVersion int    `yaml:"index_format_version"`
}

type openCodeRunningSessionFixture struct {
	RunningState openCodeRunningState         `yaml:"running_state"`
	Cases        []openCodeRunningSessionCase `yaml:"cases"`
}

const openCodeRunningSessionFixtureName = "opencode running session"

//go:embed testdata/opencode_running_session.manifest.yaml
var openCodeRunningSessionManifestYAML []byte

func loadOpenCodeRunningSessionFixture(t testing.TB) openCodeRunningSessionFixture {
	t.Helper()
	var fixture openCodeRunningSessionFixture
	if err := testutil.DecodeFixtureYAML(openCodeRunningSessionYAML, &fixture); err != nil {
		t.Fatalf("decode OpenCode running session fixture: %v", err)
	}
	seen := make(map[string]struct{}, len(fixture.Cases))
	for _, testCase := range fixture.Cases {
		if testCase.Name == "" || testCase.SessionID == "" || testCase.HarvestCount < 1 {
			t.Fatalf("OpenCode running session case is incomplete: %+v", testCase)
		}
		if _, dup := seen[testCase.Name]; dup {
			t.Fatalf("OpenCode running session fixture duplicates case %q", testCase.Name)
		}
		seen[testCase.Name] = struct{}{}
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(openCodeRunningSessionManifestYAML, openCodeRunningSessionFixtureName)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, testCase := range fixture.Cases {
		names = append(names, testCase.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, openCodeRunningSessionFixtureName); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func seedRunningOpenCodeDB(t *testing.T, dbPath, repoDir, nativeSessionID, title string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(dbPath))
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("open synthetic OpenCode DB: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if err := sqlitex.ExecuteTransient(conn, `PRAGMA synchronous = OFF;`, nil); err != nil {
		t.Fatalf("set PRAGMA synchronous = OFF: %v", err)
	}

	const schemaSQL = `
CREATE TABLE session (
  id TEXT PRIMARY KEY,
  parent_id TEXT,
  time_created INTEGER NOT NULL DEFAULT 0,
  time_updated INTEGER NOT NULL DEFAULT 0,
  directory TEXT,
  title TEXT,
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
);
CREATE TABLE session_message (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  type TEXT NOT NULL,
  time_created INTEGER NOT NULL,
  time_updated INTEGER NOT NULL,
  data TEXT NOT NULL,
  seq INTEGER NOT NULL,
  FOREIGN KEY (session_id) REFERENCES session(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX session_message_session_seq_idx ON session_message(session_id, seq);
CREATE INDEX session_message_seq_idx ON session_message(seq);
CREATE TABLE session_part (
  message_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  ordinal INTEGER NOT NULL,
  type TEXT NOT NULL,
  call_id TEXT,
  time_created INTEGER NOT NULL,
  time_updated INTEGER NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (message_id, ordinal),
  FOREIGN KEY (message_id) REFERENCES session_message(id) ON DELETE CASCADE,
  FOREIGN KEY (session_id) REFERENCES session(id) ON DELETE CASCADE
);
CREATE INDEX session_part_session_message_idx ON session_part(session_id, message_id, ordinal);
`
	if err := sqlitex.ExecuteScript(conn, schemaSQL, nil); err != nil {
		t.Fatalf("create synthetic OpenCode schema: %v", err)
	}

	endTx := sqlitex.Transaction(conn)
	var seedErr error
	defer func() { endTx(&seedErr) }()

	if seedErr = sqlitex.ExecuteTransient(conn, `
INSERT INTO session (id, parent_id, time_created, time_updated, directory, title, version)
VALUES (?1, NULL, 1776000000000, 1776000003000, ?2, ?3, '2.4.2')`, &sqlitex.ExecOptions{Args: []any{nativeSessionID, repoDir, title}}); seedErr != nil {
		t.Fatalf("seed synthetic OpenCode session: %v", seedErr)
	}
	if seedErr = sqlitex.ExecuteTransient(conn, `
INSERT INTO session_message (id, session_id, type, time_created, time_updated, data, seq)
VALUES
  ('msg_001', ?1, 'user', 1776000001000, 1776000001000,
   '{"text":"Run the synthetic check.","time":{"created":1776000001000}}', 1),
  ('msg_002', ?1, 'assistant', 1776000002000, 1776000002500,
   '{"agent":"build","model":{"id":"claude-sonnet-4","providerID":"anthropic"},"content":[],"finish":"stop","time":{"created":1776000002000,"streamed":1776000002500,"completed":1776000002500}}', 2),
  ('msg_003', ?1, 'assistant', 1776000003000, 1776000003000,
   '{"agent":"build","model":{"id":"claude-sonnet-4","providerID":"anthropic"},"content":[],"time":{"created":1776000003000}}', 3)`, &sqlitex.ExecOptions{Args: []any{nativeSessionID}}); seedErr != nil {
		t.Fatalf("seed synthetic OpenCode messages: %v", seedErr)
	}
	if seedErr = sqlitex.ExecuteTransient(conn, `
INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
VALUES
  ('msg_002', ?1, 0, 'text', NULL, 1776000002100, 1776000002100,
   '{"type":"text","text":"Starting the synthetic check now."}'),
  ('msg_003', ?1, 0, 'tool', 'call_001', 1776000003100, 1776000003100,
   '{"type":"tool","id":"call_001","name":"bash","executed":false,"state":{"status":"running","input":{"command":"echo ok"},"metadata":{}},"time":{"created":1776000003100}}')`, &sqlitex.ExecOptions{Args: []any{nativeSessionID}}); seedErr != nil {
		t.Fatalf("seed synthetic OpenCode parts: %v", seedErr)
	}
}

func settleRunningOpenCodeDB(t testing.TB, dbPath, nativeSessionID string) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open synthetic OpenCode DB for settle: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if err := sqlitex.ExecuteTransient(conn, `PRAGMA synchronous = OFF;`, nil); err != nil {
		t.Fatalf("set PRAGMA synchronous = OFF: %v", err)
	}
	endTx := sqlitex.Transaction(conn)
	var settleErr error
	defer func() { endTx(&settleErr) }()

	if settleErr = sqlitex.ExecuteTransient(conn, `
UPDATE session
SET time_updated = 1776000004000
WHERE id = ?1`, &sqlitex.ExecOptions{Args: []any{nativeSessionID}}); settleErr != nil {
		t.Fatalf("settle synthetic OpenCode session: %v", settleErr)
	}
	if settleErr = sqlitex.ExecuteTransient(conn, `
UPDATE session_message
SET time_updated = 1776000004000,
    data = '{"agent":"build","model":{"id":"claude-sonnet-4","providerID":"anthropic"},"content":[],"finish":"stop","time":{"created":1776000003000,"streamed":1776000004000,"completed":1776000004000}}'
WHERE id = 'msg_003' AND session_id = ?1`, &sqlitex.ExecOptions{Args: []any{nativeSessionID}}); settleErr != nil {
		t.Fatalf("settle synthetic OpenCode message: %v", settleErr)
	}
	if settleErr = sqlitex.ExecuteTransient(conn, `
UPDATE session_part
SET time_updated = 1776000004000,
    data = '{"type":"tool","id":"call_001","name":"bash","executed":true,"state":{"status":"completed","input":{"command":"echo ok"},"content":[{"type":"text","text":"ok"}],"metadata":{"status":"completed","exit":0}},"time":{"created":1776000003100,"completed":1776000004000}}'
WHERE message_id = 'msg_003' AND session_id = ?1 AND ordinal = 0`, &sqlitex.ExecOptions{Args: []any{nativeSessionID}}); settleErr != nil {
		t.Fatalf("settle synthetic OpenCode part: %v", settleErr)
	}
}

type runningOpenCodeEnv map[string]string

func (e runningOpenCodeEnv) LookupEnv(key string) (string, bool) {
	v, ok := e[key]
	return v, ok
}

type syncWarnBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncWarnBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncWarnBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func runRunningOpenCodeHarvest(t *testing.T, db *store.Store, sourceDir, nativeDBPath, managedDir string) (*ingest.PipelineResult, string) {
	t.Helper()
	var warnBuf syncWarnBuffer
	warnLogger := slog.New(slog.NewJSONHandler(&warnBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	fs := &ingest.OSFileSystem{}
	cfg := makePipelineConfig(managedDir)
	cfg.Validator = db
	cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
		ingest.HarnessOpenCode: {Paths: []ingest.ResolvedPath{ingest.ResolvedPath(sourceDir)}, Enabled: true},
	}
	cfg.StalenessThreshold = 0

	env := runningOpenCodeEnv{"OPENCODE_DB": nativeDBPath}
	adapters := map[ingest.Harness]ingest.AdapterFactory{
		ingest.HarnessOpenCode: func(f ingest.FileSystem, g ingest.GitResolver, s salt.Salt) ingest.SourceAdapter {
			adapter, err := ingest.NewOpenCodeAdapterWithCandidateProbe(
				f, g, s, "latest", env, fs, ingest.OpenOpenCodeSQLiteSource, ingest.DefaultOpenCodeSQLiteSourceOptions(),
			)
			if err != nil {
				// The pipeline may build adapters on its own goroutine.
				t.Errorf("NewOpenCodeAdapterWithCandidateProbe: %v", err)
				return nil
			}
			return adapter
		},
	}
	opts := []ingest.PipelineOption{
		ingest.WithStore(db),
		ingest.WithMetricsStore(db),
		ingest.WithSalt(db.InstallationSalt()),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
		ingest.WithLogger(db),
		ingest.WithIndexLogger(db),
		ingest.WithSlogLogger(warnLogger),
	}
	p, err := newTestPipeline(fs, testutil.DefaultGitResolver(), adapters, cfg, opts...)
	if err != nil {
		t.Fatalf("build pipeline: %v", err)
	}
	res, err := p.Run(t.Context())
	if err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	return res, warnBuf.String()
}

type storedSessionState struct {
	sessionID          ingest.SessionID
	indexVersion       int
	indexFormatVersion int
	captureStatus      ingest.ContentCaptureStatus
	captureFormat      ingest.ContentCaptureFormat
}

func readStoredSessionState(t *testing.T, dbPath, nativeSessionID string) storedSessionState {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadOnly)
	if err != nil {
		t.Fatalf("open peasant store for state check: %v", err)
	}
	defer func() { _ = conn.Close() }()

	var out storedSessionState
	found := false
	err = sqlitex.ExecuteTransient(conn, `
SELECT s.session_id, s.index_version, COALESCE(s.index_format_version, 0),
       COALESCE(c.status, ''), COALESCE(c.capture_format, '')
FROM sessions s
LEFT JOIN session_content_captures c ON c.session_id = s.session_id
WHERE s.session_id = ?1`, &sqlitex.ExecOptions{
		Args: []any{nativeSessionID},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			sid, err := ingest.NewSessionID(stmt.ColumnText(0))
			if err != nil {
				return err
			}
			status, err := ingest.NewContentCaptureStatus(stmt.ColumnText(3))
			if err != nil {
				return err
			}
			format, err := ingest.NewContentCaptureFormat(stmt.ColumnText(4))
			if err != nil {
				return err
			}
			out = storedSessionState{
				sessionID:          sid,
				indexVersion:       stmt.ColumnInt(1),
				indexFormatVersion: stmt.ColumnInt(2),
				captureStatus:      status,
				captureFormat:      format,
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("query stored session state: %v", err)
	}
	if !found {
		t.Fatalf("stored session for native ID %s not found", nativeSessionID)
	}
	return out
}

func markSessionCaptureIncompleteForBackfillTest(t *testing.T, dbPath string, sid ingest.SessionID) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open peasant store to mark incomplete capture: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if err := sqlitex.ExecuteTransient(conn, `
UPDATE session_content_captures
SET status = ?1, full_capture_sha256 = NULL
WHERE session_id = ?2`, &sqlitex.ExecOptions{
		Args: []any{string(ingest.ContentCaptureIncomplete), sid.String()},
	}); err != nil {
		t.Fatalf("mark capture incomplete: %v", err)
	}
}

func assertNoRecoveryDiagnostics(t *testing.T, res *ingest.PipelineResult, warnLog string) {
	t.Helper()
	if strings.Contains(warnLog, "content backfill failed") {
		t.Fatalf("unexpected content backfill warning logged:\n%s", warnLog)
	}
	for _, entry := range res.Diagnostics {
		if entry.ErrorType == "content_recovery_unavailable" || entry.ErrorType == "content_recovery_refused" {
			t.Fatalf("unexpected recovery diagnostic %+v", entry)
		}
	}
	if res.Summary.Errors != 0 {
		t.Fatalf("unexpected pipeline summary errors: %+v sessions=%+v warn=%s", res.Summary, res.Sessions, warnLog)
	}
}

func TestOpenCodeRunningSessionRecovery(t *testing.T) {
	t.Parallel()
	fixture := loadOpenCodeRunningSessionFixture(t)
	for _, testCase := range fixture.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			repoDir := filepath.Join(root, "repo")
			sourceDir := filepath.Join(root, "native")
			nativeDBPath := filepath.Join(sourceDir, "opencode.db")
			peasantDBDir := filepath.Join(root, "peasant-db")
			managedDir := filepath.Join(root, "managed")
			mustMkdir(t, repoDir)
			mustMkdir(t, peasantDBDir)
			mustMkdir(t, managedDir)

			seedRunningOpenCodeDB(t, nativeDBPath, repoDir, testCase.SessionID, testCase.Title)
			if testCase.SimulateIncompleteCapture {
				settleRunningOpenCodeDB(t, nativeDBPath, testCase.SessionID)
			}

			db := openManagedRefreshPipelineStore(t, peasantDBDir, managedDir)
			t.Cleanup(func() { _ = db.Close() })
			peasantDBPath := filepath.Join(peasantDBDir, "peasant.db")

			var state storedSessionState
			for harvest := 1; harvest <= testCase.HarvestCount; harvest++ {
				if harvest == 2 && testCase.SettleOnSecondHarvest && !testCase.SimulateIncompleteCapture {
					settleRunningOpenCodeDB(t, nativeDBPath, testCase.SessionID)
				}
				if harvest == 2 && testCase.SimulateIncompleteCapture {
					markSessionCaptureIncompleteForBackfillTest(t, peasantDBPath, state.sessionID)
				}

				res, warnLog := runRunningOpenCodeHarvest(t, db, sourceDir, nativeDBPath, managedDir)
				assertNoRecoveryDiagnostics(t, res, warnLog)
				state = readStoredSessionState(t, peasantDBPath, testCase.SessionID)

				if harvest == 1 && !testCase.SimulateIncompleteCapture {
					// The source is still running at the first harvest.
					running := fixture.RunningState
					wantStatus, err := ingest.NewContentCaptureStatus(running.CaptureStatus)
					if err != nil {
						t.Fatal(err)
					}
					wantFormat, err := ingest.NewContentCaptureFormat(running.CaptureFormat)
					if err != nil {
						t.Fatal(err)
					}
					if state.captureStatus != wantStatus || state.captureFormat != wantFormat {
						t.Fatalf("harvest 1 capture = (%s, %s), want the running state (%s, %s)", state.captureStatus, state.captureFormat, wantStatus, wantFormat)
					}
					if state.indexVersion != running.IndexVersion || state.indexFormatVersion != running.IndexFormatVersion {
						t.Fatalf("harvest 1 index_version = %d, index_format_version = %d, want the running state %d, %d", state.indexVersion, state.indexFormatVersion, running.IndexVersion, running.IndexFormatVersion)
					}
				}
			}

			wantStatus, err := ingest.NewContentCaptureStatus(testCase.ExpectedCaptureStatus)
			if err != nil {
				t.Fatal(err)
			}
			wantFormat, err := ingest.NewContentCaptureFormat(testCase.ExpectedCaptureFormat)
			if err != nil {
				t.Fatal(err)
			}
			if state.captureStatus != wantStatus || state.captureFormat != wantFormat {
				t.Fatalf("final capture = (%s, %s), want (%s, %s)", state.captureStatus, state.captureFormat, wantStatus, wantFormat)
			}
			if testCase.ExpectedIndexVersionZero {
				if state.indexVersion != 0 {
					t.Fatalf("final index_version = %d, want 0", state.indexVersion)
				}
			} else {
				wantIndexerVersion := ingest.GenerationRepairTargets[ingest.HarnessOpenCode].IndexerVersion
				if state.indexVersion != wantIndexerVersion {
					t.Fatalf("final index_version = %d, want current OpenCode indexer version %d", state.indexVersion, wantIndexerVersion)
				}
			}
			if state.indexFormatVersion != testCase.ExpectedIndexFormatVersion {
				t.Fatalf("final index_format_version = %d, want %d", state.indexFormatVersion, testCase.ExpectedIndexFormatVersion)
			}

			incompleteTargets, err := db.ListContentCaptureIncompleteSessionsAfter(t.Context(), "", 100, ingest.AllStoredSessions())
			if err != nil {
				t.Fatalf("ListContentCaptureIncompleteSessionsAfter: %v", err)
			}
			listed := false
			for _, target := range incompleteTargets {
				if target.SessionID == state.sessionID {
					listed = true
				}
			}
			if listed != testCase.ExpectedIncompleteListed {
				t.Fatalf("ListContentCaptureIncompleteSessionsAfter listed=%v, want %v (targets=%+v)", listed, testCase.ExpectedIncompleteListed, incompleteTargets)
			}

			if testCase.ExpectedDetailServed {
				legacyCalled := false
				legacy := func(context.Context, string) (*schema.SessionDetailPayload, error) {
					legacyCalled = true
					return nil, errors.New("legacy fallback must not be called")
				}
				detail, err := api.DetailPayloadWithReader(t.Context(), db, db, state.sessionID.String(), legacy)
				if err != nil {
					t.Fatalf("api.DetailPayloadWithReader: %v", err)
				}
				if legacyCalled {
					t.Fatal("api.DetailPayloadWithReader unexpectedly called legacy fallback")
				}
				isPartial := detail.Diagnostics != nil && detail.Diagnostics.Partial
				if isPartial != testCase.ExpectedDetailPartial {
					t.Fatalf("detail.Diagnostics.Partial = %v, want %v (diagnostics=%+v)", isPartial, testCase.ExpectedDetailPartial, detail.Diagnostics)
				}
				if len(detail.Turns) != testCase.ExpectedDetailTurnCount {
					t.Fatalf("detail turn count = %d, want %d (turns=%+v)", len(detail.Turns), testCase.ExpectedDetailTurnCount, detail.Turns)
				}
			}

			exported, exportErr := export.ExportSession(t.Context(), db, &ingest.OSFileSystem{}, state.sessionID.String(), managedDir)
			if testCase.ExpectedExportSucceeds {
				if exportErr != nil {
					t.Fatalf("export.ExportSession failed: %v", exportErr)
				}
				if len(exported.Turns) != testCase.ExpectedExportTurnCount {
					t.Fatalf("exported turn count = %d, want %d", len(exported.Turns), testCase.ExpectedExportTurnCount)
				}
			} else if exportErr == nil {
				t.Fatalf("export.ExportSession unexpectedly succeeded for incomplete session: turns=%d", len(exported.Turns))
			}
		})
	}
}
