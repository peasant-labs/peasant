package main

import (
	_ "embed"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/export_redaction.yaml
var exportRedactionYAML []byte

type exportRedactionTexts struct {
	Token  string `yaml:"token"`
	Email  string `yaml:"email"`
	Home   string `yaml:"home"`
	Custom string `yaml:"custom"`
}

type exportRedactionCase struct {
	Name  string   `yaml:"name"`
	Args  []string `yaml:"args"`
	Keeps string   `yaml:"keeps"`
	Full  []string `yaml:"full"`
}

const exportRedactionSession = "bbbbbbbb-bbbb-4bbb-8bbb-000000000891"

// TestExportHidesWhatPublishingHides runs every export command and format over
// a store full of made-up private texts, with and without --unredacted.
func TestExportHidesWhatPublishingHides(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Hidden        []string              `yaml:"hidden"`
		Texts         exportRedactionTexts  `yaml:"texts"`
		RequiredNames []string              `yaml:"requiredNames"`
		Cases         []exportRedactionCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(exportRedactionYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "export redaction"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	config := seedPrivateTexts(t, dir, fixture.Texts)

	run := func(t *testing.T, c exportRedactionCase, extra ...string) (written, stderr string) {
		t.Helper()
		outDir := filepath.Join(t.TempDir(), "out")
		expand := strings.NewReplacer("{session}", exportRedactionSession, "{outdir}", outDir)
		args := []string{"--config", config}
		for _, arg := range c.Args {
			args = append(args, expand.Replace(arg))
		}
		stdout, stderr, err := executeWithDataDirStreams(t, BuildExportCommand(), dir, append(args, extra...))
		if err != nil {
			t.Fatalf("export failed: %v\nstderr:\n%s", err, stderr)
		}
		return stdout + filesUnder(t, outDir), stderr
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			written, stderr := run(t, c)
			for _, hidden := range fixture.Hidden {
				if strings.Contains(written, hidden) || strings.Contains(stderr, hidden) {
					t.Errorf("the export holds %q:\n%s%s", hidden, written, stderr)
				}
			}
			if !strings.Contains(written, c.Keeps) {
				t.Errorf("the export lost %q:\n%s", c.Keeps, written)
			}
			if stderr != "" {
				t.Errorf("a redacted export wrote stderr:\n%s", stderr)
			}

			full, stderr := run(t, c, "--unredacted")
			for _, text := range append([]string{c.Keeps}, c.Full...) {
				if !strings.Contains(full, text) {
					t.Errorf("--unredacted lost %q:\n%s", text, full)
				}
			}
			if stderr != unredactedNotice+"\n" {
				t.Errorf("--unredacted stderr = %q, want the one line %q", stderr, unredactedNotice)
			}
		})
	}
}

// TestExportRefusesWithoutReadableRedactionSettings pins that an export whose
// configured patterns cannot be read writes nothing.
func TestExportRefusesWithoutReadableRedactionSettings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seedPrivateTexts(t, dir, exportRedactionTexts{Token: "t", Email: "e", Home: "/h", Custom: "c"})
	broken := writeCfg(t, dir, "broken.yaml", "version: 1\nredaction:\n  custom_patterns:\n    - id: broken\n      category: secrets\n      pattern: '['\n      replacement: x\n")
	outDir := filepath.Join(dir, "never-created")
	stdout, _, err := executeWithDataDirStreams(t, BuildExportCommand(), dir, []string{"--config", broken, "sessions", "--session", exportRedactionSession, "--output-dir", outDir})
	if err == nil || strings.Contains(stdout, `"turns"`) {
		t.Fatalf("export ran without its redaction settings: err=%v stdout=%s", err, stdout)
	}
	if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
		t.Fatalf("a refused export created %s (stat err %v)", outDir, statErr)
	}
}

func filesUnder(t *testing.T, dir string) string {
	t.Helper()
	var text strings.Builder
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		text.Write(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return text.String()
}

// seedPrivateTexts stores one session, its annotations and one annotation type
// that hold the texts wherever an export reads text, and returns the config
// path.
func seedPrivateTexts(t *testing.T, dir string, texts exportRedactionTexts) string {
	t.Helper()
	dbPath := defaults.ResolveDBFilePathWith(dir).String()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := openPreparedStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	private := strings.Join([]string{texts.Token, texts.Email, texts.Home + "/dev/widgets", texts.Custom}, " and ")
	quoted, err := json.Marshal(private)
	if err != nil {
		t.Fatal(err)
	}
	toolJSON := `{"text":` + string(quoted) + `}`

	meta := makeCmdStoreEntry(t, exportRedactionSession, "github.com-user-repo", "git@github.com:user/repo.git", "main", 1700000000000, texts.Home).Metadata
	meta.Diagnostics.Warnings = []schema.DiagnosticEntry{{Location: private, ErrorType: "note", Message: private}}
	sid := ingest.SessionID(exportRedactionSession)
	reply := "the readable reply"
	callID := "call-1"
	toolNames := "Bash"
	record, err := ingest.NewRetainedUnknown(schema.HarnessClaudeCode, "record", "future-event", ingest.UnknownSourcePosition{
		Line: 5, Public: &ingest.UnknownPublicPosition{SourceRef: "source-0", RecordIndex: 4, Position: 4},
	}, json.RawMessage(`{"type":"future-event","text":`+string(quoted)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	unread, err := ingest.RetainedUnknownEntry(sid, 4, record)
	if err != nil {
		t.Fatal(err)
	}
	parent := 1
	entries := []schema.SessionEntry{
		{SessionID: sid, EntryIndex: 0, Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeText, Role: schema.RoleUser, ContentPreview: &private},
		{SessionID: sid, EntryIndex: 1, Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, ContentPreview: &reply, HasToolUse: true},
		{SessionID: sid, EntryIndex: 2, Depth: 1, ParentIndex: &parent, Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeToolUse, Role: schema.RoleAssistant, ToolCallID: &callID, ToolNamesCSV: &toolNames, ToolInput: &toolJSON, HasToolUse: true},
		{SessionID: sid, EntryIndex: 3, Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeToolResult, Role: schema.RoleTool, ToolCallID: &callID, ToolOutput: &private, ContentPreview: &private},
		unread,
	}
	testutil.SeedReadyPublication(t, db, meta, nil)
	input, err := db.LoadPublicationInput(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	versions := testutil.HarvesterVersionsForSeed(t, schema.HarnessClaudeCode)
	written := db.IndexSessionEntryBatch(ctx, []ingest.SessionEntryWrite{{
		SessionID: sid, Result: indexformat.V1{Entries: entries}, IndexVersion: versions.IndexVersion, IndexerVersion: versions.IndexerVersion,
		CaptureRevision: input.CaptureRevision, RequireFullContent: true,
		ContentCapture: ingest.SessionContentCaptureWrite{Status: ingest.ContentCaptureIncomplete, FailureCode: ingest.ContentCaptureUnknownDataRetained, CaptureFormat: ingest.ContentCaptureFormatFull, SourceAuthority: ingest.ContentSourceNewIngest},
	}})
	if len(written) != 1 || written[0].Err != nil {
		t.Fatalf("store the private session: %+v", written)
	}

	conn, err := db.Pool().Take(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = sqlitex.ExecuteTransient(conn, "UPDATE projects SET canonical_cwd = ?", &sqlitex.ExecOptions{Args: []any{texts.Home}})
	db.Pool().Put(conn)
	if err != nil {
		t.Fatal(err)
	}

	friction, err := db.GetAnnotationTypeByTypeID(ctx, "research.friction_episode")
	if err != nil || friction == nil {
		t.Fatalf("read the friction type: %v", err)
	}
	session := exportRedactionSession
	for _, kind := range []schema.AnnotatorKind{schema.AnnotatorHuman, schema.AnnotatorAgent} {
		params := store.CreateAnnotatorParams{Kind: kind, Name: kind.String() + ":" + texts.Email, DisplayName: private, Description: private}
		if kind == schema.AnnotatorAgent {
			model, provider := "claude-sonnet-4-6", "anthropic"
			params.ModelID, params.ProviderKey = &model, &provider
			if err := db.EnsureModelMinimal(ctx, model, provider); err != nil {
				t.Fatal(err)
			}
		}
		annotator, err := db.CreateAnnotator(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.CreateAnnotation(ctx, store.CreateAnnotationParams{SessionID: &session, AnnotatorID: annotator, AnnotationTypeID: friction.ID, Value: "bad_handoff", Reason: &private}); err != nil {
			t.Fatal(err)
		}
	}
	typeID, err := db.CreateAnnotationType(ctx, store.CreateAnnotationTypeParams{
		TypeID: "user." + texts.Email, DisplayName: private, Description: private, FamilyID: friction.FamilyID,
		ValueDomainKind: friction.ValueDomainKind, Datatype: friction.Datatype, ValueConstraint: friction.ValueConstraint, Origin: schema.OriginUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ActivateAnnotationType(ctx, "user."+texts.Email); err != nil {
		t.Fatalf("activate %s: %v", typeID, err)
	}
	return writeCfg(t, dir, "private.yaml", "version: 1\noutput:\n  basePath: "+filepath.Join(dir, "peasant-sync")+
		"\nredaction:\n  custom_patterns:\n    - id: ticket\n      category: project\n      pattern: 'ticket-[0-9]+'\n      replacement: '<TICKET>'\n")
}
