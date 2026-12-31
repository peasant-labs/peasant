package config_test

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/error_text.yaml
var errorTextYAML []byte

// TestErrorsNameTheMistakeWithoutQuotingTheFile reads broken configurations
// through both parsers. The error says where the mistake is, and it never holds
// the person's own words, neither in its text nor in a cause it wraps.
func TestErrorsNameTheMistakeWithoutQuotingTheFile(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Hidden        string   `yaml:"hidden"`
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Document string `yaml:"document"`
			Error    string `yaml:"error"`
			Contains string `yaml:"contains"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(errorTextYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(tc.Document, fixture.Hidden) || (tc.Error == "") == (tc.Contains == "") {
				t.Fatal("a case holds the hidden words and names one expected text")
			}
			document := []byte(strings.ReplaceAll(tc.Document, "{folder}", t.TempDir()))
			_, parseErr := config.Parse(document)
			_, _, documentErr := config.ParseDocument(document)
			for _, err := range []error{parseErr, documentErr} {
				if err == nil {
					t.Fatal("the broken configuration was accepted")
				}
				if strings.Contains(err.Error(), fixture.Hidden) {
					t.Errorf("the error quotes the file: %v", err)
				}
				if tc.Error != "" && err.Error() != tc.Error || !strings.Contains(err.Error(), tc.Contains) {
					t.Errorf("error\n got: %s\nwant: %s%s", err, tc.Error, tc.Contains)
				}
			}
		})
	}
}
