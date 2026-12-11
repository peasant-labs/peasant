package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/opencode_v2_switch.yaml
var openCodeV2SwitchYAML []byte

//go:embed testdata/opencode_v2_switch.manifest.yaml
var openCodeV2SwitchManifestYAML []byte

const (
	openCodeV2SwitchFixtureName      = "opencode v2 switch"
	openCodeV2SwitchTranscriptSuffix = "--transcript.json"
	openCodeV2SwitchProjectID        = "proj_v2_switch"
)

// openCodeV2SwitchSessionClockMs is the session clock OpenCode records for a
// seeded session: the time of its last message. OpenCode's migration copies
// this clock unchanged. A clock later than the last message reads as moved on
// every harvest and sends each stored row to a native compare, which would
// switch the row without the representation trigger and hide its absence.
func openCodeV2SwitchSessionClockMs(turns int) int64 {
	return int64(1000 + (turns-1)*2 + 1)
}

type openCodeV2SwitchFixture struct {
	Cases []openCodeV2SwitchCase `yaml:"cases"`
}

// openCodeV2SwitchMigration is what OpenCode's v1-to-v2 migration did to a
// seeded session.
type openCodeV2SwitchMigration string

const (
	openCodeV2MigrationNone        openCodeV2SwitchMigration = "none"
	openCodeV2MigrationSchemaOnly  openCodeV2SwitchMigration = "schema_only"
	openCodeV2MigrationInline      openCodeV2SwitchMigration = "inline"
	openCodeV2MigrationSplitParts  openCodeV2SwitchMigration = "split_parts"
	openCodeV2MigrationControlOnly openCodeV2SwitchMigration = "control_only"
)

var allOpenCodeV2SwitchMigrations = []openCodeV2SwitchMigration{
	openCodeV2MigrationNone, openCodeV2MigrationSchemaOnly, openCodeV2MigrationInline,
	openCodeV2MigrationSplitParts, openCodeV2MigrationControlOnly,
}

// openCodeV2SwitchStore is the store target a case harvests into.
type openCodeV2SwitchStore string

const (
	openCodeV2StoreManaged  openCodeV2SwitchStore = "managed"
	openCodeV2StoreBaseline openCodeV2SwitchStore = "baseline"
)

var allOpenCodeV2SwitchStores = []openCodeV2SwitchStore{openCodeV2StoreManaged, openCodeV2StoreBaseline}

// openCodeV2SwitchFollowUp is the harvest a case runs after the switch.
type openCodeV2SwitchFollowUp string

const (
	openCodeV2FollowUpNone         openCodeV2SwitchFollowUp = "none"
	openCodeV2FollowUpOrdinary     openCodeV2SwitchFollowUp = "ordinary"
	openCodeV2FollowUpMetadataBump openCodeV2SwitchFollowUp = "metadata_bump"
)

var allOpenCodeV2SwitchFollowUps = []openCodeV2SwitchFollowUp{
	openCodeV2FollowUpNone, openCodeV2FollowUpOrdinary, openCodeV2FollowUpMetadataBump,
}

type openCodeV2SwitchCase struct {
	Name                       string                    `yaml:"name"`
	StoreMode                  openCodeV2SwitchStore     `yaml:"store_mode"`
	MigrationMode              openCodeV2SwitchMigration `yaml:"migration_mode"`
	HybridBeforeFirstHarvest   bool                      `yaml:"hybrid_before_first_harvest"`
	ClearFingerprint           bool                      `yaml:"clear_fingerprint"`
	DeleteCaptureRow           bool                      `yaml:"delete_capture_row"`
	ForceOriginZero            bool                      `yaml:"force_origin_zero"`
	ThirdHarvest               openCodeV2SwitchFollowUp  `yaml:"third_harvest"`
	ExpectSwitched             bool                      `yaml:"expect_switched"`
	ExpectOrigin               int                       `yaml:"expect_origin"`
	ExpectIndexVersion         int                       `yaml:"expect_index_version"`
	ExpectOutcomeReason        string                    `yaml:"expect_outcome_reason"`
	ExpectFingerprintPopulated bool                      `yaml:"expect_fingerprint_populated"`
	ExpectSplitText            string                    `yaml:"expect_split_text"`
	ExpectDetailText           string                    `yaml:"expect_detail_text"`
}

func loadOpenCodeV2SwitchFixture(t *testing.T) openCodeV2SwitchFixture {
	t.Helper()
	var fixture openCodeV2SwitchFixture
	decoder := yaml.NewDecoder(strings.NewReader(string(openCodeV2SwitchYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode %s fixture: %v", openCodeV2SwitchFixtureName, err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(openCodeV2SwitchManifestYAML, openCodeV2SwitchFixtureName)
	if err != nil {
		t.Fatal(err)
	}
	actual := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		actual = append(actual, c.Name)
		if !slices.Contains(allOpenCodeV2SwitchStores, c.StoreMode) ||
			!slices.Contains(allOpenCodeV2SwitchMigrations, c.MigrationMode) ||
			!slices.Contains(allOpenCodeV2SwitchFollowUps, c.ThirdHarvest) {
			t.Fatalf("%s fixture case %q names an unknown store %q, migration %q or follow-up harvest %q", openCodeV2SwitchFixtureName, c.Name, c.StoreMode, c.MigrationMode, c.ThirdHarvest)
		}
		if _, err := ingest.NewTranscriptOrigin(c.ExpectOrigin); err != nil {
			t.Fatalf("%s fixture case %q invalid expect_origin %d: %v", openCodeV2SwitchFixtureName, c.Name, c.ExpectOrigin, err)
		}
		if _, err := ingest.NewOutcomeReason(c.ExpectOutcomeReason); err != nil {
			t.Fatalf("%s fixture case %q invalid expect_outcome_reason %q: %v", openCodeV2SwitchFixtureName, c.Name, c.ExpectOutcomeReason, err)
		}
	}
	if err := testutil.ValidateRequiredNames(manifest, actual, openCodeV2SwitchFixtureName); err != nil {
		t.Fatal(err)
	}
	return fixture
}

type openCodeV2SwitchHarness struct {
	root         string
	sourceRoot   string
	nativeDBPath string
	peasantDBDir string
	managedDir   string
	repoDir      string
	db           *store.Store
	managed      bool
}

func newOpenCodeV2SwitchHarness(t testing.TB, managed bool) *openCodeV2SwitchHarness {
	t.Helper()
	root := t.TempDir()
	repoDir := filepath.Join(root, "repo")
	nativeDBPath := filepath.Join(root, "native", "opencode.db")
	peasantDBDir := filepath.Join(root, "peasant-db")
	managedDir := filepath.Join(root, "managed")
	for _, dir := range []string{repoDir, filepath.Dir(nativeDBPath), peasantDBDir, managedDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := &openCodeV2SwitchHarness{
		root:         root,
		sourceRoot:   filepath.Dir(nativeDBPath),
		nativeDBPath: nativeDBPath,
		peasantDBDir: peasantDBDir,
		managedDir:   managedDir,
		repoDir:      repoDir,
		managed:      managed,
	}
	h.db = openSwitchStore(t, filepath.Join(peasantDBDir, "peasant.db"), managedDir, managed)
	t.Cleanup(func() {
		if h.db != nil {
			_ = h.db.Close()
		}
	})
	return h
}

func openSwitchStore(t testing.TB, dbPath, managedDir string, managed bool) *store.Store {
	t.Helper()
	var opts []store.OpenOption
	if managed {
		var err error
		opts, err = store.ManagedGenerationOptions(managedDir)
		if err != nil {
			t.Fatalf("managed generation options: %v", err)
		}
	}
	db, err := store.Open(dbPath, opts...)
	if err != nil {
		t.Fatalf("open store (managed=%v): %v", managed, err)
	}
	return db
}

// skipSeedFsync stops the seeding connection from syncing each autocommitted
// insert to disk. The setting belongs to this connection only, so the
// adapter's own reads of the synthetic database are unchanged.
func skipSeedFsync(t testing.TB, conn *sqlite.Conn) {
	t.Helper()
	if err := sqlitex.ExecuteTransient(conn, "PRAGMA synchronous = OFF", nil); err != nil {
		t.Fatalf("seed native opencode sqlite: disable sync: %v", err)
	}
}

func seedV1OpenCodeDB(t testing.TB, dbPath, repoDir, sessionID string, turns int) {
	t.Helper()
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatalf("open native opencode sqlite %s: %v", dbPath, err)
	}
	defer func() { _ = conn.Close() }()
	skipSeedFsync(t, conn)

	ddl := `
CREATE TABLE IF NOT EXISTS project (
	id TEXT PRIMARY KEY,
	worktree TEXT,
	vcs TEXT,
	name TEXT
);
CREATE TABLE IF NOT EXISTS project_directory (
	project_id TEXT NOT NULL,
	directory TEXT NOT NULL,
	type TEXT
);
CREATE TABLE IF NOT EXISTS session (
	id TEXT PRIMARY KEY,
	parent_id TEXT,
	time_created INTEGER NOT NULL,
	time_updated INTEGER NOT NULL,
	directory TEXT,
	title TEXT
);
CREATE TABLE IF NOT EXISTS message (
	id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	time_created INTEGER NOT NULL,
	time_updated INTEGER NOT NULL,
	data TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS part (
	id TEXT PRIMARY KEY,
	message_id TEXT NOT NULL,
	session_id TEXT NOT NULL,
	time_created INTEGER NOT NULL,
	time_updated INTEGER NOT NULL,
	data TEXT NOT NULL
);
`
	if err := sqlitex.ExecuteScript(conn, ddl, nil); err != nil {
		t.Fatalf("create v1 opencode schema: %v", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if err := sqlitex.Execute(conn, q, &sqlitex.ExecOptions{Args: args}); err != nil {
			t.Fatalf("seed v1 opencode (%s): %v", q, err)
		}
	}
	exec(`INSERT OR IGNORE INTO project (id, worktree, vcs, name) VALUES (?1, ?2, 'git', 'switch-proj')`, openCodeV2SwitchProjectID, repoDir)
	exec(`INSERT OR IGNORE INTO project_directory (project_id, directory, type) VALUES (?1, ?2, 'git_worktree')`, openCodeV2SwitchProjectID, repoDir)
	exec(`INSERT INTO session (id, time_created, time_updated, directory, title) VALUES (?1, 1000, ?2, ?3, 'v1 session')`, sessionID, openCodeV2SwitchSessionClockMs(turns), repoDir)
	for i := 0; i < turns; i++ {
		uMsgID := fmt.Sprintf("msg_v1_u_%s_%d", sessionID, i)
		aMsgID := fmt.Sprintf("msg_v1_a_%s_%d", sessionID, i)
		uPartID := fmt.Sprintf("part_v1_u_%s_%d", sessionID, i)
		aPartID := fmt.Sprintf("part_v1_a_%s_%d", sessionID, i)
		ts := int64(1000 + i*2)
		exec(`INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES (?1, ?2, ?3, ?3, '{"role":"user"}')`, uMsgID, sessionID, ts)
		exec(`INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES (?1, ?2, ?3, ?4, ?4, '{"type":"text","text":"legacy v1 question"}')`, uPartID, uMsgID, sessionID, ts)
		exec(`INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES (?1, ?2, ?3, ?3, '{"role":"assistant"}')`, aMsgID, sessionID, ts+1)
		exec(`INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES (?1, ?2, ?3, ?4, ?4, '{"type":"text","text":"legacy v1 answer"}')`, aPartID, aMsgID, sessionID, ts+1)
	}
}

func ensureV2OpenCodeSchema(t testing.TB, conn *sqlite.Conn) {
	t.Helper()
	ddl := `
CREATE TABLE IF NOT EXISTS session_v2 (
	id TEXT PRIMARY KEY,
	parent_id TEXT,
	time_created INTEGER NOT NULL,
	time_updated INTEGER NOT NULL,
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
	revert TEXT,
	project_id TEXT,
	fork_session_id TEXT,
	fork_boundary TEXT,
	model TEXT
);
CREATE TABLE IF NOT EXISTS session_message (
	id TEXT NOT NULL,
	session_id TEXT NOT NULL,
	type TEXT NOT NULL,
	time_created INTEGER NOT NULL,
	time_updated INTEGER NOT NULL,
	data TEXT NOT NULL,
	seq INTEGER NOT NULL,
	PRIMARY KEY (session_id, id)
);
CREATE INDEX IF NOT EXISTS session_message_seq_idx ON session_message(seq);
CREATE UNIQUE INDEX IF NOT EXISTS session_message_session_seq_idx ON session_message(session_id, seq);
CREATE TABLE IF NOT EXISTS session_part (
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
	FOREIGN KEY (session_id) REFERENCES session_v2(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS session_part_session_message_idx ON session_part(session_id, message_id, ordinal);
`
	if err := sqlitex.ExecuteScript(conn, ddl, nil); err != nil {
		t.Fatalf("create v2 opencode schema: %v", err)
	}
}

func migrateSessionToV2(t testing.TB, dbPath, repoDir, sessionID string, mode openCodeV2SwitchMigration, turns int) {
	t.Helper()
	if mode == openCodeV2MigrationNone {
		return
	}
	conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open native opencode sqlite %s: %v", dbPath, err)
	}
	defer func() { _ = conn.Close() }()
	skipSeedFsync(t, conn)
	ensureV2OpenCodeSchema(t, conn)
	if mode == openCodeV2MigrationSchemaOnly {
		// OpenCode created the current tables but did not copy this session.
		return
	}

	exec := func(q string, args ...any) {
		t.Helper()
		if err := sqlitex.Execute(conn, q, &sqlitex.ExecOptions{Args: args}); err != nil {
			t.Fatalf("migrate v2 opencode (%s): %v", q, err)
		}
	}
	exec(`INSERT INTO session_v2 (id, time_created, time_updated, directory, title, agent, tokens_input, tokens_output, cost, version, slug, project_id)
VALUES (?1, 1000, ?2, ?3, 'v2 session', 'build', 100, 50, 0.01, '1.0.0', 'v2-session', ?4)`,
		sessionID, openCodeV2SwitchSessionClockMs(turns), repoDir, openCodeV2SwitchProjectID)

	if mode == openCodeV2MigrationControlOnly {
		exec(`INSERT INTO session_message (id, session_id, type, time_created, time_updated, data, seq) VALUES (?1, ?2, 'model-switched', 1500, 1500, '{"time":{"created":1500},"model":{"id":"synthetic-model","providerID":"synthetic-provider"}}', 0)`,
			"sm_ctrl_"+sessionID, sessionID)
		return
	}

	seq := 0
	for i := 0; i < turns; i++ {
		uID := fmt.Sprintf("sm_u_%s_%d", sessionID, i)
		aID := fmt.Sprintf("sm_a_%s_%d", sessionID, i)
		ts := int64(1000 + i*2)
		exec(`INSERT INTO session_message (id, session_id, type, time_created, time_updated, data, seq) VALUES (?1, ?2, 'user', ?3, ?3, ?4, ?5)`,
			uID, sessionID, ts, fmt.Sprintf(`{"text":"v2 user prompt %d","time":{"created":%d}}`, i, ts), seq)
		seq++
		if mode == openCodeV2MigrationSplitParts && i == 0 {
			exec(`INSERT INTO session_message (id, session_id, type, time_created, time_updated, data, seq) VALUES (?1, ?2, 'assistant', ?3, ?3, ?4, ?5)`,
				aID, sessionID, ts+1, fmt.Sprintf(`{"agent":"build","model":{"id":"synthetic-2.4","providerID":"synthetic-provider"},"content":[],"finish":"stop","time":{"created":%d,"streamed":%d,"completed":%d}}`, ts+1, ts+1, ts+1), seq)
			seq++
			exec(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES (?1, ?2, 0, 'reasoning', '', ?3, ?3, ?4)`,
				aID, sessionID, ts+1, fmt.Sprintf(`{"type":"reasoning","text":"weigh the synthetic options","time":{"created":%d,"completed":%d}}`, ts+1, ts+1))
			exec(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES (?1, ?2, 1, 'text', '', ?3, ?3, '{"type":"text","text":"running the synthetic split command"}')`,
				aID, sessionID, ts+1)
			exec(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES (?1, ?2, 2, 'tool', 'call_split_1', ?3, ?3, ?4)`,
				aID, sessionID, ts+1, fmt.Sprintf(`{"type":"tool","id":"call_split_1","name":"shell","executed":false,"state":{"status":"completed","input":{"command":"echo synthetic"},"content":[{"type":"text","text":"synthetic"}],"metadata":{"status":"completed","exit":0}},"time":{"created":%d,"completed":%d}}`, ts+1, ts+1))
			continue
		}
		exec(`INSERT INTO session_message (id, session_id, type, time_created, time_updated, data, seq) VALUES (?1, ?2, 'assistant', ?3, ?3, ?4, ?5)`,
			aID, sessionID, ts+1, fmt.Sprintf(`{"agent":"build","model":{"id":"synthetic-model","providerID":"synthetic-provider"},"content":[{"type":"text","text":"migrated v2 inline answer"}],"finish":"stop","time":{"created":%d,"streamed":%d,"completed":%d}}`, ts+1, ts+1, ts+1), seq)
		seq++
	}
}

type switchProofObserver struct {
	*store.Store
	validateCalls atomic.Int64
}

func (o *switchProofObserver) ValidateManagedGenerationUnchanged(ctx context.Context, input ingest.ManagedGenerationValidationRequest) (ingest.ManagedGenerationValidationResult, error) {
	o.validateCalls.Add(1)
	return o.Store.ValidateManagedGenerationUnchanged(ctx, input)
}

func runSwitchHarvest(t testing.TB, h *openCodeV2SwitchHarness, fs ingest.FileSystem, versions map[ingest.Harness]ingest.HarvesterVersions, validator ingest.ManagedGenerationValidator) (*ingest.PipelineResult, *ingest.Pipeline) {
	t.Helper()
	cfg := makePipelineConfig(h.managedDir)
	cfg.Sources = map[ingest.Harness]ingest.SourceConfig{
		ingest.HarnessOpenCode: {Paths: []ingest.ResolvedPath{ingest.ResolvedPath(h.sourceRoot)}, Enabled: true},
	}
	cfg.StalenessThreshold = 0
	if validator != nil {
		cfg.Validator = validator
	} else if h.managed {
		cfg.Validator = h.db
	}
	env := mountedCurrentEnvironment{
		"OPENCODE_DB": h.nativeDBPath,
	}
	osFS := &ingest.OSFileSystem{}
	git := &openCodeOracleGitResolver{
		remote:   openCodeOracleDefaultRemote,
		branch:   openCodeOracleDefaultBranch,
		tracking: openCodeOracleDefaultTracking,
	}
	adapter, err := ingest.NewOpenCodeAdapterWithCandidateProbe(
		fs, git, h.db.InstallationSalt(), "latest", env, osFS, ingest.OpenOpenCodeSQLiteSource, ingest.DefaultOpenCodeSQLiteSourceOptions(),
	)
	if err != nil {
		t.Fatalf("NewOpenCodeAdapterWithCandidateProbe: %v", err)
	}
	adapters := map[ingest.Harness]ingest.AdapterFactory{
		ingest.HarnessOpenCode: func(ingest.FileSystem, ingest.GitResolver, salt.Salt) ingest.SourceAdapter {
			return adapter
		},
	}
	opts := []ingest.PipelineOption{
		ingest.WithStore(h.db),
		ingest.WithMetricsStore(h.db),
		ingest.WithSalt(h.db.InstallationSalt()),
		ingest.WithIndexers(ingest.NewIndexerRegistry(osFS, ingest.IndexerRegistryOptions{})),
		ingest.WithLogger(h.db),
		ingest.WithIndexLogger(h.db),
	}
	if versions != nil {
		opts = append(opts, ingest.WithHarvesterVersions(versions))
	}
	p, err := newTestPipeline(fs, git, adapters, cfg, opts...)
	if err != nil {
		t.Fatalf("newTestPipeline: %v", err)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("pipeline run: %v", err)
	}
	if res.Summary.Errors != 0 {
		t.Fatalf("pipeline errors = %d, storeErr = %v", res.Summary.Errors, res.Summary.StoreError)
	}
	return res, p
}

func execSwitchStoreSQL(t testing.TB, db *store.Store, query string, args ...any) {
	t.Helper()
	conn, err := db.Pool().Take(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool().Put(conn)
	if err := sqlitex.Execute(conn, query, &sqlitex.ExecOptions{Args: args}); err != nil {
		t.Fatalf("exec store SQL (%s): %v", query, err)
	}
}

type switchDBState struct {
	sessionCount     int
	indexVersion     int
	hasFingerprint   bool
	hasCaptureRow    bool
	transcriptOrigin int
	latestOutcome    string
	outcomeCount     int
}

func querySwitchDBState(t testing.TB, db *store.Store, sid ingest.SessionID) switchDBState {
	t.Helper()
	conn, err := db.Pool().Take(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool().Put(conn)

	var state switchDBState
	if err := sqlitex.Execute(conn, `SELECT COUNT(*), COALESCE(MAX(index_version), 0), MAX(CASE WHEN source_fingerprint IS NOT NULL AND length(source_fingerprint) > 0 THEN 1 ELSE 0 END) FROM sessions WHERE session_id = ?1`, &sqlitex.ExecOptions{
		Args: []any{string(sid)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			state.sessionCount = stmt.ColumnInt(0)
			state.indexVersion = stmt.ColumnInt(1)
			state.hasFingerprint = stmt.ColumnInt(2) == 1
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.Execute(conn, `SELECT transcript_origin FROM session_content_captures WHERE session_id = ?1`, &sqlitex.ExecOptions{
		Args: []any{string(sid)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			state.hasCaptureRow = true
			state.transcriptOrigin = stmt.ColumnInt(0)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Only refresh outcomes name the work a harvest did. Diagnostics, such as
	// a native cursor the synthetic database cannot supply, are recorded on
	// every native compare and say nothing about the refresh decision.
	if err := sqlitex.Execute(conn, `SELECT r.code, COUNT(*) OVER () FROM ingest_run_outcomes o
JOIN ingest_outcome_reasons r ON r.id = o.reason_id
JOIN ingest_outcome_kinds k ON k.id = r.kind_id
WHERE o.session_id = ?1 AND k.name = 'refresh'
ORDER BY o.id DESC LIMIT 1`, &sqlitex.ExecOptions{
		Args: []any{string(sid)},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			state.latestOutcome = stmt.ColumnText(0)
			state.outcomeCount = stmt.ColumnInt(1)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func readStoredTranscriptEnvelopeOrigin(t testing.TB, db *store.Store, managedDir string, sid ingest.SessionID) ingest.TranscriptOrigin {
	t.Helper()
	locs, err := db.BulkLookupSessionLocations(context.Background(), []ingest.SessionID{sid})
	if err != nil {
		t.Fatalf("BulkLookupSessionLocations(%s): %v", sid, err)
	}
	loc, ok := locs[sid]
	if !ok {
		t.Fatalf("session %s missing from BulkLookupSessionLocations", sid)
	}
	path := filepath.Join(ingest.SessionDir(managedDir, loc.HostSlug, string(sid), ""), string(sid)+openCodeV2SwitchTranscriptSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read stored transcript %s: %v", path, err)
	}
	origin, err := ingest.RecognizeManagedOpenCodeProjectionForTest(data, sid)
	if err != nil {
		t.Fatalf("recognize stored transcript %s: %v", path, err)
	}
	return origin
}

func TestOpenCodeV2Switch(t *testing.T) {
	fixture := loadOpenCodeV2SwitchFixture(t)
	for i, tc := range fixture.Cases {
		idx := i
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			managed := tc.StoreMode == openCodeV2StoreManaged
			h := newOpenCodeV2SwitchHarness(t, managed)
			sid := ingest.SessionID(fmt.Sprintf("ses_v2switch%04d", idx))
			seedV1OpenCodeDB(t, h.nativeDBPath, h.repoDir, string(sid), 1)
			if tc.HybridBeforeFirstHarvest {
				migrateSessionToV2(t, h.nativeDBPath, h.repoDir, string(sid), openCodeV2MigrationSchemaOnly, 1)
			}

			osFS := &ingest.OSFileSystem{}
			firstRes, _ := runSwitchHarvest(t, h, osFS, nil, nil)
			if firstRes.Summary.Indexed != 1 {
				t.Fatalf("harvest 1 indexed = %d, want 1", firstRes.Summary.Indexed)
			}

			firstState := querySwitchDBState(t, h.db, sid)

			if tc.ClearFingerprint {
				execSwitchStoreSQL(t, h.db, `UPDATE sessions SET source_fingerprint = NULL WHERE session_id = ?1`, string(sid))
			}
			if tc.DeleteCaptureRow {
				execSwitchStoreSQL(t, h.db, `DELETE FROM session_content_captures WHERE session_id = ?1`, string(sid))
			}
			if tc.ForceOriginZero {
				execSwitchStoreSQL(t, h.db, `UPDATE session_content_captures SET transcript_origin = 0 WHERE session_id = ?1`, string(sid))
			}

			migrateSessionToV2(t, h.nativeDBPath, h.repoDir, string(sid), tc.MigrationMode, 1)

			secondRes, secondPipeline := runSwitchHarvest(t, h, osFS, nil, nil)
			if tc.ExpectSwitched && secondRes.Summary.Indexed != 1 {
				t.Fatalf("harvest 2 expected switch (Indexed=1), got summary=%+v", secondRes.Summary)
			}
			if !tc.ExpectSwitched && secondRes.Summary.Indexed != 0 {
				t.Fatalf("harvest 2 expected no switch (Indexed=0), got summary=%+v", secondRes.Summary)
			}

			wantOrigin := ingest.TranscriptOrigin(tc.ExpectOrigin)
			if gotEnv := readStoredTranscriptEnvelopeOrigin(t, h.db, h.managedDir, sid); gotEnv != wantOrigin {
				t.Fatalf("stored envelope origin = %d, want %d", gotEnv, wantOrigin)
			}

			state := querySwitchDBState(t, h.db, sid)
			if state.sessionCount != 1 {
				t.Fatalf("sessions row count = %d, want 1", state.sessionCount)
			}
			if !state.hasCaptureRow {
				t.Fatalf("expected session_content_captures row to exist")
			}
			if state.transcriptOrigin != tc.ExpectOrigin {
				t.Fatalf("session_content_captures.transcript_origin = %d, want %d", state.transcriptOrigin, tc.ExpectOrigin)
			}
			if state.indexVersion != tc.ExpectIndexVersion {
				t.Fatalf("sessions.index_version = %d, want %d", state.indexVersion, tc.ExpectIndexVersion)
			}
			if state.hasFingerprint != tc.ExpectFingerprintPopulated {
				t.Fatalf("hasFingerprint = %v, want %v", state.hasFingerprint, tc.ExpectFingerprintPopulated)
			}
			if tc.ExpectOutcomeReason == string(ingest.OutcomeReasonRefreshNew.Code()) && state.outcomeCount != firstState.outcomeCount {
				t.Fatalf("harvest 2 wrote a refresh outcome for a session that must keep its stored copy: before=%d after=%d latest=%q", firstState.outcomeCount, state.outcomeCount, state.latestOutcome)
			}
			if state.latestOutcome != tc.ExpectOutcomeReason {
				t.Fatalf("latest refresh outcome = %q, want %q", state.latestOutcome, tc.ExpectOutcomeReason)
			}

			target := ingest.SessionVersionTargetForTest(secondPipeline, ingest.DiscoveredSession{
				Harness:          ingest.HarnessOpenCode,
				TranscriptOrigin: wantOrigin,
			})
			wantFormat := 1
			if managed && tc.ExpectSwitched {
				wantFormat = 2
			}
			if target.IndexVersion != wantFormat {
				t.Fatalf("sessionVersionTarget.IndexVersion = %d, want %d", target.IndexVersion, wantFormat)
			}

			detail, err := export.ExportSession(context.Background(), h.db, osFS, string(sid), h.managedDir)
			if err != nil {
				t.Fatalf("ExportSession(%s): %v", sid, err)
			}
			detailJSON, err := json.Marshal(detail)
			if err != nil {
				t.Fatal(err)
			}
			if tc.ExpectDetailText != "" && !strings.Contains(string(detailJSON), tc.ExpectDetailText) {
				t.Fatalf("SessionDetailPayload missing expected text %q", tc.ExpectDetailText)
			}
			if tc.ExpectSplitText != "" && !strings.Contains(string(detailJSON), tc.ExpectSplitText) {
				t.Fatalf("SessionDetailPayload missing expected split part text %q", tc.ExpectSplitText)
			}

			switch tc.ThirdHarvest {
			case openCodeV2FollowUpOrdinary:
				prevOutcomes := state.outcomeCount
				thirdRes, _ := runSwitchHarvest(t, h, osFS, nil, nil)
				if thirdRes.Summary.Indexed != 0 || thirdRes.Summary.Updated != 0 || routeParses(thirdRes) != 0 {
					t.Fatalf("ordinary harvest 3 did not settle: summary=%+v parses=%d", thirdRes.Summary, routeParses(thirdRes))
				}
				after := querySwitchDBState(t, h.db, sid)
				if after.transcriptOrigin != tc.ExpectOrigin {
					t.Fatalf("harvest 3 transcript_origin = %d, want %d", after.transcriptOrigin, tc.ExpectOrigin)
				}
				if after.outcomeCount != prevOutcomes {
					t.Fatalf("harvest 3 wrote a refresh outcome: before=%d after=%d latest=%q", prevOutcomes, after.outcomeCount, after.latestOutcome)
				}
			case openCodeV2FollowUpMetadataBump:
				observer := &switchProofObserver{Store: h.db}
				// Bump only the adapter: the indexer and the format stay at the
				// targets the switch harvest wrote, so the bump is metadata-only.
				bumped := maps.Clone(secondRes.Summary.HarvesterVersions)
				current := bumped[ingest.HarnessOpenCode]
				current.AdapterVersion++
				bumped[ingest.HarnessOpenCode] = current
				thirdRes, _ := runSwitchHarvest(t, h, osFS, bumped, observer)
				if observer.validateCalls.Load() != 1 || routeParses(thirdRes) != 0 {
					t.Fatalf("metadata bump harvest 3: validateCalls=%d parses=%d, want 1 validate and 0 parses", observer.validateCalls.Load(), routeParses(thirdRes))
				}
				after := querySwitchDBState(t, h.db, sid)
				if after.transcriptOrigin != tc.ExpectOrigin || after.indexVersion != tc.ExpectIndexVersion {
					t.Fatalf("harvest 3 state drifted: origin=%d index=%d", after.transcriptOrigin, after.indexVersion)
				}
			}
		})
	}
}

// BenchmarkOpenCodeV2SwitchSizing sizes the representation switch on a
// synthetic managed store. It is not part of the normal suite. Each iteration
// seeds 110 v1-only sessions and harvests them once, then times three passes:
//
//   - a steady harvest with nothing changed (the baseline cost);
//   - a switch harvest after OpenCode migrated 80 sessions, 20 of them stored
//     without a fingerprint and 10 with origin 0, beside 10 control-only
//     copies and 20 unmigrated sessions that keep their stored copy;
//   - a steady harvest after the switch, which must index nothing.
//
// ms/switch is the switch harvest's time above the baseline, per switched
// session. fs_reads and fs_writes count the switch harvest's operations on the
// managed tree.
func BenchmarkOpenCodeV2SwitchSizing(b *testing.B) {
	const (
		totalSessions   = 110
		switched        = 80
		noFingerprint   = 20
		originZero      = 10
		controlOnly     = 10
		sessionIDFormat = "ses_bench%04d"
	)
	for _, size := range []struct {
		name  string
		turns int
	}{
		{name: "small-10t", turns: 10},
		{name: "medium-200t", turns: 200},
	} {
		b.Run(size.name, func(b *testing.B) {
			b.ReportAllocs()
			var baseline, switching, settled time.Duration
			var reads, writes int
			for iter := 0; iter < b.N; iter++ {
				b.StopTimer()
				root := b.TempDir()
				repoDir := filepath.Join(root, "repo")
				nativeDBPath := filepath.Join(root, "native", "opencode.db")
				peasantDBDir := filepath.Join(root, "peasant-db")
				// The managed tree lives in memory so the counting file system
				// sees every pipeline read and write. Its path is also a real
				// directory, because the generation artifact store opens it on
				// the OS file system.
				managedDir := filepath.Join(root, "managed")
				for _, dir := range []string{repoDir, filepath.Dir(nativeDBPath), peasantDBDir, managedDir} {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						b.Fatal(err)
					}
				}
				memFS := testutil.NewMemFS()
				if err := memFS.MkdirAll(managedDir, 0o755); err != nil {
					b.Fatal(err)
				}
				countingFS := testutil.NewCountingFS(memFS)
				db := openSwitchStore(b, filepath.Join(peasantDBDir, "peasant.db"), managedDir, true)
				h := &openCodeV2SwitchHarness{
					root:         root,
					sourceRoot:   filepath.Dir(nativeDBPath),
					nativeDBPath: nativeDBPath,
					peasantDBDir: peasantDBDir,
					managedDir:   managedDir,
					repoDir:      repoDir,
					db:           db,
					managed:      true,
				}
				for i := 0; i < totalSessions; i++ {
					seedV1OpenCodeDB(b, nativeDBPath, repoDir, fmt.Sprintf(sessionIDFormat, i), size.turns)
				}
				if res, _ := runSwitchHarvest(b, h, countingFS, nil, nil); res.Summary.Indexed != totalSessions {
					b.Fatalf("seed harvest indexed = %d, want %d", res.Summary.Indexed, totalSessions)
				}

				t0 := time.Now()
				if res, _ := runSwitchHarvest(b, h, countingFS, nil, nil); res.Summary.Indexed != 0 {
					b.Fatalf("baseline harvest indexed = %d, want 0", res.Summary.Indexed)
				}
				baseline += time.Since(t0)

				for i := 0; i < switched; i++ {
					sid := fmt.Sprintf(sessionIDFormat, i)
					switch {
					case i < noFingerprint:
						execSwitchStoreSQL(b, db, `UPDATE sessions SET source_fingerprint = NULL WHERE session_id = ?1`, sid)
					case i < noFingerprint+originZero:
						execSwitchStoreSQL(b, db, `UPDATE session_content_captures SET transcript_origin = 0 WHERE session_id = ?1`, sid)
					}
					migrateSessionToV2(b, nativeDBPath, repoDir, sid, openCodeV2MigrationInline, size.turns)
				}
				for i := switched; i < switched+controlOnly; i++ {
					migrateSessionToV2(b, nativeDBPath, repoDir, fmt.Sprintf(sessionIDFormat, i), openCodeV2MigrationControlOnly, size.turns)
				}

				readsBefore := countingFS.Total(testutil.FSOpReadFile)
				writesBefore := countingFS.Total(testutil.FSOpWriteFile)
				b.StartTimer()
				t1 := time.Now()
				res, _ := runSwitchHarvest(b, h, countingFS, nil, nil)
				switching += time.Since(t1)
				b.StopTimer()
				if res.Summary.Indexed != switched {
					b.Fatalf("switch harvest indexed = %d, want %d", res.Summary.Indexed, switched)
				}
				reads = countingFS.Total(testutil.FSOpReadFile) - readsBefore
				writes = countingFS.Total(testutil.FSOpWriteFile) - writesBefore

				t2 := time.Now()
				if res, _ := runSwitchHarvest(b, h, countingFS, nil, nil); res.Summary.Indexed != 0 {
					b.Fatalf("settled harvest indexed = %d, want 0", res.Summary.Indexed)
				}
				settled += time.Since(t2)

				originCounts := map[int]int{}
				for _, row := range managedRefreshPipelineRows(b, db, `SELECT transcript_origin || ':' || COUNT(*) FROM session_content_captures GROUP BY transcript_origin ORDER BY transcript_origin`) {
					var origin, count int
					if _, err := fmt.Sscanf(row, "%d:%d", &origin, &count); err != nil {
						b.Fatalf("parse origin count %q: %v", row, err)
					}
					originCounts[origin] = count
				}
				if originCounts[int(ingest.TranscriptOriginOpenCodeCurrentSQLite)] != switched ||
					originCounts[int(ingest.TranscriptOriginOpenCodeLegacySQLite)] != totalSessions-switched {
					b.Fatalf("origin counts = %v, want %d current and %d legacy", originCounts, switched, totalSessions-switched)
				}
				_ = db.Close()
			}
			marginal := (switching - baseline) / time.Duration(b.N)
			b.ReportMetric(float64(marginal.Microseconds())/1000.0/float64(switched), "ms/switch")
			b.ReportMetric(float64(baseline.Microseconds())/1000.0/float64(b.N), "baseline-ms")
			b.ReportMetric(float64(settled.Microseconds())/1000.0/float64(b.N), "settled-ms")
			b.ReportMetric(float64(reads), "fs_reads")
			b.ReportMetric(float64(writes), "fs_writes")
		})
	}
}
