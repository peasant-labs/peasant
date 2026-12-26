// Package harvestprogress owns the inline harvest Bubble Tea root model.
package harvestprogress

import (
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/tui/ingestprogress"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

const (
	TickInterval           = time.Second / 24
	animationFrameInterval = 300 * time.Millisecond
)

type TickMsg time.Time

// CancelMsg reports operation cancellation without ending presentation lifetime.
type CancelMsg struct{}

// ProgressSource supplies a non-blocking pipeline snapshot to the inline model.
type ProgressReader interface {
	Snapshot() map[ingest.Stage]ingest.StageProgress
}

type Model struct {
	state         ProgressReader
	anim          *animation.Animation
	cancel        context.CancelFunc
	operationErr  func() error
	frame         int
	lastAnimation time.Time
	now           time.Time
	stopped       bool
	canceling     bool
	width, height int
	progress      ingestprogress.Model
	theme         theme.Theme
	detailed      bool
}

// operationErr optionally probes the owning operation's context independently
// of asynchronous CancelMsg delivery. Inline harvest supplies its context.Err.
type Options struct {
	Progress   ProgressReader
	Theme      theme.Theme
	Animation  *animation.Animation
	StartedAt  time.Time
	Cancel     context.CancelFunc
	ContextErr func() error
	// Detailed draws every stage in place of the one bar.
	Detailed bool
}

func New(options Options) Model {
	m := Model{state: options.Progress, anim: options.Animation, cancel: options.Cancel, operationErr: options.ContextErr, now: options.StartedAt, theme: options.Theme, detailed: options.Detailed, progress: ingestprogress.New(ingestprogress.Options{Theme: options.Theme, StartedAt: options.StartedAt})}
	m.observe(options.StartedAt)
	return m
}

func Tick() tea.Cmd                                 { return tea.Tick(TickInterval, func(t time.Time) tea.Msg { return TickMsg(t) }) }
func (m Model) Init() tea.Cmd                       { return Tick() }
func (m Model) AvailableActions() []keymap.ActionID { return []keymap.ActionID{keymap.ActionQuit} }
func (m Model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	if m.stopped {
		return m, nil
	}
	switch msg := message.(type) {
	case tea.KeyPressMsg:
		if action, ok := keymap.Match(keymap.Default(), msg, m); ok && action == keymap.ActionQuit {
			m.beginCancel()
			if m.cancel != nil {
				m.cancel()
			}
			return m, nil
		}
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.progress.SetSize(msg.Width, -1)
	case ingestprogress.FinalMsg:
		m.progress, _ = m.progress.Update(msg)
		m.now = msg.At
		m.stopped = true
		m.canceling = msg.Outcome == ingestprogress.FinalCanceled
		return m, tea.Quit
	case CancelMsg:
		m.beginCancel()
	case TickMsg:
		m.observe(time.Time(msg))
		if m.anim != nil && len(m.anim.Frames) > 0 && (m.lastAnimation.IsZero() || m.now.Sub(m.lastAnimation) >= animationFrameInterval) {
			m.frame = (m.frame + 1) % len(m.anim.Frames)
			m.lastAnimation = m.now
		}
		return m, Tick()
	}
	return m, nil
}

func (m *Model) observe(at time.Time) {
	snapshot := m.state.Snapshot()
	// Check after acquiring the snapshot: a cancellation error published during
	// the read must not invalidate the displayed estimate before we retain it.
	if m.operationErr != nil && m.operationErr() != nil {
		m.beginCancel()
	}
	m.now = at
	m.progress, _ = m.progress.Update(ingestprogress.ObserveMsg{At: at, Snapshot: snapshot, CancelRequested: m.canceling, Lane: ingestprogress.LaneSnapshot(m.state)})
}

func (m *Model) beginCancel() {
	if !m.canceling {
		m.canceling = true
		m.progress, _ = m.progress.Update(ingestprogress.CancelRequestedMsg{At: m.now})
	}
}

// View is empty once the run is over: the report says how it ended, and a
// stopped one says so too. Only the detailed progress of a stopped run stays.
func (m Model) View() tea.View {
	if m.stopped && !(m.canceling && m.detailed) {
		return tea.NewView("")
	}
	return tea.NewView(m.render())
}

// stopHint is the one key a harvest names. q stops it too.
type stopHint struct{}

func (stopHint) AvailableActions() []keymap.ActionID { return []keymap.ActionID{keymap.ActionStop} }

func (m Model) render() string {
	styles := m.theme.Styles()
	var footer []string
	switch {
	case !m.canceling:
		footer = []string{"", keymap.FooterView(m.theme, keymap.Default(), stopHint{})}
	case m.detailed && m.stopped:
		footer = []string{"", styles.Muted.Render("stopped")}
	case m.detailed:
		footer = []string{"", styles.Muted.Render("stopping, once the current work is done")}
	}
	var body []string
	if m.detailed {
		body = append(body, styles.Header.Render("harvest progress"))
		available := -1
		if m.height > 0 {
			available = max(m.height-len(body)-len(footer), 0)
		}
		m.progress.SetSize(m.width, available)
		if child := m.progress.View(); child != "" {
			body = append(body, strings.Split(child, "\n")...)
		}
	} else {
		bar, sentence := m.progress.Summary(max(m.width, 1))
		body = append(body, bar, sentence)
	}
	// A short window gives up the picture first, then the empty row and the
	// bar. The sentence and the key to stop stay.
	if m.anim != nil && len(m.anim.Frames) > 0 {
		frame := m.anim.Frames[m.frame]
		if m.height <= 0 || m.height >= len(frame)+1+len(body)+len(footer) {
			var picture []string
			for _, line := range frame {
				picture = append(picture, styles.Muted.Render(line))
			}
			body = append(append(picture, ""), body...)
		}
	}
	if m.height > 0 && len(body)+len(footer) > m.height && len(footer) > 1 {
		footer = footer[1:]
	}
	if over := len(body) + len(footer) - m.height; m.height > 0 && over > 0 {
		body = body[min(over, len(body)):]
	}
	panel := kit.NewPanel(m.theme)
	// Inline output consumes only its content rows, unlike a full-screen page;
	// leave the user's scrollback above it intact.
	panel.SetSize(m.width, 0)
	for _, line := range append(body, footer...) {
		panel.Rendered(line)
	}
	return panel.View()
}

var _ tea.Model = Model{}
var _ keymap.Availability = Model{}
var _ ProgressReader = (*ingest.ProgressState)(nil)
