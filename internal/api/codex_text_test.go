package api

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/codex_text.yaml
var codexTextYAML []byte

const codexTextPath = "internal/api/testdata/codex_text.yaml"

const codexTextSessionID = "30000000-0000-4000-8000-000000000001"

// codexTextMode is one way Codex writes the same conversation.
type codexTextMode string

const (
	codexTextLegacy  codexTextMode = "legacy"
	codexTextSameID  codexTextMode = "same_id"
	codexTextOtherID codexTextMode = "other_id"
)

var codexTextModes = []codexTextMode{codexTextLegacy, codexTextSameID, codexTextOtherID}

type codexTextCase struct {
	Name     string `yaml:"name"`
	Reimport bool   `yaml:"reimport"`
	Records  []struct {
		Response    map[string]any `yaml:"response"`
		Event       map[string]any `yaml:"event"`
		LegacyEvent bool           `yaml:"legacy_event"`
		Call        bool           `yaml:"call"`
	} `yaml:"records"`
	Want       []string                   `yaml:"want"`
	WantLegacy *[]string                  `yaml:"want_legacy"`
	Unknown    map[codexTextMode][]string `yaml:"unknown"`
}

func (c codexTextCase) want(mode codexTextMode) []string {
	if mode == codexTextLegacy && c.WantLegacy != nil {
		return *c.WantLegacy
	}
	return c.Want
}

func loadCodexTextCases(t *testing.T) []codexTextCase {
	t.Helper()
	var fixture struct {
		Required          []string        `yaml:"required_names"`
		RequiredReimports []string        `yaml:"required_reimports"`
		Cases             []codexTextCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(codexTextYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	present, reimports := map[string]bool{}, map[string]bool{}
	for _, c := range fixture.Cases {
		present[c.Name] = true
		if c.Reimport {
			reimports[c.Name] = true
		}
	}
	if err := testutil.RequireFixtureNames(codexTextPath, "codex text", fixture.Required, present); err != nil {
		t.Fatal(err)
	}
	if err := testutil.RequireFixtureNames(codexTextPath, "codex text re-import", fixture.RequiredReimports, reimports); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// The parts of a rollout that every case shares.
type (
	codexTextLine struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   any    `json:"payload"`
	}
	codexTextMeta struct {
		ID          string `json:"id"`
		Timestamp   string `json:"timestamp"`
		CLIVersion  string `json:"cli_version"`
		CWD         string `json:"cwd"`
		HistoryMode string `json:"history_mode,omitempty"`
	}
	codexTextCompleted struct {
		Type     string         `json:"type"`
		ThreadID string         `json:"thread_id"`
		TurnID   string         `json:"turn_id"`
		Item     map[string]any `json:"item"`
	}
)

// codexTextFirst is the first message of every session.
const codexTextFirst = "start here"

// rollout writes the case as Codex writes it in one mode.
func (c codexTextCase) rollout(t *testing.T, mode codexTextMode) string {
	t.Helper()
	var out strings.Builder
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write := func(kind string, payload any) {
		line, err := json.Marshal(codexTextLine{Type: kind, Timestamp: at.Format(time.RFC3339), Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
		out.Write(append(line, '\n'))
	}
	meta := codexTextMeta{ID: codexTextSessionID, Timestamp: at.Format(time.RFC3339), CLIVersion: "0.1.0", CWD: "/synthetic/project"}
	if mode != codexTextLegacy {
		meta.HistoryMode = "paginated"
	}
	write("session_meta", meta)
	write("response_item", json.RawMessage(`{"type":"message","role":"user","content":[{"type":"input_text","text":"`+codexTextFirst+`"}]}`))
	for _, record := range c.Records {
		if record.Response != nil {
			write("response_item", record.Response)
		}
		if record.Event == nil || mode == codexTextLegacy && !record.LegacyEvent {
			continue
		}
		item := make(map[string]any, len(record.Event))
		for key, value := range record.Event {
			item[key] = value
		}
		if mode == codexTextOtherID && !record.Call {
			item["id"] = fmt.Sprint(item["id"], "-event")
		}
		write("event_msg", codexTextCompleted{Type: "item_completed", ThreadID: codexTextSessionID, TurnID: "turn-1", Item: item})
	}
	return out.String()
}

func (c codexTextCase) run(t *testing.T, mode codexTextMode) failedToolCallsRun {
	t.Helper()
	name := "2026/01/01/rollout-2026-01-01T00-00-00-" + codexTextSessionID + ".jsonl"
	return newFailedToolCallsRun(t, failedToolCallsFixture{}, failedToolCallsCase{
		Harness: string(ingest.HarnessCodex),
		Files:   map[string]string{name: c.rollout(t, mode)},
	})
}

// codexTextTurns writes the turns after the first message as the fixture does.
func codexTextTurns(t *testing.T, detail schema.SessionDetailPayload) []string {
	t.Helper()
	if len(detail.Turns) == 0 || detail.Turns[0].Content != codexTextFirst {
		t.Fatalf("the session doesn't begin with its first message: %+v", detail.Turns)
	}
	lines := []string{}
	for _, turn := range detail.Turns[1:] {
		line := fmt.Sprintf("%s %s: %s", turn.Role, turn.EntryType, turn.Content)
		for _, call := range turn.ToolCalls {
			line += fmt.Sprintf("| %s %s => %s", call.Name, call.Arguments, call.Result)
			if call.IsError {
				line += " FAILED"
			}
		}
		lines = append(lines, line)
	}
	return lines
}

// TestCodexTextReachesTheReader imports each record type in each way Codex
// writes it. No text is lost, nothing is shown twice, and no turn is blank.
func TestCodexTextReachesTheReader(t *testing.T) {
	t.Parallel()
	for _, c := range loadCodexTextCases(t) {
		for _, mode := range codexTextModes {
			t.Run(c.Name+"/"+string(mode), func(t *testing.T) {
				t.Parallel()
				run := c.run(t, mode)
				run.harvest(t)
				detail := run.detail(t, codexTextSessionID)
				if got, want := codexTextTurns(t, detail), c.want(mode); !slices.Equal(got, want) {
					t.Errorf("turns:\n got %q\nwant %q", got, want)
				}
				if want, stated := c.Unknown[mode]; stated {
					got := []string{}
					for _, record := range detail.RetainedUnknown {
						got = append(got, record.Namespace+"/"+record.Kind)
					}
					if !slices.Equal(got, want) {
						t.Errorf("kept as unknown: %q, want %q", got, want)
					}
				}
			})
		}
	}
}

// TestCodexTextSurvivesAMissingSource proves that an import after the update
// reads a stored session again, and that a session whose files are gone keeps
// what was stored.
func TestCodexTextSurvivesAMissingSource(t *testing.T) {
	t.Parallel()
	for _, c := range loadCodexTextCases(t) {
		if !c.Reimport {
			continue
		}
		earlier := failedToolCallsCase{Harness: string(ingest.HarnessCodex)}.asEarlierBuild()
		read := func(t *testing.T, run failedToolCallsRun) []string {
			t.Helper()
			return codexTextTurns(t, run.detail(t, codexTextSessionID))
		}
		t.Run(c.Name+"/read again", func(t *testing.T) {
			t.Parallel()
			run := c.run(t, codexTextSameID)
			run.harvest(t, earlier...)
			if summary := run.harvest(t); summary.Indexed != 1 {
				t.Fatalf("the first import after the update indexed %d sessions, want 1", summary.Indexed)
			}
			if got := read(t, run); !slices.Equal(got, c.Want) {
				t.Errorf("turns:\n got %q\nwant %q", got, c.Want)
			}
		})
		t.Run(c.Name+"/source gone", func(t *testing.T) {
			t.Parallel()
			run := c.run(t, codexTextSameID)
			run.harvest(t, earlier...)
			if err := os.RemoveAll(run.source); err != nil {
				t.Fatal(err)
			}
			run.harvest(t)
			if got := read(t, run); !slices.Equal(got, c.Want) {
				t.Errorf("turns:\n got %q\nwant %q", got, c.Want)
			}
		})
		t.Run(c.Name+"/source and saved copy gone", func(t *testing.T) {
			t.Parallel()
			run := c.run(t, codexTextSameID)
			run.harvest(t, earlier...)
			copies, err := filepath.Glob(filepath.Join(run.cfg.Output.BasePath, "*", "*", "*--transcript.*"))
			if err != nil || len(copies) == 0 {
				t.Fatalf("no saved copy was found to remove (%v)", err)
			}
			for _, path := range copies {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.RemoveAll(run.source); err != nil {
				t.Fatal(err)
			}
			run.harvest(t)
			if got := read(t, run); !slices.Equal(got, c.Want) {
				t.Errorf("turns:\n got %q\nwant %q", got, c.Want)
			}
		})
	}
}
