package push

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
)

//go:embed testdata/consent_facts.yaml
var consentFactsYAML []byte

// TestConsentKeepsEveryFact reads the consent page at 80x24, where the short
// text and the key that goes on must both be visible without scrolling, and
// then every fact in the full text behind d.
func TestConsentKeepsEveryFact(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string `yaml:"name"`
			Short string `yaml:"short"`
			Full  string `yaml:"full"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(consentFactsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	m := NewPushWizard(testTheme(), testSessions(), testPublishedTurns(), privateRun(LicenseChoice{License: config.LicenseCCBY})).WithUnreadParts(twoPerSession)
	updated, _ := m.Update(windowSize(80, 24))
	m = pressKey(acceptStart(updated.(PushWizardModel)), keyEnter())
	if m.noticeLineCount() > m.noticeHeight() {
		t.Error("the short text does not fit 80x24")
	}
	short := wizardScreen(m)
	for _, key := range []string{"enter continue", "esc back", "d details"} {
		if !strings.Contains(short, key) {
			t.Errorf("the consent page does not show %q:\n%s", key, short)
		}
	}
	m = pressKey(m, keyRune('d'))
	if !m.details {
		t.Fatal("d did not open the full text")
	}
	full := strings.Join(strings.Fields(ansi.Strip(m.noticePanel(wizardTestWidth).View())), " ")
	for _, fact := range fixture.Cases {
		if !strings.Contains(short, fact.Short) {
			t.Errorf("%s: the consent page does not say %q:\n%s", fact.Name, fact.Short, short)
		}
		if !strings.Contains(full, fact.Full) {
			t.Errorf("%s: the full text does not say %q:\n%s", fact.Name, fact.Full, full)
		}
	}
	// Esc leaves the full text first, not the page.
	if m = pressKey(m, keyEsc()); m.page != pageRedactionPreview || m.details {
		t.Errorf("esc in the full text left page %v, details %t", m.page, m.details)
	}
	for _, action := range m.availableActions() {
		if action == keymap.ActionDetails {
			return
		}
	}
	t.Error("the consent page no longer offers the full text")
}
