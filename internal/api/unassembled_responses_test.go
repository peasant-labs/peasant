package api

import (
	"context"
	_ "embed"
	"net/http"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/unassembled_responses.yaml
var unassembledResponsesYAML []byte

// unassembledProvider reads the real store and answers a quality page that
// breaks the contract.
type unassembledProvider struct{ *StoreDataProvider }

func (unassembledProvider) QualityPage(context.Context, int, schema.PageSize) (*schema.QualityPage, error) {
	return &schema.QualityPage{}, nil
}

// TestUnassembledResponsesLogTheirCause covers the answers that only say to
// look in the server's log: the cause must be there, and not in the answer.
func TestUnassembledResponsesLogTheirCause(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string   `yaml:"name"`
			Path   string   `yaml:"path"`
			Code   string   `yaml:"code"`
			Logged []string `yaml:"logged"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(unassembledResponsesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			db := storetest.Open(t)
			seedGroupedRouteBoundarySessions(t, db)
			selection := config.SelectionConfig{Mode: config.SelectionModeAll}
			provider := NewStoreDataProvider(db, sessionvisibility.New(selection))
			server, base := startHelperGroupServerHandle(t, ServerConfig{
				Port: 0, Store: db, Config: &config.Config{Selection: selection}, Provider: unassembledProvider{provider},
			})
			sessions := GroupedFilters{Variant: GroupedRouteSessions}
			candidates, err := provider.GroupedCandidates(context.Background(), sessions)
			if err != nil {
				t.Fatal(err)
			}
			group := buildGroupedView(candidates).groups[0].groupID
			scope, err := server.memberScopes.issue(memberScopeRecord{GroupID: group, Filters: sessions, BrowsingRevision: server.groupedRevision})
			if err != nil {
				t.Fatal(err)
			}
			for _, variant := range AllGroupedRouteVariants {
				err := server.RegisterGroupedRouteVariant(GroupedVariantSource{
					Variant: variant,
					Gather: func(context.Context, GroupedFilters) ([]GroupedCandidate, error) {
						rows := append([]GroupedCandidate(nil), candidates...)
						for i := range rows {
							rows[i].Summary.ID = ""
						}
						return rows, nil
					},
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			logs := CaptureErrorLog(t)

			body, status := helperGroupGET(t, base+strings.NewReplacer("{groupId}", group, "{scope}", scope).Replace(tc.Path))

			if code := helperGroupErrorCode(body); status != http.StatusInternalServerError || code != tc.Code {
				t.Fatalf("GET %s = %d %q, want 500 %q (body %s)", tc.Path, status, code, tc.Code, body)
			}
			for _, fragment := range tc.Logged {
				if !strings.Contains(logs.String(), fragment) {
					t.Errorf("the log does not carry %q: %s", fragment, logs)
				}
				if strings.Contains(string(body), fragment) {
					t.Errorf("the answer carries %q: %s", fragment, body)
				}
			}
		})
	}
}
