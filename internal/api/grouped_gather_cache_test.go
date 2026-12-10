package api

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

// groupedGatherCacheFixture names the gather cache fixture once, for the embed
// and for every message that points at it.
const groupedGatherCacheFixture = "testdata/grouped_gather_cache.yaml"

//go:embed testdata/grouped_gather_cache.yaml
var groupedGatherCacheYAML []byte

type groupedGatherStep struct {
	Path           string `yaml:"path"`
	Gathers        int64  `yaml:"gathers"`
	Total          int    `yaml:"total"`
	Write          bool   `yaml:"write"`
	AdvanceSeconds int    `yaml:"advanceSeconds"`
}

// TestGroupedListReadGathersOncePerRevision runs each fixture case's reads,
// writes and clock moves against a fresh server and counts the grouped gathers
// each read causes.
func TestGroupedListReadGathersOncePerRevision(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string              `yaml:"name"`
			Steps []groupedGatherStep `yaml:"steps"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(groupedGatherCacheYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", groupedGatherCacheFixture, err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			db := storetest.Open(t)
			seeds := make([]helperGroupListingSession, 0, 90)
			for i := range 90 {
				seed := helperGroupListingSession{ID: fmt.Sprintf("agent-gather-%04d", i), StartMs: int64(100_000 - i), Purpose: "interaction", Origin: "user", Pushable: true}
				if i >= 60 {
					seed.ProjectHash = helperGroupFixtureSiblingProjectHash.String()
				}
				seeds = append(seeds, seed)
			}
			seedHelperGroupSessions(t, db, seeds)
			selection := config.SelectionConfig{Mode: config.SelectionModeAll}
			server := NewServer(ServerConfig{
				Port:     0,
				Store:    db,
				Config:   &config.Config{Selection: selection},
				Provider: NewStoreDataProvider(db, sessionvisibility.New(selection)),
			})
			var advanced atomic.Int64
			start := time.Now()
			server.groupedGathers.now = func() time.Time { return start.Add(time.Duration(advanced.Load())) }
			_, base := serveHelperGroupServer(t, server)
			var gathers atomic.Int64
			countGroupedGathers(t, server, &gathers, GroupedRouteSessions, GroupedRouteSync)

			written := 0
			for i, step := range tc.Steps {
				kinds := 0
				for _, set := range []bool{step.Path != "", step.Write, step.AdvanceSeconds > 0} {
					if set {
						kinds++
					}
				}
				if kinds != 1 {
					t.Fatalf("step %d must be exactly one of path, write and advanceSeconds", i)
				}
				switch {
				case step.Write:
					seedHelperGroupSessions(t, db, []helperGroupListingSession{{ID: fmt.Sprintf("agent-gather-write-%d", written), StartMs: int64(200_000 + written), Purpose: "interaction", Origin: "user", Pushable: true}})
					written++
				case step.AdvanceSeconds > 0:
					advanced.Add(int64(time.Duration(step.AdvanceSeconds) * time.Second))
				default:
					gathers.Store(0)
					body, status := helperGroupGET(t, base+step.Path)
					if status != http.StatusOK {
						t.Fatalf("step %d GET %s status = %d, want 200 (body %s)", i, step.Path, status, body)
					}
					var payload schema.LocalSessionListPayload
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("step %d decode %s: %v", i, step.Path, err)
					}
					if got := gathers.Load(); got != step.Gathers {
						t.Fatalf("step %d GET %s gathered %d times, want %d", i, step.Path, got, step.Gathers)
					}
					if payload.Total != step.Total {
						t.Fatalf("step %d GET %s partitioned %d units, want %d: the page read another read's candidate set", i, step.Path, payload.Total, step.Total)
					}
				}
			}
		})
	}
}

// TestGroupedGatherCacheDropsAnExpiredSetWithoutAnotherRead stores one set with
// a short lifetime and expects the cache to release it after the lifetime
// ends, with no further lookup or store.
func TestGroupedGatherCacheDropsAnExpiredSetWithoutAnotherRead(t *testing.T) {
	cache := newGroupedGatherCache(10*time.Millisecond, groupedGatherMaxEntries)
	cache.store(groupedGatherKey{Filters: GroupedFilters{Variant: GroupedRouteSync}, Revision: "1"}, []GroupedCandidate{{StableID: "agent-a"}})
	held := func() int {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return len(cache.entries)
	}
	deadline := time.Now().Add(5 * time.Second)
	for held() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the cache still holds %d expired sets 5s after a 10ms lifetime ended", held())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestGroupedGatherCacheHoldsAtMostItsCapAndReleasesWhatItDrops stores more
// sets than the cache's cap, under a lifetime no step reaches, and expects the
// oldest sets to be dropped: a lookup for them misses, and the garbage
// collector can free them. The cap is the memory bound the server promises, so
// a dropped set still reachable from the entries' backing array would break it
// without changing any lookup.
//
// The cache holds groupedGatherMaxEntries sets, and the test stores two more,
// because an array that has grown past the cap is what an in-place reslice
// would keep a dropped set alive in.
func TestGroupedGatherCacheHoldsAtMostItsCapAndReleasesWhatItDrops(t *testing.T) {
	cache := newGroupedGatherCache(time.Hour, groupedGatherMaxEntries)
	stored := groupedGatherMaxEntries + 2
	keys := make([]groupedGatherKey, stored)
	released := make([]weak.Pointer[GroupedCandidate], stored)
	storeOne := func(i int) {
		candidates := []GroupedCandidate{{StableID: fmt.Sprintf("agent-cap-%d", i)}}
		keys[i] = groupedGatherKey{Filters: GroupedFilters{Variant: GroupedRouteSync}, Revision: fmt.Sprint(i)}
		released[i] = weak.Make(&candidates[0])
		cache.store(keys[i], candidates)
	}
	for i := range stored {
		storeOne(i)
	}
	dropped := stored - groupedGatherMaxEntries
	for i, key := range keys {
		_, hit := cache.lookup(key)
		if want := i >= dropped; hit != want {
			t.Fatalf("after %d stores into a cache of %d, the lookup for set %d hit = %v, want %v: the cache must hold exactly the newest %d sets", stored, groupedGatherMaxEntries, i, hit, want, groupedGatherMaxEntries)
		}
	}
	runtime.GC()
	for i := range dropped {
		if released[i].Value() != nil {
			t.Fatalf("set %d was dropped from the cache but is still reachable after a garbage collection: the entries' backing array still holds it, so the cache holds more than %d sets in memory", i, groupedGatherMaxEntries)
		}
	}
}

// TestGroupedGatherCacheReleasesTheSetsItExpires stores three sets under a
// clock the test moves, moves it past their lifetime, and expects the next
// lookup to drop them so the garbage collector can free them. The lifetime is
// long enough that the cache's own drop timer never fires during the test, so
// the lookup's expiry drop is the only path that releases them.
//
// Three stores leave the entries' backing array with spare capacity, which is
// what an in-place reslice of the live tail would keep the expired sets in.
func TestGroupedGatherCacheReleasesTheSetsItExpires(t *testing.T) {
	cache := newGroupedGatherCache(time.Hour, groupedGatherMaxEntries)
	start := time.Now()
	var advanced atomic.Int64
	cache.now = func() time.Time { return start.Add(time.Duration(advanced.Load())) }
	const stored = 3
	released := make([]weak.Pointer[GroupedCandidate], stored)
	for i := range stored {
		candidates := []GroupedCandidate{{StableID: fmt.Sprintf("agent-expiry-%d", i)}}
		released[i] = weak.Make(&candidates[0])
		cache.store(groupedGatherKey{Filters: GroupedFilters{Variant: GroupedRouteSync}, Revision: fmt.Sprint(i)}, candidates)
	}
	advanced.Store(int64(2 * time.Hour))
	if _, hit := cache.lookup(groupedGatherKey{Filters: GroupedFilters{Variant: GroupedRouteSync}, Revision: "0"}); hit {
		t.Fatal("a lookup two lifetimes after the store hit an expired set")
	}
	runtime.GC()
	for i := range stored {
		if released[i].Value() != nil {
			t.Fatalf("set %d expired and was dropped but is still reachable after a garbage collection: the entries' backing array still holds it", i)
		}
	}
}
