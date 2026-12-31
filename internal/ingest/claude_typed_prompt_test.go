package ingest_test

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/claude_typed_prompts.yaml
var claudeTypedPromptsYAML []byte

// TestClaudePromptsTypedWhileTheAgentWorks reads each transcript the ways a
// harvest does: as the content of a capture, as the previews of the index, and as
// the metadata that counts its messages.
func TestClaudePromptsTypedWhileTheAgentWorks(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Before        []string `yaml:"before"`
		After         []string `yaml:"after"`
		Cases         []struct {
			Name        string   `yaml:"name"`
			User        []string `yaml:"user"`
			Attachments []int    `yaml:"attachments"`
			Harness     []int    `yaml:"harness"`
			Unread      int      `yaml:"unread"`
			Kept        []string `yaml:"kept"`
			Lines       []string `yaml:"lines"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(claudeTypedPromptsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	session := ingest.DiscoveredSession{SessionID: "11111111-1111-4111-8111-111111111111", Harness: ingest.HarnessClaudeCode}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			lines := slices.Concat(fixture.Before, c.Lines, fixture.After)
			transcript := []byte(strings.Join(lines, "\n") + "\n")
			records := len(lines)
			for _, line := range c.Lines {
				if line == "" {
					records--
				}
			}
			want := append([]string{"0: synthetic question"}, c.User...)

			indexer := ingest.NewClaudeIndexer(testutil.NewMemFS(), ingest.WithClaudeFullDepth(true), ingest.WithClaudeFullContent(true))
			captured, err := indexer.IndexTranscriptBytesForCapture(t.Context(), session, transcript)
			if err != nil {
				t.Fatal(err)
			}
			if len(captured.RetainedUnknown) != c.Unread {
				t.Errorf("%d parts are kept as unread, want %d: %+v", len(captured.RetainedUnknown), c.Unread, captured.RetainedUnknown)
			}
			for i, text := range c.Kept {
				if i < len(captured.RetainedUnknown) && !strings.Contains(plainJSON(t, captured.RetainedUnknown[i].Payload), text) {
					t.Errorf("unread part %d is %s, want the text %q", i, captured.RetainedUnknown[i].Payload, text)
				}
			}
			preview, err := ingest.NewClaudeIndexer(testutil.NewMemFS()).IndexTranscriptBytes(t.Context(), session, transcript)
			if err != nil {
				t.Fatal(err)
			}
			full, err := indexer.IndexTranscriptBytes(t.Context(), session, transcript)
			if err != nil {
				t.Fatal(err)
			}
			for path, entries := range map[string][]schema.SessionEntry{"the capture": captured.Entries, "the full parse": full, "the preview": preview} {
				if len(entries) != records || entries[records-1].EntryIndex != records-1 || entries[records-1].Role != schema.RoleAssistant {
					t.Fatalf("%s has %d entries, want one for each of the %d lines: %+v", path, len(entries), records, entries)
				}
				var user []string
				var attachments, harness []int
				for _, entry := range entries {
					text := ""
					if entry.ContentPreview != nil {
						text = *entry.ContentPreview
					}
					switch {
					case entry.Role == schema.RoleUser:
						user = append(user, fmt.Sprintf("%d: %s", entry.EntryIndex, text))
						if entry.PartType != nil {
							t.Errorf("%s: message %d is also marked as %s", path, entry.EntryIndex, *entry.PartType)
						}
					case entry.PartType != nil && *entry.PartType == "attachment":
						attachments = append(attachments, entry.EntryIndex)
						if text != "attachment" {
							t.Errorf("%s: attachment %d is shown as %q", path, entry.EntryIndex, text)
						}
					case entry.Role == schema.RoleSystem && text != "":
						harness = append(harness, entry.EntryIndex)
					}
				}
				if !slices.Equal(user, want) || !slices.Equal(attachments, c.Attachments) || !slices.Equal(harness, c.Harness) {
					t.Errorf("%s shows\n user messages %q, want %q\n attachments %v, want %v\n text of the harness %v, want %v", path, user, want, attachments, c.Attachments, harness, c.Harness)
				}
			}

			// The metadata counts the user and assistant lines, and these prompts.
			messages := 0
			for _, entry := range captured.Entries {
				if entry.Role == schema.RoleUser || entry.Role == schema.RoleAssistant || slices.Contains(c.Harness, entry.EntryIndex) {
					messages++
				}
			}
			original := makeReindexMeta(t, session.SessionID.String(), "/missing/session.jsonl")
			original.ModelHarness = ingest.HarnessClaudeCode
			extractor := ingest.DefaultAdapterRegistry[ingest.HarnessClaudeCode](nil, nil, salt.Salt{}).(ingest.TranscriptMetadataExtractor)
			metadata, err := extractor.ExtractMetadataFromTranscript(t.Context(), transcript, original)
			if err != nil {
				t.Fatal(err)
			}
			if metadata.Stats.TurnCount != messages {
				t.Errorf("the metadata counts %d messages, want %d", metadata.Stats.TurnCount, messages)
			}
		})
	}
}
