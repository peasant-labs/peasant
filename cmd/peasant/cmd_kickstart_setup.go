package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/browser"
	"github.com/peasant-labs/peasant/internal/claudesettings"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/peasant/internal/tui/kit"
	"github.com/peasant-labs/peasant/internal/tui/setup"
	"github.com/peasant-labs/peasant/internal/tui/theme"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
)

// kickstartSetupDeps are the boundaries of the terminal setup outside this
// process: the terminal, the browser, and the command run afterwards.
type kickstartSetupDeps struct {
	runModel    func(tea.Model) error
	openBrowser func(url string) error
	runNext     func(cmd *cobra.Command, args []string) error
	// clock is the time of day, or nil for this computer's.
	clock kickstart.Clock
}

// runKickstartSetup is what `peasant kickstart` does: it opens the terminal
// setup, and then runs the command the person chose on its last page.
func runKickstartSetup(cmd *cobra.Command, configPath string, port int) error {
	if err := requireTerminal("kickstart"); err != nil {
		return err
	}
	return runKickstartSetupWith(cmd, configPath, port, kickstartSetupDeps{
		runModel: func(model tea.Model) error {
			_, err := runProgram(cmd.Context(), model, tea.WithFPS(progressProgramFPS))
			return err
		},
		openBrowser: browser.Open,
		runNext:     runPeasant,
	})
}

func runKickstartSetupWith(cmd *cobra.Command, configPath string, port int, deps kickstartSetupDeps) error {
	loaded, err := loadConfig(configPath)
	if err != nil {
		return settingsError("", configPath, err)
	}
	// The setup has the whole window. Anything else written to the terminal
	// would tear the page, so it is kept until setup closes.
	held := &heldOutput{to: cmd.ErrOrStderr()}
	cmd.SetErr(held)
	defer held.release()
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	previews := &setupPreviews{cmd: cmd, configPath: configPath}
	defer previews.close()
	server := &setupServer{cmd: cmd, configPath: configPath, port: port, openBrowser: deps.openBrowser}
	defer func() { cancel(); server.stop() }()

	setupDeps := setup.Deps{
		Context: ctx, Source: kickstartSetupSource(cmd, configPath),
		Connected: func() bool { return villageAlreadyConnected(configDirOverride(cmd)) },
		Login:     kickstartLoginFunc(cmd, configPath), LoginWait: auth.LoginWaitWords(),
		Browser: server.open, Clock: deps.clock,
		Scan: func(ctx context.Context, progress discovery.ScanProgress) (setup.Found, error) {
			dbPath := string(defaults.ResolveDBFilePathWith(dataDirOverride(cmd)))
			inventory, listings, subagents, err := discoverSessions(ctx, configPath, dbPath, progress)
			if err != nil {
				return setup.Found{}, err
			}
			return setup.Found{
				Inventory: inventory, Listings: listings, Subagents: subagents,
				Preview: func(contexts kickstart.ListingPreviewContextSource) kit.BodySource {
					return previews.source(listings, inventory, contexts)
				},
			}, nil
		},
		Import: func(listings []onboarding.SessionListing) (kickstart.IngestFunc, kickstart.ProgressSource) {
			return kickstartLocalIngest(cmd, configPath, listings)
		},
		Animation: animation.IngestAnimation(),
	}
	var program *setup.Program
	model := themedModel(loaded, terminalAnswers(), func(th theme.Theme) tea.Model {
		previews.theme, setupDeps.Theme = th, th
		program = setup.New(setupDeps)
		return program
	})

	restore := muteDefaultLoggers()
	err = deps.runModel(model)
	cancel()
	server.stop()
	previews.close()
	restore()
	held.release()
	saved := program != nil && program.Close()
	if ask.Interrupted(err) {
		return stopped(cmd.ErrOrStderr(), err, settingsHold(saved))
	}
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if program == nil {
		// Stopped before the first page.
		return nil
	}
	outcome := program.Outcome()
	if outcome.Result != nil && len(outcome.Result.Diagnostics) > 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), ftue.IngestDiagnosticsText(outcome.Result.Diagnostics))
	}
	return runNextStep(cmd, outcome.Next, server, deps)
}

// runNextStep does what the person chose on setup's last page.
func runNextStep(cmd *cobra.Command, next onboarding.NextStep, server *setupServer, deps kickstartSetupDeps) error {
	if next == "" {
		return nil
	}
	if next == onboarding.NextStepWebStart && server.answers(cmd.Context()) {
		// `peasant web start` refuses a port that is served. The sessions are
		// already there to open.
		address := dashboardBaseURL(server.port)
		fmt.Fprintf(cmd.OutOrStdout(), "peasant is already running at %s\n", address)
		return deps.openBrowser(address)
	}
	return deps.runNext(cmd, nextCommandArgs(cmd, next, server.port))
}

// heldOutput keeps what is written to it until release, and passes on the rest.
type heldOutput struct {
	mu       sync.Mutex
	to       io.Writer
	kept     bytes.Buffer
	released bool
}

func (h *heldOutput) Write(data []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return h.to.Write(data)
	}
	return h.kept.Write(data)
}

func (h *heldOutput) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.released = true
	_, _ = h.kept.WriteTo(h.to)
}

// kickstartSetupSource binds setup to this computer's configuration, Claude
// Code settings and local store.
func kickstartSetupSource(cmd *cobra.Command, configPath string) setup.Source {
	return setup.Source{
		ConfigPath:      configPath,
		Load:            func() (*config.Config, error) { return loadConfig(configPath) },
		RetentionNow:    ftue.ReadClaudeCleanupDays,
		Retention:       ftue.WriteClaudeCleanupDays,
		ClaudeInstalled: claudesettings.Installed,
		Stored: func(ctx context.Context) ([]store.IngestedSessionRow, error) {
			db, closeStore, err := openSetupStore(cmd, configPath)
			if err != nil {
				return nil, err
			}
			defer closeStore()
			return readKickstartStoredSessions(ctx, db)
		},
		Paths:        ingest.NewPhysicalPathResolver(),
		Repositories: ingest.NewGitRepositoryIdentityResolver(),
	}
}

// openSetupStore opens the local store for reading. The store is nil when there
// is none yet.
func openSetupStore(cmd *cobra.Command, configPath string) (*store.Store, func(), error) {
	loaded, err := loadConfig(configPath)
	if err != nil {
		return nil, func() {}, err
	}
	root, err := resolveKickstartOutputRoot(cmd, loaded)
	if err != nil {
		return nil, func() {}, err
	}
	return openKickstartStoreWithError(cmd, string(root))
}

// setupPreviews reads transcripts for the list's preview. It keeps one store
// open while the setup runs.
type setupPreviews struct {
	cmd        *cobra.Command
	theme      theme.Theme
	configPath string
	db         *store.Store
	closeStore func()
}

func (p *setupPreviews) source(listings []onboarding.SessionListing, inventory discovery.ProviderInventory, contexts kickstart.ListingPreviewContextSource) kit.BodySource {
	if p.db == nil {
		// Without a store the preview reads the transcript the harness wrote.
		if db, closeStore, err := openSetupStore(p.cmd, p.configPath); err == nil && db != nil {
			p.db, p.closeStore = db, closeStore
		}
	}
	return kickstartPreview(p.cmd, p.db, p.theme, listings,
		kickstart.WithListingPreviewContextSource(contexts), kickstart.WithDiscoveryInventory(inventory))
}

func (p *setupPreviews) close() {
	if p.db != nil {
		p.closeStore()
		p.db = nil
	}
}

// setupServer serves the browser's setup from this process for as long as the
// terminal's setup is open. `peasant web stop` ends it through the server's own
// route. It writes no PID file: that names a `peasant web start` process, and
// ending this process by it would close the setup too.
type setupServer struct {
	cmd         *cobra.Command
	configPath  string
	port        int
	openBrowser func(url string) error
	// mu is held for all of open, which runs beside the program: a person can
	// leave setup while the server is still starting.
	mu     sync.Mutex
	cancel context.CancelFunc
	ended  chan struct{}
}

// open starts the server, or finds the one already running, and opens the setup
// page. A browser that does not open is no failure: the page's address is on
// the screen.
func (s *setupServer) open(ctx context.Context) (setup.Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page := setup.Page{URL: dashboardBaseURL(s.port) + setupPagePath}
	if addr, served := api.ServedLoopbackAddr(s.port); served {
		if !servesSetup(ctx, addr) {
			return setup.Page{}, fmt.Errorf("port %d is taken by another program, or by an older peasant. choose another port with peasant kickstart --port", s.port)
		}
		if s.choosesFolders() {
			return setup.Page{}, fmt.Errorf("a peasant that may use other folders is running on port %d. choose another port with peasant kickstart --port", s.port)
		}
		_ = s.openBrowser(page.URL)
		return page, nil
	}
	// The store is created here, so that the server finds one.
	if err := prepareStoreForWebStart(s.cmd, webStartStoreTarget(s.cmd, s.configPath), io.Discard); err != nil {
		return setup.Page{}, err
	}
	serving, cancel := context.WithCancel(ctx)
	listening, ended := make(chan struct{}), make(chan struct{})
	var failure error
	go func() {
		defer close(ended)
		failure = runWebForeground(serving, s.cmd, webServeOptions{
			configPath: s.configPath, port: s.port, listening: func() { close(listening) },
		})
	}()
	select {
	case <-listening:
	case <-ended:
		cancel()
		if failure == nil {
			failure = errors.New("the server stopped before it answered")
		}
		return setup.Page{}, failure
	}
	s.cancel, s.ended = cancel, ended
	page.Ours, page.Ended = true, ended
	_ = s.openBrowser(page.URL)
	return page, nil
}

// choosesFolders reports whether this command was given its configuration or
// data. A running server does not say which it uses, so it can't stand in then.
func (s *setupServer) choosesFolders() bool {
	for _, name := range []string{"config", "config-dir", "data-dir"} {
		if flag := commandFlag(s.cmd, name); flag != nil && flag.Changed {
			return true
		}
	}
	return false
}

// answers reports whether a peasant that can stand in for this one's server is
// already running.
func (s *setupServer) answers(ctx context.Context) bool {
	addr, served := api.ServedLoopbackAddr(s.port)
	return served && !s.choosesFolders() && servesSetup(ctx, addr)
}

// stop ends the server this process started and waits for it. End the context
// open was given first, so that one still starting ends too.
func (s *setupServer) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel == nil {
		return
	}
	s.cancel()
	<-s.ended
	s.cancel = nil
}

// setupPagePath is where the local app serves the setup.
const setupPagePath = "/kickstart"

// servesSetup reports whether the server at addr is a peasant that has the
// setup page.
func servesSetup(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+route.LocalGetKickstartStatus.Pattern(), nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	var status schema.LocalKickstartStatus
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<16))
	decoder.DisallowUnknownFields()
	return decoder.Decode(&status) == nil
}

// nextCommandArgs is the command line of a next step, run with the same
// configuration and data this setup used.
func nextCommandArgs(cmd *cobra.Command, next onboarding.NextStep, port int) []string {
	args := strings.Fields(kickstart.NextStepCommand(next))
	if len(args) > 0 {
		args = args[1:]
	}
	if next == onboarding.NextStepWebStart && port != defaults.DefaultPort {
		args = append(args, "--port", strconv.Itoa(port))
	}
	cmd.InheritedFlags().VisitAll(func(flag *pflag.Flag) {
		if flag.Changed {
			args = append(args, "--"+flag.Name+"="+flag.Value.String())
		}
	})
	return args
}

// nextCommandError is a next command that ran and failed. peasant exits with the
// status the command chose.
type nextCommandError struct {
	code defaults.ExitCode
	err  error
}

func (e *nextCommandError) Error() string { return e.err.Error() }
func (e *nextCommandError) Unwrap() error { return e.err }

// runPeasant runs this executable in the same terminal and waits for it.
func runPeasant(cmd *cobra.Command, args []string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("run peasant %s: %w", strings.Join(args, " "), err)
	}
	child := exec.Command(self, args...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, cmd.OutOrStdout(), cmd.ErrOrStderr()
	// ctrl+c reaches both processes. It is the child's to answer, so this one
	// only waits.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	if err := child.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			// The command said why it failed.
			cmd.SilenceErrors = true
			return &nextCommandError{code: defaults.ExitCode(exit.ExitCode()), err: err}
		}
		return err
	}
	return nil
}
