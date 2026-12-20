package harnesscheck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/redact"
	"gopkg.in/yaml.v3"
)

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
	dir := t.TempDir()
	session := testSessionFile(t, dir, []string{
		`{"type":"user","version":"2.1.47","sessionId":"11111111-1111-4111-8111-111111111111","message":{"role":"user","content":"hello"}}`,
	})
	corpusDir := filepath.Join(dir, "corpus")
	cases := []struct {
		name    string
		options AddOptions
		error   string
	}{
		{
			name:    "missing-capture-version",
			options: AddOptions{CorpusDir: corpusDir, Harness: "claude-code", SessionPath: session, ReviewedBy: "reviewer", Source: FixtureSourceHistory},
			error:   "capture-version is required",
		},
		{
			name:    "history-without-privacy-pass",
			options: AddOptions{CorpusDir: corpusDir, Harness: "claude-code", SessionPath: session, CaptureVersion: "2.1.47", Source: FixtureSourceHistory},
			error:   "requires --reviewed-by",
		},
		{
			name:    "capture-version-contradicts-bytes",
			options: AddOptions{CorpusDir: corpusDir, Harness: "claude-code", SessionPath: session, CaptureVersion: "9.9.9", ReviewedBy: "reviewer", Source: FixtureSourceHistory},
			error:   "contradicts the bytes",
		},
	}
	for _, row := range cases {
		row := row
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if _, err := AddFixture(row.options); err == nil || !strings.Contains(err.Error(), row.error) {
				t.Fatalf("error = %v, want containing %q", err, row.error)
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
				"; ask " + name + " to review it",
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
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("committed bytes still contain the %s: %s", label, text)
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
	for _, want := range []string{"paths", "remotes", "secrets", "names"} {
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
