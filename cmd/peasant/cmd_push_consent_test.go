package main

import (
	"bytes"
	_ "embed"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/push"
)

// publishConsentPromptPath names the embedded corpus in errors; it must match
// the go:embed directive below.
const publishConsentPromptPath = "testdata/publish_consent_prompt.yaml"

//go:embed testdata/publish_consent_prompt.yaml
var publishConsentPromptData []byte

type consentPromptCase struct {
	Name     string `yaml:"name"`
	License  string `yaml:"license"`
	Explicit bool   `yaml:"explicit"`
}

// requiredConsentPromptCases is the deletion guard: a configured default, no
// license, and a --license override. A required-NAME manifest, never a count.
var requiredConsentPromptCases = map[string]bool{
	"default-cc-by": true, "default-none": true, "flag-cc0": true,
}

func loadConsentPromptCases(t *testing.T) []consentPromptCase {
	t.Helper()
	var doc struct {
		Cases []consentPromptCase `yaml:"cases"`
	}
	if err := yaml.Unmarshal(publishConsentPromptData, &doc); err != nil {
		t.Fatalf("decode %s: %v", publishConsentPromptPath, err)
	}
	got := make(map[string]bool, len(doc.Cases))
	for _, c := range doc.Cases {
		if got[c.Name] {
			t.Fatalf("duplicate consent-prompt case %q", c.Name)
		}
		got[c.Name] = true
	}
	for name := range requiredConsentPromptCases {
		if !got[name] {
			t.Fatalf("%s is missing required case %q", publishConsentPromptPath, name)
		}
	}
	for name := range got {
		if !requiredConsentPromptCases[name] {
			t.Fatalf("%s has an unexpected case %q", publishConsentPromptPath, name)
		}
	}
	return doc.Cases
}

// The interactive public-consent prompt restates the run's license decision
// and points at the privacy notice, so consent is informed when it is given.
func TestPromptPublicConsent_NamesLicenseAndNotice(t *testing.T) {
	noticeURL := defaults.CommonsNoticeURL()
	for _, c := range loadConsentPromptCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			choice := push.LicenseChoice{License: config.License(c.License), Explicit: c.Explicit}
			line := choice.ConsentLine()
			want := strings.ToUpper(line[:1]) + line[1:]
			var out bytes.Buffer
			// A TTY, not auto-confirmed: the interactive branch that prints the
			// notice. The reader answers "n" so the call returns without blocking.
			consented, err := promptPublicConsent(t.Context(), strings.NewReader("n\n"), &out, false, true, choice)
			if err != nil {
				t.Fatalf("promptPublicConsent: %v", err)
			}
			if consented {
				t.Fatalf("a 'n' answer must not consent")
			}
			got := out.String()
			if !strings.Contains(got, want) {
				t.Errorf("prompt does not restate the license decision.\nwant substring: %q\ngot: %q", want, got)
			}
			if !strings.Contains(got, "Read the privacy notice at "+noticeURL) {
				t.Errorf("prompt does not link the notice %q.\ngot: %q", noticeURL, got)
			}
			if !strings.Contains(got, "Continue? [y/N]") {
				t.Errorf("prompt lost its Continue line.\ngot: %q", got)
			}
		})
	}
}
