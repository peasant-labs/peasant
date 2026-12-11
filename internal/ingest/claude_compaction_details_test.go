package ingest_test

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/claude_compaction_details.yaml
var claudeCompactionDetailsYAML []byte

//go:embed testdata/claude_compaction_details.manifest.yaml
var claudeCompactionDetailsManifestYAML []byte

type claudeCompactionWant struct {
	Kind       string `yaml:"kind"`
	SourceType string `yaml:"sourceType"`
	TurnIndex  int    `yaml:"turnIndex"`
	Data       string `yaml:"data"`
}

type claudeCompactionCase struct {
	Name                string                 `yaml:"name"`
	Transcript          string                 `yaml:"transcript"`
	WantMetadata        []claudeCompactionWant `yaml:"wantMetadata"`
	WantWarningCount    int                    `yaml:"wantWarningCount"`
	WantWarningContains string                 `yaml:"wantWarningContains"`
}

type claudeCompactionDocument struct {
	Cases []claudeCompactionCase `yaml:"cases"`
}

func TestClaudeCompactionDetailsFixture(t *testing.T) {
	t.Parallel()
	var doc claudeCompactionDocument
	if err := testutil.DecodeFixtureYAML(claudeCompactionDetailsYAML, &doc); err != nil {
		t.Fatalf("decode claude compaction details fixture: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(claudeCompactionDetailsManifestYAML, "claude compaction details")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(doc.Cases))
	for i, c := range doc.Cases {
		names[i] = c.Name
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "claude compaction details"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range doc.Cases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			idx, input, _, _, _ := claudeProducerInput(t, claudeProducerCase{
				Name:       tc.Name,
				Transcript: tc.Transcript,
			})
			half, err := idx.BuildGenerationMetadata(t.Context(), input)
			if err != nil {
				t.Fatalf("BuildGenerationMetadata: %v", err)
			}
			candidate, err := idx.BuildGeneration(t.Context(), input)
			if err != nil {
				t.Fatalf("BuildGeneration: %v", err)
			}
			gen := candidate.Result.Generation
			if !slices.Equal(half.Metadata.Diagnostics.Warnings, gen.Metadata.Diagnostics.Warnings) {
				t.Fatalf("half warnings %+v != generation warnings %+v", half.Metadata.Diagnostics.Warnings, gen.Metadata.Diagnostics.Warnings)
			}
			if got := len(gen.Metadata.Diagnostics.Warnings); got != tc.WantWarningCount {
				t.Fatalf("warnings count = %d, want %d: %+v", got, tc.WantWarningCount, gen.Metadata.Diagnostics.Warnings)
			}
			if tc.WantWarningContains != "" {
				found := false
				for _, w := range gen.Metadata.Diagnostics.Warnings {
					if strings.Contains(w.Message, tc.WantWarningContains) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("no warning contains %q: %+v", tc.WantWarningContains, gen.Metadata.Diagnostics.Warnings)
				}
			}

			got := gen.Main.NativeMetadata
			if len(got) != len(tc.WantMetadata) {
				t.Fatalf("nativeMetadata count = %d, want %d: %+v", len(got), len(tc.WantMetadata), got)
			}
			turns := ingest.EntriesToTurns(gen.Main.Entries)
			for i, want := range tc.WantMetadata {
				rec := got[i]
				if string(rec.Kind) != want.Kind {
					t.Errorf("nativeMetadata[%d].Kind = %q, want %q", i, rec.Kind, want.Kind)
				}
				if string(rec.Source.SourceType) != want.SourceType {
					t.Errorf("nativeMetadata[%d].Source.SourceType = %q, want %q", i, rec.Source.SourceType, want.SourceType)
				}
				if rec.CustomType != "" {
					t.Errorf("nativeMetadata[%d].CustomType = %q, want empty", i, rec.CustomType)
				}
				if rec.Attachment == nil || rec.Attachment.TurnIndex == nil {
					t.Fatalf("nativeMetadata[%d].Attachment = %+v, want TurnIndex %d", i, rec.Attachment, want.TurnIndex)
				}
				if *rec.Attachment.TurnIndex != want.TurnIndex {
					t.Errorf("nativeMetadata[%d].Attachment.TurnIndex = %d, want %d", i, *rec.Attachment.TurnIndex, want.TurnIndex)
				}
				if rec.Attachment.ToolCallID != "" {
					t.Errorf("nativeMetadata[%d].Attachment.ToolCallID = %q, want empty", i, rec.Attachment.ToolCallID)
				}
				if want.TurnIndex >= len(turns) {
					t.Fatalf("want TurnIndex %d out of range for %d turns", want.TurnIndex, len(turns))
				}
				turn := turns[want.TurnIndex]
				if turn.Role != schema.RoleSystem {
					t.Errorf("turns[%d].Role = %q, want system", want.TurnIndex, turn.Role)
				}
				if string(rec.Source.EntryRef) != turn.SourceEntryRef {
					t.Errorf("nativeMetadata[%d].Source.EntryRef = %q, want turns[%d].SourceEntryRef %q", i, rec.Source.EntryRef, want.TurnIndex, turn.SourceEntryRef)
				}
				var gotJSON, wantJSON any
				if err := json.Unmarshal(rec.Data, &gotJSON); err != nil {
					t.Fatalf("unmarshal got data: %v", err)
				}
				if err := json.Unmarshal([]byte(want.Data), &wantJSON); err != nil {
					t.Fatalf("unmarshal want data: %v", err)
				}
				gotBytes, _ := json.Marshal(gotJSON)
				wantBytes, _ := json.Marshal(wantJSON)
				if string(gotBytes) != string(wantBytes) {
					t.Errorf("nativeMetadata[%d].Data = %s, want %s", i, gotBytes, wantBytes)
				}
			}
		})
	}
}
