package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/antigravity_cli_indexer.yaml
var antigravityCLIIndexerYAML []byte

//go:embed testdata/antigravity_cli_indexer.manifest.yaml
var antigravityCLIIndexerManifestYAML []byte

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
