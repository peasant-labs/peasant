package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/codex_prompt_titles.yaml
var codexPromptTitlesData []byte

// codexMessageRecord is one message as Codex writes it in a rollout file.
type codexMessageRecord struct {
	Timestamp string              `json:"timestamp"`
	Type      string              `json:"type"`
	Payload   codexMessagePayload `json:"payload"`
}

type codexMessagePayload struct {
	Type    string             `json:"type"`
	Role    string             `json:"role"`
	Content []codexMessageText `json:"content"`
}

type codexMessageText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// TestCodexDiscoverTitlesASessionByItsPrompt pins the title a list shows for a
// Codex session that is not imported yet.
func TestCodexDiscoverTitlesASessionByItsPrompt(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string `yaml:"name"`
			Indexed string `yaml:"indexed"`
			Records []struct {
				Role string `yaml:"role"`
				Text string `yaml:"text"`
			} `yaml:"records"`
			Want string `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(codexPromptTitlesData, &fixture); err != nil {
		t.Fatal(err)
	}
	const base = "/home/test/.codex/sessions"
	opts := defaultCodexFixtureOpts()
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			meta, _, _ := strings.Cut(string(codexRolloutJSONL(opts)), "\n")
			lines := []string{meta}
			for _, record := range test.Records {
				line, err := json.Marshal(codexMessageRecord{
					Timestamp: "2026-05-29T21:14:25Z", Type: "response_item",
					Payload: codexMessagePayload{
						Type: "message", Role: record.Role,
						Content: []codexMessageText{{Type: "input_text", Text: record.Text}},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, string(line))
			}
			mfs := testutil.NewMemFS()
			path := codexRolloutPath(base, "2026", "05", "29", "2026-05-29T21-14-24", opts.sessionID)
			if err := mfs.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if test.Indexed != "" {
				writeCodexSessionIndex(t, mfs, base, map[string]string{opts.sessionID: test.Indexed})
			}
			root, err := ingest.NewResolvedPath(base)
			if err != nil {
				t.Fatal(err)
			}
			found, err := ingest.NewCodexAdapter(mfs, testutil.DefaultGitResolver(), salt.Salt{}).
				Discover(context.Background(), ingest.SourceConfig{Paths: []ingest.ResolvedPath{root}, Enabled: true})
			if err != nil || len(found) != 1 {
				t.Fatalf("discovered %d sessions, %v", len(found), err)
			}
			if found[0].Title != test.Want {
				t.Errorf("title = %q, want %q", found[0].Title, test.Want)
			}
		})
	}
}
