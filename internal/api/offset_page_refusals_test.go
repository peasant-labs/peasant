package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// offsetPageRefusalsFixture names the paging refusal fixture once, for the
// embed and for every message that points at it.
const offsetPageRefusalsFixture = "testdata/offset_page_refusals.yaml"

//go:embed testdata/offset_page_refusals.yaml
var offsetPageRefusalsYAML []byte

type offsetPageRefusalCase struct {
	Name     string `yaml:"name"`
	Path     string `yaml:"path"`
	Status   int    `yaml:"status"`
	Code     string `yaml:"code"`
	Fragment string `yaml:"fragment"`
	Gathers  int64  `yaml:"gathers"`
}

// TestOffsetPagingRefusedBeforeTheGather sends each fixture request to the
// mounted offset-paged routes (grouped sessions and search, helper group
// members, child sessions) and counts the grouped gathers it causes. A refused
// page or page size must answer before any gather, and an accepted grouped or
// members page must gather exactly once.
func TestOffsetPagingRefusedBeforeTheGather(t *testing.T) {
	var fixture struct {
		RequiredNames []string                `yaml:"requiredNames"`
		Cases         []offsetPageRefusalCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(offsetPageRefusalsYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", offsetPageRefusalsFixture, err)
	}
	db := storetest.Open(t)
	seedGroupedRouteBoundarySessions(t, db)
	selection := config.SelectionConfig{Mode: config.SelectionModeAll}
	server, base := serveHelperGroupServer(t, NewServer(ServerConfig{
		Port:     0,
		Store:    db,
		Config:   &config.Config{Selection: selection},
		Provider: NewStoreDataProvider(db, sessionvisibility.New(selection)),
	}))
	var gathers atomic.Int64
	countGroupedGathers(t, server, &gathers, GroupedRouteSessions, GroupedRouteSearch)
	body, status := helperGroupGET(t, base+schemaroute.LocalListSessions.Pattern()+"?view=grouped")
	if status != http.StatusOK {
		t.Fatalf("grouped list for the member scope: status %d (body %s)", status, body)
	}
	var list schema.LocalSessionListPayload
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	group := helperGroupFirstGroup(t, list)
	members := strings.NewReplacer("{groupId}", group.GroupID, "{scope}", group.MemberScope)

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if (tc.Status == http.StatusOK) != (tc.Code == "") || (tc.Code == "") != (tc.Fragment == "") {
				t.Fatalf("case %s must name an error code and a message fragment exactly when it is refused", tc.Name)
			}
			gathers.Store(0)
			body, status := helperGroupGET(t, base+members.Replace(tc.Path))
			if status != tc.Status {
				t.Fatalf("GET %s status = %d, want %d (body %s)", tc.Path, status, tc.Status, body)
			}
			if code := helperGroupErrorCode(body); code != tc.Code {
				t.Fatalf("GET %s code = %q, want %q (body %s)", tc.Path, code, tc.Code, body)
			}
			if !strings.Contains(string(body), tc.Fragment) {
				t.Fatalf("GET %s message does not name the cause %q (body %s)", tc.Path, tc.Fragment, body)
			}
			if got := gathers.Load(); got != tc.Gathers {
				t.Fatalf("GET %s gathered %d times, want %d", tc.Path, got, tc.Gathers)
			}
		})
	}
}

// countGroupedGathers wraps each registered grouped source of a serving server
// so every gather it runs adds one to count.
func countGroupedGathers(t *testing.T, server *Server, count *atomic.Int64, variants ...GroupedRouteVariant) {
	t.Helper()
	for _, variant := range variants {
		source, ok := server.groupedSource(variant)
		if !ok {
			t.Fatalf("grouped variant %s has no registered source to count", variant)
		}
		inner := source.Gather
		if err := server.RegisterGroupedRouteVariant(GroupedVariantSource{
			Variant: variant,
			Gather: func(ctx context.Context, filters GroupedFilters) ([]GroupedCandidate, error) {
				count.Add(1)
				return inner(ctx, filters)
			},
		}); err != nil {
			t.Fatalf("register the counting %s source: %v", variant, err)
		}
	}
}
