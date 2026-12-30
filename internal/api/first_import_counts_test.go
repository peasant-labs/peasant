package api

import (
	_ "embed"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/testutil/harnesshome"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/first_import_counts.yaml
var firstImportCountsYAML []byte

type firstImportCase struct {
	Name    string           `yaml:"name"`
	Harness defaults.Harness `yaml:"harness"`
	Steps   []struct {
		Add []struct {
			Name   string            `yaml:"name"`
			Parent string            `yaml:"parent"`
			Shape  harnesshome.Shape `yaml:"shape"`
		} `yaml:"add"`
		Agents []string `yaml:"agents"`
		Count  int      `yaml:"count"`
	} `yaml:"steps"`
}

// TestImportCountsASubagentFromTheFirst imports recorded files as `peasant
// harvest` does and reads the lists after each import: a session that names its
// parent is a subagent at once, and a later import changes no count.
func TestImportCountsASubagentFromTheFirst(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string          `yaml:"requiredNames"`
		Cases         []firstImportCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(firstImportCountsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			folder := filepath.Join(home, "work")
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			run := failedToolCallsRun{source: harnesshome.Root(home, tc.Harness), dbPath: newTestXDGHomes(t).dbPath(), cfg: config.BaseConfig()}
			run.cfg.Output.BasePath = filepath.Join(home, "managed")
			for harness := range ingest.DefaultAdapterRegistry {
				if provider, ok := run.cfg.Sources.Provider(harness); ok {
					provider.Enabled = harness == tc.Harness
					provider.Paths = []string{run.source}
				}
			}
			if err := os.MkdirAll(filepath.Dir(run.dbPath), 0o700); err != nil {
				t.Fatal(err)
			}
			storetest.CopyGoldenTo(t, run.dbPath)

			id := func(name string) string {
				if name == "" {
					return ""
				}
				if tc.Harness == defaults.HarnessOpenCode {
					return "ses_" + name
				}
				return uuid.NewSHA1(uuid.NameSpaceURL, []byte(name)).String()
			}
			added := 0
			for i, step := range tc.Steps {
				for _, session := range step.Add {
					added++
					if err := harnesshome.Write(home, harnesshome.Session{
						Harness: tc.Harness, ID: id(session.Name), Parent: id(session.Parent), Folder: folder, Shape: session.Shape,
						Prompt: "Work on " + session.Name, Activity: time.Now().Add(-time.Hour),
					}); err != nil {
						t.Fatal(err)
					}
				}
				imports := 1
				if i == len(tc.Steps)-1 {
					imports = 2
				}
				for range imports {
					if summary := run.harvest(t); summary.Errors != 0 {
						t.Fatalf("import after step %d: %+v", i+1, summary)
					}
					assertFirstImportCounts(t, run, added, step.Agents, step.Count, id)
				}
			}
		})
	}
}

func assertFirstImportCounts(t *testing.T, run failedToolCallsRun, stored int, agents []string, count int, id func(string) string) {
	t.Helper()
	db := run.open(t)
	defer db.Close()
	conn, err := sqlite.OpenConn(run.dbPath, sqlite.OpenReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	origins := map[string]string{}
	if err := sqlitex.ExecuteTransient(conn, `SELECT session_id, session_origin FROM sessions`, &sqlitex.ExecOptions{ResultFunc: func(stmt *sqlite.Stmt) error {
		origins[stmt.ColumnText(0)] = stmt.ColumnText(1)
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	if len(origins) != stored {
		t.Fatalf("stored sessions = %v, want %d", origins, stored)
	}
	var want []string
	for _, name := range agents {
		want = append(want, id(name))
	}
	for session, origin := range origins {
		if got := origin == sessionorigin.Agent.String(); got != slices.Contains(want, session) {
			t.Errorf("session %s has origin %s, want agents %v", session, origin, want)
		}
	}
	provider := NewStoreDataProvider(db, sessionvisibility.Browsing())
	projects, err := provider.ProjectSummaries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := provider.SessionSummaries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(projects.Projects) != 1 || projects.Projects[0].Sessions != count || len(sessions) != count {
		t.Errorf("projects = %+v, sessions list = %d, want one project and %d sessions in both", projects.Projects, len(sessions), count)
	}
}
