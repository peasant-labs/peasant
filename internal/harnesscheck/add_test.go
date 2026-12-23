package harnesscheck

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"gopkg.in/yaml.v3"
)

const addRefusalCasesPath = "testdata/add_refusal_cases.yaml"

func testSessionFile(t *testing.T, dir string, lines []string) string {
	t.Helper()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadedFixtureRows(t *testing.T, corpusDir, harness string) FixtureIndex {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(corpusDir, harness, "fixture-index.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var index FixtureIndex
	if err := yaml.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	return index
}

func TestAddFixtureRefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(addRefusalCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name           string `yaml:"name"`
			CaptureVersion string `yaml:"capture_version"`
			ReviewedBy     string `yaml:"reviewed_by"`
			Sensitive      bool   `yaml:"sensitive"`
			ExpectedError  string `yaml:"expected_error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			content := "hello"
			if row.Sensitive {
				content = "home /Users/alice/projects/widget remote https://github.com/acme/widget.git key AKIAIOSFODNN7EXAMPLE name Zelda Quill"
			}
			type testMessage struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			}
			type testRecord struct {
				Type      string      `json:"type"`
				Version   string      `json:"version"`
				SessionID string      `json:"sessionId"`
				Message   testMessage `json:"message"`
			}
			encoded, err := json.Marshal(testRecord{
				Type: "user", Version: "2.1.47", SessionID: "11111111-1111-4111-8111-111111111111",
				Message: testMessage{Role: "user", Content: content},
			})
			if err != nil {
				t.Fatal(err)
			}
			session := testSessionFile(t, dir, []string{string(encoded)})
			corpusDir := filepath.Join(dir, "corpus")
			source := FixtureSourceHistory
			_, err = AddFixture(AddOptions{
				CorpusDir: corpusDir, Harness: "claude-code", SessionPath: session,
				CaptureVersion: row.CaptureVersion, ReviewedBy: row.ReviewedBy, Source: source,
			})
			if err == nil || !strings.Contains(err.Error(), row.ExpectedError) {
				t.Fatalf("error = %v, want containing %q", err, row.ExpectedError)
			}
			if _, statErr := os.Stat(corpusDir); !os.IsNotExist(statErr) {
				t.Fatalf("refused add wrote to the corpus: %v", statErr)
			}
		})
	}
}

func TestAddFixtureRefusesSessionBytesWithoutVersion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	session := testSessionFile(t, dir, []string{
		`{"type":"user","sessionId":"11111111-1111-4111-8111-111111111111","message":{"role":"user","content":"hello"}}`,
	})
	_, err := AddFixture(AddOptions{
		CorpusDir: filepath.Join(dir, "corpus"), Harness: "claude-code", SessionPath: session,
		CaptureVersion: "2.1.47", ReviewedBy: "reviewer", Source: FixtureSourceHistory,
	})
	if err == nil || !strings.Contains(err.Error(), "name no version") {
		t.Fatalf("error = %v, want a missing capture version refusal", err)
	}
}

func TestAddFixtureSubstitutionRanIncludingNameNotInPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	homePath := "/Users/alice/projects/widget"
	remoteURL := "https://github.com/acme/widget.git"
	credential := "AKIAIOSFODNN7EXAMPLE"
	name := "Zelda Quill"
	branchFeature := "secret-org/secret-feature"
	slashlessBranch := "release-candidate"
	remoteBranch := "origin/private-branch"
	type testMessage struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	type testRecord struct {
		Type      string      `json:"type"`
		Version   string      `json:"version"`
		SessionID string      `json:"sessionId"`
		Message   testMessage `json:"message"`
	}
	content := testRecord{
		Type: "user", Version: "2.1.47", SessionID: "11111111-1111-4111-8111-111111111111",
		Message: testMessage{
			Role: "user",
			Content: "my home is " + homePath + " and remote " + remoteURL + " with key " + credential +
				"; ask " + name + " to review it\n* " + branchFeature + "\n* " + slashlessBranch + "\n  " + remoteBranch + "\n* a markdown bullet stays\nbenign content stays",
		},
	}
	encoded, _ := json.Marshal(content)
	session := testSessionFile(t, dir, []string{string(encoded)})
	corpusDir := filepath.Join(dir, "corpus")
	reviewedAt := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	result, err := AddFixture(AddOptions{
		CorpusDir: corpusDir, Harness: "claude-code", SessionPath: session,
		CaptureVersion: "2.1.47", Substitute: []string{name}, Source: FixtureSourceHistory,
		ReviewedBy: "reviewer", ReviewedAt: reviewedAt,
	})
	if err != nil {
		t.Fatalf("AddFixture: %v", err)
	}
	if len(result.Files) != 1 {
		t.Fatalf("files = %v", result.Files)
	}
	committed, err := os.ReadFile(result.Files[0])
	if err != nil {
		t.Fatal(err)
	}
	text := string(committed)
	for label, forbidden := range map[string]string{
		"home path": homePath, "username": "alice", "remote URL": remoteURL, "credential": credential, "personal name": name,
		"branch name": branchFeature, "slashless branch": slashlessBranch, "remote branch": remoteBranch,
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("committed bytes still contain the %s: %s", label, text)
		}
	}
	var decoded struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &decoded); err != nil {
		t.Fatalf("committed fixture is not JSON: %v", err)
	}
	for _, preserved := range []string{"my home is", "benign content stays", "* a markdown bullet stays", "<PROJECT_URL>", "<NAME>", "<BRANCH>", "<USER>"} {
		if !strings.Contains(decoded.Message.Content, preserved) {
			t.Fatalf("committed content lost %q or its substitution token: %q", preserved, decoded.Message.Content)
		}
	}
	index := loadedFixtureRows(t, corpusDir, "claude-code")
	if len(index.Fixtures) != 1 {
		t.Fatalf("fixture rows = %d", len(index.Fixtures))
	}
	row := index.Fixtures[0]
	if row.CaptureVersion != "2.1.47" || row.Source != FixtureSourceHistory || row.PrivacyPass == nil {
		t.Fatalf("index row = %+v", row)
	}
	if row.PrivacyPass.RedactionVersion != redact.Version() {
		t.Fatalf("redaction version = %q, want %q", row.PrivacyPass.RedactionVersion, redact.Version())
	}
	categories := map[string]bool{}
	for _, substitution := range row.PrivacyPass.Substitutions {
		categories[string(substitution.Category)] = true
	}
	for _, want := range []string{"paths", "project", "secrets", "pii", "names"} {
		if !categories[want] {
			t.Fatalf("privacy pass substitutions %+v lack category %q", row.PrivacyPass.Substitutions, want)
		}
	}
	if err := row.Validate("claude-code", strings.TrimPrefix(row.ID, "claude-code/")); err != nil {
		t.Fatalf("written row invalid: %v", err)
	}
}

func TestAddFixtureCanarySourceHasNoPrivacyPass(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	session := testSessionFile(t, dir, []string{
		`{"type":"user","version":"2.1.47","sessionId":"11111111-1111-4111-8111-111111111111","message":{"role":"user","content":"canary session"}}`,
	})
	corpusDir := filepath.Join(dir, "corpus")
	result, err := AddFixture(AddOptions{
		CorpusDir: corpusDir, Harness: "claude-code", SessionPath: session,
		CaptureVersion: "2.1.47", Source: FixtureSourceCanary,
	})
	if err != nil {
		t.Fatalf("AddFixture: %v", err)
	}
	if result.PrivacyPass != nil {
		t.Fatalf("canary fixture got a privacy pass: %+v", result.PrivacyPass)
	}
	index := loadedFixtureRows(t, corpusDir, "claude-code")
	if index.Fixtures[0].PrivacyPass != nil {
		t.Fatal("canary index row carries a privacy_pass block")
	}
}

func TestAddFixtureCodexNonRolloutFilenameIsDiscoverable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	committed, err := fs.ReadFile(DefaultFS, "corpus/codex/synthetic-full/sessions/2026/01/05/rollout-2026-01-05T10-00-00-019e7724-38f5-7660-b2d7-2eda237d4a7d.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	session := testSessionFile(t, dir, []string{strings.TrimSpace(string(committed))})
	corpusDir := filepath.Join(dir, "corpus")
	result, err := AddFixture(AddOptions{
		CorpusDir: corpusDir, Harness: harnessCodex, SessionPath: session,
		CaptureVersion: "0.99.0", ReviewedBy: "reviewer", Source: FixtureSourceHistory,
	})
	if err != nil {
		t.Fatalf("AddFixture: %v", err)
	}
	if len(result.Files) != 1 || !strings.HasPrefix(filepath.Base(result.Files[0]), "rollout-") {
		t.Fatalf("fixture files = %v", result.Files)
	}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:    harnessCodex,
		UnderTest:  VersionIdentity{Version: "0.99.0"},
		CorpusFS:   os.DirFS(dir),
		WorkRoot:   t.TempDir(),
		RunID:      "run-codex-add",
		CorpusOnly: true,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	for _, assertion := range verdict.Assertions {
		if assertion.ID == AssertionCorpusIngest && assertion.Jobs["corpus"] != ResultPass {
			t.Fatalf("codex fixture added from a non-rollout filename failed ingest: %+v", assertion.Detail)
		}
	}
}

func TestCorpusIngestNamesFixtureForMalformedCodexRollout(t *testing.T) {
	t.Parallel()
	index := `fixtures:
  - id: codex/broken
    harness: codex
    capture_version: "0.99.0"
    source: history
    privacy_pass:
      reviewed_by: "synthetic-corpus"
      reviewed_at: "2026-12-20"
      substitutions:
        - {category: paths, detail: "synthetic home directory"}
      redaction_version: "3.2.1"
`
	corpus := fstest.MapFS{
		"corpus/codex/fixture-index.yaml": {Data: []byte(index)},
		"corpus/codex/broken/sessions/2026/01/05/rollout-2026-01-05T10-00-00-019e7724-38f5-7660-b2d7-2eda237d4a7d.jsonl": {Data: []byte("{malformed json\n")},
	}
	verdict, err := RunLane(context.Background(), LaneOptions{
		Harness:    harnessCodex,
		UnderTest:  VersionIdentity{Version: "0.99.0"},
		CorpusFS:   corpus,
		WorkRoot:   t.TempDir(),
		RunID:      "run-codex-broken",
		CorpusOnly: true,
	})
	if err != nil {
		t.Fatalf("RunLane: %v", err)
	}
	for _, assertion := range verdict.Assertions {
		if assertion.ID == AssertionCorpusIngest {
			if assertion.Jobs["corpus"] != ResultFail || assertion.Detail == nil || assertion.Detail.Fixture != "codex/broken" {
				t.Fatalf("corpus.ingest assertion = %+v detail=%+v", assertion, assertion.Detail)
			}
		}
	}
}

func TestAddFixtureRefusesUnsafeSessionIdentity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	session := testSessionFile(t, dir, []string{
		`{"type":"user","version":"2.1.47","sessionId":"../../escape-probe","message":{"role":"user","content":"hello"}}`,
	})
	corpusDir := filepath.Join(dir, "corpus")
	_, err := AddFixture(AddOptions{
		CorpusDir: corpusDir, Harness: harnessClaudeCode, SessionPath: session,
		CaptureVersion: "2.1.47", Source: FixtureSourceCanary,
	})
	if err == nil || !strings.Contains(err.Error(), "not a safe fixture token") {
		t.Fatalf("unsafe identity error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "escape-probe.jsonl")); !os.IsNotExist(statErr) {
		t.Fatalf("unsafe fixture escaped the corpus: %v", statErr)
	}
	if _, statErr := os.Stat(corpusDir); !os.IsNotExist(statErr) {
		t.Fatalf("refused add wrote to the corpus: %v", statErr)
	}
}

func TestAddFixtureBenignHistorySessionRecordsEmptySubstitutions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	session := testSessionFile(t, dir, []string{
		`{"type":"user","version":"2.1.47","sessionId":"11111111-1111-4111-8111-111111111111","message":{"role":"user","content":"hello"}}`,
	})
	corpusDir := filepath.Join(dir, "corpus")
	result, err := AddFixture(AddOptions{
		CorpusDir: corpusDir, Harness: harnessClaudeCode, SessionPath: session,
		CaptureVersion: "2.1.47", ReviewedBy: "reviewer", Source: FixtureSourceHistory,
	})
	if err != nil {
		t.Fatalf("AddFixture: %v", err)
	}
	if result.PrivacyPass == nil || len(result.PrivacyPass.Substitutions) != 0 {
		t.Fatalf("privacy pass = %+v, want empty substitutions", result.PrivacyPass)
	}
	if err := result.PrivacyPass.Validate(); err != nil {
		t.Fatalf("empty privacy pass invalid: %v", err)
	}
}

func TestAddFixtureRefusesMalformedJSONLLineInsteadOfPassingItThrough(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lines := []string{
		`{"type":"session_meta","payload":{"id":"019e7724-38f5-7660-b2d7-2eda237d4a7d","cli_version":"0.99.0"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","text":"key sk-ant-0123456789abcdef"`,
	}
	session := testSessionFile(t, dir, lines)
	corpusDir := filepath.Join(dir, "corpus")
	_, err := AddFixture(AddOptions{
		CorpusDir: corpusDir, Harness: harnessCodex, SessionPath: session,
		CaptureVersion: "0.99.0", ReviewedBy: "reviewer", Source: FixtureSourceHistory,
	})
	if err == nil || !strings.Contains(err.Error(), "not a valid JSON object") {
		t.Fatalf("malformed JSONL error = %v", err)
	}
	if _, statErr := os.Stat(corpusDir); !os.IsNotExist(statErr) {
		t.Fatalf("refused add wrote to the corpus: %v", statErr)
	}
}
