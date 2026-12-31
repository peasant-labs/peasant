package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/publication_hold.yaml
var publicationHoldYAML []byte

//go:embed testdata/publication_hold.manifest.yaml
var publicationHoldManifestYAML []byte

// A possible password that nobody decided about stops a push by hand, and the
// command ends as a failure. A push that was answered beforehand goes on.
func TestPushHoldsAnUndecidedPassword(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name string   `yaml:"name"`
			Text string   `yaml:"text"`
			Args []string `yaml:"args"`
			Sent bool     `yaml:"sent"`
			Err  string   `yaml:"err"`
			Says []string `yaml:"says"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(publicationHoldYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(publicationHoldManifestYAML, "publication hold")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "publication hold"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			village := newAudienceVillage(t)
			village.visibility = schema.VisibilityPrivate
			writeTestCredentialsFor(t, dir, village.server.URL)
			seedUploadableSession(t, dir, audienceSessionID)
			seedEntryCarrying(t, dir, audienceSessionID, tc.Text)
			cfgPath := writeCfg(t, dir, "hold.yaml", fmt.Sprintf("version: 1\noutput:\n  basePath: %s\npush:\n  method: all\n  visibility: private\n", filepath.Join(dir, "peasant-sync")))
			root := buildRootCommand()
			var output bytes.Buffer
			root.SetOut(&output)
			root.SetErr(&output)
			root.SetArgs(append([]string{"--config", cfgPath, "--config-dir", dir, "--data-dir", dir, "--state-dir", dir, "village", "push"}, tc.Args...))
			err := root.Execute()
			if tc.Err == "" && err != nil || tc.Err != "" && (err == nil || !strings.Contains(err.Error(), tc.Err)) {
				t.Errorf("the push ends with %v, want %q\n%s", err, tc.Err, &output)
			}
			if sent := len(village.published) > 0; sent != tc.Sent {
				t.Errorf("sent is %v, want %v\n%s", sent, tc.Sent, &output)
			}
			for _, line := range tc.Says {
				if !strings.Contains(output.String(), line) {
					t.Errorf("the push does not say %q:\n%s", line, &output)
				}
			}
			if strings.Contains(output.String(), "FAKEcanaryNOTaTOKEN") {
				t.Errorf("the push prints the possible password:\n%s", &output)
			}
		})
	}
}
