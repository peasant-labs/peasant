package api

import (
	"context"
	_ "embed"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

// groupedPageRefusalsFixture names the paging refusal fixture once, for the
// embed and for every message that points at it.
const groupedPageRefusalsFixture = "testdata/grouped_page_refusals.yaml"

//go:embed testdata/grouped_page_refusals.yaml
var groupedPageRefusalsYAML []byte

type groupedPageRefusalCase struct {
	Name    string `yaml:"name"`
	Path    string `yaml:"path"`
	Status  int    `yaml:"status"`
	Code    string `yaml:"code"`
	Gathers int64  `yaml:"gathers"`
}

// TestGroupedPagingRefusedBeforeTheGather sends each fixture request to the
// mounted grouped sessions and search routes and counts the grouped gathers it
// causes. A refused page or page size must answer before any gather, and an
// accepted page must gather exactly once.
func TestGroupedPagingRefusedBeforeTheGather(t *testing.T) {
	var fixture struct {
		RequiredNames []string                 `yaml:"requiredNames"`
		Cases         []groupedPageRefusalCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(groupedPageRefusalsYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", groupedPageRefusalsFixture, err)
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

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if (tc.Status == http.StatusOK) != (tc.Code == "") {
				t.Fatalf("case %s must name an error code exactly when it is refused", tc.Name)
			}
			gathers.Store(0)
			body, status := helperGroupGET(t, base+tc.Path)
			if status != tc.Status {
				t.Fatalf("GET %s status = %d, want %d (body %s)", tc.Path, status, tc.Status, body)
			}
			if code := helperGroupErrorCode(body); code != tc.Code {
				t.Fatalf("GET %s code = %q, want %q (body %s)", tc.Path, code, tc.Code, body)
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
