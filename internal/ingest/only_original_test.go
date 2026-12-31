package ingest_test

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	sqlite "github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/only_original.yaml
var onlyOriginalYAML []byte

const (
	recordedText = "synthetic text"
	// rewrittenText is as long as the text it replaces, because some harnesses
	// have entries without a length that would tell the two apart.
	rewrittenText = "<REDACTED>text"
	continuedText = "one more turn"
)

var continuedAt = time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)

// harnessFiles says what became of the harness's own files.
type harnessFiles string

const (
	harnessFilesGone      harnessFiles = "gone"
	harnessFilesSame      harnessFiles = "same"
	harnessFilesContinued harnessFiles = "continued"
)

// databaseText says which text the database has to hold in the end.
type databaseText string

const (
	databaseTextOriginal  databaseText = "original"
	databaseTextContinued databaseText = "original-and-new-turn"
	databaseTextRewritten databaseText = "rewritten"
)

// laterInCopy says what a saved copy has that the database never read.
type laterInCopy string

const (
	laterInCopyTurn laterInCopy = "turn"
	laterInCopyTime laterInCopy = "time"
)

// TestHarvestKeepsTheOnlyOriginal: a saved copy that `peasant redact` rewrote
// is never read over the recorded text in the database, whichever run meets it.
func TestHarvestKeepsTheOnlyOriginal(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name       string       `yaml:"name"`
			Source     harnessFiles `yaml:"source"`
			Indexed    bool         `yaml:"indexed"`
			Long       bool         `yaml:"long"`
			Incomplete bool         `yaml:"incomplete"`
			Previews   bool         `yaml:"previews"`
			Later      laterInCopy  `yaml:"later"`
			Runs       []string     `yaml:"runs"`
			Want       databaseText `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(onlyOriginalYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		for _, generations := range []bool{false, true} {
			if (c.Incomplete || c.Previews) && generations {
				continue
			}
			t.Run(fmt.Sprintf("%s, generations %t", c.Name, generations), func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				w := interruptedUpgradeWorld{source: filepath.Join(root, "source"), output: filepath.Join(root, "output"), database: filepath.Join(root, "peasant.db"), generations: generations}
				for number := range interruptedUpgradeSessions {
					w.writeSource(t, number)
					if c.Long {
						w.lengthenSource(t, number)
					}
				}
				w.harvest(t, beforeUpgrade)
				w.assertStoredForm(t)
				w.rewriteSavedCopies(t, c.Later)
				switch c.Source {
				case harnessFilesGone:
					if err := os.RemoveAll(w.source); err != nil {
						t.Fatal(err)
					}
				case harnessFilesSame:
				case harnessFilesContinued:
					for number := range interruptedUpgradeSessions {
						w.continueSource(t, number)
					}
				default:
					t.Fatalf("unknown source %q", c.Source)
				}
				if c.Indexed {
					w.indexRewrittenCopies(t)
				}
				if c.Incomplete {
					w.update(t, "UPDATE session_content_captures SET status = 'incomplete'")
				}
				if c.Previews {
					w.update(t, "DELETE FROM session_entry_full_content_chunks")
					w.update(t, "DELETE FROM session_entry_full_content")
					w.update(t, "UPDATE session_content_captures SET status = 'incomplete', failure_code = 'legacy_preview_only'")
				}
				for _, run := range c.Runs {
					w.assertReported(t, w.harvest(t, run), c.Later == laterInCopyTurn)
				}
				for number := range interruptedUpgradeSessions {
					text := w.storedText(t, number)
					recorded := strings.Contains(text, recordedText) && !strings.Contains(text, rewrittenText)
					continued := strings.Contains(text, continuedText)
					switch c.Want {
					case databaseTextOriginal:
						if !recorded || continued {
							t.Errorf("session %d holds %q, want the recorded text", number, text)
						}
					case databaseTextContinued:
						if !recorded || !continued {
							t.Errorf("session %d holds %q, want the recorded text and the new turn", number, text)
						}
					case databaseTextRewritten:
						if recorded || !strings.Contains(text, rewrittenText) {
							t.Errorf("session %d holds %q, want the rewritten text", number, text)
						}
					default:
						t.Fatalf("unknown want %q", c.Want)
					}
				}
				if left := w.behind(t, w.versions(c.Runs[len(c.Runs)-1])); c.Want == databaseTextRewritten && left != 0 {
					t.Errorf("%d sessions with only rewritten text stay on the old index", left)
				}
			})
		}
	}
}

// rewriteSavedCopies does to every saved session what `peasant redact` of
// earlier versions did: new files, and a database row that names them.
func (w interruptedUpgradeWorld) rewriteSavedCopies(t *testing.T, later laterInCopy) {
	t.Helper()
	db := w.open(t)
	defer db.Close()
	for path, data := range w.savedFiles(t) {
		if !strings.HasSuffix(path, "--metadata.json") {
			continue
		}
		transcriptPath := strings.TrimSuffix(path, "--metadata.json") + "--transcript.jsonl"
		transcript, err := os.ReadFile(transcriptPath)
		if err != nil {
			t.Fatal(err)
		}
		rewritten := []byte(strings.ReplaceAll(string(transcript), recordedText, rewrittenText))
		if string(rewritten) == string(transcript) {
			t.Fatal("the saved copy does not hold the recorded text")
		}
		var meta ingest.UnifiedMetadata
		if err := json.Unmarshal(data, &meta); err != nil {
			t.Fatal(err)
		}
		if later != "" {
			meta.Timestamp.End = continuedAt.UnixMilli()
		}
		if later == laterInCopyTurn {
			rewritten = append(rewritten, continuedTurn(meta.SessionID)...)
		}
		at := int64(1700000000000)
		meta.ContentHash = schema.ComputeTranscriptHash(rewritten)
		meta.Redaction = ingest.RedactionInfo{Applied: true, Level: redact.Standard.String(), RuleSetVersion: redact.Version(), RedactedAtMs: &at, ContentHashAtRedact: meta.ContentHash}
		meta.MetadataHash = schema.ComputeMetadataHash(&meta)
		encoded, err := json.MarshalIndent(&meta, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcriptPath, rewritten, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		artifact, err := ingest.NewManagedArtifact(encoded, rewritten)
		if err != nil {
			t.Fatal(err)
		}
		if results := db.MirrorArtifacts(t.Context(), []ingest.ArtifactMirrorRequest{{Artifact: artifact}}); len(results) != 1 || results[0].Err != nil {
			t.Fatalf("record the rewritten copy: %+v", results)
		}
	}
}

// indexRewrittenCopies makes the state that harvests of earlier versions left:
// the rewritten copy was read into the database. A row without a finished index
// has nothing to protect, so this harvest reads what is saved.
func (w interruptedUpgradeWorld) indexRewrittenCopies(t *testing.T) {
	t.Helper()
	w.update(t, "UPDATE sessions SET index_version = 0, indexed_at = NULL")
	w.harvest(t, beforeUpgrade)
}

// update changes rows of the database directly.
func (w interruptedUpgradeWorld) update(t *testing.T, statement string) {
	t.Helper()
	conn, err := sqlite.OpenConn(w.database, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	err = sqlitex.ExecuteTransient(conn, statement, nil)
	if closed := conn.Close(); err != nil || closed != nil {
		t.Fatal(err, closed)
	}
}

// assertReported proves that a harvest names every session whose saved copy has
// messages the database does not, and no other session.
func (w interruptedUpgradeWorld) assertReported(t *testing.T, result *ingest.PipelineResult, want bool) {
	t.Helper()
	if result == nil {
		return
	}
	reported := 0
	for _, diagnostic := range result.Diagnostics {
		if strings.Contains(diagnostic.Message, "later messages") {
			reported++
		}
	}
	if want && reported != interruptedUpgradeSessions || !want && reported != 0 {
		t.Errorf("%d sessions reported to go on in their saved copy, want it: %t; diagnostics %+v", reported, want, result.Diagnostics)
	}
}

// continuedTurn is one more turn of a session, a minute after the others.
func continuedTurn(id ingest.SessionID) []byte {
	return fmt.Appendf(nil, `{"type":"user","sessionId":%q,"uuid":"%s-next","timestamp":%q,"cwd":"/workspace","message":{"role":"user","content":%q}}`+"\n", id, id, continuedAt.Format(time.RFC3339), continuedText)
}

// continueSource adds a turn to one of the harness's own files.
func (w interruptedUpgradeWorld) continueSource(t *testing.T, number int) {
	t.Helper()
	id := interruptedUpgradeSession(number)
	file, err := os.OpenFile(filepath.Join(w.source, "-workspace", id.String()+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write(continuedTurn(id))
	if closed := file.Close(); err != nil || closed != nil {
		t.Fatal(err, closed)
	}
}

// lengthenSource puts more in front of the text than a preview shows.
func (w interruptedUpgradeWorld) lengthenSource(t *testing.T, number int) {
	t.Helper()
	path := filepath.Join(w.source, "-workspace", interruptedUpgradeSession(number).String()+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("plain words ", defaults.ContentPreviewLimit/8) + recordedText
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(data), recordedText, long)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// storedText is what the database holds of one session: its entries, and the
// full text of those whose entry shows only the start.
func (w interruptedUpgradeWorld) storedText(t *testing.T, number int) string {
	t.Helper()
	db := w.open(t)
	defer db.Close()
	entries, err := db.ListEntries(t.Context(), interruptedUpgradeSession(number))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(entries); err != nil {
		t.Fatal(err)
	}
	conn, err := sqlite.OpenConn(w.database, sqlite.OpenReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := sqlitex.ExecuteTransient(conn, "SELECT CAST(data AS TEXT) FROM session_entry_full_content_chunks WHERE session_id = ?", &sqlitex.ExecOptions{
		Args:       []any{interruptedUpgradeSession(number).String()},
		ResultFunc: func(row *sqlite.Stmt) error { text.WriteString(row.ColumnText(0)); return nil },
	}); err != nil {
		t.Fatal(err)
	}
	return text.String()
}

// assertStoredForm proves that a case stores its text in the form it names.
func (w interruptedUpgradeWorld) assertStoredForm(t *testing.T) {
	t.Helper()
	db := w.open(t)
	defer db.Close()
	state, err := db.ReadIndexState(t.Context(), interruptedUpgradeSession(0))
	if err != nil || state == nil || (state.ActiveGenerationID != "") != w.generations {
		t.Fatalf("index state = %+v, %v; want a generation: %t", state, err, w.generations)
	}
}
