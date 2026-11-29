package store_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
)

// TestBulkSessionLocationCarriesTranscriptOrigin verifies that
// BulkLookupSessionLocations surfaces session_content_captures.transcript_origin,
// defaults missing capture rows to TranscriptOriginFile via COALESCE, and fails
// closed when an unrecognized origin value is stored.
func TestBulkSessionLocationCarriesTranscriptOrigin(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	fileEntry := publicationEntry(t, "11111111-1111-4111-8111-111111111101")
	legacyEntry := publicationEntry(t, "11111111-1111-4111-8111-111111111102")
	currentEntry := publicationEntry(t, "11111111-1111-4111-8111-111111111103")
	missingCaptureEntry := publicationEntry(t, "11111111-1111-4111-8111-111111111104")

	for _, e := range []ingest.StoreEntry{fileEntry, legacyEntry, currentEntry, missingCaptureEntry} {
		revision := capturePublication(t, s, e)
		if r := indexPublication(t, s, e, revision, batchTestEntries(e.Metadata.SessionID, "entry", 1)); r.Err != nil {
			t.Fatal(r.Err)
		}
	}

	execContentSQL(t, s, fmt.Sprintf("UPDATE session_content_captures SET transcript_origin=%d WHERE session_id='%s'", ingest.TranscriptOriginFile, fileEntry.Metadata.SessionID))
	execContentSQL(t, s, fmt.Sprintf("UPDATE session_content_captures SET transcript_origin=%d WHERE session_id='%s'", ingest.TranscriptOriginOpenCodeLegacySQLite, legacyEntry.Metadata.SessionID))
	execContentSQL(t, s, fmt.Sprintf("UPDATE session_content_captures SET transcript_origin=%d WHERE session_id='%s'", ingest.TranscriptOriginOpenCodeCurrentSQLite, currentEntry.Metadata.SessionID))
	execContentSQL(t, s, fmt.Sprintf("DELETE FROM session_content_captures WHERE session_id='%s'", missingCaptureEntry.Metadata.SessionID))

	ids := []ingest.SessionID{
		fileEntry.Metadata.SessionID,
		legacyEntry.Metadata.SessionID,
		currentEntry.Metadata.SessionID,
		missingCaptureEntry.Metadata.SessionID,
	}
	locations, err := s.BulkLookupSessionLocations(ctx, ids)
	if err != nil {
		t.Fatalf("BulkLookupSessionLocations: %v", err)
	}

	if got := locations[fileEntry.Metadata.SessionID].TranscriptOrigin; got != ingest.TranscriptOriginFile {
		t.Fatalf("file capture transcript_origin = %d, want %d", got, ingest.TranscriptOriginFile)
	}
	if got := locations[legacyEntry.Metadata.SessionID].TranscriptOrigin; got != ingest.TranscriptOriginOpenCodeLegacySQLite {
		t.Fatalf("legacy capture transcript_origin = %d, want %d", got, ingest.TranscriptOriginOpenCodeLegacySQLite)
	}
	if got := locations[currentEntry.Metadata.SessionID].TranscriptOrigin; got != ingest.TranscriptOriginOpenCodeCurrentSQLite {
		t.Fatalf("current capture transcript_origin = %d, want %d", got, ingest.TranscriptOriginOpenCodeCurrentSQLite)
	}
	if got := locations[missingCaptureEntry.Metadata.SessionID].TranscriptOrigin; got != ingest.TranscriptOriginFile {
		t.Fatalf("missing capture row transcript_origin = %d, want %d", got, ingest.TranscriptOriginFile)
	}

	execContentSQL(t, s, fmt.Sprintf("UPDATE session_content_captures SET transcript_origin=99 WHERE session_id='%s'", fileEntry.Metadata.SessionID))
	if _, err := s.BulkLookupSessionLocations(ctx, []ingest.SessionID{fileEntry.Metadata.SessionID}); err == nil {
		t.Fatal("an unknown transcript_origin must fail BulkLookupSessionLocations closed")
	}
}
