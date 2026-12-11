package api_test

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	schemaroute "github.com/peasant-labs/schema/route"
	"gopkg.in/yaml.v3"
)

// TestPositionedReadsStayOnTheAnalyticsStoreUnlessSessionsAreMocked pins the
// other side of the mock transcript store's precedence: a server whose
// provider mocks nothing answers the v=2 reads from its analytics store even
// when it is given a different store as its segment reader. Only a mocked
// sessions section moves those reads to the segment reader.
func TestPositionedReadsStayOnTheAnalyticsStoreUnlessSessionsAreMocked(t *testing.T) {
	var fixture transcriptPositionedFixture
	if err := yaml.Unmarshal(transcriptPositionedYAML, &fixture); err != nil {
		t.Fatalf("decode transcript_positioned.yaml: %v", err)
	}
	var seeded *transcriptPositionedCase
	for i := range fixture.Cases {
		if fixture.Cases[i].Mode == testStorageModeV2 {
			seeded = &fixture.Cases[i]
			break
		}
	}
	if seeded == nil {
		t.Fatal("transcript_positioned.yaml has no v2 case to seed the analytics store with")
	}
	open := func(name string) (*store.Store, string) {
		path := filepath.Join(t.TempDir(), name)
		s, err := store.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s, path
	}
	analytics, analyticsPath := open("analytics.db")
	other, _ := open("other.db")
	sid := ingest.SessionID("99d59925-36bc-424c-a789-8be54d9702ba")
	seedAPITestSession(t, analyticsPath, sid, *seeded)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := api.NewServer(api.ServerConfig{
		Port:          0,
		Provider:      api.NewStoreDataProvider(analytics, sessionvisibility.Browsing()),
		Store:         analytics,
		SegmentReader: other,
	})
	if err := srv.Listen(ctx); err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ctx) }()
	defer func() { _ = srv.Shutdown(context.Background()) }()

	directoryPath, err := schemaroute.LocalGetSessionTranscriptSegmentsPath(string(sid))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Get("http://" + srv.Addr().String() + directoryPath + "?v=2&partition=main")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the positioned directory of a session the analytics store holds answered %d with an empty segment reader beside it; a server that mocks nothing must read the analytics store: %s", response.StatusCode, body)
	}
}
