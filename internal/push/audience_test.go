package push

import (
	_ "embed"
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/audience.yaml
var audienceYAML []byte

// privateRun is a run without a flag or a rule, with the given license.
func privateRun(license LicenseChoice) AudienceFunc {
	return func([]string) (Audience, error) {
		return Audience{Visibility: config.VisibilityPrivate, License: license}, nil
	}
}

// TestConsentSaysWhoCanRead opens the consent page for each kind of run. It has
// to fit 80x24 whole with the parts that are left out, and lead with the
// readers this run really gives.
func TestConsentSaysWhoCanRead(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name        string   `yaml:"name"`
			Configured  string   `yaml:"configured"`
			Flag        string   `yaml:"flag"`
			Rule        bool     `yaml:"rule"`
			Collectives []string `yaml:"collectives"`
			Readers     string   `yaml:"readers"`
			License     string   `yaml:"license"`
			Held        int      `yaml:"held"`
			HeldLine    string   `yaml:"heldLine"`
			Published   int      `yaml:"published"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(audienceYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			cfg := &config.Config{}
			cfg.Push.Visibility, cfg.Push.License = schema.Visibility(c.Configured), config.LicenseCCBY
			run := PipelineConfig{Visibility: schema.Visibility(c.Flag), ChangeVisibility: c.Flag != ""}
			audience := NewAudience(run, cfg)
			if c.Rule {
				audience = NewRuleAudience(run, cfg, c.Collectives)
			}
			for _, session := range testSessions()[:c.Held] {
				audience.Held = append(audience.Held, session.Row.SessionID)
			}
			var asked []string
			m := NewPushWizard(testTheme(), testSessions(), testPublishedTurns(), func(ids []string) (Audience, error) {
				asked = ids
				return audience, nil
			}).WithUnreadParts(twoPerSession)
			updated, _ := m.Update(windowSize(80, 24))
			m = pressKey(acceptStart(updated.(PushWizardModel)), keyEnter())
			if len(asked) != len(m.SelectedSessionIDs()) {
				t.Errorf("resolved the readers of %v, want the picked sessions %v", asked, m.SelectedSessionIDs())
			}
			if m.noticeLineCount() > m.noticeHeight() {
				t.Errorf("the page has %d lines and room for %d", m.noticeLineCount(), m.noticeHeight())
			}
			page := wizardScreen(m)
			if c.Held > 0 {
				checkHeld(t, m, c.HeldLine, c.Published)
				if c.Published == 0 {
					return
				}
			}
			if want := "who can read it " + c.Readers + " license " + c.License; !strings.Contains(page, want) {
				t.Errorf("the consent page does not say %q:\n%s", want, page)
			}
			shares := len(c.Collectives) > 0
			public := !c.Rule && audience.Visibility == config.VisibilityPublic
			if (shares || public) && strings.Contains(page, "only you") {
				t.Errorf("others can read this run, and the page says only you:\n%s", page)
			}
			m = pressKey(m, keyRune('d'))
			full := strings.Join(strings.Fields(ansi.Strip(m.noticePanel(wizardTestWidth).View())), " ")
			if !strings.Contains(full, "who can read it: "+c.Readers) {
				t.Errorf("the full text does not say %q:\n%s", c.Readers, full)
			}
		})
	}
}

// checkHeld reads the consent page, its details and the last page of a push that
// leaves held sessions out, and requires that they count only what is published.
func checkHeld(t *testing.T, m PushWizardModel, line string, published int) {
	t.Helper()
	pages := []string{wizardScreen(m), wizardScreen(pressKey(m, keyRune('d')))}
	last := pressKey(m, keyEnter())
	if published == 0 {
		if last.page != pageRedactionPreview {
			t.Errorf("enter opens %s with nothing to publish", last.page)
		}
	} else {
		pages = append(pages, wizardScreen(last))
		for i, want := range []string{"a redacted copy of ", "peasant redacts ", "publish "} {
			if want += sessionCount(published); !strings.Contains(pages[i], want) {
				t.Errorf("page %d does not say %q:\n%s", i, want, pages[i])
			}
		}
		if want := UnreadPartsText(2 * published); !strings.Contains(pages[0], want) {
			t.Errorf("the left out parts are not %q, those of the published sessions:\n%s", want, pages[0])
		}
		if strings.Contains(pages[2], shortSessionID(testSessions()[0].Row.SessionID)) {
			t.Errorf("the last page lists a held session:\n%s", pages[2])
		}
	}
	for i, page := range pages {
		if !strings.Contains(page, line) {
			t.Errorf("page %d does not say %q:\n%s", i, line, page)
		}
	}
}

// TestWizardEndsWhenTheReadersAreUnknown pins that nobody is asked to confirm a
// push when its readers could not be found out.
func TestWizardEndsWhenTheReadersAreUnknown(t *testing.T) {
	t.Parallel()
	unreadable := errors.New("hooks.yaml can't be read")
	m := NewPushWizard(testTheme(), testSessions(), testPublishedTurns(), func([]string) (Audience, error) { return Audience{}, unreadable })
	updated, _ := m.Update(windowSize(80, 24))
	m = pressKey(acceptStart(updated.(PushWizardModel)), keyEnter())
	if !errors.Is(m.Err(), unreadable) || m.Confirmed() {
		t.Errorf("Err() = %v, Confirmed() = %t; want the error and no confirmation", m.Err(), m.Confirmed())
	}
}
