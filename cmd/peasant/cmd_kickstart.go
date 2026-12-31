package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"

	tea "charm.land/bubbletea/v2"
	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/peasant/internal/tui/kickstart"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type kickstartCommandDeps struct {
	discover func(ctx context.Context, configPath, dbPath string, spinner *discoverySpinner) (ftue.ProviderInventory, []ftue.SessionListing, kickstart.SubagentRelation)
	getwd    func() (string, error)
	// pathResolver and repositoryResolver keep exact worktree identity separate
	// from transient Git repository topology at the command boundary. Production
	// uses physical/Git resolvers; mounted tests can supply deterministic values.
	pathResolver       ingest.PathIdentityResolver
	repositoryResolver ingest.RepositoryIdentityResolver
	// run is the retained legacy terminal boundary. Production selects runFlow;
	// tests for still-shipping legacy behavior deliberately omit runFlow.
	run func(ftue.WizardModel) error
	// runFlow is the guided orchestration selected by the production builder.
	// runModel is only its terminal execution boundary, so tests can inspect the
	// real mounted Program without replacing the production path decision.
	runFlow  func(*cobra.Command, kickstartCommandDeps, string, ftue.ProviderInventory, []ftue.SessionListing, kickstart.SubagentRelation) error
	runModel func(tea.Model) error
	// readRetention is the external Claude settings read used before Flow mounts.
	readRetention func() (int, bool)
	existingUser  func(string) string
	// alreadyConnected reads the same isolated credential directory the command
	// was configured with; localIngest returns one runner and its exact
	// concurrent progress source so Program never observes a different attempt.
	alreadyConnected func(configDir string) bool
	localIngest      func(*cobra.Command, string, []ftue.SessionListing) (kickstart.IngestFunc, kickstart.ProgressSource)
	// flowIngest is a focused test seam for the post-save callback. Production
	// uses localIngest so the runner and progress source always share one attempt.
	flowIngest kickstart.IngestFunc
	// ensureStore upgrades a behind store before discovery reads it. A nil
	// value selects the production check, so no dependency set can skip it.
	ensureStore func(*cobra.Command, string) error
	// runSetup is the setup `peasant kickstart` opens. The guided flow behind
	// runFlow is retained as a deprecation candidate and runs only without it.
	runSetup func(cmd *cobra.Command, configPath string, port int) error
}

func defaultKickstartCommandDeps() kickstartCommandDeps {
	return kickstartCommandDeps{
		discover:           ftueDiscover,
		getwd:              os.Getwd,
		pathResolver:       ingest.NewPhysicalPathResolver(),
		repositoryResolver: ingest.NewGitRepositoryIdentityResolver(),
		run: func(model ftue.WizardModel) error {
			if err := requireTerminal("kickstart"); err != nil {
				return err
			}
			_, err := tea.NewProgram(model).Run()
			return err
		},
		runFlow: runKickstartFlow,
		runModel: func(model tea.Model) error {
			if err := requireTerminal("kickstart"); err != nil {
				return err
			}
			_, err := tea.NewProgram(model, tea.WithFPS(progressProgramFPS)).Run()
			return err
		},
		readRetention: ftue.ReadClaudeCleanupDays,
		alreadyConnected: func(configDir string) bool {
			return villageAlreadyConnected(configDir)
		},
		localIngest: kickstartLocalIngest,
		ensureStore: ensureKickstartStore,
		existingUser: func(configDir string) string {
			if creds, err := auth.LoadCredentialsFrom(configDir); err == nil && creds != nil && creds.IsValid() {
				return creds.Username
			}
			return ""
		},
	}
}

// ensureKickstartStore is kickstart's store upgrade check, under the
// entry-point policy.
func ensureKickstartStore(cmd *cobra.Command, dbPath string) error {
	return ensureStoreCurrent(cmd, dbPath, storeEntryModeFor(cmd))
}

func BuildKickstartCommand() *cobra.Command {
	deps := defaultKickstartCommandDeps()
	deps.runSetup = runKickstartSetup
	return buildKickstartCommand(deps)
}

func buildKickstartCommand(deps kickstartCommandDeps) *cobra.Command {
	var reset, confirmReset bool
	var port int

	cmd := &cobra.Command{
		Use:     "kickstart",
		Aliases: []string{"ftue"},
		Short:   "Set peasant up, then import your first sessions",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			configPath := resolveConfigPath(cmd)
			if confirmReset && !reset {
				return fmt.Errorf("--confirm only applies with --reset; nothing was changed; run `peasant kickstart --reset --confirm` to reset without a prompt")
			}

			if reset {
				if !confirmReset {
					ok, err := confirmKickstartReset(cmd, configPath)
					if err != nil {
						return err
					}
					if !ok {
						fmt.Fprintln(cmd.ErrOrStderr(), "Reset cancelled; nothing was removed.")
						return nil
					}
				}
				if err := resetAll(cmd, configPath); err != nil {
					return err
				}
			}

			// Check for existing credentials before entering the TUI alt-screen.
			existingUser := ""
			if deps.existingUser != nil {
				existingUser = deps.existingUser(configDirOverride(cmd))
			}

			// Load existing selection index from config for pre-population.
			var existingSelection *config.SelectionConfig
			var loadedConfig *config.Config
			var configSnapshot []byte
			configExisted := false
			if !reset {
				if snapshot, readErr := os.ReadFile(configPath); readErr == nil {
					configSnapshot = snapshot
					configExisted = true
				}
				if existingCfg, err := loadConfig(configPath); err == nil {
					loadedConfig = existingCfg
					if existingCfg.Selection.Mode != "" {
						existingSelection = &existingCfg.Selection
					}
				}
			}

			// Discover real transcript counts before entering the TUI alt-screen.
			// Non-fatal: empty counts are displayed if config is missing or paths are empty.
			// Show a progress spinner during discovery since git resolution can take several seconds.
			// A database this build can reuse turns that resolution into a lookup
			// for every session already recorded and unchanged since.
			dbPath := string(defaults.ResolveDBFilePathWith(dataDirOverride(cmd)))
			// Upgrade first, then discover, then mount read-only. A store
			// that is current when discovery asks to reuse it keeps its
			// saved scan results, and the mount never migrates behind the
			// screen. A declined or refused upgrade ends here with nothing
			// changed.
			ensureStore := deps.ensureStore
			if ensureStore == nil {
				ensureStore = ensureKickstartStore
			}
			if err := ensureStore(cmd, dbPath); err != nil {
				cmd.SilenceUsage = true
				return err
			}
			if deps.runSetup != nil {
				cmd.SilenceUsage = true
				return deps.runSetup(cmd, configPath, port)
			}
			spinner := newDiscoverySpinner(os.Stderr)
			inventory, sessions, subagents := deps.discover(ctx, configPath, dbPath, spinner)
			spinner.Stop()

			// Mount the rebuilt onboarding: the declarative settings.Flow rendered
			// on the kit, sequenced through optional login/visibility guidance,
			// local ingest, and persistent completion. This is the default
			// production entry point (deps.runFlow is wired). The legacy page-based
			// FTUE wizard is retained as a deprecation candidate and is reached only
			// when no flow runner is injected (its direct coverage drives
			// runLegacyFTUEWizard); its view layer is retired in a separate,
			// user-confirmed step.
			if deps.runFlow != nil {
				if err := deps.runFlow(cmd, deps, configPath, inventory, sessions, subagents); err != nil {
					return fmt.Errorf("setup flow failed: %w", err)
				}
				return nil
			}
			return runLegacyFTUEWizard(cmd, deps, ctx, configPath, existingUser,
				inventory, sessions, existingSelection, loadedConfig, configSnapshot, configExisted)
		},
	}

	withCleanTerminalError(cmd)
	cmd.Flags().BoolVar(&reset, "reset", false, "Remove config, credentials, database, ingested data, and state (full reset); asks for confirmation")
	portFlagVar(cmd.Flags(), &port, defaults.DefaultPort, "Port for the setup page in your browser (1-65535)")
	cmd.Flags().BoolVar(&confirmReset, "confirm", false, "With --reset: skip the confirmation prompt (for scripts/CI)")
	return cmd
}

// runLegacyFTUEWizard builds and runs the original page-based FTUE wizard.
//
// Deprecated: the mounted onboarding entry point is now runKickstartFlow (the
// settings.Flow rebuilt on the kit). This constructor is RETAINED as a
// deprecation candidate so the legacy wizard, its journey runner, and its
// still-shipping page code stay compiled and exercisable until the FTUE view
// layer is retired in a separate, user-confirmed step; it is not called on the
// default kickstart path. Do not delete without that confirmation.
func runLegacyFTUEWizard(
	cmd *cobra.Command,
	deps kickstartCommandDeps,
	ctx context.Context,
	configPath string,
	existingUser string,
	inventory ftue.ProviderInventory,
	sessions []ftue.SessionListing,
	existingSelection *config.SelectionConfig,
	loadedConfig *config.Config,
	configSnapshot []byte,
	configExisted bool,
) error {
	runner, progress := buildFTUEIngestRunner(cmd, configPath)
	invocationPWD, _ := deps.getwd()
	var said []string

	model := ftue.NewWizard(
		ftue.WithExistingUser(existingUser),
		ftue.WithProviderInventory(inventory),
		ftue.WithSessions(sessions),
		ftue.WithIngestRunner(runner),
		ftue.WithProgress(progress),
		ftue.WithExistingSelection(existingSelection),
		ftue.WithConfigPersistence(configPath, loadedConfig),
		ftue.WithConfigSnapshot(configSnapshot, configExisted),
		ftue.WithInvocationPWD(invocationPWD),
		ftue.WithJourneyRunner(buildKickstartJourneyRunner(cmd, configPath, loadedConfig, configSnapshot, configExisted, runner, func(lines []string) { said = append(said, lines...) })),
		ftue.WithJourneyContext(ctx),
	)
	if err := deps.run(model); err != nil {
		return fmt.Errorf("setup wizard failed: %w", err)
	}
	for _, line := range said {
		fmt.Fprintln(cmd.ErrOrStderr(), "peasant kickstart: "+line)
	}
	return nil
}

// kickstartResetTargetList names what --reset removes, resolved from the same
// overrides resetAll uses, so the prompt lists exactly what will be deleted.
type kickstartResetTargetList struct {
	config, database, sync, state string
}

func kickstartResetTargets(configPath, dataDirOverride, stateDirOverride string) kickstartResetTargetList {
	return kickstartResetTargetList{
		config:   configPath,
		database: string(defaults.ResolveDBFilePathWith(dataDirOverride)),
		sync:     filepath.Join(string(defaults.ResolveDataDirPathWith(dataDirOverride)), "peasant-sync"),
		state:    string(defaults.ResolveStateDirPathWith(stateDirOverride)),
	}
}

// confirmKickstartReset lists what --reset removes and asks for consent. Like
// confirmPrune it refuses outright unless the command's input is a terminal:
// the ingested copies may be the only copy left once a harness has expired its
// own transcripts, so a piped or closed stdin cannot approve the delete.
func confirmKickstartReset(cmd *cobra.Command, configPath string) (bool, error) {
	in := cmd.InOrStdin()
	file, isFile := in.(*os.File)
	if !isFile || !term.IsTerminal(int(file.Fd())) {
		return false, fmt.Errorf("non-interactive terminal: `peasant kickstart --reset` refused to prompt for consent because its standard input is not a terminal; nothing was removed; re-run with --confirm to reset without a prompt, or run the command from an interactive shell")
	}
	targets := kickstartResetTargets(configPath, dataDirOverride(cmd), stateDirOverride(cmd))
	return promptKickstartReset(cmd.Context(), cmd.ErrOrStderr(), file, targets)
}

// promptKickstartReset prints the targets and reads one answer. Only "y" or
// "yes" (any case, blanks trimmed) consents; anything else, including "y" with
// more words, an empty line or EOF, keeps everything.
func promptKickstartReset(ctx context.Context, w io.Writer, r io.Reader, targets kickstartResetTargetList) (bool, error) {
	fmt.Fprintln(w, "kickstart --reset permanently removes:")
	fmt.Fprintf(w, "  config:       %s\n", targets.config)
	fmt.Fprintln(w, "  credentials:  the saved village login")
	fmt.Fprintf(w, "  database:     %s (and its -wal, -shm and -journal files)\n", targets.database)
	fmt.Fprintf(w, "  peasant-sync: %s\n", targets.sync)
	fmt.Fprintf(w, "  state:        %s\n", targets.state)
	return readConsent(ctx, r, w, "Reset everything? [y/N]: ", "nothing was removed")
}

// resetAll removes the config file, credentials, database, peasant-sync directory, and state directory.
func resetAll(cmd *cobra.Command, configPath string) error {
	// 1. Config file.
	if err := removeIfExists(configPath); err != nil {
		return fmt.Errorf("reset config: %w", err)
	}

	// 2. Credentials.
	if err := auth.ClearCredentialsFrom(configDirOverride(cmd)); err != nil {
		return fmt.Errorf("reset credentials: %w", err)
	}

	// 3. Database file.
	dbPath := string(defaults.ResolveDBFilePathWith(dataDirOverride(cmd)))
	// Its SQLite sidecars go too: a process killed mid-read (for example
	// `peasant sessions list | head`) leaves -wal/-shm behind, and a stale WAL
	// beside the next, fresh database could be replayed into it.
	for _, path := range []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"} {
		if err := removeIfExists(path); err != nil {
			return fmt.Errorf("reset database: %w", err)
		}
	}

	// 4. Peasant-sync directory (ingested transcripts + metadata).
	syncDir := filepath.Join(string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd))), "peasant-sync")
	if err := removeAllIfExists(syncDir); err != nil {
		return fmt.Errorf("reset peasant-sync: %w", err)
	}

	// 5. State directory (PID files), honoring --state-dir like the other
	// locations honor --data-dir and --config-dir.
	stateDir := string(defaults.ResolveStateDirPathWith(stateDirOverride(cmd)))
	if err := removeAllIfExists(stateDir); err != nil {
		return fmt.Errorf("reset state: %w", err)
	}

	fmt.Fprintf(os.Stderr, "Reset: cleaned config, credentials, database, peasant-sync, and state.\n")

	return nil
}

// removeIfExists removes a file. Missing file is not an error.
func removeIfExists(path string) error {
	err := os.Remove(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		fmt.Fprintf(os.Stderr, "  removed %s\n", path)
	}
	return nil
}

// removeAllIfExists removes a directory tree. Missing directory is not an error.
func removeAllIfExists(path string) error {
	_, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "  removed %s\n", path)
	return nil
}

// ftueDiscover runs the DISCOVER stage for each configured provider and returns
// typed provider inventory plus a flat session listing for display in the wizard.
// Errors are silenced — the wizard shows zero counts instead of failing.
// The optional spinner is updated with progress during discovery and git resolution.
//
// dbPath names the local analytics database. Compatible stored sessions and
// evidence are reused; a missing or unusable database resolves everything.
func ftueDiscover(ctx context.Context, configPath, dbPath string, spinner *discoverySpinner) (ftue.ProviderInventory, []ftue.SessionListing, kickstart.SubagentRelation) {
	inventory, sessions, subagents, err := discoverSessions(ctx, configPath, dbPath, spinner)
	if err != nil {
		return ftue.ProviderInventory{}, nil, nil
	}
	return inventory, sessions, subagents
}

// discoverSessions is the same scan for a caller that shows why it could not
// start, with any display of its progress.
func discoverSessions(ctx context.Context, configPath, dbPath string, progress discovery.ScanProgress) (ftue.ProviderInventory, []ftue.SessionListing, kickstart.SubagentRelation, error) {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return nil, nil, nil, err
	}
	// One open store answers both questions a scan asks of it: what it already
	// resolved from git, and what discovery already mined from the transcripts.
	db := openReusableStore(dbPath)
	var cache ingest.ClaudeEvidenceCache
	var known ingest.KnownSessionIndex
	if db != nil {
		defer db.Close()
		known = loadKnownSessionsFrom(ctx, db)
		evidence := &scanEvidenceCache{reader: db}
		if db.IsCurrent() {
			evidence.writePath = dbPath
		}
		cache = evidence
	}
	inventory, sessions, subagents := discovery.Scan(ctx, cfg, &ingest.OSFileSystem{}, &ingest.ExecGitResolver{},
		known, cache, progress)
	return inventory, sessions, subagents, ctx.Err()
}

// ftueDiscoverWith is the discovery core, with the filesystem, the git resolver,
// the store-recorded session index, and the transcript evidence cache injected.
// A non-empty index turns the per-session git resolution, the multi-second part
// of a scan, into a lookup for every session the store already holds and whose
// source has not changed. The evidence cache does the same for the transcript
// mining that links Claude teammate sessions. A nil cache mines every
// transcript again, which is slower but always correct.
//
// It returns three things, and the third is deliberately separate from the
// second: the provider inventory, the listing the picker and every later stage
// consume (ROOT sessions only), and the subagent relation over the whole
// discovered set. The relation resolves a parent row's child count, which the
// roots-only listing cannot answer on its own. It never widens the listing, so
// no subagent session becomes selectable or ingestable through it.
var _ discovery.ScanProgress = (*discoverySpinner)(nil)

func ftueDiscoverWith(
	ctx context.Context,
	cfg *config.Config,
	fs ingest.FileSystem,
	git ingest.GitResolver,
	known ingest.KnownSessionIndex,
	evidence ingest.ClaudeEvidenceCache,
	spinner *discoverySpinner,
) (ftue.ProviderInventory, []ftue.SessionListing, kickstart.SubagentRelation) {
	return discovery.Scan(ctx, cfg, fs, git, known, evidence, spinner)
}

// resolveListingOrigin turns discovery's typed origin evidence into the menu
// value the kickstart listing carries, checked directly with
// sessionorigin.Origin.Valid at this boundary rather than forwarded
// unchecked. An adapter that mined no evidence (every non-Claude adapter today)
// leaves the field empty; that resolves to the visible fail-safe Unknown,
// the same rule internal/store/writer.go applies before a session is ever
// persisted. Valid can only be false here if the classifier produced a token
// outside its own closed menu — a programming error, not a user one — and
// kickstart is best-effort discovery, so it fails safe to Unknown (never
// crashes the picker) rather than propagate a corrupt value.
func resolveListingOrigin(discovered sessionorigin.Origin) sessionorigin.Origin {
	return discovery.ResolveListingOrigin(discovered)
}

// filterRootSessions returns only root sessions (no subagents). This is what
// the picker LISTS and what every later stage consumes, so a subagent session
// is never selectable or ingestable on its own. The parent-to-subagent relation
// over the whole discovered set travels separately, so a listed parent can still
// report how many subagent sessions were found beneath it.
func filterRootSessions(discovered []ingest.DiscoveredSession) []ingest.DiscoveredSession {
	return discovery.FilterRootSessions(discovered)
}

// decodeClaudeSlugToPath decodes a Claude project slug to the real filesystem path.
// Delegates to ingest.DecodeClaudeSlug with an os.Stat-based directory checker.
func decodeClaudeSlugToPath(encoded string) string {
	return discovery.DecodeClaudeSlugToPath(encoded)
}

// shortenPath replaces the home directory prefix with "~" for display.
func shortenPath(path string) string {
	return discovery.ShortenPath(path)
}

// claudeSlugToProjectName converts a Claude project slug (e.g. "-Users-alice-GitHub-my-repo")
// to a human-readable name (e.g. "my-repo"). It mirrors the logic in the village's
// extractProjectDisplayName for the dash-delimited slug case.
func claudeSlugToProjectName(slug string) string {
	return discovery.ClaudeSlugToProjectName(slug)
}

// progressAdapter wraps ingest.ProgressState to satisfy ftue.ProgressSnapshot.
type progressAdapter struct {
	state *ingest.ProgressState
}

func (a *progressAdapter) Snapshot() map[string]ftue.StageProgress {
	raw := a.state.Snapshot()
	result := make(map[string]ftue.StageProgress, len(raw))
	for name, sp := range raw {
		result[string(name)] = ftue.StageProgress{
			Done:   sp.Done,
			Total:  sp.Total,
			Ended:  sp.Ended,
			HasErr: sp.HasErr,
		}
	}
	return result
}

// buildFTUEIngestRunner returns the IngestRunnerFunc the wizard's IngestPage calls
// after the user confirms import. The config is re-loaded at call time so it picks
// up the file the wizard just saved.
func buildFTUEIngestRunner(cmd *cobra.Command, configPath string) (ftue.IngestRunnerFunc, ftue.ProgressSnapshot) {
	runner, progress := buildFTUEIngestRunnerWithProgress(cmd, configPath)
	return runner, &progressAdapter{state: progress}
}

// buildFTUEIngestRunnerWithProgress constructs the retained runner together with
// the exact ProgressState it writes. Guided kickstart consumes the native state
// through its narrow ProgressSource boundary; the legacy wizard receives the
// compatibility adapter above. Both presentations therefore observe the same
// pipeline run rather than parallel counters.
func buildFTUEIngestRunnerWithProgress(cmd *cobra.Command, configPath string) (ftue.IngestRunnerFunc, *ingest.ProgressState) {
	progState := ingest.NewProgressState()
	return func(ctx context.Context, answers ftue.WizardAnswers) (imported *ftue.IngestResult, err error) {
		defer func() {
			err = ingest.ExplainDiskFull(&ingest.OSFileSystem{}, string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd))), err)
		}()

		// Suppress log output so it doesn't corrupt the TUI alt-screen.
		origLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
		defer slog.SetDefault(origLogger)

		cfg, err := loadCommandConfig(cmd, configPath)
		if err != nil {
			return nil, settingsError("", configPath, err)
		}

		// The same refusal the harvest command makes. The wizard cannot offer an
		// unsupported level, so reaching this means a configuration file already
		// carried one before the wizard ran; importing under it anyway would build
		// a store the user believes is protected and is not.
		if levelErr := checkIngestRedactionLevel(cfg, configPath, "peasant kickstart"); levelErr != nil {
			return nil, levelErr
		}

		fs := &ingest.OSFileSystem{}
		git := &ingest.ExecGitResolver{}

		sources := ftueSources(cfg, answers)

		outputPath := cfg.Output.BasePath
		if outputPath == "" {
			outputPath = string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd)))
		}
		resolvedOutput, err := ingest.NewResolvedPath(outputPath)
		if err != nil {
			return nil, fmt.Errorf("resolve output path: %w", err)
		}

		staleness := cfg.StalenessWindow()

		// Map selected sessions to AllowedSessionIDs filter, expanding
		// parent sessions to include their subagent children.
		allowedIDs := kickstartAllowedSessionIDs(answers)

		pipelineCfg := ingest.PipelineConfig{
			Sources:            sources,
			OutputDir:          resolvedOutput,
			StalenessThreshold: staleness,
			Parallelism:        0,
			Write:              cfg.Write,
			// Always on: the pipeline stores the run's profile with its audit row.
			IndexProfiler:     &ingest.IndexProfiler{},
			Progress:          progState,
			AllowedSessionIDs: allowedIDs,
			// The wizard's allowlist is the user's selection.
			AllowedSessionIDsIsSelection: true,
		}

		// Open DB and wire analytics stages.
		dataDir := string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd)))
		if err := os.MkdirAll(dataDir, defaults.PrivateDirPerm); err != nil {
			return nil, fmt.Errorf("create data directory: %w", err)
		}
		generationOptions, generationErr := generationStoreOptions(string(resolvedOutput))
		if generationErr != nil {
			return nil, generationErr
		}
		dbPath := string(defaults.ResolveDBFilePathWith(dataDirOverride(cmd)))
		// Kickstart upgraded the store before discovery; this check is a
		// no-op then, and it covers a runner started any other way.
		if err := ensureStoreCurrentPlain(cmd, dbPath, storeEntryModeFor(cmd)); err != nil {
			return nil, err
		}
		db, err := store.Open(dbPath, generationOptions...)
		if err != nil {
			return nil, fmt.Errorf("open analytics store: %w", err)
		}
		defer db.Close()
		pipelineCfg.Validator = db

		pipelineOpts := append(db.PipelineOptions(),
			ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
			ingest.WithAnalyzer(metrics.NewEngineWithModels(db, db)),
			ingest.WithClassifier(metrics.NewClassifierAnnotator(db, db)),
			ingest.WithLogger(db),
			ingest.WithIndexLogger(db),
			// A session's commits are part of its identity, not an optional
			// extra: they are what links a transcript to the pull requests it
			// produced. Every ingest path detects them unless a caller
			// explicitly opts out, so onboarding cannot publish a session
			// without the evidence that makes it reachable from its PR.
			ingest.WithGitDiffAnalyzer(ingest.NewExecGitDiffAnalyzer()),
		)

		// Automatically assign ownership of the sessions onboarding writes when
		// this computer is already signed in. The wizard asks no ownership
		// question: it runs in an alt-screen, so the one-time prompt belongs to
		// the standalone sign-in command only. Reuse the harvest claimer wiring
		// so a real credential read failure is reported instead of silently
		// disabling ownership.
		claimer, claimErr := automaticSessionClaimer(ctx, configDirOverride(cmd), db)
		if claimErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: local ownership claim is off for onboarding: %v\n", claimErr)
		} else if claimer != nil {
			pipelineOpts = append(pipelineOpts, ingest.WithSessionClaimer(claimer))
		}

		pipelineOpts = append(pipelineOpts, ingest.WithRunLock(filepath.Join(string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd))), ingest.RunLockFileName)))
		pipeline, err := ingest.NewPipeline(fs, git, ingest.DefaultAdapterRegistry, pipelineCfg, pipelineOpts...)
		if err != nil {
			return nil, fmt.Errorf("create pipeline: %w", err)
		}
		// What the store holds before the run decides whether a session that is
		// still being written counts as new or updated.
		storedBefore, err := db.ReadableSessionIDs(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the sessions the local store already holds: %w; the import did not start and nothing was changed; fix the store error above and retry", err)
		}
		result, err := pipeline.Run(ctx)
		if err != nil {
			return nil, fmt.Errorf("pipeline failed: %w", err)
		}
		if result.CutShort {
			// Its counts include what the stop cut short, so they are not shown.
			return nil, fmt.Errorf("the import was stopped before every session was in: %w; what it stored stays, and importing again brings in the rest", context.Cause(ctx))
		}

		return kickstartIngestResult(result, func(id ingest.SessionID) bool { return storedBefore[id.String()] }), nil
	}, progState
}

// kickstartIngestResult is the wizard's view of a pipeline run. Sessions the
// selection excluded are carried as their own count so the wizard's totals
// add up. existed says whether the store held a session's transcript before the
// run.
func kickstartIngestResult(result *ingest.PipelineResult, existed func(ingest.SessionID) bool) *ftue.IngestResult {
	s, written := result.Summary, result.Written(existed)
	view := &ftue.IngestResult{
		New:                 written.New,
		Updated:             written.Updated,
		Unchanged:           written.Unchanged,
		ExcludedBySelection: s.ExcludedBySelection,
		Errors:              s.Errors,
		DiskFull:            result.DiskFull(),
		Duration:            result.Duration,
		ProviderCounts:      aggregateProviderCounts(result.Sessions, existed),
		Diagnostics:         append([]ingest.DiagnosticEntry(nil), result.Diagnostics...),
		CensusReported:      true,
	}
	if result.CensusStored {
		view.Census = result.Census
	}
	return view
}

// kickstartAllowedSessionIDs preserves the difference between unrestricted
// legacy wizard input and a committed selected-mode policy that currently
// matches no discovered sessions. Pipeline uses nil to mean allow all, so the
// latter must cross this adapter as an allocated empty set.
func kickstartAllowedSessionIDs(answers ftue.WizardAnswers) map[ingest.SessionID]bool {
	allowed := expandAllowedSessionIDs(answers.EffectiveSelectedSessions())
	if allowed == nil && (answers.SelectionMode == config.SelectionModeSelected ||
		hasRestrictedProviderSelection(answers.ProviderSelections)) {
		return map[ingest.SessionID]bool{}
	}
	return allowed
}

func hasRestrictedProviderSelection(selections []ftue.ProviderSelection) bool {
	for _, selection := range selections {
		if !selection.ImportAll {
			return true
		}
	}
	return false
}

// ftueSources builds the pipeline source map from config, filtered by the wizard's
// per-provider selections.
func ftueSources(cfg *config.Config, answers ftue.WizardAnswers) map[defaults.Harness]ingest.SourceConfig {
	all := buildSourceConfigs(cfg)

	if len(answers.ProviderSelections) == 0 {
		// No provider selections — run the full source set.
		return all
	}

	// Build a set of selected provider strings for fast lookup.
	selected := make(map[string]bool, len(answers.ProviderSelections))
	for _, ps := range answers.ProviderSelections {
		selected[ps.Harness] = true
	}

	filtered := make(map[defaults.Harness]ingest.SourceConfig, len(all))
	for provider, src := range all {
		if selected[provider.String()] {
			filtered[provider] = src
		}
	}
	return filtered
}

// aggregateProviderCounts builds per-provider new/updated counts from session results,
// skipping errored sessions.
func aggregateProviderCounts(sessions []ingest.SessionResult, existed func(ingest.SessionID) bool) []ftue.ProviderIngestCount {
	providerMap := map[string]*ftue.ProviderIngestCount{}
	for _, sr := range sessions {
		if sr.Failure() != nil {
			continue
		}
		name := schema.HarnessDisplayName(sr.Harness)
		pc, ok := providerMap[name]
		if !ok {
			pc = &ftue.ProviderIngestCount{Harness: name}
			providerMap[name] = pc
		}
		switch sr.WrittenStatus(existed) {
		case ingest.DiffNew:
			pc.New++
		case ingest.DiffUpdated:
			pc.Updated++
		}
	}
	var counts []ftue.ProviderIngestCount
	for _, pc := range providerMap {
		if pc.New > 0 || pc.Updated > 0 {
			counts = append(counts, *pc)
		}
	}
	sort.Slice(counts, func(i, j int) bool {
		return counts[i].Harness < counts[j].Harness
	})
	return counts
}

// expandAllowedSessionIDs builds the AllowedSessionIDs map from selected sessions,
// expanding each parent session to include its subagent child session IDs.
// Returns nil when no sessions are selected (nil means "allow all" in the pipeline).
func expandAllowedSessionIDs(selected []ftue.SessionListing) map[ingest.SessionID]bool {
	return discovery.ExpandAllowedSessionIDs(selected)
}

// buildChildMap builds a mapping from parent session ID to child session IDs
// from the full (unfiltered) discovery results.
func buildChildMap(discovered []ingest.DiscoveredSession) map[string][]string {
	return discovery.BuildChildMap(discovered)
}
