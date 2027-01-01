package loadedfiles_test

import (
	_ "embed"
	"reflect"
	"testing"

	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/unchanged_lines.yaml
var unchangedLinesYAML []byte

// TestOtherLinesStayAsTheyAre protects a published transcript that did not
// change. A line written another way would make it look like a changed one, and
// it would be sent again.
func TestOtherLinesStayAsTheyAre(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string         `yaml:"name"`
			Harness  schema.Harness `yaml:"harness"`
			Role     schema.Role    `yaml:"role"`
			PartType string         `yaml:"partType"`
			Content  string         `yaml:"content"`
			Extra    string         `yaml:"extra"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(unchangedLinesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	optional := func(text string) *string {
		if text == "" {
			return nil
		}
		return &text
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			line := []schema.SessionEntry{{Harness: c.Harness, Role: c.Role, PartType: optional(c.PartType), ContentPreview: optional(c.Content), Extra: optional(c.Extra)}}
			for _, keep := range []loadedfiles.Keep{{}, {Instructions: true}, {Memory: true}, {Instructions: true, Memory: true}} {
				if left, _ := loadedfiles.LeaveOut(line, keep); !reflect.DeepEqual(left, line) {
					t.Errorf("with %+v the line is another one: %+v", keep, left)
				}
			}
		})
	}
}
