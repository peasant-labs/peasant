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
// breaks the contract. Its row carries text.
type unassembledProvider struct {
	*StoreDataProvider
	text string
}

func (p unassembledProvider) QualityPage(context.Context, int, schema.PageSize) (*schema.QualityPage, error) {
	page := &schema.QualityPage{}
	page.Items = []schema.QualitySession{{Title: p.text}}
	return page, nil
}

// unassembledServer is a server whose grouped lists and quality page cannot be
// put together, with one helper group and the scope that opens its members.
type unassembledServer struct{ base, group, scope string }

// url fills the group and the scope in path.
func (s unassembledServer) url(path string) string {
	return s.base + strings.NewReplacer("{groupId}", s.group, "{scope}", s.scope).Replace(path)
}

// startUnassembledServer serves rows that cannot be put together. Every row
// carries text as its transcript preview. The settings live at configPath.
func startUnassembledServer(t *testing.T, text, configPath string) unassembledServer {
	t.Helper()
	db := storetest.Open(t)
	seedGroupedRouteBoundarySessions(t, db)
	selection := config.SelectionConfig{Mode: config.SelectionModeAll}
	provider := NewStoreDataProvider(db, sessionvisibility.New(selection))
	server, base := startHelperGroupServerHandle(t, ServerConfig{
		Port: 0, Store: db, Config: &config.Config{Selection: selection}, ConfigPath: configPath,
		Provider: unassembledProvider{StoreDataProvider: provider, text: text},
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
					rows[i].Summary.ID, rows[i].Summary.Preview = "", text
				}
				return rows, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return unassembledServer{base: base, group: group, scope: scope}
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
			server := startUnassembledServer(t, "", "")
			logs := CaptureErrorLog(t)

			body, status := helperGroupGET(t, server.url(tc.Path))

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
