package api

import (
	_ "embed"
	"fmt"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/project_session_counts.yaml
var projectSessionCountsYAML []byte

type projectSessionCountCase struct {
	Name     string `yaml:"name"`
	Sessions struct {
		Session     int `yaml:"session"`
		Subagent    int `yaml:"subagent"`
		Thread      int `yaml:"thread"`
		Program     int `yaml:"program"`
		NotOpenable int `yaml:"notOpenable"`
	} `yaml:"sessions"`
	Row   bool `yaml:"row"`
	Count int  `yaml:"count"`
}

// TestProjectSummariesCountTheListedSessions reads one stored project through
// the project list, the sessions list and home's project filter: the count is
// the number of listed sessions, and home's filter agrees that there is a row.
func TestProjectSummariesCountTheListedSessions(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string                  `yaml:"requiredNames"`
		Cases         []projectSessionCountCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(projectSessionCountsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			// The parent is a session of another project, so a project can have
			// only subagents.
			const parent = "the-parent"
			storeHelperGroupSessionRow(t, db, helperGroupListingSession{ID: parent, ProjectHash: helperGroupFixtureSiblingProjectHash.String(), Pushable: true}, 0)
			stored := int64(0)
			seed := func(kind string, count int, origin sessionorigin.Origin, hasParent bool) {
				for i := range count {
					stored++
					id := fmt.Sprintf("%s-%d", kind, i)
					storeHelperGroupSessionRow(t, db, helperGroupListingSession{ID: id, Origin: origin.String(), Pushable: true}, stored)
					if hasParent {
						homeExec(t, db, `UPDATE sessions SET parent_id = ? WHERE session_id = ?`, parent, id)
					}
				}
			}
			seed("session", tc.Sessions.Session, sessionorigin.User, false)
			seed("subagent", tc.Sessions.Subagent, sessionorigin.Agent, true)
			seed("thread", tc.Sessions.Thread, sessionorigin.Unknown, true)
			seed("program", tc.Sessions.Program, sessionorigin.Agent, false)
			MarkStoredSessionsIndexed(t, db)
			seed("not-openable", tc.Sessions.NotOpenable, sessionorigin.User, false)

			provider := NewStoreDataProvider(db, sessionvisibility.Browsing())
			summaries, err := provider.ProjectSummaries(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			sessions, err := provider.SessionSummaries(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			sessions = slices.DeleteFunc(sessions, func(s SessionSummary) bool { return s.ProjectHash != helperGroupFixtureProjectHash })
			options, err := db.RootProjectOptions(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			offered := slices.ContainsFunc(options, func(o store.RootProjectOption) bool {
				return o.ProjectHash == helperGroupFixtureProjectHash.String()
			})
			if offered != tc.Row {
				t.Errorf("home's project filter offers the project = %v, want %v", offered, tc.Row)
			}
			at := slices.IndexFunc(summaries.Projects, func(p schema.ProjectSummary) bool { return p.ProjectHash == helperGroupFixtureProjectHash })
			if got := at >= 0; got != tc.Row {
				t.Fatalf("projects = %+v, has a row = %v, want %v", summaries.Projects, got, tc.Row)
			}
			if !tc.Row {
				return
			}
			row := summaries.Projects[at]
			if row.Sessions != tc.Count || len(sessions) != tc.Count {
				t.Errorf("project count = %d, sessions list = %d, want both %d", row.Sessions, len(sessions), tc.Count)
			}
			// The newest stored session is the last work, listed or not.
			if want := 1000 + stored + 10; row.LastWorkMs == nil || *row.LastWorkMs != want {
				t.Errorf("last worked = %v, want %d", row.LastWorkMs, want)
			}
		})
	}
}
