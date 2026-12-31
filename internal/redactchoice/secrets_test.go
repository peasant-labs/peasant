package redactchoice_test

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
)

var (
	//go:embed testdata/secrets.yaml
	secretsYAML []byte
	//go:embed testdata/secrets.manifest.yaml
	secretsManifestYAML []byte
)

// TestSecrets proves which part of what a rule matches is the secret, and which
// secrets are redacted everywhere without a question.
func TestSecrets(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []struct {
			Name       string   `yaml:"name"`
			Text       string   `yaml:"text"`
			Everywhere []string `yaml:"everywhere"`
			Asked      []string `yaml:"asked"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(secretsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(secretsManifestYAML, "secrets")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			secrets, err := testKey.SecretsIn([]string{tc.Text})
			if err != nil {
				t.Fatal(err)
			}
			var everywhere []string
			for _, secret := range secrets {
				everywhere = append(everywhere, testKey.First(secret.Text, []string{tc.Text}))
			}
			var asked []string
			for _, match := range newEngine(t).Detect(tc.Text) {
				if match.Category != redact.CategorySecrets {
					continue
				}
				for _, value := range redactchoice.SecretValues(match.Rule, match.MatchedText) {
					if !slices.Contains(everywhere, value) {
						asked = append(asked, value)
					}
				}
			}
			if !slices.Equal(asked, tc.Asked) {
				t.Errorf("asked about are %q, want %q", asked, tc.Asked)
			}
			if !slices.Equal(everywhere, tc.Everywhere) {
				t.Errorf("redacted everywhere are %q, want %q", everywhere, tc.Everywhere)
			}
		})
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "secrets"); err != nil {
		t.Fatal(err)
	}
}
