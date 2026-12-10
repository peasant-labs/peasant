package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

// shareChooserRequestsManifest lists the grouped sync reads the share chooser
// sends while it drains a two-page list, and the member read it sends when it
// expands a helper group. The chooser's mounted tests assert it sends exactly
// these paths, so this test sends the chooser's real requests.
const shareChooserRequestsManifest = "../../web/src/app/share/testdata/chooser-requests.yaml"

const (
	shareChooserListRequest    = "list"
	shareChooserMembersRequest = "members"
)

// The member expansion's path names the group and its scope with these
// placeholders; the chooser fills them from the group it expands.
const (
	shareChooserGroupIDPlaceholder = "{groupId}"
	shareChooserScopePlaceholder   = "{scope}"
)

type shareChooserRequests struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name string `yaml:"name"`
		Kind string `yaml:"kind"`
		Path string `yaml:"path"`
	} `yaml:"cases"`
}

// TestShareChooserGroupedSyncRequestsThroughRoute sends the share chooser's
// exact grouped sync requests to the real sync route, in the order the chooser
// sends them, over a store whose pushable set fills every page but the last,
// which holds one unit. Each request must answer 200 with a valid grouped page
// for the page it named, and together the pages must offer every pushable
// session exactly once: the union the chooser renders. The first unit owns one
// helper thread, and the chooser's member request, filled in with that group's
// id and scope, must answer 200 with the helper on its first member page.
func TestShareChooserGroupedSyncRequestsThroughRoute(t *testing.T) {
	data, err := os.ReadFile(shareChooserRequestsManifest)
	if err != nil {
		t.Fatalf("read the share chooser request manifest: %v", err)
	}
	var manifest shareChooserRequests
	if err := testutil.DecodeNamedFixtureYAML(data, &manifest); err != nil {
		t.Fatalf("decode %s: %v", shareChooserRequestsManifest, err)
	}

	type chooserRead struct {
		name    string
		path    string
		page    int
		perPage schema.PageSize
	}
	reads := make([]chooserRead, 0, len(manifest.Cases))
	var memberTemplate string
	for _, c := range manifest.Cases {
		switch c.Kind {
		case shareChooserListRequest:
		case shareChooserMembersRequest:
			if memberTemplate != "" {
				t.Fatalf("%s names more than one member expansion", shareChooserRequestsManifest)
			}
			memberTemplate = c.Path
			continue
		default:
			t.Fatalf("request %s has kind %q, want %s or %s", c.Name, c.Kind, shareChooserListRequest, shareChooserMembersRequest)
		}
		i := len(reads)
		target, err := url.Parse(c.Path)
		if err != nil {
			t.Fatalf("request %s path %q: %v", c.Name, c.Path, err)
		}
		query, err := schema.ParseLocalSyncSessionsQuery(target.Query())
		if err != nil {
			t.Fatalf("request %s is refused by the pinned contract, so the chooser cannot load: %v", c.Name, err)
		}
		if !query.Grouped() {
			t.Fatalf("request %s reads view %q, want the grouped view the chooser renders", c.Name, query.View)
		}
		perPage, err := query.EffectivePageSize()
		if err != nil {
			t.Fatalf("request %s page size: %v", c.Name, err)
		}
		if query.EffectivePage() != i+1 {
			t.Fatalf("request %s reads page %d, want page %d: the chooser drains the pager in order", c.Name, query.EffectivePage(), i+1)
		}
		if i > 0 && perPage != reads[0].perPage {
			t.Fatalf("request %s reads %d units per page, want the first page's %d", c.Name, perPage, reads[0].perPage)
		}
		reads = append(reads, chooserRead{name: c.Name, path: c.Path, page: i + 1, perPage: perPage})
	}
	if len(reads) < 2 {
		t.Fatalf("%s lists %d requests, want at least two so a later page is read", shareChooserRequestsManifest, len(reads))
	}
	if memberTemplate == "" {
		t.Fatalf("%s names no member expansion, so the chooser's member request is not checked", shareChooserRequestsManifest)
	}
	if !strings.Contains(memberTemplate, shareChooserGroupIDPlaceholder) || !strings.Contains(memberTemplate, shareChooserScopePlaceholder) {
		t.Fatalf("%s member expansion %q must carry the %s and %s placeholders", shareChooserRequestsManifest, memberTemplate, shareChooserGroupIDPlaceholder, shareChooserScopePlaceholder)
	}

	perPage := int(reads[0].perPage)
	units := (len(reads)-1)*perPage + 1
	db := storetest.Open(t)
	seeds := make([]helperGroupListingSession, 0, units)
	want := make([]string, 0, units)
	for i := range units {
		id := fmt.Sprintf("agent-chooser-%04d", i)
		seeds = append(seeds, helperGroupListingSession{ID: id, StartMs: int64(100000 - i), Purpose: "interaction", Origin: "user", Pushable: true})
		want = append(want, id)
	}
	const helperID = "agent-chooser-helper"
	seeds = append(seeds, helperGroupListingSession{ID: helperID, StartMs: 100001, Purpose: "helper_review", Origin: "agent", Owner: want[0], OwnerState: "target_known", Pushable: true})
	seedHelperGroupSessions(t, db, seeds)
	selection := config.SelectionConfig{Mode: config.SelectionModeAll}
	base := startHelperGroupServer(t, ServerConfig{
		Port:     0,
		Store:    db,
		Config:   &config.Config{Selection: selection},
		Provider: NewStoreDataProvider(db, sessionvisibility.New(selection)),
	})

	offered := make([]string, 0, units)
	var expanded *schema.HelperGroupSummary
	for i, read := range reads {
		body, status := helperGroupGET(t, base+read.path)
		if status != http.StatusOK {
			t.Fatalf("GET %s (%s) status = %d, want 200 (body %s)", read.path, read.name, status, body)
		}
		var page schema.LocalSessionListPayload
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("decode %s: %v", read.name, err)
		}
		if err := page.Validate(); err != nil {
			t.Fatalf("%s breaks the grouped page contract: %v", read.name, err)
		}
		if page.Page != read.page || page.PerPage != read.perPage || page.Total != units {
			t.Fatalf("%s page/perPage/total = (%d,%d,%d), want (%d,%d,%d)", read.name, page.Page, page.PerPage, page.Total, read.page, read.perPage, units)
		}
		last := i == len(reads)-1
		wantItems := perPage
		if last {
			wantItems = 1
		}
		if len(page.Items) != wantItems {
			t.Fatalf("%s carries %d units, want %d", read.name, len(page.Items), wantItems)
		}
		if last != (len(page.NextItems) == 0) {
			t.Fatalf("%s nextItems = %d, want empty exactly on the last page", read.name, len(page.NextItems))
		}
		for _, item := range page.Items {
			if item.Transcript == nil || item.Transcript.Sync == nil {
				t.Fatalf("%s item %+v is not a sync transcript row", read.name, item)
			}
			offered = append(offered, item.Transcript.Session.ID)
			if i == 0 && expanded == nil && len(item.HelperGroups) > 0 {
				expanded = &item.HelperGroups[0]
			}
		}
	}
	sort.Strings(offered)
	if !reflect.DeepEqual(offered, want) {
		t.Fatalf("the chooser's pages offered %d sessions %v, want every pushable session once: %v", len(offered), offered, want)
	}

	if expanded == nil {
		t.Fatalf("the first page carries no helper group, so the chooser's member request cannot be sent")
	}
	memberPath := strings.NewReplacer(shareChooserGroupIDPlaceholder, url.PathEscape(expanded.GroupID), shareChooserScopePlaceholder, url.QueryEscape(expanded.MemberScope)).Replace(memberTemplate)
	body, status := helperGroupGET(t, base+memberPath)
	if status != http.StatusOK {
		t.Fatalf("GET %s (the chooser's member expansion) status = %d, want 200 (body %s)", memberPath, status, body)
	}
	var members schema.LocalHelperMembersPayload
	if err := json.Unmarshal(body, &members); err != nil {
		t.Fatalf("decode the member expansion: %v", err)
	}
	if err := members.Validate(); err != nil {
		t.Fatalf("the member expansion breaks the member page contract: %v", err)
	}
	if got := helperGroupMemberIDs(members); members.Page != 1 || !reflect.DeepEqual(got, []string{helperID}) {
		t.Fatalf("the member expansion answered page %d with members %v, want page 1 with [%s]", members.Page, got, helperID)
	}
}
