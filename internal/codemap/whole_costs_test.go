package codemap_test

import (
	"context"
	_ "embed"
	"strconv"
	"testing"

	"github.com/peasant-labs/peasant/internal/codegraph"
	"github.com/peasant-labs/peasant/internal/codemap"
	"github.com/peasant-labs/peasant/internal/gitops"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/whole_costs.yaml
var wholeCostsYAML []byte

//go:embed testdata/whole_costs.manifest.yaml
var wholeCostsManifestYAML []byte

type wholeCostSession struct {
	None   bool     `yaml:"none"`
	Input  *float64 `yaml:"input"`
	Output *float64 `yaml:"output"`
	Total  *float64 `yaml:"total"`
}

type wholeCostCase struct {
	Name     string             `yaml:"name"`
	Sessions []wholeCostSession `yaml:"sessions"`
	Want     *float64           `yaml:"want"`
}

// TestTotalCostIsWholeOrAbsent pins that neither the page of a change nor the
// code map's side panel shows a part of a cost as its total.
func TestTotalCostIsWholeOrAbsent(t *testing.T) {
	t.Parallel()
	var family struct {
		Cases []wholeCostCase `yaml:"cases"`
	}
	if err := yaml.Unmarshal(wholeCostsYAML, &family); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(family.Cases))
	for _, fixture := range family.Cases {
		names = append(names, fixture.Name)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(wholeCostsManifestYAML, "whole costs")
	if err != nil {
		t.Fatal(err)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "whole costs"); err != nil {
		t.Fatal(err)
	}
	ids := []string{fxSession1, fxSession2, fxSession3, fxSession4}
	for _, fixture := range family.Cases {
		t.Run(fixture.Name, func(t *testing.T) {
			t.Parallel()
			ctx, base := context.Background(), fxBase()
			s := storetest.Open(t)
			for i, cost := range fixture.Sessions {
				seedSession(t, s, ids[i], "", base, base+1000)
				seedEntries(t, s, ids[i], []entrySpec{userTurn(base, "change the file"), toolUse(base+100, "Edit", fxCwd+"/internal/a/a.go")})
				seedCommit(t, s, ids[i], fxHashA, base+500)
				if cost.None {
					continue
				}
				version := 1
				metrics := &ingest.SessionMetrics{SessionID: schema.SessionID(ids[i])}
				metrics.ComputeVersion = &version
				metrics.CostInputUSD, metrics.CostOutputUSD, metrics.CostTotalUSD = cost.Input, cost.Output, cost.Total
				if err := s.SaveMetrics(ctx, metrics); err != nil {
					t.Fatal(err)
				}
			}
			repo := fxStubRepo()
			svc := codemap.NewService(s, func(string) gitops.Repository { return repo }, codegraph.NewGraphBuilder())
			change, err := svc.ChangeDetail(ctx, fxProjectHash, fxBranch)
			if err != nil {
				t.Fatal(err)
			}
			for _, work := range change.Work {
				if work.Binding != schema.ChangeBindingBound {
					t.Fatalf("session %s is not linked to the change: %s", work.SessionID, work.Binding)
				}
			}
			node, err := svc.MapNodeDetail(ctx, fxProjectHash, "internal/a")
			if err != nil {
				t.Fatal(err)
			}
			if len(change.Work) != len(fixture.Sessions) || node.SessionCount != len(fixture.Sessions) {
				t.Fatalf("change has %d sessions and the code map %d, want %d", len(change.Work), node.SessionCount, len(fixture.Sessions))
			}
			for place, got := range map[string]*float64{"the change": change.CostUsd, "the code map": node.CostUsd} {
				if (got == nil) != (fixture.Want == nil) || got != nil && *got != *fixture.Want {
					t.Errorf("%s: cost = %s, want %s", place, showCost(got), showCost(fixture.Want))
				}
			}
		})
	}
}

func showCost(cost *float64) string {
	if cost == nil {
		return "none"
	}
	return strconv.FormatFloat(*cost, 'f', -1, 64)
}
