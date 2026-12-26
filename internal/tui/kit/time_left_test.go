package kit_test

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/kit"
)

//go:embed testdata/time_left.yaml
var timeLeftYAML []byte

func TestTimeLeft(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name        string  `yaml:"name"`
			Total       int     `yaml:"total"`
			Samples     string  `yaml:"samples"`
			EverySecond int     `yaml:"everySecond"`
			Until       float64 `yaml:"until"`
			Grows       struct {
				At    float64 `yaml:"at"`
				Total int     `yaml:"total"`
			} `yaml:"grows"`
			Want []string `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(timeLeftYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			type sample struct {
				at   float64
				done int
			}
			var samples []sample
			for _, field := range strings.Fields(c.Samples) {
				var s sample
				if _, err := fmt.Sscanf(field, "%g:%d", &s.at, &s.done); err != nil {
					t.Fatalf("sample %q: %v", field, err)
				}
				samples = append(samples, s)
			}
			for second := range int(c.Until) + 1 {
				samples = append(samples, sample{at: float64(second), done: second * c.EverySecond})
			}
			var left kit.TimeLeft
			var got []string
			start, shown, done := time.Unix(100, 0), "-", 0
			for tick := 0; len(samples) > 0; tick++ {
				at := float64(tick) / 10
				if at >= samples[0].at {
					done, samples = samples[0].done, samples[1:]
				}
				total := c.Total
				if c.Grows.Total > 0 && at >= c.Grows.At {
					total = c.Grows.Total
				}
				figure := "-"
				if value, ok := left.Observe(start.Add(time.Duration(tick)*100*time.Millisecond), done, total); ok {
					figure = value.String()
				}
				if figure != shown {
					got, shown = append(got, fmt.Sprintf("%gs %s", at, figure)), figure
				}
			}
			if !slices.Equal(got, c.Want) {
				t.Errorf("the figure changed at\n%q\nwant\n%q", got, c.Want)
			}
		})
	}
}
