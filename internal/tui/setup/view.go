package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/filelock"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/tui/ingestprogress"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
)

const (
	// commandColumn is where the last page's commands start.
	commandColumn = 30
	// listWidth is the widest the list gets. A preview has the rest.
	listWidth = 72
	// roomyHeight is the shortest window with a row to spare above the line under
	// the list, and tallHeight the shortest with room for every key.
	roomyHeight = 24
	tallHeight  = 28
	// previewFrom is the narrowest page with room for a preview beside the list.
	previewFrom = 100
)

func (p *Program) View() tea.View {
	view := tea.NewView("")
	view.AltScreen = true
	if p.width > 0 && p.height > 0 {
		view.SetContent(p.render())
	}
	return view
}

func (p *Program) geometry() geometry { return layout(p.width, p.height) }

func (p *Program) render() string {
	g := p.geometry()
	if p.tooSmall() {
		return p.look.render(p.deps.Theme, p.keys, g, p.small(g))
	}
	out := page{body: body{width: g.content}, right: []hint{{action: keymap.ActionQuit, label: "quit"}}}
	if p.leaving {
		p.leavingPage(&out)
		return p.look.render(p.deps.Theme, p.keys, g, out)
	}
	switch p.screen {
	case screenWelcome:
		p.welcomePage(&out)
	case screenBrowser:
		p.browserPage(&out)
	case screenUse:
		p.usePage(&out, g)
	case screenPrivacy:
		p.privacyPage(&out)
	case screenReview:
		p.reviewPage(&out)
	case screenSessions:
		p.sessionsPage(&out)
	case screenPicker:
		p.pickerPage(&out, g)
	case screenImport:
		p.importPage(&out)
	case screenDone:
		p.donePage(&out)
	}
	return p.look.render(p.deps.Theme, p.keys, g, out)
}

func (p *Program) steps() []railStep {
	at := map[screen]int{screenUse: 0, screenPrivacy: 1, screenReview: 2}
	now, inSteps := at[p.screen]
	if p.screen == screenWelcome || p.screen == screenBrowser {
		return nil
	}
	if p.answers == nil {
		return nil
	}
	var steps []railStep
	for i, stop := range p.answers.model.Stops {
		state := railDone
		if inSteps && i == now {
			state = railActive
		} else if inSteps && i > now {
			state = railTodo
		}
		steps = append(steps, railStep{title: stop.Title, state: state})
	}
	return steps
}

var backHint = []hint{{action: keymap.ActionBack, label: "back"}}

// choices draws the screen's rows. The cursor's row is amber and says enter.
func (p *Program) choices(b *body, rows []option, after func(option)) {
	widest := 0
	for _, row := range rows {
		widest = max(widest, lipgloss.Width(row.label))
	}
	for i, row := range rows {
		if i > 0 {
			b.gap()
		}
		text := kit.Indent(indent) + p.look.ink.Render(row.label)
		if i == p.cursor {
			text = p.look.amberStrong.Render("› " + row.label)
			if !p.saving && !p.login {
				text += kit.Indent(widest-lipgloss.Width(row.label)+3) + p.look.ink4.Render(p.key(keymap.ActionConfirm))
			}
		}
		b.lines = append(b.lines, line{text: text, focus: i == p.cursor})
		if after != nil {
			after(row)
		}
	}
}

func (p *Program) key(action keymap.ActionID) string { return p.keys[action].Help().Key }

// said adds what the last action had to say, or that a save is under way.
func (p *Program) said(b *body) {
	switch {
	case p.saving:
		b.gap()
		b.add(kit.Indent(indent) + p.working() + p.look.ink3.Render("saving"))
	case p.problem != "":
		b.gap()
		b.text(p.look.danger, indent, p.problem)
	}
}

func (p *Program) welcomePage(out *page) {
	b := &out.body
	b.text(p.look.strong, 0, onboarding.SetupWelcomeTitle)
	b.gap()
	b.text(p.look.ink, 0, onboarding.SetupWelcomeLocal)
	b.gap()
	b.text(p.look.ink3, 0, "setup takes 3 short steps. where do you want to do it?")
	b.wideGap()
	if p.starting {
		b.add(p.working() + p.look.ink3.Render("opening setup in your browser"))
		return
	}
	p.choices(b, p.options(), nil)
	p.said(b)
}

func (p *Program) browserPage(out *page) {
	b := &out.body
	b.text(p.look.strong, 0, "setup is open in your browser")
	b.gap()
	b.add(p.look.ink3.Render("didn't open? go to ") + p.look.link.Hyperlink(p.page.URL).Render(p.page.URL))
	b.wideGap()
	if p.page.Ours {
		b.add(p.look.ink.Render("peasant is running in this window. press ") +
			p.look.strong.Render(p.key(keymap.ActionStop)) + p.look.ink.Render(" to stop it."))
	} else {
		b.text(p.look.ink, 0, "peasant was already running, so it stays on when you leave this window.")
	}
	b.wideGap()
	p.choices(b, p.options(), nil)
	p.said(b)
	label := "stop"
	if !p.page.Ours {
		label = "leave"
	}
	out.left, out.right = []hint{{action: keymap.ActionStop, label: label}}, nil
}

func (p *Program) usePage(out *page, g geometry) {
	out.rail, out.left = p.steps(), backHint
	b := &out.body
	field, _ := p.answers.model.Field(onboarding.FieldVillage)
	rows := p.options()
	for i, choice := range field.Options() {
		if i > 0 {
			b.wideGap()
		}
		at := i == p.cursor
		text := kit.Indent(indent) + p.look.ink.Render(choice.Label)
		if at {
			text = p.look.amberStrong.Render("› " + choice.Label)
			switch {
			case p.login:
				text += kit.Indent(3) + p.working() + p.look.amber.Render("logging in")
			default:
				text += kit.Indent(11-indent-lipgloss.Width(choice.Label)) + p.look.ink4.Render(p.key(keymap.ActionConfirm))
			}
		}
		b.lines = append(b.lines, line{text: text, focus: at})
		description := choice.Description
		if rows[i].id == chooseOnline && p.connected {
			description = "you're logged in to peasant online on this computer."
		}
		b.text(p.look.ink3, indent, description)
	}
	switch {
	case p.login:
		p.loginWait(b, g)
		out.left = []hint{{action: keymap.ActionBack, label: "stop waiting"}}
		if p.loginURL != "" {
			out.left = append(out.left, hint{action: keymap.ActionCopy, label: "copy the address"})
		}
		out.right = nil
	case p.loginErr != nil:
		p.loginFailed(b, g)
	default:
		p.said(b)
	}
}

func (p *Program) loginWait(b *body, g geometry) {
	b.wideGap()
	b.text(p.look.ink, indent, "finish logging in on your browser.")
	if p.loginURL != "" {
		b.gap()
		b.text(p.look.ink3, indent, "didn't open? open this address on this computer:")
		p.unbroken(b, g, p.loginURL, p.look.link.Hyperlink(p.loginURL))
	}
	b.gap()
	if p.deps.Clock.Now().Sub(p.loginStarted) >= onboarding.SetupLogInSlowAfter {
		b.text(p.look.ink, indent, onboarding.SetupLogInSlow)
	}
	wait := "stops waiting after " + p.deps.LoginWait + "."
	if p.copied {
		wait = "copied, if your terminal lets programs copy. " + wait
	}
	b.text(p.look.ink4, indent, wait)
}

// unbroken draws a path or an address that can be selected whole. When it is
// wider than the page its rows run from edge to edge of the window, so a
// selection across them picks up no spaces.
func (p *Program) unbroken(b *body, g geometry, text string, style lipgloss.Style) {
	size := lipgloss.Width(text)
	if size <= g.content-indent {
		b.add(kit.Indent(indent) + style.Render(text))
		return
	}
	for start := 0; start < size; start += g.width {
		b.lines = append(b.lines, line{text: style.Render(ansi.Cut(text, start, start+g.width)), bleed: true})
	}
}

// logPath says where the log is, on one row or with the path on a row of its own,
// so the path can be copied whole.
func (p *Program) logPath(b *body, g geometry, path string) {
	const said = "details are in"
	if indent+len(said)+1+lipgloss.Width(path) <= g.content {
		b.add(kit.Indent(indent) + p.look.ink3.Render(said+" ") + p.look.ink.Render(path))
		return
	}
	b.text(p.look.ink3, indent, said)
	p.unbroken(b, g, path, p.look.ink)
}

func (p *Program) loginFailed(b *body, g geometry) {
	b.wideGap()
	cause := firstLine(p.loginErr)
	failure, known := auth.AsLoginError(p.loginErr)
	if known {
		cause = failure.Cause()
	}
	b.text(p.look.danger, indent, "login didn't finish: "+cause+".")
	if known && failure.LogPath != "" {
		b.gap()
		p.logPath(b, g, discovery.ShortenPath(failure.LogPath))
	}
	b.gap()
	b.text(p.look.ink3, indent, "choose online to try again.")
}

func (p *Program) privacyPage(out *page) {
	out.rail, out.left = p.steps(), backHint
	b := &out.body
	rows := p.options()
	at := rows[min(p.cursor, len(rows)-1)]
	for _, field := range p.answers.fields(onboarding.FlowImportPrivacy) {
		p.settingRow(out, field, at.setting != nil && at.setting.Key() == field.Key())
	}
	b.add(valueRow(p.look.ink4, "your own patterns", p.look.ink4, "soon"))
	b.wideGap()
	p.rowIn(b, at.id == chooseContinue, "continue")
	p.said(b)
}

// settingRow draws a setting, its value, and what it does. The one at the
// cursor shows every choice, with the one in force underlined.
func (p *Program) settingRow(out *page, field onboarding.Field, at bool) {
	b := &out.body
	now, err := p.answers.setting(field)
	if err != nil {
		b.text(p.look.danger, indent, firstLine(err))
		b.wideGap()
		return
	}
	switch {
	case at:
		choices := make([]string, len(now.options))
		for i, choice := range now.options {
			style := p.look.ink4
			if i == now.current {
				style = p.look.current
			}
			choices[i] = style.Render(choice.Label)
		}
		strip := strings.Join(choices, kit.Indent(3))
		text := p.look.amberStrong.Render("› " + field.Label())
		text += kit.Indent(max(valueColumn-lipgloss.Width(text), 1))
		const change = "enter to change"
		switch {
		case lipgloss.Width(text)+lipgloss.Width(strip)+3+len(change) <= b.width:
			text += strip + kit.Indent(3) + p.look.ink4.Render(change)
			b.lines = append(b.lines, line{text: text, focus: true})
		case lipgloss.Width(text)+lipgloss.Width(strip) <= b.width:
			b.lines = append(b.lines, line{text: text + strip, focus: true})
			out.left = append([]hint{{action: keymap.ActionConfirm, label: "to change"}}, backHint...)
		default:
			b.lines = append(b.lines, line{text: strings.TrimRight(text, " "), focus: true})
			b.add(kit.Indent(indent) + strip)
			out.left = append([]hint{{action: keymap.ActionConfirm, label: "to change"}}, backHint...)
		}
	case now.changeable():
		b.add(valueRow(p.look.ink, field.Label(), p.look.ink, now.value()))
	default:
		b.add(valueRow(p.look.ink3, field.Label(), p.look.ink3, now.value()))
	}
	b.text(p.look.ink3, indent, field.Description())
	b.wideGap()
}

func valueRow(labelStyle lipgloss.Style, label string, valueStyle lipgloss.Style, value string) string {
	return kit.Indent(indent) + labelStyle.Render(kit.FitCell(label, valueColumn-indent)) + valueStyle.Render(value)
}

func (p *Program) rowIn(b *body, at bool, label string) {
	if !at {
		b.add(kit.Indent(indent) + p.look.ink.Render(label))
		return
	}
	text := p.look.amberStrong.Render("› " + label)
	if !p.saving {
		text += kit.Indent(3) + p.look.ink4.Render(p.key(keymap.ActionConfirm))
	}
	b.lines = append(b.lines, line{text: text, focus: true})
}

func (p *Program) reviewPage(out *page) {
	out.rail, out.left = p.steps(), backHint
	b := &out.body
	use := "local"
	if p.use == onboarding.SetupActionOnline {
		use = "online"
	}
	stop, _ := p.answers.model.StopByKey(onboarding.FlowVillage)
	b.add(valueRow(p.look.ink3, stop.Title, p.look.ink, use))
	for _, field := range p.answers.fields(onboarding.FlowImportPrivacy) {
		value := ""
		if now, err := p.answers.setting(field); err == nil {
			value = now.value()
		}
		b.gap()
		b.add(valueRow(p.look.ink3, field.Label(), p.look.ink, value))
		if field.Key() == onboarding.FieldRetention && p.answers.changesClaude() {
			b.text(p.look.ink3, valueColumn, "save also changes this in claude code's own settings.")
		}
	}
	b.wideGap()
	p.rowIn(b, true, "save")
	p.said(b)
	b.wideGap()
	b.add(kit.Indent(indent) + p.look.ink4.Render("change any of this later with ") + p.look.ink2.Render("peasant config"))
}

func (p *Program) sessionOptions() []option {
	skip := option{id: chooseSkip, label: "skip for now"}
	again := option{id: chooseScanAgain, label: "scan again"}
	if p.opening && !p.waited {
		// The list is a moment away, and its first row is another one.
		return nil
	}
	if p.scan == onboarding.ScanRunning || p.opening {
		return []option{skip}
	}
	if p.choice != nil && p.choice.contradicts() {
		return []option{skip, again}
	}
	if p.choice == nil {
		return []option{again, skip}
	}
	offered, apart := p.choice.offered()
	all := option{id: chooseAll, label: fmt.Sprintf("import all %d", len(offered))}
	switch len(offered) {
	case 0:
		return []option{skip, again}
	case 1:
		all.label = "import it"
		if apart == 0 {
			return []option{all, skip}
		}
	}
	rows := []option{all, {id: chooseSome, label: "choose which ones"}, skip}
	if saved := p.savedChoice(offered); saved > 0 {
		// Enter on the first row must not undo a choice made before.
		rows = append([]option{{id: chooseSaved, label: fmt.Sprintf("import the %d you chose before", saved)}}, rows...)
	}
	return rows
}

// savedChoice counts the sessions of a choice made before, or is 0 when there
// is none or it is the same as importing all that is offered.
func (p *Program) savedChoice(offered []onboarding.Node) int {
	chosen := p.choice.chosen()
	if slices.Equal(chosen, unlocked(offered)) {
		return 0
	}
	return len(chosen)
}

func (p *Program) sessionsPage(out *page) {
	out.rail, out.left = p.steps(), backHint
	b := &out.body
	switch {
	case p.scan == onboarding.ScanRunning || p.opening:
		b.add(p.working() + p.look.strong.Render("looking for sessions on this computer"))
		if done, total := p.scanned.counts(); total > 0 {
			b.text(p.look.ink3, indent, fmt.Sprintf("%d of %d checked.", done, total))
		}
	case p.choice == nil:
		b.text(p.look.strong, 0, "couldn't look for sessions")
		if p.scanErr != nil {
			b.text(p.look.danger, 0, firstLine(p.scanErr))
		}
	case p.choice.contradicts():
		b.text(p.look.strong, 0, "can't tell which sessions to import")
		b.text(p.look.ink3, 0, "choices saved for the same project contradict each other. correct them under selection in "+
			discovery.ShortenPath(p.deps.Source.ConfigPath)+", then scan again.")
	case len(p.choice.sessions()) == 0:
		b.text(p.look.strong, 0, onboarding.SetupNoSessionsTitle)
		if looked := p.looked(); looked != "" {
			b.text(p.look.ink3, 0, looked)
		}
		b.text(p.look.ink3, 0, onboarding.SetupNoSessionsBody)
	default:
		offered, apart := p.choice.offered()
		count := len(offered)
		b.text(p.look.strong, 0, fmt.Sprintf("%d %s found on this computer", count, defaults.SessionWord(count)))
		b.text(p.look.ink3, 0, p.foundIn(offered))
		if apart > 0 {
			has, stay := "1 more has", " choose it in the list, or it stays out."
			if apart > 1 {
				has, stay = fmt.Sprintf("%d more have", apart), " choose them in the list, or they stay out."
			}
			if p.savedChoice(offered) > 0 {
				// The choice made before may hold some of them.
				stay = ""
			}
			b.text(p.look.ink3, 0, has+" no project folder on this computer."+stay)
		}
	}
	if p.notice != "" {
		b.gap()
		b.text(p.look.ink3, 0, p.notice)
	}
	b.wideGap()
	p.choices(b, p.options(), nil)
	p.said(b)
}

// foundIn names the harnesses and counts the projects of the sessions found.
func (p *Program) foundIn(sessions []onboarding.Node) string {
	seen := map[defaults.Harness]bool{}
	for _, node := range sessions {
		seen[node.Harness] = true
	}
	var names []string
	for _, harness := range defaults.AllHarnesses {
		if seen[harness] {
			names = append(names, discovery.HarnessLabel(harness.String()))
		}
	}
	projects := p.choice.projects()
	if projects == 0 {
		return fmt.Sprintf("from %s, with no project folder on this computer.", list(names))
	}
	word := "projects"
	if projects == 1 {
		word = "project"
	}
	return fmt.Sprintf("from %s, in %d %s.", list(names), projects, word)
}

// looked says where a scan that found nothing looked, what it couldn't read,
// and which harnesses this computer doesn't have.
func (p *Program) looked() string {
	var read, unread, absent []string
	for _, harness := range defaults.AllHarnesses {
		found, configured := p.found.Inventory[harness]
		switch {
		case !configured:
		case found.Absent:
			absent = append(absent, discovery.HarnessLabel(harness.String()))
		case found.State.IsOperational():
			read = append(read, discovery.HarnessLabel(harness.String()))
		case found.State == discovery.DiscoveryFailed:
			unread = append(unread, discovery.HarnessLabel(harness.String()))
		}
	}
	var said []string
	if len(read) > 0 {
		said = append(said, "looked in "+list(read)+".")
	}
	if len(unread) > 0 {
		said = append(said, "couldn't read "+list(unread)+".")
	}
	if len(absent) > 0 {
		verb := " aren't"
		if len(absent) == 1 {
			verb = " isn't"
		}
		said = append(said, list(absent)+verb+" installed.")
	}
	return strings.Join(said, " ")
}

func list(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// previews reports whether the window has room for a preview beside the list.
func (p *Program) previews() bool {
	return p.geometry().content >= previewFrom && p.found.Preview != nil
}

// besideList reports whether the preview is on screen. A search has the page to
// itself until it is done.
func (p *Program) besideList() bool { return p.previews() && !p.picker.searching() }

// pickerKeys are the keys of the list in rows, and the space between two of them.
// While someone types, every one of them is text.
func (p *Program) pickerKeys() ([][]hint, int) {
	if p.picker.searching() {
		return nil, hintGap
	}
	state := "off"
	if p.picker.branches {
		state = "on"
	}
	hints := []hint{
		{action: keymap.ActionSearch, label: "search"}, {action: keymap.ActionFilter, label: "filter by harness"},
		{action: keymap.ActionGroupBranches, label: "group by Git branch", state: state}, {action: keymap.ActionSelectAll, label: "all or none"},
		{action: keymap.ActionCollapseAll, label: "collapse all"}, {action: keymap.ActionExpandAll, label: "expand all"},
		{action: keymap.ActionTop, label: "top of list"}, {action: keymap.ActionBottom, label: "bottom of list"},
	}
	// What changes the list goes on one row, and what moves through it on the next.
	rows, gap := [][]hint{hints[:4], hints[4:]}, hintGap
	if !fits(p.look, p.keys, rows, p.geometry().content, gap) {
		gap = tightHintGap
	}
	if !fits(p.look, p.keys, rows, p.geometry().content, gap) {
		rows = flow(p.look, p.keys, hints, p.geometry().content, gap)
	}
	if p.height >= tallHeight {
		return rows, gap
	}
	// The first keys matter most. The rest still work in a small window.
	return rows[:min(len(rows), 2)], gap
}

func fits(l look, keys keymap.Keymap, rows [][]hint, width, gap int) bool {
	for _, row := range rows {
		if lipgloss.Width(l.hints(keys, row, gap)) > width {
			return false
		}
	}
	return true
}

// flow breaks hints into rows no wider than width, with gap between two of them.
func flow(l look, keys keymap.Keymap, hints []hint, width, gap int) [][]hint {
	var rows [][]hint
	var row []hint
	for _, next := range hints {
		if len(row) > 0 && lipgloss.Width(l.hints(keys, append(row[:len(row):len(row)], next), gap)) > width {
			rows, row = append(rows, row), nil
		}
		row = append(row, next)
	}
	return append(rows, row)
}

// listHeight is the rows the list has, above what is said under it.
func (p *Program) listHeight() int {
	keys, _ := p.pickerKeys()
	return p.geometry().bodyHeight(len(keys)) - len(p.underList())
}

// underList says what happens to the sessions left out, after an empty row where
// the window has one to give.
func (p *Program) underList() []string {
	words := strings.Split(p.look.ink3.Render(ansi.Wrap(onboarding.SetupLeftOut, p.geometry().content, "")), "\n")
	if p.height < roomyHeight {
		return words
	}
	return append([]string{""}, words...)
}

func (p *Program) sizePicker() {
	if p.picker == nil || p.tooSmall() {
		return
	}
	g := p.geometry()
	if p.besideList() {
		// Two columns more than the list takes, so it stays clear of the divider.
		p.split = p.split.WithRatio(float64(listWidth+2) / float64(g.content))
		p.split.SetSize(g.content, p.listHeight())
		return
	}
	p.split.SetSize(g.content, p.listHeight())
	p.picker.SetSize(g.content, p.listHeight())
}

func (p *Program) pickerPage(out *page, _ geometry) {
	out.rail, out.left = p.steps(), backHint
	out.keys, out.keyGap = p.pickerKeys()
	switch {
	case p.picker.searching():
		out.left = []hint{{action: keymap.ActionKeepFilter, label: "keep these results"}, {action: keymap.ActionClearFilter, label: "clear search"}}
		out.right = nil
	case p.picker.filtered():
		label := "clear search"
		if p.picker.only != "" {
			label = "clear filter"
		}
		out.left = []hint{{action: keymap.ActionClearFilter, label: label}}
	}
	view := p.picker.View()
	if p.besideList() {
		view = p.split.View()
	}
	rows := strings.Split(view, "\n")
	under := p.underList()
	if said := p.pickerSaid(); said != "" {
		// The list has its own last row for the import, so what it has to say
		// goes where the gap above that row was.
		at := max(len(rows)-2, 0)
		if !p.besideList() {
			rows[at] = said
		} else {
			out.left = nil
			out.keys = nil
			under = append(under, "", said)
		}
	}
	for _, row := range append(rows, under...) {
		out.body.add(row)
	}
}

func (p *Program) pickerSaid() string {
	switch {
	case p.saving:
		return p.working() + p.look.ink3.Render("saving")
	case p.problem != "":
		return p.look.danger.Render(ansi.Truncate(p.problem, p.geometry().content, "…"))
	}
	return ""
}

func (p *Program) importPage(out *page) {
	out.rail = p.steps()
	out.left, out.right = []hint{{action: keymap.ActionStop, label: "stop"}}, nil
	b := &out.body
	title := fmt.Sprintf("importing %d %s", p.importCount, defaults.SessionWord(p.importCount))
	if p.stopping {
		title = "stopping"
		out.left = []hint{{action: keymap.ActionStop, label: "leave now"}}
	}
	head := p.working() + p.look.strong.Render(title)
	rows := p.phaseRows()
	elapsed, left := seconds(p.progress.Elapsed()), ""
	if remaining, ok := p.progress.Remaining(); ok {
		left = "about " + seconds(remaining) + " left"
	}
	if waiting := p.progress.Waiting(); waiting != "" {
		left = waiting
	}
	var frame []string
	if art := p.deps.Animation; art != nil && len(art.Frames) > 0 {
		frame = art.Frames[p.frame%len(art.Frames)]
	}
	// The totals under the phases need two rows, and the picture, the phases and
	// the totals each need an empty row above them. A window without those rows
	// has the totals beside the title, and one too short for that has no picture.
	const totals, gaps = 2, 3
	room := p.geometry().bodyHeight(0) - 1 - len(rows) - len(frame)
	beside := len(frame) > 0 && room >= 0 && room < totals+gaps
	if beside {
		time := " · " + elapsed + " so far"
		if left != "" {
			time += " · " + left
		}
		head += p.look.ink4.Render(ansi.Truncate(time, max(b.width-ansi.StringWidth(head), 0), "…"))
	}
	b.add(head)
	b.gap()
	if room >= 0 && len(frame) > 0 {
		for _, row := range frame {
			b.add(p.look.ink4.Render(ansi.Truncate(row, b.width, "")))
		}
		b.wideGap()
	}
	b.lines = append(b.lines, rows...)
	if beside {
		return
	}
	if left == "" {
		left = "working it out"
	}
	b.gap()
	b.add(kit.Indent(3) + p.look.ink4.Render("total elapsed ") + p.look.ink.Render(elapsed))
	b.add(kit.Indent(3) + p.look.ink4.Render("estimate"+kit.Indent(6)) + p.look.ink.Render(ansi.Truncate(left, max(b.width-17, 1), "…")))
}

func seconds(d time.Duration) string { return d.Round(time.Second).String() }

// phaseRows is one row for each phase of the import, with only what the
// pipeline reports about it.
func (p *Program) phaseRows() []line {
	const nameWidth, countWidth = 13, 11
	focus, focused := p.progress.FocusedStage()
	var rows []line
	for _, phase := range p.progress.Phases() {
		if !phase.Progress.Started && startsOnlyWhenNeeded(phase.Stage) {
			continue
		}
		rows = append(rows, line{text: p.phaseRow(phase, nameWidth, countWidth), focus: focused && phase.Stage == focus})
	}
	return rows
}

// startsOnlyWhenNeeded names the stages most imports never run. A row for one
// that will not start would read as work still to come.
func startsOnlyWhenNeeded(stage ingest.Stage) bool {
	return stage == ingest.StageRecover || stage == ingest.StageReconcile
}

func (p *Program) phaseRow(phase ingestprogress.Phase, nameWidth, countWidth int) string {
	now := phase.Progress
	style, mark := p.look.ink4, " "
	switch {
	case now.HasErr:
		style, mark = p.look.danger, "✗"
	case now.Ended:
		style, mark = p.look.done, "✓"
	case now.Started:
		style, mark = p.look.amber, p.workingFrame()
	}
	filled, empty := kit.ProgressTrack(now.Done, now.Total, now.Ended)
	count := ""
	if now.Total > 0 {
		count = fmt.Sprintf("%d/%d", now.Done, now.Total)
	}
	text := kit.Indent(1) + style.Render(ansi.Truncate(mark, 1, "")) + kit.Indent(1) +
		style.Render(kit.FitCell(strings.ToLower(phase.Stage.String()), nameWidth)) + kit.Indent(1) +
		p.look.strong.UnsetBold().Render(filled) + p.look.rule.Render(empty) + kit.Indent(2) + style.Render(kit.FitCell(count, countWidth))
	if now.Started {
		text += p.look.ink4.Render(seconds(phase.Elapsed))
	}
	if now.BytesTotal > 0 {
		text += p.look.ink4.Render(kit.Indent(3) + defaults.HumanByteSize(now.BytesDone) + "/" + defaults.HumanByteSize(now.BytesTotal))
	}
	return ansi.Truncate(text, p.geometry().content, "")
}

func (p *Program) doneOptions() []option {
	var rows []option
	if p.stopped {
		rows = append(rows, option{id: chooseImportAgain, label: "import the rest"})
	} else if p.importErr != nil {
		rows = append(rows, option{id: chooseImportAgain, label: "try again"})
	}
	finish := option{id: chooseFinish, label: "finish"}
	// An import that ended early can have brought some.
	some := p.holdsSessions() || p.stopped || p.importErr != nil
	if some {
		rows = append(rows, option{id: chooseNext, label: "open your sessions", next: onboarding.NextStepWebStart})
	} else {
		// There is nothing to open, so the way out comes first.
		rows = append(rows, finish)
	}
	if p.connected && p.holdsSessions() {
		// Without a login, or with nothing imported, the command only fails.
		rows = append(rows, option{id: chooseNext, label: "publish a session", next: onboarding.NextStepVillagePush})
	}
	if !p.connected {
		rows = append(rows, option{id: chooseNext, label: "log in to peasant online", next: onboarding.NextStepVillageLogin})
	}
	if some {
		rows = append(rows, finish)
	}
	return rows
}

// holdsSessions reports whether the local store has any session now.
func (p *Program) holdsSessions() bool {
	imported := p.result != nil && p.result.New+p.result.Updated+p.result.Unchanged > 0
	return imported || p.choice != nil && p.choice.stored > 0
}

func (p *Program) donePage(out *page) {
	out.rail = p.steps()
	b := &out.body
	switch {
	case p.stopped:
		b.text(p.look.strong, 0, "import stopped")
		b.text(p.look.ink3, 0, "what was already imported stays. nothing is published.")
	case p.importErr != nil:
		b.text(p.look.strong, 0, "the import didn't finish")
		b.text(p.look.danger, 0, firstLine(p.importErr))
		b.text(p.look.ink3, 0, "your settings are saved. nothing is published.")
	default:
		b.text(p.look.strong, 0, "you're set up")
		b.text(p.look.ink3, 0, p.imported())
	}
	if p.result != nil && !p.stopped {
		if p.result.Errors > 0 {
			b.text(p.look.danger, 0, fmt.Sprintf("%d %s couldn't be imported.", p.result.Errors, defaults.SessionWord(p.result.Errors)))
		}
		if notes := len(p.result.Diagnostics); notes > 0 {
			word := "warnings"
			if notes == 1 {
				word = "warning"
			}
			b.text(p.look.ink3, 0, fmt.Sprintf("the import had %d %s. they are printed when you leave.", notes, word))
		}
	}
	b.wideGap()
	b.text(p.look.ink3, 0, "what next?")
	b.gap()
	for i, row := range p.options() {
		if i > 0 {
			b.gap()
		}
		b.lines = append(b.lines, line{text: p.nextRow(row, i == p.cursor, b.width), focus: i == p.cursor})
	}
}

func (p *Program) nextRow(row option, at bool, width int) string {
	command := kickstart.NextStepCommand(row.next)
	label, commandStyle := kit.Indent(indent)+p.look.ink.Render(row.label), p.look.ink3
	if at {
		label, commandStyle = p.look.amberStrong.Render("› "+row.label), p.look.amber
	}
	hint := p.key(keymap.ActionConfirm)
	if command != "" {
		hint += " to run"
		label += kit.Indent(max(commandColumn-lipgloss.Width(label), 1)) + commandStyle.Render(command)
	}
	if at && lipgloss.Width(label)+3+len(hint) <= width {
		label += kit.Indent(3) + p.look.ink4.Render(hint)
	}
	return label
}

// workingFrame is the spinner's present frame, and working is that in amber.
// The kit draws its own frame like a selected row, on a filled ground.
func (p *Program) workingFrame() string { return ansi.Strip(p.spinner.CurrentFrame()) }

func (p *Program) working() string { return p.look.amber.Render(p.workingFrame()) }

// imported says what a finished import did, or that none ran.
func (p *Program) imported() string {
	if p.result == nil && p.holdsSessions() {
		return "no new sessions were imported. the ones from before are still here."
	}
	if p.result == nil {
		return "no sessions are imported yet. run peasant kickstart when you want some."
	}
	count := p.result.New + p.result.Updated
	if count == 0 && p.result.Unchanged > 0 {
		return "your sessions were already imported. nothing is published."
	}
	more := ""
	if count > p.importCount {
		// The list shows only sessions a person started. The import brings the
		// ones those started too, and counts them.
		more = ", counting the ones your sessions started"
	}
	return fmt.Sprintf("%d %s imported%s. nothing is published.", count, defaults.SessionWord(count), more)
}

func (p *Program) leavingPage(out *page) {
	out.rail, out.left, out.right = p.steps(), backHint, nil
	b := &out.body
	b.text(p.look.strong, 0, "leave setup without saving?")
	b.add(p.look.ink3.Render("run ") + p.look.ink.Render("peasant kickstart") + p.look.ink3.Render(" to start again."))
	b.wideGap()
	p.choices(b, p.options(), nil)
}

// small is the page of a window setup does not fit in.
func (p *Program) small(g geometry) page {
	out := page{body: body{width: g.content}, right: []hint{{action: keymap.ActionQuit, label: "quit"}}}
	if p.importing || p.saving {
		out.right = []hint{{action: keymap.ActionStop, label: "stop"}}
	}
	b := &out.body
	b.text(p.look.strong, 0, "make this window a little bigger")
	b.gap()
	b.text(p.look.ink3, 0, fmt.Sprintf("setup needs at least %d × %d. now it is %d × %d.", MinWidth, MinHeight, p.width, p.height))
	for i, step := range p.steps() {
		if step.state == railActive {
			b.gap()
			b.text(p.look.ink3, 0, fmt.Sprintf("your place is kept: step %d of %d, %s", i+1, len(p.steps()), step.title))
		}
	}
	return out
}

// saveProblem says why the settings were not saved, in one row: the reason the
// computer gave, and the folder it is about.
func saveProblem(err error) string {
	cause, at := error(nil), ""
	var path *fs.PathError
	var link *os.LinkError
	switch {
	case ingest.DiskFull(err):
		return firstLine(err)
	case filelock.IsDeadline(err):
		return "another peasant is changing your settings. wait for it, then save again."
	case errors.As(err, &path):
		cause, at = path.Err, path.Path
	case errors.As(err, &link):
		cause, at = link.Err, link.New
	default:
		return firstLine(err)
	}
	return fmt.Sprintf("nothing was saved: %v in %s", cause, discovery.ShortenPath(filepath.Dir(at)))
}

// firstLine is the one sentence of an error a page has room for. A full report
// gives its reason on a "why:" line; anything else says it first.
func firstLine(err error) string {
	if err == nil {
		return ""
	}
	if ingest.DiskFull(err) {
		return ingest.DiskFullReason
	}
	first := ""
	for line := range strings.Lines(err.Error()) {
		line = strings.TrimSpace(line)
		if why, ok := strings.CutPrefix(line, "why: "); ok {
			return why
		}
		if first == "" {
			first = line
		}
	}
	return first
}
