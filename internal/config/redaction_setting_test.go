package config_test

import (
	_ "embed"
	"fmt"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/unknown_redaction_settings.yaml
var unknownRedactionSettingsYAML []byte

// TestUnknownRedactionSettingIsNamed checks that the error shows the key and its
// line, suggests the setting it was meant to be, and leaves the value out.
func TestUnknownRedactionSettingIsNamed(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Value         string   `yaml:"value"`
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Key      string `yaml:"key"`
			Shown    string `yaml:"shown"`
			Suggests string `yaml:"suggests"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(unknownRedactionSettingsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Parse(fmt.Appendf(nil, "version: 1\nredaction:\n  %q: %s\n", tc.Key, fixture.Value))
			if err == nil {
				t.Fatal("the unknown setting was accepted")
			}
			want := fmt.Sprintf(`config: %s on line 3 isn't a real option. The "redaction" section only has the options "level" and "custom_patterns"`, tc.Shown)
			if tc.Suggests != "" {
				want = fmt.Sprintf(`config: %s on line 3 isn't a real option. Did you mean %q?`, tc.Shown, tc.Suggests)
			}
			if err.Error() != want {
				t.Errorf("error\n got: %s\nwant: %s", err, want)
			}
		})
	}
}
