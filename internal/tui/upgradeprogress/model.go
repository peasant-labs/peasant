// Package upgradeprogress owns the data-only terminal progress view for the
// explicit store upgrade.
//
// The store's Upgrade reports one UpgradeEvent per step moment. This package
// turns those events into the three answers the screen owes a person: that an
// upgrade is running (the header), what remains (the numbered steps), and how
// much is done (a count where the step reports one, or elapsed time and the
// bytes written where it cannot). It renders no fraction for a step the store
// cannot count.
//
// Every terminal row is composed from the layout primitives in
// internal/tui/kit: Panel owns the fitted block, and FitCell owns the columns
// of a step line.
package upgradeprogress

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/mdrender"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// Outcome is how a finished upgrade ended. The set is closed.
type Outcome uint8

const (
	// OutcomeDone means every planned step committed.
	OutcomeDone Outcome = iota + 1
	// OutcomeStoppedByUser means the context was cancelled.
	OutcomeStoppedByUser
	// OutcomeRefusedLowDisk means the upgrade refused before its first step
	// because the filesystem reported too little free space.
	OutcomeRefusedLowDisk
	// OutcomeRefusedConsent means the migration consent was declined.
	OutcomeRefusedConsent
	// OutcomeFailedStep means the command failed.
	OutcomeFailedStep
)

// AllOutcomes is the closed outcome set, in declaration order.
var AllOutcomes = []Outcome{OutcomeDone, OutcomeStoppedByUser, OutcomeRefusedLowDisk, OutcomeRefusedConsent, OutcomeFailedStep}

// String returns the reader-facing lowercase name of an outcome.
func (o Outcome) String() string {
	switch o {
	case OutcomeDone:
		return "done"
	case OutcomeStoppedByUser:
		return "stopped by user"
	case OutcomeRefusedLowDisk:
		return "refused for low disk"
	case OutcomeRefusedConsent:
		return "refused consent"
	case OutcomeFailedStep:
		return "failed step"
	default:
		return "unknown"
	}
}

// outcomesByName is the closed set indexed by its reader-facing names. It is
// built once from AllOutcomes so a name and its typed outcome cannot drift
// apart, and validation is a typed map lookup rather than a comparison
// against a rendered string.
var outcomesByName = func() map[string]Outcome {
	names := make(map[string]Outcome, len(AllOutcomes))
	for _, outcome := range AllOutcomes {
		names[outcome.String()] = outcome
	}
	return names
}()

// NewOutcome validates a raw outcome at an input boundary.
func NewOutcome(raw string) (Outcome, error) {
	if outcome, ok := outcomesByName[raw]; ok {
		return outcome, nil
	}
	return 0, fmt.Errorf("upgradeprogress.NewOutcome: value %q is outside the closed outcome set; use \"done\", \"stopped by user\", \"refused for low disk\", \"refused consent\", or \"failed step\"", raw)
}

// Options configures a Model. The plan is what the store is about to do; the
// events fill it in.
type Options struct {
	Theme theme.Theme
	Plan  store.UpgradePlan
	// LogPath is where the upgrade writes its log, as a person reads it. Empty
	// means there is none.
	LogPath string
}

// EventMsg carries one store upgrade event.
type EventMsg struct{ Event store.UpgradeEvent }

// FinalMsg carries what the upgrade did and how it ended.
type FinalMsg struct {
	Report  store.UpgradeReport
	Outcome Outcome
	Err     error
}

// estimateEpoch is the fixed time origin the estestimator samples use. The
// event's elapsed duration is the only time coordinate, so the estimate is a
// pure function of the events and a capture renders it deterministically.
var estimateEpoch = time.Unix(0, 0)

// stepState is what the model retains for one planned step.
type stepState struct {
	started, finished bool
	last              store.UpgradeEvent
	estimator         kit.Estimator
	estimate          time.Duration
	hasEstimate       bool
}

// Model is the upgrade progress child. It holds the plan, the latest event of
// each step, and the final report; it renders no stored state.
type Model struct {
	theme            theme.Theme
	plan             store.UpgradePlan
	logPath          string
	steps            map[int]*stepState
	width, height    int
	final            bool
	outcome          Outcome
	report           store.UpgradeReport
	err              error
	spinner          kit.Spinner
	spinnerRequested bool
}

// New builds a Model for one plan. Elapsed time comes from the events, so the
// model reads no clock and a capture is deterministic.
func New(options Options) Model {
	return Model{
		theme:   options.Theme,
		plan:    options.Plan,
		logPath: options.LogPath,
		steps:   map[int]*stepState{},
		spinner: kit.NewSpinner(options.Theme, ""),
	}
}

// SetSize sets the terminal region the surface draws into.
func (m *Model) SetSize(width, height int) {
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	m.width, m.height = width, height
}

var _ kit.Sizeable = (*Model)(nil)

// Init starts no animation: the spinner ticks only while a step is running.
func (m Model) Init() tea.Cmd { return nil }

// Update applies one event, the final report, a resize, or a spinner frame.
func (m Model) Update(message tea.Msg) (Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil
	case EventMsg:
		return m.applyEvent(msg.Event)
	case FinalMsg:
		m.applyFinal(msg)
		return m, nil
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		if !m.running() {
			// A finished step must not keep the renderer awake.
			m.spinnerRequested = false
			return m, nil
		}
		return m, cmd
	default:
		return m, nil
	}
}

func (m Model) applyEvent(event store.UpgradeEvent) (Model, tea.Cmd) {
	if event.Index < 1 || event.Index > len(m.plan.Steps) {
		return m, nil
	}
	state := m.steps[event.Index]
	if state == nil {
		state = &stepState{estimator: kit.NewEstimator(kit.EstimateWindow)}
		m.steps[event.Index] = state
	}
	state.last = event
	switch event.Kind {
	case store.UpgradeEventStepStarted:
		state.started = true
	case store.UpgradeEventStepFinished:
		state.finished = true
	}
	if event.Step.Counts != store.UpgradeUnitNone && event.Kind == store.UpgradeEventStepProgress {
		// The elapsed duration is the time coordinate: the model reads no
		// clock, so a capture with the same events renders the same estimate.
		done, total := int(event.Done), int(event.Of)
		if estimate, ok := state.estimator.Estimate(estimateEpoch.Add(event.Elapsed), done, total); ok && !state.finished && done < total {
			state.estimate, state.hasEstimate = estimate, true
		}
	}
	if !m.running() {
		m.spinnerRequested = false
		return m, nil
	}
	if !m.spinnerRequested {
		m.spinnerRequested = true
		return m, m.spinner.Tick()
	}
	return m, nil
}

func (m *Model) applyFinal(msg FinalMsg) {
	m.final = true
	m.outcome = msg.Outcome
	m.report = msg.Report
	m.err = msg.Err
	m.spinnerRequested = false
}

// running reports whether a step has started and not finished, which is when
// the spinner turns.
func (m Model) running() bool { return !m.final && m.stoppedStep() != 0 }

// stoppedStep is the step that was running when a stop or failure ended the
// upgrade. It is the last started step without a finished event.
func (m Model) stoppedStep() int {
	for index := 1; index <= len(m.plan.Steps); index++ {
		state := m.steps[index]
		if state != nil && state.started && !state.finished {
			return index
		}
	}
	return 0
}

// activeStep is the step the view focuses: a started, unfinished step; else
// the step that stopped the upgrade; else the next pending step; else the
// last planned step.
func (m Model) activeStep() int {
	if index := m.stoppedStep(); index != 0 {
		return index
	}
	for index := 1; index <= len(m.plan.Steps); index++ {
		if state := m.steps[index]; state == nil || !state.finished {
			return index
		}
	}
	if len(m.plan.Steps) == 0 {
		return 0
	}
	return len(m.plan.Steps)
}

// totalElapsed sums the finished steps' durations and the running step's
// elapsed time. A capture supplies both through events.
func (m Model) totalElapsed() time.Duration {
	var total time.Duration
	for _, state := range m.steps {
		if state.started && state.last.Elapsed > 0 {
			total += state.last.Elapsed
		}
	}
	return total
}

// View renders the header, the numbered steps, and what to know at the end. It
// occupies only its content rows; the caller owns the surrounding terminal.
func (m Model) View() string {
	styles := m.theme.Styles()
	lines := m.headerLines()
	lines = append(lines, "")
	footer := m.footerLines()
	if len(footer) > 0 {
		footer = append([]string{""}, footer...)
	}
	if log := m.logLines(); len(log) > 0 {
		footer = append(append(footer, ""), log...)
	}
	all, active := m.stepRows()
	reserved := len(lines) + len(footer)
	if m.height > 0 && len(all)+reserved > m.height {
		// Reserve the row the hidden-steps line needs before selecting rows,
		// so a windowed plan never drops that line for lack of space.
		reserved++
	}
	rows, hidden := m.windowRows(all, active, reserved)
	if hidden > 0 {
		lines = append(lines, styles.Muted.Render(fmt.Sprintf("  … %s before these", countSteps(hidden))))
	}
	lines = append(lines, rows...)
	lines = append(lines, footer...)
	panel := kit.NewPanel(m.theme)
	panel.SetSize(m.width, 0)
	for _, line := range lines {
		panel.Rendered(line)
	}
	return panel.View()
}

// headerLines names the upgrade, where it is, and that it is safe to stop.
func (m Model) headerLines() []string {
	styles := m.theme.Styles()
	total := displayDuration(m.totalElapsed())
	if m.final {
		title := map[Outcome]string{
			OutcomeDone:           "upgraded your local store",
			OutcomeStoppedByUser:  "the upgrade stopped",
			OutcomeRefusedLowDisk: "the upgrade did not start",
			OutcomeRefusedConsent: "the upgrade did not start",
			OutcomeFailedStep:     "the upgrade failed",
		}[m.outcome]
		if m.outcome == OutcomeDone {
			return []string{styles.Success.Render("✓ ") + styles.Header.Render(title) +
				styles.Muted.Render(fmt.Sprintf(" · %s in %s", countSteps(len(m.report.Steps)), total))}
		}
		header := styles.Danger.Render("✗ ") + styles.Header.Render(title)
		if index := m.stoppedStep(); index != 0 {
			header += styles.Muted.Render(fmt.Sprintf(" · step %d of %d · %s", index, len(m.plan.Steps), total))
		}
		return []string{header}
	}
	header := styles.Header.Render("upgrading your local store")
	if len(m.plan.Steps) > 0 {
		header += styles.Muted.Render(" · ") + styles.Base.Render(fmt.Sprintf("step %d of %d", m.activeStep(), len(m.plan.Steps))) +
			styles.Muted.Render(" · ") + styles.Base.Render(total)
	}
	return []string{header, styles.Muted.Render("ctrl+c stops safely. finished steps are kept.")}
}

// rowRange is the rows one step occupies.
type rowRange struct{ start, end int }

// stepRows renders one numbered line per planned step, and a second line under
// a running step that has more to tell. It also returns the active step's rows.
func (m Model) stepRows() ([]string, rowRange) {
	if len(m.plan.Steps) == 0 {
		return []string{m.theme.Styles().Muted.Render("  no steps to run")}, rowRange{0, 1}
	}
	rows := make([]string, 0, len(m.plan.Steps))
	active, focus := m.activeStep(), rowRange{0, 1}
	for index := 1; index <= len(m.plan.Steps); index++ {
		start := len(rows)
		rows = append(rows, m.stepLine(index))
		if detail := m.runningDetail(index); detail != "" {
			rows = append(rows, m.theme.Styles().Muted.Render(kit.FitCell("", m.titleColumn())+detail))
		}
		if index == active {
			focus = rowRange{start, len(rows)}
		}
	}
	return rows, focus
}

// stepValueWidth holds the longest value a step line ends with: a pair of
// grouped seven-digit counts.
const stepValueWidth = len("1,000,000 / 1,000,000")

// numberWidth is the width of the last step's number.
func (m Model) numberWidth() int { return len(strconv.Itoa(len(m.plan.Steps))) }

// titleColumn is where a step's title starts: icon, space, "N.", two spaces.
func (m Model) titleColumn() int { return m.numberWidth() + 5 }

// titleWidth is one title column for the whole plan, so the values line up
// close to the titles on a wide terminal.
func (m Model) titleWidth() int {
	width := 0
	for _, step := range m.plan.Steps {
		width = max(width, lipgloss.Width(step.Title))
	}
	if m.width > 0 {
		width = min(width, m.width-m.titleColumn()-2-stepValueWidth)
	}
	return max(width, 12)
}

func (m Model) stepLine(index int) string {
	styles := m.theme.Styles()
	step, state := m.plan.Steps[index-1], m.steps[index]
	icon, title, value := " ", styles.Muted, ""
	switch {
	case state == nil || !state.started:
		if step.Cost.Long() {
			value = "slower"
		}
	case state.finished:
		icon, title, value = "✓", styles.Success, displayDuration(state.last.Elapsed)
	case m.final:
		icon, title, value = "✗", styles.Danger, displayDuration(state.last.Elapsed)
	default:
		icon, title, value = ansi.Strip(m.spinner.CurrentFrame()), styles.Accent, displayDuration(state.last.Elapsed)
		if step.Counts != store.UpgradeUnitNone && state.last.Of > 0 {
			value = groupDigits(state.last.Done) + " / " + groupDigits(state.last.Of)
		}
	}
	return title.Render(kit.FitCell(icon, 2)) +
		styles.Muted.Render(fmt.Sprintf("%*d.  ", m.numberWidth(), index)) +
		title.Render(kit.FitCell(step.Title, m.titleWidth())) +
		styles.Muted.Render(fmt.Sprintf("  %*s", stepValueWidth, value))
}

// runningDetail is what a running step knows beyond its own line: the time so
// far and the time left where the step counts, and how much was written where
// it cannot.
func (m Model) runningDetail(index int) string {
	step, state := m.plan.Steps[index-1], m.steps[index]
	if state == nil || !state.started || state.finished || m.final {
		return ""
	}
	if step.Counts != store.UpgradeUnitNone && state.last.Of > 0 {
		detail := step.Counts.String() + " · " + displayDuration(state.last.Elapsed) + " so far"
		if state.hasEstimate {
			detail += " · about " + displayDuration(state.estimate) + " left"
		}
		return detail
	}
	if step.Cost.Long() && step.Counts == store.UpgradeUnitNone {
		return formatBytes(state.last.WALBytes) + " written so far. this step cannot say how much is left."
	}
	return ""
}

// footerLines says what an upgrade that did not finish left behind.
func (m Model) footerLines() []string {
	styles := m.theme.Styles()
	if !m.final {
		if len(m.plan.Steps) == 0 {
			return []string{styles.Muted.Render("the store is already current")}
		}
		return nil
	}
	const unchanged = "nothing was changed."
	finished := len(m.report.Steps)
	kept := unchanged
	switch {
	case finished == 1:
		kept = "1 step finished and is kept."
	case finished > 1:
		kept = countSteps(finished) + " finished and are kept."
	}
	if m.err != nil && len(m.plan.Steps) > 0 && finished == len(m.plan.Steps) {
		// The command returns the full error too. Bound the inline block
		// so an arbitrarily long error cannot consume the terminal.
		panel := kit.NewPanel(m.theme)
		panel.SetSize(m.width, 0)
		message := strings.Join(strings.Fields(mdrender.Sanitize(m.err.Error())), " ")
		panel.Wrapped(styles.Danger, "then the command failed: "+message)
		errorLines := strings.Split(panel.View(), "\n")
		if len(errorLines) > 4 {
			errorLines = append(errorLines[:3], styles.Muted.Render("… see the full error below"))
		}
		return append([]string{styles.Base.Render(fmt.Sprintf(
			"%s the store is at schema %d.", kept, m.report.To))}, errorLines...)
	}
	if m.stoppedStep() != 0 {
		kept = "the running step was undone. " + kept
	}
	switch m.outcome {
	case OutcomeStoppedByUser:
		return []string{styles.Base.Render("you stopped it. " + kept)}
	case OutcomeRefusedLowDisk:
		return []string{styles.Base.Render("there is not enough free disk space. " + unchanged)}
	case OutcomeRefusedConsent:
		return []string{styles.Base.Render("you said no. " + unchanged)}
	case OutcomeFailedStep:
		return []string{styles.Base.Render(kept)}
	default:
		return nil
	}
}

// logLines says where the log is. A path wider than the terminal goes on in the
// next row, so all of it can be copied.
func (m Model) logLines() []string {
	if m.logPath == "" {
		return nil
	}
	const label = "log  "
	styles, indent := m.theme.Styles(), kit.FitCell("", 2)
	path := m.logPath
	if m.width > 0 {
		path = ansi.Hardwrap(path, max(m.width-len(indent)-len(label), 1), false)
	}
	rows := strings.Split(path, "\n")
	lines := []string{indent + styles.Muted.Render(label) + styles.Base.Render(rows[0])}
	for _, row := range rows[1:] {
		lines = append(lines, indent+kit.FitCell("", len(label))+styles.Base.Render(row))
	}
	return lines
}

// windowRows keeps every row when they fit in the rows the header and footer
// leave. Otherwise it keeps the active step's pair first, then the rows after
// it (what remains), then rows before it as space allows. The returned hidden
// count is how many rows before the active step were dropped.
func (m Model) windowRows(rows []string, active rowRange, reserved int) ([]string, int) {
	if m.height <= 0 || len(rows)+reserved <= m.height {
		return rows, 0
	}
	available := m.height - reserved
	if available <= 0 {
		return nil, len(rows)
	}
	start, end := active.start, active.end
	keep := make([]bool, len(rows))
	used := 0
	selectRow := func(i int) {
		if i < 0 ||
			i >= len(rows) ||
			keep[i] ||
			used >= available {
			return
		}
		keep[i] = true
		used++
	}
	for i := start; i < end; i++ {
		selectRow(i)
	}
	for i := start; i < len(rows); i++ {
		selectRow(i)
	}
	for i := start - 1; i >= 0; i-- {
		selectRow(i)
	}
	window := make([]string, 0, used)
	for i := range rows {
		if keep[i] {
			window = append(window, rows[i])
		}
	}
	hidden := 0
	for i := 0; i < start; i++ {
		if !keep[i] {
			hidden++
		}
	}
	return window, hidden
}

// displayDuration renders whole seconds with a space between the units, as in
// "5m 12s".
func displayDuration(d time.Duration) string {
	text := max(d, 0).Round(time.Second).String()
	return strings.TrimSpace(strings.NewReplacer("h", "h ", "m", "m ").Replace(text))
}

// groupDigits renders a count with thousands separators.
func groupDigits(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func countSteps(n int) string {
	if n == 1 {
		return "1 step"
	}
	return strconv.Itoa(n) + " steps"
}

// formatBytes renders a byte count in human units.
func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	value := float64(bytes)
	for _, suffix := range []string{"KiB", "MiB", "GiB", "TiB"} {
		value /= unit
		if value < unit || suffix == "TiB" {
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
	}
	return fmt.Sprintf("%d B", bytes)
}
