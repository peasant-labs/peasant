package push

import (
	"fmt"
	"strings"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/tui/mdrender"
	"github.com/peasant-labs/schema"
)

// Audience is who can read what one push run publishes, and its license. The
// wizard's consent page restates it before the person confirms.
type Audience struct {
	// Visibility is what a session published for the first time gets.
	Visibility schema.Visibility
	// Explicit is a --visibility request, which also changes the published
	// sessions the run updates. Without one an update keeps its readers.
	Explicit bool
	// Rule says an auto-publish rule binds a session of the run, so the run
	// publishes private and without a license (CollectiveAudience).
	Rule bool
	// Collectives name the collectives the run's rules share with, as far as
	// this computer knows a name. Unnamed counts the others.
	Collectives []string
	Unnamed     int
	// Held are the picked sessions a paused auto-publish rule keeps out of the
	// run.
	Held []string
	// License is the run's license decision.
	License LicenseChoice
}

// AudienceFunc resolves the audience of a push of the named sessions. It runs
// off the UI goroutine, and its error ends the wizard: nobody is asked to
// confirm a push whose readers are unknown.
type AudienceFunc func(sessionIDs []string) (Audience, error)

// NewAudience is the audience of a run no auto-publish rule binds, from the
// same resolvers the pipeline acts on.
func NewAudience(runCfg PipelineConfig, cfg *config.Config) Audience {
	return Audience{
		Visibility: config.EffectiveVisibility(runCfg.Visibility, cfg).Effective,
		Explicit:   runCfg.ChangeVisibility && runCfg.Visibility != "",
		License:    NewLicenseChoice(runCfg, cfg),
	}
}

// NewRuleAudience is the audience of a run an auto-publish rule binds. names
// has one entry per collective, empty for one this computer has no name for.
func NewRuleAudience(runCfg PipelineConfig, cfg *config.Config, names []string) Audience {
	narrowed, run := CollectiveAudience(cfg, runCfg)
	audience := NewAudience(run, narrowed)
	audience.Rule = true
	for _, name := range names {
		if name = strings.Join(strings.Fields(mdrender.Sanitize(name)), " "); name == "" {
			audience.Unnamed++
			continue
		}
		audience.Collectives = append(audience.Collectives, name)
	}
	return audience
}

// heldLine says how many picked sessions the run leaves out, or "".
func (a Audience) heldLine() string {
	if len(a.Held) == 0 {
		return ""
	}
	return sessionCount(len(a.Held)) + " held by a paused auto-publish rule, not published."
}

// Readers says who can read what the run publishes. It says "only you" for a
// private run that shares with nobody, and for no other.
func (a Audience) Readers() string {
	collectives, one := a.collectives()
	switch {
	case collectives != "" && one:
		return "you and the members of " + collectives + ", or anyone if it is a public collective. an update keeps its other readers."
	case collectives != "":
		return "you and the members of " + collectives + ", or anyone if one is a public collective. an update keeps its other readers."
	case a.Visibility == config.VisibilityPrivate && a.Explicit:
		return "only you. a published session this updates becomes private too."
	case a.Visibility == config.VisibilityPrivate:
		return "only you, until you share it. an update keeps its readers."
	case a.Visibility == config.VisibilityPublic && a.Explicit:
		return "anyone, also for the published sessions this updates."
	case a.Visibility == config.VisibilityPublic:
		return "anyone, for a session published for the first time. an update keeps its readers."
	}
	return "more people than you: this run publishes as " + string(a.Visibility) + "."
}

// namedCollectives is how many collectives Readers names before it counts.
const namedCollectives = 2

// collectives names the run's collectives, or "" when it shares with none, and
// says whether there is exactly one.
func (a Audience) collectives() (string, bool) {
	named := a.Collectives[:min(len(a.Collectives), namedCollectives)]
	total := len(a.Collectives) + a.Unnamed
	rest := total - len(named)
	switch {
	case total == 0:
		return "", false
	case len(named) == 0 && total == 1:
		return "your auto-publish rule's collective", true
	case len(named) == 0:
		return fmt.Sprintf("your auto-publish rules' %d collectives", total), false
	case rest == 1:
		return strings.Join(named, ", ") + " and 1 more collective", false
	case rest > 1:
		return fmt.Sprintf("%s and %d more collectives", strings.Join(named, ", "), rest), false
	}
	return strings.Join(named, " and "), total == 1
}

// licenseSummary is the license in one short text. The rule's exception is
// said for a run a rule binds; the full text says it for every run.
func (a Audience) licenseSummary() string {
	if a.Rule {
		return "none, because an auto-publish rule applies. an update keeps its license."
	}
	return a.License.summary()
}

// licenseLine is the license in the consent page's full text.
func (a Audience) licenseLine() string {
	if a.Rule {
		return "an auto-publish rule applies to this push, so a session published for the first time will publish without a license; an update keeps the license it has on peasant online."
	}
	return a.License.ConsentLine()
}
