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
	PagesRead     int    `yaml:"pagesRead"`
	Passes        int    `yaml:"passes"`
}

// TestGroupedScopesSurviveReadingEveryPage reads the grouped sync list through
// the real route the way the share chooser does, over a capped member scope
// cache, and then expands every helper group the last read returned, in its
// items and its nextItems. A list read that issued scopes for units it did not
// return would evict the scopes of the first pages, and their expansion would
// answer 409 group_scope_expired; a read that left nextItems without their
// groups would fail the one-group-per-unit check.
func TestGroupedScopesSurviveReadingEveryPage(t *testing.T) {
	var fixture groupedScopeDrainFixture
	if err := testutil.DecodeNamedFixtureYAML(groupedScopeDrainYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", groupedScopeDrainFixturePath, err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			perPage, err := schema.NewPageSize(tc.PerPage)
			if err != nil {
				t.Fatalf("fixture perPage %d is outside the closed set: %v", tc.PerPage, err)
			}
			if tc.Owners <= int(perPage) || tc.ScopeCacheMax <= 0 || tc.Passes <= 0 || tc.PagesRead < 0 {
				t.Fatalf("case %s needs more owners than one page, a positive cache cap and pass count, and a non-negative page count", tc.Name)
			}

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
			server.memberScopes = newMemberScopeCache(memberScopeTTL, tc.ScopeCacheMax)
			_, base := serveHelperGroupServer(t, server)

			var held []schema.HelperGroupSummary
			for pass := 1; pass <= tc.Passes; pass++ {
				// A new pass is a refresh: the client drops what it held.
				held = held[:0]
				for page := 1; tc.PagesRead == 0 || page <= tc.PagesRead; page++ {
					values := url.Values{"view": {groupedViewValue}, "page": {fmt.Sprint(page)}, "perPage": {fmt.Sprint(int(perPage))}}
					body, status := helperGroupGET(t, base+route.LocalListSyncSessionsGrouped.Pattern()+"?"+values.Encode())
					if status != http.StatusOK {
						t.Fatalf("pass %d page %d status = %d, want 200 (body %s)", pass, page, status, body)
					}
					var payload schema.LocalSessionListPayload
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatalf("decode pass %d page %d: %v", pass, page, err)
					}
					if len(payload.Items) == 0 {
						t.Fatalf("pass %d page %d carries no units", pass, page)
					}
					for _, item := range append(append([]schema.LocalSessionListItem(nil), payload.Items...), payload.NextItems...) {
						if len(item.HelperGroups) != 1 {
							t.Fatalf("pass %d page %d unit carries %d helper groups, want the one its owner holds", pass, page, len(item.HelperGroups))
						}
						held = append(held, item.HelperGroups[0])
					}
					if len(payload.NextItems) == 0 {
						break
					}
				}
			}

			for _, group := range held {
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
