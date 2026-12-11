package api

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
)

const groupedScopeDrainFixturePath = "testdata/grouped_scope_drain.yaml"

//go:embed testdata/grouped_scope_drain.yaml
var groupedScopeDrainYAML []byte

type groupedScopeDrainFixture struct {
	RequiredNames []string                `yaml:"requiredNames"`
	Cases         []groupedScopeDrainCase `yaml:"cases"`
}

type groupedScopeDrainCase struct {
	Name          string `yaml:"name"`
	Why           string `yaml:"why"`
	Owners        int    `yaml:"owners"`
	PerPage       int    `yaml:"perPage"`
	ScopeCacheMax int    `yaml:"scopeCacheMax"`
	ProductionCap bool   `yaml:"productionCap"`
	PagesRead     int    `yaml:"pagesRead"`
	Passes        int    `yaml:"passes"`
	ScopesIssued  int    `yaml:"scopesIssued"`
	Expand        string `yaml:"expand"`
}

// The expand values a drain case may name.
const (
	groupedScopeDrainExpandEvery        = "every"
	groupedScopeDrainExpandFirstAndLast = "first-and-last"
)

// cacheMax is the member scope cap the case runs under.
func (tc groupedScopeDrainCase) cacheMax() int {
	if tc.ProductionCap {
		return memberScopeMaxEntries
	}
	return tc.ScopeCacheMax
}

// TestGroupedScopesSurviveReadingEveryPage reads the grouped sync list through
// the real route the way the share chooser does, then checks every helper group
// the last read returned, in its items and its nextItems. Each scope must still
// resolve in the cache, and the expanded groups must answer 200 over the member
// route. The cache must hold exactly one scope per distinct group the reads
// returned: a read that issued a scope for a unit it did not return, or that
// issued a new scope for a group it had already scoped, raises that count. A
// read that left nextItems without their groups fails the one-group-per-unit
// check. The page loop checks every page number and stops at the last page the
// seeded library fills, so a paging regression fails here by name instead of
// reading forever.
func TestGroupedScopesSurviveReadingEveryPage(t *testing.T) {
	var fixture groupedScopeDrainFixture
	if err := testutil.DecodeNamedFixtureYAML(groupedScopeDrainYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", groupedScopeDrainFixturePath, err)
	}
	readsEveryPageTwice, largerThanCache, aboveHalfTheProductionCap := false, false, false
	for _, tc := range fixture.Cases {
		if tc.PagesRead == 0 && tc.Passes >= 2 {
			readsEveryPageTwice = true
		}
		if tc.Owners > tc.cacheMax() {
			largerThanCache = true
		}
		if tc.ProductionCap && tc.PagesRead == 0 && tc.Owners > memberScopeMaxEntries/2 {
			aboveHalfTheProductionCap = true
		}
	}
	if !readsEveryPageTwice {
		t.Fatalf("%s has no case that reads every page more than once, so a refresh is never shown to reuse its scopes", groupedScopeDrainFixturePath)
	}
	if !largerThanCache {
		t.Fatalf("%s has no case whose library holds more groups than its scope cache, so a read that scoped every group in the library would pass", groupedScopeDrainFixturePath)
	}
	if !aboveHalfTheProductionCap {
		t.Fatalf("%s has no case that reads every page of more than %d groups at the production cap of %d, so a read that scoped each group twice would pass", groupedScopeDrainFixturePath, memberScopeMaxEntries/2, memberScopeMaxEntries)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			perPage, err := schema.NewPageSize(tc.PerPage)
			if err != nil {
				t.Fatalf("fixture perPage %d is outside the closed set: %v", tc.PerPage, err)
			}
			caseIsShaped := tc.Owners > int(perPage) &&
				tc.ProductionCap == (tc.ScopeCacheMax == 0) &&
				tc.Passes > 0 &&
				tc.PagesRead >= 0 &&
				tc.ScopesIssued > 0
			if !caseIsShaped {
				t.Fatalf("case %s needs more owners than one page, either productionCap or a positive scopeCacheMax, a positive pass and scope count, and a non-negative page count", tc.Name)
			}
			if tc.Expand != groupedScopeDrainExpandEvery && tc.Expand != groupedScopeDrainExpandFirstAndLast {
				t.Fatalf("case %s expand = %q, want %s or %s", tc.Name, tc.Expand, groupedScopeDrainExpandEvery, groupedScopeDrainExpandFirstAndLast)
			}
			// A stray scope must raise the count below rather than be evicted
			// by a scope the read returned, so the cache needs room above it.
			if tc.ScopesIssued >= tc.cacheMax() {
				t.Fatalf("case %s expects %d scopes in a cache of %d; leave room above the count so a stray scope shows instead of being evicted", tc.Name, tc.ScopesIssued, tc.cacheMax())
			}
			lastPage := (tc.Owners + int(perPage) - 1) / int(perPage)

			db := storetest.Open(t)
			seeds := make([]helperGroupListingSession, 0, tc.Owners*2)
			for i := range tc.Owners {
				owner := fmt.Sprintf("agent-owner-%04d", i)
				start := int64(1_000_000 - i*10)
				seeds = append(seeds,
					helperGroupListingSession{ID: owner, StartMs: start, Purpose: "interaction", Origin: "user", Pushable: true},
					helperGroupListingSession{ID: fmt.Sprintf("agent-helper-%04d", i), StartMs: start + 1, Purpose: "helper_review", Origin: "agent", Owner: owner, OwnerState: "target_known", Pushable: true},
				)
			}
			seedHelperGroupSessions(t, db, seeds)
			selection := config.SelectionConfig{Mode: config.SelectionModeAll}
			server := NewServer(ServerConfig{
				Port:     0,
				Store:    db,
				Config:   &config.Config{Selection: selection},
				Provider: NewStoreDataProvider(db, sessionvisibility.New(selection)),
			})
			if !tc.ProductionCap {
				server.memberScopes = newMemberScopeCache(memberScopeTTL, tc.ScopeCacheMax)
			} else if server.memberScopes.max != memberScopeMaxEntries {
				t.Fatalf("the server's scope cache caps at %d, want the production cap %d", server.memberScopes.max, memberScopeMaxEntries)
			}
			_, base := serveHelperGroupServer(t, server)

			var held []schema.HelperGroupSummary
			returned := map[string]bool{}
			for pass := 1; pass <= tc.Passes; pass++ {
				// A new pass is a refresh: the client drops what it held.
				held = held[:0]
				for page := 1; tc.PagesRead == 0 || page <= tc.PagesRead; page++ {
					if page > lastPage {
						t.Fatalf("pass %d reads page %d, past the last page %d of %d units at %d per page: the list never ended", pass, page, lastPage, tc.Owners, int(perPage))
					}
					values := url.Values{"view": {groupedViewValue}, "page": {fmt.Sprint(page)}, "perPage": {fmt.Sprint(int(perPage))}}
					body, status := helperGroupGET(t, base+route.LocalListSyncSessionsGrouped.Pattern()+"?"+values.Encode())
					if status != http.StatusOK {
						t.Fatalf("pass %d page %d status = %d, want 200 (body %s)", pass, page, status, body)
					}
					var payload schema.LocalSessionListPayload
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("decode pass %d page %d: %v", pass, page, err)
					}
					if payload.Page != page {
						t.Fatalf("pass %d asked for page %d and got page %d", pass, page, payload.Page)
					}
					if len(payload.Items) == 0 {
						t.Fatalf("pass %d page %d carries no units", pass, page)
					}
					for _, item := range append(append([]schema.LocalSessionListItem(nil), payload.Items...), payload.NextItems...) {
						if len(item.HelperGroups) != 1 {
							t.Fatalf("pass %d page %d unit carries %d helper groups, want the one its owner holds", pass, page, len(item.HelperGroups))
						}
						held = append(held, item.HelperGroups[0])
						returned[item.HelperGroups[0].GroupID] = true
					}
					if len(payload.NextItems) == 0 {
						break
					}
				}
			}

			if len(returned) != tc.ScopesIssued {
				t.Fatalf("the reads returned %d distinct groups, want %d", len(returned), tc.ScopesIssued)
			}
			if got := server.memberScopes.len(); got != tc.ScopesIssued {
				t.Fatalf("the server holds %d member scopes after the reads, want %d, one per distinct group returned: a read issued a scope for a unit it did not return, or a new scope for a group it had already scoped", got, tc.ScopesIssued)
			}
			for _, group := range held {
				record, live := server.lookupMemberScope(group.MemberScope)
				if !live || record.GroupID != group.GroupID {
					t.Fatalf("helper group %s's scope from the latest read no longer resolves (live=%v, group=%q): it was evicted or expired", group.GroupID, live, record.GroupID)
				}
			}

			expand := held
			if tc.Expand == groupedScopeDrainExpandFirstAndLast {
				expand = []schema.HelperGroupSummary{held[0], held[len(held)-1]}
			}
			for _, group := range expand {
				membersPath, err := route.LocalListLocalHelperGroupMembersPath(group.GroupID)
				if err != nil {
					t.Fatalf("member path for helper group %s: %v", group.GroupID, err)
				}
				values := url.Values{"scope": {group.MemberScope}, "page": {"1"}, "perPage": {fmt.Sprint(int(schema.PageSize25))}}
				body, status := helperGroupGET(t, base+membersPath+"?"+values.Encode())
				if status != http.StatusOK {
					t.Fatalf("expanding helper group %s answers %d %s (body %s), want 200: a unit of the latest read lost its member scope", group.GroupID, status, helperGroupErrorCode(body), body)
				}
			}
		})
	}
}
