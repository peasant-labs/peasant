package ingest_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/claude_queue.yaml
var claudeQueueYAML []byte

// TestClaudeQueueLines indexes each transcript with and without its queue
// lines. What the queue lines add must be the texts no other line holds.
func TestClaudeQueueLines(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string   `yaml:"name"`
			Kept  []string `yaml:"kept"`
			Lines []string `yaml:"lines"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(claudeQueueYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	session := ingest.DiscoveredSession{SessionID: "11111111-1111-4111-8111-111111111111", Harness: ingest.HarnessClaudeCode}
	indexer := ingest.NewClaudeIndexer(testutil.NewMemFS(), ingest.WithClaudeFullDepth(true), ingest.WithClaudeFullContent(true))
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			var all, conversation strings.Builder
			var texts []string
			for _, line := range c.Lines {
				line = strings.ReplaceAll(line, "@oversized@", strings.Repeat("x", 300<<10))
				all.WriteString(line + "\n")
				var queued struct {
					Type    string `json:"type"`
					Content any    `json:"content"`
				}
				if err := json.Unmarshal([]byte(line), &queued); err != nil {
					t.Fatal(err)
				}
				if queued.Type != "queue-operation" {
					conversation.WriteString(line + "\n")
				} else if text, ok := queued.Content.(string); ok && strings.TrimSpace(text) != "" {
					texts = append(texts, text)
				}
			}

			captured, err := indexer.IndexTranscriptBytesForCapture(t.Context(), session, []byte(all.String()))
			if err != nil {
				t.Fatal(err)
			}
			if len(captured.RetainedUnknown) != len(c.Kept) {
				t.Fatalf("%d lines are kept as unread, want %d: %+v", len(captured.RetainedUnknown), len(c.Kept), captured.RetainedUnknown)
			}
			for i, record := range captured.RetainedUnknown {
				if record.Kind != "queue-operation" || !strings.Contains(plainJSON(t, record.Payload), c.Kept[i]) {
					t.Errorf("unread line %d is %s %s, want the text %q", i, record.Kind, record.Payload, c.Kept[i])
				}
			}
			without, err := indexer.IndexTranscriptBytesForCapture(t.Context(), session, []byte(conversation.String()))
			if err != nil {
				t.Fatal(err)
			}
			if len(c.Kept) == 0 {
				requireSameTexts(t, "the stored entries", texts, captured.Entries, without.Entries)
			}

			// The parse that keeps no unread lines shows a kept text as a prompt.
			shown, err := indexer.IndexTranscriptBytes(t.Context(), session, []byte(all.String()))
			if err != nil {
				t.Fatal(err)
			}
			shownWithout, err := indexer.IndexTranscriptBytes(t.Context(), session, []byte(conversation.String()))
			if err != nil {
				t.Fatal(err)
			}
			if len(c.Kept) == 0 {
				requireSameTexts(t, "the shown entries", texts, shown, shownWithout)
			}
		})
	}
}

func requireSameTexts(t *testing.T, where string, texts []string, with, without []schema.SessionEntry) {
	t.Helper()
	count := func(entries []schema.SessionEntry, text string) int {
		encoded, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(plainJSON(t, encoded), strings.Trim(plainJSON(t, mustJSON(t, text)), "\"\n"))
	}
	for _, text := range texts {
		if got, want := count(with, text), count(without, text); got != want {
			t.Errorf("%s hold %q %d times, want the %d of its delivery", where, text, got, want)
		}
	}
}

// plainJSON writes JSON again without escaping the characters of a tag.
func plainJSON(t *testing.T, encoded []byte) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(encoded, &value); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
