package store_test

import (
	_ "embed"
	"fmt"
	"reflect"
	"testing"

	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/usual_tokens.yaml
var usualTokensYAML []byte

// TestUsualTokensCoverSessionsWithACount runs the pure fold and the stored
// aggregate over the same sessions.
func TestUsualTokensCoverSessionsWithACount(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string   `yaml:"name"`
			Tokens []int    `yaml:"tokens"`
			Count  int      `yaml:"count"`
			Median *float64 `yaml:"median"`
			P90    *float64 `yaml:"p90"`
			Total  int      `yaml:"total"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(usualTokensYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			var sessions []analyticsFixtureSession
			var records []store.AnalyticsSession
			for i, tokens := range c.Tokens {
				session := analyticsFixtureSession{
					ID: fmt.Sprintf("s%d", i), StartTime: fmt.Sprintf("2026-01-%02dT09:00:00Z", 5+i), Project: "proj-a",
					Outcome: string(schema.OutcomeResolved), DurationMinutes: 10, TotalTokens: tokens, TurnCount: 4, ToolCalls: 2,
				}
				sessions = append(sessions, session)
				records = append(records, store.AnalyticsSession{
					StartMs: fixtureStartMs(t, session.StartTime), ProjectHash: session.Project, Outcome: session.Outcome,
					DurationMinutes: session.DurationMinutes, TotalTokens: tokens, TurnCount: session.TurnCount, ToolCalls: session.ToolCalls,
				})
			}
			database := storetest.Open(t)
			seedAnalyticsFixture(t, database, sessions)
			stored, _, err := database.AnalyticsAggregates(t.Context(), store.AnalyticsFilter{})
			if err != nil {
				t.Fatal(err)
			}
			want := schema.MedianP90{Count: c.Count, Median: c.Median, P90: c.P90}
			for path, got := range map[string]schema.ProjectAnalytics{"pure": store.ComputeProjectAnalytics(records), "stored": stored} {
				if !reflect.DeepEqual(got.SessionStats.TotalTokens, want) {
					t.Errorf("%s: usual tokens = %+v, want %+v", path, got.SessionStats.TotalTokens, want)
				}
				if got.TotalSessions != len(c.Tokens) || got.SessionStats.TurnCount.Count != len(c.Tokens) {
					t.Errorf("%s: %d sessions and %d turn counts, want %d of each", path, got.TotalSessions, got.SessionStats.TurnCount.Count, len(c.Tokens))
				}
				if total := got.PerContributorBreakdown[0].TotalTokens; total != c.Total {
					t.Errorf("%s: total tokens = %d, want %d", path, total, c.Total)
				}
			}
		})
	}
}
