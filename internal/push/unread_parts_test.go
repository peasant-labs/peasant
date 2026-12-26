package push

import (
	_ "embed"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/unread_review.yaml
var unreadReviewYAML []byte

func wizardScreen(m PushWizardModel) string {
	return strings.Join(strings.Fields(ansi.Strip(m.viewString())), " ")
}

// TestWizardSaysWhatIsLeftOut drives the consent page over each answer the
// count can give.
func TestWizardSaysWhatIsLeftOut(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string `yaml:"name"`
			Parts   int    `yaml:"parts"`
			Fails   bool   `yaml:"fails"`
			Short   string `yaml:"short"`
			Want    string `yaml:"want"`
			Missing string `yaml:"missing"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(unreadReviewYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			var counted []string
			m := mountWizard(testSessions()).WithUnreadParts(func(ids []string) (int, error) {
				counted = slices.Clone(ids)
				if c.Fails {
					return 0, errors.New("the store is locked")
				}
				return c.Parts, nil
			})
			m = pressKey(acceptStart(m), keyEnter())
			if !slices.Equal(counted, m.SelectedSessionIDs()) {
				t.Errorf("counted %v, want the selected sessions %v", counted, m.SelectedSessionIDs())
			}
			if short := wizardScreen(m); !strings.Contains(short, c.Short) || c.Missing != "" && strings.Contains(short, c.Missing) {
				t.Errorf("the consent page must say %q and not %q; got:\n%s", c.Short, c.Missing, short)
			}
			screen := wizardScreen(pressKey(m, keyRune('d')))
			if c.Want != "" && !strings.Contains(screen, c.Want) {
				t.Errorf("the consent page must say %q; got:\n%s", c.Want, screen)
			}
			if c.Missing != "" && strings.Contains(screen, c.Missing) {
				t.Errorf("the consent page must not say %q; got:\n%s", c.Missing, screen)
			}
			if m = pressKey(m, keyEnter()); m.page != pageFinalConfirm {
				t.Errorf("a finished count must let the user go on; page = %v", m.page)
			}
		})
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "unread review"); err != nil {
		t.Fatal(err)
	}
}

// TestWizardWaitsForTheCount pins that the user can't pass the consent page
// before it says what is left out, and that an answer for an earlier selection
// is dropped.
func TestWizardWaitsForTheCount(t *testing.T) {
	t.Parallel()
	m := acceptStart(mountWizard(testSessions()).WithUnreadParts(func(ids []string) (int, error) { return len(ids), nil }))
	m, first := pressKeyWithCmd(m, keyEnter())
	if screen := wizardScreen(m); !strings.Contains(screen, "counting the parts peasant can't read") {
		t.Fatalf("the consent page must say it is counting; got:\n%s", screen)
	}
	if m = pressKey(m, keyEnter()); m.page != pageRedactionPreview {
		t.Fatalf("the user left the consent page during the count; page = %v", m.page)
	}
	m = pressKey(m, keyEsc())
	m = pressKey(m, keySpace())
	m, second := pressKeyWithCmd(m, keyEnter())
	if m = drainWizard(m, first); !m.review.counting {
		t.Fatal("an answer for the earlier selection was taken for the current one")
	}
	m = drainWizard(m, second)
	if screen := wizardScreen(m); !strings.Contains(screen, "left out 2 parts peasant can't read.") {
		t.Fatalf("the consent page must count the current selection; got:\n%s", screen)
	}
}
