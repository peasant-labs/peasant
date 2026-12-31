package push_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/entry_extra_redaction.yaml
var entryExtraRedactionYAML []byte

//go:embed testdata/entry_extra_redaction_manifest.yaml
var entryExtraRedactionManifestYAML []byte

type entryExtraRedactionCase struct {
	Name      string         `yaml:"name"`
	Harness   schema.Harness `yaml:"harness"`
	Extra     string         `yaml:"extra"`
	Want      string         `yaml:"want"`
	WantNil   bool           `yaml:"wantNil"`
	SameBytes bool           `yaml:"sameBytes"`
	Absent    string         `yaml:"absent"`
	Refused   bool           `yaml:"refused"`
}

func loadEntryExtraRedactionCases(t *testing.T) []entryExtraRedactionCase {
	t.Helper()
	var fixture struct {
		Cases []entryExtraRedactionCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(entryExtraRedactionYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode entry_extra_redaction.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(entryExtraRedactionManifestYAML, "entry extra redaction")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "entry extra redaction"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// TestNamesOfAnExtraAreKnown proves that every name Peasant writes into an Extra
// survives a pattern of the person that matches it.
func TestNamesOfAnExtraAreKnown(t *testing.T) {
	t.Parallel()
	names := []string{
		ingest.SessionNameExtraKey, ingest.ClaudeSummaryExtraKey, ingest.ThinkingLevelExtraKey, ingest.ThinkingLevelRawExtraKey, ingest.OmittedRecordExtraKey,
	}
	seen := map[reflect.Type]bool{}
	var walk func(of reflect.Type)
	walk = func(of reflect.Type) {
		switch of.Kind() {
		case reflect.Pointer, reflect.Slice:
			walk(of.Elem())
		case reflect.Struct:
			if seen[of] {
				return
			}
			seen[of] = true
			for i := range of.NumField() {
				// ast-grep-ignore: no-bare-format-literals
				if name, _, _ := strings.Cut(of.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
					names = append(names, name)
				}
				walk(of.Field(i).Type)
			}
		}
	}
	walk(reflect.TypeFor[ingest.PiExtra]())
	walk(reflect.TypeFor[ingest.OmittedRecord]())
	walk(reflect.TypeFor[schema.ClaudeCodeCompactionDetails]())
	for _, name := range names {
		if !redactchoice.IsContractName(name) {
			t.Errorf("Peasant writes %q into an Extra, and a pattern of the person could redact it", name)
		}
	}
}

// TestEntryExtraRedactedAsDocument proves publication redaction keeps a stored
// Extra valid JSON when a rule matches next to one of its escapes, on both
// seams that carry entries, and that every later reader still accepts it.
func TestEntryExtraRedactedAsDocument(t *testing.T) {
	t.Parallel()
	for _, tc := range loadEntryExtraRedactionCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
			if err != nil {
				t.Fatal(err)
			}
			harness := tc.Harness
			if harness == "" {
				harness = schema.HarnessClaudeCode
			}
			extra, preview := tc.Extra, "x"
			entry := schema.SessionEntry{
				SessionID: "11111111-2222-3333-4444-555555555555", Harness: harness,
				EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, ContentPreview: &preview, Extra: &extra,
			}
			meta := ingest.NewUnifiedMetadata()
			meta.SessionID, meta.SchemaVersion = "11111111-2222-3333-4444-555555555555", 9
			meta.ModelHarness, meta.Model = harness, "claude-opus-4-6"
			meta.Timestamp.Start, meta.Timestamp.End = 1, 2
			meta.Source.Format = schema.SourceFormatJSONL
			meta.Project.Hash, meta.Project.Name = schema.ProjectHash(strings.Repeat("a", 64)), "widgets"

			entries, err := push.RedactEntries(redactor, []schema.SessionEntry{entry})
			if tc.Refused {
				if err == nil {
					t.Fatalf("RedactEntries published the entry, want it refused; Extra %v", entries[0].Extra)
				}
				if _, mapErr := push.MapMetadata(push.MapOptions{
					Meta: &meta, Entries: []schema.SessionEntry{entry}, Fields: config.PushFieldVisibility{}.Resolve(), Redactor: redactor,
				}); mapErr == nil {
					t.Fatalf("MapMetadata published unredacted refused entry, want fail-closed error")
				}
				return
			}
			if err != nil {
				t.Fatalf("RedactEntries: %v", err)
			}
			assertExtra(t, "RedactEntries", entries[0].Extra, tc)

			assertMapMetadataExtra := func(seam string, inputEntries []schema.SessionEntry) {
				t.Helper()
				payload, mapErr := push.MapMetadata(push.MapOptions{
					Meta: &meta, Entries: inputEntries, Fields: config.PushFieldVisibility{}.Resolve(), Redactor: redactor,
				})
				if mapErr != nil {
					t.Fatalf("%s: %v", seam, mapErr)
				}
				var request struct {
					Entries []schema.SessionEntry `json:"entries"`
				}
				if uErr := json.Unmarshal(payload, &request); uErr != nil {
					t.Fatal(uErr)
				}
				if len(request.Entries) != 1 {
					t.Fatalf("%s carries %d entries, want 1", seam, len(request.Entries))
				}
				assertExtra(t, seam, request.Entries[0].Extra, tc)
			}
			assertMapMetadataExtra("MapMetadata(redacted)", entries)
			if harness == schema.HarnessAntigravityCLI {
				// Also bypass RedactEntries so MapMetadata's own defense-in-depth
				// strip is exercised directly on un-stripped Antigravity CLI Extra.
				assertMapMetadataExtra("MapMetadata(direct)", []schema.SessionEntry{entry})
			}
		})
	}
}

func assertExtra(t *testing.T, seam string, got *string, tc entryExtraRedactionCase) {
	t.Helper()
	if tc.WantNil {
		if got != nil {
			t.Fatalf("%s Extra = %s, want nil", seam, *got)
		}
		return
	}
	if got == nil {
		t.Fatalf("%s dropped Extra", seam)
	}
	if _, _, err := ingest.DecodePiExtra(got); err != nil {
		t.Fatalf("%s left an Extra the entry reader refuses: %v\n%s", seam, err, *got)
	}
	if tc.Absent != "" && strings.Contains(*got, tc.Absent) {
		t.Fatalf("%s published %q: %s", seam, tc.Absent, *got)
	}
	if tc.Want == "" && !tc.SameBytes {
		return
	}
	if tc.SameBytes {
		if *got != tc.Extra {
			t.Fatalf("%s changed an Extra no rule matched:\n got %s\nwant %s", seam, *got, tc.Extra)
		}
		return
	}
	var gotValue, wantValue any
	if err := json.Unmarshal([]byte(*got), &gotValue); err != nil {
		t.Fatalf("%s Extra is not JSON: %v\n%s", seam, err, *got)
	}
	if err := json.Unmarshal([]byte(tc.Want), &wantValue); err != nil {
		t.Fatalf("fixture want is not JSON: %v", err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("%s Extra = %s, want %s", seam, *got, tc.Want)
	}
}
