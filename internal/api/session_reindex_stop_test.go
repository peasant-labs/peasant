package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
)

// TestSessionReindexStoppedMidBatch ends the browser's request while the
// re-index is inside a transaction that has already written to the search
// index. SQLite then refuses the first rollback, which used to panic and end
// the whole web server.
//
// Serial: the stop is a process-wide store hook.
func TestSessionReindexStoppedMidBatch(t *testing.T) {
	fixture := loadSessionReindexFixture(t)
	const sessionID = "5e2d4c3b-6f7a-4b8c-9d0e-1f2a3b4c5d6e"
	hs := newTestXDGHomes(t)
	root := t.TempDir()
	cfg := config.BaseConfig()
	cfg.Output.BasePath = filepath.Join(root, "managed")
	for harness := range ingest.DefaultAdapterRegistry {
		if provider, ok := cfg.Sources.Provider(harness); ok {
			provider.Enabled = harness == ingest.HarnessClaudeCode
		}
	}
	claude, _ := cfg.Sources.Provider(ingest.HarnessClaudeCode)
	claude.Paths = []string{filepath.Join(root, "recordings")}
	project := filepath.Join(root, "recordings", "-workspace")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(project, sessionID+".jsonl")
	if err := os.WriteFile(sessionPath, []byte(fixture.turns(sessionID, 0, 2)), 0o600); err != nil {
		t.Fatal(err)
	}
	harvestLikeTheCLI(t, hs.dbPath(), cfg)
	storeOptions, err := store.ManagedGenerationOptions(cfg.Output.BasePath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(hs.dbPath(), storeOptions...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	handler := hs.handler(db, cfg)
	appendToFile(t, sessionPath, fixture.turns(sessionID, 2, 5))
	before := storetest.SearchMatches(t, db, "checks")

	reindex := func(ctx context.Context) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.handleSyncIngestSession(response, httptest.NewRequestWithContext(ctx, http.MethodPost, sessionIngestPath+sessionID, nil))
		return response
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stopped := storetest.StopMidBatch(t, stop)
	if response := reindex(ctx); response.Code == http.StatusOK {
		t.Errorf("a stopped re-index answered done: %s", response.Body.String())
	}
	if !stopped() {
		t.Fatal("the re-index was never stopped inside a batch")
	}
	if got := userTurns(t, db, sessionID); got != 2 {
		t.Errorf("user turns after the stop = %d, want the 2 of the previous index", got)
	}
	if got := storetest.SearchMatches(t, db, "checks"); before == 0 || got != before {
		t.Errorf("search after the stop found %d entries, want the %d from before", got, before)
	}

	// The same server, on the same connections, finishes the job.
	if response := reindex(t.Context()); response.Code != http.StatusOK {
		t.Fatalf("re-index after the stop = %d: %s", response.Code, response.Body.String())
	}
	if got := userTurns(t, db, sessionID); got != 5 {
		t.Errorf("user turns after the next re-index = %d, want 5", got)
	}
	if got := storetest.SearchMatches(t, db, "checks"); got <= before {
		t.Errorf("search after the next re-index found %d entries, want more than %d", got, before)
	}
}
