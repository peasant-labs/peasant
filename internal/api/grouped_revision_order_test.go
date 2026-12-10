package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
)

// groupedRevisionOrderFixture names the revision order fixture once, for the
// embed and for every message that points at it.
const groupedRevisionOrderFixture = "testdata/grouped_revision_order.yaml"

//go:embed testdata/grouped_revision_order.yaml
var groupedRevisionOrderYAML []byte

// The reads and writes a revision order case may name.
const (
	groupedRevisionReadSync     = "sync"
	groupedRevisionReadSessions = "sessions"
	groupedRevisionReadMembers  = "members"
	groupedRevisionWriteRow     = "ordinary"
	groupedRevisionWriteHelper  = "helper"
	groupedRevisionBeforeWrite  = "before-write"
	groupedRevisionAfterWrite   = "after-write"
)

// pausingGather holds one armed gather after it collects its rows, until the
// test has written to the store and calls release. The test's cleanup also
// releases it, so a case that fails while a gather is held does not leave that
// request blocked on a server that is shutting down.
type pausingGather struct {
	armed    atomic.Bool
	gathered chan struct{}
	resume   chan struct{}
	release  func()
}

func pauseGroupedGathers(t *testing.T, server *Server, variants ...GroupedRouteVariant) *pausingGather {
	t.Helper()
	pause := &pausingGather{gathered: make(chan struct{}, 1), resume: make(chan struct{})}
	var released sync.Once
	pause.release = func() { released.Do(func() { close(pause.resume) }) }
	t.Cleanup(pause.release)
	for _, variant := range variants {
		source, ok := server.groupedSource(variant)
		if !ok {
			t.Fatalf("grouped variant %s has no registered source to pause", variant)
		}
		inner := source.Gather
		if err := server.RegisterGroupedRouteVariant(GroupedVariantSource{
			Variant: variant,
			Gather: func(ctx context.Context, filters GroupedFilters) ([]GroupedCandidate, error) {
				candidates, err := inner(ctx, filters)
				if pause.armed.CompareAndSwap(true, false) {
					pause.gathered <- struct{}{}
					<-pause.resume
				}
				return candidates, err
			},
		}); err != nil {
			t.Fatalf("register the pausing %s source: %v", variant, err)
		}
	}
	return pause
}

type groupedRevisionAnswer struct {
	status   int
	body     []byte
	revision string
	rows     int
}

// TestGroupedPageRevisionBoundsItsRows writes to the store while a grouped read
// is between its gather and its answer. A first page must carry the revision
// from before the write, and a later page that gathered must carry the one the
// write made. The gather cache must not keep the interrupted set, and must
// keep the set of the next read, which no write interrupted.
func TestGroupedPageRevisionBoundsItsRows(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string `yaml:"name"`
			Read    string `yaml:"read"`
			Page    int    `yaml:"page"`
			Write   string `yaml:"write"`
			Carries string `yaml:"carries"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(groupedRevisionOrderYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", groupedRevisionOrderFixture, err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			seedHelperGroupSessions(t, db, []helperGroupListingSession{
				{ID: "agent-order-owner", StartMs: 3000, Purpose: "interaction", Origin: "user", Pushable: true},
				{ID: "agent-order-helper-1", StartMs: 3001, Purpose: "helper_review", Origin: "agent", Owner: "agent-order-owner", OwnerState: "target_known", Pushable: true},
				{ID: "agent-order-2", StartMs: 2000, Purpose: "interaction", Origin: "user", Pushable: true},
				{ID: "agent-order-3", StartMs: 1000, Purpose: "interaction", Origin: "user", Pushable: true},
			})
			var written helperGroupListingSession
			switch tc.Write {
			case groupedRevisionWriteRow:
				written = helperGroupListingSession{ID: "agent-order-written", StartMs: 4000, Purpose: "interaction", Origin: "user", Pushable: true}
			case groupedRevisionWriteHelper:
				written = helperGroupListingSession{ID: "agent-order-helper-2", StartMs: 3002, Purpose: "helper_review", Origin: "agent", Owner: "agent-order-owner", OwnerState: "target_known", Pushable: true}
			default:
				t.Fatalf("case %s write = %q, want %s or %s", tc.Name, tc.Write, groupedRevisionWriteRow, groupedRevisionWriteHelper)
			}
			selection := config.SelectionConfig{Mode: config.SelectionModeAll}
			server, base := serveHelperGroupServer(t, NewServer(ServerConfig{
				Port:     0,
				Store:    db,
				Config:   &config.Config{Selection: selection},
				Provider: NewStoreDataProvider(db, sessionvisibility.New(selection)),
			}))
			pause := pauseGroupedGathers(t, server, GroupedRouteSessions, GroupedRouteSync)

			var target string
			if tc.Page < 1 {
				t.Fatalf("case %s page = %d, want a page of at least 1", tc.Name, tc.Page)
			}
			pageOne := url.Values{"view": {groupedViewValue}, "page": {"1"}, "perPage": {fmt.Sprint(int(schema.PageSize25))}}.Encode()
			pageRead := url.Values{"view": {groupedViewValue}, "page": {fmt.Sprint(tc.Page)}, "perPage": {fmt.Sprint(int(schema.PageSize25))}}.Encode()
			switch tc.Read {
			case groupedRevisionReadSync:
				target = base + route.LocalListSyncSessionsGrouped.Pattern() + "?" + pageRead
			case groupedRevisionReadSessions:
				target = base + route.LocalListSessions.Pattern() + "?" + pageRead
			case groupedRevisionReadMembers:
				body, status := helperGroupGET(t, base+route.LocalListSyncSessionsGrouped.Pattern()+"?"+pageOne)
				if status != http.StatusOK {
					t.Fatalf("grouped sync list status = %d, want 200 (body %s)", status, body)
				}
				var list schema.LocalSessionListPayload
				if err := json.Unmarshal(body, &list); err != nil {
					t.Fatalf("decode the grouped sync list: %v", err)
				}
				group := list.Items[0].HelperGroups
				if len(group) != 1 {
					t.Fatalf("the first unit carries %d helper groups, want 1", len(group))
				}
				membersPath, err := route.LocalListLocalHelperGroupMembersPath(group[0].GroupID)
				if err != nil {
					t.Fatalf("member path: %v", err)
				}
				target = base + membersPath + "?" + url.Values{"scope": {group[0].MemberScope}, "page": {fmt.Sprint(tc.Page)}, "perPage": {fmt.Sprint(int(schema.PageSize25))}}.Encode()
			default:
				t.Fatalf("case %s read = %q, want %s, %s or %s", tc.Name, tc.Read, groupedRevisionReadSync, groupedRevisionReadSessions, groupedRevisionReadMembers)
			}

			before, err := db.Revision(ctx)
			if err != nil {
				t.Fatalf("read the store revision: %v", err)
			}
			pause.armed.Store(true)
			answered := make(chan groupedRevisionAnswer, 1)
			go func() { answered <- groupedRevisionGET(target, tc.Read) }()
			select {
			case <-pause.gathered:
			case <-time.After(10 * time.Second):
				t.Fatalf("GET %s did not gather within 10s", target)
			}
			seedHelperGroupSessions(t, db, []helperGroupListingSession{written})
			after, err := db.Revision(ctx)
			if err != nil {
				t.Fatalf("read the store revision after the write: %v", err)
			}
			if after == before {
				t.Fatalf("writing %s did not move the store revision %s", written.ID, before)
			}
			pause.release()
			first := <-answered
			second := groupedRevisionGET(target, tc.Read)
			for _, answer := range []groupedRevisionAnswer{first, second} {
				if answer.status != http.StatusOK {
					t.Fatalf("GET %s status = %d, want 200 (body %s)", target, answer.status, answer.body)
				}
			}
			switch tc.Carries {
			case groupedRevisionBeforeWrite:
				if first.revision != before {
					t.Fatalf("page %d, which the write interrupted, carries revision %s, want %s from before the write (the write made %s): a first page's revision must never be newer than its rows", tc.Page, first.revision, before, after)
				}
			case groupedRevisionAfterWrite:
				if first.revision != after {
					t.Fatalf("page %d, which the write interrupted, carries revision %s, want %s, which the write made (before it, %s): a later page that gathers must carry the revision read after its gather, or a write during that gather leaves it under its first page's revision", tc.Page, first.revision, after, before)
				}
			default:
				t.Fatalf("case %s carries = %q, want %s or %s", tc.Name, tc.Carries, groupedRevisionBeforeWrite, groupedRevisionAfterWrite)
			}
			if second.revision != after || second.rows != first.rows+1 {
				t.Fatalf("the next read carries revision %s with %d rows, want %s with %d: the revision moves with the rows", second.revision, second.rows, after, first.rows+1)
			}
			var listed GroupedRouteVariant
			switch tc.Read {
			case groupedRevisionReadSync:
				listed = GroupedRouteSync
			case groupedRevisionReadSessions:
				listed = GroupedRouteSessions
			default:
				// A member read replays its scope and never uses the gather cache.
				return
			}
			filters := GroupedFilters{Variant: listed}
			if _, held := server.groupedGathers.lookup(groupedGatherKey{Filters: filters, Revision: before}); held {
				t.Fatalf("the gather cache holds the set the write interrupted under revision %s: a set gathered across a write is not the store at that revision, and a later page that read %s before the write would reuse rows from after it", before, before)
			}
			if _, held := server.groupedGathers.lookup(groupedGatherKey{Filters: filters, Revision: after}); !held {
				t.Fatalf("the gather cache holds no set for the read at revision %s, which no write interrupted", after)
			}
		})
	}
}

// groupedRevisionGET reads one grouped list or member page without a test
// handle, so it can run on its own goroutine, and reports its revision and row
// count.
func groupedRevisionGET(target, read string) groupedRevisionAnswer {
	response, err := http.Get(target)
	if err != nil {
		return groupedRevisionAnswer{body: []byte(err.Error())}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return groupedRevisionAnswer{body: []byte(err.Error())}
	}
	answer := groupedRevisionAnswer{status: response.StatusCode, body: body}
	if response.StatusCode != http.StatusOK {
		return answer
	}
	if read == groupedRevisionReadMembers {
		var members schema.LocalHelperMembersPayload
		if err := json.Unmarshal(body, &members); err != nil {
			answer.status = 0
			return answer
		}
		answer.revision, answer.rows = members.Revision, members.Total
		return answer
	}
	var list schema.LocalSessionListPayload
	if err := json.Unmarshal(body, &list); err != nil {
		answer.status = 0
		return answer
	}
	answer.revision, answer.rows = list.Revision, list.Total
	return answer
}
