package api

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
)

// The measurements behind the member scope cache's and the grouped gather
// cache's bounds (memberScopeMaxEntries, groupedGatherMaxEntries and
// groupedGatherTTL). Reproduce them with:
//
//	go test -run '^$' -bench 'BenchmarkMemberScopeIssue' ./internal/api/
//	go test -run '^$' -bench 'BenchmarkGroupedListRead' -benchtime 10x ./internal/api/
//
// B/entry and B/candidate are the heap still allocated after a garbage
// collection, divided by the entries or candidates held. Scope records use
// production-shaped group ids. The seeded sessions carry no title or message
// text, so a library with long titles holds more per candidate. The gather
// measurement warms the store first, so one-time store setup is not counted.

// groupedBenchLibrarySizes are the library sizes the grouped list read is
// measured at: a typical library, and one large enough that a full read spans
// many pages.
var groupedBenchLibrarySizes = []int{500, 2000}

// BenchmarkMemberScopeIssue measures one issue on a full cache: handing back a
// live scope for a record already issued, and minting a scope for a new record,
// which evicts the least recently issued one. It reports the heap one entry
// holds, for a record with no filters and for one with a search and a project.
func BenchmarkMemberScopeIssue(b *testing.B) {
	plain := func(i int) memberScopeRecord {
		return memberScopeRecord{GroupID: groupedGroupID("bench", fmt.Sprint(i)), Filters: GroupedFilters{Variant: GroupedRouteSync}, BrowsingRevision: "r1"}
	}
	// Each record clones its filter strings, as records issued by separate
	// requests hold separately parsed copies, so the entry heap counts them.
	filtered := func(i int) memberScopeRecord {
		return memberScopeRecord{
			GroupID: groupedGroupID("bench", fmt.Sprint(i)),
			Filters: GroupedFilters{
				Variant:     GroupedRouteSearch,
				SearchQuery: strings.Clone("a search query of ordinary length"),
				SearchLimit: 50,
				ProjectHash: schema.ProjectHash(strings.Clone(helperGroupFixtureProjectHash.String())),
			},
			BrowsingRevision: "r1",
		}
	}
	full := func(b *testing.B, record func(int) memberScopeRecord) *memberScopeCache {
		b.Helper()
		cache := newMemberScopeCache(memberScopeTTL, memberScopeMaxEntries)
		for i := range memberScopeMaxEntries {
			if _, err := cache.issue(record(i)); err != nil {
				b.Fatalf("issue %d: %v", i, err)
			}
		}
		return cache
	}
	for _, shape := range []struct {
		name   string
		record func(int) memberScopeRecord
	}{{"plain", plain}, {"search-and-project", filtered}} {
		b.Run(shape.name+"/entry-heap", func(b *testing.B) {
			for range b.N {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				cache := full(b, shape.record)
				runtime.GC()
				runtime.ReadMemStats(&after)
				b.ReportMetric(heapGrowth(b, before, after)/float64(memberScopeMaxEntries), "B/entry")
				runtime.KeepAlive(cache)
			}
		})
	}
	b.Run("reuse-a-live-scope", func(b *testing.B) {
		cache := full(b, plain)
		live := make([]memberScopeRecord, memberScopeMaxEntries)
		for i := range live {
			live[i] = plain(i)
		}
		b.ResetTimer()
		for i := range b.N {
			if _, err := cache.issue(live[i%len(live)]); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("new-record-evicts", func(b *testing.B) {
		cache := full(b, plain)
		fresh := make([]memberScopeRecord, b.N)
		for i := range fresh {
			fresh[i] = plain(memberScopeMaxEntries + i)
		}
		b.ResetTimer()
		for i := range b.N {
			if _, err := cache.issue(fresh[i]); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkGroupedListRead measures, per route and library size, one gather
// with the heap each held candidate costs, and one full read of every page of
// the grouped list over HTTP, with the gather cache and with a cache whose sets
// expire at once, so every page gathers.
func BenchmarkGroupedListRead(b *testing.B) {
	// The server logs every request; keep that out of the benchmark output.
	previous := log.Writer()
	log.SetOutput(io.Discard)
	b.Cleanup(func() { log.SetOutput(previous) })
	for _, sessions := range groupedBenchLibrarySizes {
		db, err := store.Open(filepath.Join(b.TempDir(), "grouped-bench.db"))
		if err != nil {
			b.Fatalf("open the benchmark store: %v", err)
		}
		b.Cleanup(func() { _ = db.Close() })
		seeds := make([]helperGroupListingSession, 0, sessions)
		for i := range sessions {
			seeds = append(seeds, helperGroupListingSession{ID: fmt.Sprintf("agent-bench-%05d", i), StartMs: int64(1_000_000 - i), Purpose: "interaction", Origin: "user", Pushable: true})
		}
		seedHelperGroupSessions(b, db, seeds)
		selection := config.SelectionConfig{Mode: config.SelectionModeAll}
		serve := func(gathers *groupedGatherCache) (*Server, string) {
			server := NewServer(ServerConfig{
				Port:     0,
				Store:    db,
				Config:   &config.Config{Selection: selection},
				Provider: NewStoreDataProvider(db, sessionvisibility.New(selection)),
			})
			server.groupedGathers = gathers
			return serveHelperGroupServer(b, server)
		}
		cachedServer, cachedBase := serve(newGroupedGatherCache(groupedGatherTTL, groupedGatherMaxEntries))
		_, uncachedBase := serve(newGroupedGatherCache(0, groupedGatherMaxEntries))
		pages := (sessions + int(schema.PageSize25) - 1) / int(schema.PageSize25)

		for _, read := range []struct {
			variant GroupedRouteVariant
			path    string
		}{
			{GroupedRouteSync, route.LocalListSyncSessionsGrouped.Pattern()},
			{GroupedRouteSessions, route.LocalListSessions.Pattern()},
		} {
			name := fmt.Sprintf("%s/%d-sessions", read.variant, sessions)
			b.Run(name+"/gather", func(b *testing.B) {
				source, ok := cachedServer.groupedSource(read.variant)
				if !ok {
					b.Fatalf("no grouped %s source is registered", read.variant)
				}
				filters := GroupedFilters{Variant: read.variant}
				// Warm the store's statement cache, so the heap measured below
				// is the gathered set rather than one-time store setup.
				if _, err := source.Gather(context.Background(), filters); err != nil {
					b.Fatal(err)
				}
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				held, err := source.Gather(context.Background(), filters)
				if err != nil {
					b.Fatal(err)
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				if len(held) == 0 {
					b.Fatalf("the %s gather returned no candidates", read.variant)
				}
				perCandidate := heapGrowth(b, before, after) / float64(len(held))
				runtime.KeepAlive(held)
				b.ResetTimer()
				for range b.N {
					if _, err := source.Gather(context.Background(), filters); err != nil {
						b.Fatal(err)
					}
				}
				// Reported after the timed loop: ResetTimer drops metrics
				// reported before it.
				b.ReportMetric(perCandidate, "B/candidate")
			})
			for _, mode := range []struct {
				name string
				base string
			}{{"full-read-cached", cachedBase}, {"full-read-uncached", uncachedBase}} {
				b.Run(name+"/"+mode.name, func(b *testing.B) {
					for range b.N {
						for page := 1; page <= pages; page++ {
							target := fmt.Sprintf("%s%s?view=%s&page=%d&perPage=%d", mode.base, read.path, groupedViewValue, page, int(schema.PageSize25))
							if body, status := helperGroupGET(b, target); status != http.StatusOK {
								b.Fatalf("GET %s status = %d (body %s)", target, status, body)
							}
						}
					}
				})
			}
		}
	}
}

// heapGrowth is the heap allocated between two collections. A heap that shrank
// across the measured step means something else freed memory during it, so the
// figure would be meaningless, and the benchmark fails instead of reporting it.
func heapGrowth(b *testing.B, before, after runtime.MemStats) float64 {
	b.Helper()
	growth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	if growth < 0 {
		b.Fatalf("the heap shrank by %d bytes across the measured step; rerun the benchmark on a quiet machine", -growth)
	}
	return float64(growth)
}
