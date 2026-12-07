package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/antigravity_cli_indexer.yaml
var antigravityCLIIndexerYAML []byte

//go:embed testdata/antigravity_cli_indexer.manifest.yaml
var antigravityCLIIndexerManifestYAML []byte

type antigravityCLIIndexerCase struct {
	Name                  string   `yaml:"name"`
	FullContent           bool     `yaml:"fullContent"`
	LongPadding           int      `yaml:"longPadding"`
	UTF8BOM               bool     `yaml:"utf8BOM"`
	UseNilFS              bool     `yaml:"useNilFS"`
	ContentOmitted        bool     `yaml:"contentOmitted"`
	Oversized             bool     `yaml:"oversized"`
	MaxRecordBytes        int      `yaml:"maxRecordBytes"`
	Transcript            string   `yaml:"transcript"`
	WantEntryCount        int      `yaml:"wantEntryCount"`
	WantCaptureEntries    int      `yaml:"wantCaptureEntries"`
	WantRoles             []string `yaml:"wantRoles"`
	WantTypes             []string `yaml:"wantTypes"`
	WantDepths            []int    `yaml:"wantDepths"`
	WantParentIndices     []*int   `yaml:"wantParentIndices"`
	WantToolCallIDs       []string `yaml:"wantToolCallIDs"`
	WantToolKinds         []string `yaml:"wantToolKinds"`
	WantToolInputsContain []string `yaml:"wantToolInputsContain"`
	WantIsErrors          []bool   `yaml:"wantIsErrors"`
	WantPreviews          []string `yaml:"wantPreviews"`
	WantModelID           string   `yaml:"wantModelID"`
	WantTokensIn          *int     `yaml:"wantTokensIn"`
	WantTokensOut         *int     `yaml:"wantTokensOut"`
	WantCacheRead         *int     `yaml:"wantCacheRead"`
	WantTruncatedLen      int      `yaml:"wantTruncatedLen"`
	WantFullContains      []string `yaml:"wantFullContains"`
	WantMediaCount        int      `yaml:"wantMediaCount"`
	WantTurnsCount        *int     `yaml:"wantTurnsCount"`
	WantConversationTurns *int     `yaml:"wantConversationTurns"`
	WantIgnoredKinds      []string `yaml:"wantIgnoredKinds"`
	WantRetainedKinds     []string `yaml:"wantRetainedKinds"`
	WantIncompleteCapture bool     `yaml:"wantIncompleteCapture"`
	WantStrictErr         bool     `yaml:"wantStrictErr"`
}

func TestAntigravityCLIIndexerCases(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []antigravityCLIIndexerCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(antigravityCLIIndexerYAML, &fixture); err != nil {
		t.Fatalf("decode antigravity_cli_indexer.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(antigravityCLIIndexerManifestYAML, "antigravity cli indexer")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	seen := make(map[string]bool, len(fixture.Cases))
	for _, tc := range fixture.Cases {
		if tc.Name == "" || seen[tc.Name] {
			t.Fatalf("missing or duplicate case name %q", tc.Name)
		}
		seen[tc.Name] = true
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "antigravity cli indexer"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			body := tc.Transcript
			if tc.LongPadding > 0 {
				body = strings.ReplaceAll(body, "LONG_PAD", strings.Repeat("p", tc.LongPadding))
			}
			if tc.UTF8BOM {
				body = "\xef\xbb\xbf" + body
			}
			rawBytes := []byte(body)

			var mfs ingest.FileSystem
			if !tc.UseNilFS {
				mem := testutil.NewMemFS()
				sourcePath := "/synthetic/brain/" + string(testutil.TestSessionUUID) + "/.system_generated/logs/transcript_full.jsonl"
				if err := mem.WriteFile(sourcePath, rawBytes, 0o644); err != nil {
					t.Fatal(err)
				}
				mfs = mem
			}

			session := ingest.DiscoveredSession{
				SessionID:      testutil.TestSessionUUID,
				Harness:        ingest.HarnessAntigravityCLI,
				SourcePath:     ingest.ResolvedPath("/synthetic/brain/" + string(testutil.TestSessionUUID) + "/.system_generated/logs/transcript_full.jsonl"),
				SourceFormat:   ingest.SourceFormatJSONL,
				ContentOmitted: tc.ContentOmitted,
			}

			opts := []ingest.AntigravityCLIIndexerOption{
				ingest.WithAntigravityCLIFullContent(tc.FullContent),
			}
			if tc.MaxRecordBytes > 0 {
				opts = append(opts, ingest.WithAntigravityCLIMaxRecordBytes(tc.MaxRecordBytes))
			}
			indexer := ingest.NewAntigravityCLIIndexer(mfs, opts...)
			if indexer.SourceKind() != ingest.TranscriptSourceFile {
				t.Fatalf("SourceKind = %v, want TranscriptSourceFile", indexer.SourceKind())
			}
			if !indexer.RecordsAreLines() {
				t.Fatal("RecordsAreLines = false, want true")
			}

			entries, err := indexer.IndexTranscriptBytes(ctx, session, rawBytes)
			if err != nil {
				t.Fatalf("IndexTranscriptBytes: %v", err)
			}
			if !tc.ContentOmitted && len(entries) != tc.WantEntryCount {
				t.Fatalf("entry count = %d, want %d (entries=%+v)", len(entries), tc.WantEntryCount, entries)
			}
			if !tc.UseNilFS && !tc.ContentOmitted {
				fromFile, fileErr := indexer.IndexTranscript(ctx, session)
				if fileErr != nil {
					t.Fatalf("IndexTranscript: %v", fileErr)
				}
				if len(fromFile) != len(entries) {
					t.Fatalf("IndexTranscript len=%d != IndexTranscriptBytes len=%d", len(fromFile), len(entries))
				}
			}

			assertAntigravityEntryShapes(t, tc, entries)
			assertAntigravityMetricsAndTurns(t, tc, entries)

			if tc.WantTruncatedLen > 0 {
				if entries[0].ContentPreview == nil || len(*entries[0].ContentPreview) != tc.WantTruncatedLen {
					t.Fatalf("truncated length = %v, want %d", entries[0].ContentPreview, tc.WantTruncatedLen)
				}
				fullIndexer := ingest.NewAntigravityCLIIndexer(mfs, ingest.WithAntigravityCLIFullContent(true))
				fullEntries, fullErr := fullIndexer.IndexTranscriptBytes(ctx, session, rawBytes)
				if fullErr != nil || len(fullEntries) == 0 || fullEntries[0].ContentPreview == nil {
					t.Fatalf("full content check failed: err=%v entries=%+v", fullErr, fullEntries)
				}
				for _, needle := range tc.WantFullContains {
					if !strings.Contains(*fullEntries[0].ContentPreview, needle) {
						t.Errorf("full content missing %q: %q", needle, *fullEntries[0].ContentPreview)
					}
				}
			}

			res, resErr := indexer.IndexTranscriptBytesResult(ctx, session, rawBytes)
			capture, capErr := indexer.IndexTranscriptBytesForCapture(ctx, session, rawBytes)
			if tc.WantStrictErr {
				if resErr == nil && capErr == nil {
					t.Fatalf("expected strict rejection, got result=%#v capture=%+v", res, capture)
				}
				return
			}
			if resErr != nil {
				t.Fatalf("IndexTranscriptBytesResult: %v", resErr)
			}
			v1, ok := res.(indexformat.V1)
			if !ok {
				t.Fatalf("result type = %T, want indexformat.V1", res)
			}
			if len(v1.Entries) != tc.WantEntryCount {
				t.Fatalf("V1 entries = %d, want %d", len(v1.Entries), tc.WantEntryCount)
			}
			if capErr != nil {
				t.Fatalf("IndexTranscriptBytesForCapture: %v", capErr)
			}
			if tc.WantCaptureEntries > 0 && len(capture.Entries) != tc.WantCaptureEntries {
				t.Fatalf("capture entries = %d, want %d", len(capture.Entries), tc.WantCaptureEntries)
			}
			var gotIgnored []string
			for _, ig := range capture.IgnoredRecords {
				gotIgnored = append(gotIgnored, ig.Kind)
			}
			if !slices.Equal(gotIgnored, tc.WantIgnoredKinds) {
				t.Errorf("ignored kinds = %v, want %v", gotIgnored, tc.WantIgnoredKinds)
			}
			var gotRetained []string
			for _, ret := range capture.RetainedUnknown {
				gotRetained = append(gotRetained, ret.Kind)
			}
			if !slices.Equal(gotRetained, tc.WantRetainedKinds) {
				t.Errorf("retained kinds = %v, want %v", gotRetained, tc.WantRetainedKinds)
			}

			if !tc.UseNilFS {
				storedCap, storedErr := indexer.CaptureStoredContent(ctx, session)
				if storedErr != nil {
					t.Fatalf("CaptureStoredContent: %v", storedErr)
				}
				if storedCap.Complete == tc.WantIncompleteCapture {
					t.Errorf("CaptureStoredContent.Complete = %v, want %v", storedCap.Complete, !tc.WantIncompleteCapture)
				}
				if storedCap.InputHash == "" {
					t.Error("CaptureStoredContent.InputHash is empty")
				}
			}
		})
	}
}

func assertAntigravityEntryShapes(t *testing.T, tc antigravityCLIIndexerCase, entries []schema.SessionEntry) {
	t.Helper()
	for i, wantRole := range tc.WantRoles {
		if string(entries[i].Role) != wantRole {
			t.Errorf("entry[%d].Role = %q, want %q", i, entries[i].Role, wantRole)
		}
	}
	for i, wantType := range tc.WantTypes {
		if string(entries[i].EntryType) != wantType {
			t.Errorf("entry[%d].EntryType = %q, want %q", i, entries[i].EntryType, wantType)
		}
	}
	for i, wantDepth := range tc.WantDepths {
		if entries[i].Depth != wantDepth {
			t.Errorf("entry[%d].Depth = %d, want %d", i, entries[i].Depth, wantDepth)
		}
	}
	for i, wantParent := range tc.WantParentIndices {
		switch {
		case wantParent == nil && entries[i].ParentIndex != nil:
			t.Errorf("entry[%d].ParentIndex = %d, want nil", i, *entries[i].ParentIndex)
		case wantParent != nil && (entries[i].ParentIndex == nil || *entries[i].ParentIndex != *wantParent):
			t.Errorf("entry[%d].ParentIndex = %v, want %d", i, entries[i].ParentIndex, *wantParent)
		}
	}
	for i, wantCallID := range tc.WantToolCallIDs {
		got := ""
		if entries[i].ToolCallID != nil {
			got = *entries[i].ToolCallID
		}
		if got != wantCallID {
			t.Errorf("entry[%d].ToolCallID = %q, want %q", i, got, wantCallID)
		}
	}
	for i, wantKind := range tc.WantToolKinds {
		got := ""
		if entries[i].ToolKind != nil {
			got = string(*entries[i].ToolKind)
		}
		if got != wantKind {
			t.Errorf("entry[%d].ToolKind = %q, want %q", i, got, wantKind)
		}
	}
	for i, wantSub := range tc.WantToolInputsContain {
		if wantSub == "" {
			continue
		}
		got := ""
		if entries[i].ToolInput != nil {
			got = *entries[i].ToolInput
		}
		if !strings.Contains(got, wantSub) {
			t.Errorf("entry[%d].ToolInput = %q, want substring %q", i, got, wantSub)
		}
	}
	for i, wantErr := range tc.WantIsErrors {
		if entries[i].IsError != wantErr {
			t.Errorf("entry[%d].IsError = %v, want %v", i, entries[i].IsError, wantErr)
		}
	}
	for i, wantPreview := range tc.WantPreviews {
		got := ""
		if entries[i].ContentPreview != nil {
			got = *entries[i].ContentPreview
		}
		if got != wantPreview {
			t.Errorf("entry[%d].ContentPreview = %q, want %q", i, got, wantPreview)
		}
	}
	if tc.WantMediaCount > 0 {
		if len(entries) == 0 || entries[0].Extra == nil {
			t.Fatalf("expected Extra with media_count=%d on entry[0]", tc.WantMediaCount)
		}
		var extra map[string]int
		if err := json.Unmarshal([]byte(*entries[0].Extra), &extra); err != nil {
			t.Fatalf("decode user Extra: %v", err)
		}
		if extra["media_count"] != tc.WantMediaCount {
			t.Errorf("extra[media_count] = %d, want %d", extra["media_count"], tc.WantMediaCount)
		}
	}
	hasTokenExpectation := tc.WantTokensIn != nil || tc.WantTokensOut != nil
	hasMetaExpectation := tc.WantModelID != "" || tc.WantCacheRead != nil
	if hasTokenExpectation || hasMetaExpectation {
		var assistant *schema.SessionEntry
		for i := range entries {
			if entries[i].Role == schema.RoleAssistant && entries[i].Depth == 0 {
				assistant = &entries[i]
				break
			}
		}
		if assistant == nil {
			t.Fatal("missing depth-0 assistant entry")
		}
		if tc.WantTokensIn != nil {
			if assistant.TokensIn == nil || *assistant.TokensIn != *tc.WantTokensIn {
				t.Errorf("TokensIn = %v, want %d", assistant.TokensIn, *tc.WantTokensIn)
			}
		}
		if tc.WantTokensOut != nil {
			if assistant.TokensOut == nil || *assistant.TokensOut != *tc.WantTokensOut {
				t.Errorf("TokensOut = %v, want %d", assistant.TokensOut, *tc.WantTokensOut)
			}
		}
		if assistant.Extra == nil {
			t.Fatal("assistant.Extra is nil")
		}
		var extra struct {
			ModelID   string `json:"model_id"`
			CacheRead *int   `json:"cache_read"`
		}
		if err := json.Unmarshal([]byte(*assistant.Extra), &extra); err != nil {
			t.Fatalf("decode assistant Extra: %v", err)
		}
		if tc.WantModelID != "" && extra.ModelID != tc.WantModelID {
			t.Errorf("extra[model_id] = %q, want %q", extra.ModelID, tc.WantModelID)
		}
		if tc.WantCacheRead != nil {
			if extra.CacheRead == nil || *extra.CacheRead != *tc.WantCacheRead {
				t.Errorf("extra[cache_read] = %v, want %d", extra.CacheRead, *tc.WantCacheRead)
			}
		}
	}
}

func assertAntigravityMetricsAndTurns(t *testing.T, tc antigravityCLIIndexerCase, entries []schema.SessionEntry) {
	t.Helper()
	if tc.WantTurnsCount != nil {
		turns := transcript.EntriesToTurns(entries)
		if len(turns) != *tc.WantTurnsCount {
			t.Errorf("EntriesToTurns len = %d, want %d", len(turns), *tc.WantTurnsCount)
		}
	}
	if tc.WantConversationTurns != nil {
		gotTurns := ingest.ConversationTurnCount(transcript.EntriesToTurns(entries))
		if gotTurns != *tc.WantConversationTurns {
			t.Errorf("ConversationTurnCount = %d, want %d", gotTurns, *tc.WantConversationTurns)
		}
	}
}

func TestAntigravityCLISubagentRoleHelpers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	parentID := ingest.SessionID("11111111-1111-4111-8111-111111111111")
	childID := ingest.SessionID("22222222-2222-4222-8222-222222222222")
	subagentJSON := fmt.Sprintf(`{"conversationId":%q,"spawnStepIndex":0,"workspaceUris":["file:///synthetic/proj"],"subagentDescriptor":{"role":"  Wave 2 Reviewer B  ","typeName":"self"}}`, childID)
	transcriptBody := []byte(
		`{"type":"SYSTEM_MESSAGE","status":"DONE","step_index":0,"content":"System prompt"}` + "\n" +
			`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","step_index":1,"model":"gemini-2.5-pro","content":"All clear."}` + "\n",
	)

	t.Run("snapshot_debug_sidecar_and_input_hash_parity", func(t *testing.T) {
		t.Parallel()
		mfs := testutil.NewMemFS()
		sessionDir := "/managed/host/" + parentID.String() + "/subagents/" + childID.String()
		transcriptPath := sessionDir + "/" + childID.String() + "--transcript.jsonl"
		debugPath := sessionDir + "/debug/" + childID.String() + ".json"
		if err := mfs.WriteFile(transcriptPath, transcriptBody, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := mfs.WriteFile(debugPath, []byte(subagentJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		indexer := ingest.NewAntigravityCLIIndexer(mfs, ingest.WithAntigravityCLIFullContent(true))
		session := ingest.DiscoveredSession{
			SessionID:    childID,
			Harness:      ingest.HarnessAntigravityCLI,
			SourcePath:   ingest.ResolvedPath(transcriptPath),
			SourceFormat: ingest.SourceFormatJSONL,
			ParentUUID:   &parentID,
		}
		entries, err := indexer.IndexTranscriptBytes(ctx, session, transcriptBody)
		if err != nil {
			t.Fatalf("IndexTranscriptBytes: %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("entry count = %d, want 2", len(entries))
		}
		gotRole, ok, err := ingest.DecodeAntigravityCLISubagentRole(entries[0])
		if err != nil || !ok || gotRole != "Wave 2 Reviewer B" {
			t.Fatalf("DecodeAntigravityCLISubagentRole(entry[0]) = (%q, %t, %v), want (\"Wave 2 Reviewer B\", true, nil)", gotRole, ok, err)
		}
		_, ok2, err2 := ingest.DecodeAntigravityCLISubagentRole(entries[1])
		if err2 != nil || ok2 {
			t.Fatalf("DecodeAntigravityCLISubagentRole(entry[1]) = (_, %t, %v), want false/nil", ok2, err2)
		}

		meta := ingest.NewUnifiedMetadata()
		meta.SessionID = childID
		meta.ModelHarness = ingest.HarnessAntigravityCLI
		meta.ParentUUID = &parentID
		meta.HostSlug = testutil.TestHostSlug
		meta.Project.Hash = testutil.TestProjectHash
		meta.Source = ingest.SourceInfo{FilePath: "/gone/source.jsonl", Format: ingest.SourceFormatJSONL}
		metaJSON, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		artifact, err := ingest.NewManagedArtifact(metaJSON, transcriptBody)
		if err != nil {
			t.Fatal(err)
		}
		capturedInput, err := ingest.CaptureIndexInput(ctx, indexer, session, artifact)
		if err != nil {
			t.Fatalf("CaptureIndexInput: %v", err)
		}
		storedCap, err := indexer.CaptureStoredContent(ctx, session)
		if err != nil {
			t.Fatalf("CaptureStoredContent: %v", err)
		}
		if capturedInput.Hash() != storedCap.InputHash {
			t.Errorf("CaptureIndexInput.Hash() = %q != CaptureStoredContent.InputHash = %q", capturedInput.Hash(), storedCap.InputHash)
		}
	})

	t.Run("provider_root_sidecar_fallback_and_carrier_skip", func(t *testing.T) {
		t.Parallel()
		mfs := testutil.NewMemFS()
		root := "/provider/antigravity"
		transcriptPath := root + "/brain/" + childID.String() + "/.system_generated/logs/transcript.jsonl"
		subagentPath := root + "/brain/" + parentID.String() + "/.system_generated/subagents/" + childID.String() + ".json"
		unknownFirstBody := []byte(
			`{"type":"FUTURE_ANTIGRAVITY_EVENT","step_index":0,"payload":{"k":1}}` + "\n" +
				`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","step_index":1,"model":"gemini-2.5-pro","content":"Assistant text"}` + "\n",
		)
		if err := mfs.WriteFile(transcriptPath, unknownFirstBody, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := mfs.WriteFile(subagentPath, []byte(subagentJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		indexer := ingest.NewAntigravityCLIIndexer(mfs, ingest.WithAntigravityCLIFullContent(true))
		session := ingest.DiscoveredSession{
			SessionID:    childID,
			Harness:      ingest.HarnessAntigravityCLI,
			SourcePath:   ingest.ResolvedPath(transcriptPath),
			SourceFormat: ingest.SourceFormatJSONL,
			ParentUUID:   &parentID,
		}
		capRes, err := indexer.IndexTranscriptBytesForCapture(ctx, session, unknownFirstBody)
		if err != nil {
			t.Fatalf("IndexTranscriptBytesForCapture: %v", err)
		}
		if len(capRes.Entries) != 2 {
			t.Fatalf("capture entry count = %d, want 2", len(capRes.Entries))
		}
		if !ingest.IsRetainedUnknownCarrier(capRes.Entries[0]) {
			t.Fatalf("entry[0] must remain a retained-unknown carrier")
		}
		_, carrierHasRole, err := ingest.DecodeAntigravityCLISubagentRole(capRes.Entries[0])
		if err != nil || carrierHasRole {
			t.Fatalf("carrier entry[0] DecodeAntigravityCLISubagentRole = (%t, %v), want (false, nil)", carrierHasRole, err)
		}
		gotRole, ok, err := ingest.DecodeAntigravityCLISubagentRole(capRes.Entries[1])
		if err != nil || !ok || gotRole != "Wave 2 Reviewer B" {
			t.Fatalf("entry[1] DecodeAntigravityCLISubagentRole = (%q, %t, %v), want role attached cleanly", gotRole, ok, err)
		}
		stripped, err := ingest.StripAntigravityCLIPrivateExtra(capRes.Entries[1])
		if err != nil || stripped == nil {
			t.Fatalf("StripAntigravityCLIPrivateExtra = (%v, %v), want preserved model_id", stripped, err)
		}
		var strippedMap map[string]any
		if err := json.Unmarshal([]byte(*stripped), &strippedMap); err != nil {
			t.Fatal(err)
		}
		if strippedMap["model_id"] != "gemini-2.5-pro" {
			t.Errorf("stripped Extra lost model_id: %v", strippedMap)
		}
		if _, exists := strippedMap[ingest.AntigravityCLISubagentRoleExtraKey]; exists {
			t.Errorf("stripped Extra retained %q: %v", ingest.AntigravityCLISubagentRoleExtraKey, strippedMap)
		}
	})

	t.Run("decode_and_strip_edge_cases", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{`{"subagent_role":null}`, `{"subagent_role":123}`, `{"subagent_role":"   "}`, `{invalid`} {
			raw := bad
			entry := schema.SessionEntry{Harness: schema.HarnessAntigravityCLI, Extra: &raw}
			if _, _, err := ingest.DecodeAntigravityCLISubagentRole(entry); err == nil {
				t.Errorf("DecodeAntigravityCLISubagentRole(%s) succeeded, want error", bad)
			}
			if _, err := ingest.StripAntigravityCLIPrivateExtra(entry); err == nil {
				t.Errorf("StripAntigravityCLIPrivateExtra(%s) succeeded, want error", bad)
			}
		}

		sole := `{"subagent_role":"researcher"}`
		cleaned, err := ingest.StripAntigravityCLIPrivateExtra(schema.SessionEntry{Harness: schema.HarnessAntigravityCLI, Extra: &sole})
		if err != nil || cleaned != nil {
			t.Errorf("StripAntigravityCLIPrivateExtra(sole) = (%v, %v), want (nil, nil)", cleaned, err)
		}

		withoutRole := `{"model_id":"gemini-2.5-pro"}`
		unchanged, err := ingest.StripAntigravityCLIPrivateExtra(schema.SessionEntry{Harness: schema.HarnessAntigravityCLI, Extra: &withoutRole})
		if err != nil || unchanged != &withoutRole {
			t.Errorf("StripAntigravityCLIPrivateExtra(no role) = (%v, %v), want original pointer", unchanged, err)
		}
	})
}

func TestAntigravityCLISubagentSnapshotAndContentBackfill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	outDir := t.TempDir()
	parentID := ingest.SessionID("11111111-1111-4111-8111-111111111111")
	childID := ingest.SessionID("22222222-2222-4222-8222-222222222222")

	parentTranscript := filepath.Join(root, "brain", parentID.String(), ".system_generated", "logs", "transcript_full.jsonl")
	childTranscript := filepath.Join(root, "brain", childID.String(), ".system_generated", "logs", "transcript.jsonl")
	subagentSidecar := filepath.Join(root, "brain", parentID.String(), ".system_generated", "subagents", childID.String()+".json")
	for _, p := range []string{parentTranscript, childTranscript, subagentSidecar} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(parentTranscript, []byte(`{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","step_index":0,"created_at":"2026-01-02T03:04:00Z","content":"Parent root prompt"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	longSystem := strings.Repeat("context ", 100) + "BACKFILL_TAIL"
	rawLongSystem, err := json.Marshal(longSystem)
	if err != nil {
		t.Fatal(err)
	}
	childBody := []byte(
		fmt.Sprintf(`{"type":"SYSTEM_MESSAGE","status":"DONE","step_index":0,"created_at":"2026-01-02T03:04:01Z","content":%s}`, rawLongSystem) + "\n" +
			`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","step_index":1,"created_at":"2026-01-02T03:04:02Z","model":"gemini-2.5-pro","content":"Subagent answer."}` + "\n",
	)
	if err := os.WriteFile(childTranscript, childBody, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subagentSidecar, []byte(fmt.Sprintf(`{"conversationId":%q,"spawnStepIndex":0,"workspaceUris":["file:///synthetic/proj"],"subagentDescriptor":{"role":"Wave 2 Reviewer B","typeName":"self"}}`, childID)), 0o600); err != nil {
		t.Fatal(err)
	}
	summariesConn, err := sqlite.OpenConn(filepath.Join(root, "conversation_summaries.db"), sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, workspace_uris text NOT NULL DEFAULT '[]')`,
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('%s', '["file:///synthetic/proj"]')`, parentID),
	} {
		if execErr := sqlitex.ExecuteTransient(summariesConn, stmt, nil); execErr != nil {
			_ = summariesConn.Close()
			t.Fatal(execErr)
		}
	}
	if err := summariesConn.Close(); err != nil {
		t.Fatal(err)
	}

	fsys := &ingest.OSFileSystem{}
	git := testutil.DefaultGitResolver()
	st := storetest.OpenWith(t)
	defer func() { _ = st.Close() }()

	cfg := ingest.PipelineConfig{
		Sources: map[ingest.Harness]ingest.SourceConfig{
			ingest.HarnessAntigravityCLI: {
				Paths:   []ingest.ResolvedPath{ingest.ResolvedPath(root)},
				Enabled: true,
			},
		},
		OutputDir:   ingest.ResolvedPath(outDir),
		Parallelism: 1,
	}
	pipeline, err := newTestPipeline(
		fsys,
		git,
		ingest.DefaultAdapterRegistry,
		cfg,
		ingest.WithSalt(st.InstallationSalt()),
		ingest.WithStore(st),
		ingest.WithMetricsStore(st),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fsys, ingest.IndexerRegistryOptions{})),
	)
	if err != nil {
		t.Fatal(err)
	}
	res, err := pipeline.Run(ctx)
	if err != nil || res.Summary.Errors != 0 || res.Summary.Indexed != 2 {
		t.Fatalf("initial Pipeline.Run = (%+v, %v), want 2 indexed with 0 errors", res.Summary, err)
	}

	childDir := filepath.Join(outDir, testutil.TestHostSlug, parentID.String(), "subagents", childID.String())
	copiedDebug := filepath.Join(childDir, "debug", childID.String()+".json")
	if _, err := os.Stat(copiedDebug); err != nil {
		t.Fatalf("expected subagent descriptor snapshot at %s: %v", copiedDebug, err)
	}

	// Delete the live provider root so recovery must rely exclusively on peasant-sync.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	// Mark the child capture incomplete while preserving the exact preview projection
	// produced by the managed snapshot + debug sidecar.
	managedTranscript := filepath.Join(childDir, childID.String()+"--transcript.jsonl")
	previewIndexer := ingest.NewAntigravityCLIIndexer(fsys)
	previewEntries, err := previewIndexer.IndexTranscriptBytes(ctx, ingest.DiscoveredSession{
		SessionID:    childID,
		Harness:      ingest.HarnessAntigravityCLI,
		SourcePath:   ingest.ResolvedPath(managedTranscript),
		SourceFormat: ingest.SourceFormatJSONL,
		ParentUUID:   &parentID,
	}, childBody)
	if err != nil {
		t.Fatal(err)
	}
	writes := st.IndexSessionEntryBatch(ctx, []ingest.SessionEntryWrite{{
		SessionID:    childID,
		Result:       indexformat.V1{Entries: previewEntries},
		IndexVersion: 1,
		Mode:         ingest.SessionEntryWriteExplicitRebuild,
	}})
	if len(writes) != 1 || writes[0].Err != nil {
		t.Fatalf("seed incomplete capture write: %+v", writes)
	}

	backfillCfg := ingest.PipelineConfig{
		Sources:     map[ingest.Harness]ingest.SourceConfig{},
		OutputDir:   ingest.ResolvedPath(outDir),
		Parallelism: 1,
		Reindex:     true,
	}
	backfillPipeline, err := newTestPipeline(
		fsys,
		git,
		ingest.DefaultAdapterRegistry,
		backfillCfg,
		ingest.WithSalt(st.InstallationSalt()),
		ingest.WithStore(st),
		ingest.WithMetricsStore(st),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fsys, ingest.IndexerRegistryOptions{})),
	)
	if err != nil {
		t.Fatal(err)
	}
	backfillRes, err := backfillPipeline.Run(ctx)
	if err != nil || backfillRes.Summary.Errors != 0 {
		t.Fatalf("backfill Pipeline.Run = (%+v, %v)", backfillRes.Summary, err)
	}
	capture, found, err := st.GetSessionContentCapture(ctx, childID)
	if err != nil || !found {
		t.Fatalf("GetSessionContentCapture = (%+v, %t, %v)", capture, found, err)
	}
	if capture.Status != ingest.ContentCaptureComplete || capture.SourceAuthority != ingest.ContentSourcePeasantSnapshot {
		t.Errorf("capture = (%q, %q), want (complete, peasant_snapshot)", capture.Status, capture.SourceAuthority)
	}
	page, err := st.ReadSessionEntries(ctx, childID, ingest.SessionEntryReadOptions{Mode: ingest.SessionEntryReadFullContent})
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("ReadSessionEntries = (%+v, %v)", page.Entries, err)
	}
	if page.Entries[0].ContentPreview == nil || *page.Entries[0].ContentPreview != longSystem {
		t.Errorf("backfilled full content missing tail")
	}
	role, ok, err := ingest.DecodeAntigravityCLISubagentRole(page.Entries[0])
	if err != nil || !ok || role != "Wave 2 Reviewer B" {
		t.Errorf("DecodeAntigravityCLISubagentRole after backfill = (%q, %t, %v), want \"Wave 2 Reviewer B\"", role, ok, err)
	}
}
