package ingest

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest/testfixture"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/opencode_sqlite_current_reader.yaml
var openCodeCurrentPlanFixture []byte

func TestOpenCodeFirstPartProductionQueryPlan(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name              string   `yaml:"name"`
			Fixture           string   `yaml:"fixture"`
			SessionID         string   `yaml:"session_id"`
			MessageID         string   `yaml:"message_id"`
			PageSize          int      `yaml:"page_size"`
			RequiredContains  string   `yaml:"required_contains"`
			ForbiddenContains []string `yaml:"forbidden_contains"`
		} `yaml:"query_plan_cases"`
	}
	if err := yaml.Unmarshal(openCodeCurrentPlanFixture, &fixture); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tc := range fixture.Cases {
		if tc.Name != "supported-split-part-query-uses-session-message-index" {
			continue
		}
		found = true
		materialized := testfixture.MaterializeByName(t, tc.Fixture)
		conn, err := sqlite.OpenConn(materialized.Path, sqlite.OpenReadOnly)
		if err != nil {
			t.Fatal(err)
		}
		var details []string
		err = sqlitex.ExecuteTransient(conn, "EXPLAIN QUERY PLAN "+openCodeCurrentMessagePartsFirstStatement, &sqlitex.ExecOptions{
			Args:       []any{tc.SessionID, tc.MessageID, tc.PageSize},
			ResultFunc: func(stmt *sqlite.Stmt) error { details = append(details, stmt.ColumnText(3)); return nil },
		})
		if closeErr := conn.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(details, "\n")
		if !strings.Contains(plan, tc.RequiredContains) {
			t.Errorf("query plan %q does not use %q", plan, tc.RequiredContains)
		}
		for _, forbidden := range tc.ForbiddenContains {
			if strings.Contains(plan, forbidden) {
				t.Errorf("query plan %q contains %q", plan, forbidden)
			}
		}
	}
	if !found {
		t.Fatal("missing required split-part query plan fixture")
	}
}
