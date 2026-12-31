package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------
// Test constants
// ---------------------------------------------------------------------------

const (
	redactTestSessionA = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	redactTestSessionB = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb" // DB-only, no files on disk
	redactTestProject  = "1111111111111111111111111111111111111111111111111111111111111111"
	redactTestHostSlug = "github.com-test-redact"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// executeRedactCmd runs the redact command under a test root with
// --data-dir=dir AND --config-dir=dir (via the shared executeWithDataDir
// helper), capturing combined stdout+stderr as the first return value.
func executeRedactCmd(t *testing.T, dir string, args []string) (stdout string, stderr string, err error) {
	t.Helper()
	out, err := executeWithDataDir(t, BuildRedactCommand(), dir, args)
	return out, "", err
}

// redactSessionCase is one case of testdata/redact_sessions.yaml.
type redactSessionCase struct {
	Name         string                 `yaml:"name"`
	Turns        []string               `yaml:"turns"`
	MoreSessions [][]string             `yaml:"more_sessions"`
	Patterns     []config.CustomPattern `yaml:"patterns"`
	Args         []string               `yaml:"args"`
	Out          string                 `yaml:"out"`
	Stored       bool                   `yaml:"stored"`
	Settings     string                 `yaml:"settings"`
	Error        string                 `yaml:"error"`
}

//go:embed testdata/redact_sessions.yaml
var redactSessionsYAML []byte

func loadRedactSessionCases(t *testing.T) []redactSessionCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string            `yaml:"requiredNames"`
		Cases         []redactSessionCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(redactSessionsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// harvestTurns harvests one Claude Code session per list of turns, as a person
// would, and returns the session ids and the folder the harness keeps them in.
func harvestTurns(t *testing.T, dir string, sessions ...[]string) (ids []string, source string) {
	t.Helper()
	source = filepath.Join(dir, "source", "projects")
	project := filepath.Join(source, "-work-garden")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	for n, turns := range sessions {
		id := fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012d", n+1)
		var lines strings.Builder
		for i, turn := range turns {
			content, err := json.Marshal(turn)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&lines, `{"cwd":"/work/garden","sessionId":%q,"isSidechain":false,"userType":"external","version":"2.1.0","type":"user",`+
				`"uuid":"bbbbbbbb-0000-4000-8000-%012d","timestamp":"2026-10-25T1%d:00:%02d.000Z","message":{"role":"user","content":%s}}`+"\n",
				id, n*100+i, n, i, content)
		}
		if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte(lines.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	harvestAgain(t, dir, "--source-harness", string(defaults.HarnessClaudeCode), "--source-path", source)
	return ids, source
}

func harvestAgain(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := executeWithDataDir(t, BuildHarvestCommand(), dir, args); err != nil {
		t.Fatalf("harvest %v: %v\n%s", args, err, out)
	}
}

func writeRedactSettings(t *testing.T, dir, text string) {
	t.Helper()
	path := filepath.Join(dir, "peasant", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRedactPatterns(t *testing.T, dir string, patterns []config.CustomPattern) {
	t.Helper()
	var settings struct {
		Redaction struct {
			CustomPatterns []config.CustomPattern `yaml:"custom_patterns"`
		} `yaml:"redaction"`
	}
	settings.Redaction.CustomPatterns = patterns
	text, err := yaml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	writeRedactSettings(t, dir, string(text))
}

// storedLists is the two tables peasant redact writes.
var storedLists = []string{"session_redaction_findings", "session_redacted_projections"}

// recorded reads everything that must stay as it was: every saved file, and
// every row of every table except the lists. lists counts the rows of those.
func recorded(t *testing.T, dir string) (kept map[string]string, lists int) {
	t.Helper()
	kept = map[string]string{}
	files := 0
	if err := filepath.WalkDir(filepath.Join(dir, "peasant", "peasant-sync"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		kept[path] = string(data)
		files++
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn, err := sqlite.OpenConn(string(defaults.ResolveDBFilePathWith(dir)), sqlite.OpenReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var tables []string
	if err := sqlitex.Execute(conn, `SELECT name FROM sqlite_master WHERE type = 'table'`, &sqlitex.ExecOptions{ResultFunc: func(stmt *sqlite.Stmt) error {
		tables = append(tables, stmt.ColumnText(0))
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	rows := 0
	for _, table := range tables {
		var content strings.Builder
		if err := sqlitex.Execute(conn, `SELECT * FROM "`+table+`"`, &sqlitex.ExecOptions{ResultFunc: func(stmt *sqlite.Stmt) error {
			if slices.Contains(storedLists, table) {
				lists++
				return nil
			}
			rows++
			for i := range stmt.ColumnCount() {
				fmt.Fprintf(&content, "%q,", stmt.ColumnText(i))
			}
			content.WriteByte('\n')
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(storedLists, table) {
			kept["table "+table] = content.String()
		}
	}
	if files == 0 || rows == 0 {
		t.Fatalf("read %d files and %d rows, so the comparison proves nothing", files, rows)
	}
	return kept, lists
}

func assertRecorded(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	after, _ := recorded(t, dir)
	for name, content := range before {
		if after[name] != content {
			t.Errorf("%s changed", name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("%s was added", name)
		}
	}
}

func redactJSON(t *testing.T, dir string, args ...string) redactDocument {
	t.Helper()
	stdout, stderr, err := executeWithDataDirStreams(t, BuildRedactCommand(), dir, append(args, "--json"))
	if err != nil {
		t.Fatalf("redact %v: %v\n%s", args, err, stderr)
	}
	var document redactDocument
	if err := json.Unmarshal([]byte(stdout), &document); err != nil {
		t.Fatalf("redact %v: %v\n%s", args, err, stdout)
	}
	return document
}

// seedDBOnlySession inserts a session into the store without writing any files
// to disk. This produces a "not_ingested" status when redacting.
func seedDBOnlySession(t *testing.T, dir, sessionID string) {
	t.Helper()
	dbPath := string(defaults.ResolveDBFilePathWith(dir))
	db, err := openPreparedStore(t, dbPath)
	if err != nil {
		t.Fatalf("seedDBOnlySession: open store: %v", err)
	}
	defer db.Close()

	startB := int64(1700001000000)
	ingestedB := startB + 120000

	entries := []ingest.StoreEntry{
		{
			Metadata: &schema.UnifiedMetadata{
				SchemaVersion: ingest.CurrentSchemaVersion,
				SessionID:     schema.SessionID(sessionID),
				ModelHarness:  defaults.HarnessClaudeCode,
				Model:         schema.ModelID("claude-opus-4-6"),
				HostSlug:      schema.HostSlug(redactTestHostSlug),
				Project: schema.ProjectContext{
					Hash:     schema.ProjectHash(redactTestProject),
					Name:     "redact-test-dbonly",
					FilePath: "/test/dbonly",
				},
				Timestamp: schema.TimestampInfo{Start: startB, End: startB + 60000, Ingested: &ingestedB},
				Source:    schema.SourceInfo{FilePath: "/test/b.jsonl", Format: schema.SourceFormatJSONL},
			},
		},
	}
	if err := db.InsertSessions(t.Context(), entries); err != nil {
		t.Fatalf("seedDBOnlySession: insert session: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestRedactCommand_RequiresFilter(t *testing.T) {
	t.Parallel()
	_, _, err := executeRedactCmd(t, t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected error when no filter provided")
	}
	if !strings.Contains(err.Error(), "at least one filter") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRedactCommand_InvalidLevel(t *testing.T) {
	t.Parallel()
	_, _, err := executeRedactCmd(t, t.TempDir(), []string{"--all", "--level", "ultra"})
	if err == nil {
		t.Fatal("expected error for invalid level")
	}
	if !strings.Contains(err.Error(), "invalid redaction level") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRedactCommand_Help(t *testing.T) {
	t.Parallel()
	stdout, _, err := executeRedactCmd(t, t.TempDir(), []string{"--help"})
	if err != nil {
		t.Fatalf("redact --help: unexpected error: %v", err)
	}
	if !strings.Contains(stdout, "redact") {
		t.Error("help output should mention 'redact'")
	}
	if !strings.Contains(stdout, "--session") {
		t.Error("help output should mention --session flag")
	}
	if !strings.Contains(stdout, "--dry-run") {
		t.Error("help output should mention --dry-run flag")
	}
	if !strings.Contains(stdout, "--level") {
		t.Error("help output should mention --level flag")
	}
}

func TestRedactCommand_InvalidSessionID(t *testing.T) {
	// Errors at NewSessionID before the env-only sync dir is resolved, so this
	// is parallel-safe via --data-dir injection.
	t.Parallel()
	dir := t.TempDir()

	_, _, err := executeRedactCmd(t, dir, []string{"--session", "not-a-valid-uuid"})
	if err == nil {
		t.Fatal("expected error for invalid session ID")
	}
	if !strings.Contains(err.Error(), "invalid session ID") {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestRedactCommand_BackwardCompat_MissingRuleSetVersion verifies that existing
// metadata without rule_set_version parses correctly (backward compatibility).
func TestRedactCommand_BackwardCompat_MissingRuleSetVersion(t *testing.T) {
	t.Parallel()
	// A metadata JSON blob that predates the rule_set_version field.
	legacyJSON := `{
		"schemaVersion": 8,
		"sessionId": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
		"modelHarness": "claude",
		"model": "claude-opus-4-6",
		"version": "",
		"timestamp": {"start": 0, "end": 0},
		"source": {"format": "jsonl"},
		"git": {},
		"project": {"hash": "","name": ""},
		"hostSlug": "",
		"stats": {"turnCount":0,"toolCallCount":0,"subagentCount":0,"durationMs":0,"tokensIn":0,"tokensOut":0},
		"subagents": [],
		"diagnostics": {"warnings": []},
		"contentHash": "",
		"metadataHash": "",
		"redaction": {
			"applied": true,
			"level": "standard",
			"redacted_at_ms": 1700000000000,
			"content_hash_at_redact": "abc123"
		}
	}`
	var meta schema.UnifiedMetadata
	if err := json.Unmarshal([]byte(legacyJSON), &meta); err != nil {
		t.Fatalf("parse legacy metadata: %v", err)
	}
	if meta.Redaction.RuleSetVersion != "" {
		t.Errorf("expected empty RuleSetVersion for legacy metadata, got %q", meta.Redaction.RuleSetVersion)
	}
	if !meta.Redaction.Applied {
		t.Error("expected Redaction.Applied = true for legacy metadata")
	}
	if meta.Redaction.Level != string(redact.Standard) {
		t.Errorf("expected Redaction.Level = %q, got %q", redact.Standard, meta.Redaction.Level)
	}
}

// TestRedactCommandFindsAndChangesNothing runs the command on harvested
// sessions: the whole output, whether a list is stored, and every saved file
// and every other row of the database as they were.
func TestRedactCommandFindsAndChangesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range loadRedactSessionCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ids, _ := harvestTurns(t, dir, append([][]string{tc.Turns}, tc.MoreSessions...)...)
			list := filepath.Join(dir, "list.txt")
			if err := os.WriteFile(list, []byte(strings.Join(ids, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.Patterns != nil {
				writeRedactPatterns(t, dir, tc.Patterns)
			}
			if tc.Settings != "" {
				writeRedactSettings(t, dir, tc.Settings)
			}
			before, _ := recorded(t, dir)
			replace := strings.NewReplacer("{{ID}}", ids[0], "{{LIST}}", list)
			args := make([]string, len(tc.Args))
			for i, arg := range tc.Args {
				args[i] = replace.Replace(arg)
			}
			stdout, stderr, err := executeWithDataDirStreams(t, BuildRedactCommand(), dir, args)
			if tc.Error != "" {
				if err == nil || !strings.Contains(err.Error(), tc.Error) {
					t.Errorf("error = %v, want it to contain %q", err, tc.Error)
				}
			} else if err != nil || stderr != "" {
				t.Errorf("redact: %v\n%s", err, stderr)
			}
			if stdout != tc.Out {
				t.Errorf("output\n got: %q\nwant: %q", stdout, tc.Out)
			}
			assertRecorded(t, dir, before)
			if _, lists := recorded(t, dir); (lists > 0) != tc.Stored {
				t.Errorf("the run stored %d rows, want stored = %v", lists, tc.Stored)
			}
		})
	}
}

// TestRedactCommandKeepsTheListCurrent: the list is made once, made again when
// the settings change, and thrown away and made again when it is damaged. The
// answer to the person is the same line each time it can be.
func TestRedactCommandKeepsTheListCurrent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ids, _ := harvestTurns(t, dir, []string{"paint the fence", "bluefinch is what alice@example.test calls it"})
	step := func(name string, status RedactStatusEnum, details int, stored bool) redactSessionResult {
		t.Helper()
		document := redactJSON(t, dir, "--session", ids[0])
		if document.FilesChanged || document.Details != details || len(document.Sessions) != 1 {
			t.Fatalf("%s: %+v", name, document)
		}
		got := document.Sessions[0]
		if got.Status != status || got.Details != details || got.ProjectionStored != stored || got.GenerationID == "" || got.PolicyDigest == "" {
			t.Fatalf("%s: %+v, want %s with %d details, stored %v", name, got, status, details, stored)
		}
		return got
	}
	first := step("first run", RedactStatus.Redacted, 1, true)
	step("nothing changed", RedactStatus.Skipped, 1, false)

	writeRedactPatterns(t, dir, []config.CustomPattern{{ID: "code-name", Category: config.PatternCategory(redact.CategoryProject), Pattern: "bluefinch", Replacement: "<CODE_NAME>"}})
	if changed := step("an own pattern was added", RedactStatus.Redacted, 2, true); changed.PolicyDigest == first.PolicyDigest {
		t.Error("another pattern has the same policy digest")
	}
	step("the pattern is still there", RedactStatus.Skipped, 2, false)

	conn, err := sqlite.OpenConn(string(defaults.ResolveDBFilePathWith(dir)), sqlite.OpenReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlitex.ExecuteTransient(conn, `UPDATE session_redaction_findings SET findings = CAST('{"schemaVersion":1,"text":"x"}' AS BLOB) WHERE findings IS NOT NULL`, nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	step("the stored list was damaged", RedactStatus.Redacted, 2, true)
}

// TestRedactCommandThenReindexKeepsTheText: neither a new harvest nor a full
// re-index brings a redacted form into the copy or the database, also when the
// harness no longer has the session.
func TestRedactCommandThenReindexKeepsTheText(t *testing.T) {
	t.Parallel()
	const secret = "alice@example.test"
	dir := t.TempDir()
	ids, source := harvestTurns(t, dir, []string{"paint the fence", "mail " + secret})
	redactJSON(t, dir, "--all")
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	harvestAgain(t, dir, "index", "--force")
	kept, _ := recorded(t, dir)
	copies := 0
	for name, content := range kept {
		if strings.HasSuffix(name, defaults.TranscriptPrefix+string(schema.SourceFormatJSONL)) {
			copies++
			if !strings.Contains(content, secret) {
				t.Errorf("%s no longer holds the recorded text", name)
			}
		}
	}
	if copies != 1 {
		t.Errorf("found %d copies, want 1", copies)
	}
	stdout, stderr, err := executeWithDataDirStreams(t, BuildExportCommand(), dir, []string{"sessions", "--session", ids[0], "--stdout", "--unredacted"})
	if err != nil || !strings.Contains(stdout, secret) {
		t.Errorf("the database no longer holds the recorded text: %v\n%s", err, stderr)
	}
	if again := redactJSON(t, dir, "--all"); again.Details != 1 || again.Errors != 0 {
		t.Errorf("redact after the re-index: %+v", again)
	}
}

// TestRedactCommandNotSavedInFull: a session whose text the database does not
// hold has no list. It keeps its own status, and it is not an error.
func TestRedactCommandNotSavedInFull(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	harvestTurns(t, dir, []string{"paint the fence"})
	seedDBOnlySession(t, dir, redactTestSessionB)
	document := redactJSON(t, dir, "--session", redactTestSessionB)
	if document.NotIngested != 1 || document.Errors != 0 || document.Sessions[0].Status != RedactStatus.NotIngested {
		t.Errorf("document = %+v", document)
	}
	stdout, stderr, err := executeWithDataDirStreams(t, BuildRedactCommand(), dir, []string{"--session", redactTestSessionB})
	want := "session " + redactTestSessionB + " is not saved in full yet. run `peasant harvest` first.\n"
	if err != nil || stdout != "" || stderr != want {
		t.Errorf("redact = %v\nstdout %q\nstderr %q, want %q", err, stdout, stderr, want)
	}
}

// TestRedactCommandUnknownSession: one failed session makes the command exit
// non-zero and names what failed.
func TestRedactCommandUnknownSession(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	harvestTurns(t, dir, []string{"paint the fence"})
	_, stderr, err := executeWithDataDirStreams(t, BuildRedactCommand(), dir, []string{"--session", redactTestSessionA})
	if err == nil || !strings.Contains(stderr, redactTestSessionA+": session not found in database") {
		t.Errorf("err = %v, stderr %q", err, stderr)
	}
}
