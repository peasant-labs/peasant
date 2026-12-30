package api

import (
	_ "embed"
	"net/http"
	"reflect"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/project_names.yaml
var projectNamesYAML []byte

type projectNameCase struct {
	Name   string `yaml:"name"`
	Folder string `yaml:"folder"`
	Remote string `yaml:"remote"`
	Want   string `yaml:"want"`
}

func loadProjectNameCases(t *testing.T) []projectNameCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string          `yaml:"requiredNames"`
		Cases         []projectNameCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(projectNamesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// TestEveryReadNamesAProjectTheSame serves one session of a project through
// every local read that names it.
func TestEveryReadNamesAProjectTheSame(t *testing.T) {
	t.Parallel()
	for _, tc := range loadProjectNameCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			const needle = "orchardneedle"
			db := storetest.Open(t)
			seedHelperGroupSession(t, db, helperGroupListingSession{ID: "one", Text: needle, Pushable: true}, 1)
			nameStoredProjects(t, db, tc)
			base := startHelperGroupServer(t, ServerConfig{
				Store: db, Provider: NewStoreDataProvider(db, sessionvisibility.Browsing()), ConfigHome: t.TempDir(),
			})

			got := map[string]string{}
			var home schema.LocalSyncSessionPage
			readListed(t, base+defaults.RouteSyncSessions.String(), &home)
			for _, item := range home.Items {
				got["home"] = item.Sync.ProjectName
			}
			var options schema.LocalSyncProjectOptions
			readListed(t, base+defaults.RouteSyncSessions.String()+"?view=project-options", &options)
			for _, option := range options.Projects {
				got["home's project filter"] = option.ProjectName
			}
			for read, path := range map[string]string{
				"the publish list":  defaults.RouteSyncSessions.String() + "?view=grouped",
				"the sessions list": defaults.RouteSessions.String() + "?view=grouped",
				"search":            defaults.RouteSearch.String() + "?view=grouped&q=" + needle,
			} {
				var list schema.LocalSessionListPayload
				readListed(t, base+path, &list)
				for _, item := range list.Items {
					got[read] = item.Transcript.Session.Project
				}
			}
			summaries, err := NewStoreDataProvider(db, sessionvisibility.Browsing()).ProjectSummaries(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, project := range summaries.Projects {
				got["the project list"] = project.Project
			}
			for _, read := range []string{"home", "home's project filter", "the publish list", "the sessions list", "search", "the project list"} {
				if got[read] != tc.Want {
					t.Errorf("%s names the project %q, want %q", read, got[read], tc.Want)
				}
			}
		})
	}
}

// nameStoredProjects records a folder and a git remote on every stored project.
func nameStoredProjects(t *testing.T, db *store.Store, tc projectNameCase) {
	t.Helper()
	homeExec(t, db, `UPDATE projects SET canonical_cwd = ?, canonical_remote = NULLIF(?, '')`, tc.Folder, tc.Remote)
}

func readListed(t *testing.T, url string, into contractValidator) {
	t.Helper()
	body, status := helperGroupGET(t, url)
	decodeContract(t, status, body, into)
}

// TestAProjectsNameInListsIsNotPublished publishes the same session once under
// each listed name. The record names the project from the session's own
// metadata, so it is the same every time.
func TestAProjectsNameInListsIsNotPublished(t *testing.T) {
	var records []schema.AuthoritativePublishRequest
	for _, tc := range loadProjectNameCases(t) {
		world := newPublishingWorld(t)
		nameStoredProjects(t, world.db, tc)
		var home schema.LocalSyncSessionPage
		world.decode(t, http.MethodGet, defaults.RouteSyncSessions.String(), &home)
		if len(home.Items) == 0 {
			t.Fatalf("%s: home lists no session", tc.Name)
		}
		for _, item := range home.Items {
			if item.Sync.ProjectName != tc.Want {
				t.Fatalf("%s: home names the project %q, want %q", tc.Name, item.Sync.ProjectName, tc.Want)
			}
		}
		world.publish(t, insideSessionID)
		published := world.village.Publishes()
		if len(published) != 1 {
			t.Fatalf("%s: %d records published, want 1", tc.Name, len(published))
		}
		records = append(records, published[0])
	}
	for i := 1; i < len(records); i++ {
		if !reflect.DeepEqual(records[i], records[0]) {
			t.Errorf("record %d = %+v, want the first record %+v", i, records[i], records[0])
		}
	}
}
