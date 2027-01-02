// Package setup is the terminal setup: a first page that sends the person to
// the browser or keeps them here, the three steps the browser shows too, and
// then the first sessions to import. The steps, their words and both saves
// belong to internal/onboarding; this package draws them.
package setup

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/ingestprogress"
	"github.com/peasant-labs/peasant/internal/tui/keymap"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/theme"
)

// Page is the browser's setup, once a server answers for it.
type Page struct {
	URL string
	// Ours is false when a peasant server was already running. Leaving setup
	// stops only a server setup started.
	Ours bool
	// Ended is closed when a server setup started stops by itself, such as
	// after peasant web stop.
	Ended <-chan struct{}
}

// Deps are the boundaries the command supplies.
type Deps struct {
	Theme   theme.Theme
	Context context.Context
	Source  Source
	// Connected reports whether this computer is logged in to peasant online
	// now. The browser's setup or another command can log in meanwhile.
	Connected func() bool
	Login     kickstart.LoginFunc
	// LoginWait is how long a login waits for the browser, in words.
	LoginWait string
	// Browser serves the browser's setup and opens it. It returns once the page
	// can be read. The caller stops the server when the program ends.
	Browser func(ctx context.Context) (Page, error)
	Scan    ScanFunc
	// Import returns the import of the saved choice and where its progress is.
	Import    func(listings []onboarding.SessionListing) (kickstart.IngestFunc, kickstart.ProgressSource)
	Animation *animation.Animation
	Clock     kickstart.Clock
	Tick      kickstart.TickFunc
}

type screen uint8

const (
	screenWelcome screen = iota
	screenBrowser
	screenUse
	screenPrivacy
	screenReview
	screenSessions
	screenPicker
	screenImport
	screenDone
)

// choiceID is one row a person can choose with enter.
type choiceID uint8

const (
	chooseNone choiceID = iota
	chooseBrowser
	chooseTerminal
	chooseLocal
	chooseOnline
	chooseSetting
	chooseContinue
	chooseSave
	chooseSaved
	chooseAll
	chooseSome
	chooseSkip
	chooseScanAgain
	chooseImportAgain
	chooseNext
	chooseFinish
	chooseStay
	chooseLeave
)

// option is one such row.
type option struct {
	id    choiceID
	label string
	// setting is set for chooseSetting, next for chooseNext.
	setting onboarding.Field
	next    onboarding.NextStep
}

func (o option) same(other option) bool {
	if o.id != other.id || o.next != other.next {
		return false
	}
	if o.setting == nil || other.setting == nil {
		return o.setting == other.setting
	}
	return o.setting.Key() == other.setting.Key()
}

// Outcome is what the command does after the program closes.
type Outcome struct {
	// Next is the command the person chose to run, or the empty step.
	Next onboarding.NextStep
	// Result is the import's result, when one ran.
	Result *ftue.IngestResult
}

type (
	browserMsg struct {
		page Page
		err  error
	}
	pageEndedMsg struct{}
	loginURLMsg  struct {
		epoch int
		url   string
	}
	loginDoneMsg struct {
		epoch int
		err   error
	}
	scanDoneMsg struct {
		epoch int
		found Found
		err   error
	}
	choiceMsg struct {
		epoch  int
		choice *choice
		err    error
	}
	// savedMsg ends a save. chosen is set when it saved sessions to import.
	savedMsg struct {
		note   savedNote
		err    error
		chosen []string
	}
	importTickMsg struct {
		epoch int
		at    time.Time
	}
	importDoneMsg struct {
		epoch  int
		result *ftue.IngestResult
		err    error
	}
)

// settling is how long new rows of the sessions page are shown before enter
// chooses one. An enter pressed sooner was meant for what was there before.
const settling = time.Second

// Program is the whole terminal setup.
type Program struct {
	deps Deps
	look look
	keys keymap.Keymap

	width, height int
	screen        screen
	cursor        int
	// moved is set when the person moved the cursor on this screen, or since the
	// scan it shows began.
	moved bool
	// changed is when the rows of the sessions page last became other ones.
	changed time.Time
	// leaving is the question asked before unsaved steps are given up.
	leaving bool
	// kept is the cursor to return to when the person stays.
	kept int
	// problem is what went wrong with the last action on this screen, and
	// notice what it has to say besides.
	problem, notice string

	spinner  kit.Spinner
	spinning bool

	answers *answers
	// use is the answer of the first step, or empty. It writes no
	// configuration, so it is not one of the answers a save takes.
	use    string
	saving bool
	saved  bool
	saves  saves

	page     Page
	starting bool

	connected   bool
	login       bool
	loginEpoch  int
	loginURL    string
	loginCancel context.CancelFunc
	loginErr    error
	// loginStarted is when the running login began.
	loginStarted time.Time
	copied       bool

	scan       onboarding.ScanState
	scanEpoch  int
	scanErr    error
	scanCancel context.CancelFunc
	scanned    *scanReport
	found      Found
	choice     *choice
	opening    bool
	// waited is set when the sessions page was there before the scan had ended.
	waited bool

	// picker is the list, kept with its ticks for as long as listed, the choice
	// it shows, is the one on the page.
	picker *picker
	listed *choice
	split  kit.PreviewSplit

	importing    bool
	importCount  int
	importEpoch  int
	importCancel context.CancelFunc
	stopping     bool
	stopped      bool
	source       kickstart.ProgressSource
	progress     ingestprogress.Model
	frame        int
	frameAt      time.Time
	result       *ftue.IngestResult
	importErr    error

	outcome Outcome
}

var _ tea.Model = (*Program)(nil)

// New builds the program on its first page.
func New(deps Deps) *Program {
	if deps.Context == nil {
		deps.Context = context.Background()
	}
	if deps.Clock == nil {
		deps.Clock = kickstart.ClockFunc(time.Now)
	}
	if deps.Connected == nil {
		deps.Connected = func() bool { return false }
	}
	if deps.Tick == nil {
		deps.Tick = tea.Tick
	}
	return &Program{
		deps: deps, look: newLook(deps.Theme), keys: keymap.Default(),
		spinner: kit.NewSpinner(deps.Theme, ""), connected: deps.Connected(),
		scan: onboarding.ScanIdle,
	}
}

// Outcome is what the command does next. It is read after the program closes.
func (p *Program) Outcome() Outcome { return p.outcome }

func (p *Program) Init() tea.Cmd { return nil }

// busy reports whether something on this computer is still running.
func (p *Program) busy() bool {
	looking := p.opening || p.scan == onboarding.ScanRunning
	return looking || p.starting || p.login || p.saving || p.importing
}

// spin starts the spinner's ticks if they are not running.
func (p *Program) spin() tea.Cmd {
	if p.spinning || !p.busy() {
		return nil
	}
	p.spinning = true
	return p.spinner.Tick()
}

func (p *Program) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	before := p.sessionRows()
	cmd := p.update(msg)
	if !slices.EqualFunc(before, p.sessionRows(), option.same) {
		p.changed = p.deps.Clock.Now()
	}
	return p, tea.Batch(cmd, p.spin())
}

// sessionRows are the rows of the sessions page while it is on screen.
func (p *Program) sessionRows() []option {
	if p.screen != screenSessions {
		return nil
	}
	return p.options()
}

// settled reports whether a person can have read the rows enter chooses from.
func (p *Program) settled() bool {
	return p.screen != screenSessions || p.deps.Clock.Now().Sub(p.changed) >= settling
}

func (p *Program) update(msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		before := p.picker != nil && p.previews()
		p.width, p.height = m.Width, m.Height
		p.sizePicker()
		if p.picker != nil && p.previews() && !before {
			return p.split.Load()
		}
		return nil
	case spinner.TickMsg:
		if !p.busy() {
			p.spinning = false
			return p.forward(msg)
		}
		var cmd tea.Cmd
		p.spinner, cmd = p.spinner.Update(m)
		return tea.Batch(cmd, p.forward(msg))
	case browserMsg:
		p.starting = false
		if m.err != nil {
			p.problem = "couldn't open setup in your browser: " + firstLine(m.err)
			return nil
		}
		p.page = m.page
		p.show(screenBrowser)
		if ended := m.page.Ended; ended != nil {
			return func() tea.Msg { <-ended; return pageEndedMsg{} }
		}
		return nil
	case pageEndedMsg:
		p.page = Page{}
		if p.screen == screenBrowser {
			p.show(screenWelcome)
			p.problem = "peasant was stopped, so the page in your browser no longer answers."
		}
		return nil
	case loginURLMsg:
		if m.epoch == p.loginEpoch && p.login {
			p.loginURL = m.url
		}
		return nil
	case loginDoneMsg:
		return p.loginDone(m)
	case scanDoneMsg:
		var cmd tea.Cmd
		p.keepRow(func() { cmd = p.scanDone(m) })
		return cmd
	case choiceMsg:
		if m.epoch != p.scanEpoch {
			return nil
		}
		p.keepRow(func() {
			p.opening = false
			p.choice, p.scanErr = m.choice, m.err
		})
		return nil
	case savedMsg:
		return p.saveDone(m)
	case importTickMsg:
		if m.epoch != p.importEpoch || !p.importing {
			return nil
		}
		p.observe(m.at)
		return p.importTick()
	case importDoneMsg:
		return p.importDone(m)
	case tea.KeyPressMsg:
		return p.press(m)
	}
	return p.forward(msg)
}

// forward hands a message to the list, through the split when a preview is
// beside it. Without one, nothing is read for a pane nobody sees.
func (p *Program) forward(msg tea.Msg) tea.Cmd {
	if p.picker == nil {
		return nil
	}
	var cmd tea.Cmd
	searching := p.picker.searching()
	if p.besideList() {
		p.split, cmd = p.split.Update(msg)
	} else {
		_, cmd = p.picker.Update(msg)
	}
	if p.picker.searching() == searching {
		return cmd
	}
	// The preview leaves while someone types, and comes back for the row the
	// search ended on.
	p.sizePicker()
	if p.besideList() {
		return tea.Batch(cmd, p.split.Load())
	}
	return cmd
}

// show moves to a screen and forgets what the last one had to say.
func (p *Program) show(next screen) {
	p.screen, p.cursor, p.moved, p.kept, p.problem, p.notice, p.copied = next, 0, false, 0, "", "", false
	// Results that were on their way when a screen opens may still arrive. A
	// person who is waiting for them can skip.
	p.waited = next == screenSessions && p.scan == onboarding.ScanRunning
}

// keepRow runs a change that nobody pressed a key for, such as a scan that
// ended, and leaves the cursor on the row it was on. The sessions page has one
// row while the scan runs, so there the cursor goes to the first row of the
// result unless the person moved it themselves.
func (p *Program) keepRow(change func()) {
	before := p.options()
	change()
	after := p.options()
	if p.screen == screenSessions && !p.moved {
		p.cursor = 0
		return
	}
	if p.cursor < len(before) {
		for i, row := range after {
			if row.same(before[p.cursor]) {
				p.cursor = i
				return
			}
		}
	}
	p.cursor = max(min(p.cursor, len(after)-1), 0)
}

func (p *Program) tooSmall() bool { return p.width < MinWidth || p.height < MinHeight }

// unsaved reports whether leaving now gives up something the person chose.
func (p *Program) unsaved() bool {
	if p.saved || p.answers == nil {
		return false
	}
	return p.use != "" || len(p.answers.given) > 0
}

type actions []keymap.ActionID

func (a actions) AvailableActions() []keymap.ActionID { return a }

func (p *Program) press(press tea.KeyPressMsg) tea.Cmd {
	small := p.tooSmall()
	listed := p.screen == screenPicker && !p.leaving && !small
	if listed && p.saving {
		// The choice is on its way to the file. Only leaving is still open.
		listed = false
	}
	if listed && p.picker.searching() {
		if action, ok := keymap.Match(p.keys, press, actions{keymap.ActionStop}); ok && action == keymap.ActionStop {
			return p.quit()
		}
		return p.forward(press)
	}
	available := actions{keymap.ActionStop, keymap.ActionQuit}
	if !small {
		available = append(available, keymap.ActionBack)
	}
	if p.login && p.loginURL != "" {
		available = append(available, keymap.ActionCopy)
	}
	if !listed && !small {
		available = append(available, keymap.ActionConfirm)
		if !p.login || p.leaving {
			available = append(available, keymap.ActionUp, keymap.ActionDown)
		}
	}
	action, ok := keymap.Match(p.keys, press, available)
	if !ok {
		if !listed {
			return nil
		}
		cmd := p.forward(press)
		if p.picker.start {
			p.picker.start = false
			return tea.Batch(cmd, p.startPicked())
		}
		return cmd
	}
	switch action {
	case keymap.ActionStop:
		return p.stop()
	case keymap.ActionQuit:
		if p.importing || p.saving {
			return nil
		}
		return p.quit()
	case keymap.ActionBack:
		return p.back()
	case keymap.ActionCopy:
		p.copied = true
		return tea.SetClipboard(p.loginURL)
	case keymap.ActionUp:
		p.cursor, p.moved = max(p.cursor-1, 0), true
	case keymap.ActionDown:
		p.cursor, p.moved = min(p.cursor+1, max(len(p.options())-1, 0)), true
	case keymap.ActionConfirm:
		if p.settled() {
			return p.choose()
		}
	}
	return nil
}

// stop is ctrl+c: it stops an import, answers the leaving question, and
// otherwise leaves.
func (p *Program) stop() tea.Cmd {
	if p.importing && !p.stopping {
		p.stopping = true
		p.progress, _ = p.progress.Update(ingestprogress.CancelRequestedMsg{At: p.deps.Clock.Now()})
		p.importCancel()
		return nil
	}
	if p.leaving {
		return p.leave()
	}
	return p.quit()
}

// quit leaves, and asks first when that gives something up.
func (p *Program) quit() tea.Cmd {
	if p.unsaved() && !p.leaving && !p.tooSmall() {
		p.leaving, p.kept, p.cursor = true, p.cursor, 0
		return nil
	}
	return p.leave()
}

func (p *Program) leave() tea.Cmd {
	for _, cancel := range []context.CancelFunc{p.loginCancel, p.scanCancel, p.importCancel} {
		if cancel != nil {
			cancel()
		}
	}
	return tea.Quit
}

func (p *Program) back() tea.Cmd {
	if p.leaving {
		p.leaving, p.cursor = false, p.kept
		return nil
	}
	if p.saving {
		return nil
	}
	switch p.screen {
	case screenUse:
		if p.login {
			p.stopLogin()
			return nil
		}
		p.show(screenWelcome)
		if p.page.URL != "" {
			p.show(screenBrowser)
		}
	case screenPrivacy:
		p.show(screenUse)
	case screenReview:
		p.show(screenPrivacy)
	case screenSessions:
		p.show(screenReview)
	case screenPicker:
		if p.picker.filtered() {
			p.picker.clearFilters()
			if p.previews() {
				return p.split.Load()
			}
			return nil
		}
		p.show(screenSessions)
	}
	return nil
}

// options are the rows of the screen now shown.
func (p *Program) options() []option {
	if p.leaving {
		return []option{{id: chooseStay, label: "stay here"}, {id: chooseLeave, label: "leave"}}
	}
	switch p.screen {
	case screenWelcome:
		if p.starting {
			return nil
		}
		return []option{
			{id: chooseBrowser, label: "set up in your browser"},
			{id: chooseTerminal, label: "set up here in the terminal"},
		}
	case screenBrowser:
		return []option{{id: chooseTerminal, label: "set up here instead"}}
	case screenUse:
		var rows []option
		field, ok := p.answers.model.Field(onboarding.FieldVillage)
		if !ok {
			return nil
		}
		for _, choice := range field.Options() {
			id := chooseLocal
			if choice.Value == onboarding.SetupActionOnline {
				id = chooseOnline
			}
			rows = append(rows, option{id: id, label: choice.Label})
		}
		return rows
	case screenPrivacy:
		var rows []option
		for _, field := range p.answers.fields(onboarding.FlowImportPrivacy) {
			if now, err := p.answers.setting(field); err == nil && now.changeable() {
				rows = append(rows, option{id: chooseSetting, label: field.Label(), setting: field})
			}
		}
		return append(rows, option{id: chooseContinue, label: "continue"})
	case screenReview:
		return []option{{id: chooseSave, label: "save"}}
	case screenSessions:
		return p.sessionOptions()
	case screenDone:
		return p.doneOptions()
	}
	return nil
}

func (p *Program) choose() tea.Cmd {
	rows := p.options()
	if p.cursor >= len(rows) {
		return nil
	}
	row := rows[p.cursor]
	switch row.id {
	case chooseLeave:
		return p.leave()
	case chooseStay:
		p.leaving, p.cursor = false, p.kept
		return nil
	}
	if p.saving || p.login {
		return nil
	}
	p.problem = ""
	switch row.id {
	case chooseBrowser:
		p.starting = true
		ctx, open := p.deps.Context, p.deps.Browser
		return func() tea.Msg {
			page, err := open(ctx)
			return browserMsg{page: page, err: err}
		}
	case chooseTerminal:
		return p.begin()
	case chooseLocal:
		p.answerUse(onboarding.SetupActionLocal)
	case chooseOnline:
		p.readLogin()
		if !p.connected {
			return p.startLogin()
		}
		p.answerUse(onboarding.SetupActionOnline)
	case chooseSetting:
		p.saved = false
		if err := p.answers.change(row.setting.Key()); err != nil {
			p.problem = firstLine(err)
		}
	case chooseContinue:
		p.show(screenReview)
	case chooseSave:
		return p.save()
	case chooseSaved:
		return p.saveChoice(p.choice.chosen(), nil)
	case chooseAll:
		rows, _ := p.choice.offered()
		return p.saveChoice(unlocked(rows), nil)
	case chooseSome:
		return p.openPicker()
	case chooseSkip:
		p.importCount = 0
		p.show(screenDone)
	case chooseScanAgain:
		p.cursor, p.moved, p.waited = 0, false, true
		return p.startScan()
	case chooseImportAgain:
		return p.startImport(p.importCount)
	case chooseNext:
		p.outcome.Next = row.next
		return p.leave()
	case chooseFinish:
		return p.leave()
	}
	return nil
}

// begin opens the first step. The scan starts now, so its result is usually
// there when the steps are saved.
func (p *Program) begin() tea.Cmd {
	if p.answers == nil {
		opened, err := openAnswers(p.deps.Source)
		if err != nil {
			p.problem = firstLine(err)
			return nil
		}
		p.answers = opened
	}
	p.readLogin()
	p.show(screenUse)
	if p.scan == onboarding.ScanIdle {
		return p.startScan()
	}
	return nil
}

// readLogin asks again whether this computer is logged in.
func (p *Program) readLogin() {
	p.connected = p.deps.Connected()
	p.answers.connected = p.connected
}

func (p *Program) answerUse(token string) {
	p.use = token
	p.show(screenPrivacy)
}

func (p *Program) startLogin() tea.Cmd {
	ctx, cancel := context.WithCancel(p.deps.Context)
	p.loginEpoch++
	p.loginStarted = p.deps.Clock.Now()
	p.login, p.loginURL, p.loginErr, p.loginCancel, p.copied = true, "", nil, cancel, false
	epoch, login := p.loginEpoch, p.deps.Login
	urls := make(chan string, 1)
	return tea.Batch(
		func() tea.Msg {
			defer close(urls)
			_, err := login(ctx, func(url string) {
				select {
				case urls <- url:
				default:
				}
			})
			return loginDoneMsg{epoch: epoch, err: err}
		},
		func() tea.Msg { return loginURLMsg{epoch: epoch, url: <-urls} },
	)
}

func (p *Program) stopLogin() {
	p.loginEpoch++
	p.login, p.loginURL = false, ""
	p.loginCancel()
}

func (p *Program) loginDone(m loginDoneMsg) tea.Cmd {
	if m.epoch != p.loginEpoch || !p.login {
		return nil
	}
	p.login, p.loginURL = false, ""
	p.loginCancel()
	p.readLogin()
	if m.err != nil && !p.connected {
		p.loginErr = m.err
		return nil
	}
	p.connected, p.answers.connected = true, true
	p.answerUse(onboarding.SetupActionOnline)
	return nil
}

// saves runs one save at a time, off the screen's goroutine.
type saves struct {
	mu     sync.Mutex
	closed bool
	// done is set once a save wrote the settings.
	done bool
}

func (s *saves) run(save func() (savedNote, error)) (savedNote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errClosed
	}
	note, err := save()
	s.done = s.done || err == nil
	return note, err
}

var errClosed = errors.New("setup is closed, so nothing was saved")

// Close waits for a save that is running and starts no other. It reports
// whether this setup saved any settings. Call it when the program has ended.
func (p *Program) Close() bool {
	p.saves.mu.Lock()
	defer p.saves.mu.Unlock()
	p.saves.closed = true
	return p.saves.done
}

func (p *Program) save() tea.Cmd {
	p.saving = true
	// The context is taken now: what a scan finds later must not change what the
	// review showed.
	ctx, answers, shown := p.deps.Context, p.answers, p.answers.context()
	return func() tea.Msg {
		note, err := p.saves.run(func() (savedNote, error) { return answers.save(ctx, shown) })
		return savedMsg{note: note, err: err}
	}
}

func (p *Program) saveChoice(ids []string, newProjects *bool) tea.Cmd {
	if len(ids) == 0 || p.saving {
		return nil
	}
	p.saving = true
	ctx, choice := p.deps.Context, p.choice
	return func() tea.Msg {
		note, err := p.saves.run(func() (savedNote, error) { return choice.save(ctx, ids, newProjects) })
		return savedMsg{note: note, err: err, chosen: ids}
	}
}

func (p *Program) saveDone(m savedMsg) tea.Cmd {
	p.saving = false
	if m.err == nil {
		p.leaving = false
	}
	if m.err != nil {
		p.problem = saveProblem(m.err)
		return nil
	}
	if m.chosen != nil {
		return p.startImport(len(m.chosen))
	}
	// Read the file back, so going back shows what was saved and saving again
	// compares with it.
	opened, err := openAnswers(p.deps.Source)
	if err != nil {
		p.problem = firstLine(err)
		return nil
	}
	opened.connected, opened.scan, opened.claude = p.connected, p.answers.scan, p.answers.claude
	p.answers, p.saved, p.choice = opened, true, nil
	p.show(screenSessions)
	p.notice = string(m.note)
	return p.layOut()
}

// scanReport is what a running scan says it is doing. The scan writes it and
// the screen reads it.
type scanReport struct {
	mu          sync.Mutex
	done, total int
}

var _ discovery.ScanProgress = (*scanReport)(nil)

func (r *scanReport) SetPhase(string) { r.SetProgress(0, 0) }

func (r *scanReport) SetProgress(done, total int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.done, r.total = done, total
}

func (r *scanReport) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done, r.total
}

func (p *Program) startScan() tea.Cmd {
	if p.scanCancel != nil {
		p.scanCancel()
	}
	ctx, cancel := context.WithCancel(p.deps.Context)
	p.scanEpoch++
	p.scan, p.scanErr, p.scanCancel, p.scanned, p.choice = onboarding.ScanRunning, nil, cancel, &scanReport{}, nil
	epoch, scan, report := p.scanEpoch, p.deps.Scan, p.scanned
	return func() tea.Msg {
		found, err := scan(ctx, report)
		return scanDoneMsg{epoch: epoch, found: found, err: err}
	}
}

func (p *Program) scanDone(m scanDoneMsg) tea.Cmd {
	if m.epoch != p.scanEpoch {
		return nil
	}
	p.scan, p.scanErr, p.found = onboarding.ScanDone, m.err, m.found
	if m.err != nil {
		p.scan = onboarding.ScanError
	}
	if p.answers != nil {
		p.answers.scan = p.scan
		p.answers.claude = false
		for _, listing := range m.found.Listings {
			if defaults.Harness(listing.Harness) == defaults.HarnessClaudeCode {
				p.answers.claude = true
			}
		}
	}
	return p.layOut()
}

// layOut reads the saved choice over a finished scan, once both are there.
func (p *Program) layOut() tea.Cmd {
	laidOut := p.choice != nil || p.opening
	if laidOut || p.screen != screenSessions || p.scan != onboarding.ScanDone {
		return nil
	}
	p.opening = true
	ctx, source, found, epoch := p.deps.Context, p.deps.Source, p.found, p.scanEpoch
	return func() tea.Msg {
		opened, err := openChoice(ctx, source, found)
		return choiceMsg{epoch: epoch, choice: opened, err: err}
	}
}

func unlocked(nodes []onboarding.Node) []string {
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

func (p *Program) openPicker() tea.Cmd {
	if p.picker == nil || p.listed != p.choice {
		p.picker, p.listed = newPicker(p.deps.Theme, p.choice.forest), p.choice
		p.picker.newProjects = p.choice.loaded.Daemon.ImportsNewProjects()
		var bodies kit.BodySource
		if p.found.Preview != nil {
			bodies = p.found.Preview(p.choice)
		}
		p.split = kit.NewPreviewSplitWithBodies(p.deps.Theme, p.picker, bodies).WithGap(1)
	}
	p.show(screenPicker)
	p.sizePicker()
	focus := p.split.Focus()
	if !p.previews() {
		return focus
	}
	return tea.Batch(focus, p.split.Load())
}

func (p *Program) startPicked() tea.Cmd {
	p.problem = ""
	newProjects := p.picker.newProjects
	return p.saveChoice(p.picker.ids(), &newProjects)
}

func (p *Program) startImport(count int) tea.Cmd {
	run, source := p.deps.Import(p.found.Listings)
	ctx, cancel := context.WithCancel(p.deps.Context)
	p.importEpoch++
	p.importing, p.importCount, p.importCancel, p.source = true, count, cancel, source
	p.stopping, p.stopped, p.result, p.importErr, p.frame = false, false, nil, nil, 0
	p.outcome.Result = nil
	now := p.deps.Clock.Now()
	p.frameAt = now
	p.progress = ingestprogress.New(ingestprogress.Options{Theme: p.deps.Theme, StartedAt: now})
	p.show(screenImport)
	epoch := p.importEpoch
	return tea.Batch(func() tea.Msg {
		result, err := run(ctx)
		return importDoneMsg{epoch: epoch, result: result, err: err}
	}, p.importTick())
}

const importPoll = time.Second / 12

func (p *Program) importTick() tea.Cmd {
	epoch := p.importEpoch
	return p.deps.Tick(importPoll, func(at time.Time) tea.Msg { return importTickMsg{epoch: epoch, at: at} })
}

func (p *Program) observe(at time.Time) {
	if p.source == nil {
		return
	}
	message := ingestprogress.ObserveMsg{At: at, Snapshot: p.source.Snapshot(), CancelRequested: p.stopping}
	if waiting, ok := p.source.(interface{ Waiting() string }); ok {
		message.Waiting = waiting.Waiting()
	}
	p.progress, _ = p.progress.Update(message)
	if frames := p.deps.Animation; frames != nil && len(frames.Frames) > 0 && at.Sub(p.frameAt) >= frames.Interval {
		p.frame, p.frameAt = (p.frame+1)%len(frames.Frames), at
	}
}

func (p *Program) importDone(m importDoneMsg) tea.Cmd {
	if m.epoch != p.importEpoch {
		return nil
	}
	p.importing = false
	p.importCancel()
	// A stopped import can fail in its own words, so any error after a stop is
	// the stop, and nothing is reported. Without one, every session was in when
	// the stop landed.
	p.stopped = p.stopping && m.err != nil
	p.result = m.result
	if !p.stopped {
		p.importErr, p.outcome.Result = m.err, m.result
		if m.err == nil && m.result != nil && m.result.DiskFull {
			p.importErr = errors.New(ingest.DiskFullReason)
		}
	}
	p.show(screenDone)
	return nil
}
