package keymap

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// FooterHints renders the bottom hints for km restricted to avail's currently
// available actions, in that order: each is a key and what it does. The page
// joins as many as fit (see kit.Frame.WithHints).
//
// It calls the exact same [dispatchableEntries] derivation [Match] and
// [HelpEntries] use, so the footer can never show a hint for an action
// Match could not also resolve. Colors come from the theme only.
func FooterHints(t theme.Theme, km Keymap, avail Availability) []string {
	key := lipgloss.NewStyle().Foreground(t.Color(t.Palette.Ink2)).Bold(true)
	label := lipgloss.NewStyle().Foreground(t.Color(t.Palette.Ink4))
	entries := dispatchableEntries(km, footerAvailability(avail))
	hints := make([]string, 0, len(entries))
	for _, e := range entries {
		hints = append(hints, key.Render(e.Help.Key)+label.Render(" "+e.Help.Desc))
	}
	return hints
}

// FooterView is every hint on one line, for a surface that is not a full page.
func FooterView(t theme.Theme, km Keymap, avail Availability) string {
	return strings.Join(FooterHints(t, km, avail), "   ")
}

// FooterActionsProvider is an optional refinement an Availability may implement
// to show FEWER actions in the footer hint bar than the full set it makes
// dispatchable, while the help overlay (built straight from AvailableActions)
// still lists them all. A step whose field advertises a large action set can
// use this to keep the always-visible footer to its few primary keys and move
// the rest behind help, without ever advertising a footer hint no key could
// match: FooterView intersects the returned list with AvailableActions, so the
// footer can only ever be a SUBSET of what is dispatchable.
type FooterActionsProvider interface {
	FooterActions() []ActionID
}

// footerAvailability narrows an Availability to its footer-preferred actions
// when it implements [FooterActionsProvider], intersected with (and ordered by)
// what is actually available so the footer never lists an undispatchable hint.
// An Availability that does not opt in footers exactly the actions it makes
// available, unchanged.
func footerAvailability(avail Availability) Availability {
	provider, ok := avail.(FooterActionsProvider)
	if !ok {
		return avail
	}
	available := map[ActionID]bool{}
	for _, action := range avail.AvailableActions() {
		available[action] = true
	}
	seen := map[ActionID]bool{}
	var out []ActionID
	for _, action := range provider.FooterActions() {
		if available[action] && !seen[action] {
			out = append(out, action)
			seen[action] = true
		}
	}
	return staticAvailability(out)
}

// staticAvailability adapts a fixed action list to the Availability interface.
type staticAvailability []ActionID

func (s staticAvailability) AvailableActions() []ActionID { return []ActionID(s) }
