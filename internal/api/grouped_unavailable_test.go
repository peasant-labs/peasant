package api

import (
	"net/http"
	"testing"

	"github.com/peasant-labs/schema/route"
)

// TestGroupedSyncListWithoutASourceIsUnavailable reads the grouped sync list
// from a server built without a store, which registers no grouped sync source.
// The shared grouped read reports the missing source as an error, and the sync
// route must answer it with 503 grouped_unavailable: a list whose groups
// cannot be replayed for member expansion is refused, not served.
func TestGroupedSyncListWithoutASourceIsUnavailable(t *testing.T) {
	server, base := serveHelperGroupServer(t, NewServer(ServerConfig{Port: 0}))
	if _, registered := server.groupedSource(GroupedRouteSync); registered {
		t.Fatal("a server with no store registered a grouped sync source, so this test cannot observe the refusal")
	}
	target := base + route.LocalListSyncSessionsGrouped.Pattern() + "?view=" + groupedViewValue
	body, status := helperGroupGET(t, target)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("GET %s status = %d, want %d (body %s)", target, status, http.StatusServiceUnavailable, body)
	}
	if code := helperGroupErrorCode(body); code != "grouped_unavailable" {
		t.Fatalf("GET %s code = %q, want grouped_unavailable (body %s)", target, code, body)
	}
}
