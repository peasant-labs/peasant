package ingest_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/ingest/testfixture"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/opencode_session_parts.yaml
var openCodeSessionPartsYAML []byte

// openCodeSessionPartsCaseKind names which test drives a fixture case.
type openCodeSessionPartsCaseKind string

const (
	openCodeSessionPartsCaseRead       openCodeSessionPartsCaseKind = "read"
	openCodeSessionPartsCaseProjection openCodeSessionPartsCaseKind = "projection"
	openCodeSessionPartsCaseRawDrop    openCodeSessionPartsCaseKind = "raw_drop"
)

type openCodeSessionPartsCase struct {
	Name                    string                       `yaml:"name"`
	Kind                    openCodeSessionPartsCaseKind `yaml:"kind"`
	SourceFixture           string                       `yaml:"source_fixture"`
	SessionID               string                       `yaml:"session_id"`
	SplitMessageID          string                       `yaml:"split_message_id"`
	LegacyMessageID         string                       `yaml:"legacy_message_id"`
	ExpectedPartOrdinals    []int64                      `yaml:"expected_part_ordinals"`
	ExpectedPartTypes       []string                     `yaml:"expected_part_types"`
	ExpectedThinking        string                       `yaml:"expected_thinking"`
	ExpectedSplitText       string                       `yaml:"expected_split_text"`
	ExpectedToolName        string                       `yaml:"expected_tool_name"`
	ExpectedToolArguments   string                       `yaml:"expected_tool_arguments"`
	ExpectedToolResult      string                       `yaml:"expected_tool_result"`
	ExpectedInlineText      string                       `yaml:"expected_inline_text"`
	ExpectContentOmitted    bool                         `yaml:"expect_content_omitted"`
	MutatePartOrdinal       int64                        `yaml:"mutate_part_ordinal"`
	ExpectedOmittedWarnings []string                     `yaml:"expected_omitted_warnings"`
	ExpectedDroppedParts    []struct {
		Ordinal int64  `yaml:"ordinal"`
		Type    string `yaml:"type"`
		Code    string `yaml:"code"`
		Reason  string `yaml:"reason"`
	} `yaml:"expected_dropped_parts"`
}

type openCodeSessionPartsDocument struct {
	RequiredCases []string                   `yaml:"required_cases"`
	Cases         []openCodeSessionPartsCase `yaml:"cases"`
}

func loadOpenCodeSessionPartsDocument(t testing.TB, data []byte) openCodeSessionPartsDocument {
	t.Helper()
	var document openCodeSessionPartsDocument
	if err := testutil.DecodeFixtureYAML(data, &document); err != nil {
		t.Fatalf("decode OpenCode session parts fixture: %v", err)
	}
	if len(document.RequiredCases) == 0 {
		t.Fatal("OpenCode session parts fixture declares no required cases")
	}
	names := make(map[string]struct{}, len(document.Cases))
	for _, testCase := range document.Cases {
		missingName := testCase.Name == ""
		missingSource := testCase.SourceFixture == ""
		missingSession := testCase.SessionID == ""
		missingSplit := testCase.SplitMessageID == ""
		if missingName || missingSource || missingSession || missingSplit {
			t.Fatalf("OpenCode session parts fixture has an incomplete case: %+v", testCase)
		}
		switch testCase.Kind {
		case openCodeSessionPartsCaseRead, openCodeSessionPartsCaseProjection, openCodeSessionPartsCaseRawDrop:
		default:
			t.Fatalf("OpenCode session parts case %q names unknown kind %q", testCase.Name, testCase.Kind)
		}
		if len(testCase.ExpectedPartOrdinals) != len(testCase.ExpectedPartTypes) {
			t.Fatalf("case %q declares %d part ordinals but %d part types", testCase.Name, len(testCase.ExpectedPartOrdinals), len(testCase.ExpectedPartTypes))
		}
		if testCase.Kind == openCodeSessionPartsCaseRawDrop && len(testCase.ExpectedDroppedParts) == 0 {
			t.Fatalf("raw-drop case %q declares no expected dropped parts", testCase.Name)
		}
		if testCase.Kind == openCodeSessionPartsCaseProjection && testCase.MutatePartOrdinal < 0 {
			t.Fatalf("projection case %q declares no part to mutate", testCase.Name)
		}
		if _, duplicate := names[testCase.Name]; duplicate {
			t.Fatalf("OpenCode session parts fixture has a duplicate case name %q", testCase.Name)
		}
		names[testCase.Name] = struct{}{}
	}
	for _, name := range document.RequiredCases {
		if _, ok := names[name]; !ok {
			t.Fatalf("OpenCode session parts fixture is missing required case %q", name)
		}
	}
	return document
}

func openCodeOmissionCode(t testing.TB, name string) ingest.OpenCodeGraphDiagnosticCode {
	t.Helper()
	switch name {
	case "unknown_part_type":
		return ingest.OpenCodeUnknownPartType
	case "malformed_part_row":
		return ingest.OpenCodeMalformedPartRow
	default:
		t.Fatalf("fixture names unknown omission code %q", name)
		return ""
	}
}

// openCodeSessionPartsProjection is the subset of the managed current
// projection this regression inspects: the omission flag and each message's
// ordered parts.
type openCodeSessionPartsProjection struct {
	ContentOmitted bool `json:"content_omitted"`
	Messages       []struct {
		ID    string `json:"id"`
		Parts []struct {
			Data json.RawMessage `json:"data"`
		} `json:"parts"`
	} `json:"messages"`
}

const (
	openCodeSessionPartsText      = "text"
	openCodeSessionPartsReasoning = "reasoning"
	openCodeSessionPartsTool      = "tool"
)

// TestOpenCodeCurrentSessionPartsAreReadAndBounded proves the source reader
// attaches split session_part rows to the assistant message they belong to, in
// ordinal order, while leaving a legacy inline row untouched. It also proves
// the part payloads are included in the paged read's byte accounting and the
// change marker, so a preview bounds and detects a split session correctly.
func TestOpenCodeCurrentSessionPartsAreReadAndBounded(t *testing.T) {
	document := loadOpenCodeSessionPartsDocument(t, openCodeSessionPartsYAML)
	for _, testCase := range openCodeSessionPartsCasesOfKind(document.Cases, openCodeSessionPartsCaseRead) {
		t.Run(testCase.Name, func(t *testing.T) {
			materialized := testfixture.MaterializeByName(t, testCase.SourceFixture)
			before := testfixture.SnapshotSource(t, materialized)
			source := openSyntheticSource(t, materialized, ingest.DefaultOpenCodeSQLiteSourceOptions())
			defer closeSyntheticSource(t, source)

			var rows []ingest.OpenCodeCurrentMessageRow
			var cursor *ingest.OpenCodeCurrentCursor
			for {
				page, err := source.CurrentMessages(t.Context(), ingest.OpenCodeCurrentPageRequest{
					SessionID: mustCurrentSessionID(t, testCase.SessionID),
					PageSize:  mustCurrentPageSize(t, 2),
					After:     cursor,
				})
				if err != nil {
					t.Fatalf("read current session parts page: %v", err)
				}
				if len(page.DroppedParts) != 0 {
					t.Fatalf("read current session parts page dropped %d part rows, want none", len(page.DroppedParts))
				}
				rows = append(rows, page.Messages...)
				if page.Next == nil {
					break
				}
				cursor = page.Next
			}
			if len(rows) != 3 {
				t.Fatalf("current session read %d messages, want the user row, the split assistant, and the legacy inline assistant", len(rows))
			}
			split := currentRowByID(t, rows, testCase.SplitMessageID)
			assertCurrentPartOrder(t, split, testCase.ExpectedPartOrdinals, testCase.ExpectedPartTypes)
			for _, part := range split.Parts {
				switch part.Type.String() {
				case openCodeSessionPartsReasoning:
					if !strings.Contains(part.Data, testCase.ExpectedThinking) {
						t.Errorf("split reasoning part data %q does not carry %q", part.Data, testCase.ExpectedThinking)
					}
				case openCodeSessionPartsText:
					if !strings.Contains(part.Data, testCase.ExpectedSplitText) {
						t.Errorf("split text part data %q does not carry %q", part.Data, testCase.ExpectedSplitText)
					}
				case openCodeSessionPartsTool:
					if !strings.Contains(part.Data, testCase.ExpectedToolResult) {
						t.Errorf("split tool part data %q does not carry %q", part.Data, testCase.ExpectedToolResult)
					}
				}
			}
			if got := currentRowByID(t, rows, testCase.LegacyMessageID); len(got.Parts) != 0 {
				t.Fatalf("legacy inline message carries %d split parts, want none", len(got.Parts))
			}

			var wantBytes int64
			var wantParts int64
			for _, row := range rows {
				wantBytes += int64(len(row.Data))
				for _, part := range row.Parts {
					wantBytes += int64(len(part.Data))
					wantParts++
				}
			}
			probed, err := source.CurrentSessionPayloadSize(t.Context(), mustCurrentSessionID(t, testCase.SessionID))
			if err != nil {
				t.Fatalf("probe current session payload size: %v", err)
			}
			if probed.Rows != int64(len(rows)) || probed.Bytes != wantBytes {
				t.Errorf("payload probe = %d rows / %d bytes, want %d message rows / %d bytes including split parts", probed.Rows, probed.Bytes, len(rows), wantBytes)
			}

			lengths, err := source.(ingest.OpenCodeCurrentRowLengthSource).CurrentMessageLengths(t.Context(), ingest.OpenCodeCurrentPageRequest{
				SessionID: mustCurrentSessionID(t, testCase.SessionID),
				PageSize:  mustCurrentPageSize(t, ingest.MaxOpenCodeCurrentPageSize),
			})
			if err != nil {
				t.Fatalf("probe current message lengths: %v", err)
			}
			for _, row := range rows {
				want := int64(len(row.Data))
				for _, part := range row.Parts {
					want += int64(len(part.Data))
				}
				got := int64(-1)
				for _, length := range lengths {
					if length.Seq == row.Seq {
						got = length.Bytes
						break
					}
				}
				if got != want {
					t.Errorf("length probe for message %q = %d, want %d including its split parts", row.ID.String(), got, want)
				}
			}

			through := rows[len(rows)-1].Seq
			marker, err := source.(ingest.OpenCodeCurrentChangeMarkerSource).CurrentMessagesMarker(t.Context(), mustCurrentSessionID(t, testCase.SessionID), through)
			if err != nil {
				t.Fatalf("read current session change marker: %v", err)
			}
			wantUpdated := int64(0)
			for _, row := range rows {
				if row.TimeUpdated > wantUpdated {
					wantUpdated = row.TimeUpdated
				}
				for _, part := range row.Parts {
					if part.TimeUpdated > wantUpdated {
						wantUpdated = part.TimeUpdated
					}
				}
			}
			if marker.Rows != int64(len(rows))+wantParts {
				t.Errorf("change marker rows = %d, want %d message rows plus %d split parts", marker.Rows, len(rows), wantParts)
			}
			if marker.Bytes != wantBytes {
				t.Errorf("change marker bytes = %d, want %d including split parts", marker.Bytes, wantBytes)
			}
			if marker.MaxUpdated != wantUpdated {
				t.Errorf("change marker max updated = %d, want the newest message or split-part time %d", marker.MaxUpdated, wantUpdated)
			}

			freshness, err := source.CurrentFreshnessBySession(t.Context())
			if err != nil {
				t.Fatalf("read current freshness by session: %v", err)
			}
			if got := freshness[testCase.SessionID]; got.UnixMilli() != wantUpdated {
				t.Errorf("freshness for %q = %d, want the newest split-part time %d", testCase.SessionID, got.UnixMilli(), wantUpdated)
			}

			testfixture.AssertUnchanged(t, materialized, before)
		})
	}
}

// openCodeSessionPartsCasesOfKind selects the named test's cases from the one
// fixture list, so each test drives an explicit case set instead of skipping
// rows inside a shared loop.
func openCodeSessionPartsCasesOfKind(cases []openCodeSessionPartsCase, kind openCodeSessionPartsCaseKind) []openCodeSessionPartsCase {
	selected := make([]openCodeSessionPartsCase, 0, len(cases))
	for _, testCase := range cases {
		if testCase.Kind == kind {
			selected = append(selected, testCase)
		}
	}
	return selected
}

// TestOpenCodeCurrentSessionPartDropsAreTyped proves the source read refuses
// every malformed session_part row with its typed code and reason, fills a
// missing data.type from the authoritative column, and never attaches a
// dropped row to its message.
func TestOpenCodeCurrentSessionPartDropsAreTyped(t *testing.T) {
	document := loadOpenCodeSessionPartsDocument(t, openCodeSessionPartsYAML)
	for _, testCase := range openCodeSessionPartsCasesOfKind(document.Cases, openCodeSessionPartsCaseRawDrop) {
		t.Run(testCase.Name, func(t *testing.T) {
			materialized := testfixture.MaterializeByName(t, testCase.SourceFixture)
			before := testfixture.SnapshotSource(t, materialized)
			source := openSyntheticSource(t, materialized, ingest.DefaultOpenCodeSQLiteSourceOptions())
			defer closeSyntheticSource(t, source)

			var rows []ingest.OpenCodeCurrentMessageRow
			var drops []ingest.OpenCodeCurrentPartDrop
			var cursor *ingest.OpenCodeCurrentCursor
			for {
				page, err := source.CurrentMessages(t.Context(), ingest.OpenCodeCurrentPageRequest{
					SessionID: mustCurrentSessionID(t, testCase.SessionID),
					PageSize:  mustCurrentPageSize(t, 10),
					After:     cursor,
				})
				if err != nil {
					t.Fatalf("read malformed session parts page: %v", err)
				}
				rows = append(rows, page.Messages...)
				drops = append(drops, page.DroppedParts...)
				if page.Next == nil {
					break
				}
				cursor = page.Next
			}
			if len(drops) != len(testCase.ExpectedDroppedParts) {
				t.Fatalf("source reported %d dropped parts, want %d: %+v", len(drops), len(testCase.ExpectedDroppedParts), drops)
			}
			byOrdinal := make(map[int64]ingest.OpenCodeCurrentPartDrop, len(drops))
			for _, drop := range drops {
				byOrdinal[drop.Ordinal] = drop
			}
			for _, expected := range testCase.ExpectedDroppedParts {
				drop, present := byOrdinal[expected.Ordinal]
				if !present {
					t.Errorf("no drop named for ordinal %d", expected.Ordinal)
					continue
				}
				if drop.MessageID.String() != testCase.SplitMessageID {
					t.Errorf("drop ordinal %d names message %q, want %q", expected.Ordinal, drop.MessageID.String(), testCase.SplitMessageID)
				}
				if got := drop.Code; got != openCodeOmissionCode(t, expected.Code) {
					t.Errorf("drop ordinal %d code = %q, want %q", expected.Ordinal, got, openCodeOmissionCode(t, expected.Code))
				}
				if got := drop.Reason.String(); got != expected.Reason {
					t.Errorf("drop ordinal %d reason = %q, want %q", expected.Ordinal, got, expected.Reason)
				}
				if drop.Type != expected.Type {
					t.Errorf("drop ordinal %d type = %q, want %q", expected.Ordinal, drop.Type, expected.Type)
				}
				if !drop.Reason.IsValid() {
					t.Errorf("drop ordinal %d reason %q is outside the typed closed set", expected.Ordinal, drop.Reason.String())
				}
			}
			split := currentRowByID(t, rows, testCase.SplitMessageID)
			assertCurrentPartOrder(t, split, testCase.ExpectedPartOrdinals, testCase.ExpectedPartTypes)
			for _, part := range split.Parts {
				var header struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if err := json.Unmarshal([]byte(part.Data), &header); err != nil {
					t.Fatalf("decode attached part %q: %v", part.Data, err)
				}
				if header.Type != part.Type.String() {
					t.Errorf("attached part type %q disagrees with data.type %q", part.Type.String(), header.Type)
				}
				if part.Type.String() == openCodeSessionPartsText && !strings.Contains(header.Text, testCase.ExpectedSplitText) {
					t.Errorf("attached text part %q does not carry %q", header.Text, testCase.ExpectedSplitText)
				}
			}
			testfixture.AssertUnchanged(t, materialized, before)
		})
	}
}

// TestOpenCodeCurrentSessionPartsSurviveMaterializationAndIndex proves a 2.4.x
// session materializes and indexes with its split reasoning, text, and tool
// parts, while a legacy inline assistant row in the same session keeps its
// content. The projection and raw-drop cases report an accounted omission
// instead of silently dropping an undecodable part.
func TestOpenCodeCurrentSessionPartsSurviveMaterializationAndIndex(t *testing.T) {
	document := loadOpenCodeSessionPartsDocument(t, openCodeSessionPartsYAML)
	for _, testCase := range document.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			materialized := testfixture.MaterializeByName(t, testCase.SourceFixture)
			if testCase.Kind == openCodeSessionPartsCaseProjection {
				mutateOpenCodeCurrentPartData(t, materialized.Path, testCase.SplitMessageID, testCase.MutatePartOrdinal)
			}
			root, err := ingest.NewResolvedPath(filepath.Dir(materialized.Path))
			if err != nil {
				t.Fatalf("resolve synthetic OpenCode root: %v", err)
			}
			adapter := newUnknownVocabularyAdapter(t)
			discovered, err := adapter.Discover(context.Background(), ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{root}})
			if err != nil {
				t.Fatalf("discover synthetic 2.4 source: %v", err)
			}
			var session ingest.DiscoveredSession
			found := false
			for _, candidate := range discovered {
				if string(candidate.SessionID) == testCase.SessionID {
					session = candidate
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("discovery omitted session %q; discovered %d sessions", testCase.SessionID, len(discovered))
			}
			if session.TranscriptOrigin != ingest.TranscriptOriginOpenCodeCurrentSQLite {
				t.Fatalf("session %q origin = %v, want current SQLite", testCase.SessionID, session.TranscriptOrigin)
			}

			captured, err := adapter.MaterializeTranscript(context.Background(), session)
			if err != nil {
				t.Fatalf("materialize 2.4 session: %v", err)
			}
			var projection openCodeSessionPartsProjection
			if err := json.Unmarshal(captured.Data, &projection); err != nil {
				t.Fatalf("decode managed 2.4 projection: %v", err)
			}
			if projection.ContentOmitted != testCase.ExpectContentOmitted {
				t.Errorf("projection content_omitted = %v, want %v", projection.ContentOmitted, testCase.ExpectContentOmitted)
			}
			splitParts := projectionParts(t, projection, testCase.SplitMessageID)
			if len(splitParts) != len(testCase.ExpectedPartTypes) {
				t.Fatalf("projection split message carries %d parts, want %d: %+v", len(splitParts), len(testCase.ExpectedPartTypes), splitParts)
			}
			for index, part := range splitParts {
				var header struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(part, &header); err != nil {
					t.Fatalf("decode projected part %d: %v", index, err)
				}
				if header.Type != testCase.ExpectedPartTypes[index] {
					t.Errorf("projected part %d type = %q, want %q", index, header.Type, testCase.ExpectedPartTypes[index])
				}
			}
			if len(testCase.ExpectedOmittedWarnings) > 0 {
				// The dropped part is an accounted omission: the projection is
				// partial and a typed warning names each refused part class.
				seen := make(map[ingest.OpenCodeGraphDiagnosticCode]bool, len(testCase.ExpectedOmittedWarnings))
				for _, warning := range captured.Metadata.Diagnostics.Warnings {
					for _, expectedName := range testCase.ExpectedOmittedWarnings {
						expected := openCodeOmissionCode(t, expectedName)
						if warning.ErrorType == string(expected) {
							seen[expected] = true
							if !strings.Contains(warning.Message, testCase.SplitMessageID) {
								t.Errorf("%s warning does not name %q: %q", expected, testCase.SplitMessageID, warning.Message)
							}
						}
					}
				}
				for _, expectedName := range testCase.ExpectedOmittedWarnings {
					expected := openCodeOmissionCode(t, expectedName)
					if !seen[expected] {
						t.Fatalf("materialized 2.4 session has no %q warning; warnings=%+v", expected, captured.Metadata.Diagnostics.Warnings)
					}
				}
			}

			indexer := ingest.NewIndexerRegistry(&ingest.OSFileSystem{}, ingest.IndexerRegistryOptions{FullContent: true})[ingest.HarnessOpenCode]
			captureIndexer, ok := indexer.(ingest.AuthoritativeTranscriptIndexer)
			if !ok {
				t.Fatal("OpenCode registry indexer does not implement the authoritative capture contract")
			}
			_, captureErr := captureIndexer.IndexTranscriptBytesForCapture(context.Background(), session, captured.Data)
			if testCase.ExpectContentOmitted {
				if captureErr == nil {
					t.Fatalf("an omitted split part was certified as a complete capture")
				}
			} else if captureErr != nil {
				t.Fatalf("complete 2.4 capture was refused: %v", captureErr)
			}

			entries, err := indexer.IndexTranscriptBytes(context.Background(), session, captured.Data)
			if err != nil {
				t.Fatalf("index 2.4 session: %v", err)
			}
			var thought, splitText, inlineText, toolUse, toolResult bool
			for _, entry := range entries {
				preview := ""
				if entry.ContentPreview != nil {
					preview = *entry.ContentPreview
				}
				switch entry.EntryType {
				case schema.EntryTypeThinking:
					if strings.Contains(preview, testCase.ExpectedThinking) {
						thought = true
					}
				case schema.EntryTypeToolUse:
					toolUse = true
					if entry.ToolOutput != nil && strings.Contains(*entry.ToolOutput, testCase.ExpectedToolResult) {
						toolResult = true
					}
				case schema.EntryTypeToolResult:
					if entry.ToolOutput != nil && strings.Contains(*entry.ToolOutput, testCase.ExpectedToolResult) {
						toolResult = true
					}
				case schema.EntryTypeText:
					if strings.Contains(preview, testCase.ExpectedSplitText) && testCase.ExpectedSplitText != "" {
						splitText = true
					}
					if strings.Contains(preview, testCase.ExpectedInlineText) {
						inlineText = true
					}
				}
			}
			if testCase.ExpectedThinking != "" && !thought {
				t.Errorf("indexed 2.4 session lost its split reasoning text %q; entries=%+v", testCase.ExpectedThinking, entries)
			}
			if testCase.ExpectedToolName != "" && !toolUse {
				t.Errorf("indexed 2.4 session lost its split tool_use part; entries=%+v", entries)
			}
			if testCase.ExpectedToolResult != "" && !toolResult {
				t.Errorf("indexed 2.4 session lost its split tool result %q; entries=%+v", testCase.ExpectedToolResult, entries)
			}
			if testCase.ExpectedSplitText != "" && !splitText {
				t.Errorf("indexed 2.4 session lost its split assistant text %q", testCase.ExpectedSplitText)
			}
			if testCase.ExpectedInlineText != "" && !inlineText {
				t.Errorf("indexed 2.4 session lost its legacy inline assistant text %q", testCase.ExpectedInlineText)
			}

			turns := transcript.EntriesToTurns(entries)
			if len(turns) == 0 {
				t.Fatalf("indexed 2.4 session folded to no turns")
			}
			if testCase.ExpectedToolName == "" {
				return
			}
			var toolName, toolArgs string
			for _, turn := range turns {
				for _, call := range turn.ToolCalls {
					if call.Name == testCase.ExpectedToolName {
						toolName = call.Name
						toolArgs = call.Arguments
						if !strings.Contains(call.Result, testCase.ExpectedToolResult) {
							t.Errorf("folded tool call result = %q, want %q", call.Result, testCase.ExpectedToolResult)
						}
					}
				}
			}
			if toolName != testCase.ExpectedToolName {
				t.Errorf("folded turns expose tool name %q, want %q", toolName, testCase.ExpectedToolName)
			}
			if !strings.Contains(toolArgs, testCase.ExpectedToolArguments) {
				t.Errorf("folded tool arguments = %q, want %q", toolArgs, testCase.ExpectedToolArguments)
			}
		})
	}
}

// insertOpenCodeCapParts writes count text parts for one fixture message. The
// count is always derived from the production cap by the caller.
func insertOpenCodeCapParts(t testing.TB, path, sessionID, messageID string, count int) {
	t.Helper()
	writer, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open synthetic cap-part writer: %v", err)
	}
	script := `
WITH RECURSIVE seq(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM seq WHERE n < ?1)
INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
SELECT ?2, ?3, n, 'text', NULL, 2701, 2701, '{"type":"text","text":"bounded part"}'
FROM seq;
`
	scriptErr := sqlitex.ExecuteScript(writer, script, &sqlitex.ExecOptions{Args: []any{count - 1, messageID, sessionID}})
	closeErr := writer.Close()
	if scriptErr != nil || closeErr != nil {
		t.Fatalf("insert synthetic cap parts: %v", errors.Join(scriptErr, closeErr))
	}
}

// openCodeCapBoundaryPage reads one page of the cap-boundary fixture.
func openCodeCapBoundaryPage(t testing.TB, source ingest.OpenCodeSQLiteSource, after *ingest.OpenCodeCurrentCursor) ingest.OpenCodeCurrentPage {
	t.Helper()
	page, err := source.CurrentMessages(t.Context(), ingest.OpenCodeCurrentPageRequest{
		SessionID: mustCurrentSessionID(t, "ses_opencode24cap00000000001"),
		PageSize:  mustCurrentPageSize(t, 10),
		After:     after,
	})
	if err != nil {
		t.Fatalf("read cap-boundary page: %v", err)
	}
	return page
}

// TestOpenCodeCurrentPartPageStopsAtMessageBoundary proves one message page
// cannot pull an unbounded part table into memory. An oversized message is
// admitted whole, the page stops before the next message, and the next page
// starts there. The part count comes from the production cap, not a literal.
func TestOpenCodeCurrentPartPageStopsAtMessageBoundary(t *testing.T) {
	const sessionID = "ses_opencode24cap00000000001"
	const oversized = ingest.MaxOpenCodeCurrentPartRowsPerMessagePage + 1
	materialized := testfixture.MaterializeByName(t, "opencode-24-cap-boundary")
	insertOpenCodeCapParts(t, materialized.Path, sessionID, "msg_cap_first_assistant", oversized)
	insertOpenCodeCapParts(t, materialized.Path, sessionID, "msg_cap_second_assistant", 2)

	source := openSyntheticSource(t, materialized, ingest.DefaultOpenCodeSQLiteSourceOptions())
	defer closeSyntheticSource(t, source)
	first := openCodeCapBoundaryPage(t, source, nil)
	if got := currentMessageSeqs(first.Messages); !equalInt64s(got, []int64{0, 1}) {
		t.Fatalf("first page seqs = %v, want the user and the oversized assistant only", got)
	}
	if first.Next == nil || first.Next.Seq().Value() != 1 {
		t.Fatalf("first page next = %+v, want a continuation after the admitted oversized message seq 1", first.Next)
	}
	bulk := currentRowByID(t, first.Messages, "msg_cap_first_assistant")
	if len(bulk.Parts) != oversized {
		t.Fatalf("oversized message carries %d parts, want all %d admitted whole", len(bulk.Parts), oversized)
	}
	second := openCodeCapBoundaryPage(t, source, first.Next)
	if got := currentMessageSeqs(second.Messages); !equalInt64s(got, []int64{2}) {
		t.Fatalf("second page seqs = %v, want the message after the oversized one", got)
	}
	if second.Next != nil {
		t.Fatalf("second page next = %+v, want the end of the session", second.Next)
	}
	if got := currentRowByID(t, second.Messages, "msg_cap_second_assistant"); len(got.Parts) != 2 {
		t.Fatalf("message after the oversized one carries %d parts, want its own 2", len(got.Parts))
	}
}

// TestOpenCodeCurrentPartPageStopsWhenCapIsSpent proves the branch the
// oversized case cannot reach: earlier messages on the page have already spent
// the cap, so the next assistant message is not read at all. The page keeps a
// message boundary and resumes at the unread message.
func TestOpenCodeCurrentPartPageStopsWhenCapIsSpent(t *testing.T) {
	const sessionID = "ses_opencode24cap00000000001"
	cap := ingest.MaxOpenCodeCurrentPartRowsPerMessagePage
	materialized := testfixture.MaterializeByName(t, "opencode-24-cap-boundary")
	insertOpenCodeCapParts(t, materialized.Path, sessionID, "msg_cap_first_assistant", cap)
	insertOpenCodeCapParts(t, materialized.Path, sessionID, "msg_cap_second_assistant", 2)

	source := openSyntheticSource(t, materialized, ingest.DefaultOpenCodeSQLiteSourceOptions())
	defer closeSyntheticSource(t, source)
	first := openCodeCapBoundaryPage(t, source, nil)
	if got := currentMessageSeqs(first.Messages); !equalInt64s(got, []int64{0, 1}) {
		t.Fatalf("first page seqs = %v, want the user and the cap-filling assistant only", got)
	}
	if first.Next == nil || first.Next.Seq().Value() != 1 {
		t.Fatalf("first page next = %+v, want a continuation at the unread second assistant", first.Next)
	}
	filled := currentRowByID(t, first.Messages, "msg_cap_first_assistant")
	if len(filled.Parts) != cap {
		t.Fatalf("cap-filling message carries %d parts, want %d", len(filled.Parts), cap)
	}
	second := openCodeCapBoundaryPage(t, source, first.Next)
	if got := currentMessageSeqs(second.Messages); !equalInt64s(got, []int64{2}) {
		t.Fatalf("second page seqs = %v, want the second assistant", got)
	}
	if got := currentRowByID(t, second.Messages, "msg_cap_second_assistant"); len(got.Parts) != 2 {
		t.Fatalf("second assistant carries %d parts, want its own 2", len(got.Parts))
	}
}

// TestOpenCodeClockedSessionPartOnlyRowTimeWaitsForTheStepClock pins the
// freshness contract the code comments state: a session with a usable clock is
// settled by that clock, and a part written after its message envelope is
// covered because OpenCode moves the session clock at the step boundary that
// wrote the parts. A part row whose time is later than the clock does not, by
// itself, change the session's changed time for a clock-bearing session; once
// the step boundary moves the clock, discovery sees the new time.
func TestOpenCodeClockedSessionPartOnlyRowTimeWaitsForTheStepClock(t *testing.T) {
	const sessionID = "ses_opencode24cap00000000001"
	materialized := testfixture.MaterializeByName(t, "opencode-24-cap-boundary")
	writer, err := sqlite.OpenConn(materialized.Path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open synthetic part-clock writer: %v", err)
	}
	insertErr := sqlitex.ExecuteTransient(writer, `INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) VALUES ('msg_cap_first_assistant', ?1, 0, 'text', NULL, 3000, 3000, '{"type":"text","text":"late part"}')`, &sqlitex.ExecOptions{Args: []any{sessionID}})
	closeErr := writer.Close()
	if insertErr != nil || closeErr != nil {
		t.Fatalf("insert synthetic late part: %v", errors.Join(insertErr, closeErr))
	}
	// Keep the database floor below the row times so the row and clock evidence,
	// not the floor, decides the changed time.
	setDatabaseModTime(t, materialized.Path, time.UnixMilli(1))
	root, err := ingest.NewResolvedPath(filepath.Dir(materialized.Path))
	if err != nil {
		t.Fatalf("resolve synthetic cap-boundary root: %v", err)
	}
	discover := func() ingest.DiscoveredSession {
		t.Helper()
		adapter := newUnknownVocabularyAdapter(t)
		discovered, err := adapter.Discover(context.Background(), ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{root}})
		if err != nil {
			t.Fatalf("discover clocked cap-boundary source: %v", err)
		}
		for _, session := range discovered {
			if string(session.SessionID) == sessionID {
				return session
			}
		}
		t.Fatalf("discovery omitted clocked session %q", sessionID)
		return ingest.DiscoveredSession{}
	}
	if got := discover().ModTime.UnixMilli(); got != 2702 {
		t.Fatalf("clocked session changed time = %d, want the session clock 2702 (the late part is 3000)", got)
	}
	updateSyntheticSessionClock(t, materialized.Path, sessionID, 3000)
	if got := discover().ModTime.UnixMilli(); got != 3000 {
		t.Fatalf("clocked session changed time after the step clock = %d, want 3000", got)
	}
}

// TestOpenCodeCurrentPartFreshnessDrivesClocklessDiscovery proves a clockless
// 2.4.x session's changed time includes its split parts. The newest split part
// is later than every message envelope, so a part-only edit must move discovery
// freshness; a message-only aggregate would leave the session stale.
func TestOpenCodeCurrentPartFreshnessDrivesClocklessDiscovery(t *testing.T) {
	const sessionID = "ses_opencode24parts0000000001"
	materialized := testfixture.MaterializeByName(t, "opencode-24-session-parts")
	updateSyntheticSessionClock(t, materialized.Path, sessionID, 0)
	// Keep the database and WAL file-time floor below the fixture's row times so
	// the row aggregate, not the floor, decides changed time.
	setDatabaseModTime(t, materialized.Path, time.UnixMilli(1))
	root, err := ingest.NewResolvedPath(filepath.Dir(materialized.Path))
	if err != nil {
		t.Fatalf("resolve synthetic 2.4 root: %v", err)
	}
	adapter := newUnknownVocabularyAdapter(t)
	discovered, err := adapter.Discover(context.Background(), ingest.SourceConfig{Enabled: true, Paths: []ingest.ResolvedPath{root}})
	if err != nil {
		t.Fatalf("discover clockless 2.4 source: %v", err)
	}
	for _, session := range discovered {
		if string(session.SessionID) != sessionID {
			continue
		}
		if got := session.ModTime.UnixMilli(); got != 2404 {
			t.Fatalf("clockless 2.4 session changed time = %d, want the newest split-part time 2404 (the newest message is 2403)", got)
		}
		return
	}
	t.Fatalf("discovery omitted clockless 2.4 session %q", sessionID)
}

func currentRowByID(t testing.TB, rows []ingest.OpenCodeCurrentMessageRow, id string) ingest.OpenCodeCurrentMessageRow {
	t.Helper()
	for _, row := range rows {
		if row.ID.String() == id {
			return row
		}
	}
	t.Fatalf("current page does not contain message %q", id)
	return ingest.OpenCodeCurrentMessageRow{}
}

func assertCurrentPartOrder(t testing.TB, row ingest.OpenCodeCurrentMessageRow, ordinals []int64, types []string) {
	t.Helper()
	if len(row.Parts) != len(ordinals) {
		t.Fatalf("message %q carries %d split parts, want %d", row.ID.String(), len(row.Parts), len(ordinals))
	}
	for index, part := range row.Parts {
		if part.Ordinal != ordinals[index] {
			t.Errorf("split part %d ordinal = %d, want %d", index, part.Ordinal, ordinals[index])
		}
		if part.Type.String() != types[index] {
			t.Errorf("split part %d type = %q, want %q", index, part.Type.String(), types[index])
		}
	}
}

func projectionParts(t testing.TB, projection openCodeSessionPartsProjection, id string) []json.RawMessage {
	t.Helper()
	for _, message := range projection.Messages {
		if message.ID != id {
			continue
		}
		parts := make([]json.RawMessage, 0, len(message.Parts))
		for _, part := range message.Parts {
			parts = append(parts, part.Data)
		}
		return parts
	}
	t.Fatalf("managed projection does not contain message %q", id)
	return nil
}

func mutateOpenCodeCurrentPartData(t testing.TB, path, messageID string, ordinal int64) {
	t.Helper()
	writer, err := sqlite.OpenConn(path, sqlite.OpenReadWrite)
	if err != nil {
		t.Fatalf("open synthetic session_part mutation writer: %v", err)
	}
	// Make the part's data.type disagree with its authoritative type column.
	// The source reports this row as an accounted omission rather than guessing.
	updateErr := sqlitex.ExecuteTransient(writer, `UPDATE session_part SET data = '{"type":"reasoning","text":"corrupt"}' WHERE message_id = ?1 AND ordinal = ?2`, &sqlitex.ExecOptions{Args: []any{messageID, ordinal}})
	closeErr := writer.Close()
	if updateErr != nil || closeErr != nil {
		t.Fatalf("apply synthetic session_part mutation: %v", errors.Join(updateErr, closeErr))
	}
}
