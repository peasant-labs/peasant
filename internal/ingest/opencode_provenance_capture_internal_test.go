package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type failingOpenCodeSourceAccess struct{}

func (failingOpenCodeSourceAccess) Snapshot(context.Context, string) (OpenCodeHistorySnapshot, error) {
	return OpenCodeHistorySnapshot{}, errors.New("unexpected Snapshot call")
}

func TestOpenCodeCandidateMetadataRejectsZeroAndUnknownGenerationIDRequirement(t *testing.T) {
	t.Parallel()

	idx := &OpenCodeIndexer{}
	sid, err := NewSessionID("ses_01999999999999999999999999")
	if err != nil {
		t.Fatal(err)
	}
	in := GenerationBuildInput{
		Session: DiscoveredSession{
			SessionID: sid,
		},
		GenerationID: "gen-test-1",
		OpenCode:     failingOpenCodeSourceAccess{},
	}

	for _, req := range []openCodeGenerationIDRequirement{0, openCodeGenerationIDRequirement(99)} {
		_, err := idx.openCodeCandidateMetadata(t.Context(), in, req)
		var snapErr *OpenCodeSnapshotError
		if !errors.As(err, &snapErr) {
			t.Fatalf("openCodeCandidateMetadata(req=%d) error = %v, want *OpenCodeSnapshotError", req, err)
		}
		if !strings.Contains(snapErr.Reason, "unknown generation-ID requirement") {
			t.Fatalf("openCodeCandidateMetadata(req=%d) reason = %q, want unknown generation-ID requirement", req, snapErr.Reason)
		}
		if snapErr.Recovery == "" {
			t.Fatalf("openCodeCandidateMetadata(req=%d) recovery is empty", req)
		}
	}
}
