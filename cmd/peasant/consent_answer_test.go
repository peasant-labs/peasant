package main

import (
	_ "embed"
	"io"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/consent_answers.yaml
var consentAnswersYAML []byte

type consentAnswerCase struct {
	Name  string `yaml:"name"`
	Input string `yaml:"input"`
	Want  bool   `yaml:"want"`
}

func loadConsentAnswers(t *testing.T) []consentAnswerCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string            `yaml:"requiredNames"`
		Cases         []consentAnswerCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(consentAnswersYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

func TestDestructiveConsentAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range loadConsentAnswers(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			got, err := readConsent(t.Context(), strings.NewReader(tc.Input), io.Discard, "", "nothing was deleted")
			if err != nil || got != tc.Want {
				t.Errorf("consent = %v, %v, want %v", got, err, tc.Want)
			}
		})
	}
}
