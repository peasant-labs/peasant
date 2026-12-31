package village_test

import (
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/subagent_counts.yaml
var subagentCountsYAML []byte

func TestSubagentsOf(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string `yaml:"name"`
			Published []struct {
				ID           schema.TranscriptID `yaml:"id"`
				Parent       schema.TranscriptID `yaml:"parent"`
				Agent        bool                `yaml:"agent"`
				SomeoneElses bool                `yaml:"someoneElses"`
			} `yaml:"published"`
			Filler  int                   `yaml:"filler"`
			Drop    schema.TranscriptID   `yaml:"drop"`
			Under   []schema.TranscriptID `yaml:"under"`
			Changed bool                  `yaml:"changed"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(subagentCountsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			site := testutil.NewCollectiveVillage(t)
			for _, one := range c.Published {
				site.AddTranscript(one.ID, testutil.VillageTranscriptDetails{Parent: one.Parent, Agent: one.Agent, SomeoneElses: one.SomeoneElses})
			}
			for i := range c.Filler {
				site.AddTranscript(schema.TranscriptID(fmt.Sprintf("filler-%03d", i)), testutil.VillageTranscriptDetails{})
			}
			if c.Drop != "" {
				site.OnList(func(answered int) {
					if answered == 1 {
						site.DeleteTranscript(c.Drop)
					}
				})
			}
			client := village.NewVillageClient(site.URL(), "test-key", nil)
			owner, err := client.VerifyUser(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			list, err := client.ReadOwnList(t.Context(), owner)
			if err != nil {
				t.Fatal(err)
			}
			under, err := list.SubagentsOf("root")
			if errors.Is(err, village.ErrListChanged) != c.Changed || (err != nil && !c.Changed) {
				t.Fatalf("error = %v, want a changed list: %v", err, c.Changed)
			}
			slices.Sort(under)
			if !slices.Equal(under, c.Under) {
				t.Errorf("under root = %v, want %v", under, c.Under)
			}
		})
	}
}
