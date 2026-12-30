package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	peasant "github.com/peasant-labs/peasant"
	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/browser"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/mock"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/spf13/cobra"
)

// BuildWebCommand constructs the fully wired web cobra command tree.
func BuildWebCommand() *cobra.Command {
	webCmd := &cobra.Command{
		Use:   "web",
		Short: "Open peasant in your browser, or stop it",
		// No RunE — bare `peasant web` prints help via Cobra default
	}

	var (
		webPort         int
		webDev          bool
		webFg           bool
		webBackground   bool
		webNoBrowser    bool
		webVerbose      bool
		webExperimental bool
		mockDataStore   string
	)

	webStartCmd := &cobra.Command{
		Use:   "start",
		Short: "Open peasant in your browser",
		Long: `Open peasant in your browser.

The server runs in this terminal until you press ctrl+c. With --background it
keeps running after the command returns, and "peasant web stop" stops it.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Flags are parsed; an error from here on is a runtime error, and
			// its message is the actionable output, not the usage text.
			cmd.SilenceUsage = true
			if webVerbose {
				configureVerboseLogging()
			} else {
				// The server runs in the person's terminal, where one line per
				// request would bury the address and the way to stop it.
				slog.SetLogLoggerLevel(slog.LevelWarn)
			}
			cfgPath := resolveConfigPath(cmd)
			// Both modes ask about the port first. In the background the
			// readiness probe accepts any answer on the port, so an earlier
			// server that still holds it would be reported as the new one.
			if _, served := api.ServedLoopbackAddr(webPort); served {
				return fmt.Errorf("port %d is already in use, so nothing was started.\n%s", webPort, api.PortServedHint(webPort))
			}
			// The command a person runs upgrades a behind store, because its
			// terminal can show the upgrade. The server it then becomes, or
			// forks, never upgrades. A refusal ends the start here.
			if err := prepareStoreForWebStart(cmd, webStartStoreTarget(cmd, cfgPath), cmd.ErrOrStderr()); err != nil {
				return err
			}
			if !webBackground {
				return runWebStart(cmd, webServeOptions{
					configPath:    cfgPath,
					port:          webPort,
					dev:           webDev,
					mockDataStore: mockDataStore,
					experimental:  webExperimental,
				}, webStartScreen{
					out:         cmd.OutOrStdout(),
					openBrowser: browser.Open,
					noBrowser:   webNoBrowser,
					configPath:  cfgPath,
				})
			}
			spawn := webServerSpawnFor(cmd, webPort)
			spawn.verbose = webVerbose
			spawn.mockDataStore = mockDataStore
			spawn.experimental = webExperimental
			// A cancelled start is not a usage error: the readiness probe stops
			// on the signal context, prints what it already knows, and exits
			// non-zero with the cancellation.
			ctx, stopSignals := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stopSignals()
			return runWebBackground(ctx, webStartDependencies{
				startServer: spawnWebServer,
				openBrowser: browser.Open,
			}, spawn, webNoBrowser)
		},
	}
	portFlagVar(webStartCmd.Flags(), &webPort, defaults.DefaultPort, "Port to listen on (1-65535)")
	webStartCmd.Flags().BoolVar(&webDev, "dev", false, "Dev mode: proxy to the Next.js dev server")
	webStartCmd.Flags().BoolVar(&webBackground, "background", false, "Keep the server running after this command returns; stop it with 'peasant web stop'")
	// The server has run in the foreground by default since --background
	// exists. The older flag stays accepted, for the scripts that pass it, and
	// it is the marker the detached server's command line carries.
	webStartCmd.Flags().BoolVar(&webFg, "foreground", false, "Run in this terminal (the default)")
	_ = webStartCmd.Flags().MarkHidden("foreground")
	webStartCmd.MarkFlagsMutuallyExclusive("background", "foreground")
	webStartCmd.MarkFlagsMutuallyExclusive("background", "dev")
	webStartCmd.Flags().BoolVar(&webNoBrowser, "no-browser", false, "Do not open the browser")
	webStartCmd.Flags().BoolVar(&webVerbose, "verbose", false, "Enable verbose logging (debug level)")
	webStartCmd.Flags().BoolVar(&webExperimental, "experimental", false, "Advertise the code-map navigation capability; the local app currently keeps the code map reachable by URL only, so the header and palette do not change")
	webStartCmd.Flags().StringVar(&mockDataStore, "mock-data-store", "", "Use mock data store (comma-separated: web,tui,api or dashboard,sessions,trends,metrics,qualitySessions)")

	webStopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop the web server",
		RunE: func(cmd *cobra.Command, args []string) error {
			// A failed stop is never a usage mistake; the usage block
			// would bury the reason.
			cmd.SilenceUsage = true
			return stopWeb(webPort)
		},
	}
	portFlagVar(webStopCmd.Flags(), &webPort, defaults.DefaultPort, "Port the server is listening on (1-65535)")

	webCmd.AddCommand(webStartCmd, webStopCmd)

	return webCmd
}

func toMockConfigResponse(cfg *config.MockConfig) *api.MockConfigResponse {
	if cfg == nil {
		return nil
	}
	convertSections := func(sections []defaults.MockSection) []string {
		result := make([]string, len(sections))
		for i, s := range sections {
			result[i] = s.String()
		}
		return result
	}
	return &api.MockConfigResponse{
		Enabled: bool(cfg.Enabled),
		Web:     convertSections(cfg.Web),
		TUI:     convertSections(cfg.TUI),
		API:     convertSections(cfg.API),
	}
}

// webServeOptions is one web server run in this process.
type webServeOptions struct {
	configPath    string
	port          int
	dev           bool
	mockDataStore string
	experimental  bool
	// listening is called once, when the server holds its port and before it
	// answers the first request. A connection made from then on is served.
	listening func()
}

// runWebForeground runs the server in this process until ctx ends or a client
// asks it to shut down.
func runWebForeground(ctx context.Context, cmd *cobra.Command, opts webServeOptions) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	cfgPath := opts.configPath
	// Load config
	// Browsing remains independent of the ingestion selector. Apply only the
	// runtime path override after the browsing loader validates other settings.
	cfg, err := config.LoadForBrowsing(cfgPath, &ingest.OSFileSystem{}, &ingest.ExecGitResolver{})
	if err != nil {
		return fmt.Errorf("web startup: load config %q: %w; the server stopped before opening stored history; fix the reported configuration field and retry", cfgPath, err)
	}
	applyDataDirOverride(cmd, cfg)
	visibility := sessionvisibility.New(cfg.Selection)

	// Apply CLI overrides for mock data store
	if opts.mockDataStore != "" {
		sections, err := ParseMockDataStore(opts.mockDataStore)
		if err != nil {
			return fmt.Errorf("invalid --mock-data-store: %w", err)
		}
		cfg.ApplyMockOverrides(sections, defaults.MockComponents.Web)
	}

	// Open real analytics store
	var realProvider api.DataProvider
	var dbCloser func() error
	var analyticsStore *store.Store
	target := resolveWebStoreTarget(cmd, cfg)
	dataDir, dbPath := target.dataDir, target.dbPath
	if target.optionsErr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot configure managed generation reads: %v\n", target.optionsErr)
	}
	// The server never upgrades the store. `peasant web start` upgrades it
	// before it calls this; a server started any other way refuses a behind
	// store with the command that upgrades it.
	if err := ensureStoreCurrent(cmd, dbPath, storeEntryServer); err != nil {
		return err
	}
	if db, err := openWebStore(target); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot open analytics store %s: %v\n", dbPath, err)
	} else {
		dbCloser = db.Close
		analyticsStore = db
		realProvider = api.NewStoreDataProvider(db, visibility, cfg.Output.BasePath)
	}
	if dbCloser != nil {
		defer dbCloser()
	}

	// Create progressive provider
	mockProvider := mock.NewProvider()
	provider := api.NewProgressiveProvider(cfg, defaults.MockComponents.Web, mockProvider, realProvider)

	hub := api.NewHub(provider)

	devProxy := ""
	if opts.dev {
		devProxy = defaults.DevProxy
	}

	// Sub-directory the embedded FS to strip the "web/out" prefix
	var webFS fs.FS
	if !opts.dev {
		var err error
		webFS, err = fs.Sub(peasant.WebAssets, defaults.WebAssetsSubdir)
		if err != nil {
			return fmt.Errorf("embedded web assets: %w", err)
		}
	}

	// The saved transcripts a download serves live under the same output tree
	// the harvest wrote: the configured base path when set, else this data
	// directory's peasant-sync. Resolving it here honors --data-dir, so a
	// server started with one serves the tree its harvest wrote.
	outputDir := cfg.Output.BasePath
	if outputDir == "" {
		outputDir = filepath.Join(dataDir, "peasant-sync")
	}

	serverCfg := webServerConfig(cmd, cfg, cfgPath, opts.port, opts.dev, devProxy, opts.experimental, outputDir, provider, hub, webFS, analyticsStore)
	// A mocked sessions section serves mock session headers, so every
	// transcript read must serve those sessions' turns rather than the
	// analytics store's. They are written into a throwaway store that this
	// server removes when it stops.
	closeTranscripts, err := mock.ServeTranscripts(ctx, &serverCfg, mockProvider, dataDir)
	if err != nil {
		return fmt.Errorf("mock sessions: %w", err)
	}
	defer func() {
		if err := closeTranscripts(); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: mock transcript store: %v\n", err)
		}
	}()
	srv := api.NewServer(serverCfg)

	if err := srv.Listen(ctx); err != nil {
		return err
	}
	if opts.listening != nil {
		opts.listening()
	}
	return srv.Serve(ctx)
}

// webServerConfig is the whole production server configuration, including the
// directory and hook context shared by settings routes and installed hooks.
func webServerConfig(cmd *cobra.Command, cfg *config.Config, cfgPath string, port int, devMode bool, devProxy string, experimental bool, outputDir string, provider api.DataProvider, hub *api.Hub, assets fs.FS, db *store.Store) api.ServerConfig {
	return api.ServerConfig{
		Port: port, Provider: provider, Hub: hub, DevMode: devMode,
		DevProxyAddr: devProxy, WebAssets: assets, MockConfig: toMockConfigResponse(&cfg.Sources.Mock),
		Experimental: experimental, Store: db, Config: cfg, ConfigPath: cfgPath, OutputDir: outputDir,
		ConfigHome: configDirOverride(cmd), DataHome: dataDirOverride(cmd), StateHome: stateDirOverride(cmd), HookBinding: hookBinding(cmd),
	}
}

// webServerSpawn is everything the detached `web start` child needs to serve the same configuration and data as the command that forked it.
type webServerSpawn struct {
	port          int
	configPath    string
	dataDir       string
	configDir     string
	stateDir      string
	mockDataStore string
	verbose       bool
	experimental  bool
}

// webServerSpawnFor resolves the configuration and directory overrides of cmd,
// so a forked server reads the database the forking command wrote.
func webServerSpawnFor(cmd *cobra.Command, port int) webServerSpawn {
	return webServerSpawn{
		port:       port,
		configPath: resolveConfigPath(cmd),
		dataDir:    dataDirOverride(cmd),
		configDir:  configDirOverride(cmd),
		stateDir:   stateDirOverride(cmd),
	}
}

// args is the detached server's command line. It opens no browser: the command
// that forked it does. --foreground stays first after the command, because the
// `web stop` of an older build recognises its server by it.
func (s webServerSpawn) args() []string {
	args := []string{"web", "start", "--foreground", "--port", strconv.Itoa(s.port), "--no-browser", "--config", s.configPath}
	for _, override := range []struct{ flag, value string }{
		{"--data-dir", s.dataDir},
		{"--config-dir", s.configDir},
		{"--state-dir", s.stateDir},
	} {
		if override.value != "" {
			args = append(args, override.flag, override.value)
		}
	}
	if s.mockDataStore != "" {
		args = append(args, "--mock-data-store", s.mockDataStore)
	}
	if s.verbose {
		args = append(args, "--verbose")
	}
	if s.experimental {
		args = append(args, "--experimental")
	}
	return args
}

// dashboardBaseURL is the address the local web dashboard serves on port.
func dashboardBaseURL(port int) string {
	return fmt.Sprintf("http://localhost:%d", port)
}

// spawnWebServer forks the server as a detached background process and writes
// its PID file. It prints nothing and does not wait for the server to answer.
func spawnWebServer(spawn webServerSpawn) (pid int, pidFile string, err error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, "", fmt.Errorf("cannot find executable: %w", err)
	}

	cmd := exec.Command(exe, spawn.args()...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = backgroundProcAttr()

	if err := cmd.Start(); err != nil {
		return 0, "", fmt.Errorf("failed to start background server: %w", err)
	}

	pid = cmd.Process.Pid

	if pidFile, err = writeWebPIDFile(spawn.port, pid); err != nil {
		return pid, "", err
	}

	// Detach: parent exits, child continues
	_ = cmd.Process.Release()
	return pid, pidFile, nil
}

// webStartDependencies are the process side effects of the background
// `web start` path. Production wires the real spawn and browser; tests
// substitute both.
type webStartDependencies struct {
	// startServer forks the server the spawn describes and returns its PID and
	// PID file. It does not wait for the server to answer.
	startServer func(spawn webServerSpawn) (pid int, pidFile string, err error)
	// openBrowser opens the dashboard address. A failure is not fatal to the
	// start; it is reported and the address stays printed.
	openBrowser func(url string) error
}

// webServerReadyWait is how long a freshly forked server has to answer the
// health route.
const webServerReadyWait = time.Duration(defaults.HealthCheckAttempts) * defaults.HealthCheckInterval

// webServerHealthy reports whether a Peasant server answers the health route
// under baseURL before ctx ends.
func webServerHealthy(ctx context.Context, client *http.Client, baseURL string) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+defaults.RouteHealth.String(), nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(request)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// waitForWebServer polls the health route every interval until the server
// answers, wait has passed, or ctx ends. No probe outlives either bound, so a
// listener that accepts connections and never answers cannot stretch it, and a
// cancelled start does not wait out its budget; the derived context also
// cancels a health request that is already in flight.
func waitForWebServer(ctx context.Context, client *http.Client, baseURL string, wait, interval time.Duration) bool {
	probeCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		select {
		case <-probeCtx.Done():
			return false
		case <-time.After(interval):
		}
		if webServerHealthy(probeCtx, client, baseURL) {
			return true
		}
	}
}

// runWebBackground forks the server as a background process.
func runWebBackground(ctx context.Context, deps webStartDependencies, spawn webServerSpawn, noBrowser bool) error {
	pid, pidFile, err := deps.startServer(spawn)
	if err != nil {
		return err
	}

	// Readiness probe: poll health endpoint
	serverURL := dashboardBaseURL(spawn.port)
	client := &http.Client{Timeout: defaults.ServerClientTimeout}
	if !waitForWebServer(ctx, client, serverURL, webServerReadyWait, defaults.HealthCheckInterval) {
		fmt.Fprintf(os.Stderr, "Warning: server may not be ready (health check timed out)\n")
	}

	fmt.Printf("peasant is running at %s\n", serverURL)
	fmt.Printf("it keeps running in the background. stop it with:\n")
	fmt.Printf("  %s\n", webStopCommand(spawn.port))
	fmt.Printf("\nif it stops answering, its process ID (%d)\n", pid)
	fmt.Printf("is saved at %s\n", pidFile)

	// A cancelled start stops the probe and leaves the server it forked
	// running: report where it is, skip the browser, and fail non-zero.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return webStartCancellationError(serverURL, ctxErr)
	}

	// Auto-open browser. Failure is non-fatal (the server is already running),
	// but it MUST be surfaced so the user knows to open the URL themselves.
	if !noBrowser {
		if err := deps.openBrowser(serverURL); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not open browser automatically: %v\n", err)
			fmt.Fprintf(os.Stderr, "Open this URL manually: %s\n", serverURL)
		}
	}
	return nil
}

// webStartCancellationError reports a cancelled start. It wraps the command
// context error, so exitCodeFor maps it to a non-zero exit.
func webStartCancellationError(url string, err error) error {
	return fmt.Errorf("web start canceled while waiting for the server at %s to answer its health check: %w; the server keeps running in the background - stop it with 'peasant web stop' or open %s when it is ready", url, err, url)
}

// webStopDependencies are the process-table and loopback-probe side effects of
// `web stop`. Production wires the platform process probes, loopback port
// probe, and termination signal; tests substitute them.
type webStopDependencies struct {
	isPeasantWebServer func(pid, port int) (bool, error)
	processGone        func(pid int) (bool, error)
	portServed         func(port int) (string, bool)
	terminateProcess   func(proc *os.Process) error
}

func defaultWebStopDependencies() webStopDependencies {
	return webStopDependencies{
		isPeasantWebServer: isPeasantWebServer,
		processGone:        processGone,
		portServed:         api.ServedLoopbackAddr,
		terminateProcess:   terminateProcess,
	}
}

// stoppedByDeliveredShutdown reports whether this invocation delivered the
// HTTP shutdown request and the server's port is now free.
func stoppedByDeliveredShutdown(shutdownDelivered bool, port int, portServed func(int) (string, bool)) bool {
	if !shutdownDelivered {
		return false
	}
	_, served := portServed(port)
	return !served
}

// stopWeb sends a shutdown request to the running server. If the HTTP request
// fails it falls back to stopping the process named by the PID file directly,
// by whichever mechanism the platform offers (see terminateProcess).
func stopWeb(port int) error {
	return stopWebWithDeps(port, defaultWebStopDependencies())
}

func stopWebWithDeps(port int, deps webStopDependencies) error {
	pidFile := pidFilePath(port)

	// Try HTTP shutdown first
	client := &http.Client{Timeout: defaults.ServerClientTimeout}
	shutdownURL := dashboardBaseURL(port) + defaults.RouteShutdown.String()
	resp, err := client.Post(shutdownURL, defaults.ContentJSON.String(), nil)
	shutdownDelivered := false
	var refused string
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			fmt.Println("Peasant web dashboard shutting down")
			os.Remove(pidFile)
			return nil
		}
		refused = fmt.Sprintf("it answered %d", resp.StatusCode)
	} else {
		// An EOF after sending the request means the server accepted the
		// shutdown request and exited before finishing its HTTP response.
		shutdownDelivered = errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		refused = err.Error()
	}

	// Fallback: read the PID file and stop the process directly. A server
	// started by a build older than the web-<port>.pid rename wrote
	// web:<port>.pid; try that name before giving up.
	data, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		if legacy := legacyPIDFilePath(port); legacy != pidFile {
			if legacyData, legacyErr := os.ReadFile(legacy); legacyErr == nil {
				data, readErr, pidFile = legacyData, nil, legacy
			}
		}
	}
	if errors.Is(readErr, fs.ErrNotExist) {
		if stoppedByDeliveredShutdown(shutdownDelivered, port, deps.portServed) {
			fmt.Println("Peasant web dashboard stopped")
			return nil
		}
		if _, served := deps.portServed(port); !served {
			return fmt.Errorf("the dashboard isn't running on port %d, so there is nothing to stop", port)
		}
		return fmt.Errorf("the program on port %d did not stop (%s), and peasant has no record of starting it.\nstop that program where it was started", port, refused)
	}
	if readErr != nil {
		return fmt.Errorf("the dashboard on port %d did not stop (%s), and its PID file could not be read: %w", port, refused, readErr)
	}
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if parseErr != nil {
		return fmt.Errorf("invalid PID in %s: %w", pidFile, parseErr)
	}
	// The file can outlive its server (a crash, a reboot) and the PID be
	// reused by anything. Signal only the detached server for this port. A
	// process could still exit and its PID be reused between this check and
	// the signal below; process inspection does not make signalling atomic.
	isServer, probeErr := deps.isPeasantWebServer(pid, port)
	if probeErr != nil {
		return fmt.Errorf("cannot tell whether PID %d from %s is the peasant web server on port %d (%v), so nothing was signalled and the file was kept", pid, pidFile, port, probeErr)
	}
	if !isServer {
		gone, goneErr := deps.processGone(pid)
		if goneErr != nil {
			return fmt.Errorf("cannot tell whether PID %d from %s is still running (%v), so nothing was signalled and the file was kept", pid, pidFile, goneErr)
		}
		os.Remove(pidFile)
		if gone {
			if shutdownDelivered {
				fmt.Println("Peasant web dashboard stopped")
			} else {
				fmt.Println("Peasant web dashboard is already stopped")
			}
			return nil
		}
		if stoppedByDeliveredShutdown(shutdownDelivered, port, deps.portServed) {
			fmt.Println("Peasant web dashboard stopped")
			return nil
		}
		return fmt.Errorf("stale PID file %s: PID %d is not a peasant web server on port %d, so nothing was signalled; the file was removed. If a server is still running, find it with your process list and stop it there", pidFile, pid, port)
	}
	proc, findErr := os.FindProcess(pid)
	if findErr != nil {
		os.Remove(pidFile)
		return fmt.Errorf("process %d not found: %w", pid, findErr)
	}
	if sigErr := deps.terminateProcess(proc); sigErr != nil {
		os.Remove(pidFile)
		return fmt.Errorf("failed to send %s to PID %d: %w", terminateActionName, pid, sigErr)
	}
	fmt.Printf("Sent %s to PID %d\n", terminateActionName, pid)
	os.Remove(pidFile)
	return nil
}

// pidFilePath names the file holding the backgrounded server's process id. The
// port is separated by a dash rather than a colon: Windows forbids a colon in a
// path component, where it instead opens an NTFS alternate data stream, so a
// colon here left `web start` unable to write the file and `web stop` unable to
// find it.
//
// The state directory is resolved at call time, not from the package-init
// defaults.State: production resolves identically, and a test that redirects
// XDG_STATE_HOME (TestMain) gets a hermetic path instead of the developer's real
// state directory.
func pidFilePath(port int) string {
	return filepath.Join(defaults.ResolveStateDirPath().String(), fmt.Sprintf("web-%d.pid", port))
}

// legacyPIDFilePath is the PID file name used before the web-<port>.pid rename
// ("web:<port>.pid"). It is read only, so `web stop` can still stop a server
// started by an older build; it is never written. The state directory is
// resolved at call time for the same reason as pidFilePath.
func legacyPIDFilePath(port int) string {
	return filepath.Join(defaults.ResolveStateDirPath().String(), fmt.Sprintf("web:%d.pid", port))
}

// configureVerboseLogging sets the default slog level to Debug,
// making slog.Debug calls visible on stderr.
func configureVerboseLogging() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})))
}
