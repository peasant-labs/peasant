package push

import (
	_ "embed"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/schema"
)

// licenseConsentPath names the embedded corpus in errors; it must match the
// go:embed directive below.
const licenseConsentPath = "testdata/license_consent.yaml"

//go:embed testdata/license_consent.yaml
var licenseConsentData []byte

type licenseConsentCase struct {
	Name          string `yaml:"name"`
	RunLicense    string `yaml:"run_license"`
	ChangeLicense bool   `yaml:"change_license"`
	Configured    string `yaml:"configured"`
	WantLicense   string `yaml:"want_license"`
	WantExplicit  bool   `yaml:"want_explicit"`
	Line          string `yaml:"line"`
	Short         string `yaml:"short"`
}

// requiredLicenseConsentCases is the deletion guard: every license default and
// the flag override must keep a row. A required-NAME manifest, never a count.
var requiredLicenseConsentCases = []string{
	"default-cc-by", "default-cc-by-sa", "default-cc0", "default-none",
	"flag-overrides-default", "flag-without-default", "flag-cc-by",
}

func loadLicenseConsentCases(t *testing.T) []licenseConsentCase {
	t.Helper()
	var doc struct {
		Cases []licenseConsentCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(licenseConsentData)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("decode %s: %v", licenseConsentPath, err)
	}
	names := make(map[string]bool, len(doc.Cases))
	for _, c := range doc.Cases {
		if names[c.Name] {
			t.Fatalf("%s repeats case %q", licenseConsentPath, c.Name)
		}
		names[c.Name] = true
	}
	for _, name := range requiredLicenseConsentCases {
		if !names[name] {
			t.Fatalf("%s is missing required case %q", licenseConsentPath, name)
		}
	}
	return doc.Cases
}

func (c licenseConsentCase) inputs() (PipelineConfig, *config.Config) {
	cfg := &config.Config{}
	cfg.Push.License = schema.License(c.Configured)
	return PipelineConfig{License: schema.License(c.RunLicense), ChangeLicense: c.ChangeLicense}, cfg
}

// The consent line restates the decision the pipeline acts on: the same
// inputs give the pipeline's license and change flag, and the exact line.
func TestLicenseChoice_RestatesThePipelineDecision(t *testing.T) {
	for _, c := range loadLicenseConsentCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			runCfg, cfg := c.inputs()
			choice := NewLicenseChoice(runCfg, cfg)
			if choice.License != schema.License(c.WantLicense) || choice.Explicit != c.WantExplicit {
				t.Fatalf("NewLicenseChoice = %+v, want license %q explicit %v", choice, c.WantLicense, c.WantExplicit)
			}
			p := &Pipeline{runCfg: runCfg, cfg: cfg}
			if p.resolveLicense() != choice.License || p.changesLicense() != choice.Explicit {
				t.Fatalf("pipeline acts on license %q change %v, but the consent line restates %+v", p.resolveLicense(), p.changesLicense(), choice)
			}
			if got := choice.ConsentLine(); got != c.Line {
				t.Fatalf("ConsentLine() = %q, want %q", got, c.Line)
			}
		})
	}
}

// The wizard's last page before the confirm restates the run's license
// decision and links the privacy notice, for every case.
func TestPushWizard_NoticeNamesLicenseAndNotice(t *testing.T) {
	noticeURL := defaults.CommonsNoticeURL()
	if !strings.HasSuffix(noticeURL, "/privacy") {
		t.Fatalf("notice URL %q does not end in /privacy", noticeURL)
	}
	for _, c := range loadLicenseConsentCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			runCfg, cfg := c.inputs()
			m := NewPushWizard(testTheme(), testSessions(), testPublishedTurns(), privateRun(NewLicenseChoice(runCfg, cfg)))
			updated, _ := m.Update(windowSize(120, 60))
			m = updated.(PushWizardModel)
			m = pressKey(acceptStart(m), keyEnter())
			if short := wizardScreen(m); !strings.Contains(short, "license "+c.Short) {
				t.Errorf("the consent page does not say the license decision %q:\n%s", c.Short, short)
			}
			// Into the full text, then to its bottom where the lines sit.
			m = pressKey(pressKey(m, keyRune('d')), keyRune('G'))
			view := wizardScreen(m)
			if !strings.Contains(view, c.Line) {
				t.Errorf("consent notice does not restate the license decision.\nwant substring: %q\ngot:\n%s", c.Line, view)
			}
			if !strings.Contains(view, "read the privacy notice: "+noticeURL) {
				t.Errorf("consent notice does not link the privacy notice %q.\ngot:\n%s", noticeURL, view)
			}
		})
	}
}
