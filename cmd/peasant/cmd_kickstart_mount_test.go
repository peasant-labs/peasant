package main

import (
	"bytes"
	_ "embed"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/theme"
	"github.com/peasant-labs/schema"
)

// The kickstart preview's mounted wiring, exercised against a REAL store: an
// imported session, a discovered-but-not-yet-imported one, and a row that is
// not a session at all. The ids and text live here as constants so a single
// change updates one place.
// The ids are real UUIDs because the session read path VALIDATES them: an id
// outside the contract's accepted forms resolves to a session with no turns
// rather than an error, so a readable-but-invalid id here would silently send
// every case down the not-imported path and pass.
const (
	mountImportedSessionID   = "3f1c9a52-7b64-4e18-9a0d-2c5e8f7b1a44"
	mountTruncatedSessionID  = "8d2e4b71-1c93-4f05-b6a7-9e3d0c5a2f68"
	mountUnreadableSessionID = "5a1f8c07-3b62-4d49-9e18-0f7a6c2b5d31"
	// A session stored whole around a placeholder, because one source record was
	// over the per-record limit. Its capture is incomplete and every entry is
	// present, which is the one state that must NOT draw the session-level
	// partial line.
	mountOmittedRecordsSessionID = "1b6d4f82-2a57-4c03-8d91-4e7f3a0b6c25"
	mountFreshSessionID          = "b47a0e63-5d28-4c91-8f37-6a1b2d9c4e05"
	mountEmptySessionID          = "c60b9f74-9e36-4a22-a75e-7c4b5d9f1e80"
	// A session whose last-good authority is a complete managed generation with a
	// newer incomplete preview kept as its latest attempt. The pane must report
	// the partial state, because the capture read it uses resolves the latest
	// attempt.
	mountLatestAttemptSessionID = "d71c2e58-6f49-4b31-9c8d-3e5a7b2f4d96"
	mountProjectRowID           = "git@github.com:acme/tool.git"
	expectedMountSeedRows       = 1
)

type mountRetentionSeedFixture struct {
	Name           string `yaml:"name"`
	CleanupDays    int    `yaml:"cleanupDays"`
	SelectedOption string `yaml:"selectedOption"`
	CleanReceipt   string `yaml:"cleanReceipt"`
}

func TestKickstartPreview_ImportedEmptySessionShowsRawSource(t *testing.T) {
	t.Parallel()
	dataHome := t.TempDir()
	sourcePath := filepath.Join(t.TempDir(), "snapshot.jsonl")
	source := []byte(`{"type":"file-history-snapshot","snapshot":{"trackedFileBackups":{"AGENTS.md":{"version":1}}}}` + "\n")
	if err := os.WriteFile(sourcePath, source, 0o600); err != nil {
		t.Fatalf("write empty-turn source: %v", err)
	}

	dbPath := defaults.ResolveDBFilePathWith(dataHome).String()
	if err := os.MkdirAll(filepath.Dir(dbPath), defaults.PrivateDirPerm); err != nil {
		t.Fatalf("create data directory: %v", err)
	}
	db, err := openPreparedStore(t, dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	now := time.Now().UnixMilli()
	entry := storeEntryFor(mountEmptySessionID, now)
	entry.Metadata.Source.FilePath = sourcePath
	if err := db.InsertSessions(t.Context(), []ingest.StoreEntry{entry}); err != nil {
		t.Fatalf("insert empty-turn session: %v", err)
	}
	if err := testutil.WriteFullEntries(t.Context(), db, ingest.SessionID(mountEmptySessionID), nil); err != nil {
		t.Fatalf("capture empty-turn session: %v", err)
	}

	sessions := []ftue.SessionListing{{Harness: string(defaults.HarnessClaudeCode), SessionID: mountEmptySessionID, ProjectName: "acme/tool"}}
	body, err := kickstartPreview(mountTestCmd(t, dataHome), db, theme.New(theme.ModeDark), sessions).Body(mountEmptySessionID)
	if err != nil {
		t.Fatalf("preview imported empty session: %v", err)
	}
	got := flattenPane(body.Render(100))
	for _, want := range []string{"imported, but no renderable transcript turns were produced", "raw source records", "file-history-snapshot", "trackedFileBackups"} {
		if !strings.Contains(got, want) {
			t.Errorf("preview must contain %q; got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "not imported yet") {
		t.Errorf("imported empty session must not be described as unimported; got:\n%s", got)
	}
}

type mountContractDocument struct {
	ExpectedRetentionSeedRows int                         `yaml:"expectedRetentionSeedRows"`
	RetentionSeeds            []mountRetentionSeedFixture `yaml:"retentionSeeds"`
}

//go:embed testdata/kickstart_mount.yaml
var kickstartMountData []byte

func loadMountContractDocument(t *testing.T) mountContractDocument {
	t.Helper()
	var document mountContractDocument
	decoder := yaml.NewDecoder(bytes.NewReader(kickstartMountData))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode testdata/kickstart_mount.yaml: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("found a second YAML document")
		}
		t.Fatalf("kickstart_mount.yaml must hold exactly one document: %v", err)
	}
	if document.ExpectedRetentionSeedRows != expectedMountSeedRows || len(document.RetentionSeeds) != expectedMountSeedRows {
		t.Fatalf("retention seed rows: declared=%d actual=%d required=%d",
			document.ExpectedRetentionSeedRows, len(document.RetentionSeeds), expectedMountSeedRows)
	}
	for _, row := range document.RetentionSeeds {
		if strings.TrimSpace(row.Name) == "" || row.CleanupDays <= 0 ||
			strings.TrimSpace(row.SelectedOption) == "" || strings.TrimSpace(row.CleanReceipt) == "" {
			t.Fatalf("invalid retention seed fixture: %#v", row)
		}
	}
	return document
}

// TestRunKickstartFlowPairsRetentionBeforeMount drives the real production
// mount rather than calling its seed helper below the invocation. The selected
// radio option proves the mounted Working value equals the fixture; the clean
// receipt proves the same accessor sees an equal Baseline before any edit.
func TestRunKickstartFlowPairsRetentionBeforeMount(t *testing.T) {
	t.Parallel()
	for _, row := range loadMountContractDocument(t).RetentionSeeds {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := config.SaveAtomic(path, config.BaseConfig()); err != nil {
				t.Fatalf("seed config: %v", err)
			}
			deps := defaultKickstartCommandDeps()
			deps.readRetention = func() (int, bool) { return row.CleanupDays, true }
			runnerCalls := 0
			deps.runModel = func(model tea.Model) error {
				runnerCalls++
				mounted, ok := model.(kickstart.Model)
				if !ok {
					t.Fatalf("runKickstartFlow mounted %T, want kickstart.Model", model)
				}
				program := mounted.Program()
				program.SetSize(120, 40)
				if program.Phase() == kickstart.PhaseOAuth {
					program, _ = program.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
				}
				if program.Phase() != kickstart.PhaseFlow {
					t.Fatalf("mounted Program phase=%v, want guided Flow", program.Phase())
				}

				selected := false
				for step := 0; step < 12; step++ {
					if program.Phase() == kickstart.PhaseVisibility {
						// Continue locally. The visibility prompt is a guided-only
						// authentication offer and must not hide the later retention
						// field this mounted contract is proving.
						program, _ = program.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
						continue
					}
					view := ansiPattern.ReplaceAllString(program.View(), "")
					if strings.Contains(view, row.SelectedOption) {
						selected = true
						break
					}
					program, _ = program.Update(tea.KeyPressMsg{Code: tea.KeyTab})
				}
				if !selected {
					t.Fatalf("real mounted Flow did not select seeded retention option %q", row.SelectedOption)
				}

				program, _ = program.Update(tea.KeyPressMsg{Code: tea.KeyTab})
				receipt := ansiPattern.ReplaceAllString(program.View(), "")
				if !strings.Contains(receipt, row.CleanReceipt) {
					t.Fatalf("real mounted Flow did not start with equal retention baseline/working; want %q in receipt:\n%s",
						row.CleanReceipt, receipt)
				}
				return nil
			}

			inventory := ftue.ProviderInventory{
				defaults.HarnessClaudeCode: {SessionCount: 1},
			}
			if err := runKickstartFlow(mountTestCmd(t, dir), deps, path, inventory, nil, nil); err != nil {
				t.Fatalf("run production kickstart Flow: %v", err)
			}
			if runnerCalls != 1 {
				t.Fatalf("runKickstartFlow terminal runner calls=%d want=1", runnerCalls)
			}
		})
	}
}

// mountPreviewSessions is the discovery listing the mounted preview names rows
// from - the same shape the selection tree is folded from.
// mountPreviewSessions builds the discovery listing the preview reads its
// headers from. freshSource is where the harness left the transcript of the
// session the store does not hold; an empty value stands for a session
// discovery found no transcript for.
func mountPreviewSessions(freshSource string) []ftue.SessionListing {
	return []ftue.SessionListing{
		{
			Harness:     string(defaults.HarnessClaudeCode),
			SessionID:   mountImportedSessionID,
			Title:       "imported session",
			ProjectName: "acme/tool",
			GitRemote:   mountProjectRowID,
			Branch:      "main",
		},
		{
			Harness:     string(defaults.HarnessClaudeCode),
			SessionID:   mountTruncatedSessionID,
			Title:       "truncated session",
			ProjectName: "acme/tool",
			GitRemote:   mountProjectRowID,
			Branch:      "main",
		},
		{
			Harness:     string(defaults.HarnessClaudeCode),
			SessionID:   mountUnreadableSessionID,
			Title:       "unreadable session",
			ProjectName: "acme/tool",
			GitRemote:   mountProjectRowID,
			Branch:      "main",
		},
		{
			Harness:     string(defaults.HarnessClaudeCode),
			SessionID:   mountOmittedRecordsSessionID,
			Title:       "omitted records session",
			ProjectName: "acme/tool",
			GitRemote:   mountProjectRowID,
			Branch:      "main",
		},
		{
			Harness:     string(defaults.HarnessClaudeCode),
			SessionID:   mountFreshSessionID,
			Title:       "fresh session",
			ProjectName: "acme/tool",
			GitRemote:   mountProjectRowID,
			Branch:      "main",
			Source:      freshSourceListing(freshSource),
		},
	}
}

// freshSourceListing points a listing at the transcript the harness wrote. An
// empty path leaves the listing without a transcript location, which is the
// state the pane reports as not imported.
func freshSourceListing(path string) ftue.SessionSource {
	if path == "" {
		return ftue.SessionSource{}
	}
	return ftue.SessionSource{Path: path, Origin: ftue.SessionSourceOriginFile}
}

// writeHarnessTranscript puts the fixture transcript where the harness would
// leave it. Nothing imports this file; the preview reads it in place.
func writeHarnessTranscript(t *testing.T, lines []string) string {
	t.Helper()
	if len(lines) == 0 {
		t.Fatal("the fixture records no harness transcript; every source case would take the not-imported path")
	}
	path := filepath.Join(t.TempDir(), "recorded.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write harness transcript: %v", err)
	}
	return path
}

// mountTestCmd builds the command instance the mount helpers read their data
// directory from. The path lives on the per-invocation command, never in
// process-global env, so these tests stay parallel-safe.
func mountTestCmd(t *testing.T, dataHome string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.Flags().String("data-dir", dataHome, "data directory override")
	cmd.SetContext(t.Context())
	return cmd
}

// truncatedStoredBody is the degraded read the fixture's second session stands
// in for: a body the database cut at its content-preview limit, with no source
// transcript on disk to recover the rest from. It is exactly at the limit
// because that is what marks an entry as truncated.
var truncatedStoredBody = "the store cut this body at its preview limit" +
	strings.Repeat(" and the rest of it is gone", 1+defaults.ContentPreviewLimit/27)

// seedKickstartStore creates a real store under dataHome and writes two
// sessions into it through the SAME insert + index path the ingest pipeline
// uses: the recorded conversation, and the truncated-body session the degraded
// read is asserted against.
func seedKickstartStore(t *testing.T, dataHome string, recorded []testutil.TurnFixture) {
	t.Helper()
	dbPath := defaults.ResolveDBFilePathWith(dataHome).String()
	if err := os.MkdirAll(filepath.Dir(dbPath), defaults.PrivateDirPerm); err != nil {
		t.Fatalf("create data directory: %v", err)
	}
	db, err := openPreparedStore(t, dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()

	now := time.Now().UnixMilli()
	sessions := []ingest.StoreEntry{
		storeEntryFor(mountImportedSessionID, now),
		storeEntryFor(mountTruncatedSessionID, now),
		storeEntryFor(mountUnreadableSessionID, now),
		storeEntryFor(mountOmittedRecordsSessionID, now),
	}
	if err := db.InsertSessions(t.Context(), sessions); err != nil {
		t.Fatalf("insert sessions: %v", err)
	}

	recordedID := ingest.SessionID(mountImportedSessionID)
	if err := testutil.WriteFullEntries(t.Context(), db, recordedID, sessionEntries(t, recordedID, recorded, now)); err != nil {
		t.Fatalf("index recorded session entries: %v", err)
	}

	cut := truncatedStoredBody[:defaults.ContentPreviewLimit]
	truncatedID := ingest.SessionID(mountTruncatedSessionID)
	truncatedEntries := []schema.SessionEntry{{
		SessionID:      truncatedID,
		EntryIndex:     0,
		Harness:        defaults.HarnessClaudeCode,
		EntryType:      ingest.EntryTypeText,
		Role:           ingest.RoleUser,
		ContentPreview: &cut,
		Depth:          0,
		TimestampMs:    &now,
	}}
	if err := db.IndexSessionEntries(t.Context(), truncatedID, truncatedEntries); err != nil {
		t.Fatalf("index truncated session entries: %v", err)
	}

	seedOmittedRecordsSession(t, db, now)

	// A session whose stored projection this build cannot read. Its rows exist,
	// but the recorded index format is one no handler serves, so the content
	// behind them cannot be trusted. Unlike an unfinished capture, this is not
	// something to show: it is something to report.
	unreadableID := ingest.SessionID(mountUnreadableSessionID)
	if err := db.IndexSessionEntries(t.Context(), unreadableID, []schema.SessionEntry{{
		SessionID:      unreadableID,
		EntryIndex:     0,
		Harness:        defaults.HarnessClaudeCode,
		EntryType:      ingest.EntryTypeText,
		Role:           ingest.RoleUser,
		ContentPreview: &cut,
		TimestampMs:    &now,
	}}); err != nil {
		t.Fatalf("index unreadable session entries: %v", err)
	}
	conn, err := db.Pool().Take(t.Context())
	if err != nil {
		t.Fatalf("take connection: %v", err)
	}
	defer db.Pool().Put(conn)
	if err := sqlitex.ExecuteTransient(conn, "UPDATE sessions SET index_format_version = 99 WHERE session_id = ?", &sqlitex.ExecOptions{Args: []any{mountUnreadableSessionID}}); err != nil {
		t.Fatalf("record an unsupported stored index format: %v", err)
	}
}

// storeEntryFor builds the session row one seeded session is inserted from.
func storeEntryFor(sessionID string, now int64) ingest.StoreEntry {
	return ingest.StoreEntry{Metadata: &ingest.UnifiedMetadata{
		SchemaVersion: 1,
		SessionID:     ingest.SessionID(sessionID),
		ModelHarness:  defaults.HarnessClaudeCode,
		Model:         ingest.ModelID("claude-opus-4-6"),
		HostSlug:      ingest.HostSlug("github.com--acme--tool"),
		Timestamp:     ingest.TimestampInfo{Start: now, End: now, Ingested: &now},
		Project:       ingest.ProjectInfo{Hash: testutil.TestProjectHash, Name: "acme/tool", FilePath: "/tmp/acme/tool"},
		Source:        ingest.SourceInfo{Format: ingest.SourceFormatJSONL},
	}}
}

// sessionEntries lays fixture turns out as the ROW SHAPE the store actually
// holds, which is not the turn shape: a turn's own text is one depth-0 row, and
// each of its tool calls is a depth-1 tool_use row plus a depth-1 tool_result
// row joined to it by tool call id. Seeding the real shape is the point - it is
// what makes EntriesToTurns part of what these tests cover instead of something
// they route around.
func sessionEntries(t *testing.T, sessionID ingest.SessionID, rows []testutil.TurnFixture, now int64) []schema.SessionEntry {
	t.Helper()
	turns := testutil.Turns(t, string(sessionID), rows)
	var entries []schema.SessionEntry
	index := 0
	for _, turn := range turns {
		parent := index
		content := turn.Content
		entries = append(entries, schema.SessionEntry{
			SessionID:      sessionID,
			EntryIndex:     parent,
			Harness:        defaults.HarnessClaudeCode,
			EntryType:      turn.EntryType,
			Role:           turn.Role,
			ContentPreview: &content,
			Depth:          0,
			TimestampMs:    &now,
		})
		index++
		for callNo, call := range turn.ToolCalls {
			callID := fmt.Sprintf("%s-call-%d-%d", sessionID, parent, callNo)
			name, args, result := call.Name, call.Arguments, call.Result
			parentIndex := parent
			entries = append(entries,
				schema.SessionEntry{
					SessionID:    sessionID,
					EntryIndex:   index,
					Harness:      defaults.HarnessClaudeCode,
					EntryType:    ingest.EntryTypeToolUse,
					Role:         ingest.RoleAssistant,
					Depth:        1,
					ParentIndex:  &parentIndex,
					ToolCallID:   &callID,
					ToolNamesCSV: &name,
					ToolInput:    &args,
					TimestampMs:  &now,
				},
				schema.SessionEntry{
					SessionID:   sessionID,
					EntryIndex:  index + 1,
					Harness:     defaults.HarnessClaudeCode,
					EntryType:   ingest.EntryTypeToolResult,
					Role:        ingest.RoleTool,
					Depth:       1,
					ParentIndex: &parentIndex,
					ToolCallID:  &callID,
					ToolOutput:  &result,
					IsError:     call.IsError,
					TimestampMs: &now,
				})
			index += 2
		}
	}
	return entries
}

// previewCase is one highlighted row and the lines the mounted pane must and
// must not carry for it.
type previewCase struct {
	Name string `yaml:"name"`
	// WantError is the refusal the pane must surface. A preview shows less than
	// the whole session when that is all the database holds, but it never
	// invents content the database cannot vouch for.
	WantError    string   `yaml:"wantError"`
	Highlight    string   `yaml:"highlight"`
	WantContains []string `yaml:"wantContains"`
	WantMissing  []string `yaml:"wantMissing"`
}

// previewDoc is the whole fixture plus its deletion guard. Recorded is the
// conversation the real store is seeded with.
type previewDoc struct {
	RequiredNames    []string               `yaml:"requiredNames"`
	Width            int                    `yaml:"width"`
	Recorded         []testutil.TurnFixture `yaml:"recorded"`
	SourceTranscript []string               `yaml:"sourceTranscript"`
	Cases            []previewCase          `yaml:"cases"`
}

//go:embed testdata/kickstart_preview.yaml
var kickstartPreviewData []byte

func loadPreviewDoc(t *testing.T) previewDoc {
	t.Helper()
	var doc previewDoc
	dec := yaml.NewDecoder(bytes.NewReader(kickstartPreviewData))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode testdata/kickstart_preview.yaml: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("found a second YAML document")
		}
		t.Fatalf("kickstart_preview.yaml must hold exactly one document: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("fixture declares no preview cases")
	}
	if len(doc.Recorded) == 0 {
		t.Fatal("fixture records no turns; every case would take the not-imported path")
	}
	if len(doc.SourceTranscript) == 0 {
		t.Fatal("fixture records no harness transcript; the not-yet-imported session could show nothing")
	}
	if doc.Width <= 0 {
		t.Fatalf("fixture declares width %d; a non-positive width renders nothing to assert on", doc.Width)
	}
	names := map[string]bool{}
	for _, c := range doc.Cases {
		if c.Name == "" || names[c.Name] {
			t.Fatalf("preview case name %q is missing or duplicated", c.Name)
		}
		names[c.Name] = true
		if c.Highlight == "" {
			t.Fatalf("preview case %q highlights nothing; the zero id previews whatever it resolves to", c.Name)
		}
		if len(c.WantContains)+len(c.WantMissing) == 0 && c.WantError == "" {
			t.Fatalf("preview case %q asserts nothing; an empty want list is a guaranteed pass", c.Name)
		}
		if c.WantError != "" && len(c.WantContains)+len(c.WantMissing) > 0 {
			t.Fatalf("preview case %q expects a refusal and rendered content; it can only get one", c.Name)
		}
		for _, want := range append(append([]string{}, c.WantContains...), c.WantMissing...) {
			if strings.TrimSpace(want) == "" {
				t.Fatalf("preview case %q declares an empty needle; it matches regardless of the code", c.Name)
			}
		}
	}
	if err := testutil.RequireFixtureNames("kickstart preview", "case", doc.RequiredNames, names); err != nil {
		t.Fatal(err)
	}
	return doc
}

// flattenPane strips the styling, folds the gutter rails away, and joins wrapped
// rows, so a phrase the pane split across a wrap point is still findable.
func flattenPane(s string) string {
	out := ansiPattern.ReplaceAllString(s, "")
	out = strings.ReplaceAll(out, "│ ", "")
	out = strings.ReplaceAll(out, "│", "")
	return strings.Join(strings.Fields(out), " ")
}

var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// needle normalises an expected phrase the same way flattenPane normalises the
// pane, so a multi-word expectation is compared against one row of text.
func needle(s string) string { return strings.Join(strings.Fields(s), " ") }

// TestKickstartPreview_ReadsTheLocalStore proves the mounted glue end to end
// over a REAL store: openKickstartStore opens the store the command resolves,
// kickstartPreview threads the session read path into the preview source, and
// the pane for an imported session renders the WHOLE recorded transcript the
// store holds - role tags, the code in a later turn, and the tool step.
//
// Nothing between the store and the assertion is stubbed. The seeded entries go
// in through the same indexer the ingest pipeline uses and come back through
// EntriesToTurns, so a change to how entries fold into turns shows up here
// rather than passing against a hand-built turn list.
func TestKickstartPreview_ReadsTheLocalStore(t *testing.T) {
	t.Parallel()
	doc := loadPreviewDoc(t)
	dataHome := t.TempDir()
	seedKickstartStore(t, dataHome, doc.Recorded)

	cmd := mountTestCmd(t, dataHome)
	db, closeStore := openKickstartStore(cmd, filepath.Join(dataHome, "peasant-sync"))
	defer closeStore()
	if db == nil {
		t.Fatal("openKickstartStore returned no store for a seeded data directory")
	}

	freshSource := writeHarnessTranscript(t, doc.SourceTranscript)
	source := kickstartPreview(cmd, db, theme.New(theme.ModeDark), mountPreviewSessions(freshSource))

	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			body, err := source.Body(c.Highlight)
			if c.WantError != "" {
				if err == nil || !strings.Contains(err.Error(), c.WantError) {
					t.Fatalf("an unreadable stored projection must be reported, not silently previewed: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("preview body for %q: %v", c.Highlight, err)
			}
			if body == nil {
				t.Fatalf("preview for %q loaded no body at all", c.Highlight)
			}
			got := flattenPane(body.Render(doc.Width))
			for _, want := range c.WantContains {
				if !strings.Contains(got, needle(want)) {
					t.Errorf("preview must contain %q; got:\n%s", want, got)
				}
			}
			for _, missing := range c.WantMissing {
				if strings.Contains(got, needle(missing)) {
					t.Errorf("preview must not contain %q; got:\n%s", missing, got)
				}
			}
		})
	}
}

// TestKickstartPreview_HighlightsCodeFromTheStore proves the read path reaches
// the markdown renderer and its code highlighter over turns that came out of a
// REAL store, rather than printing the fence characters. The fixture's code
// arrives in a LATER turn, behind a plain opening prompt - the arrangement the
// replaced first-message preview could never have shown.
func TestKickstartPreview_HighlightsCodeFromTheStore(t *testing.T) {
	t.Parallel()
	doc := loadPreviewDoc(t)
	dataHome := t.TempDir()
	seedKickstartStore(t, dataHome, doc.Recorded)

	cmd := mountTestCmd(t, dataHome)
	db, closeStore := openKickstartStore(cmd, filepath.Join(dataHome, "peasant-sync"))
	defer closeStore()

	source := kickstartPreview(cmd, db, theme.New(theme.ModeDark), mountPreviewSessions(""))
	body, err := source.Body(mountImportedSessionID)
	if err != nil {
		t.Fatalf("preview body: %v", err)
	}
	got := body.Render(doc.Width)

	if strings.Contains(ansiPattern.ReplaceAllString(got, ""), "```") {
		t.Errorf("the reply's code fence was printed literally instead of being rendered:\n%s", flattenPane(got))
	}
	// The keyword must be carried by a style run of its own: highlighting colors
	// it apart from the code around it, and unstyled code would not.
	if !strings.Contains(got, "\x1b[38;2;") {
		t.Fatalf("nothing in the pane carries a palette color:\n%q", got)
	}
	idx := strings.Index(got, "func")
	if idx <= 0 || !strings.HasSuffix(got[:idx], "m") {
		t.Errorf("the keyword %q from the stored reply is not syntax-highlighted; got:\n%q", "func", got)
	}
}

// TestKickstartPreview_LatestAttemptReportsPartial proves the mounted partial
// notice over a REAL store read through the SAME open the flow uses: the
// session's last-good authority is a complete MANAGED generation and a newer
// incomplete preview is kept as its latest attempt. The pane's capture read
// resolves the latest attempt, so the pane reports the partial state and shows
// the attempt's own prose. The store handle is opened at the output base path
// the writers use, so the mounted boundary resolves the managed generation
// instead of refusing a format-2 session. Reading the store row alone would not
// prove the mounted path.
func TestKickstartPreview_LatestAttemptReportsPartial(t *testing.T) {
	t.Parallel()
	dataHome := t.TempDir()
	dbPath := defaults.ResolveDBFilePathWith(dataHome).String()
	if err := os.MkdirAll(filepath.Dir(dbPath), defaults.PrivateDirPerm); err != nil {
		t.Fatalf("create data directory: %v", err)
	}
	now := time.Now().UnixMilli()
	entry := storeEntryFor(mountLatestAttemptSessionID, now)
	entry.Metadata.SchemaVersion = ingest.CurrentSchemaVersion

	db, err := openPreparedStore(t, dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	testutil.SeedReadyPublication(t, db, entry.Metadata, nil)
	if err := db.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}
	seedManagedAuthority(t, dataHome, mountLatestAttemptSessionID, "the managed authority body")
	seedLatestAttemptPreview(t, dataHome, mountLatestAttemptSessionID, "the latest attempt carries newer prose")

	cmd := mountTestCmd(t, dataHome)
	readDB, closeStore := openKickstartStore(cmd, filepath.Join(dataHome, "peasant-sync"))
	defer closeStore()
	if readDB == nil {
		t.Fatal("the production open yielded no store for a seeded data directory")
	}
	if !readDB.GenerationSnapshotsSupported() || !readDB.SupportsIndexFormat(2) {
		t.Fatalf("the mounted store must resolve managed generations: snapshots=%v format2=%v",
			readDB.GenerationSnapshotsSupported(), readDB.SupportsIndexFormat(2))
	}

	sessions := []ftue.SessionListing{{Harness: string(defaults.HarnessClaudeCode), SessionID: mountLatestAttemptSessionID, ProjectName: "acme/tool"}}
	body, err := kickstartPreview(cmd, readDB, theme.New(theme.ModeDark), sessions).Body(mountLatestAttemptSessionID)
	if err != nil {
		t.Fatalf("preview the latest-attempt session: %v", err)
	}
	got := flattenPane(body.Render(100))
	if !strings.Contains(got, needle("showing a partial preview of the session")) {
		t.Fatalf("the pane must report the latest attempt as partial; got:\n%s", got)
	}
	if !strings.Contains(got, needle("the latest attempt carries newer prose")) {
		t.Fatalf("the pane must show the latest attempt's own prose; got:\n%s", got)
	}
	if strings.Contains(got, needle("the managed authority body")) {
		t.Fatalf("the pane must not show the last-good authority's body beside the latest attempt; got:\n%s", got)
	}
	if strings.Contains(got, "not imported yet") {
		t.Fatalf("a session with a latest attempt is imported; the pane must not describe it as unimported; got:\n%s", got)
	}
}

// seedManagedAuthority installs a complete managed generation as the session's
// read authority, through the production activation the ingest pipeline uses.
// The producer revision is the registered seed target, so the newer attempt the
// mount case keeps is never refused as "newer than this writer's revision".
func seedManagedAuthority(t *testing.T, dir, sessionID, authorityText string) {
	t.Helper()
	dbPath := string(defaults.ResolveDBFilePathWith(dir))
	db, err := openPreparedStore(t, dbPath, mustGenerationStoreOptions(t, filepath.Join(dir, "peasant-sync"))...)
	if err != nil {
		t.Fatalf("open generation store: %v", err)
	}
	defer db.Close()
	ctx := t.Context()
	id, err := ingest.NewSessionID(sessionID)
	if err != nil {
		t.Fatalf("session id: %v", err)
	}
	bundle, err := db.LoadPublicationInput(ctx, id)
	if err != nil {
		t.Fatalf("load the session's own metadata: %v", err)
	}
	metadata := bundle.Metadata
	if metadata.Stats.InputSubmissionCount == nil {
		submissions := int64(0)
		metadata.Stats.InputSubmissionCount = &submissions
	}
	ref := schema.SourceEntryRef("latest-attempt-authority-entry")
	entry := schema.SessionEntry{
		SessionID: schema.SessionID(sessionID), EntryIndex: 0, Harness: metadata.ModelHarness,
		EntryType: schema.EntryTypeText, Role: schema.RoleUser, SourceEntryRef: ref, ContentPreview: &authorityText,
	}
	generation := indexformat.V2{Generation: indexformat.Generation{
		ID:                   "gen-cli-managed-authority",
		Completeness:         indexformat.GenerationCompletenessComplete,
		Metadata:             metadata,
		Main:                 indexformat.Partition{Entries: []schema.SessionEntry{entry}},
		Content:              []indexformat.ContentRecord{{Ref: ref}},
		SourceEvidenceDigest: strings.Repeat("a", 64),
	}}
	assessment, err := ingest.AssessCapture(ingest.CaptureFacts{
		Harness: ingest.Harness(metadata.ModelHarness), Result: generation,
		Policy: ingest.CaptureFreshCandidate, Authoritative: true,
	})
	if err != nil {
		t.Fatalf("assess the managed authority: %v", err)
	}
	capture, err := assessment.ContentCapture(ingest.ContentSourceNewIngest, ingest.TranscriptOriginFile, 1)
	if err != nil {
		t.Fatalf("build the managed authority's capture: %v", err)
	}
	state, err := db.ReadIndexState(ctx, id)
	if err != nil {
		t.Fatalf("capture index state: %v", err)
	}
	identity := strings.Repeat("e", 64)
	outcome, err := db.ActivateGeneration(ctx, store.GenerationActivation{
		Generation:       generation,
		Blobs:            map[schema.SourceEntryRef][]byte{ref: []byte(authorityText)},
		IndexerVersion:   testutil.HarvesterVersionsForSeed(t, metadata.ModelHarness).IndexerVersion,
		IndexedAtMs:      1,
		ExpectedState:    state,
		ArtifactIdentity: &identity,
		ContentCapture:   capture,
	})
	if err != nil {
		t.Fatalf("install the managed authority: %v", err)
	}
	if outcome.Disposition != ingest.ActivationCommittedNow {
		t.Fatalf("managed authority disposition = %v, want ActivationCommittedNow", outcome.Disposition)
	}
}

// TestResolveKickstartOutputRoot pins the root threading the mounted case cannot
// observe: the loaded config's output base path is used verbatim, and an unset
// base path falls back to the data directory the post-consent ingest runner uses.
func TestResolveKickstartOutputRoot(t *testing.T) {
	t.Parallel()
	dataHome := t.TempDir()
	cmd := mountTestCmd(t, dataHome)

	configured := config.BaseConfig()
	configured.Output.BasePath = filepath.Join(dataHome, "configured-output")
	root, err := resolveKickstartOutputRoot(cmd, configured)
	if err != nil {
		t.Fatalf("resolve the configured output root: %v", err)
	}
	if string(root) != configured.Output.BasePath {
		t.Fatalf("resolved root = %q, want the configured %q", root, configured.Output.BasePath)
	}

	unset := config.BaseConfig()
	unset.Output.BasePath = ""
	root, err = resolveKickstartOutputRoot(cmd, unset)
	if err != nil {
		t.Fatalf("resolve the fallback output root: %v", err)
	}
	if want := string(defaults.ResolveDataDirPathWith(dataHome)); string(root) != want {
		t.Fatalf("fallback root = %q, want the data directory %q", root, want)
	}
}

// TestKickstartRootFailureNamesOutputBasePath proves the store-open refusal
// names the output base path the managed-generation reader opens at, not only
// the data directory: a configured output.basePath that is an existing regular
// file is refused before the selection screen, and the copy names both the
// cause and the set/unset remedy. The flow runner is a fail-closed guard: the
// refusal must land before anything is mounted.
func TestKickstartRootFailureNamesOutputBasePath(t *testing.T) {
	t.Parallel()
	dataHome := t.TempDir()
	// A real store, so the database stat succeeds and the ONLY failure is the
	// owned-artifact root the reader opens at.
	seedKickstartStore(t, dataHome, loadPreviewDoc(t).Recorded)

	rootFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(rootFile, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write the unusable output base path: %v", err)
	}
	cfg := config.BaseConfig()
	cfg.Output.BasePath = rootFile
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.SaveAtomic(configPath, cfg); err != nil {
		t.Fatalf("save the config: %v", err)
	}

	deps := defaultKickstartCommandDeps()
	deps.runModel = func(tea.Model) error {
		t.Fatal("the flow reached the selection screen; the store-open refusal must happen first")
		return nil
	}
	err := runKickstartFlow(mountTestCmd(t, dataHome), deps, configPath, ftue.ProviderInventory{}, nil, nil)
	if err == nil {
		t.Fatal("an unusable output base path must refuse the store open")
	}
	for _, want := range []string{"output base path", "output.basePath"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("store-open refusal = %v, want it to contain %q", err, want)
		}
	}
}

// TestKickstartPreflightRootFailureNamesTheFallback proves the pre-flight copy
// names the data-dir fallback: with output.basePath unset, the root comes from
// the --data-dir override, and a RELATIVE override resolves to a relative path
// the path constructor refuses. The refusal names both the fallback and the
// output base path, and the flow runner guard proves nothing was mounted.
func TestKickstartPreflightRootFailureNamesTheFallback(t *testing.T) {
	t.Parallel()
	cfg := config.BaseConfig()
	cfg.Output.BasePath = ""
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.SaveAtomic(configPath, cfg); err != nil {
		t.Fatalf("save the config: %v", err)
	}
	loaded, err := loadConfig(configPath)
	if err != nil {
		t.Fatalf("load the saved config: %v", err)
	}
	if loaded.Output.BasePath != "" {
		t.Fatalf("the empty output.basePath did not survive the round trip: %q", loaded.Output.BasePath)
	}

	deps := defaultKickstartCommandDeps()
	deps.runModel = func(tea.Model) error {
		t.Fatal("the flow reached the selection screen; the pre-flight refusal must happen first")
		return nil
	}
	err = runKickstartFlow(mountTestCmd(t, "relative-data-dir"), deps, configPath, ftue.ProviderInventory{}, nil, nil)
	if err == nil {
		t.Fatal("a relative data-dir fallback must refuse the store root")
	}
	for _, want := range []string{"data-dir fallback", "output base path"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("pre-flight refusal = %v, want it to contain %q", err, want)
		}
	}
}

// TestKickstartPreview_WithoutAStoreStillNamesSessions proves the first-run
// path: with no database on disk yet, openKickstartStore yields no store and a
// no-op close, and the preview still names each discovered session by its
// title, harness and Git branch and says it is not imported - which is exactly true
// before the first import.
func TestKickstartPreview_WithoutAStoreStillNamesSessions(t *testing.T) {
	t.Parallel()
	doc := loadPreviewDoc(t)
	dataHome := t.TempDir()
	cmd := mountTestCmd(t, dataHome)

	db, closeStore := openKickstartStore(cmd, filepath.Join(dataHome, "peasant-sync"))
	if db != nil {
		t.Fatal("openKickstartStore opened a store for a data directory with no database")
	}
	closeStore() // must be safe to call

	source := kickstartPreview(cmd, db, theme.New(theme.ModeDark), mountPreviewSessions(""))
	body, err := source.Body(mountImportedSessionID)
	if err != nil {
		t.Fatalf("preview body without a store: %v", err)
	}
	got := flattenPane(body.Render(doc.Width))
	for _, want := range []string{"imported session claude code", "Git branch main", "not imported yet"} {
		if !strings.Contains(got, want) {
			t.Errorf("preview must contain %q; got:\n%s", want, got)
		}
	}
}

// TestKickstartPreview_WithoutAStoreReadsTheHarnessTranscript proves the first
// run: there is no database at all, and the pane still shows the whole
// conversation of a discovered session, read from the transcript its harness
// wrote. The store stays absent, so nothing here can have imported anything.
func TestKickstartPreview_WithoutAStoreReadsTheHarnessTranscript(t *testing.T) {
	t.Parallel()
	doc := loadPreviewDoc(t)
	dataHome := t.TempDir()
	cmd := mountTestCmd(t, dataHome)

	db, closeStore := openKickstartStore(cmd, filepath.Join(dataHome, "peasant-sync"))
	if db != nil {
		t.Fatal("openKickstartStore opened a store for a data directory with no database")
	}
	closeStore()

	sessions := mountPreviewSessions(writeHarnessTranscript(t, doc.SourceTranscript))
	body, err := kickstartPreview(cmd, db, theme.New(theme.ModeDark), sessions).Body(mountFreshSessionID)
	if err != nil {
		t.Fatalf("preview a discovered session with no store: %v", err)
	}
	got := flattenPane(body.Render(doc.Width))
	for _, want := range []string{"fresh session claude code", "you", "please refactor the ingest pipeline"} {
		if !strings.Contains(got, needle(want)) {
			t.Errorf("preview must contain %q; got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "not imported yet") {
		t.Errorf("a session the pane can read must not be described as unreadable; got:\n%s", got)
	}
	if _, err := os.Stat(defaults.ResolveDBFilePathWith(dataHome).String()); !os.IsNotExist(err) {
		t.Fatalf("the preview must not create a database; stat returned %v", err)
	}
}

// TestIngestedSessionIDs_ReadsTheStore proves the other half of the same glue:
// the ids the scanner marks as already imported come from the real store, and a
// run with no store degrades to marking nothing rather than failing onboarding.
func TestIngestedSessionIDs_ReadsTheStore(t *testing.T) {
	t.Parallel()
	dataHome := t.TempDir()
	seedKickstartStore(t, dataHome, loadPreviewDoc(t).Recorded)

	cmd := mountTestCmd(t, dataHome)
	db, closeStore := openKickstartStore(cmd, filepath.Join(dataHome, "peasant-sync"))
	defer closeStore()

	ids := ingestedSessionIDs(cmd, db)
	found := false
	for _, id := range ids {
		if id == mountImportedSessionID {
			found = true
		}
	}
	if !found {
		t.Fatalf("the seeded session is not reported as imported; got %v", ids)
	}
	if got := ingestedSessionIDs(mountTestCmd(t, t.TempDir()), nil); len(got) != 0 {
		t.Fatalf("with no store nothing can be marked imported; got %v", got)
	}
}

// mountOmittedRecordsLimit is the per-record limit the omitted-records session
// was harvested under. It is small so the note names a size a reader can tell
// apart from the production limit at a glance.
const mountOmittedRecordsLimit = 8192

// seedOmittedRecordsSession writes the one capture state whose incompleteness is
// accounted for INSIDE the transcript: every entry is stored, and a placeholder
// built by the production constructors stands where the over-limit record was.
//
// It is written through the real full-content batch writer, with the real capture
// state, so the pane is asked the same question a harvest leaves behind rather
// than a state assembled to suit the assertion.
func seedOmittedRecordsSession(t *testing.T, db *store.Store, now int64) {
	t.Helper()
	id := ingest.SessionID(mountOmittedRecordsSessionID)
	record, err := ingest.NewOmittedRecord(
		ingest.OmittedRecordTooLarge, 2, mountOmittedRecordsLimit+1, mountOmittedRecordsLimit,
	)
	if err != nil {
		t.Fatal(err)
	}
	extra, err := record.Extra()
	if err != nil {
		t.Fatal(err)
	}
	note := ingest.OmissionPlaceholderNote(record)
	asked := "read the whole log"
	finished := "the tool finished"
	text := func(index int, role schema.Role, content *string) schema.SessionEntry {
		return schema.SessionEntry{
			SessionID: id, EntryIndex: index, Harness: defaults.HarnessClaudeCode,
			EntryType: ingest.EntryTypeText, Role: role, ContentPreview: content, TimestampMs: &now,
		}
	}
	entries := []schema.SessionEntry{
		text(0, ingest.RoleUser, &asked),
		{
			SessionID: id, EntryIndex: 1, Harness: defaults.HarnessClaudeCode,
			EntryType: ingest.EntryTypeToolResult, Role: schema.RoleTool, Depth: 0,
			ContentPreview: &note, Extra: &extra, TimestampMs: &now,
		},
		text(2, schema.RoleAssistant, &finished),
	}
	versions := testutil.HarvesterVersionsForSeed(t, defaults.HarnessClaudeCode)
	results := db.IndexSessionEntryBatch(t.Context(), []ingest.SessionEntryWrite{{
		SessionID: id, Result: indexformat.V1{Entries: entries},
		IndexVersion: versions.IndexVersion, IndexerVersion: versions.IndexerVersion,
		RequireFullContent: true, IndexedAtMs: now,
		ContentCapture: ingest.SessionContentCaptureWrite{
			Status:          ingest.ContentCaptureIncomplete,
			FailureCode:     ingest.ContentCaptureSourceRecordsOmitted,
			CaptureFormat:   ingest.ContentCaptureFormatFull,
			SourceAuthority: ingest.ContentSourceNewIngest,
		},
	}})
	if len(results) != 1 {
		t.Fatalf("one write, %d results", len(results))
	}
	if results[0].Err != nil {
		t.Fatalf("seed the omitted-records session: %v", results[0].Err)
	}
}
