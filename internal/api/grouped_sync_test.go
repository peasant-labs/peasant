package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/schema"
)

// TestSyncGroupedViewIsOptInAndHomePageIsDefault pins the compatibility half of
// the sync chooser contract: only the published grouped value selects the
// grouped payload, and an omitted view serves the bounded Home offset page.
func TestSyncGroupedViewIsOptInAndHomePageIsDefault(t *testing.T) {
	// Runs under a forced non-UTC local zone (see RunInForcedNonUTCLocalZone):
	// without the construction-site .UTC() the grouped-sync rows would serialize
	// with a local offset and the exact-string assertions below would fail.
	if RunInForcedNonUTCLocalZone(t, "TestSyncGroupedViewIsOptInAndHomePageIsDefault") {
		return
	}
	db := storetest.Open(t)
	seedHelperGroupSession(t, db, helperGroupListingSession{
		ID: "agent-sync-a1", StartMs: 500, Purpose: "interaction", Origin: "user", Pushable: true,
	}, 0)
	seedHelperGroupSession(t, db, helperGroupListingSession{
		ID: "agent-sync-b1", StartMs: 490, Purpose: "helper_review", Origin: "agent",
		Owner: "agent-sync-a1", OwnerState: "target_known", Pushable: true,
	}, 1)
	seedHelperGroupSession(t, db, helperGroupListingSession{
		ID: "agent-sync-b2", StartMs: 480, Purpose: "helper_review", Origin: "agent",
		Owner: "agent-sync-a1", OwnerState: "target_known",
	}, 2)
	helperGroupDropMetrics(t, db, "agent-sync-b2")

	policy := sessionvisibility.New(config.SelectionConfig{Mode: config.SelectionModeAll})
	provider := NewStoreDataProvider(db, policy)
	base := startHelperGroupServer(t, ServerConfig{Port: 0, Store: db, Config: &config.Config{Selection: config.SelectionConfig{Mode: config.SelectionModeAll}}, Provider: provider})

	flat, status := helperGroupGET(t, base+"/api/v1/sync/sessions")
	if status != http.StatusOK {
		t.Fatalf("omitted-view status = %d (body %s)", status, flat)
	}
	var flatEnvelope map[string]json.RawMessage
	if err := json.Unmarshal(flat, &flatEnvelope); err != nil {
		t.Fatalf("decode omitted-view page: %v", err)
	}
	if _, legacy := flatEnvelope["sessions"]; legacy {
		t.Fatal("omitted view served the retired flat sync envelope")
	}
	var home schema.LocalSyncSessionPage
	if err := json.Unmarshal(flat, &home); err != nil {
		t.Fatalf("decode omitted-view page: %v", err)
	}
	if err := home.Validate(); err != nil {
		t.Fatalf("omitted-view page breaks the offset contract: %v", err)
	}
	if home.Page != 1 || home.PerPage != schema.PageSize25 || home.Items == nil || home.NextItems == nil {
		t.Fatalf("omitted-view page = page %d perPage %d items %v nextItems %v", home.Page, home.PerPage, home.Items, home.NextItems)
	}

	grouped, status := helperGroupGET(t, base+"/api/v1/sync/sessions?view=grouped")
	if status != http.StatusOK {
		t.Fatalf("grouped sync status = %d (body %s)", status, grouped)
	}
	var payload schema.LocalSessionListPayload
	if err := json.Unmarshal(grouped, &payload); err != nil {
		t.Fatalf("decode grouped sync: %v", err)
	}
	if payload.Items == nil {
		t.Fatal("grouped sync items must be a non-null array")
	}
	group := helperGroupFirstGroup(t, payload)
	if group.Purpose != schema.SessionPurposeHelperReview {
		t.Fatalf("group purpose = %q, want helper_review", group.Purpose)
	}
	for _, item := range payload.Items {
		if item.Transcript == nil {
			continue
		}
		if item.Transcript.Sync == nil {
			t.Fatalf("grouped sync row %q carries no Sync mirror", item.Transcript.Session.ID)
		}
		if item.Transcript.Sync.ID != item.Transcript.Session.ID {
			t.Fatalf("sync mirror id = %q, want %q", item.Transcript.Sync.ID, item.Transcript.Session.ID)
		}
		// The sync chooser summary rides the same Z-only datetime contract as
		// the session lists: a local-zone offset fails client decoding.
		if item.Transcript.Session.StartTime.Location() != time.UTC {
			t.Errorf("grouped sync row %q startTime location = %v, want UTC", item.Transcript.Session.ID, item.Transcript.Session.StartTime.Location())
		}
	}

	// The seeded start instants, and the exact UTC wire strings they must
	// serialize to. Pinning the RAW JSON (not only the decoded location) proves
	// the value is both the seeded instant AND Z-suffixed: a local-zone offset,
	// or a shifted instant, fails here even though it would decode into a
	// time.Time that happens to report a UTC location.
	seededStartMs := map[string]int64{
		"agent-sync-a1": 500,
		"agent-sync-b1": 490,
		"agent-sync-b2": 480,
	}
	wantStartTime := map[string]string{
		"agent-sync-a1": "1970-01-01T00:00:00.5Z",
		"agent-sync-b1": "1970-01-01T00:00:00.49Z",
		"agent-sync-b2": "1970-01-01T00:00:00.48Z",
	}
	var rawGrouped struct {
		Items []struct {
			Transcript *struct {
				Session struct {
					ID        string `json:"id"`
					StartTime string `json:"startTime"`
				} `json:"session"`
			} `json:"transcript"`
		} `json:"items"`
	}
	if err := json.Unmarshal(grouped, &rawGrouped); err != nil {
		t.Fatalf("decode grouped sync raw startTime: %v", err)
	}
	asserted := 0
	for _, item := range rawGrouped.Items {
		if item.Transcript == nil {
			continue
		}
		id := item.Transcript.Session.ID
		want, known := wantStartTime[id]
		if !known {
			t.Fatalf("grouped sync returned unexpected row %q; the fixture seeds only %v", id, seededStartMs)
		}
		if item.Transcript.Session.StartTime != want {
			t.Errorf("grouped sync row %q raw startTime = %q, want %q", id, item.Transcript.Session.StartTime, want)
		}
		asserted++
	}
	if asserted == 0 {
		t.Fatal("grouped sync returned no transcript rows to assert startTime against")
	}
	// The decoded instant must also match the seed for every asserted row.
	for _, item := range payload.Items {
		if item.Transcript == nil {
			continue
		}
		id := item.Transcript.Session.ID
		ms, known := seededStartMs[id]
		if !known {
			continue
		}
		if got := item.Transcript.Session.StartTime; !got.Equal(time.UnixMilli(ms)) {
			t.Errorf("grouped sync row %q startTime instant = %v, want %v (seeded %d ms)", id, got.UTC(), time.UnixMilli(ms).UTC(), ms)
		}
	}

	members := helperGroupMembers(t, base, group.GroupID, group.MemberScope, 1, 25)
	if got := helperGroupMemberIDs(members); !reflect.DeepEqual(got, []string{"agent-sync-b1"}) {
		t.Fatalf("sync group members = %v, want exactly [agent-sync-b1]", got)
	}
	if members.Total != 1 {
		t.Fatalf("sync group member total = %d, want 1", members.Total)
	}

	body, status := helperGroupGET(t, base+"/api/v1/sync/sessions?view=everything")
	if status != http.StatusBadRequest {
		t.Fatalf("unknown sync view status = %d, want 400 (body %s)", status, body)
	}
	// The sync route names every refused query one way; only the sessions and
	// search routes keep grouped_view_unknown, where an unknown view is the
	// only cause that code reports.
	if code := helperGroupErrorCode(body); code != "sync_page_query_invalid" {
		t.Fatalf("unknown sync view error code = %q, want sync_page_query_invalid", code)
	}
}
