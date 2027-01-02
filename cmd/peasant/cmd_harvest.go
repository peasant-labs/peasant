package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/selectionfilter"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/tui/ingestprogress"
	"github.com/spf13/cobra"
)

// checkIngestRedactionLevel refuses an import whose configured redaction level
// this version cannot apply.
//
// Importing under an unsupported level is refused rather than silently downgraded
// because the stored transcript is what every later publish is built from: a user
// who believes their code identifiers were anonymised at import time would
// otherwise accumulate a store that was never protected, and find out only if
// they read the published result.
//
// No supported level redacts while ingest writes. That is the deferred redaction
// model: transcripts are stored as recorded, and redaction happens on the way
// out. Only the removed maximum level ever redacted at import - which is also why
// re-introducing a level that does needs the host slug written to the directory,
// the database row, and the metadata file to be made consistent first, since
// redacting the slug while the directory keeps the real one is what made affected
// repositories permanently unpublishable.
//
// Both the harvest command and the kickstart wizard check here, so there is one
// place that decides and one place a future level has to be taught about.
func checkIngestRedactionLevel(cfg *config.Config, cfgPath, operation string) error {
	if config.RedactionLevelSupported(cfg.Redaction.Level) {
		return nil
	}
	return &config.UnsupportedRedactionLevelError{
		Level:     cfg.Redaction.Level,
		Source:    configSourceDescription(cfgPath),
		Operation: operation,
		Step:      "before any transcript was read or written",
		Impact:    "Nothing was imported and nothing already imported was changed.",
	}
}

// harvestMode controls which pipeline stages are executed.
type harvestMode int

const (
	// harvestAll runs the full pipeline: logs + index (default).
	harvestAll harvestMode = iota
	// harvestLogsOnly extracts transcripts to peasant-sync/ without DB operations.
	harvestLogsOnly
	// harvestIndexOnly populates the DB from existing peasant-sync/ files.
	harvestIndexOnly
)

// harvestFlags holds all CLI flags shared across harvest subcommands.
type harvestFlags struct {
	sourceHarness  string
	sourcePath     string
	outputPath     string
	dryRun         bool
	force          bool
	all            bool
	includeActive  bool
	verbose        bool
	debug          bool
	jsonOutput     bool
	detectCommits  bool
	refreshCommits bool
	profileIndex   bool
	sessionIDs     []string
	since          string
	noRelated      bool
	project        string
	// knownSources is set by `peasant open` only, for a session it found without
	// an id lookup. No flag sets it.
	knownSources map[ingest.SessionID]ingest.KnownSource
}

// BuildHarvestCommand constructs the harvest command with logs/index subcommands.
// "ingest" is registered as a silent alias for backward compatibility.
func BuildHarvestCommand() *cobra.Command {
	return buildHarvestCommand(&ingest.OSFileSystem{})
}

func buildHarvestCommand(filesystem ingest.FileSystem) *cobra.Command {
	var flags harvestFlags

	cmd := &cobra.Command{
		Use:     "harvest",
		Aliases: []string{"ingest"},
		Short:   "Harvest AI coding agent transcripts",
		Long:    "Discover, normalize, and store AI coding agent transcripts.\nUse 'harvest logs' for file extraction only, or 'harvest index' for DB population only.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHarvest(cmd, harvestAll, &flags, filesystem)
		},
	}

	registerHarvestFlags(cmd, &flags, harvestAll)

	// Subcommand: harvest logs — file extraction only (no DB).
	logsCmd := &cobra.Command{
		Use:   "logs",
		Short: "Extract transcripts to peasant-sync/ (no database)",
		Long:  "Discover and copy AI agent transcripts to the local peasant-sync/ directory without populating the analytics database.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHarvest(cmd, harvestLogsOnly, &flags, filesystem)
		},
	}
	registerHarvestFlags(logsCmd, &flags, harvestLogsOnly)
	cmd.AddCommand(logsCmd)

	// Subcommand: harvest index — DB population from existing files.
	indexCmd := &cobra.Command{
		Use:   "index",
		Short: "Populate database from existing peasant-sync/ files",
		Long: "Read transcripts already in peasant-sync/ and populate the SQLite analytics database (indexing, metrics, annotations).\n" +
			"By default, select sessions with stale indexer revisions. Use --source-harness, --session, and --since to narrow the selection, or --force to re-process matching current sessions.\n" +
			"Use --all to rebuild a lost or damaged database from the files in peasant-sync/. --all clears these filters and implies --force. Saved discovery selection does not restrict stored-session maintenance. No --source-path is required.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHarvest(cmd, harvestIndexOnly, &flags, filesystem)
		},
	}
	registerHarvestFlags(indexCmd, &flags, harvestIndexOnly)
	cmd.AddCommand(indexCmd)

	// Subcommand: harvest verify — checks database schema integrity.
	var verifyVerbose, verifyContent, verifyRepair bool
	verifyCmd := &cobra.Command{
		Use:   "verify",
		Short: "Verify database schema integrity",
		Long:  "Checks that the SQLite database has the expected schema (all tables and key columns).",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runVerify(cmd, verifyVerbose, verifyContent, verifyRepair)
		},
	}
	verifyCmd.Flags().BoolVar(&verifyVerbose, "verbose", false, "Show sample data from each table")
	verifyCmd.Flags().BoolVar(&verifyContent, "content", false, "Verify session content objects and the search index")
	verifyCmd.Flags().BoolVar(&verifyRepair, "repair", false, "Mark content corruptions found by --content for the repair activation (requires --content)")
	cmd.AddCommand(verifyCmd)

	return cmd
}

// registerHarvestFlags registers the appropriate flags for the given harvest mode.
func registerHarvestFlags(cmd *cobra.Command, flags *harvestFlags, mode harvestMode) {
	// Common flags for all modes.
	cmd.Flags().BoolVar(&flags.dryRun, "dry-run", false, "Show what would be processed without writing")
	cmd.Flags().BoolVar(&flags.force, "force", false, "Force re-process sessions that match current filters")
	allHelp := "Process ALL sessions (clears filters, implies --force)"
	if mode == harvestIndexOnly {
		allHelp = "Process ALL sessions (clears filters, implies --force; rebuilds a lost database from peasant-sync/)"
	}
	cmd.Flags().BoolVar(&flags.all, "all", false, allHelp)
	cmd.Flags().BoolVar(&flags.verbose, "verbose", false, "Show the full report, with file-level detail")
	cmd.Flags().BoolVar(&flags.debug, "debug", false, "Show debug-level logging")
	_ = cmd.Flags().MarkHidden("debug")
	cmd.Flags().BoolVar(&flags.jsonOutput, defaults.JSONFlagName, false, "Output as JSON instead of human-readable")
	cmd.Flags().StringSliceVar(&flags.sessionIDs, "session", nil, "Filter to specific session IDs (repeatable, comma-separated)")
	cmd.Flags().BoolVar(&flags.noRelated, "no-related", false, "Process only the named sessions. By default a session-scoped run also processes each named session's child sessions and its ancestors that are not recorded yet.")
	cmd.Flags().StringVar(&flags.since, "since", "", "Only sessions newer than this ("+timeFilterHelp+")")
	cmd.Flags().StringVar(&flags.outputPath, "output", "", "Override output base path")

	harnesses := make([]string, 0, len(ingest.DefaultAdapterRegistry))
	for harness := range ingest.DefaultAdapterRegistry {
		harnesses = append(harnesses, string(harness))
	}
	sort.Strings(harnesses)
	harnessList := strings.Join(harnesses, ", ")
	if mode == harvestIndexOnly {
		cmd.Flags().StringVar(&flags.sourceHarness, "source-harness", "", "Filter stored sessions by harness ("+harnessList+"; cleared by --all)")
	} else {
		// Native source overrides are relevant only for logs and all modes.
		cmd.Flags().StringVar(&flags.sourceHarness, "source-harness", "", "Limit discovery to one harness, using its configured or default path ("+harnessList+")")
		cmd.Flags().StringVar(&flags.sourcePath, "source-path", "", "Override source paths for the harness (replaces config, not additive)")
		cmd.Flags().BoolVar(&flags.includeActive, "include-active", true, "Deprecated compatibility flag; active sessions are processed by default")
	}
	// --harness is the same flag under the name every message uses. Both names
	// are accepted, resolve to one value, and neither is deprecated.
	cmd.Flags().StringVar(&flags.sourceHarness, "harness", "", "Alias for --source-harness")

	// Detect-commits flag (relevant for index and all modes).
	if mode != harvestLogsOnly {
		cmd.Flags().BoolVar(&flags.detectCommits, "detect-commits", true, "Detect and store git commits linked to each session")
		cmd.Flags().BoolVar(&flags.profileIndex, "profile-index", false, "Print the run's timing profile (it is stored after every run either way)")
	}
	// The unchanged-session commit refresh is a harvest-run behavior. logs has
	// no store to write, and index does not take this path, so neither accepts
	// the flag.
	if mode == harvestAll {
		cmd.Flags().Var((*folderFlag)(&flags.project), harvestProjectFlag, "harvest only this project's sessions. Use . for the folder you're in.")
		cmd.Flags().BoolVar(&flags.refreshCommits, "refresh-commits", false, "For a named unchanged session, refresh its commit rows without re-extracting or re-indexing")
	}
}

// BuildIngestCommand returns BuildHarvestCommand for backward compatibility.
// The "ingest" alias is handled by cobra's Aliases field.
var BuildIngestCommand = BuildHarvestCommand

// runHarvest is the shared implementation for all harvest modes.
// countIndexFailures counts SESSIONS the INDEX stage could not index, not log
// rows.
//
// These are not pipeline errors: the import succeeded and the session is stored.
// What failed is the step that makes it readable, so a run reporting only
// "0 errors" is telling the truth about the wrong thing.
//
// One session can produce SEVERAL log rows in one run - the drain loop and the
// stale-index sweep each record an attempt - so counting rows over-reports.
// A single session can otherwise be reported as multiple import failures when
// both indexing paths record a failed attempt. The warning count must agree with
// the session summary rather than count implementation-level log rows.
//
// A session that fails one attempt and SUCCEEDS on another is not a failure at
// all, so a later success clears an earlier error. That sequence is reachable:
// the drain loop can lose what the sweep then resolves. Completion is the
// shared ingest.IndexOutcomeCompleted rule: only indexed and reindexed end
// with entries. A fallback row is a routing diagnostic emitted before
// indexing, so it clears nothing; skipped ends without entries and without an
// error, so it is neither a completion nor a failure.
func countIndexFailures(log []ingest.IndexLogEntry) int {
	return len(ingest.FailedIndexSessions(log))
}

func runHarvest(cmd *cobra.Command, mode harvestMode, flags *harvestFlags, filesystem ingest.FileSystem) error {
	err := runHarvestWith(cmd, mode, flags, filesystem, outputHarvest)
	// A scope miss is a refusal, not a session failure: its message is the whole
	// output, so it goes to stderr once and nothing is printed through the
	// summary. Cobra must not repeat it, and the exit is non-zero. Where the
	// lookup searched is shown when details were asked for.
	var scopeErr *ingest.SessionScopeError
	if errors.As(err, &scopeErr) {
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		if flags.verbose || flags.jsonOutput {
			fmt.Fprintln(cmd.ErrOrStderr(), scopeErr.Error())
		} else {
			fmt.Fprintln(cmd.ErrOrStderr(), scopeErr.Short())
		}
	}
	var canceled *harvestCanceledError
	if errors.As(err, &canceled) {
		return stopped(cmd.ErrOrStderr(), canceled.stoppedBy, "what was indexed so far is kept. run `peasant harvest` to continue")
	}
	return err
}

// harvestCommandName is the words the user typed for this run, used only to
// render a scope miss and the stored-but-unreadable warning.
func harvestCommandName(mode harvestMode) string {
	switch mode {
	case harvestLogsOnly:
		return "harvest logs"
	case harvestIndexOnly:
		return "harvest index"
	default:
		return "harvest"
	}
}

// harvestReport consumes one committed harvest execution. The harvest command
// prints its summary; `peasant open` reads the outcome of its one session.
type harvestReport func(cmd *cobra.Command, execution harvestExecution, options harvestOutputOptions) error

// runHarvestWith runs one harvest through the production wiring and hands the
// committed execution to report.
func runHarvestWith(cmd *cobra.Command, mode harvestMode, flags *harvestFlags, filesystem ingest.FileSystem, report harvestReport) (err error) {
	// The run's start names its log file (harvest--<unix>.log).
	startedAt := time.Now()
	ctx, stopWith := stoppable(cmd.Context())
	defer stopWith(context.Canceled)
	cancelOperation := func() { stopWith(&ask.InterruptedError{Signal: os.Interrupt}) }
	// A stop can also end the run inside a step of its own, such as opening the store.
	defer func() {
		var canceled *harvestCanceledError
		if ctx.Err() != nil && errors.Is(err, context.Canceled) && !errors.As(err, &canceled) {
			err = harvestCancellationError(err, context.Cause(ctx))
		}
	}()
	if err := ctx.Err(); err != nil {
		cmd.SilenceUsage = true
		return harvestCancellationError(err, context.Cause(ctx))
	}
	if mode == harvestAll {
		if err := checkHarvestProjectFlags(cmd, flags); err != nil {
			cmd.SilenceUsage = true
			return err
		}
	}
	// resolveConfigPath, not the raw flag: reading --config directly returns its
	// default when unset, so --config-dir was ignored and this command read a
	// DIFFERENT configuration than the one the user pointed at - including its
	// redaction level, which this command is one of the surfaces that must refuse.
	configPath := resolveConfigPath(cmd)

	// 1. Construct real dependencies.
	fs := filesystem
	git := &ingest.ExecGitResolver{}
	var project *harvestProject
	if flags.project != "" {
		if project, err = newHarvestProject(ctx, git, flags.project); err != nil {
			cmd.SilenceUsage = true
			return err
		}
	}

	var nativeHarness *defaults.Harness
	if mode != harvestIndexOnly && flags.sourceHarness != "" && flags.sourcePath == "" {
		provider, err := resolveHarnessFlag(flags.sourceHarness)
		if err != nil {
			return err
		}
		nativeHarness = &provider
	}

	// 2. Load config.
	cfg, err := loadRunConfigForHarnessOnly(cmd, configPath, flags.dryRun, nativeHarness)
	if err != nil {
		cmd.SilenceUsage = true
		return settingsError(config.NothingHarvested, configPath, err)
	}

	// Refuse before touching anything, including in --dry-run: a dry run that
	// reported what it would import would be describing an import this version
	// will not perform.
	if levelErr := checkIngestRedactionLevel(cfg, configPath, "peasant "+cmd.Name()); levelErr != nil {
		cmd.SilenceUsage = true
		return levelErr
	}
	// A real run writes the store and its run lock in the data dir: refuse an
	// unwritable one before discovery, with the same error every writing
	// command gives, instead of SQLite's after the work.
	if !flags.dryRun {
		if err := refuseUnwritableDataDir(cmd); err != nil {
			cmd.SilenceUsage = true
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		cmd.SilenceUsage = true
		return harvestCancellationError(err, context.Cause(ctx))
	}

	// Notify the user when no config file exists.
	if notice := noSettingsNotice(cmd, configPath); notice != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}

	// 3. An index selector does not override or discover native source paths.
	// Validate even when --all clears the selector, so misspelled harnesses fail.
	var indexHarness *ingest.Harness
	if mode == harvestIndexOnly {
		if flags.sourceHarness != "" {
			harness, err := resolveHarnessFlag(flags.sourceHarness)
			if err != nil {
				return err
			}
			if !flags.all {
				indexHarness = &harness
			}
		}
	} else {
		if flags.sourcePath != "" && flags.sourceHarness == "" {
			return fmt.Errorf("--source-path requires --source-harness")
		}
		if flags.sourceHarness != "" {
			provider, err := resolveHarnessFlag(flags.sourceHarness)
			if err != nil {
				return err
			}
			if flags.sourcePath != "" {
				resolved, err := ingest.NewResolvedPath(flags.sourcePath)
				if err != nil {
					return fmt.Errorf("resolve source path: %w", err)
				}
				applySourceOverride(cfg, provider, resolved)
			}
			// The named harness is the sole discovery source regardless of
			// whether its path came from config, defaults, or the flag, and the
			// only harness whose stored sessions this run maintains.
			isolateSourceHarness(cfg, provider)
			indexHarness = &provider
		}
	}

	outputDir := cfg.Output.BasePath
	if flags.outputPath != "" {
		outputDir = flags.outputPath
	}
	if outputDir == "" {
		return fmt.Errorf("no output path configured: set output.basePath in %s or use --output flag", defaults.Config.FileName)
	}
	resolvedOutput, err := ingest.NewResolvedPath(outputDir)
	if err != nil {
		return fmt.Errorf("resolve output path %q: %w", outputDir, err)
	}

	// 4. Use the canonical adapter registry shared with kickstart and web ingest.
	adapters := ingest.DefaultAdapterRegistry

	// 5. Build source configs from config.
	sources := buildSourceConfigsTo(cfg, cmd.ErrOrStderr())

	// 6. Build pipeline config.
	staleness := cfg.StalenessWindow()

	// --all implies --force and --include-active, and clears all session filters.
	force := flags.force || flags.all
	if flags.all {
		flags.includeActive = true
	}

	progState := ingest.NewProgressState()

	// For index-only mode, use the existing Reindex code path.
	reindex := mode == harvestIndexOnly

	// The profiler is always on: the pipeline stores its stage totals with the
	// run's audit row. --profile-index decides whether it is also printed, and
	// only then adds the per-annotation-result breakdown the printout shows.
	indexProfiler := &ingest.IndexProfiler{AnnotationResultDetail: flags.profileIndex}

	pipelineCfg := ingest.PipelineConfig{
		Sources:            sources,
		OutputDir:          resolvedOutput,
		Force:              force,
		RefreshCommits:     flags.refreshCommits,
		IncludeActive:      flags.includeActive,
		StalenessThreshold: staleness,
		DryRun:             flags.dryRun,
		Reindex:            reindex,
		RebuildAll:         reindex && flags.all,
		Harness:            indexHarness,
		Parallelism:        0, // 0 = auto (runtime.NumCPU())
		Write:              cfg.Write,
		IndexProfiler:      indexProfiler,
		Progress:           progState,
	}

	// 6b. A session-scoped run builds a scope (unless --all clears filters). The
	// scope owns the cohort: setting AllowedSessionIDs beside it is refused by
	// the pipeline, because two narrowings can disagree.
	if flags.noRelated && (len(flags.sessionIDs) == 0 || flags.all) {
		cmd.SilenceUsage = true
		return fmt.Errorf("--no-related was given, but it changes only a session-scoped run; where: the harvest command in cmd/peasant/cmd_harvest.go; when: before any session was looked up; impact: nothing was harvested, and the flag would otherwise be silently ignored; fix: add --session <id>, or remove --no-related")
	}
	if !flags.all && len(flags.sessionIDs) > 0 {
		ids := make([]ingest.SessionID, 0, len(flags.sessionIDs))
		for _, raw := range flags.sessionIDs {
			sid, err := ingest.NewSessionID(raw)
			if err != nil {
				return fmt.Errorf("invalid session ID %q: %w", raw, err)
			}
			ids = append(ids, sid)
		}
		related := ingest.RelatedInclude
		if flags.noRelated {
			related = ingest.RelatedExclude
		}
		scope, err := ingest.NewSessionScope(ids, related)
		if err != nil {
			return err
		}
		pipelineCfg.Scope = &scope
		pipelineCfg.KnownSources = flags.knownSources
		pipelineCfg.Command = harvestCommandName(mode)
		pipelineCfg.CommandPrefix = clicommand.Prefix(commandBinding(cmd))
		// A named harness filters the scope by name, so a stored session under
		// another harness is a stated miss instead of a disabled source.
		if flags.sourceHarness != "" {
			harness, err := resolveHarnessFlag(flags.sourceHarness)
			if err != nil {
				return err
			}
			pipelineCfg.Harness = &harness
		}
	}

	// 6c. Wire --since flag into Since (unless --all clears filters).
	if !flags.all && flags.since != "" {
		cutoff, err := parseSinceDuration(flags.since)
		if err != nil {
			return err
		}
		pipelineCfg.Since = &cutoff
	}

	// 7. Count custom patterns before the dry-run branch (visible in both modes).
	customPatternCount := len(cfg.Redaction.CustomPatterns)

	// 8. Build pipeline options based on harvest mode.
	var pipelineOpts []ingest.PipelineOption

	// Logs-only mode skips all DB operations.
	skipDB := mode == harvestLogsOnly

	// A forecast on a fresh install has nothing to inspect and must create
	// nothing, so it runs without a store and reports what a first harvest would
	// do. Refusing here instead would answer "what would happen?" with an error
	// on exactly the install where the answer matters most. The refusal on a
	// missing database belongs to `peasant push --dry-run`, which forecasts an
	// upload of recorded sessions that cannot exist yet.
	//
	// Every other forecast keeps the read-only path and its refusals unchanged:
	// an existing file, a live write-ahead log, and a database that needs
	// migration all still stop the run rather than guess at stored state.
	if !skipDB && flags.dryRun {
		_, absent, err := runStoreIsAbsent(cmd)
		if err != nil {
			cmd.SilenceUsage = true
			return err
		}
		if absent {
			skipDB = true
			// The real run opens a store that keeps managed generations, so the
			// forecast uses the versions that run will use.
			pipelineOpts = append(pipelineOpts, ingest.WithHarvesterVersions(ingest.GenerationTargets(ingest.HarvesterVersionRegistry)))
			// The notice says HOW the forecast decides, not what it will
			// decide. With no stored row each session is classified from the
			// stored artifacts under the output tree, so on a tree that still
			// holds an earlier harvest the report says unchanged or updated, and
			// a notice that promised "new" would contradict the report printed
			// under it.
			fmt.Fprintln(cmd.ErrOrStderr(), "nothing is stored yet. a session with no saved copy on disk counts as new.")
		}
	}

	// Upgrade a store that is behind BEFORE the renderer mounts. The upgrade
	// prints its plan, may ask a question, and reports its steps on the
	// terminal; a mounted renderer redraws over all three, so the prompt could
	// be erased while a person is answering it. Here the terminal is not owned
	// yet, so the upgrade uses its normal terminal flow. The store open below
	// then finds a current store, and it refuses to write anything if it does
	// not (storeUpgradeProgressMounted).
	if !skipDB && !flags.dryRun {
		dbPath := string(defaults.ResolveDBFilePathWith(dataDirOverride(cmd)))
		if err := ensureStoreCurrent(cmd, dbPath, storeEntryModeFor(cmd)); err != nil {
			return fmt.Errorf("open analytics store: %w", err)
		}
	}

	// Build and start the progress renderer before the store opens, so the
	// one-time upgrade pass and the store open are visible as stage activity
	// rather than a frozen terminal. The renderer reads progState; every stage,
	// including RECOVER, reports through it.
	renderer := newProgressProgram(cmd.ErrOrStderr(), progState, animation.IngestAnimation(), cancelOperation)
	renderer.cfg, renderer.detailed = cfg, flags.verbose
	if flags.jsonOutput {
		renderer.isTTY = false
		renderer.input = nil
	}
	var restoreLogger func()
	if renderer.IsTTY() {
		orig := slog.Default().Handler()
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
		restoreLogger = func() { slog.SetDefault(slog.New(orig)) }
	} else if flags.verbose {
		// The full report also has what a run repairs on its way.
		defer slog.SetLogLoggerLevel(slog.SetLogLoggerLevel(slog.LevelDebug))
	}
	stopProgress := func() {
		// Early store/rebuild failures return before executeHarvest can finish
		// the renderer. Join it here too, so the command's error is printed
		// only after the terminal is released. Finish is idempotent when the
		// pipeline already supplied its own final outcome.
		outcome := ingestprogress.FinalFailed
		if ctx.Err() != nil {
			outcome = ingestprogress.FinalCanceled
		}
		renderer.Finish(ingestprogress.FinalMsg{At: time.Now(), Snapshot: progState.Snapshot(), Outcome: outcome})
		renderer.Wait()
		renderer.Clear()
		if restoreLogger != nil {
			restoreLogger()
			restoreLogger = nil
		}
	}
	defer stopProgress()
	go renderer.Run(ctx)

	// Finish any writes an earlier build left half-applied, before the store
	// opens. The pass reads only the filesystem, opens no store, and reports
	// through the RECOVER stage; its summary line prints after the renderer
	// clears.
	var upgradeResult ingest.UpgradeResult
	if !flags.dryRun {
		upgradeResult = ingest.RunUpgradePass(fs, string(resolvedOutput), progState)
	}

	// The store, when this run opens one, is what the saved selection reads to
	// place an already-stored session on the branch the setup tree lists it under.
	var storedSessions ingest.KnownSessionIndex
	// What the store holds with a transcript before the run writes anything.
	var heldBefore map[string]bool
	if !skipDB {
		db, err := openRunStore(cmd, flags.dryRun, string(resolvedOutput), cfg.Write, storeUpgradeProgressMounted)
		if err != nil {
			if err = ingest.ExplainDiskFull(fs, string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd))), err); ingest.DiskFull(err) {
				cmd.SilenceUsage = true
				return diskFullError(err)
			}
			return fmt.Errorf("open analytics store: %w", err)
		}
		defer db.Close()
		// Index-health gate at harvest start: when a prior untrusted delete
		// set the rebuild flag, rebuild before any harvest work so the flag
		// keeps the state crash-safe. Skipped on dry runs, which must not
		// write.
		if !flags.dryRun {
			// A flagged index is rebuilt before any harvest work. The rebuild
			// reports through the same upgrade step events as the explicit
			// upgrade. The renderer inserts these lines above its live block,
			// or writes plain lines directly when no terminal is mounted.
			searchPrinter := newStoreUpgradeLinePrinter(renderer)
			if _, err := db.EnsureSearchIndexHealthyWithProgress(ctx, searchPrinter.event); err != nil {
				return fmt.Errorf("heal the flagged search index: %w", err)
			}
		}
		known := loadKnownSessionsFrom(ctx, db)
		storedSessions = known
		if project != nil {
			project.known, project.saved = known, db
		}
		if !flags.dryRun {
			// Only the counts of the report need it, so a failure keeps the
			// run's own counts.
			if heldBefore, err = db.ReadableSessionIDs(ctx); err != nil {
				heldBefore = nil
			}
		}
		pipelineCfg.Validator = db
		pipelineOpts = append(pipelineOpts, db.PipelineOptions()...)
		pipelineOpts = append(pipelineOpts,
			ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
		)
		if !flags.dryRun {
			pipelineOpts = append(pipelineOpts,
				ingest.WithAnalyzer(metrics.NewEngineWithModels(db, db)),
				ingest.WithClassifier(metrics.AutomaticAnnotations(db, db)),
				ingest.WithLogger(db),
				ingest.WithIndexLogger(db),
			)
		}
		// An empty database beside a peasant-sync/ that already holds saved
		// sessions means the database was lost. A harvest now would read the
		// harness sources again and overwrite the saved copies, so point the
		// user at the rebuild first. Detection counts nothing: one bounded
		// session count and one bounded tree probe. Never on a fresh install
		// (no tree), never when the database has rows.
		if mode == harvestAll && !flags.dryRun {
			if count, countErr := db.CountSessionsFiltered(ctx, store.SessionListFilter{}); countErr == nil && count == 0 && ingest.RetainedTreeHoldsSessions(fs, string(resolvedOutput)) {
				fmt.Fprintln(renderer, "notice: The database is empty, but peasant-sync/ already holds saved sessions. Run `peasant harvest index --all` first to rebuild the database from them. A harvest now reads the harness sources again and overwrites the saved copies.")
			}
		}
		// Automatic ownership follows the signed-in account. It is drawn from
		// the same store the run writes, and it claims only what this run
		// wrote at the end. A signed-out run and the logs-only path attach
		// nothing; a dry run never reaches the claim.
		if !flags.dryRun {
			claimer, claimErr := automaticSessionClaimer(ctx, configDirOverride(cmd), db)
			if claimErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: local ownership claim is off for this run: %v\n", claimErr)
			} else if claimer != nil {
				pipelineOpts = append(pipelineOpts, ingest.WithSessionClaimer(claimer))
			}
			// An installation that was already signed in never saw the sign-in
			// prompt. On an interactive harvest, point it at `peasant user claim`
			// once per local owner and account scope. `open` runs this harvest
			// internally with muted writers, so it announces after its own run.
			if cmd.Name() != openCommandName {
				if noticeErr := announceUnclaimedClaimOnCommand(cmd, db, configDirOverride(cmd), stateDirOverride(cmd)); noticeErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: local ownership notice was not shown: %v\n", noticeErr)
				}
			}
		}
	}

	// 6d. Saved selection scopes native discovery, not stored maintenance.
	// Index-only, --all, and an explicit --session or --project keep their own
	// scope and do not apply the saved selection.
	var selectionConflicts *selectionfilter.ConflictRecorder
	if harvestAppliesSavedSelection(mode, flags, cfg) {
		refreshed, err := onboarding.RefreshKnownProjects(ctx, cfg, configPath, git, !flags.dryRun)
		if err != nil {
			slog.Warn("what identifies the known projects was not saved", "error", err)
		}
		selectionFilter, recorder := selectionfilter.New(refreshed, git, ingest.NewPhysicalPathResolver(), selectionfilter.WithRecordings(fs),
			selectionfilter.WithKnownSessions(storedSessions, staleness))
		pipelineCfg.PrepareSessionFilter = selectionFilter.Prepare
		pipelineCfg.SessionFilter = selectionFilter.Match
		pipelineCfg.SessionExclusionFilter = selectionFilter.Excludes
		selectionConflicts = recorder
	}

	if project != nil {
		project.harness = flags.sourceHarness
		project.scope = harvestScopeArgs(flags)
		pipelineCfg.CoverSessions = project.cover
	}

	// Inject git diff analyzer when --detect-commits is set (not for logs-only).
	if !skipDB && flags.detectCommits {
		pipelineOpts = append(pipelineOpts, ingest.WithGitDiffAnalyzer(ingest.NewExecGitDiffAnalyzer()))
	}

	// One writing harvest at a time per data dir, across processes.
	pipelineOpts = append(pipelineOpts, ingest.WithRunLock(filepath.Join(string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd))), ingest.RunLockFileName)))

	// 9. Create and run pipeline.
	if err := ctx.Err(); err != nil {
		cmd.SilenceUsage = true
		return harvestCancellationError(err, context.Cause(ctx))
	}
	pipeline, err := ingest.NewPipeline(fs, git, adapters, pipelineCfg, pipelineOpts...)
	if err != nil {
		return fmt.Errorf("create pipeline: %w", err)
	}
	if err := ctx.Err(); err != nil {
		cmd.SilenceUsage = true
		return harvestCancellationError(err, context.Cause(ctx))
	}
	execution := executeHarvest(ctx, pipeline, progState, renderer)
	stopProgress()
	return report(cmd, execution, harvestOutputOptions{
		flags: flags, outputDir: string(resolvedOutput), configPath: configPath,
		sources: sources, customPatternCount: customPatternCount,
		selectionConflicts: selectionConflicts, indexProfiler: indexProfiler, printIndexProfile: flags.profileIndex,
		rebuildAll: reindex && flags.all,
		upgrade:    upgradeResult,
		scopeRun:   pipelineCfg.Scope != nil,
		command:    pipelineCfg.Command,
		prefix:     pipelineCfg.CommandPrefix,
		mode:       mode,
		project:    project,
		startedAt:  startedAt,
		stateDir:   stateDirOverride(cmd),
		heldBefore: heldBefore,
	})
}

type harvestOutputOptions struct {
	flags              *harvestFlags
	outputDir          string
	configPath         string
	sources            map[defaults.Harness]ingest.SourceConfig
	customPatternCount int
	selectionConflicts *selectionfilter.ConflictRecorder
	indexProfiler      *ingest.IndexProfiler
	printIndexProfile  bool
	// rebuildAll is set for `harvest index --all`: the run prints the
	// not-restored summary line at the end.
	rebuildAll bool
	// upgrade carries the one-time upgrade pass result so its summary line
	// prints after the renderer clears.
	upgrade ingest.UpgradeResult
	// scopeRun says this run named its sessions; command and prefix are the
	// words and the store the stored-but-unreadable warning must render.
	scopeRun bool
	command  string
	prefix   string
	// mode names the subcommand in the run log when command is unset.
	mode harvestMode
	// project is the project the run was limited to, or nil.
	project *harvestProject
	// startedAt is the run's start; it names the run log file.
	startedAt time.Time
	// stateDir is the --state-dir override the run log is written under.
	stateDir string
	// heldBefore names the sessions the store held before the run. Nil means
	// not known.
	heldBefore map[string]bool
}

// errSessionsFailed ends a harvest that finished but failed at least one
// session, in human and --json mode alike. Callers match it with errors.Is.
var errSessionsFailed = errors.New("session(s) failed")

// sessionsFailed is the error of a run that left sessions behind, or nil.
func sessionsFailed(result *ingest.PipelineResult) error {
	switch {
	case result.Summary.Errors == 0:
		return nil
	case result.DiskFull():
		return fmt.Errorf("%d %w: %s %s", result.Summary.Errors, errSessionsFailed, ingest.DiskFullReason, diskFullRemedy)
	}
	return fmt.Errorf("%d %w", result.Summary.Errors, errSessionsFailed)
}

const diskFullRemedy = "free some space, then run 'peasant harvest' again"

func diskFullError(err error) error {
	return fmt.Errorf("%s %s: %w", ingest.DiskFullReason, diskFullRemedy, err)
}

// outputHarvest consumes only the committed execution, after terminal and logger
// cleanup. In particular, cancellation during that cleanup cannot change output.
func outputHarvest(cmd *cobra.Command, execution harvestExecution, options harvestOutputOptions) error {
	if execution.uiErr != nil {
		cmd.SilenceUsage = true
		return fmt.Errorf("harvest progress failed: %w; rerun 'peasant harvest' to continue", execution.uiErr)
	}
	if execution.kind == harvestCompletionCanceled {
		cmd.SilenceUsage = true
		return harvestCancellationError(execution.ctxErr, execution.stoppedBy)
	}
	if execution.kind == harvestCompletionFailed {
		if ingest.DiskFull(execution.runErr) {
			return diskFullError(execution.runErr)
		}
		return fmt.Errorf("pipeline failed: %w", execution.runErr)
	}
	result := execution.result
	printScopeWarnings(cmd.ErrOrStderr(), result, options)
	if options.selectionConflicts != nil {
		options.selectionConflicts.Notice(cmd.ErrOrStderr(), options.configPath)
	}
	if options.upgrade.Ran {
		fmt.Fprintln(cmd.ErrOrStderr(), options.upgrade.Report())
	}

	// 10. Output results.
	short := !options.flags.verbose && !options.flags.jsonOutput
	facts := harvestReportFacts{mode: options.mode, dryRun: options.flags.dryRun, includeActive: options.flags.includeActive, args: harvestProjectArgs(options.flags)}
	if options.project != nil {
		facts.nothingFound = options.project.nothingFound(cmd.Context())
		facts.leftOut = options.project.leftOut()
		if !short && facts.nothingFound != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), facts.nothingFound)
		}
		// The JSON document has the left out folders as a list.
		if options.flags.verbose && !options.flags.jsonOutput && facts.leftOut != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), facts.leftOut)
		}
	}
	if result.Summary.StoreError != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", result.Summary.StoreError)
	}
	if short {
		printShortWarnings(cmd.ErrOrStderr(), result, facts)
	} else {
		for _, diagnostic := range result.Diagnostics {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s: %s\n", diagnostic.Location, diagnostic.Message)
		}
		for _, diagnostic := range result.DiscoveryDiagnostics {
			fmt.Fprintf(os.Stderr, "warning: %s discovery skipped %s: %s; %s\n", string(diagnostic.Provider), diagnostic.Location, diagnostic.Summary, diagnostic.Detail)
		}
	}
	if options.printIndexProfile && options.indexProfiler != nil {
		printIndexProfile(cmd.ErrOrStderr(), options.indexProfiler.Snapshot())
	}
	if options.flags.jsonOutput {
		// The run log is written first so the document can name it: stdout
		// stays one parseable document and stderr stays quiet on success.
		runLog := writeHarvestRunLogOrWarn(cmd.ErrOrStderr(), result, options)
		if err := printHarvestJSON(cmd.OutOrStdout(), result, runLog, options.project); err != nil {
			return err
		}
		// The exit code must not depend on the output format: a script that
		// asks for JSON learns about a failed session the same way.
		if err := sessionsFailed(result); err != nil {
			// Usage text would land on stdout after the document and make
			// it unparseable.
			cmd.SilenceUsage = true
			return err
		}
		return nil
	}
	if !short {
		printSummaryWithForecast(cmd.OutOrStdout(), countedByStore(result, options.heldBefore), options.flags.includeActive, options.outputDir, options.configPath, options.sources, options.customPatternCount, options.flags.dryRun)
		if remaining := result.Summary.ContentCaptureRemaining; remaining > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "%d sessions do not have their full text stored yet. The next harvest continues this. Run `peasant harvest index` to finish it now.\n", remaining)
		}
	} else {
		printHarvestReport(cmd.OutOrStdout(), countedByStore(result, options.heldBefore), facts)
	}
	if options.rebuildAll {
		skipped := "0 saved copies were damaged or stale and skipped."
		if len(result.Summary.RebuildSkipped) > 0 {
			ids := make([]string, len(result.Summary.RebuildSkipped))
			for i, sid := range result.Summary.RebuildSkipped {
				ids[i] = string(sid)
			}
			skipped = fmt.Sprintf("%d saved copies were damaged or stale and skipped: %s.", len(ids), strings.Join(ids, ", "))
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Rebuilt %d sessions from peasant-sync/. %s A rebuild restores transcripts and metadata only. It does not restore annotations, village publication records, session origin attribution, or a session's readiness to be shared: a rebuilt session cannot be shared until the next harvest reads it from its source. Metrics are computed again.\n", result.Summary.RebuiltFromFiles, skipped)
	}

	// The log path is the last line, on stdout beside the report. The short
	// report names it only when the log says more than the report does.
	failed := sessionsFailed(result)
	if runLog := writeHarvestRunLogOrWarn(cmd.ErrOrStderr(), result, options); runLog != "" && (!short || failed != nil || len(harvestRunWarnings(result, options)) > 0) {
		fmt.Fprintf(cmd.OutOrStdout(), "harvest log: %s\n", runLog)
	}

	// 11. Exit code: 1 if any errors occurred during ingestion.
	return failed
}

// printScopeWarnings prints the stored-but-unreadable warning once per unreadable
// selected session, on stderr and before the summary: as one line or, when
// details were asked for, as a block. It is not a failure: the run keeps the
// stored copy, prints the summary for the sessions it did process, and exits 0.
func printScopeWarnings(w io.Writer, result *ingest.PipelineResult, options harvestOutputOptions) {
	if !options.scopeRun || result == nil || result.ScopeReport == nil {
		return
	}
	if !options.flags.verbose && !options.flags.jsonOutput {
		for _, member := range result.ScopeReport.Members {
			if line := member.UnreadableLine(); line != "" && member.Role == ingest.CohortSelected {
				fmt.Fprintln(w, line)
			}
		}
		return
	}
	for _, block := range result.ScopeReport.UnreadableWarnings(options.command, options.prefix) {
		fmt.Fprintln(w, block)
	}
}

// harvestCanceledError is a harvest that ended before its work was done.
type harvestCanceledError struct {
	err error
	// stoppedBy is the cause of the ended context. It names the signal.
	stoppedBy error
}

func (e *harvestCanceledError) Error() string {
	return fmt.Sprintf("harvest canceled while the ingest pipeline was running: %v; rerun 'peasant harvest' to continue", e.err)
}

func (e *harvestCanceledError) Unwrap() error { return e.err }

func harvestCancellationError(err, stoppedBy error) error {
	return &harvestCanceledError{err: err, stoppedBy: stoppedBy}
}

func printIndexProfile(w io.Writer, profile ingest.IndexProfileSnapshot) {
	fmt.Fprintf(w, "  partial-batch flush waits: count=%d p50=%s max=%s\n", profile.FlushWaitCount, profile.FlushWaitP50, profile.FlushWaitMax)
	fmt.Fprintf(w, "  staged-memory peak: %d bytes\n", profile.StagedPeakBytes)
	activationSizes := make([]int, 0, len(profile.ActivationSizes))
	for size := range profile.ActivationSizes {
		activationSizes = append(activationSizes, size)
	}
	sort.Ints(activationSizes)
	var activationHistogram []string
	for _, size := range activationSizes {
		activationHistogram = append(activationHistogram, fmt.Sprintf("%dx%d", size, profile.ActivationSizes[size]))
	}
	fmt.Fprintf(w, "  activation batch sizes: %s\n", strings.Join(activationHistogram, ", "))
	if len(profile.Batches) == 0 {
		fmt.Fprintln(w, "INDEX profile: no INDEX batches ran")
		printIndexProfileStages(w, profile.Stages)
		printIndexProfileAnnotationSessions(w, profile.AnnotationSessions)
		printIndexProfileAnnotationStats(w, profile.Annotation)
		return
	}
	sizeCounts := map[int]int{}
	totalSessions := 0
	totalWorkItems := 0
	totalEntries := 0
	totalBytes := int64(0)
	totalParse := time.Duration(0)
	totalWrite := time.Duration(0)
	totalWriteTxs := 0
	totalWriteSavepoints := 0
	totalWriteSkipped := 0
	totalWriteStats := ingest.SessionEntryWriteStats{}
	maxWorkers := 0
	maxQueueCapacity := 0
	for _, batch := range profile.Batches {
		sizeCounts[batch.Sessions]++
		totalSessions += batch.Sessions
		totalWorkItems += batch.WorkItems
		totalEntries += batch.Entries
		totalBytes += batch.Bytes
		totalParse += batch.ParseDuration
		totalWrite += batch.WriteDuration
		totalWriteTxs += batch.WriteTxs
		totalWriteSavepoints += batch.WriteSavepoints
		totalWriteSkipped += batch.WriteSkipped
		totalWriteStats.Add(batch.WriteStats)
		if batch.MaxParseWorkers > maxWorkers {
			maxWorkers = batch.MaxParseWorkers
		}
		if batch.QueueCapacity > maxQueueCapacity {
			maxQueueCapacity = batch.QueueCapacity
		}
	}
	if totalWorkItems == 0 {
		totalWorkItems = totalSessions
	}
	sizes := make([]int, 0, len(sizeCounts))
	for size := range sizeCounts {
		sizes = append(sizes, size)
	}
	sort.Ints(sizes)
	dist := make([]string, 0, len(sizes))
	for _, size := range sizes {
		dist = append(dist, fmt.Sprintf("%dx%d", size, sizeCounts[size]))
	}

	fmt.Fprintf(w, "INDEX profile: %d batches, %d sessions, %d entries, %d bytes\n", len(profile.Batches), totalSessions, totalEntries, totalBytes)
	fmt.Fprintf(w, "  batch sizes: %s\n", strings.Join(dist, ", "))
	if maxQueueCapacity > 0 {
		fmt.Fprintf(w, "  work items: %d; queue capacity: %d\n", totalWorkItems, maxQueueCapacity)
	}
	if totalWriteTxs > 0 || totalWriteSavepoints > 0 {
		fmt.Fprintf(w, "  write txs: %d; savepoints: %d; skipped rewrites: %d\n", totalWriteTxs, totalWriteSavepoints, totalWriteSkipped)
	}
	printIndexProfileWriteStats(w, totalWriteStats)
	fmt.Fprintf(w, "  parse: %s total; write: %s total; max parse workers: %d\n", totalParse.Round(time.Millisecond), totalWrite.Round(time.Millisecond), maxWorkers)
	printIndexProfileStages(w, profile.Stages)
	printIndexProfileAnnotationSessions(w, profile.AnnotationSessions)
	printIndexProfileAnnotationStats(w, profile.Annotation)
	if len(profile.SlowSessions) == 0 {
		return
	}
	fmt.Fprintln(w, "  slow sessions:")
	for _, session := range profile.SlowSessions {
		fmt.Fprintf(w, "    %s total (parse %s, write %s) %s %s entries=%d bytes=%d outcome=%s path=%s\n",
			session.TotalDuration().Round(time.Millisecond),
			session.ParseDuration.Round(time.Millisecond),
			session.WriteDuration.Round(time.Millisecond),
			session.Harness,
			session.SessionID,
			session.Entries,
			session.Bytes,
			session.Outcome,
			session.SourcePath,
		)
	}
}

// printIndexProfileAnnotationSessions prints one terminal outcome per ANNOTATE
// candidate session. It prints counts only, never session identifiers.
func printIndexProfileAnnotationSessions(w io.Writer, outcomes ingest.AnnotationSessionOutcomes) {
	if !outcomes.Any() {
		return
	}
	fmt.Fprintf(w, "  annotation sessions: candidates=%d annotated=%d skipped=%d preparation-failed=%d persistence-failed=%d unfinished=%d\n",
		outcomes.Candidates, outcomes.Annotated, outcomes.Skipped, outcomes.PreparationFailed, outcomes.PersistenceFailed, outcomes.Unfinished())
	fmt.Fprintln(w, "    note: each candidate counts once; unfinished candidates were not completed before the run was cancelled")
}

func printIndexProfileAnnotationStats(w io.Writer, stats ingest.AnnotationProfileStats) {
	if !stats.Any() {
		return
	}
	fmt.Fprintln(w, "  annotation detail:")
	fmt.Fprintf(w, "    list entries: %s total; count=%d\n", stats.ListEntriesTime.Round(time.Millisecond), stats.ListEntriesCount)
	fmt.Fprintf(w, "    get metrics: %s total; count=%d\n", stats.GetMetricsTime.Round(time.Millisecond), stats.GetMetricsCount)
	fmt.Fprintf(w, "    classifier run: %s total; count=%d\n", stats.ClassifierRunTime.Round(time.Millisecond), stats.ClassifierRunCount)
	fmt.Fprintf(w, "    results: total=%d session-target=%d entry-target=%d skipped-by-state=%d\n", stats.ResultCount, stats.SessionResultCount, stats.EntryResultCount, stats.StateSkipCount)
	fmt.Fprintf(w, "    id cache: hits=%d misses=%d\n", stats.IDCacheHits, stats.IDCacheMisses)
	if stats.BatchWriteCount > 0 || stats.BatchResultCount > 0 || stats.BatchErrorCount > 0 {
		fmt.Fprintf(w, "    batch persistence: %s total; batches=%d results=%d errors=%d\n", stats.BatchWriteTime.Round(time.Millisecond), stats.BatchWriteCount, stats.BatchResultCount, stats.BatchErrorCount)
	}
	if stats.HasBatchPersistenceDetail() {
		fmt.Fprintln(w, "    batch persistence detail:")
		fmt.Fprintf(w, "      mutex wait: %s total; count=%d\n", stats.BatchMutexWaitTime.Round(time.Millisecond), stats.BatchMutexWaitCount)
		fmt.Fprintf(w, "      connection checkout: %s total; count=%d\n", stats.BatchConnectionTime.Round(time.Millisecond), stats.BatchConnectionCount)
		fmt.Fprintf(w, "      savepoint SQL: %s total; count=%d\n", stats.BatchSavepointTime.Round(time.Millisecond), stats.BatchSavepointCount)
		fmt.Fprintf(w, "      dedup lookup: %s total; count=%d\n", stats.BatchDedupLookupTime.Round(time.Millisecond), stats.BatchDedupLookupCount)
		fmt.Fprintf(w, "      insert annotation row: %s total; count=%d\n", stats.BatchInsertParentTime.Round(time.Millisecond), stats.BatchInsertParentCount)
		fmt.Fprintf(w, "      insert target row: %s total; count=%d\n", stats.BatchInsertTargetTime.Round(time.Millisecond), stats.BatchInsertTargetCount)
		fmt.Fprintf(w, "      update content hash: %s total; count=%d\n", stats.BatchUpdateHashTime.Round(time.Millisecond), stats.BatchUpdateHashCount)
		fmt.Fprintf(w, "      supersede annotation: %s total; count=%d\n", stats.BatchSupersedeTime.Round(time.Millisecond), stats.BatchSupersedeCount)
		fmt.Fprintf(w, "      commit: %s total; count=%d\n", stats.BatchCommitTime.Round(time.Millisecond), stats.BatchCommitCount)
	}
	fmt.Fprintf(w, "    dedup lookup: %s total; count=%d\n", stats.DedupLookupTime.Round(time.Millisecond), stats.DedupLookupCount)
	fmt.Fprintf(w, "    create session annotation: %s total; count=%d\n", stats.CreateSessionTime.Round(time.Millisecond), stats.CreateSessionCount)
	fmt.Fprintf(w, "    create entry annotation: %s total; count=%d\n", stats.CreateEntryTime.Round(time.Millisecond), stats.CreateEntryCount)
	fmt.Fprintf(w, "    update content hash: %s total; count=%d\n", stats.UpdateContentHashTime.Round(time.Millisecond), stats.UpdateContentHashCount)
	fmt.Fprintf(w, "    supersede annotation: %s total; count=%d\n", stats.SupersedeTime.Round(time.Millisecond), stats.SupersedeCount)
	fmt.Fprintf(w, "    dedup decisions: skip=%d create=%d supersede=%d\n", stats.DedupSkipCount, stats.DedupCreateCount, stats.DedupSupersedeCount)
	if rows := stats.SortedAnnotationResults(); len(rows) > 0 {
		fmt.Fprintln(w, "    annotation results by type:")
		for _, row := range rows {
			total := row.SkipCount + row.CreateCount + row.SupersedeCount
			fmt.Fprintf(w, "      type=%s value=%s target=%s total=%d skip=%d create=%d supersede=%d errors=%d time=%s classifier=%s persist=%s savepoint=%s dedup=%s insert=%s target-insert=%s hash=%s supersede-sql=%s\n",
				row.TypeID, annotationProfileValue(row.Value), row.TargetKind, total, row.SkipCount, row.CreateCount, row.SupersedeCount, row.ErrorCount,
				row.AttributedTime().Round(time.Millisecond), row.ClassifierTime.Round(time.Millisecond), row.PersistTime.Round(time.Millisecond), row.SavepointTime.Round(time.Millisecond), row.DedupTime.Round(time.Millisecond),
				row.InsertTime.Round(time.Millisecond), row.TargetTime.Round(time.Millisecond), row.HashTime.Round(time.Millisecond), row.SupersedeTime.Round(time.Millisecond))
		}
	}
}

func annotationProfileValue(value string) string {
	if value == "" {
		return "unknown"
	}
	if isSafeAnnotationProfileValue(value) {
		return value
	}
	sum := sha256.Sum256([]byte(value))
	return "<redacted:" + hex.EncodeToString(sum[:4]) + ">"
}

func isSafeAnnotationProfileValue(value string) bool {
	if len(value) > 64 {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.':
		default:
			return false
		}
	}
	return true
}

func printIndexProfileWriteStats(w io.Writer, stats ingest.SessionEntryWriteStats) {
	if !stats.Any() {
		return
	}
	fmt.Fprintln(w, "  write causes:")
	fmt.Fprintf(w, "    hash matches: %d\n", stats.HashMatches)
	fmt.Fprintf(w, "    hash misses: %d\n", stats.HashMisses)
	fmt.Fprintf(w, "    fallback compares: %d\n", stats.FallbackCompares)
	fmt.Fprintf(w, "    skipped by hash: %d\n", stats.SkippedByHash)
	fmt.Fprintf(w, "    skipped by compare: %d\n", stats.SkippedByCompare)
	fmt.Fprintf(w, "    rewrites: %d\n", stats.Rewrites)
	fmt.Fprintf(w, "    projection repair rewrites: %d\n", stats.ProjectionRepairRewrites)
	fmt.Fprintf(w, "    annotation rollback failures: %d\n", stats.AnnotationRollbackFailures)
	fmt.Fprintf(w, "    annotation targets carried: %d\n", stats.AnnotationTargetsCarried)
	fmt.Fprintf(w, "    annotation targets preserved: %d\n", stats.AnnotationTargetsPreserved)
	fmt.Fprintf(w, "    annotation targets remapped: %d\n", stats.AnnotationTargetsRemapped)
	fmt.Fprintf(w, "    annotation targets unresolved: %d\n", stats.AnnotationTargetsUnresolved)
	fmt.Fprintf(w, "    annotation targets superseded: %d\n", stats.AnnotationTargetsSuperseded)
	fmt.Fprintf(w, "    annotation target repair errors: %d\n", stats.AnnotationTargetRepairErrors)
	hasTargetTiming := stats.AnnotationTargetReadTime != 0 || stats.AnnotationTargetMatchTime != 0 ||
		stats.AnnotationTargetRestoreTime != 0 || stats.AnnotationTargetAnchorUpsertTime != 0
	if hasTargetTiming {
		fmt.Fprintln(w, "  annotation target repair timing:")
		fmt.Fprintf(w, "    read targets: %s\n", stats.AnnotationTargetReadTime)
		fmt.Fprintf(w, "    match anchors: %s\n", stats.AnnotationTargetMatchTime)
		fmt.Fprintf(w, "    restore target rows: %s\n", stats.AnnotationTargetRestoreTime)
		fmt.Fprintf(w, "    anchor upserts: %s\n", stats.AnnotationTargetAnchorUpsertTime)
	}
}

func printIndexProfileStages(w io.Writer, stages []ingest.IndexProfileStage) {
	if len(stages) == 0 {
		return
	}
	byStage := make(map[ingest.Stage]ingest.IndexProfileStage, len(stages))
	for _, stage := range stages {
		current := byStage[stage.Stage]
		current.Stage = stage.Stage
		current.Duration += stage.Duration
		current.Done = stage.Done
		current.Total = stage.Total
		byStage[stage.Stage] = current
	}
	fmt.Fprintln(w, "  stage timings:")
	fmt.Fprintln(w, "    note: stage timings can overlap and do not sum to wall time")
	printed := make(map[ingest.Stage]bool, len(byStage))
	for _, stageName := range ingest.IndexProfileStageOrder {
		stage, ok := byStage[stageName]
		if !ok {
			continue
		}
		printIndexProfileStage(w, stage)
		printed[stageName] = true
	}
	var extra []string
	for stageName := range byStage {
		if !printed[stageName] {
			extra = append(extra, string(stageName))
		}
	}
	sort.Strings(extra)
	for _, stageName := range extra {
		printIndexProfileStage(w, byStage[ingest.Stage(stageName)])
	}
}

func printIndexProfileStage(w io.Writer, stage ingest.IndexProfileStage) {
	progress := ""
	if stage.Total > 0 {
		progress = fmt.Sprintf(" done=%d/%d", stage.Done, stage.Total)
	}
	fmt.Fprintf(w, "    %s: %s%s\n", stage.Stage, stage.Duration.Round(time.Millisecond), progress)
}

// verifyTablePresence prints the schema overview and the table presence
// check, and fails when an expected table is missing. When more checks follow
// (--content), a pass is reported for the tables only, so the one overall
// "Status:" line is the last check's.
func verifyTablePresence(out io.Writer, db *store.Store, dbPath string, expectedTables []string, moreChecks bool) error {
	// Header
	fmt.Fprintln(out, "==============================================")
	fmt.Fprintln(out, "Peasant Database Verification")
	fmt.Fprintln(out, "==============================================")
	fmt.Fprintf(out, "Database: %s\n\n", dbPath)

	// 1. Schema Overview
	fmt.Fprintln(out, "1. Schema Overview")
	fmt.Fprintln(out, "----------------------------------------------")

	// Get list of existing tables
	existingTables, err := store.AllTableNamesFromDB(db)
	if err != nil {
		return fmt.Errorf("get table names: %w", err)
	}

	foundVersion, err := db.SchemaVersion()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Expected schema: v%d\n", store.CurrentSchemaVersion())
	fmt.Fprintf(out, "Found schema:    v%d\n", foundVersion)
	fmt.Fprintf(out, "Expected tables: %d\n", len(expectedTables))
	fmt.Fprintf(out, "Found tables:    %d\n", len(existingTables))

	// 2. Table Presence Check
	fmt.Fprintln(out, "\n2. Table Presence Check")
	fmt.Fprintln(out, "----------------------------------------------")

	// Check for missing tables
	var missingTables []string
	for _, t := range expectedTables {
		if slices.Contains(existingTables, t) {
			fmt.Fprintf(out, "[OK]   %s\n", t)
		} else {
			fmt.Fprintf(out, "[FAIL] %s - MISSING\n", t)
			missingTables = append(missingTables, t)
		}
	}

	// 3. Result Summary
	fmt.Fprintln(out, "\n3. Result Summary")
	fmt.Fprintln(out, "----------------------------------------------")

	if len(missingTables) > 0 {
		fmt.Fprintf(out, "Status: FAILED\n")
		fmt.Fprintf(out, "Missing tables: %d\n", len(missingTables))
		for _, t := range missingTables {
			fmt.Fprintf(out, "  - %s\n", t)
		}
		return fmt.Errorf("database verification failed: %d missing table(s)", len(missingTables))
	}

	if moreChecks {
		fmt.Fprintln(out, "Tables: PASSED (all expected tables are present); content checks follow")
		return nil
	}
	fmt.Fprintln(out, "Status: PASSED")
	fmt.Fprintln(out, "All expected tables are present.")
	return nil
}

// runVerify checks database schema integrity.
func runVerify(cmd *cobra.Command, verbose, content, repair bool) error {
	if repair && !content {
		return fmt.Errorf("harvest verify: --repair requires --content; nothing was checked and nothing changed; re-run with `peasant harvest verify --content --repair`")
	}
	if content {
		return runVerifyContent(cmd, repair)
	}
	ctx := cmd.Context()
	dbPath := string(defaults.ResolveDBFilePathWith(dataDirOverride(cmd)))

	// Verify only reads: use read-only mode when the data directory is unwritable.
	db, err := openReadOnlyIfUnwritable(cmd)
	if err == nil && db == nil {
		if upgradeErr := ensureStoreCurrent(cmd, dbPath, storeEntryModeFor(cmd)); upgradeErr != nil {
			return upgradeErr
		}
		db, err = store.Open(dbPath)
	}
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()

	out := cmd.OutOrStdout()
	expectedTables, err := store.ExpectedTableNames()
	if err != nil {
		return err
	}
	if err := verifyTablePresence(out, db, dbPath, expectedTables, false); err != nil {
		return err
	}

	// 4. Table Statistics
	fmt.Fprintln(out, "\n4. Table Statistics")
	fmt.Fprintln(out, "----------------------------------------------")
	fmt.Fprintln(out, "(showing only tables with data; session_commits always shown)")
	fmt.Fprintln(out, "")

	totalRows := int64(0)
	commitCount := int64(-1) // -1 = not yet fetched
	for _, t := range expectedTables {
		count, err := store.TableRowCount(db, t)
		if err != nil {
			continue
		}
		if t == "session_commits" {
			commitCount = count // shown separately below
			totalRows += count
			continue
		}
		if count > 0 {
			fmt.Fprintf(out, "%-30s %10d rows\n", t+":", count)
			totalRows += count
		}
	}
	fmt.Fprintln(out, "")
	fmt.Fprintf(out, "%-30s %10d rows\n", "TOTAL:", totalRows)

	// Always show session_commits count so users can verify --detect-commits worked.
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "  Commit Detection:")
	if commitCount < 0 {
		fmt.Fprintln(out, "  session_commits:           (error reading row count)")
	} else if commitCount == 0 {
		fmt.Fprintln(out, "  session_commits:                    0 rows")
		fmt.Fprintln(out, "  (run 'peasant harvest --detect-commits' to populate)")
	} else {
		fmt.Fprintf(out, "  %-28s %10d rows\n", "session_commits:", commitCount)
	}

	// Annotation Engine subsection (within section 4, always shown).
	if err := runAnnotationEngineSection(ctx, db, out, verbose); err != nil {
		// Non-fatal: show error inline so the rest of verify output is preserved.
		fmt.Fprintf(out, "\n  (annotation engine error: %v)\n", err)
	}

	// 5. Sample Data (verbose only)
	if verbose {
		fmt.Fprintln(out, "\n5. Sample Data (--verbose)")
		fmt.Fprintln(out, "----------------------------------------------")
		fmt.Fprintln(out, "(first 5 rows per table, limited columns)")
		fmt.Fprintln(out, "")

		// For each table with data, show sample (excluding session_commits — shown separately).
		for _, t := range expectedTables {
			if t == "session_commits" {
				continue
			}
			count, err := store.TableRowCount(db, t)
			if err == nil && count > 0 {
				samples, err := store.TableSelectLimit(db, t, 5)
				if err == nil && len(samples) > 0 {
					fmt.Fprintf(out, "--- %s (first %d rows) ---\n", t, len(samples))
					for _, row := range samples {
						fmt.Fprintf(out, "  %s\n", row)
					}
					fmt.Fprintln(out, "")
				}
			}
		}

		// Always show session_commits block so its status is visible in --verbose.
		fmt.Fprintln(out, "--- session_commits (commit detection) ---")
		if commitCount <= 0 {
			fmt.Fprintln(out, "  (empty — run 'peasant harvest --detect-commits' to populate)")
		} else {
			samples, err := store.TableSelectLimit(db, "session_commits", 5)
			if err == nil && len(samples) > 0 {
				for _, row := range samples {
					fmt.Fprintf(out, "  %s\n", row)
				}
			}
		}
		fmt.Fprintln(out, "")
	}

	return nil
}

// runAnnotationEngineSection prints the "Annotation Engine" subsection within
// section 4 (Table Statistics). It mirrors the visual style of the "Commit Detection"
// subsection. In verbose mode it also shows per-type and per-annotator details.
func runAnnotationEngineSection(ctx context.Context, db *store.Store, out io.Writer, verbose bool) error {
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "  Annotation Engine:")

	// Use ListAnnotationTypes to derive per-status counts and verify seed count.
	allTypes, err := db.ListAnnotationTypes(ctx, "", "")
	if err != nil {
		fmt.Fprintf(out, "  annotation_types:          (error: %v)\n", err)
	} else {
		statusCounts := make(map[string]int)
		for _, t := range allTypes {
			statusCounts[string(t.Status)]++
		}
		okOrFail := func(ok bool) string {
			if ok {
				return "[OK]"
			}
			return "[FAIL]"
		}
		// Seed floor: 11 types ship in migrations (8 pre-V35 quality/research/metadata
		// types + the V35 user.custom_label free-text type + the V39
		// quality.turn_outcome/quality.turn_flag pair). Fewer means a seed
		// migration failed to apply.
		fmt.Fprintf(out, "  annotation_types:          %d  %s\n", len(allTypes), okOrFail(len(allTypes) >= 11))
		for _, status := range []string{"active", "proposed", "deprecated", "retired"} {
			if n := statusCounts[status]; n > 0 {
				fmt.Fprintf(out, "    %-12s %d types\n", status+":", n)
			}
		}

		// Seed counts for annotators and deps.
		annCount, _ := store.TableRowCount(db, "annotators")
		depCount, _ := store.TableRowCount(db, "annotation_type_deps")
		fmt.Fprintf(out, "  annotators:                %d  %s\n", annCount, okOrFail(annCount >= 6))
		fmt.Fprintf(out, "  annotation_type_deps:      %d  %s\n", depCount, okOrFail(depCount >= 1))

		// Taxonomy chain check.
		badCount, err := db.TaxonomyChainBadCount(ctx)
		if err != nil {
			fmt.Fprintf(out, "  taxonomy chain:            (error: %v)\n", err)
		} else if badCount == 0 {
			fmt.Fprintln(out, "  taxonomy chain:            [OK]  (all types have valid family\u2192class)")
		} else {
			fmt.Fprintf(out, "  taxonomy chain:            [FAIL] (%d broken)\n", badCount)
		}

		// Annotation count by target kind via VIEW.
		byKind, err := db.AnnotationsByTargetKind(ctx)
		if err != nil {
			fmt.Fprintf(out, "  annotations by kind:       (error: %v)\n", err)
		} else if len(byKind) == 0 {
			fmt.Fprintln(out, "  annotations by kind:       (none yet \u2014 normal for fresh database)")
		} else {
			for kind, count := range byKind {
				fmt.Fprintf(out, "  annotations (%-10s): %d\n", kind, count)
			}
		}
	}

	// Verbose: per-type details (with family/class via JOIN) and per-annotator details.
	if verbose {
		typeDetails, err := db.AnnotationTypeDetails(ctx)
		if err != nil {
			fmt.Fprintf(out, "  (error fetching type details: %v)\n", err)
		} else {
			fmt.Fprintln(out, "")
			fmt.Fprintln(out, "  Annotation Type Details (--verbose):")
			for _, row := range typeDetails {
				fmt.Fprintf(out, "    %-40s %-12s %s/%s\n", row.TypeID, row.Status, row.Class, row.Family)
			}
		}

		annotators, err := db.ListAnnotators(ctx)
		if err != nil {
			fmt.Fprintf(out, "  (error fetching annotators: %v)\n", err)
		} else {
			fmt.Fprintln(out, "")
			fmt.Fprintln(out, "  Annotators (--verbose):")
			for _, row := range annotators {
				fmt.Fprintf(out, "    %-30s %-10s %s\n", row.Name, string(row.Kind), row.Status)
			}
		}
	}

	return nil
}

// resolveHarnessFlag converts a --source-harness flag value to a typed Harness,
// returning a clear error for unknown values. Legacy harness names that were
// renamed in the bestiary migration get a specific deprecation message.
func resolveHarnessFlag(raw string) (defaults.Harness, error) {
	switch defaults.Harness(raw) {
	case defaults.LegacyHarnessClaude:
		return "", fmt.Errorf(
			"--source-harness=%q is deprecated: the harness was renamed to %q.\n"+
				"  Rerun with: --source-harness=%s",
			raw, defaults.HarnessClaudeCode, defaults.HarnessClaudeCode,
		)
	case defaults.LegacyHarnessGemini:
		return "", fmt.Errorf(
			"--source-harness=%q is deprecated: the harness was renamed to %q.\n"+
				"  Rerun with: --source-harness=%s",
			raw, defaults.HarnessGeminiCLI, defaults.HarnessGeminiCLI,
		)
	}
	h := defaults.Harness(raw)
	if !h.IsKnown() {
		known := defaults.Harnesses()
		names := make([]string, len(known))
		for i, kh := range known {
			names[i] = string(kh)
		}
		return "", fmt.Errorf(
			"unknown harness %q (known: %s)",
			raw, strings.Join(names, ", "),
		)
	}
	// Bestiary also recognizes harnesses this build cannot harvest. Keep the
	// CLI inventory aligned with the actual registered implementation.
	if _, ok := ingest.DefaultAdapterRegistry[h]; !ok {
		return "", fmt.Errorf(
			"harness %q is recognized by bestiary but this Peasant build has no registered harvester; select a harness listed in --help or upgrade to a build that supports it",
			raw,
		)
	}
	return h, nil
}

// isolateSourceHarness scopes ingestion to a single named provider: it enables
// that provider and DISABLES default discovery of every other provider for this
// run. Used with --source-path so a path-scoped ingest reads ONLY that provider
// from that path, not the other providers' real default source dirs. Bare
// `peasant ingest` (no source flags) is unaffected — it uses the config's enabled
// set as-is; multi-provider mixes remain available via config (sources.*.enabled).
func isolateSourceHarness(cfg *config.Config, provider defaults.Harness) {
	cfg.Sources.ClaudeCode.Enabled = provider == defaults.HarnessClaudeCode
	cfg.Sources.OpenCode.Enabled = provider == defaults.HarnessOpenCode
	cfg.Sources.Codex.Enabled = provider == defaults.HarnessCodex
	cfg.Sources.Cursor.Enabled = provider == defaults.HarnessCursor
	cfg.Sources.Strike.Enabled = provider == defaults.HarnessStrike
	cfg.Sources.Pi.Enabled = provider == defaults.HarnessPi
	cfg.Sources.AntigravityCLI.Enabled = provider == defaults.HarnessAntigravityCLI
}

// applySourceOverride replaces the config paths for a single provider.
// --source-path replaces, rather than appends to, configured paths so an
// explicit command-line source remains isolated from implicit defaults.
func applySourceOverride(cfg *config.Config, provider defaults.Harness, path ingest.ResolvedPath) {
	switch provider {
	case defaults.HarnessClaudeCode:
		cfg.Sources.ClaudeCode.Enabled = true
		cfg.Sources.ClaudeCode.Paths = []string{string(path)}
	case defaults.HarnessOpenCode:
		cfg.Sources.OpenCode.Enabled = true
		cfg.Sources.OpenCode.Paths = []string{string(path)}
	case defaults.HarnessCodex:
		cfg.Sources.Codex.Enabled = true
		cfg.Sources.Codex.Paths = []string{string(path)}
	case defaults.HarnessCursor:
		cfg.Sources.Cursor.Enabled = true
		cfg.Sources.Cursor.Paths = []string{string(path)}
	case defaults.HarnessStrike:
		cfg.Sources.Strike.Enabled = true
		cfg.Sources.Strike.Paths = []string{string(path)}
	case defaults.HarnessPi:
		cfg.Sources.Pi.Enabled = true
		cfg.Sources.Pi.Paths = []string{string(path)}
	case defaults.HarnessAntigravityCLI:
		cfg.Sources.AntigravityCLI.Enabled = true
		cfg.Sources.AntigravityCLI.Paths = []string{string(path)}
	}
}

type sourcePathIssue struct {
	path string
	err  error
}

func resolveConfiguredSource(cfg *config.Config, harness defaults.Harness) (ingest.SourceConfig, []sourcePathIssue, bool) {
	configured, ok := cfg.Sources.Provider(harness)
	if !ok {
		return ingest.SourceConfig{}, nil, false
	}

	paths := make([]ingest.ResolvedPath, 0, len(configured.Paths))
	var issues []sourcePathIssue
	for _, path := range configured.Paths {
		resolved, err := ingest.NewResolvedPath(path)
		if err != nil {
			issues = append(issues, sourcePathIssue{path: path, err: err})
			continue
		}
		paths = append(paths, resolved)
	}
	return ingest.SourceConfig{Paths: paths, Enabled: configured.Enabled}, issues, true
}

// buildSourceConfigs converts every registered provider's config into pipeline sources.
func buildSourceConfigs(cfg *config.Config) map[defaults.Harness]ingest.SourceConfig {
	return buildSourceConfigsTo(cfg, os.Stderr)
}

// buildSourceConfigsTo is buildSourceConfigs with its skipped-path warnings
// written to warnings.
func buildSourceConfigsTo(cfg *config.Config, warnings io.Writer) map[defaults.Harness]ingest.SourceConfig {
	sources := map[defaults.Harness]ingest.SourceConfig{}
	for harness := range ingest.DefaultAdapterRegistry {
		source, issues, ok := resolveConfiguredSource(cfg, harness)
		if !ok || !source.Enabled {
			continue
		}
		for _, issue := range issues {
			fmt.Fprintf(warnings, "warning: skipping invalid %s source path %q: %v\n", harness, issue.path, issue.err)
		}
		sources[harness] = source
	}
	return sources
}

// parseSinceDuration parses harvest --since with the shared time-filter
// grammar and returns the cutoff.
func parseSinceDuration(s string) (time.Time, error) {
	return parseTimeFilter(s, time.Now())
}

// jsonPipelineResult is the JSON-safe equivalent of ingest.PipelineResult.
// SessionResult.Error (type error) does not serialize; we convert it to a string.
type jsonPipelineResult struct {
	Summary              ingest.PipelineSummary       `json:"summary"`
	CensusStored         bool                         `json:"census_stored"`
	Sessions             []jsonSessionResult          `json:"sessions"`
	Duration             string                       `json:"duration"`
	IndexLog             []ingest.IndexLogEntry       `json:"indexLog,omitempty"`
	IndexCoverage        *ingest.IndexCoverage        `json:"indexCoverage,omitempty"`
	DiscoveryDiagnostics []ingest.DiscoveryDiagnostic `json:"discoveryDiagnostics,omitempty"`
	// RunLog is the path of this run's harvest--<unix>.log; omitted when no
	// log was written (a dry run, or a write that failed with a warning).
	RunLog string `json:"runLog,omitempty"`
	// LeftOutOfProject is what a --project run left out because Peasant can't
	// tell whose it is; omitted when there is nothing.
	LeftOutOfProject *harvestLeftOut `json:"leftOutOfProject,omitempty"`
}

// jsonSessionResult is the JSON-safe equivalent of ingest.SessionResult.
type jsonSessionResult struct {
	SessionID  ingest.SessionID `json:"sessionId"`
	Provider   defaults.Harness `json:"provider"`
	Status     string           `json:"status"`
	OutputPath string           `json:"outputPath,omitempty"`
	Error      string           `json:"error,omitempty"`
	// ExcludedBySelection marks a session the saved selection left out; its
	// status stays "unchanged" for existing consumers.
	ExcludedBySelection bool `json:"excludedBySelection"`
}

// printJSON outputs the pipeline result as JSON.
// The error field in SessionResult is serialized as a string to ensure JSON compatibility.
func printJSON(w io.Writer, result *ingest.PipelineResult) error {
	return printHarvestJSON(w, result, "", nil)
}

// printHarvestJSON is printJSON naming the run's log file, when one was
// written, and what a --project run left out.
func printHarvestJSON(w io.Writer, result *ingest.PipelineResult, runLog string, project *harvestProject) error {
	out := jsonPipelineResult{
		RunLog:               runLog,
		Summary:              result.Summary,
		CensusStored:         result.CensusStored,
		Duration:             result.Duration.Round(100 * time.Millisecond).String(),
		IndexLog:             result.IndexLog,
		IndexCoverage:        result.IndexCoverage,
		DiscoveryDiagnostics: result.DiscoveryDiagnostics,
	}
	if project != nil && project.unsure.Sessions > 0 {
		out.LeftOutOfProject = &project.unsure
	}
	for _, sr := range result.Sessions {
		js := jsonSessionResult{
			SessionID:           sr.SessionID,
			Provider:            sr.Harness,
			Status:              sr.Status.String(),
			ExcludedBySelection: sr.ExcludedBySelection,
			OutputPath:          sr.OutputPath,
		}
		if failure := sr.Failure(); failure != nil {
			js.Error = failure.Error()
		}
		out.Sessions = append(out.Sessions, js)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// printRecordKindsReport prints this run's retained and refused observations.
// Retention counts occurrences and affected sessions separately; a retained
// payload is never printed in the report.
func printRecordKindsReport(w io.Writer, refused []ingest.RecordKindRefusalCount, retained []ingest.RetainedUnknownKindCount) {
	if len(refused) == 0 && len(retained) == 0 {
		return
	}
	fmt.Fprintln(w, "record kinds:")
	for _, row := range retained {
		fmt.Fprintf(w, "  retained, uninterpreted: %s/%s/%s: occurrences: %d; affected sessions: %d\n", row.Harness, row.Namespace, row.Kind, row.Occurrences, row.Sessions)
	}
	for _, row := range refused {
		fmt.Fprintf(w, "  refused: %s/%s x%d\n", string(row.Harness), row.Kind, row.Count)
	}
	if len(refused) > 0 {
		fmt.Fprintln(w, "  These captures stay incomplete; export and publication refuse them until a build represents the kinds.")
	}
}

// printSummary outputs the --verbose report: where the run read and wrote, every
// count, the versions, and one row for each session it changed or failed, with
// its subagents underneath.
func printSummary(w io.Writer, result *ingest.PipelineResult, includeActive bool, outputDir string, configPath string, sources map[defaults.Harness]ingest.SourceConfig, customPatternCount int) {
	printSummaryWithForecast(w, result, includeActive, outputDir, configPath, sources, customPatternCount, false)
}

// sessionsInOrder sorts the sessions of a report by harness and id. The run
// finishes them in a different order each time.
func sessionsInOrder(sessions []ingest.SessionResult) []ingest.SessionResult {
	return slices.SortedFunc(slices.Values(sessions), func(a, b ingest.SessionResult) int {
		return cmp.Or(cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.SessionID, b.SessionID))
	})
}

func printSummaryWithForecast(w io.Writer, result *ingest.PipelineResult, includeActive bool, outputDir string, configPath string, sources map[defaults.Harness]ingest.SourceConfig, customPatternCount int, forecast bool) {
	// Path header.
	fmt.Fprintf(w, "Output:  %s\n", outputDir)
	if configPath != "" {
		fmt.Fprintf(w, "Config:  %s\n", configPath)
	} else {
		fmt.Fprintf(w, "Config:  (using defaults)\n")
	}
	fmt.Fprintf(w, "Sources:\n")
	for _, provider := range slices.Sorted(maps.Keys(sources)) {
		cfg := sources[provider]
		if !cfg.Enabled {
			continue
		}
		var paths []string
		for _, p := range cfg.Paths {
			paths = append(paths, string(p))
		}
		fmt.Fprintf(w, "   - %-9s %s\n", string(provider)+":", strings.Join(paths, ", "))
	}
	if customPatternCount > 0 {
		fmt.Fprintf(w, "Custom patterns: %d\n", customPatternCount)
	}
	fmt.Fprintln(w)

	s := result.Summary
	total := s.New + s.Updated + s.Unchanged + s.ExcludedBySelection + s.Active + s.Errors

	// Distinguish debounced active sessions from explicitly included ones.
	activeLabel := "(debounced)"
	if includeActive {
		activeLabel = "(included)"
	}
	fmt.Fprintf(w, "peasant harvest: %d sessions\n", total)
	fmt.Fprintf(w, "   - %-5d new\n", s.New)
	fmt.Fprintf(w, "   - %-5d updated\n", s.Updated)
	fmt.Fprintf(w, "   - %-5d unchanged\n", s.Unchanged)
	if s.ExcludedBySelection > 0 {
		fmt.Fprintf(w, "   - %-5d excluded by selection (run `peasant config` to choose which projects to ingest)\n", s.ExcludedBySelection)
	}
	fmt.Fprintf(w, "   - %-5d errors\n", s.Errors)
	fmt.Fprintf(w, "   - %-5d active %s\n", s.Active, activeLabel)
	fmt.Fprintf(w, "duration: %s\n", result.Duration.Round(100*time.Millisecond))
	var census *ingest.RefreshCensus
	if result.CensusStored || forecast {
		census = result.Census
	}
	if forecast && census != nil && census.Sessions() > 0 {
		fmt.Fprintln(w, "forecast (not stored; indexed bytes are not yet measured):")
	}
	if forecast && result.CensusForecastNeedsReindexRouting {
		fmt.Fprintln(w, "refresh census unavailable: reindex dry-run stops before source routing and index decisions assign refresh reasons; run without --dry-run to record the actual census")
	} else if forecast && census != nil && census.Sessions() == 0 {
		fmt.Fprintln(w, "refresh census: 0 sessions (forecast)")
	} else {
		for _, line := range ingest.CensusLines(census) {
			fmt.Fprintln(w, line)
		}
	}
	// The index line is printed whenever there is anything to say, INCLUDING when
	// nothing was indexed because indexing failed.
	//
	// It used to be gated on Indexed > 0 || Computed > 0, but an index refusal
	// sets neither. Without the failure branch an interactive run exited zero with
	// no index line even though the index log and JSON output recorded the refusal.
	//
	// Index failures are counted from the log rather than from the summary because
	// the summary has no field for them. A transcript the store did not take is a
	// pipeline error too; one whose source was refused is not, since its copy was
	// saved and a later version can read it.
	indexFailures := countIndexFailures(result.IndexLog)
	if s.Indexed > 0 || s.Computed > 0 || indexFailures > 0 {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "index: %d indexed, %d computed (metadata_version=%d)\n",
			s.Indexed, s.Computed, s.MetadataVersion)
	}
	if len(s.HarvesterVersions) > 0 {
		fmt.Fprintln(w, "harvester targets:")
		harnesses := make([]ingest.Harness, 0, len(s.HarvesterVersions))
		for harness := range s.HarvesterVersions {
			harnesses = append(harnesses, harness)
		}
		sort.Slice(harnesses, func(i, j int) bool { return harnesses[i] < harnesses[j] })
		for _, harness := range harnesses {
			versions := s.HarvesterVersions[harness]
			fmt.Fprintf(w, "  %s: adapter_version=%d indexer_version=%d index_version=%d\n", harness, versions.AdapterVersion, versions.IndexerVersion, versions.IndexVersion)
		}
	}
	printRecordKindsReport(w, s.RefusedRecordKinds, s.RetainedUnknownKinds)
	// The coverage breakdown replaces the bare attempt count whenever the
	// run measured it. Each sentence is omitted at its own zero: a run
	// whose failures all kept their entries says nothing about empty
	// sessions, and vice versa. When coverage is unavailable the run falls
	// back to the attempt count without claiming any session is empty,
	// since that is exactly what the run could not check.
	if coverage := result.IndexCoverage; coverage != nil {
		if coverage.Empty > 0 {
			fmt.Fprintf(w, "  warning: %d session(s) have no stored entries, so they are empty in the viewer, in "+
				"search, in metrics, and in anything published.\n",
				coverage.Empty)
		}
		if coverage.FailedRetained > 0 {
			fmt.Fprintf(w, "  warning: %d session(s) failed to re-index but kept their previous entries, so they are "+
				"still readable. Rerun 'peasant harvest' to retry them.\n",
				coverage.FailedRetained)
		}
		if coverage.Empty > 0 || coverage.FailedRetained > 0 {
			fmt.Fprintln(w, "  Run 'peasant harvest --json' for the reason on each.")
		}
	} else if indexFailures > 0 {
		fmt.Fprintf(w, "  warning: %d session(s) were NOT indexed; the run could not check whether "+
			"they kept their previous entries.\n",
			indexFailures)
		fmt.Fprintln(w, "  Run 'peasant harvest --json' for the reason on each.")
	}

	if len(result.Sessions) == 0 {
		return
	}

	shouldPrintSession := func(sr ingest.SessionResult) bool {
		return sr.Failure() != nil || sr.Status != ingest.DiffUnchanged
	}

	sessions := sessionsInOrder(result.Sessions)

	// Build subagent maps using ParentUUID (semantic, not path-based).
	subagentsByParent := map[ingest.SessionID][]ingest.SessionResult{}
	for _, sr := range sessions {
		if sr.ParentUUID != nil && shouldPrintSession(sr) {
			subagentsByParent[*sr.ParentUUID] = append(subagentsByParent[*sr.ParentUUID], sr)
		}
	}

	// Collect visible root sessions in the printed order. Unchanged rows stay
	// out of the detail list because large warm harvests can contain thousands.
	var rootSessions []ingest.SessionResult
	printedRoot := map[ingest.SessionID]bool{}
	for _, sr := range sessions {
		if sr.ParentUUID == nil && shouldPrintSession(sr) {
			rootSessions = append(rootSessions, sr)
			printedRoot[sr.SessionID] = true
		}
	}
	for _, sr := range sessions {
		if sr.ParentUUID != nil && shouldPrintSession(sr) && !printedRoot[*sr.ParentUUID] {
			rootSessions = append(rootSessions, sr)
		}
	}
	if len(rootSessions) == 0 {
		return
	}
	fmt.Fprintln(w)

	// printRoot outputs one root session row and its subagents.
	printRoot := func(sr ingest.SessionResult) {
		statusStr := sr.Status.String()
		if sr.Failure() != nil {
			statusStr = "error"
		}
		// printReason names a failure directly under its row; without it the
		// human output gave only "ERROR <harness> <id>" and the cause was in
		// --json alone.
		printReason := func(err error, indent string) {
			if err != nil {
				fmt.Fprintf(w, "  %-10s %s%v\n", "", indent, err)
			}
		}

		if sr.OutputPath != "" {
			fmt.Fprintf(w, "  %-10s %-10s %s  ->  %s\n",
				strings.ToUpper(statusStr),
				string(sr.Harness),
				string(sr.SessionID),
				sr.OutputPath)
		} else {
			fmt.Fprintf(w, "  %-10s %-10s %s\n",
				strings.ToUpper(statusStr),
				string(sr.Harness),
				string(sr.SessionID))
		}
		printReason(sr.Failure(), "")
		// Expand each subagent on its own indented line.
		for _, sub := range subagentsByParent[sr.SessionID] {
			if sub.OutputPath != "" {
				fmt.Fprintf(w, "  %-10s %-10s   %s  ->  %s\n",
					"", "",
					string(sub.SessionID),
					sub.OutputPath)
			} else {
				fmt.Fprintf(w, "  %-10s %-10s   %s\n",
					"", "",
					string(sub.SessionID))
			}
			printReason(sub.Failure(), strings.Repeat(" ", 13))
		}
	}
	for _, sr := range rootSessions {
		printRoot(sr)
	}
}

// harvestAppliesSavedSelection reports whether this harvest run should scope
// native discovery with the saved selection. Index-only maintenance, --all, and
// an explicit --session or --project keep their own scope. A nil config or flag
// set does not apply a selection.
func harvestAppliesSavedSelection(mode harvestMode, flags *harvestFlags, cfg *config.Config) bool {
	if cfg == nil || flags == nil {
		return false
	}
	return mode != harvestIndexOnly && !flags.all && len(flags.sessionIDs) == 0 && flags.project == "" && cfg.Selection.Mode == config.SelectionModeSelected
}
