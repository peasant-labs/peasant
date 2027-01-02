package setup

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// importRow is the id of the last row of the list, which starts the import. A
// session id never starts with a space.
const importRow = " import"

// newProjectsRow is the id of the box above it: whether projects that appear later
// are imported.
const newProjectsRow = " new projects"

// listChrome is the rows above the list: search, its rule, harnesses, a gap.
// listFoot is what is below it beside the box: how much is out of view, a gap, the
// import row.
// A list shorter than roomyList gives up that gap for one more session.
const (
	listChrome = 4
	listFoot   = 3
	roomyList  = 14
)

// picker is the list of sessions to import: search, harness filter, projects,
// Git branches, sessions, and the row that starts the import. It is the left
// pane of a kit.PreviewSplit, or the whole page in a narrow window.
type picker struct {
	theme theme.Theme
	look  look
	keys  keymap.Keymap

	nodes    []onboarding.Node
	byID     map[string]onboarding.Node
	children map[string][]string
	roots    []string
	total    int
	harness  []defaults.Harness

	chosen   map[string]bool
	folded   map[string]bool
	branches bool
	only     defaults.Harness
	search   kit.TextField
	kept     string
	cursor   string
	offset   int

	focused       bool
	width, height int
	// newProjects is the box: whether projects that appear later are imported.
	newProjects bool
	// start is set when enter was pressed on the import row; the page reads
	// and clears it.
	start bool
}

var _ kit.LeftPane = (*picker)(nil)

// plain is a label on one row and without escape codes. A harness writes its
// titles, and they can hold anything.
func plain(label string) string {
	return strings.Join(strings.Fields(ansi.Strip(label)), " ")
}

func newPicker(t theme.Theme, forest onboarding.Forest) *picker {
	p := &picker{
		theme: t, look: newLook(t), keys: keymap.Default(),
		byID: map[string]onboarding.Node{}, children: map[string][]string{},
		chosen: map[string]bool{}, folded: map[string]bool{}, branches: true,
		search: kit.NewTextField(t, "search sessions"),
	}
	p.search.SetPrompt("› ", p.look.amberStrong)
	seen := map[defaults.Harness]bool{}
	p.nodes = make([]onboarding.Node, len(forest.Nodes))
	for i, node := range forest.Nodes {
		node.Label = plain(node.Label)
		p.nodes[i] = node
		p.byID[node.ID] = node
		if node.ParentID == "" {
			p.roots = append(p.roots, node.ID)
		} else {
			p.children[node.ParentID] = append(p.children[node.ParentID], node.ID)
		}
		if node.Kind != onboarding.NodeKindSession {
			continue
		}
		if !node.Locked {
			p.total++
		}
		seen[node.Harness] = true
		if node.State == onboarding.NodeStateAll && !node.Locked {
			p.chosen[node.ID] = true
		}
	}
	for _, harness := range defaults.AllHarnesses {
		if seen[harness] {
			p.harness = append(p.harness, harness)
		}
	}
	if len(p.roots) > 0 {
		p.cursor = p.roots[0]
	}
	return p
}

// ids are the chosen sessions in list order.
func (p *picker) ids() []string {
	ids := []string{}
	for _, node := range p.nodes {
		if p.chosen[node.ID] {
			ids = append(ids, node.ID)
		}
	}
	return ids
}

func (p *picker) searching() bool { return p.search.Focused() }

func (p *picker) query() string {
	return strings.ToLower(strings.TrimSpace(p.search.Value()))
}

// listRow is one visible row.
type listRow struct {
	node  onboarding.Node
	depth int
	// in and of count the chosen and all sessions a group row stands for.
	in, of int
}

// under lists the sessions below a row, or the row itself, that the search and
// the harness filter leave.
func (p *picker) under(id string) []string {
	node := p.byID[id]
	if node.Kind == onboarding.NodeKindSession {
		if p.matches(node) {
			return []string{id}
		}
		return nil
	}
	var ids []string
	for _, child := range p.children[id] {
		ids = append(ids, p.under(child)...)
	}
	return ids
}

// matches applies the harness filter and the search. A search also finds a
// session by the name of its project or its Git branch.
func (p *picker) matches(node onboarding.Node) bool {
	if p.only != "" && node.Harness != p.only {
		return false
	}
	query := p.query()
	if query == "" {
		return true
	}
	for {
		if strings.Contains(strings.ToLower(node.Label), query) {
			return true
		}
		parent, ok := p.byID[node.ParentID]
		if !ok {
			return false
		}
		node = parent
	}
}

func (p *picker) rows() []listRow {
	var rows []listRow
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		node := p.byID[id]
		sessions := p.under(id)
		if len(sessions) == 0 {
			return
		}
		if node.Kind == onboarding.NodeKindSession {
			rows = append(rows, listRow{node: node, depth: depth})
			return
		}
		below := depth
		if node.Kind != onboarding.NodeKindBranch || p.branches {
			group := listRow{node: node, depth: depth, of: len(sessions)}
			for _, session := range sessions {
				if p.chosen[session] {
					group.in++
				}
			}
			rows = append(rows, group)
			// A search opens every group: a match nobody can see is no match.
			if p.folded[id] && p.query() == "" {
				return
			}
			below++
		}
		for _, child := range p.children[id] {
			walk(child, below)
		}
	}
	for _, root := range p.roots {
		walk(root, 0)
	}
	return rows
}

// shown are the sessions in the filtered list, folded groups included.
func (p *picker) shown() []string {
	var ids []string
	for _, root := range p.roots {
		ids = append(ids, p.under(root)...)
	}
	return ids
}

// toggle flips a session, or every shown session under a group: all in, unless
// all of them are in already.
func (p *picker) toggle(ids []string) {
	all := true
	open := ids[:0:0]
	for _, id := range ids {
		if p.byID[id].Locked {
			continue
		}
		open = append(open, id)
		all = all && p.chosen[id]
	}
	for _, id := range open {
		if all {
			delete(p.chosen, id)
		} else {
			p.chosen[id] = true
		}
	}
}

func (p *picker) Focus() tea.Cmd { p.focused = true; return nil }

// Blur also ends typing in the search, and keeps its results. Keys go to the
// preview from here on.
func (p *picker) Blur() {
	p.focused = false
	p.search.Blur()
}

func (p *picker) Focused() bool { return p.focused }

func (p *picker) SetSize(width, height int) {
	p.width, p.height = min(width, listWidth), height
	p.search.SetSize(max(p.columns().value-1, 10), 1)
}

// HighlightedID is the row whose preview is shown.
func (p *picker) HighlightedID() (string, bool) {
	if p.cursor == importRow || p.cursor == newProjectsRow || p.cursor == "" {
		return "", false
	}
	return p.cursor, true
}

// AvailableActions are the keys that work now. While the search has the
// keyboard, letters are text.
func (p *picker) AvailableActions() []keymap.ActionID {
	if p.searching() {
		return []keymap.ActionID{keymap.ActionKeepFilter, keymap.ActionClearFilter, keymap.ActionDeleteFilter}
	}
	return []keymap.ActionID{
		keymap.ActionConfirm, keymap.ActionToggle, keymap.ActionUp, keymap.ActionDown,
		keymap.ActionPageUp, keymap.ActionPageDown, keymap.ActionTop, keymap.ActionBottom,
		keymap.ActionExpand, keymap.ActionCollapse, keymap.ActionExpandAll, keymap.ActionCollapseAll,
		keymap.ActionSearch, keymap.ActionFilter, keymap.ActionGroupBranches, keymap.ActionSelectAll,
	}
}

func (p *picker) Update(msg tea.Msg) (kit.LeftPane, tea.Cmd) {
	press, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if !p.searching() {
			return p, nil
		}
		var cmd tea.Cmd
		p.search, cmd = p.search.Update(msg)
		return p, cmd
	}
	action, matched := keymap.Match(p.keys, press, p)
	if p.searching() && (!matched || action == keymap.ActionDeleteFilter) {
		var cmd tea.Cmd
		p.search, cmd = p.search.Update(press)
		p.settle()
		return p, cmd
	}
	if !matched {
		return p, nil
	}
	return p, p.act(action)
}

func (p *picker) act(action keymap.ActionID) tea.Cmd {
	switch action {
	case keymap.ActionKeepFilter:
		p.kept = p.search.Value()
		p.search.Blur()
	case keymap.ActionClearFilter:
		p.clearSearch()
	case keymap.ActionSearch:
		p.cursorToTop()
		return p.search.Focus()
	case keymap.ActionConfirm, keymap.ActionToggle:
		if p.cursor == importRow {
			p.start = action == keymap.ActionConfirm
			return nil
		}
		if p.cursor == newProjectsRow {
			p.newProjects = !p.newProjects
			return nil
		}
		p.toggle(p.under(p.cursor))
	case keymap.ActionUp:
		p.move(-1)
	case keymap.ActionDown:
		p.move(1)
	case keymap.ActionPageUp:
		p.move(-p.listHeight())
	case keymap.ActionPageDown:
		p.move(p.listHeight())
	case keymap.ActionTop:
		p.cursorToTop()
	case keymap.ActionBottom:
		if rows := p.rows(); len(rows) > 0 {
			p.cursor = rows[len(rows)-1].node.ID
		}
	case keymap.ActionExpand:
		delete(p.folded, p.cursor)
	case keymap.ActionCollapse:
		p.fold(p.cursor)
	case keymap.ActionExpandAll:
		p.folded = map[string]bool{}
	case keymap.ActionCollapseAll:
		for _, root := range p.roots {
			p.folded[root] = true
		}
		p.settle()
	case keymap.ActionFilter:
		p.nextHarness()
	case keymap.ActionGroupBranches:
		p.branches = !p.branches
		p.settle()
	case keymap.ActionSelectAll:
		p.toggle(p.shown())
	}
	return nil
}

func (p *picker) clearSearch() {
	p.search.SetValue("")
	p.kept = ""
	p.search.Blur()
	p.settle()
}

// filtered reports whether a kept search or a harness narrows the list.
func (p *picker) filtered() bool { return !p.searching() && (p.query() != "" || p.only != "") }

// clearFilters brings every session back.
func (p *picker) clearFilters() {
	p.only = ""
	p.clearSearch()
}

func (p *picker) cursorToTop() {
	if rows := p.rows(); len(rows) > 0 {
		p.cursor = rows[0].node.ID
	}
}

// fold closes a group, or the group a session is in, and moves to it.
func (p *picker) fold(id string) {
	node, ok := p.byID[id]
	if !ok {
		return
	}
	if node.Kind == onboarding.NodeKindSession || p.folded[id] {
		parent, ok := p.byID[node.ParentID]
		if ok && parent.Kind == onboarding.NodeKindBranch && !p.branches {
			parent, ok = p.byID[parent.ParentID]
		}
		if !ok {
			return
		}
		node = parent
	}
	p.folded[node.ID] = true
	p.cursor = node.ID
}

func (p *picker) nextHarness() {
	if p.only == "" {
		if len(p.harness) > 0 {
			p.only = p.harness[0]
		}
	} else {
		for i, harness := range p.harness {
			if harness == p.only {
				p.only = ""
				if i+1 < len(p.harness) {
					p.only = p.harness[i+1]
				}
				break
			}
		}
	}
	p.settle()
}

// move steps the cursor over the rows, the box and then the import row.
func (p *picker) move(by int) {
	rows := p.rows()
	at := len(rows) + 1
	if p.cursor == newProjectsRow {
		at = len(rows)
	}
	for i, row := range rows {
		if row.node.ID == p.cursor {
			at = i
		}
	}
	at = min(max(at+by, 0), len(rows)+1)
	switch at {
	case len(rows):
		p.cursor = newProjectsRow
		return
	case len(rows) + 1:
		p.cursor = importRow
		return
	}
	p.cursor = rows[at].node.ID
}

// settle moves a cursor whose row is gone to the nearest group above it that is
// still there, or to the top.
func (p *picker) settle() {
	rows := p.rows()
	if len(rows) == 0 || p.cursor == importRow || p.cursor == newProjectsRow {
		p.cursor = importRow
		if len(rows) > 0 {
			p.cursor = rows[0].node.ID
		}
		return
	}
	for id := p.cursor; id != ""; id = p.byID[id].ParentID {
		for _, row := range rows {
			if row.node.ID == id {
				p.cursor = id
				return
			}
		}
	}
	p.cursor = rows[0].node.ID
}

func (p *picker) listHeight() int { return max(p.height-listChrome-p.foot(), 1) }

func (p *picker) foot() int {
	box := len(p.newProjectsLines())
	if p.height < roomyList {
		return listFoot - 1 + box
	}
	return listFoot + box
}

// columns are where a row's harness, value and enter hint start.
type columns struct{ harness, value, enter int }

func (p *picker) columns() columns {
	c := columns{enter: p.width - 5}
	c.value = c.enter - 11
	c.harness = c.value - 13
	return c
}

func (p *picker) View() string {
	rows := p.rows()
	height := p.listHeight()
	at := len(rows)
	for i, row := range rows {
		if row.node.ID == p.cursor {
			at = i
		}
	}
	p.offset = min(max(p.offset, at-height+1), max(at, 0))
	p.offset = max(min(p.offset, len(rows)-height), 0)
	list := make([]string, 0, height)
	for i := p.offset; i < len(rows) && len(list) < height; i++ {
		list = append(list, p.row(rows[i]))
	}
	if len(rows) == 0 {
		list = append(list, p.look.ink3.Render("no session matches."))
	}
	out := []string{
		p.searchLine(), p.look.rule.Render(strings.Repeat("─", max(p.width, 0))), p.harnessLine(),
		p.beyond(p.offset, "above"),
	}
	out = append(out, list...)
	// The import row follows the list, and stays on the last row once the list
	// fills the page.
	out = append(out, p.beyond(len(rows)-p.offset-height, "below"))
	if p.height >= roomyList {
		out = append(out, "")
	}
	out = append(out, p.newProjectsLines()...)
	out = append(out, p.importLine())
	return strings.Join(out, "\n")
}

// beyond says how many rows are out of view on one side of the list. It is an
// empty row when there are none.
func (p *picker) beyond(rows int, side string) string {
	if rows <= 0 {
		return ""
	}
	return kit.Indent(2) + p.look.ink4.Render(fmt.Sprintf("%d more %s", rows, side))
}

func (p *picker) searchLine() string {
	text := p.look.ink4.Render("search sessions")
	switch {
	case p.searching():
		text = p.search.View()
	case p.query() != "":
		text = p.look.amberStrong.Render("› ") + p.look.strong.Render(p.search.Value())
	}
	if p.query() == "" {
		return text
	}
	count := len(p.shown())
	word := "matches"
	if count == 1 {
		word = "match"
	}
	right := p.look.ink3.Render(fmt.Sprintf("%d %s", count, word))
	column := min(p.columns().value, p.width-lipgloss.Width(right))
	return text + kit.Indent(max(column-lipgloss.Width(text), 1)) + right
}

// harnessLine names every harness with its count, the one in force underlined.
func (p *picker) harnessLine() string {
	counts := map[defaults.Harness]int{}
	all, only := 0, p.only
	p.only = ""
	for _, id := range p.shown() {
		counts[p.byID[id].Harness]++
		all++
	}
	p.only = only
	items := []string{p.facet("all", p.look.ink3, all, only == "")}
	for _, harness := range p.harness {
		items = append(items, p.facet(discovery.HarnessLabel(harness.String()), p.look.harness(harness), counts[harness], only == harness))
	}
	line := p.look.ink4.Render("harness") + kit.Indent(3) + strings.Join(items, kit.Indent(4))
	if lipgloss.Width(line) > p.width {
		line = strings.Join(items, kit.Indent(2))
	}
	return ansi.Truncate(line, max(p.width, 0), "…")
}

func (p *picker) facet(name string, style lipgloss.Style, count int, current bool) string {
	if current {
		return p.look.current.Render(fmt.Sprintf("%s %d", name, count))
	}
	return style.Render(name) + p.look.ink3.Render(fmt.Sprintf(" %d", count))
}

func (p *picker) row(row listRow) string {
	// The search has the keyboard while someone types in it, so no row does.
	at := row.node.ID == p.cursor && !p.searching()
	if row.node.Kind == onboarding.NodeKindSession {
		return p.sessionRow(row, at)
	}
	c := p.columns()
	fold := "▾ "
	if p.folded[row.node.ID] && p.query() == "" {
		fold = "▸ "
	}
	name := p.look.strong
	if row.node.Kind == onboarding.NodeKindBranch {
		name = p.look.ink2
	}
	if at {
		name = p.look.amberStrong
	}
	count := p.look.ink3
	if row.in == row.of {
		count = p.look.done
	}
	left := p.look.ink4.Render(fold) +
		name.Render(ansi.Truncate(row.node.Label, max(c.value-2*row.depth-4, 1), "…"))
	chosen := count.Render(fmt.Sprintf("%d of %d", row.in, row.of))
	if p.searching() {
		chosen = "" // The number of matches is above this column.
	}
	return p.placed(at, 2*row.depth, left, cell{c.value, chosen}, p.enter(at, c))
}

func (p *picker) sessionRow(row listRow, at bool) string {
	c := p.columns()
	chosen := p.chosen[row.node.ID]
	title, harness := p.look.ink, p.look.harness(row.node.Harness)
	value, valueStyle := "import", p.look.done
	if !chosen {
		title, harness, value, valueStyle = p.look.ink4, p.look.ink4, "leave out", p.look.ink4
	}
	if row.node.Locked {
		value = "can't import"
	}
	mark := kit.Indent(2)
	if at {
		title, mark = p.look.amberStrong, p.look.amberStrong.Render("› ")
	}
	room := max(c.harness-2*row.depth-4, 1)
	left := mark + p.matched(ansi.Truncate(row.node.Label, room, "…"), title)
	return p.placed(at, 2*row.depth, left,
		cell{c.harness, harness.Render(discovery.HarnessLabel(row.node.Harness.String()))},
		cell{c.value, valueStyle.Render(value)}, p.enter(at && !row.node.Locked, c))
}

func (p *picker) enter(at bool, c columns) cell {
	if !at {
		return cell{}
	}
	return cell{c.enter, p.look.ink4.Render(p.keys[keymap.ActionConfirm].Help().Key)}
}

// matched underlines the part of a title the search found.
func (p *picker) matched(title string, style lipgloss.Style) string {
	query := p.query()
	at := strings.Index(strings.ToLower(title), query)
	if query == "" || at < 0 || at+len(query) > len(title) {
		return style.Render(title)
	}
	return style.Render(title[:at]) + p.look.current.Render(title[at:at+len(query)]) + style.Render(title[at+len(query):])
}

type cell struct {
	column int
	text   string
}

// placed starts a row at its indent, puts cells at their columns after it, and
// shades the cursor's row.
func (p *picker) placed(at bool, start int, left string, cells ...cell) string {
	text := left
	for _, c := range cells {
		if c.text == "" {
			continue
		}
		text += kit.Indent(max(c.column-start-lipgloss.Width(text), 1)) + c.text
	}
	if at {
		text = shaded(p.theme, text, p.width-start)
	}
	return kit.Indent(start) + text
}

// shaded paints one row on the hover surface.
func shaded(t theme.Theme, text string, width int) string {
	panel := kit.NewPanel(t).WithBackground(t.Palette.SurfaceHover)
	panel.SetSize(width, 1)
	panel.Rendered(text)
	return panel.View()
}

// newProjectsLines draws the box. It takes a second row in a narrow window.
func (p *picker) newProjectsLines() []string {
	box, mark, style := "[ ] ", kit.Indent(indent), p.look.ink
	if p.newProjects {
		box = "[✓] "
	}
	if p.cursor == newProjectsRow && !p.searching() {
		mark, style = p.look.amberStrong.Render("› "), p.look.amberStrong
	}
	lines := strings.Split(ansi.Wrap(onboarding.NewProjectsLabel, max(p.width-indent-len("[ ] "), 1), ""), "\n")
	for index, line := range lines {
		if index == 0 {
			lines[index] = mark + style.Render(box+line)
			continue
		}
		lines[index] = kit.Indent(indent+len("[ ] ")) + style.Render(line)
	}
	return lines
}

func (p *picker) importLine() string {
	count := len(p.chosen)
	label := fmt.Sprintf("import %d %s", count, defaults.SessionWord(count))
	if p.cursor != importRow {
		return kit.Indent(indent) + p.look.ink.Render(label)
	}
	line := p.look.amberStrong.Render("› "+label) + kit.Indent(3)
	if count == 0 {
		return line + p.look.ink4.Render("choose at least one")
	}
	return line + p.look.ink4.Render(p.keys[keymap.ActionConfirm].Help().Key)
}
