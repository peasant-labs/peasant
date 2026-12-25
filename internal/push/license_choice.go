package push

import (
	"strings"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/schema"
)

// LicenseChoice is the content-license decision one push run makes. The
// pipeline acts on it (resolveLicense, changesLicense) and the consent screens
// restate it (ConsentLine), so the two cannot disagree.
//
// Explicit is a --license request: it applies to a first publication and also
// relicenses a published transcript the run updates. Otherwise License is the
// configured default, which applies to a first publication only; an update
// sends no license, and Village keeps the one the transcript has.
type LicenseChoice struct {
	License  schema.License
	Explicit bool
}

// NewLicenseChoice resolves the run's license decision: the run's own license
// (a --license flag) wins over the configured default. Unlike visibility there
// is no forced fallback: an unset license is "", so peasant never imposes a
// license the contributor did not choose.
func NewLicenseChoice(runCfg PipelineConfig, cfg *config.Config) LicenseChoice {
	if runCfg.License != "" {
		return LicenseChoice{License: runCfg.License, Explicit: runCfg.ChangeLicense}
	}
	return LicenseChoice{License: cfg.Push.License}
}

// summary is ConsentLine in short lines, for a page that names the license
// beside them. It says the same, rule for rule.
func (c LicenseChoice) summary() []string {
	name, named := strings.CutPrefix(config.PublishConsentPhrase(c.License), "publish under ")
	switch {
	case c.License == "":
		name = "none"
	case !named:
		return []string{c.ConsentLine()}
	}
	if c.Explicit {
		return []string{name + ", also for the published sessions this updates."}
	}
	return []string{
		name + " for a session published for the first time.",
		"none if an auto-publish rule shares it with collectives.",
		"an update keeps the license it has on peasant online.",
	}
}

// ConsentLine restates the decision for a consent screen, in lowercase chrome.
// It names the license with config.PublishConsentPhrase and says which
// transcripts the license reaches. A session an auto-publish rule shares with
// collectives publishes private with no license (CollectiveAudience); the
// wizard asks for consent before those rules are matched, so the line names
// that exception instead of asserting a license such a session never gets.
func (c LicenseChoice) ConsentLine() string {
	phrase := config.PublishConsentPhrase(c.License)
	if c.Explicit {
		return "this will " + phrase + ", including the published sessions it updates."
	}
	return "a session published for the first time will " + phrase +
		", unless an auto-publish rule shares it with collectives; an update keeps the license it has on peasant online."
}
