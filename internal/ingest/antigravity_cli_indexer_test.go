package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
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

//go:embed testdata/antigravity_cli_subagent_role.yaml
var antigravityCLISubagentRoleYAML []byte

type antigravityCLIIndexerCase struct {
	Name                     string   `yaml:"name"`
	FullContent              bool     `yaml:"fullContent"`
	LongPadding              int      `yaml:"longPadding"`
	UTF8BOM                  bool     `yaml:"utf8BOM"`
	UseNilFS                 bool     `yaml:"useNilFS"`
	ContentOmitted           bool     `yaml:"contentOmitted"`
	Oversized                bool     `yaml:"oversized"`
	MaxRecordBytes           int      `yaml:"maxRecordBytes"`
	Transcript               string   `yaml:"transcript"`
	WantEntryCount           int      `yaml:"wantEntryCount"`
	WantCaptureEntries       int      `yaml:"wantCaptureEntries"`
	WantPrefixEntryCount     *int     `yaml:"wantPrefixEntryCount"`
	WantPrefixCaptureEntries *int     `yaml:"wantPrefixCaptureEntries"`
	WantRoles                []string `yaml:"wantRoles"`
	WantTypes                []string `yaml:"wantTypes"`
	WantPrefixRoles          []string `yaml:"wantPrefixRoles"`
	WantPrefixTypes          []string `yaml:"wantPrefixTypes"`
	WantDepths               []int    `yaml:"wantDepths"`
	WantParentIndices        []*int   `yaml:"wantParentIndices"`
	WantToolCallIDs          []string `yaml:"wantToolCallIDs"`
	WantToolKinds            []string `yaml:"wantToolKinds"`
	WantToolInputsContain    []string `yaml:"wantToolInputsContain"`
	WantIsErrors             []bool   `yaml:"wantIsErrors"`
	WantPreviews             []string `yaml:"wantPreviews"`
	WantModelID              string   `yaml:"wantModelID"`
	WantTokensIn             *int     `yaml:"wantTokensIn"`
	WantTokensOut            *int     `yaml:"wantTokensOut"`
	WantCacheRead            *int     `yaml:"wantCacheRead"`
	WantTruncatedLen         int      `yaml:"wantTruncatedLen"`
	WantFullContains         []string `yaml:"wantFullContains"`
	WantMediaCount           int      `yaml:"wantMediaCount"`
	WantTurnsCount           *int     `yaml:"wantTurnsCount"`
	WantConversationTurns    *int     `yaml:"wantConversationTurns"`
	WantIgnoredKinds         []string `yaml:"wantIgnoredKinds"`
	WantRetainedKinds        []string `yaml:"wantRetainedKinds"`
	WantIncompleteCapture    bool     `yaml:"wantIncompleteCapture"`
	WantStrictErr            bool     `yaml:"wantStrictErr"`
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

			if tc.WantPrefixEntryCount != nil || tc.WantPrefixCaptureEntries != nil {
				prefixEntries, prefixErr := indexer.IndexTranscriptPrefixBytes(ctx, session, rawBytes)
				if prefixErr != nil {
					t.Fatalf("IndexTranscriptPrefixBytes: %v", prefixErr)
				}
				if tc.WantPrefixEntryCount != nil && len(prefixEntries) != *tc.WantPrefixEntryCount {
					t.Fatalf("prefix entry count = %d, want %d (entries=%+v)", len(prefixEntries), *tc.WantPrefixEntryCount, prefixEntries)
				}
				assertAntigravityRolesAndTypes(t, "prefix", tc.WantPrefixRoles, tc.WantPrefixTypes, prefixEntries)

				prefixCapture, prefixCapErr := indexer.IndexTranscriptPrefixBytesForCapture(ctx, session, rawBytes)
				if prefixCapErr != nil {
					t.Fatalf("IndexTranscriptPrefixBytesForCapture: %v", prefixCapErr)
				}
				if tc.WantPrefixCaptureEntries != nil && len(prefixCapture.Entries) != *tc.WantPrefixCaptureEntries {
					t.Fatalf("prefix capture entries = %d, want %d", len(prefixCapture.Entries), *tc.WantPrefixCaptureEntries)
				}
			}
		})
	}
}

func assertAntigravityRolesAndTypes(t *testing.T, label string, wantRoles, wantTypes []string, entries []schema.SessionEntry) {
	t.Helper()
	for i, wantRole := range wantRoles {
		if string(entries[i].Role) != wantRole {
			t.Errorf("%s entry[%d].Role = %q, want %q", label, i, entries[i].Role, wantRole)
		}
	}
	for i, wantType := range wantTypes {
		if string(entries[i].EntryType) != wantType {
			t.Errorf("%s entry[%d].EntryType = %q, want %q", label, i, entries[i].EntryType, wantType)
		}
	}
}

func assertAntigravityEntryShapes(t *testing.T, tc antigravityCLIIndexerCase, entries []schema.SessionEntry) {
	t.Helper()
	assertAntigravityRolesAndTypes(t, "eof", tc.WantRoles, tc.WantTypes, entries)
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

type antigravityCLISubagentLookupCase struct {
	Name                 string `yaml:"name"`
	UseManagedSourcePath bool   `yaml:"useManagedSourcePath"`
	UseCaptureEntries    bool   `yaml:"useCaptureEntries"`
	DebugJSON            string `yaml:"debugJSON"`
	LiveJSON             string `yaml:"liveJSON"`
	MutatedDebugJSON     string `yaml:"mutatedDebugJSON"`
	Transcript           string `yaml:"transcript"`
	WantEntryCount       int    `yaml:"wantEntryCount"`
	WantRoleEntryIndex   int    `yaml:"wantRoleEntryIndex"`
	WantRole             string `yaml:"wantRole"`
	WantAssistantModelID string `yaml:"wantAssistantModelID"`
}

type antigravityCLISubagentDecodeCase struct {
	Name            string         `yaml:"name"`
	Harness         schema.Harness `yaml:"harness"`
	EntryKind       string         `yaml:"entryKind"`
	ExtraPresent    bool           `yaml:"extraPresent"`
	Extra           string         `yaml:"extra"`
	WantErr         bool           `yaml:"wantErr"`
	WantPresent     bool           `yaml:"wantPresent"`
	WantRole        string         `yaml:"wantRole"`
	WantStripNil    bool           `yaml:"wantStripNil"`
	WantStripJSON   string         `yaml:"wantStripJSON"`
	WantSamePointer bool           `yaml:"wantSamePointer"`
}

func loadAntigravityCLISubagentRoleDoc(t *testing.T) ([]antigravityCLISubagentLookupCase, []antigravityCLISubagentDecodeCase) {
	t.Helper()
	var doc struct {
		RequiredLookupNames []string                           `yaml:"requiredLookupNames"`
		LookupCases         []antigravityCLISubagentLookupCase `yaml:"lookupCases"`
		RequiredDecodeNames []string                           `yaml:"requiredDecodeNames"`
		DecodeCases         []antigravityCLISubagentDecodeCase `yaml:"decodeCases"`
	}
	if err := testutil.DecodeFixtureYAML(antigravityCLISubagentRoleYAML, &doc); err != nil {
		t.Fatalf("decode antigravity_cli_subagent_role.yaml: %v", err)
	}
	seenLookup := make(map[string]bool, len(doc.LookupCases))
	for _, tc := range doc.LookupCases {
		if tc.Name == "" || seenLookup[tc.Name] {
			t.Fatalf("missing or duplicate lookup case %q", tc.Name)
		}
		seenLookup[tc.Name] = true
	}
	if err := testutil.RequireFixtureNames("antigravity_cli_subagent_role.yaml", "lookupCase", doc.RequiredLookupNames, seenLookup); err != nil {
		t.Fatal(err)
	}
	seenDecode := make(map[string]bool, len(doc.DecodeCases))
	for _, tc := range doc.DecodeCases {
		if tc.Name == "" || seenDecode[tc.Name] {
			t.Fatalf("missing or duplicate decode case %q", tc.Name)
		}
		seenDecode[tc.Name] = true
	}
	if err := testutil.RequireFixtureNames("antigravity_cli_subagent_role.yaml", "decodeCase", doc.RequiredDecodeNames, seenDecode); err != nil {
		t.Fatal(err)
	}
	return doc.LookupCases, doc.DecodeCases
}

func TestAntigravityCLISubagentRoleHelpers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	parentID := ingest.SessionID("11111111-1111-4111-8111-111111111111")
	childID := ingest.SessionID("22222222-2222-4222-8222-222222222222")
	lookupCases, decodeCases := loadAntigravityCLISubagentRoleDoc(t)

	for _, tc := range lookupCases {
		t.Run("lookup_"+tc.Name, func(t *testing.T) {
			t.Parallel()
			mfs := testutil.NewMemFS()
			root := "/provider/antigravity"
			liveTranscript := root + "/brain/" + childID.String() + "/.system_generated/logs/transcript.jsonl"
			liveSubagent := root + "/brain/" + parentID.String() + "/.system_generated/subagents/" + childID.String() + ".json"
			sourcePath := liveTranscript
			debugPath := ""
			if tc.UseManagedSourcePath {
				sessionDir := "/managed/host/" + parentID.String() + "/subagents/" + childID.String()
				sourcePath = sessionDir + "/" + childID.String() + "--transcript.jsonl"
				debugPath = sessionDir + "/debug/" + childID.String() + ".json"
			}
			transcriptBody := []byte(tc.Transcript)
			if err := mfs.WriteFile(sourcePath, transcriptBody, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.DebugJSON != "" && debugPath != "" {
				if err := mfs.WriteFile(debugPath, []byte(tc.DebugJSON), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.LiveJSON != "" {
				if err := mfs.WriteFile(liveSubagent, []byte(tc.LiveJSON), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			indexer := ingest.NewAntigravityCLIIndexer(mfs, ingest.WithAntigravityCLIFullContent(true))
			session := ingest.DiscoveredSession{
				SessionID:    childID,
				Harness:      ingest.HarnessAntigravityCLI,
				SourcePath:   ingest.ResolvedPath(sourcePath),
				OriginalRoot: ingest.ResolvedPath(root),
				SourceFormat: ingest.SourceFormatJSONL,
				ParentUUID:   &parentID,
			}
			entries, err := indexer.IndexTranscriptBytes(ctx, session, transcriptBody)
			if err != nil {
				t.Fatalf("IndexTranscriptBytes: %v", err)
			}

			meta := ingest.NewUnifiedMetadata()
			meta.SessionID = childID
			meta.ModelHarness = ingest.HarnessAntigravityCLI
			meta.ParentUUID = &parentID
			meta.HostSlug = testutil.TestHostSlug
			meta.Project.Hash = testutil.TestProjectHash
			meta.Source = ingest.SourceInfo{FilePath: liveTranscript, Format: ingest.SourceFormatJSONL}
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

			checkedEntries := entries
			if tc.UseCaptureEntries {
				checkedEntries = storedCap.Entries
			}
			if len(checkedEntries) != tc.WantEntryCount {
				t.Fatalf("entry count = %d, want %d", len(checkedEntries), tc.WantEntryCount)
			}
			for i := range checkedEntries {
				role, ok, decErr := ingest.DecodeAntigravityCLISubagentRole(checkedEntries[i])
				if decErr != nil {
					t.Fatalf("DecodeAntigravityCLISubagentRole(entry[%d]): %v", i, decErr)
				}
				if i == tc.WantRoleEntryIndex {
					if !ok || role != tc.WantRole {
						t.Fatalf("entry[%d] subagent_role = (%q, %t), want (%q, true)", i, role, ok, tc.WantRole)
					}
				} else if ok {
					t.Fatalf("entry[%d] unexpectedly carried subagent_role = %q", i, role)
				}
			}
			if tc.WantAssistantModelID != "" {
				stripped, stripErr := ingest.StripAntigravityCLIPrivateExtra(checkedEntries[tc.WantEntryCount-1])
				if stripErr != nil || stripped == nil {
					t.Fatalf("StripAntigravityCLIPrivateExtra = (%v, %v), want preserved model_id", stripped, stripErr)
				}
				var decoded map[string]any
				if err := json.Unmarshal([]byte(*stripped), &decoded); err != nil {
					t.Fatal(err)
				}
				if decoded["model_id"] != tc.WantAssistantModelID {
					t.Errorf("stripped Extra model_id = %v, want %q", decoded["model_id"], tc.WantAssistantModelID)
				}
				if _, leaked := decoded[ingest.AntigravityCLISubagentRoleExtraKey]; leaked {
					t.Errorf("stripped Extra retained %q: %v", ingest.AntigravityCLISubagentRoleExtraKey, decoded)
				}
			}
			if tc.MutatedDebugJSON != "" && debugPath != "" {
				if err := mfs.WriteFile(debugPath, []byte(tc.MutatedDebugJSON), 0o600); err != nil {
					t.Fatal(err)
				}
				mutInput, err := ingest.CaptureIndexInput(ctx, indexer, session, artifact)
				if err != nil {
					t.Fatalf("mutated CaptureIndexInput: %v", err)
				}
				mutStored, err := indexer.CaptureStoredContent(ctx, session)
				if err != nil {
					t.Fatalf("mutated CaptureStoredContent: %v", err)
				}
				if mutInput.Hash() == capturedInput.Hash() {
					t.Errorf("InputHash did not change after editing debug/<child>.json role: %q", mutInput.Hash())
				}
				if mutInput.Hash() != mutStored.InputHash {
					t.Errorf("mutated CaptureIndexInput.Hash() = %q != CaptureStoredContent.InputHash = %q", mutInput.Hash(), mutStored.InputHash)
				}
			}
		})
	}

	for _, tc := range decodeCases {
		t.Run("decode_"+tc.Name, func(t *testing.T) {
			t.Parallel()
			entry := schema.SessionEntry{
				SessionID: schema.SessionID(childID),
				Harness:   tc.Harness,
				Role:      schema.RoleSystem,
				EntryType: schema.EntryTypeSystem,
			}
			var rawPtr *string
			if tc.ExtraPresent {
				raw := strings.ReplaceAll(tc.Extra, "{{RAW_0XFF}}", string([]byte{0xff}))
				rawPtr = &raw
				entry.Extra = rawPtr
			}
			switch tc.EntryKind {
			case "carrier":
				if !ingest.IsRetainedUnknownCarrier(entry) {
					t.Fatalf("fixture %s must satisfy IsRetainedUnknownCarrier", tc.Name)
				}
			case "omission":
				entry.Role = schema.RoleTool
				entry.EntryType = schema.EntryTypeToolResult
				if _, ok := ingest.OmittedRecordOf(entry); !ok {
					t.Fatalf("fixture %s must satisfy OmittedRecordOf", tc.Name)
				}
			}

			role, present, decErr := ingest.DecodeAntigravityCLISubagentRole(entry)
			cleaned, stripErr := ingest.StripAntigravityCLIPrivateExtra(entry)
			if tc.WantErr {
				if decErr == nil {
					t.Errorf("DecodeAntigravityCLISubagentRole(%q) succeeded, want fail-closed error", *rawPtr)
				}
				if stripErr == nil {
					t.Errorf("StripAntigravityCLIPrivateExtra(%q) succeeded, want fail-closed error", *rawPtr)
				}
				return
			}
			if decErr != nil {
				t.Fatalf("DecodeAntigravityCLISubagentRole unexpected err: %v", decErr)
			}
			if stripErr != nil {
				t.Fatalf("StripAntigravityCLIPrivateExtra unexpected err: %v", stripErr)
			}
			if present != tc.WantPresent || role != tc.WantRole {
				t.Errorf("DecodeAntigravityCLISubagentRole = (%q, %t), want (%q, %t)", role, present, tc.WantRole, tc.WantPresent)
			}
			if tc.WantStripNil && cleaned != nil {
				t.Errorf("StripAntigravityCLIPrivateExtra = %q, want nil", *cleaned)
			}
			if tc.WantSamePointer && cleaned != entry.Extra {
				t.Errorf("StripAntigravityCLIPrivateExtra = %v, want original Extra pointer %v", cleaned, entry.Extra)
			}
			if tc.WantStripJSON != "" {
				if cleaned == nil {
					t.Fatalf("StripAntigravityCLIPrivateExtra = nil, want %s", tc.WantStripJSON)
				}
				var gotMap, wantMap map[string]any
				if err := json.Unmarshal([]byte(*cleaned), &gotMap); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(tc.WantStripJSON), &wantMap); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(gotMap, wantMap) {
					t.Errorf("stripped Extra = %v, want %v", gotMap, wantMap)
				}
			}
		})
	}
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
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","step_index":1,"created_at":"2026-01-02T03:04:02Z","content":"Fallback user task"}` + "\n" +
			`{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","step_index":2,"created_at":"2026-01-02T03:04:03Z","model":"gemini-2.5-pro","content":"Subagent answer."}` + "\n",
	)
	if err := os.WriteFile(childTranscript, childBody, 0o600); err != nil {
		t.Fatal(err)
	}
	sidecarJSON := func(role string) []byte {
		return []byte(fmt.Sprintf(`{"conversationId":%q,"spawnStepIndex":0,"workspaceUris":["file:///synthetic/proj"],"subagentDescriptor":{"role":%q,"typeName":"self"}}`, childID, role))
	}
	if err := os.WriteFile(subagentSidecar, sidecarJSON("Wave 2 Reviewer B"), 0o600); err != nil {
		t.Fatal(err)
	}
	summariesConn, err := sqlite.OpenConn(filepath.Join(root, "conversation_summaries.db"), sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE conversation_summaries (conversation_id text PRIMARY KEY, workspace_uris text NOT NULL DEFAULT '[]', parent_conversation_id text NOT NULL DEFAULT '')`,
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('%s', '["file:///synthetic/proj"]', '')`, parentID),
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('%s', '["file:///synthetic/proj"]', '%s')`, childID, parentID),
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

	runHarvest := func(reindex, force bool) *ingest.PipelineResult {
		cfg := ingest.PipelineConfig{
			Sources:     map[ingest.Harness]ingest.SourceConfig{},
			OutputDir:   ingest.ResolvedPath(outDir),
			Parallelism: 1,
			Reindex:     reindex,
			Force:       force,
		}
		if !reindex {
			cfg.Sources[ingest.HarnessAntigravityCLI] = ingest.SourceConfig{
				Paths:   []ingest.ResolvedPath{ingest.ResolvedPath(root)},
				Enabled: true,
			}
		}
		pl, err := newTestPipeline(
			fsys,
			git,
			ingest.DefaultAdapterRegistry,
			cfg,
			ingest.WithSalt(st.InstallationSalt()),
			ingest.WithStore(st),
			ingest.WithMetricsStore(st),
			ingest.WithAnalyzer(metrics.NewEngine(st)),
			ingest.WithIndexers(ingest.NewIndexerRegistry(fsys, ingest.IndexerRegistryOptions{})),
		)
		if err != nil {
			t.Fatal(err)
		}
		res, err := pl.Run(ctx)
		if err != nil || res.Summary.Errors != 0 {
			t.Fatalf("Pipeline.Run(reindex=%t, force=%t) = (%+v, %v)", reindex, force, res.Summary, err)
		}
		return res
	}
	assertChildTitle := func(want string) {
		t.Helper()
		m, mErr := st.GetMetrics(ctx, childID)
		if mErr != nil || m == nil {
			t.Fatalf("GetMetrics(child) = (%+v, %v)", m, mErr)
		}
		if m.TitleGenerated == nil || *m.TitleGenerated != want {
			t.Fatalf("child TitleGenerated = %v, want %q", m.TitleGenerated, want)
		}
	}

	if res := runHarvest(false, false); res.Summary.Indexed != 2 {
		t.Fatalf("initial Indexed = %d, want 2", res.Summary.Indexed)
	}
	assertChildTitle("Wave 2 Reviewer B")

	childDir := filepath.Join(outDir, testutil.TestHostSlug, parentID.String(), "subagents", childID.String())
	copiedDebug := filepath.Join(childDir, "debug", childID.String()+".json")
	if _, err := os.Stat(copiedDebug); err != nil {
		t.Fatalf("expected subagent descriptor snapshot at %s: %v", copiedDebug, err)
	}

	// Incremental sidecar role edit with untouched transcript JSONL must re-capture,
	// update debug/<child>.json, invalidate indexed_input_hash, and recompute title.
	if err := os.WriteFile(subagentSidecar, sidecarJSON("Wave 2 Updated Role"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(subagentSidecar, future, future); err != nil {
		t.Fatal(err)
	}
	runHarvest(false, false)
	assertChildTitle("Wave 2 Updated Role")
	pageAfterEdit, err := st.ReadSessionEntries(ctx, childID, ingest.SessionEntryReadOptions{Mode: ingest.SessionEntryReadFullContent})
	if err != nil || len(pageAfterEdit.Entries) != 3 {
		t.Fatalf("ReadSessionEntries after sidecar edit = (%+v, %v)", pageAfterEdit.Entries, err)
	}
	if role, ok, err := ingest.DecodeAntigravityCLISubagentRole(pageAfterEdit.Entries[0]); err != nil || !ok || role != "Wave 2 Updated Role" {
		t.Errorf("DecodeAntigravityCLISubagentRole after sidecar edit = (%q, %t, %v), want \"Wave 2 Updated Role\"", role, ok, err)
	}

	// Clearing role (keeping transcript untouched) must fall back to child USER_INPUT prose.
	if err := os.WriteFile(subagentSidecar, sidecarJSON(""), 0o600); err != nil {
		t.Fatal(err)
	}
	future2 := future.Add(5 * time.Second)
	if err := os.Chtimes(subagentSidecar, future2, future2); err != nil {
		t.Fatal(err)
	}
	runHarvest(false, false)
	assertChildTitle("Fallback user task")

	// Deleting sidecar while DB still links parent must prune copiedDebug and keep fallback title.
	if err := os.Remove(subagentSidecar); err != nil {
		t.Fatal(err)
	}
	runHarvest(false, false)
	if _, statErr := os.Stat(copiedDebug); !os.IsNotExist(statErr) {
		t.Errorf("expected stale snapshot %s pruned after sidecar removal, got err=%v", copiedDebug, statErr)
	}
	assertChildTitle("Fallback user task")

	// Restore Wave 2 Reviewer B before testing live-store deletion + snapshot backfill/reindex.
	if err := os.WriteFile(subagentSidecar, sidecarJSON("Wave 2 Reviewer B"), 0o600); err != nil {
		t.Fatal(err)
	}
	future3 := future2.Add(5 * time.Second)
	if err := os.Chtimes(subagentSidecar, future3, future3); err != nil {
		t.Fatal(err)
	}
	runHarvest(false, false)
	assertChildTitle("Wave 2 Reviewer B")

	// Delete the live provider root so recovery must rely exclusively on peasant-sync.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	// Mark the child capture incomplete while preserving the preview projection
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

	runHarvest(true, false)
	capture, found, err := st.GetSessionContentCapture(ctx, childID)
	if err != nil || !found {
		t.Fatalf("GetSessionContentCapture = (%+v, %t, %v)", capture, found, err)
	}
	if capture.Status != ingest.ContentCaptureComplete || capture.SourceAuthority != ingest.ContentSourcePeasantSnapshot {
		t.Errorf("capture = (%q, %q), want (complete, peasant_snapshot)", capture.Status, capture.SourceAuthority)
	}
	page, err := st.ReadSessionEntries(ctx, childID, ingest.SessionEntryReadOptions{Mode: ingest.SessionEntryReadFullContent})
	if err != nil || len(page.Entries) != 3 {
		t.Fatalf("ReadSessionEntries = (%+v, %v)", page.Entries, err)
	}
	if page.Entries[0].ContentPreview == nil || *page.Entries[0].ContentPreview != longSystem {
		t.Errorf("backfilled full content missing tail")
	}
	role, ok, err := ingest.DecodeAntigravityCLISubagentRole(page.Entries[0])
	if err != nil || !ok || role != "Wave 2 Reviewer B" {
		t.Errorf("DecodeAntigravityCLISubagentRole after backfill = (%q, %t, %v), want \"Wave 2 Reviewer B\"", role, ok, err)
	}
	assertChildTitle("Wave 2 Reviewer B")

	// Forced snapshot re-index (with live root still deleted) must pick up changes
	// from {sessionDir}/debug/<child>.json alone and update entries + metrics.title.
	if err := os.WriteFile(copiedDebug, sidecarJSON("Snapshot Only Role"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHarvest(true, true)
	reindexedPage, err := st.ReadSessionEntries(ctx, childID, ingest.SessionEntryReadOptions{Mode: ingest.SessionEntryReadFullContent})
	if err != nil || len(reindexedPage.Entries) != 3 {
		t.Fatalf("ReadSessionEntries after forced reindex = (%+v, %v)", reindexedPage.Entries, err)
	}
	reRole, reOK, reErr := ingest.DecodeAntigravityCLISubagentRole(reindexedPage.Entries[0])
	if reErr != nil || !reOK || reRole != "Snapshot Only Role" {
		t.Errorf("DecodeAntigravityCLISubagentRole after forced reindex = (%q, %t, %v), want \"Snapshot Only Role\"", reRole, reOK, reErr)
	}
	assertChildTitle("Snapshot Only Role")
}
