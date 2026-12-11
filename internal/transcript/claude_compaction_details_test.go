package transcript_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/schema"
)

type claudeCompactionResolver struct {
	blobs map[schema.SourceEntryRef][]byte
}

func (r claudeCompactionResolver) ReadFullContent(_ context.Context, _ schema.SessionID, _ string, record indexformat.ContentRecord) ([]byte, error) {
	blob, ok := r.blobs[record.Ref]
	if !ok {
		return nil, fmt.Errorf("missing blob for ref %q", record.Ref)
	}
	return blob, nil
}

func TestClaudeCompactionDetailsReachesServedDetail(t *testing.T) {
	t.Parallel()
	sessionID, err := ingest.NewSessionID(testutil.TestSessionUUID)
	if err != nil {
		t.Fatalf("NewSessionID: %v", err)
	}
	raw := strings.Join([]string{
		`{"type":"user","uuid":"u1","sessionId":"` + sessionID.String() + `","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"start"}}`,
		`{"type":"system","uuid":"cb1","sessionId":"` + sessionID.String() + `","timestamp":"2026-01-01T00:00:05Z","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","preTokens":120000,"postTokens":40000,"durationMs":3200,"cumulativeDroppedTokens":80000}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"` + sessionID.String() + `","timestamp":"2026-01-01T00:00:10Z","message":{"role":"assistant","content":"resumed"}}`,
	}, "\n") + "\n"

	mfs := testutil.NewMemFS()
	sourcePath := "/native/" + sessionID.String() + ".jsonl"
	adapterVersion := ingest.HarvesterVersionRegistry[ingest.HarnessClaudeCode].AdapterVersion
	projectHash, _, err := ingest.DeriveProjectIdentifiers(salt.Salt{}, testutil.TestGitRemote, "/home/test/testrepo")
	if err != nil {
		t.Fatalf("DeriveProjectIdentifiers: %v", err)
	}
	recorded := ingest.NewUnifiedMetadata()
	recorded.SessionID = sessionID
	recorded.ModelHarness = schema.HarnessClaudeCode
	recorded.AdapterVersion = &adapterVersion
	recorded.HostSlug = ingest.HostSlug(testutil.TestHostSlug)
	recorded.Project = ingest.ProjectInfo{
		Hash:     projectHash,
		FilePath: "/home/test/testrepo",
		Name:     "testrepo",
	}
	recorded.Source = ingest.SourceInfo{
		FilePath: sourcePath,
		Format:   ingest.SourceFormatJSONL,
	}
	recorded.ContentHash = schema.ComputeTranscriptHash([]byte(raw))
	idx := ingest.NewClaudeIndexer(mfs)
	candidate, err := idx.BuildGeneration(t.Context(), ingest.GenerationBuildInput{
		Session: ingest.DiscoveredSession{
			SessionID:        sessionID,
			Harness:          ingest.HarnessClaudeCode,
			SourcePath:       ingest.ResolvedPath(sourcePath),
			TranscriptOrigin: ingest.TranscriptOriginFile,
		},
		GenerationID:       "gen-claude-compaction",
		CapturedTranscript: []byte(raw),
		RecordedMetadata:   &recorded,
	})
	if err != nil {
		t.Fatalf("BuildGeneration: %v", err)
	}
	gen := candidate.Result.Generation
	snapshot := indexformat.ReadSnapshot{
		Session:      schema.SessionDetailPayload{ID: sessionID.String(), Harness: schema.HarnessClaudeCode, Source: "imported", Status: "local"},
		Metadata:     gen.Metadata,
		TitleRefs:    gen.TitleRefs,
		GenerationID: gen.ID,
		Completeness: gen.Completeness,
		IndexVersion: 2,
		Main:         gen.Main,
		Earlier:      gen.Earlier,
		Content:      gen.Content,
	}
	detail, err := transcript.SnapshotToDetailValidated(t.Context(), snapshot, claudeCompactionResolver{blobs: candidate.Blobs})
	if err != nil {
		t.Fatalf("SnapshotToDetailValidated: %v", err)
	}
	if err := schema.ValidateSessionDetailPayload(*detail); err != nil {
		t.Fatalf("ValidateSessionDetailPayload: %v", err)
	}
	if len(detail.NativeMetadata) != 1 {
		t.Fatalf("detail.NativeMetadata len = %d, want 1: %+v", len(detail.NativeMetadata), detail.NativeMetadata)
	}
	rec := detail.NativeMetadata[0]
	if rec.Kind != schema.NativeMetadataClaudeCodeCompactionDetails {
		t.Errorf("Kind = %q, want %q", rec.Kind, schema.NativeMetadataClaudeCodeCompactionDetails)
	}
	if rec.Source.SourceType != schema.NativeSourceClaudeCodeCompaction {
		t.Errorf("SourceType = %q, want %q", rec.Source.SourceType, schema.NativeSourceClaudeCodeCompaction)
	}
	if rec.Attachment == nil || rec.Attachment.TurnIndex == nil || *rec.Attachment.TurnIndex != 1 {
		t.Fatalf("Attachment = %+v, want TurnIndex 1", rec.Attachment)
	}
	if rec.Source.EntryRef != detail.Turns[1].SourceEntryRef {
		t.Errorf("Source.EntryRef = %q, want turns[1].SourceEntryRef %q", rec.Source.EntryRef, detail.Turns[1].SourceEntryRef)
	}
	var got schema.ClaudeCodeCompactionDetails
	if err := json.Unmarshal(rec.Data, &got); err != nil {
		t.Fatalf("unmarshal details: %v", err)
	}
	if got.Trigger != schema.ClaudeCodeCompactionTriggerAuto || got.PreTokens == nil || *got.PreTokens != 120000 || got.PostTokens == nil || *got.PostTokens != 40000 || got.DurationMs == nil || *got.DurationMs != 3200 {
		t.Fatalf("decoded details = %+v, want auto 120000->40000 in 3200ms", got)
	}
}
