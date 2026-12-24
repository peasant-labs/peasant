package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
)

// TestStoppedImportIsCompletedByTheNextServer stops a real import partway, the
// way a stopped server does, and starts another server over the same folders.
// The page reads the new server's `idle` as "your import stopped", so that
// answer must hold over a store the import left half filled, and importing again
// must bring in exactly the rest.
func TestStoppedImportIsCompletedByTheNextServer(t *testing.T) {
	t.Parallel()
	const total, stopAt = 60, 10
	root := t.TempDir()
	source, output := filepath.Join(root, "recordings"), filepath.Join(root, "managed")
	project, cwd := filepath.Join(source, "-workspace"), filepath.Join(root, "cwd")
	for _, dir := range []string{project, cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ids := make([]string, total)
	for i := range ids {
		ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		writeClaudeSession(t, filepath.Join(project, ids[i]+".jsonl"), ids[i], cwd, "main")
	}
	cfg := webIngestConfig(t, source, output, ingestSelectionCase{Mode: "all"}, "", "")
	hs := newTestXDGHomes(t)

	built, err := hs.handler(nil, cfg).newIngestPipeline(ingest.NewProgressState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	// The import asks for an identity as it readies each session's transcript.
	// Stopping it from inside that call stops it at the same session on any
	// computer; a second goroutine watching the progress may never get a turn.
	var readied atomic.Int32
	ingest.WithGenerationID(func(ingest.DiscoveredSession) string {
		n := readied.Add(1)
		if n == stopAt {
			stop()
		}
		return fmt.Sprintf("stopped-import-%d", n)
	})(built.pipeline)
	_, runErr := built.pipeline.Run(ctx)
	built.release()
	stored := storedWithEntries(t, hs, output, ids)
	if stored.sessions == 0 || stored.indexed == total {
		t.Fatalf("the stopped import stored %d of %d sessions, %d with entries (error %v), want only a part", stored.sessions, total, stored.indexed, runErr)
	}

	next := hs.handler(nil, cfg)
	response := httptest.NewRecorder()
	next.handleSyncIngestStatus(response, httptest.NewRequest(http.MethodGet, defaults.RouteSyncIngestStatus.String(), nil))
	const noImportRan = `{"status":"idle"}`
	if body := strings.TrimSpace(response.Body.String()); body != noImportRan {
		t.Fatalf("a server that ran no import answers %s, want %s", body, noImportRan)
	}

	runWebIngest(t, next, false)
	if wire := next.ingestWire(); wire.New+wire.Updated != total-stored.indexed {
		t.Errorf("importing again says %d sessions came in, want the %d that could not be read before", wire.New+wire.Updated, total-stored.indexed)
	}
	if after := storedWithEntries(t, hs, output, ids); after.sessions != total || after.indexed != total {
		t.Fatalf("after importing again %d sessions are stored and %d have entries, want %d of each (the stopped import left %d and %d)", after.sessions, after.indexed, total, stored.sessions, stored.indexed)
	}
}

type storedCounts struct{ sessions, indexed int }

// storedWithEntries counts which of ids the store holds, and which of those can be read.
func storedWithEntries(t *testing.T, hs testXDGHomes, output string, ids []string) (counts storedCounts) {
	t.Helper()
	options, err := store.ManagedGenerationOptions(output)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(hs.dbPath(), options...)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range ids {
		row, err := db.SessionByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row == nil {
			continue
		}
		counts.sessions++
		entries, err := db.ListEntries(t.Context(), ingest.SessionID(id))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) > 0 {
			counts.indexed++
		}
	}
	return counts
}
