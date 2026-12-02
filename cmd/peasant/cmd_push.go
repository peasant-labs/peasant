package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/peasant-labs/peasant/internal/animation"
	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/collectiveobservations"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/githooks"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/tui/theme"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
)

// BuildPushCommand constructs the fully wired push cobra command.
func BuildPushCommand() *cobra.Command {
	return buildPushCommand(pushCommandDependencies{})
}

// These dependencies keep transport construction and the upload clock boundary
// explicit. Defaults are the normal Village client and context deadline.
type pushCommandDependencies struct {
	newVillageClient func(string, string, *http.Client) *village.VillageClient
	uploadTimeout    func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	// isTTY reports whether standard input is a terminal a prompt can be
	// answered on. Defaults to the process's own stdin.
	isTTY func() bool
}

func buildPushCommand(deps pushCommandDependencies) *cobra.Command {
	if deps.newVillageClient == nil {
		deps.newVillageClient = village.NewVillageClient
	}
	if deps.uploadTimeout == nil {
		deps.uploadTimeout = context.WithTimeout
	}
	if deps.isTTY == nil {
		deps.isTTY = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	}
	var (
		dryRun                 bool
		force                  bool
		sourceHarness          string
		visibility             string
		license                string
		jsonOutput             bool
		verbose                bool
		quiet                  bool
		nonInteractiveFlag     bool
		requireAutoPublishRule bool
		autoPublishEvent       string
		lastGood               bool
		yesFlag                bool
		annotationIDs          []string
		annotationHash         []string
		timing                 bool
		profileOutput          string
		profileTrace           string
		concurrency            int
		repository             string
		timeout                time.Duration
		sessionIDs             []string
		collectiveRefs         []string
		withoutSubagents       bool
	)

	cmd := &cobra.Command{
		Use:   "push",
		Short: "Push ingested transcripts to peasant online",
		Long: "Upload locally ingested session transcripts to peasant online for sharing and analytics.\n\n" +
			"Performance — the --concurrency default is max(1, NumCPU/2), tuned for the common case: a\n" +
			"steady-state / no-change re-push, where the server manifest skips already-pushed annotations\n" +
			"and unchanged transcripts so very little goes over the wire. A one-time LARGE COLD push (e.g.\n" +
			"hundreds of new transcripts + tens of thousands of new annotations) benefits from a higher\n" +
			"--concurrency. Throughput is bounded by the per-transcript S3 round-trip and peasant online's\n" +
			"CPU — NOT by the DB connection pool: a pooled connection is held only for the brief row\n" +
			"insert (the S3 upload itself holds none), so the peasant online pool (default ~2x its vCPUs) has\n" +
			"headroom. A genuinely cold run of N new transcripts costs roughly\n" +
			"ceil(N / effective-concurrency) x the per-upload round-trip. For such a push set\n" +
			"--concurrency to about 2x NumCPU to scale throughput up to peasant online's capacity; confirm\n" +
			"with --timing. The default stays at max(1, NumCPU/2) — sufficient for the common\n" +
			"steady-state re-push, where the manifest skip means little goes over the wire.)\n\n" +
			"Auto-publish rules — when a rule in hooks.yaml in the config directory binds a session\n" +
			"this push sends (matched against the repository the session was recorded in), the push\n" +
			"publishes collectives-only: private, with no license, and each bound transcript it sent\n" +
			"is shared with its rule's collectives. --visibility and --license are then refused. A\n" +
			"session a paused rule covers, or whose transcript is already public, is not published.\n\n" +
			"Last-good — a session may keep a newer incomplete attempt beside its last-good full\n" +
			"generation. Such a session is refused by default: the incomplete attempt is never\n" +
			"published as the session, and readiness stays not-ready so stale content is never sent\n" +
			"automatically. --last-good publishes the last-good full transcript instead, as an\n" +
			"explicit hand-run choice; it is refused together with --auto-publish-event and\n" +
			"--require-auto-publish-rule, and no generated hook file carries it.\n\n" +
			"Named sessions — --session and --sessions-from push only the sessions they name, with the\n" +
			"subagent sessions of each named main session, nested ones included (--without-subagents\n" +
			"leaves the whole tree out). Every\n" +
			"other narrowing and readiness still applies, with one exception: a subagent session pulled in\n" +
			"with a named session follows that session's saved-selection decision instead of its own branch,\n" +
			"as long as the named session is sent by the same run (subagent sessions often run on worktree\n" +
			"branches you never chose to exclude). A subagent session named on its own keeps its own\n" +
			"check. --dry-run --json prints a plan with one entry\n" +
			"per named session saying what the run would do and why. --collective shares each sent\n" +
			"transcript with the collectives it names, publishing private and unlicensed without\n" +
			"consulting the auto-publish rules for those sessions, so the push asks once before it runs.\n\n" +
			"Exit status — a caller that branches on it, including a generated Git hook, needs the\n" +
			"one distinction it cannot read out of prose: whether anything was published at all.\n\n" +
			"  0  the run succeeded.\n" +
			"  1  the run failed after it had started talking to peasant online, so part of the work\n" +
			"     may be published and recorded as published. That includes a run that sent some\n" +
			"     sessions and could not send one: an upload error, an upload peasant online refused,\n" +
			"     or a failed share. A session that is not ready, left out or unchanged is not a\n" +
			"     failure.\n" +
			"  3  the run failed BEFORE it sent peasant online anything to write — a missing or expired\n" +
			"     login, an unreadable config, a store that would not open, a repository scope that\n" +
			"     would not resolve, a named session the store does not hold, an unknown collective\n" +
			"     (found by the one read that resolves --collective names), or a confirmation that\n" +
			"     could not be asked. Nothing was published and nothing was recorded as published.",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Past argument validation, every failure here is a RUNTIME error
			// (auth gate, unreachable village, pipeline) — not a usage error. Cobra
			// dumps the Usage/Flags block on any RunE error unless silenced, which
			// drowns the actionable one-liner. That matters most from a git hook,
			// where an expired login would otherwise print the whole flag list into
			// every commit. Cobra still prints usage for genuine arg/flag misuse,
			// which it handles before RunE.
			cmd.SilenceUsage = true

			// --last-good is a deliberate, hand-run publication of the last-good
			// full transcript. It is REFUSED together with the hook flags: those
			// exist so a managed hook publishes automatically, and an automatic
			// publication must never send stale last-good content. The flag is
			// never written into a generated hook file, so the refusal is the
			// second half of the same guarantee. Checked before any local work,
			// so a bad combination is reported at once rather than after a run
			// that can exhaust the command's --timeout budget.
			if lastGood && (autoPublishEvent != "" || requireAutoPublishRule) {
				return fmt.Errorf("village push: --last-good cannot be combined with --auto-publish-event or --require-auto-publish-rule; the hook flags exist so a managed hook publishes automatically, and an automatic publication must never send the last-good transcript in place of a newer incomplete attempt; nothing was uploaded; drop --last-good, or publish the last-good by hand without the hook flags")
			}

			ctx := cmd.Context()
			// Honours --config-dir when --config was not given explicitly, so a
			// hook that bound a config directory runs on that directory's
			// configuration rather than silently on the default one.
			cfgPath := resolveConfigPath(cmd)

			level, levelErr := resolveOutputLevel(quiet, verbose)
			if levelErr != nil {
				return levelErr
			}

			// Profile output paths are validated before any push work: a
			// profile that cannot be written must refuse the run rather than
			// publish and then report the evidence is missing.
			if err := validateProfilePaths("village push", "at startup, before credentials were loaded and before any session was read or uploaded", "nothing was uploaded", profileOutput, profileTrace,
				cmd.Flags().Changed("profile-output"), cmd.Flags().Changed("profile-trace")); err != nil {
				return err
			}
			var traceFile *profileTraceFile
			if profileTrace != "" {
				var err error
				traceFile, err = openProfileTraceFile("village push", "nothing was uploaded", profileTrace)
				if err != nil {
					return err
				}
				defer traceFile.discard()
			}
			nonInteractive := nonInteractiveFlag || yesFlag
			isTTY := deps.isTTY()

			// An explicit selection and --collective are checked before any
			// request, the waiting-request lookup included. Every refusal
			// here exits as nothing attempted, matching the exit statuses
			// above, usage refusals included.
			selection, explicit, selectionErr := resolveExplicitSelection(cmd)
			if selectionErr != nil {
				return &pushNothingAttemptedError{cause: selectionErr}
			}
			// A session a review document left out is reported at once, so a
			// run that stops later has still said so.
			inputWarnings := clicontract.NewCollector(cmd.ErrOrStderr(), false)
			for _, warning := range selection.Warnings {
				inputWarnings.Warn(warning)
			}
			explicitCollective := len(collectiveRefs) > 0
			collectiveDecision := clicontract.ConfirmSkippedDryRun
			if explicitCollective {
				if err := refuseExplicitCollectiveFlags(cmd, explicit, visibility); err != nil {
					return &pushNothingAttemptedError{cause: err}
				}
				// Publishing past the auto-publish rules needs one
				// confirmation. A run that cannot show the prompt is refused
				// here, before the collectives are even looked up.
				collectiveDecision = clicontract.PromptPolicy{DryRun: dryRun, JSON: jsonOutput, AssumeYes: nonInteractive, IsTTY: isTTY}.Decide()
				if collectiveDecision == clicontract.ConfirmRefusedNoTTY {
					refusal := collectiveConfirmationRefusal(cmd)
					if jsonOutput {
						if err := printPushRefusalJSON(cmd.OutOrStdout(), refusal.Error(), selection.Warnings); err != nil {
							return err
						}
					}
					return &pushNothingAttemptedError{cause: refusal}
				}
			}

			// An overall time budget for the whole command. The village client's
			// own timeout is PER REQUEST and one push issues several in sequence,
			// so a village that accepts a connection and never answers stalls for
			// minutes with no bound. Unset (the default) keeps a manual push
			// unbounded exactly as before; a git hook always passes one.
			if timeout < 0 {
				return fmt.Errorf(
					"village push: --timeout must not be negative (got %s); it is the overall budget for the whole upload, and a negative budget has no meaning; nothing was uploaded; pass a positive duration such as --timeout 5s, or omit the flag to run without a budget",
					timeout)
			}
			// The waiting-request lookup runs HERE, before the upload's clock
			// starts, and that placement is the whole reason it can be trusted in
			// front of a hook.
			//
			// A reviewer asking for the prompts behind a pull request can only
			// reach the author at a push, and a hook run is the only surface that
			// gets there. But the readiness of a commit must not depend on a
			// convenience: inside the budget below, a village that accepted the
			// connection and stalled would spend the author's commit time on the
			// lookup and could leave a push that used to fit to fail with a
			// deadline the lookup caused. Ahead of the clock, the lookup can
			// spend only its own bound, and it can consume none of the upload's.
			//
			// Credentials are read for it, and read again inside the run exactly
			// as before: the run owns its own login diagnosis, and a login that
			// fails here is reported there with the same message as always.
			var run pushRun

			// The repository being pushed is resolved ONCE, here, ahead of the
			// clock: the lookup below needs its remote, and the upload's scope
			// resolution needs its root, so resolving them separately ran git
			// twice on every hook-triggered push. A resolution that fails leaves
			// both empty, and the scope resolves them itself exactly as it always
			// did.
			run.pushedRoot, run.pushedRemote, _ = pushedRepositoryGit(ctx, repository, cmd.Flags().Changed("repository"))

			if creds, credsErr := auth.LoadCredentialsFrom(configDirOverride(cmd)); credsErr == nil &&
				creds != nil && creds.IsValid() && creds.VillageURL != "" && !jsonOutput {
				// One pooled client, built here and reused by the upload below, so
				// a hook-triggered push opens one set of connections instead of
				// two. It is built only when credentials are already in hand; a run
				// that has to load them itself builds its own client as before. The
				// pool is sized to what a push resolves to when nothing overrides
				// the concurrency, because the upload's own resolution happens
				// inside the budget, after this point — so the upload reuses this
				// client whenever its concurrency fits that pool and builds a wider
				// one when it does not.
				run.sharedClientPoolSize = push.DefaultConcurrencyForCPU(runtime.NumCPU())
				run.sharedClient = deps.newVillageClient(creds.VillageURL, creds.APIKey,
					village.NewPooledHTTPClient(creds.VillageURL, run.sharedClientPoolSize))
				run.sharedClientBaseURL = creds.VillageURL
				run.sharedClientAPIKey = creds.APIKey
				if run.pushedRemote != "" {
					reportWaitingPromptRequests(ctx, cmd, run.sharedClient, run.pushedRemote)
				}
			}

			if timeout > 0 {
				var cancelBudget context.CancelFunc
				ctx, cancelBudget = deps.uploadTimeout(ctx, timeout)
				defer cancelBudget()
			}

			// Everything below runs inside that budget, so it is written as ONE
			// function with a single error return and every failure leaves
			// through the budget check at the bottom. Wrapping only the tail
			// meant an early return under an expired cap escaped raw: a store
			// query came back "sqlite: prepare: interrupted", and repository
			// resolution reported that a perfectly valid repository was not one —
			// which, inside a hook, is the entire diagnosis the user gets.
			run.villageRequested = &atomic.Bool{}
			run.binding = hookBinding(cmd)
			// Preserve the requested containment before any budgeted local work.
			// Credentials, config, or opening the store can consume the budget
			// before scope resolution starts; a recovery printed there must still
			// carry the --repository the caller supplied.
			if cmd.Flags().Changed("repository") && strings.TrimSpace(repository) != "" {
				run.requestedRepository = repository
				if absolute, absErr := filepath.Abs(repository); absErr == nil {
					run.requestedRepository = filepath.Clean(absolute)
				}
			}
			runErr := func(ctx context.Context) error {

				// --quiet promises errors, a waiting prompt request, and one final
				// result line. Structured
				// diagnostics below error level are fail-safe notes about degraded
				// service - a manifest that could not be fetched, quality metrics that
				// could not be read - not failures, and a hook fires on every commit.
				// Route them out for the duration of this command; errors still pass.
				if level == outputQuiet {
					previousLogger := slog.Default()
					slog.SetDefault(slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelError})))
					defer slog.SetDefault(previousLogger)
				}

				creds, err := auth.LoadCredentialsFrom(configDirOverride(cmd))
				if err != nil {
					return fmt.Errorf("load credentials: %w", err)
				}
				if creds == nil || !creds.IsValid() {
					return fmt.Errorf("not logged in — run 'peasant village login' first")
				}
				if creds.VillageURL == "" {
					return fmt.Errorf("peasant online URL is not set — run 'peasant village login' to re-link your account")
				}

				cfg, err := loadRunConfig(cmd, cfgPath, dryRun)
				if err != nil {
					return fmt.Errorf("load config: %w", err)
				}

				// A configured level this version cannot apply refuses the push
				// outright. Publishing under a weaker level than the user chose
				// would send content they believe is protected, and no weaker level
				// is a substitute, so there is nothing safe to fall back to.
				//
				// Checked here, before the store is opened or any candidate is
				// queried: an unrunnable configuration should be reported at once
				// rather than after work that can exhaust the command's --timeout
				// budget and report a deadline instead of the real cause.
				if !config.RedactionLevelSupported(cfg.Redaction.Level) {
					return &config.UnsupportedRedactionLevelError{
						Level:     cfg.Redaction.Level,
						Source:    configSourceDescription(cfgPath),
						Operation: "village push",
						Step:      "before the session store was opened and before any session was uploaded",
						Impact:    "Nothing was published and nothing was recorded as published.",
					}
				}

				// Resolve the effective upload concurrency: --concurrency (if set)
				// overrides push.concurrency config, which overrides the CPU-derived
				// default max(1, NumCPU/2). An explicit --concurrency <= 0 is rejected
				// with an actionable error. This value sizes BOTH the upload
				// parallelism and the HTTP connection pool.
				resolvedConcurrency, err := push.ResolveConcurrency(
					cmd.Flags().Changed("concurrency"), concurrency, cfg.Push.Concurrency, runtime.NumCPU())
				if err != nil {
					return err
				}
				fs := &ingest.OSFileSystem{}

				// Not having configured Peasant is the DEFAULT state, not an
				// error and not a result: under --quiet — which is what a git
				// hook runs — this printed on every commit and every push, and
				// named a remedy that needs a terminal a hook does not have.
				if cfgPath != "" && level != outputQuiet {
					if _, statErr := os.Stat(cfgPath); os.IsNotExist(statErr) {
						fmt.Fprintf(cmd.ErrOrStderr(), "notice: no config found at %s — using defaults. Run 'peasant kickstart' to configure.\n", cfgPath)
					}
				}

				// Deprecation note for the retired `push.fields.projectHash` key. The
				// project hash is now always sent (salted, non-correlatable); the key
				// is parsed but ignored. Stderr so --json stdout stays clean.
				if cfg.Push.Fields.HasDeprecatedProjectHashKey() {
					noteCfgPath := cfgPath
					fmt.Fprintf(cmd.ErrOrStderr(),
						"note: 'push.fields.projectHash' in %s is deprecated and ignored. "+
							"project.hash is a per-install SALTED digest (not the raw remote URL), so sending it leaks nothing, "+
							"and peasant online requires it to group your sessions by project — it is now always sent. "+
							"To silence this note, remove the 'push.fields.projectHash' line from %s.\n",
						noteCfgPath, noteCfgPath)
				}

				resolvedOutput, resolveErr := ingest.NewResolvedPath(cfg.Output.BasePath)
				if resolveErr != nil {
					return fmt.Errorf("resolve output path: %w", resolveErr)
				}
				cfg.Output.BasePath = string(resolvedOutput)

				db, err := openRunStore(cmd, dryRun, string(resolvedOutput), cfg.Write, storeUpgradeProgressAuto)
				if err != nil {
					// A store whose open would run the one-time search index
					// repair is refused here, before any village request, so the
					// run-level nothing-attempted wrap below marks it for every
					// caller: a generated hook with or without a rule reports
					// that nothing reached peasant online, and a script gets
					// the nothing-attempted status.
					return fmt.Errorf("open analytics store: %w", err)
				}
				defer db.Close()

				// Fail fast on a bad --license flag: an invalid value would otherwise be
				// rejected per-session at the client-side schema pre-flight, failing every
				// upload with the same error. One upfront message is clearer.
				if license != "" && !schema.License(license).IsValid() {
					return fmt.Errorf("invalid --license %q (valid: %s)", license, schema.LicenseMenu())
				}

				// Same treatment for --visibility, against the same kind of closed
				// contract set. It used to accept any string, so a typo was taken as
				// a visibility, silently resolved to the default, and reported as
				// applied: a consent boundary answering a question nobody asked.
				// The flag also changes transcripts that are already published, so
				// a value this version would downgrade is refused rather than
				// applied as private: on a transcript shared with collectives that
				// would take their access away, the opposite of what was asked.
				// The pipeline refuses it too; this answers before any work.
				if visibility != "" {
					requested := schema.Visibility(visibility)
					if !requested.IsValid() {
						return fmt.Errorf("invalid --visibility %q (valid: %s)", visibility, config.ImplementedVisibilityMenu())
					}
					if refusal := config.VisibilityChangeRefusal(requested); refusal != nil {
						return fmt.Errorf("invalid --visibility %q: %w", visibility, refusal)
					}
				}

				runCfg := push.PipelineConfig{
					DryRun:         dryRun,
					Force:          force,
					SourceProvider: sourceHarness,
					Visibility:     schema.Visibility(visibility),
					License:        schema.License(license),
					// A flag is an explicit request, so it also changes a
					// transcript the village already holds. Without one an update
					// keeps the visibility and license the transcript has there;
					// the configured defaults apply to a first publish only. A
					// hook passes neither flag.
					ChangeVisibility: visibility != "",
					ChangeLicense:    license != "",
					JSONOutput:       jsonOutput,
					Verbose:          verbose,
					Quiet:            level == outputQuiet,
					Concurrency:      resolvedConcurrency,
					CommandBinding:   run.binding.Command(),
					LastGood:         lastGood,
				}
				if cmd.Flags().Changed("repository") {
					// An empty --repository is rejected rather than ignored. The
					// flag's only purpose is to confine a push to one repository, so
					// silently degrading it to no confinement at all turns a
					// containment request into the opposite.
					if strings.TrimSpace(repository) == "" {
						return fmt.Errorf(
							"village push: --repository was given an empty value; the flag exists to confine this push to one repository's sessions, and an empty value would confine nothing and upload every configured session instead; nothing was uploaded; pass a path inside the repository you meant (--repository . for the working directory), or drop the flag if you really do want every configured session")
					}
					scope, scopeErr := run.resolveScope(ctx, db, repository)
					if scopeErr != nil {
						return scopeErr
					}
					runCfg.Repository = scope
					// Report the resolved scope, so a push that uploads nothing is
					// self-diagnosing rather than silent. Suppressed under --quiet,
					// which is what a hook runs with.
					if level != outputQuiet {
						fmt.Fprintf(cmd.ErrOrStderr(), "scope: %s\n", scope.Describe())
					}
				}
				// Branch-aware selection filter. When selection.mode=selected,
				// push honors the configured projects/branches (composing with
				// --source-harness and the wizard). mode != selected => nil (no
				// filter; push everything otherwise eligible).
				if cfg.Selection.Mode == config.SelectionModeSelected {
					matcher := cfg.SelectionMatcher()
					selection, selectionErr := preparePushSelection(
						ctx, db, matcher, ingest.NewPhysicalPathResolver(),
					)
					if selectionErr != nil {
						return selectionErr
					}
					runCfg.Selection = selection
				}

				// --session and --sessions-from pin the run to the sessions they
				// name, with the subagent sessions of each. The selection is an
				// AND: every other narrowing still applies, and the plan reports
				// what each one decided. A subagent session pulled in with a
				// named session follows that session's saved-selection decision
				// rather than its own (see push.PipelineConfig.InheritSelection).
				var expanded expandedSelection
				var knownSessions map[string]bool
				if explicit {
					var expandErr error
					expanded, expandErr = expandSubagents(ctx, db, selection.IDs, withoutSubagents)
					if expandErr != nil {
						return expandErr
					}
					var unknown []string
					unknown, knownSessions, expandErr = unknownSessions(ctx, db, selection.IDs)
					if expandErr != nil {
						return expandErr
					}
					if len(unknown) > 0 && !dryRun {
						refusal := unknownSessionRefusal(unknown)
						if jsonOutput {
							if err := printPushRefusalJSON(cmd.OutOrStdout(), refusal.Error(), selection.Warnings); err != nil {
								return err
							}
						}
						return refusal
					}
					runCfg.FilterSessionIDs = expanded.ids()
					runCfg.InheritSelection = expanded.inheritance()
				}

				// Home paths and PII are stripped from metadata on the way out even
				// for a session imported before redaction existed, or under a level
				// this version no longer offers. The resolution and its wording are
				// shared with every other surface rather than phrased here, which is
				// how the same configuration used to produce a different level
				// depending on which command read it.
				//
				// It is built HERE, before the wizard, because the wizard's preview
				// shows each transcript as it will be published. One redactor serves
				// both, so what the user reads on the selection page and what the
				// pipeline uploads cannot be redacted by two different objects. The
				// raised-level disclosure is still printed after the wizard, where it
				// was, so the message order on stderr is unchanged.
				redactionPolicy := config.ResolveRedactionPolicy(cfg.Redaction.Level)
				effectiveLevel := redactionPolicy.Effective
				userPatterns, patErr := config.CustomPatternsToUserPatterns(cfg.Redaction.CustomPatterns)
				if patErr != nil {
					return fmt.Errorf("build push redactor: %w", patErr)
				}
				pushRedactor, err := redact.NewRedactor(effectiveLevel, userPatterns, resolveXDGPaths(cmd))
				if err != nil {
					return fmt.Errorf("create push redactor: %w", err)
				}

				// Run the push wizard for interactive confirmation.
				// Skipped for --dry-run, --json, non-TTY, --non-interactive/--yes,
				// or --last-good. The last-good flag skips it because the wizard
				// previews the newer attempt while the push sends the last-good
				// authority, and a session with a latest attempt is not even
				// selectable in the wizard; the flag does NOT imply
				// --non-interactive, so the public-consent prompt below still
				// applies.
				if pushWizardEnabled(dryRun, jsonOutput, isTTY, nonInteractive, lastGood, explicit) {
					wizQuery := push.PushCandidateQuery{
						Force:          force,
						SourceProvider: sourceHarness,
						Method:         cfg.Push.Method,
						Sources:        cfg.Push.Sources,
					}
					wizardIDs, wizErr := runPushWizard(
						ctx, db, theme.New(themeModeFor(cfg)),
						wizQuery, runCfg.Selection,
						push.NewPublishedTurns(storedSessionEntries(ctx, db), pushRedactor),
					)
					if wizErr != nil {
						return wizErr
					}
					if wizardIDs == nil {
						// User cancelled.
						return nil
					}
					runCfg.FilterSessionIDs = wizardIDs
				}

				// The auto-publish rules the developer set up decide the audience
				// of the sessions they bind: such a push publishes private, sends
				// no license, and shares each transcript it sends with its rule's
				// collectives. The sessions this push would send are matched
				// here, after every narrowing, so the rules see what is sent.
				event := schema.AutoPublishEvent(autoPublishEvent)
				if event != "" && (!requireAutoPublishRule || !event.IsValid()) {
					return fmt.Errorf("village push: --auto-publish-event requires --require-auto-publish-rule and a supported hook event; nothing was uploaded")
				}
				var autoPublish autoPublishPlan
				var collectiveIDs []schema.VillageUUID
				var collectiveNames []string
				if explicitCollective {
					// --collective is the developer's own publish action, so
					// the rules are not consulted and a paused rule does not
					// hold a session it names. Resolving the names is a read a
					// dry run makes too: an unknown name fails here, in the
					// plan, rather than at upload. The lookup client has no
					// request observer yet, so a refusal below still exits as
					// nothing attempted.
					lookup := run.sharedClient
					if lookup == nil {
						lookup = deps.newVillageClient(creds.VillageURL, creds.APIKey, village.NewPooledHTTPClient(creds.VillageURL, 1))
					}
					var refErr error
					collectiveIDs, collectiveNames, refErr = resolveCollectiveRefs(ctx, lookup, collectiveRefs)
					if refErr != nil {
						refusal := fmt.Errorf("village push: %w", refErr)
						if jsonOutput {
							if err := printPushRefusalJSON(cmd.OutOrStdout(), refusal.Error(), selection.Warnings); err != nil {
								return err
							}
						}
						return refusal
					}
					autoPublish = explicitSharePlan(expanded.ids(), collectiveIDs)
					runCfg.PinnedSessionIDs = autoPublish.pinned
					cfg, runCfg = push.CollectiveAudience(cfg, runCfg)
					if collectiveDecision == clicontract.ConfirmAsk {
						candidates, queryErr := push.QueryPushCandidates(ctx, db, push.PushCandidateQuery{
							Force: runCfg.Force, SourceProvider: runCfg.SourceProvider, Method: cfg.Push.Method, Sources: cfg.Push.Sources,
						})
						if queryErr != nil {
							return fmt.Errorf("village push: read the sessions to confirm: %w; nothing was uploaded", queryErr)
						}
						kept, _ := push.NarrowCandidates(candidates, runCfg)
						confirmed, promptErr := promptCollectiveConfirmation(cmd.InOrStdin(), cmd.ErrOrStderr(), len(kept), collectiveNames)
						if promptErr != nil {
							return promptErr
						}
						if !confirmed {
							fmt.Fprintln(cmd.ErrOrStderr(), "village push: not confirmed; nothing was published")
							return nil
						}
					}
				} else {
					var planErr error
					autoPublish, planErr = planAutoPublish(ctx, cmd, db, cfg, runCfg, requireAutoPublishRule, event)
					if planErr != nil {
						return planErr
					}
					runCfg.PinnedSessionIDs = autoPublish.pinned
				}
				if autoPublish.publicHeld == nil {
					autoPublish.publicHeld = &sync.Map{}
				}
				if !explicitCollective && autoPublish.bound() {
					if len(autoPublish.collectives) > 0 {
						if flagErr := refuseAudienceFlagsUnderRules(cmd); flagErr != nil {
							return flagErr
						}
					}
					cfg, runCfg = push.CollectiveAudience(cfg, runCfg)
					reportAutoPublishPlan(cmd.ErrOrStderr(), level == outputQuiet, autoPublish)
				}

				if redactionPolicy.Raised() {
					fmt.Fprintln(cmd.ErrOrStderr(),
						quietAware(level, redactionPolicy.Disclosure(), redactionPolicy.BriefDisclosure()))
				}

				visibilityPolicy := config.EffectiveVisibility(runCfg.Visibility, cfg)
				effectiveVisibility := visibilityPolicy.Effective
				if visibilityPolicy.Downgraded() {
					fmt.Fprintln(cmd.ErrOrStderr(),
						quietAware(level, visibilityPolicy.Disclosure(), visibilityPolicy.BriefDisclosure()))
				}

				// The last-good publication is an explicit consent statement: the
				// user asked to send the last-good full transcript in place of a
				// newer incomplete attempt, and that choice must be on the record
				// before anything leaves the machine. --quiet still prints it in
				// brief, exactly like the other disclosures above.
				if lastGood {
					fmt.Fprintln(cmd.ErrOrStderr(), quietAware(level,
						"warning: --last-good publishes the last-good full transcript instead of the newer incomplete attempt. The newer attempt is never sent. This is an explicit, hand-run choice: it cannot be combined with the auto-publish hook flags, and no hook file ever carries it.",
						"warning: --last-good publishes the last-good full transcript instead of the newer incomplete attempt."))
				}

				// The redaction report is the published-content record CI logs
				// retain, so it is printed for the pushes that actually happen. It
				// used to sit inside the public-visibility branch below, which no
				// input reaches any more, so no push printed it at all. --quiet
				// suppresses it (errors, a waiting prompt request, and the final
				// result line), and a dry run
				// publishes nothing to keep a record of.
				if !dryRun && !jsonOutput && level != outputQuiet {
					reportSessions, queryErr := pushCandidates(ctx, db, force, sourceHarness)
					if queryErr != nil {
						// The record is informational: losing it must not fail a push
						// that would otherwise publish. Saying so is the honest form.
						fmt.Fprintf(cmd.ErrOrStderr(),
							"warning: the redaction record for this push could not be produced (%v); the upload itself is unaffected\n",
							queryErr)
					} else {
						// Narrowed exactly the way the pipeline narrows, through the
						// same shared helpers, so the record describes what will be
						// published rather than everything that might have been.
						reportSessions, _ = push.NarrowCandidates(reportSessions, runCfg)
						// Nothing to publish is not a publication to keep a record
						// of, and the empty-state line below already says what
						// happened. A hook reaches that state on most commits.
						if len(reportSessions) > 0 {
							// effectiveLevel is the level the redactor injected into
							// the pipeline below is built at, so the record names the
							// protection this push actually applies rather than a
							// flag recorded by an earlier import.
							printRedactionReport(cmd.ErrOrStderr(),
								buildRedactionRecord(cmd.Context(), reportSessions, db, effectiveLevel))
						}
					}
				}

				// Public visibility is consent-gated here. Publication itself starts
				// private, then the authoritative owner update converges it to the
				// requested public state. Do NOT move the redaction record inside this
				// condition: the record belongs to every push.
				//
				// --json is an output format, never consent. A prompt would
				// corrupt the one JSON document on stdout, so under --json the
				// prompt is never shown: an explicit --yes/--non-interactive
				// publishes, and anything else is refused here, before the
				// client that makes the first peasant online request exists, so
				// the refusal exits as "nothing attempted".
				publicPush := !dryRun && effectiveVisibility == config.VisibilityPublic
				if publicPush && jsonOutput && !nonInteractive {
					if err := printPushRefusalJSON(cmd.OutOrStdout(), publicConsentJSONRefusal, selection.Warnings); err != nil {
						return err
					}
					return errors.New("village push: " + publicConsentJSONRefusal)
				}
				if !dryRun && !jsonOutput && effectiveVisibility == config.VisibilityPublic {
					consented, promptErr := promptPublicConsent(cmd.InOrStdin(), cmd.ErrOrStderr(), nonInteractive, isTTY)
					if promptErr != nil {
						return fmt.Errorf("consent prompt: %w", promptErr)
					}
					if !consented {
						// User declined or non-TTY without --yes: abort with exit 0.
						return nil
					}
				}

				client := run.sharedClient
				if client == nil || run.sharedClientBaseURL != creds.VillageURL || run.sharedClientAPIKey != creds.APIKey || resolvedConcurrency > run.sharedClientPoolSize {
					// No client was built ahead of the clock, or the credentials or
					// the requested parallelism differ from what it was built for:
					// build one sized to the concurrency, exactly as before.
					client = deps.newVillageClient(creds.VillageURL, creds.APIKey,
						village.NewPooledHTTPClient(creds.VillageURL, resolvedConcurrency))
				}
				client.SetRequestObserver(run.markVillageRequest)
				runCfg.UpdateHold = autoPublish.updateHold(db, creds, client)
				observations := collectiveobservations.New(collectiveobservations.Dependencies{Store: db, ConfigHome: configDirOverride(cmd), NewIdentityReader: func(auth.Credentials) collectiveobservations.IdentityReader { return client }})
				pipeline, err := push.NewPipeline(db, client, creds, cfg, fs, runCfg, pushRedactor, cmd.ErrOrStderr(), push.WithObservations(observations, time.Now))
				if err != nil {
					return fmt.Errorf("create push pipeline: %w", err)
				}

				if dryRun {
					// Under --json stdout carries the one document and nothing
					// else; the document's own counts say it was a forecast.
					if level != outputQuiet && !jsonOutput {
						fmt.Fprintf(cmd.OutOrStdout(), "Dry run — no uploads will be made\n\n")
					}
				} else if !jsonOutput && level != outputQuiet {
					fmt.Fprintf(cmd.OutOrStdout(), "Pushing to %s as @%s...\n\n",
						creds.VillageURL, creds.Username)
				}

				// Animation for non-dry-run, non-JSON, non-quiet modes.
				var stopAnim func()
				if !dryRun && !jsonOutput && level != outputQuiet {
					animCtx, animCancel := context.WithCancel(ctx)
					anim := animation.NewRenderer(os.Stderr, animation.PushAnimation())
					go anim.Run(animCtx)
					stopAnim = func() {
						animCancel()
						anim.Wait()
						anim.Clear()
					}
				}

				// Build the annotation selection from --annotation-id / --annotation-hash.
				// An empty selection means "push every system annotation" (the
				// historical all-or-nothing behaviour). When the user names specific
				// annotations, only those are published — this is the CLI counterpart
				// of the share wizard's label-selection step.
				annSelection := buildAnnotationSelection(annotationIDs, annotationHash)

				// When a branch-aware session selection is active, narrow the
				// annotation push to annotations whose target session is selected
				// (reusing the SAME ApplySelection used for the session push, applied
				// to all push-eligible sessions). Annotations not tied to a session
				// are unaffected. mode != selected => runCfg.Selection is nil => no
				// session gate, so annotation behavior is unchanged.
				if runCfg.Selection != nil || runCfg.Repository != nil || runCfg.PinnedSessionIDs != nil {
					// AllPushableSessions (NOT the narrower unpushed session-push set):
					// annotations push on their own cadence, so the gate must admit
					// annotations for ALL selected sessions, including already-pushed
					// ones. Do NOT "dedupe" this with the session pipeline's query —
					// that would drop annotations for selected-but-already-pushed
					// sessions. Sessions without metrics are absent here (held from
					// push), so their annotations are held too — consistent with the
					// SessionsWithoutMetrics held-back design.
					allRows, selErr := db.AllPushableSessions(ctx)
					if selErr != nil {
						return fmt.Errorf("query sessions for annotation selection: %w", selErr)
					}
					keptForAnn, _ := push.NarrowCandidates(allRows, runCfg)
					sessIDs := make(map[string]bool, len(keptForAnn))
					for _, s := range keptForAnn {
						sessIDs[s.SessionID] = true
					}
					annSelection.SessionIDs = sessIDs
					// Under a repository scope, an annotation with no target session
					// is published only when it targets one of that repository's own
					// project identities. Anything Peasant cannot attribute to this
					// repository is withheld rather than swept along.
					if runCfg.Repository != nil {
						hashes := make(map[string]bool)
						for _, hash := range runCfg.Repository.Hashes() {
							hashes[hash] = true
						}
						annSelection.RepositoryProjectHashes = hashes
					}
				}

				// --timing: thread a perf.Collector through the run context so the
				// pipeline (per-session redact + per-upload httptrace split) and the
				// annotation path (per-batch timing) record into it. Off by default —
				// runCtx == ctx and every recorder resolves to Nop (no overhead).
				//
				// --profile-output shares this ONE collector rather than building a
				// second profiler: the same recorder feeds the legacy timing rollup
				// and the JSON v1 profile document, plus an optional JSONL trace
				// sink when --profile-trace names one.
				runCtx := ctx
				var timingCollector *perf.Collector
				profileEnabled := strings.TrimSpace(profileOutput) != ""
				if timing || profileEnabled {
					var traceSink *perf.JSONLTraceSink
					if traceFile != nil {
						traceSink = perf.NewJSONLTraceSink(traceFile)
					}
					if traceSink != nil {
						timingCollector = perf.NewCollectorWithOptions(nil, traceSink, perf.Options{Enabled: true})
					} else {
						timingCollector = perf.NewCollector()
					}
					runCtx = perf.ContextWithRecorder(ctx, timingCollector)
				}

				// The profile's own run span brackets the measured stages so the
				// document carries at least the run itself even before per-stage
				// pipeline instrumentation records finer spans.
				profileStart := time.Now().UTC()
				var profileRunSpan perf.Span
				if profileEnabled {
					profileRunSpan = timingCollector.StartSpan(perf.StagePushRun,
						perf.Attributes{perf.AttrSelectionMode: string(cfg.Selection.Mode)})
					runCtx = perf.ContextWithParentSpan(runCtx, profileRunSpan.ID())
				}

				// Complete transcript publishing before starting annotation publishing.
				// Each stage retains its existing internal concurrency; the barrier makes
				// transcript-backed annotation targets visible before validation runs.
				result, transcErr, annSummary, annErr := runPushStages(
					runCtx,
					func(ctx context.Context) (*push.PushResult, error) {
						return pipeline.Run(ctx)
					},
					func(ctx context.Context, published *push.PushResult) (*push.AnnotationPushSummary, error) {
						selection := annotationSelectionForRun(annSelection, runCfg.FilterSessionIDs != nil || runCfg.PinnedSessionIDs != nil, published)
						return push.PushAnnotationsSelected(ctx, client, db, selection, dryRun, resolvedConcurrency)
					},
				)
				if annSummary != nil {
					prefix := clicommand.Prefix(run.binding.Command())
					for index := range annSummary.Unpublishable {
						annSummary.Unpublishable[index] = annSummary.Unpublishable[index].WithCommandPrefix(prefix)
					}
				}

				// Recorded before any early return below, so a budget error can say
				// what did and did not reach the village.
				run.result = result
				if result != nil {
					for _, session := range result.Sessions {
						if session.HeldReason != "" {
							fmt.Fprintf(cmd.ErrOrStderr(), "auto-publish: session %s was not published: %s\n", session.SessionID, session.HeldReason)
						}
					}
				}
				run.annotationSummary = annSummary

				// Under an auto-publish rule, each transcript the run sent is
				// shared with its rule's collectives. Nothing is shared on a dry
				// run, and a run that sent nothing shares nothing.
				var shared []schema.SyncPushSessionResult
				var shareErr error
				if len(autoPublish.collectives) > 0 && !dryRun {
					shared, shareErr = push.RuleShare{Store: db, Village: pipeline.CollectiveSharer(client), Creds: creds, Retry: run.repositoryCommand() + " --force"}.Run(runCtx, result, autoPublish.collectives)
				}

				// The per-session plan of an explicit selection: one entry per
				// requested session, each restating what the run decided.
				var plan *jsonPushPlan
				if explicit && result != nil {
					entries, explainErr := explainRequested(ctx, db, planInputs{
						selection: expanded, known: knownSessions, result: result, runCfg: runCfg, cfg: cfg,
						autoPublish: autoPublish, collectives: collectiveIDs, refs: collectiveRefs, shared: shared, dryRun: dryRun,
					})
					if explainErr != nil {
						return explainErr
					}
					plan = &jsonPushPlan{
						DryRun:            dryRun,
						Collectives:       []planCollective{},
						Visibility:        string(config.EffectiveVisibility(runCfg.Visibility, cfg).Effective),
						NeedsConfirmation: explicitCollective && !nonInteractive,
						Plan:              entries,
						inputWarnings:     selection.Warnings,
					}
					for i, id := range collectiveIDs {
						plan.Collectives = append(plan.Collectives, planCollective{ID: id, Name: collectiveNames[i]})
					}
				}

				// Close the profile run span over the measured stages. A failed
				// stage marks the run failed; an empty run that reached no error
				// is still an honestly measured ok run.
				profileEnd := time.Now().UTC()
				if profileRunSpan != nil {
					outcome := perf.OutcomeOK
					annotationFailed := annSummary != nil && (annSummary.Errors > 0 || len(annSummary.Unpublishable) > 0)
					// The same counts the summary prints: with a plan, a session
					// that is not ready was not sent, which is not a failure.
					transcriptFailed := result == nil || runCounts(result, plan).Errors > 0
					if transcErr != nil || annErr != nil || transcriptFailed || annotationFailed {
						outcome = perf.OutcomeFailed
						// Command errors can carry paths or remote response bodies.
						// Record a fixed diagnostic, never their raw text.
						timingCollector.Error(perf.StagePushRun, errors.New("Push stages failed; inspect the command result before retrying affected sessions"), nil)
					}
					profileRunSpan.End(outcome, nil)
				}

				// Stop animation before printing results.
				if stopAnim != nil {
					stopAnim()
				}

				// Emit the timing rollup (stderr) and per-upload JSONL log. Done before
				// the result-nil/empty branches below so timing is reported on every
				// real run regardless of push outcome. JSONL path is announced on
				// stderr so --json stdout stays clean.
				if timingCollector != nil && timing {
					if rollupErr := perf.WriteRollup(cmd.ErrOrStderr(), timingCollector.Rollup()); rollupErr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: write timing rollup: %v\n", rollupErr)
					}
					if !dryRun {
						if logPath, logErr := writeTimingLog(timingCollector, stateDirOverride(cmd), "push"); logErr != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "warning: write timing log: %v\n", logErr)
						} else if logPath != "" {
							fmt.Fprintf(cmd.ErrOrStderr(), "timing log written to %s\n", logPath)
						}
					}
				}

				// Write the JSON v1 profile file and its human summary on stderr.
				// Done next to the timing report so a profile exists on every real
				// run regardless of push outcome, and --json/--quiet stdout stays
				// exactly what it is without profiling.
				if profileEnabled {
					writtenTrace := ""
					if traceFile != nil {
						if err := traceFile.finish(profileTrace); err != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", err)
						} else {
							writtenTrace = profileTrace
						}
					}
					sessionCount := 0
					if result != nil {
						sessionCount = len(result.Sessions)
					}
					writePushProfile(cmd.ErrOrStderr(), timingCollector, profileOutput, writtenTrace, perf.ProfileRun{
						RunID:            fmt.Sprintf("push-%s-%d", profileStart.Format("20060102T150405"), os.Getpid()),
						StartedAt:        profileStart,
						EndedAt:          profileEnd,
						ProfiledSubject:  "push",
						SelectionMode:    string(cfg.Selection.Mode),
						SessionCount:     sessionCount,
						ConcurrencyLimit: resolvedConcurrency,
					}, level != outputQuiet)
				}

				// Handle nil transcript result (pipeline returned nothing — fatal).
				if result == nil {
					if transcErr != nil {
						return transcErr
					}
					return fmt.Errorf("push pipeline returned nil result")
				}

				// Handle empty transcript state. EmptyReason already names which
				// narrowing removed every candidate, states that --force cannot widen
				// one, and gives the next command; a separate note here restated the
				// same fact a third time.
				if result.EmptyReason != "" {
					if jsonOutput {
						return printPushJSONWithPlan(cmd.OutOrStdout(), result, annSummary, annErr, plan)
					}
					if plan != nil && level != outputQuiet {
						printPushPlan(cmd.OutOrStdout(), plan)
					}
					// EmptyReason is the final result line — kept even under --quiet.
					// When the rules held every session, the reasons were printed
					// and --force would not change them, so the line says so.
					if len(autoPublish.held) > 0 && len(autoPublish.pinned) == 0 {
						fmt.Fprintf(cmd.OutOrStdout(), "auto-publish: nothing was published; the auto-publish rules held %d session(s) for the reasons printed above\n", len(autoPublish.held))
					} else {
						fmt.Fprintln(cmd.OutOrStdout(), result.EmptyReason)
					}
					if level != outputQuiet && (annSummary != nil || annErr != nil) {
						printAnnotationSummary(cmd.OutOrStdout(), annSummary, annErr, dryRun)
					} else if level == outputQuiet {
						printQuietUnpublishableNotice(cmd.ErrOrStderr(), annSummary, run.repositoryCommand())
					}
					return annErr
				}

				// Print results, routed by the resolved verbosity (--json unaffected).
				if jsonOutput {
					if err := printPushJSONWithPlan(cmd.OutOrStdout(), result, annSummary, annErr, plan); err != nil {
						return err
					}
				} else if level == outputQuiet {
					printPushResultLine(cmd.OutOrStdout(), runCounts(result, plan), dryRun)
					// --quiet suppresses the annotation summary, but content
					// that will NEVER be published is not a summary detail: a
					// hook would otherwise report a clean push on every commit
					// while silently leaving those annotations behind forever.
					// One line, only when there is something to say, naming the
					// command that shows which and how to clear them.
					printQuietUnpublishableNotice(cmd.ErrOrStderr(), annSummary, run.repositoryCommand())
				} else {
					printPushSummary(cmd.OutOrStdout(), result, runCounts(result, plan), dryRun, level == outputVerbose)
					if plan != nil {
						printPushPlan(cmd.OutOrStdout(), plan)
					}
					// Errors-by-type table: typed-category breakdown that complements
					// the per-session writePushErrorLog. Default + verbose only;
					// suppressed under --quiet (handled by the branch above). --json
					// stdout is never touched (separate branch).
					printErrorSummaryTable(cmd.OutOrStdout(), result)
					// Surface the annotation summary whenever there is anything to
					// report: candidates considered, retractions propagated (a
					// pure-retraction run has Total 0), a whole-push skip reason, or an
					// error. Retraction propagation must be observable.
					if annSummary != nil && (annSummary.Total > 0 || annSummary.Retracted > 0 || annSummary.SkipReason != "" || len(annSummary.Unpublishable) > 0 || annErr != nil) {
						printAnnotationSummary(cmd.OutOrStdout(), annSummary, annErr, dryRun)
					}
				}

				// On any upload failure, dump per-session error detail to a log file
				// (the summary only shows a count) and point the user at it. The path
				// is announced on STDERR so it never pollutes --json/stdout.
				if !dryRun && (runCounts(result, plan).Errors > 0 || annErr != nil) {
					if logPath, logErr := writePushErrorLog(result, runCounts(result, plan), annSummary, annErr, creds.VillageURL, stateDirOverride(cmd)); logErr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not write push error log: %v\n", logErr)
					} else {
						fmt.Fprintf(cmd.ErrOrStderr(), "error details written to %s\n", logPath)
					}
				}

				// Share failures are printed here, so the budget explanation below
				// cannot hide them.
				shareFailure := reportAutoPublishShares(cmd.ErrOrStderr(), level == outputQuiet || jsonOutput, shared, shareErr)

				// Return the fatal errors (transcript before annotation, then
				// sharing). The budget check below turns them into the budget's own
				// explanation when the cap is what ended the run.
				// A real run that reached peasant online and could not send a
				// session failed, even though the others went out: exit 1 says
				// part of the work may be published.
				var sessionsFailed error
				if !dryRun && run.reachedVillage() {
					sessionsFailed = failedSessionsError(result, plan)
				}
				return errors.Join(firstPushStageError(transcErr, annErr), shareFailure, sessionsFailed)
			}(ctx)

			// A budget that ran out is reported as itself: the raw "context
			// deadline exceeded" — or whichever local call happened to notice the
			// cancellation first — names neither the budget nor how to finish the
			// upload.
			runErr = applyUploadBudgetError(timeout, ctx.Err(), runErr, run)
			// A failure that never reached the village exits with a status of
			// its own, so a generated hook can say so instead of describing an
			// upload that never started.
			if runErr != nil && !run.reachedVillage() {
				return &pushNothingAttemptedError{cause: runErr}
			}
			return runErr
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be pushed without uploading")
	cmd.Flags().BoolVar(&force, "force", false, "Re-push all sessions (including already-pushed ones)")
	cmd.Flags().StringVar(&sourceHarness, "source-harness", "", sourceHarnessHelp())
	cmd.Flags().StringVar(&visibility, "visibility", "", fmt.Sprintf("Override visibility for this run (%s). Also changes every already-published session the run selects, including ones shared with collectives on peasant online, which otherwise keep the visibility they have there", config.ImplementedVisibilityMenu()))
	cmd.Flags().StringVar(&license, "license", "", fmt.Sprintf("Override the content license for this run (%s). Also relicenses every already-published session the run selects; a Creative Commons grant cannot be withdrawn. Without it an update keeps the license a transcript has on peasant online, except that a session with no publication receipt for this peasant online account on this machine is sent the configured license", schema.LicenseMenu()))
	cmd.Flags().BoolVar(&jsonOutput, defaults.JSONFlagName, false, "Output as JSON instead of human-readable")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "Show per-session detail")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "Suppress the summary and redaction report; print only errors, a waiting prompt request, and a final result line")
	cmd.Flags().StringVar(&autoPublishEvent, "auto-publish-event", "", "Require consent for this hook event (post-commit or pre-push)")
	cmd.Flags().BoolVar(&requireAutoPublishRule, "require-auto-publish-rule", false, "Publish only sessions currently bound by an active auto-publish rule (used by rule-installed hooks)")
	cmd.Flags().BoolVar(&lastGood, "last-good", false, "Publish the last-good full transcript when a newer incomplete attempt is kept beside it. A hand-run choice: it skips the push wizard (the wizard previews the newer attempt, while this flag publishes the last-good authority) and does not imply --non-interactive, so the public-consent prompt still applies. It is refused together with --auto-publish-event/--require-auto-publish-rule and is never written into a hook file, so an automatic publication never sends stale last-good content. The store resolves the last-good authority server-side, so no session or generation identifier is accepted")
	cmd.Flags().BoolVar(&nonInteractiveFlag, "non-interactive", false, "Run without the interactive wizard or public-consent prompt (for CI/scripts)")
	// Generated git hooks run this command with --non-interactive; the
	// store upgrade check treats that run as a hook.
	declareStoreEntryHookFlag(cmd, "non-interactive")
	clicontract.AddYesFlag(cmd, &yesFlag, "(alias for --non-interactive)")
	cmd.Flags().StringArrayVar(&annotationIDs, "annotation-id", nil, "Only push these annotation IDs (repeatable; default: all). Counterpart to the share wizard's label selection.")
	cmd.Flags().StringArrayVar(&annotationHash, "annotation-hash", nil, "Only push annotations with these content hashes (repeatable; default: all).")
	cmd.Flags().BoolVar(&timing, "timing", false, "Measure and report per-phase push timing (connection setup/server split, redaction, annotation batches) to stderr, plus a per-upload JSONL log under the state dir. Off by default.")
	cmd.Flags().StringVar(&profileOutput, "profile-output", "", "Write a local JSON v1 push profile to this file (local diagnostic only, mode 0600). Parent directory must exist. Enables profiling; prints path and bottleneck hints to stderr unless --quiet. Works with --json and --timing.")
	cmd.Flags().StringVar(&profileTrace, "profile-trace", "", "Write an optional JSONL trace of profile events to this file (mode 0600). Requires --profile-output and a distinct regular-file destination with an existing parent. JSON records an opaque trace reference, not the path; the actual path is printed to stderr unless --quiet.")
	cmd.Flags().IntVar(&concurrency, "concurrency", 0, "Number of parallel uploads and HTTP connection-pool size. Must be >= 1. Overrides push.concurrency in config. Default: max(1, NumCPU/2) (tuned for steady-state re-push). For a one-time large COLD push, raise it to about 2x NumCPU and confirm throughput with --timing.")
	cmd.Flags().StringVar(&repository, "repository", "", "Only push sessions carrying this Git repository's canonical project identity (a path). Peasant first uses the normalized checkout upstream remote when there is one it can normalize, then the normalized origin remote, so separate clones using the same remote share an identity. If neither is usable — including when there is no origin remote or a remote is a local path or file:// URL — identity instead comes from the worktree paths the sessions were recorded in, which belong to that directory alone. A repository nested inside another keeps its own identity and never inherits the outer one's. Which identity was used is printed when the push runs. Default: every configured session")
	cmd.Flags().StringArrayVar(&sessionIDs, pushSessionFlag, nil, "Push only this session (repeatable; combines with --sessions-from). The selection is an AND with --repository, --source-harness, the saved selection and readiness; a session that fails one is reported, never sent. The subagent sessions of each named main session travel with it, nested ones included, and follow its saved-selection decision. Skips the push wizard. A real run refuses an id the local store does not hold")
	clicontract.RegisterSessionsFrom(cmd)
	cmd.Flags().StringArrayVar(&collectiveRefs, pushCollectiveFlag, nil, "Share each sent transcript with this collective: a name, UUID or page URL, as in village pull (repeatable; needs --session or --sessions-from). Publishes private and unlicensed and skips your auto-publish rules for the named sessions, so it asks for confirmation once unless --yes is given. A --dry-run reads the collective list to resolve the names, and the visibility of any transcript it would update, and writes nothing")
	cmd.Flags().BoolVar(&withoutSubagents, pushWithoutSubagentsFlag, false, "Leave out the subagent sessions of the named main sessions, the whole tree; the plan counts them under subagentsOmitted")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "Overall time budget for the whole upload (e.g. 5s). The per-request client timeout does not bound a push, which issues several requests in sequence, so a peasant online server that accepts a connection and never answers can stall for minutes. On expiry the push gives up and reports what did and did not reach peasant online. Default: no budget. Git hooks always pass one.")

	return cmd
}

// applyUploadBudgetError replaces the operation error when the configured cap
// is what ended the run. A deadline observed after a successful run must not
// retroactively turn that success into a timeout failure.
func applyUploadBudgetError(timeout time.Duration, contextErr, runErr error, run pushRun) error {
	if timeout > 0 && runErr != nil && errors.Is(contextErr, context.DeadlineExceeded) {
		return uploadBudgetExceededError(timeout, run)
	}
	return runErr
}

// resolveRepositoryScope derives the same canonical project identity ingestion
// stores on sessions, and the identities of any directories inside the same
// worktree that carry their own. The resulting scope is applied as an additional
// AND filter and therefore cannot widen configured selection.
func resolveRepositoryScope(ctx context.Context, db *store.Store, root, preResolvedRoot, preResolvedRemote string) (*push.RepositoryScope, error) {
	// The caller resolves the repository ahead of the budget clock, for the
	// waiting-request lookup, and hands the answer here so this does not run git
	// for it again. When it has none — that resolution failed, or the push never
	// ran it — this resolves it exactly as it always did.
	canonicalRoot, remote := preResolvedRoot, preResolvedRemote
	resolver := &ingest.ExecGitResolver{}
	// The path the messages below name: the caller's resolved root when it gave
	// one, and otherwise the absolute path this resolves the root from.
	abs := canonicalRoot
	if canonicalRoot == "" || remote == "" {
		resolvedAbs, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf(
				"scope village push to repository: path %q could not be resolved during --repository processing: %w; nothing was uploaded; pass the path to an existing Git repository",
				root, err)
		}
		abs = resolvedAbs
		canonicalRoot, err = resolver.ResolveRepositoryRoot(ctx, abs)
		if err != nil {
			return nil, fmt.Errorf(
				"scope village push to repository: Git could not resolve a repository root from %q during --repository processing: %w; nothing was uploaded; pass a path inside an existing Git repository",
				abs, err)
		}
		// Ask for the remote the same way ingestion does, so the identity below is
		// byte-identical to the one stamped on sessions. The walk stops at this
		// repository's own boundary, so a repository nested inside another one is
		// never given its parent's remote — and therefore never its parent's
		// sessions.
		remote, _, _ = resolver.WalkUpRemoteURL(ctx, canonicalRoot)
	}
	installationSalt := db.InstallationSalt()
	identity, _, err := ingest.DeriveProjectIdentifiers(installationSalt, remote, canonicalRoot)
	if err != nil {
		return nil, fmt.Errorf(
			"scope village push to repository: canonical project identity derivation failed for %q during --repository processing: %w; nothing was uploaded; verify the repository path and retry",
			abs, err)
	}
	basis := identityBasis(installationSalt, identity, canonicalRoot)
	recorded, unadmitted, err := recordedUnderRoot(ctx, db, resolver, installationSalt, canonicalRoot, identity)
	if err != nil {
		return nil, err
	}
	return push.NewRepositoryScope(canonicalRoot, identity, basis, recorded, unadmitted), nil
}

// identityBasis reports how identity was actually derived, by proof rather than
// by prediction.
//
// Having a remote is not the same as having an identity derived from one:
// DeriveProjectIdentifiers hashes the normalized remote only when normalization
// succeeded, and silently falls back to hashing the worktree path otherwise —
// which is what happens for a local-path or file:// origin. Predicting the basis
// from "a remote string was returned" therefore tells a user that every clone of
// their remote is in scope when in fact the identity belongs to this directory
// alone. Comparing the derived identity against the hash of the path is the same
// proof recordedUnderRoot already applies to every extra directory it admits,
// and the two values cannot collide: a normalized remote is "host/path" and
// never starts with a separator, while a worktree root is always absolute.
func identityBasis(installationSalt salt.Salt, identity ingest.ProjectHash, canonicalRoot string) push.IdentityBasis {
	pathHash, err := installationSalt.Hash(canonicalRoot)
	if err != nil || pathHash == identity {
		// Unprovable is reported as path-derived: that is the narrower claim,
		// promising only that this directory's own sessions are in scope rather
		// than promising a user that every clone of a remote is.
		return push.IdentityFromPath
	}
	return push.IdentityFromRemote
}

// recordedUnderRoot finds the recorded projects that are this repository's own
// work done from a subdirectory, and — separately — the ones recorded inside it
// that this repository's identity does not reach.
//
// A repository with no origin remote is identified by the directory a session
// was recorded in. A session recorded in a subdirectory therefore carries an
// identity the worktree root never derives, and scoping only by the root's
// identity would upload nothing, forever, with no error.
//
// Admission is proven twice, never guessed. A row qualifies only when its own
// identity is exactly the hash of its recorded directory — which is what makes
// it path-derived rather than remote-derived — and when that directory really
// belongs to this worktree. A submodule, a nested repository, or a clone of
// some other remote fails one of those two checks and stays out.
//
// The second return value is the evidence a scoped push needs before it may
// recommend re-ingesting: a directory that still EXISTS in this worktree whose
// sessions carry some other identity. A directory that is gone is deliberately
// not evidence — re-ingesting there re-derives the identity from a dead path
// and loses the sessions for good.
func recordedUnderRoot(
	ctx context.Context,
	db *store.Store,
	resolver *ingest.ExecGitResolver,
	installationSalt salt.Salt,
	canonicalRoot string,
	rootIdentity ingest.ProjectHash,
) (recorded, unadmitted []push.RecordedUnderRoot, err error) {
	projects, err := db.RecordedProjects(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf(
			"scope village push to repository: the recorded projects could not be read while resolving --repository %q: %w; nothing was uploaded; re-run 'peasant ingest' or check the analytics store",
			canonicalRoot, err)
	}
	membership := newWorktreeMembership(canonicalRoot)
	for _, project := range projects {
		if project.CanonicalCwd == "" || !filepath.IsAbs(project.CanonicalCwd) {
			continue
		}
		if !pathInsideRoot(canonicalRoot, project.CanonicalCwd) {
			continue
		}
		if !membership.belongs(ctx, resolver, project.CanonicalCwd) {
			// The directory is gone, or it belongs to a different worktree
			// (a submodule or a nested repository). Fail closed.
			continue
		}
		pathHash, hashErr := installationSalt.Hash(project.CanonicalCwd)
		if hashErr == nil && string(pathHash) == project.Hash {
			// pathHash is the validated identity: it was just proven equal to
			// the stored one, so there is nothing left to re-parse.
			recorded = append(recorded, push.RecordedUnderRoot{Hash: pathHash, Directory: project.CanonicalCwd})
			continue
		}
		if project.Hash == "" || project.Hash == string(rootIdentity) {
			// Identified by this repository's own remote: already in scope.
			continue
		}
		unadmitted = append(unadmitted, push.RecordedUnderRoot{
			Hash: ingest.ProjectHash(project.Hash), Directory: project.CanonicalCwd,
		})
	}
	return recorded, unadmitted, nil
}

// worktreeMembership answers "does this directory belong to the worktree rooted
// at root", spending a git subprocess only when the filesystem cannot prove it.
//
// The question was answered with one `git rev-parse --show-toplevel` per
// recorded directory. That is ~1.24ms each, paid on EVERY commit before any
// upload: 0.28s at 150 recorded directories and 0.84s at 600 — a monorepo pays
// it in full, and at that scale it can consume a hook's whole upload budget on
// local work while the failure message blames the village.
//
// Git decides membership by walking up from the directory until it finds a
// repository boundary — a `.git` directory or file. That walk is pure `lstat`,
// so it is done here directly, memoized across the shared ancestors that a set
// of sibling subdirectories has in common. Only what cannot be settled that way
// — a symlinked component, an unreadable directory — falls back to asking git,
// so the answer is never a guess.
type worktreeMembership struct {
	root string
	// clean records, per directory, whether the walk from it up to root found
	// no repository boundary. Sibling directories share ancestors, so a
	// monorepo resolves in roughly one lstat per distinct path component.
	clean map[string]bool
}

// repositoryRootResolver is the git question this falls back to. It is an
// interface so a test can prove how often the subprocess is actually reached —
// which is the whole point of the memoized walk above it.
type repositoryRootResolver interface {
	ResolveRepositoryRoot(ctx context.Context, dir string) (string, error)
}

func newWorktreeMembership(root string) *worktreeMembership {
	return &worktreeMembership{root: filepath.Clean(root), clean: map[string]bool{}}
}

// belongs reports whether dir is part of the worktree. dir must already be
// known to lie inside root lexically.
func (m *worktreeMembership) belongs(ctx context.Context, resolver repositoryRootResolver, dir string) bool {
	switch m.walk(filepath.Clean(dir)) {
	case boundaryNone:
		return true
	case boundaryFound:
		return false
	default:
		root, err := resolver.ResolveRepositoryRoot(ctx, dir)
		return err == nil && root == m.root
	}
}

// boundary is what a walk from a directory up to the worktree root found.
type boundary int

const (
	// boundaryNone means nothing between the directory and the root claims it,
	// so git resolves it to the root.
	boundaryNone boundary = iota
	// boundaryFound means a nested repository claims it, or it is not there.
	boundaryFound
	// boundaryUnknown means the filesystem could not settle it and git must be
	// asked: a symlinked component, or a directory that cannot be read.
	boundaryUnknown
)

func (m *worktreeMembership) walk(dir string) boundary {
	if dir == m.root {
		return boundaryNone
	}
	if known, seen := m.clean[dir]; seen {
		if known {
			return boundaryNone
		}
		return boundaryFound
	}
	info, err := os.Lstat(dir)
	if err != nil {
		// A recorded directory that is no longer there is not part of the
		// worktree. Anything else unreadable is not decidable here.
		if os.IsNotExist(err) {
			return boundaryFound
		}
		return boundaryUnknown
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		// git resolves symlinks before deciding; the lexical walk cannot.
		return boundaryUnknown
	}
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		// A nested repository, a submodule, or a linked worktree starts here,
		// so git stops here and this directory is not the outer worktree's.
		m.clean[dir] = false
		return boundaryFound
	} else if !os.IsNotExist(err) {
		return boundaryUnknown
	}
	parent := filepath.Dir(dir)
	if parent == dir {
		// The walk left the worktree without meeting the root, which can only
		// happen if the caller passed a directory outside it. Decide nothing.
		return boundaryUnknown
	}
	result := m.walk(parent)
	switch result {
	case boundaryNone:
		m.clean[dir] = true
	case boundaryFound:
		m.clean[dir] = false
	}
	return result
}

// pathInsideRoot reports whether path is root or lies beneath it.
func pathInsideRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// pushPhase identifies which kind of local work a run was doing when its budget
// expired. Whether an HTTP request was attempted is tracked independently by the
// client observer; entering a pipeline is not evidence that the village was
// contacted.
type pushPhase int

const (
	// pushPhaseLocal is everything before the village is contacted: loading
	// credentials and config, opening the analytics store, building the
	// redactor, the wizard, and the consent report.
	pushPhaseLocal pushPhase = iota
	// pushPhaseScope is resolving --repository into a project identity. It is
	// separated from the rest of the local work because it is the one local
	// step whose cost grows with the number of recorded projects, so it is the
	// one that plausibly consumes a short budget on its own.
	pushPhaseScope
)

// pushRun records what a push established before it returned. A failure that
// happened under the upload budget has to be reported in terms of that budget,
// including what had already reached the village and which repository was left
// partly unpublished — and both are only known part-way through the run.
type pushRun struct {
	phase pushPhase
	// requestedRepository is the --repository value recorded before resolution,
	// normalized to an absolute path when possible.
	//
	// It exists because the resolved scope is not available for the entire
	// window in which a containment-preserving remedy has to be printed: a
	// budget that expires while the scope is still being resolved leaves scope
	// nil, and a recovery rendered from nil drops --repository and tells the
	// user to push EVERY project on the machine. The flag value is known the
	// moment the flag is read, so it is kept from then on.
	requestedRepository string
	// pushedRoot and pushedRemote are the repository being pushed, resolved once
	// ahead of the budget clock for the waiting-request lookup and reused by the
	// scope resolution below instead of running git for the same answer again.
	// Empty when that resolution failed, in which case the scope resolves them.
	pushedRoot   string
	pushedRemote string
	// sharedClient is the pooled client the lookup used, when credentials were
	// already in hand ahead of the clock: the upload reuses it so one push opens
	// one set of connections. The three fields beside it record what it was built
	// for and how wide its pool is, so a run whose credentials or concurrency
	// differ from those builds its own: a client built for one village, one key
	// or one parallelism must not serve another.
	sharedClient         *village.VillageClient
	sharedClientBaseURL  string
	sharedClientAPIKey   string
	sharedClientPoolSize int
	scope                *push.RepositoryScope
	result               *push.PushResult
	annotationSummary    *push.AnnotationPushSummary
	// binding is the explicitly-overridden config/data/state context this push
	// runs under. Every recovery command must retain it or it diagnoses a
	// different store from the one that failed.
	binding githooks.Binding
	// villageRequested is separate from the local/scope phase: constructing the
	// client or entering the pipelines does not mean an HTTP request happened.
	// The client flips this atomically immediately before its first attempt.
	villageRequested *atomic.Bool
}

// reachedVillage reports whether this run got as far as talking to the village.
func (r pushRun) reachedVillage() bool {
	return r.villageRequested != nil && r.villageRequested.Load()
}

func (r *pushRun) markVillageRequest() {
	if r.villageRequested != nil {
		r.villageRequested.Store(true)
	}
}

// resolveScope resolves --repository into a project identity and records, on the
// run, everything a later failure has to be able to say about it.
//
// The phase transitions are here rather than at the call site because their
// ORDER is the whole point and it was wrong: the phase was reset to local before
// the error was checked, so a run that genuinely exhausted its budget inside
// scope resolution — the one local step whose cost grows with the number of
// recorded projects — reported that the budget expired while loading credentials
// and config. The branch written for that case could never fire. On failure the
// phase stays at pushPhaseScope; it advances only when the resolution succeeded.
func (r *pushRun) resolveScope(ctx context.Context, db *store.Store, repository string) (*push.RepositoryScope, error) {
	// Recorded before resolution, so a failure DURING it can still name the
	// repository the caller asked to be confined to.
	if r.requestedRepository == "" {
		r.requestedRepository = repository
	}
	r.phase = pushPhaseScope
	scope, err := resolveRepositoryScope(ctx, db, repository, r.pushedRoot, r.pushedRemote)
	if err != nil {
		return nil, err
	}
	r.phase = pushPhaseLocal
	// Recorded as soon as it is known, so a budget error can name the repository
	// that was left partly unpublished.
	r.scope = scope
	return scope, nil
}

// repository names the repository this run was confined to: the resolved root
// once it is known, and the path the caller asked for before that. Empty only
// when the run was genuinely unscoped.
func (r pushRun) repository() string {
	if r.scope != nil {
		return r.scope.Root
	}
	return r.requestedRepository
}

// repositoryCommand renders the by-hand push for whatever this run was confined
// to, quoted so it survives a path with a space.
func (r pushRun) repositoryCommand() string {
	return clicommand.ManualPush(r.repository(), r.binding.Command())
}

// scopeSuffix names the repository a scoped push was confined to, so a message
// above it says which repository was left partly unpublished — and so every
// command it prints keeps the containment the caller asked for.
func (r pushRun) scopeSuffix() string {
	repository := r.repository()
	if repository == "" {
		return ""
	}
	return " --repository " + clicommand.ShellQuote(repository)
}

// pushNothingAttemptedError marks a push failure that happened before a single
// village request was made.
//
// It exists for one reader that cannot read prose: a generated Git hook, which
// sees only an exit status. Without it the hook's warning says "whatever the
// upload finished before it stopped is on the village and is recorded as
// published" after an expired login, where nothing was ever sent. The message
// is passed through unchanged; only the process status differs.
type pushNothingAttemptedError struct{ cause error }

func (e *pushNothingAttemptedError) Error() string { return e.cause.Error() }
func (e *pushNothingAttemptedError) Unwrap() error { return e.cause }

// uploadBudgetExceededError explains a push that ran out of its overall time
// budget, and says exactly what did and did not reach the village.
//
// Being cut off is not the same failure as being rejected, and the underlying
// "context deadline exceeded" says neither how long the budget was nor how to
// finish the job.
//
// The underlying error is deliberately NOT quoted. Under the cap the cancelled
// context propagates into SQLite, so the message used to announce the budget
// expiring, append "sqlite: prepare: interrupted", and then assert that the
// village had not answered — three lines that together read as local database
// corruption. Per-session detail is still written to the push error log.
func uploadBudgetExceededError(budget time.Duration, run pushRun) error {
	uploaded, failed := 0, 0
	if run.result != nil {
		uploaded = run.result.New + run.result.Updated
		failed = run.result.Errors
	}
	annotationChanges, annotationErrors := 0, 0
	if run.annotationSummary != nil {
		annotationChanges = run.annotationSummary.Created + run.annotationSummary.Updated + run.annotationSummary.Retracted
		annotationErrors = run.annotationSummary.Errors
	}
	why, when, impact := budgetPhaseNarrative(run, uploaded, failed, annotationChanges, annotationErrors)
	return fmt.Errorf(
		"village push: the upload ran out of its %s budget\n"+
			"What went wrong: the whole push was capped at %s with --timeout, and the cap expired before it finished.\n"+
			"Why: %s\n"+
			"Where: peasant village push%s.\n"+
			"When: %s.\n"+
			"Impact: %s\n"+
			"Fix: %s",
		budget, budget, why, run.scopeSuffix(), when, impact,
		budgetRecovery(budget, run, uploaded, annotationChanges))
}

// budgetPhaseNarrative says what the budget was actually spent on.
//
// The message asserted "the village did not answer in time" in every case. With
// the village not running and a short budget, the whole budget was spent on
// LOCAL work — resolving the repository scope — and no upload request was made,
// so the sentence named the wrong culprit and sent the user to check a network
// the upload never used.
//
// "The village was never contacted" is a separate falsehood: the
// waiting-request lookup IS a village request, and it may well have been
// answered. It runs ahead of this budget and cannot draw on it, which is the
// causal claim worth making — so the sentence says what the budget went on and
// leaves the village out of it.
func budgetPhaseNarrative(run pushRun, uploaded, failed, annotationChanges, annotationErrors int) (why, when, impact string) {
	if run.reachedVillage() {
		return "peasant online did not answer in time. A server that accepts a connection and then stalls is the usual cause; a refused connection fails immediately instead",
			fmt.Sprintf("after %d transcript(s) had been uploaded and %d annotation change(s) completed, with %d transcript and %d annotation error(s) recorded", uploaded, annotationChanges, failed, annotationErrors),
			"whatever was uploaded before the cap is on peasant online and is recorded locally, so it is skipped next time; the rest was not sent, and nothing local was changed or lost."
	}
	switch run.phase {
	case pushPhaseScope:
		return "the budget expired during local work, before the upload sent anything: resolving which recorded sessions belong to this repository. The waiting-request lookup runs ahead of this budget and cannot draw on it, so peasant online is not where this budget went",
			"while resolving the repository scope",
			"nothing was sent and nothing was published; nothing local was changed or lost."
	default:
		return "the budget expired during local work, before the upload sent anything: loading credentials and config, opening the analytics store, and preparing the run. The waiting-request lookup runs ahead of this budget and cannot draw on it, so peasant online is not where this budget went",
			"before the upload started",
			"nothing was sent and nothing was published; nothing local was changed or lost."
	}
}

// budgetRecovery separates a run that was cut off but made progress from one
// that a fixed budget cannot finish at all.
//
// "If this ran from a git hook, no action is needed — the next commit or push
// retries" is true only while each run converts its budget into recorded
// uploads. A session too large to complete inside the cap does not: it is
// retried on every commit forever, costs the whole budget every time, and prints
// this error every time, while the message says nothing needs doing. The
// evidence is in this run — a budget that bought zero uploads will buy zero
// again — so the wording follows it, and names both remedies the earlier text
// never mentioned: an unbounded manual push, and reinstalling the hook with a
// larger budget.
func budgetRecovery(budget time.Duration, run pushRun, uploaded, annotationChanges int) string {
	manual := run.repositoryCommand()
	if !run.reachedVillage() {
		// The cap was spent before the first request. Nothing is half-published,
		// and nothing about the village is known — so neither "let it finish over
		// several runs" nor "the sessions do not fit" applies.
		return fmt.Sprintf(
			"raise the cap, because the run never got as far as sending anything: %s of local work was not enough on this machine. "+
				"Run '%s' by hand to see it finish — run by hand it has no budget.%s",
			budget, manual, hookReinstallAdvice(budget, run))
	}
	if uploaded+annotationChanges > 0 {
		return fmt.Sprintf(
			"nothing, if you are content to let this finish over several runs: %d transcript(s) and %d annotation change(s) got through and are recorded, so the next commit or push starts from the work that did not. "+
				"To finish it now, run '%s' by hand — run by hand it has no budget.",
			uploaded, annotationChanges, manual)
	}
	return fmt.Sprintf(
		"this run recorded no upload progress inside the cap, so retrying alone may never finish it. "+
			"If peasant online is simply unreachable the next attempt can succeed; if it is reachable, the remaining transcript or annotation work does not fit in %s and every commit will spend the whole budget and stop in the same place. "+
			"Run '%s' by hand once to settle which it is — run by hand it has no budget.%s",
		budget, manual, hookReinstallAdvice(budget, run))
}

// hookReinstallAdvice is the "if a git hook set this cap" sentence, and it is
// printed only when it can be made runnable.
//
// A generated hook ALWAYS scopes its push to one repository, so a run with no
// repository at all did not come from a hook and the advice is noise. When there
// is one, the command is built by the hook lifecycle's own builder, which cannot
// omit --dir: printed without it, the reinstall acts on whatever repository the
// user happens to be standing in — an error from outside a repository, and a
// silent upload hook installed into an unrelated one from inside a different
// repository, while the repository that actually timed out keeps its old cap.
func hookReinstallAdvice(budget time.Duration, run pushRun) string {
	repository := run.repository()
	if repository == "" {
		return ""
	}
	raised := raisedBudget(budget)
	return fmt.Sprintf(
		" If a git hook set this cap, reinstall it with a larger one: '%s' (and --event %s for the other one).",
		githooks.InstallCommandWithBudget(githooks.EventPostCommit, repository, raised, run.binding),
		githooks.EventPrePush)
}

// raisedBudget picks a cap that is actually larger than the one that just
// expired. A fixed suggestion is wrong the moment the expired budget is already
// at or above it: telling a user whose 60s cap ran out to reinstall with 30s is
// advice that cannot work from the state that printed it.
func raisedBudget(budget time.Duration) time.Duration {
	const floor = 30 * time.Second
	if doubled := budget * 2; doubled > floor {
		return doubled.Round(time.Second)
	}
	return floor
}

// runPushStages preserves both stage outcomes while enforcing the ordering
// required by transcript-backed annotation targets. The same context is passed
// to both stages, including when the transcript stage returns an error.
func runPushStages(
	ctx context.Context,
	transcriptStage func(context.Context) (*push.PushResult, error),
	annotationStage func(context.Context, *push.PushResult) (*push.AnnotationPushSummary, error),
) (result *push.PushResult, transcriptErr error, annotationSummary *push.AnnotationPushSummary, annotationErr error) {
	result, transcriptErr = transcriptStage(ctx)
	annotationSummary, annotationErr = annotationStage(ctx, result)
	return
}

// annotationSelectionForRun decides which annotations a CLI push publishes.
// When the chooser narrowed the run to sessions picked one by one, annotations
// go only with the ones the village now holds, exactly as they do from the
// Share wizard. Otherwise the selection built from the configuration and flags
// stands.
func annotationSelectionForRun(selection push.AnnotationSelection, chooserNarrowed bool, published *push.PushResult) push.AnnotationSelection {
	if chooserNarrowed {
		return selection.WithinPublishedSessions(published)
	}
	return selection
}

// failedSessions counts the sessions a run tried to send and could not: an
// upload error, an upload peasant online refused, or a local check that
// failed. A push that names its sessions reads its plan's errors count, the
// one its summary prints. Any other push reads its sessions, leaving out the
// ones that were not ready: a session that is not ready was never sent, and
// neither it nor an excluded, held or unchanged session is a failure.
func failedSessions(result *push.PushResult, plan *jsonPushPlan) int {
	if result == nil {
		return 0
	}
	if plan != nil {
		return countsOfPlan(plan.Plan).Errors
	}
	failed := 0
	for _, session := range result.Sessions {
		if session.Status != push.PushStatusError {
			continue
		}
		if _, notReady := push.NotReadyReasonOf(session.Error); !notReady {
			failed++
		}
	}
	return failed
}

// pushSessionsFailedError is the error of a run that reached peasant online
// and could not send some of its sessions. It exits 1.
type pushSessionsFailedError struct{ failed int }

func (e *pushSessionsFailedError) Error() string {
	return fmt.Sprintf("village push: %d session(s) could not be published; the others in this run were sent, so part of the work may be published; the per-session errors are in the command's output and the push error log; fix them and re-run the push", e.failed)
}

// failedSessionsError is the error of a run with failed sessions, nil when
// none failed.
func failedSessionsError(result *push.PushResult, plan *jsonPushPlan) error {
	failed := failedSessions(result, plan)
	if failed == 0 {
		return nil
	}
	return &pushSessionsFailedError{failed: failed}
}

// firstPushStageError retains the existing transcript-before-annotation error
// precedence for the command's final exit status.
func firstPushStageError(transcriptErr, annotationErr error) error {
	if transcriptErr != nil {
		return transcriptErr
	}
	return annotationErr
}

// sourceHarnessHelp builds the --source-harness flag help text from
// ingest.HarvestableHarnesses(), the harnesses this build has an adapter for.
// Deriving it from the adapter registry, rather than hardcoding it or reading
// the wider declared set, means the help lists exactly the harnesses whose
// sessions this build can have stored, and changes when an adapter is added or
// removed.
func sourceHarnessHelp() string {
	return fmt.Sprintf("Filter to a specific harness (%s)", harvestableHarnessList())
}

// harvestableHarnessList renders ingest.HarvestableHarnesses() as the
// comma-separated list that harness-filter help text embeds.
func harvestableHarnessList() string {
	harvestable := ingest.HarvestableHarnesses()
	names := make([]string, len(harvestable))
	for i, h := range harvestable {
		names[i] = h.String()
	}
	return strings.Join(names, ", ")
}

// buildAnnotationSelection assembles a push.AnnotationSelection from the
// repeatable --annotation-id / --annotation-hash flags. An empty result
// (no flags given) means "push every system annotation".
func buildAnnotationSelection(ids, hashes []string) push.AnnotationSelection {
	sel := push.AnnotationSelection{}
	if len(ids) > 0 {
		sel.IDs = make(map[string]bool, len(ids))
		for _, id := range ids {
			if id != "" {
				sel.IDs[id] = true
			}
		}
	}
	if len(hashes) > 0 {
		sel.ContentHashes = make(map[string]bool, len(hashes))
		for _, h := range hashes {
			if h != "" {
				sel.ContentHashes[h] = true
			}
		}
	}
	return sel
}

// jsonPushResult is the JSON-safe output for peasant push --json.
type jsonPushResult struct {
	// jsonPushPlan is set only when the run names its sessions. Its keys are
	// additive: a document without it is unchanged.
	*jsonPushPlan
	New      int               `json:"new"`
	Updated  int               `json:"updated"`
	Skipped  int               `json:"skipped"`
	Errors   int               `json:"errors"`
	Held     int               `json:"held"`
	Sessions []jsonPushSession `json:"sessions"`
	// Meta carries warnings (always an array), and empty_code beside
	// empty_reason when nothing was pushed, flat in the document.
	clicontract.Meta
	Annotations *jsonAnnotResult `json:"annotations,omitempty"`
	// Refusal names why the push stopped before any peasant online request
	// and how to proceed. Set only on a refused run, which exits 3.
	Refusal string `json:"refusal,omitempty"`
}

// publicConsentJSONRefusal is the refusal a public push gets under --json
// without --yes. It is printed inside the JSON document and returned as the
// command's error, so a caller reading either one learns the fix.
const publicConsentJSONRefusal = "a public push needs explicit consent, and --json is an output format, not consent; nothing was uploaded; re-run with --yes to publish publicly, or push privately"

// printPushRefusalJSON writes the one JSON document of a push refused before
// any peasant online request: zero counts, no sessions, and the refusal.
func printPushRefusalJSON(w io.Writer, refusal string, warnings []clicontract.Warning) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	meta := clicontract.NewMeta()
	meta.Warnings = append(meta.Warnings, warnings...)
	return enc.Encode(jsonPushResult{Sessions: []jsonPushSession{}, Meta: meta, Refusal: refusal})
}

// jsonAnnotResult is the JSON-safe annotation push summary.
type jsonAnnotResult struct {
	Total         int                 `json:"total"`
	Created       int                 `json:"created"`
	Updated       int                 `json:"updated"`
	Skipped       int                 `json:"skipped"`
	Retracted     int                 `json:"retracted"`
	Errors        int                 `json:"errors"`
	Error         string              `json:"error,omitempty"`
	SkipReason    string              `json:"skip_reason,omitempty"`
	Unpublishable []jsonUnpublishable `json:"unpublishable,omitempty"`
}

// jsonUnpublishable is one stored annotation that cannot be put on the wire, in
// the machine-readable form. It carries its own recovery so a scripted consumer
// is not left to reconstruct one.
type jsonUnpublishable struct {
	ID            string `json:"id"`
	AnnotatorName string `json:"annotator_name"`
	TypeID        string `json:"type_id"`
	TargetKind    string `json:"target_kind"`
	SessionID     string `json:"session_id,omitempty"`
	Reason        string `json:"reason"`
	Recovery      string `json:"recovery"`
}

// jsonPushSession is the JSON-safe per-session result.
type jsonPushSession struct {
	SessionID string `json:"session_id"`
	HostSlug  string `json:"host_slug"`
	Title     string `json:"title,omitempty"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	// RequiredCapabilities lists the exact receiver capability tokens this
	// session's durable payload requires, derived locally without any network
	// call. It is populated on a dry-run scan and on a real push; it describes
	// the payload, never a receiver.
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
}

// jsonPushPlan is the plan of a push that names its sessions: one entry per
// requested session, with the collectives it shares with.
type jsonPushPlan struct {
	DryRun            bool             `json:"dry_run"`
	Collectives       []planCollective `json:"collectives"`
	Visibility        string           `json:"visibility"`
	NeedsConfirmation bool             `json:"needsConfirmation"`
	Plan              []planEntry      `json:"plan"`
	// The plan's verdicts that the counts every push prints have no key
	// for. With new, updated, skipped, errors and held they count every
	// plan entry, subagent sessions included, exactly once.
	NotReady       int `json:"not_ready"`
	Excluded       int `json:"excluded"`
	UnknownSession int `json:"unknown_session"`
	// inputWarnings goes into the document's warnings, beside the plan.
	inputWarnings []clicontract.Warning
}

// printPushJSON outputs the push result as JSON including annotation summary.
func printPushJSON(w io.Writer, result *push.PushResult, annSummary *push.AnnotationPushSummary, annErr error) error {
	return printPushJSONWithPlan(w, result, annSummary, annErr, nil)
}

// printPushPlan prints the plan of a push that names its sessions, one line
// per session and one per subagent session under it.
func printPushPlan(w io.Writer, plan *jsonPushPlan) {
	fmt.Fprintln(w, "\nPlan:")
	var line func(entry planEntry, indent string)
	line = func(entry planEntry, indent string) {
		text := indent + entry.SessionID + "  " + string(entry.Verdict)
		if entry.Reason != "" {
			text += " (" + string(entry.Reason) + ")"
		}
		if entry.SubagentsOmitted > 0 {
			text += fmt.Sprintf(", %d subagent session(s) left out", entry.SubagentsOmitted)
		}
		fmt.Fprintln(w, text)
		if entry.Next != "" {
			fmt.Fprintln(w, indent+"  next: "+entry.Next)
		}
		for _, sub := range entry.Subagents {
			line(sub, indent+"  ")
		}
	}
	for _, entry := range plan.Plan {
		line(entry, "  ")
	}
}

// printPushJSONWithPlan is printPushJSON with the plan of a push that names
// its sessions. A nil plan prints the document printPushJSON always printed.
func printPushJSONWithPlan(w io.Writer, result *push.PushResult, annSummary *push.AnnotationPushSummary, annErr error, plan *jsonPushPlan) error {
	meta := clicontract.NewMeta()
	if result.EmptyReason != "" {
		meta.EmptyCode = result.EmptyCode
		meta.EmptyReason = result.EmptyReason
	}
	counts := runCounts(result, plan)
	if plan != nil {
		meta.Warnings = append(meta.Warnings, plan.inputWarnings...)
		counted := *plan
		counted.NotReady, counted.Excluded, counted.UnknownSession = counts.NotReady, counts.Excluded, counts.UnknownSession
		plan = &counted
	}
	out := jsonPushResult{
		jsonPushPlan: plan,
		New:          counts.New,
		Updated:      counts.Updated,
		Skipped:      counts.Skipped,
		Errors:       counts.Errors,
		Held:         counts.Held,
		Sessions:     []jsonPushSession{},
		Meta:         meta,
	}
	for _, sr := range result.Sessions {
		js := jsonPushSession{
			SessionID: sr.SessionID,
			HostSlug:  sr.HostSlug,
			Title:     sr.Title,
			Status:    sr.Status.String(),
		}
		for _, capability := range sr.RequiredCapabilities {
			js.RequiredCapabilities = append(js.RequiredCapabilities, string(capability))
		}
		if sr.Error != nil {
			js.Error = sr.Error.Error()
		}
		out.Sessions = append(out.Sessions, js)
	}
	if annSummary != nil {
		out.Annotations = &jsonAnnotResult{
			Total:      annSummary.Total,
			Created:    annSummary.Created,
			Updated:    annSummary.Updated,
			Skipped:    annSummary.Skipped,
			Retracted:  annSummary.Retracted,
			Errors:     annSummary.Errors,
			SkipReason: annSummary.SkipReason,
		}
		for _, ann := range annSummary.Unpublishable {
			out.Annotations.Unpublishable = append(out.Annotations.Unpublishable, jsonUnpublishable{
				ID:            ann.ID,
				AnnotatorName: ann.AnnotatorName,
				TypeID:        ann.TypeID,
				TargetKind:    ann.TargetKind.String(),
				SessionID:     ann.SessionID,
				Reason:        ann.Reason,
				Recovery:      ann.Recovery(),
			})
		}
		if annErr != nil {
			out.Annotations.Error = annErr.Error()
		}
	} else if annErr != nil {
		out.Annotations = &jsonAnnotResult{Error: annErr.Error()}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// printAnnotationSummary outputs the annotation push summary with user-facing context.
func printAnnotationSummary(w io.Writer, summary *push.AnnotationPushSummary, err error, dryRun bool) {
	if err != nil {
		fmt.Fprintf(w, "\nAnnotations: push failed — %v\n", err)
		fmt.Fprintf(w, "  Your transcript push was not affected. Publishable annotations will be retried on next push.\n")
		printUnpublishableAnnotations(w, summary)
		return
	}
	if summary == nil {
		return
	}
	if summary.SkipReason != "" {
		fmt.Fprintf(w, "\nAnnotations: skipped (%d annotations not uploaded)\n", summary.Total)
		fmt.Fprintf(w, "  Reason: %s\n", summary.SkipReason)
		fmt.Fprintf(w, "  Your transcript push was not affected. Upgrade peasant online to enable annotation syncing.\n")
		printUnpublishableAnnotations(w, summary)
		return
	}
	if dryRun {
		fmt.Fprintf(w, "Annotations (dry run): %d would push\n", summary.Total)
		printUnpublishableAnnotations(w, summary)
		return
	}
	fmt.Fprintf(w, "Annotations: %d created, %d updated, %d skipped, %d retracted, %d error(s)\n",
		summary.Created, summary.Updated, summary.Skipped, summary.Retracted, summary.Errors)
	printUnpublishableAnnotations(w, summary)
}

// printQuietUnpublishableNotice is the one line a quiet run — which is what a
// git hook runs — prints when annotations were left behind because they cannot
// be published at all.
//
// It names the count and the command that shows the detail, and nothing else:
// the full per-annotation report belongs to the run a user asked for, not to
// every commit.
func printQuietUnpublishableNotice(w io.Writer, summary *push.AnnotationPushSummary, manual string) {
	if summary == nil || len(summary.Unpublishable) == 0 {
		return
	}
	fmt.Fprintf(w,
		"notice: %d annotation(s) cannot be published in their stored state and were left behind. Run '%s' to see which ones and how to clear them.\n",
		len(summary.Unpublishable), manual)
}

// printUnpublishableAnnotations reports the stored annotations that were left
// behind because they cannot be put on the wire at all.
//
// They are named individually, with the recovery for each, because the state is
// permanent: the same rows are left behind on every push until they are repaired
// or deleted, and a bare count gives a user no way to find them.
func printUnpublishableAnnotations(w io.Writer, summary *push.AnnotationPushSummary) {
	if summary == nil || len(summary.Unpublishable) == 0 {
		return
	}
	fmt.Fprintf(w, "\nAnnotations not publishable (%d) — left in the local store:\n",
		len(summary.Unpublishable))
	for _, ann := range summary.Unpublishable {
		fmt.Fprintf(w, "  %s  type=%s  target=%s  annotator=%s\n", ann.ID, ann.TypeID, ann.TargetKind, ann.AnnotatorName)
		fmt.Fprintf(w, "    why: %s\n", ann.Reason)
		fmt.Fprintf(w, "    fix: %s\n", ann.Recovery())
	}
}

// outputLevel is the resolved verbosity for a push run. It mirrors the
// typed-enum pattern used elsewhere (push.PushAction, the wizard's wizardPage):
// a small int enum with a String() so the value never round-trips through bare
// strings.
type outputLevel int

const (
	// outputQuiet suppresses the summary and redaction report, leaving only
	// errors (stderr), a waiting prompt request, and a single final result line
	// (stdout). The waiting request is why it is not simply "errors and a
	// result": a hook runs with --quiet, and a hook run is the one surface that
	// reaches an author whose prompts a reviewer asked for.
	outputQuiet outputLevel = iota
	// outputNormal prints a concise summary (the default).
	outputNormal
	// outputVerbose prints per-session detail in addition to the summary.
	outputVerbose
)

// String implements fmt.Stringer.
func (l outputLevel) String() string {
	switch l {
	case outputQuiet:
		return "quiet"
	case outputNormal:
		return "normal"
	case outputVerbose:
		return "verbose"
	default:
		return "unknown"
	}
}

// writePushErrorLog dumps per-session upload failures (status codes + server
// bodies) and any annotation error to a timestamped log under the XDG state
// directory, returning the file path. The default summary only shows an error
// count, so this gives the user the full detail without re-running with --verbose.
//
// counts are the run's runCounts, the ones its summary printed. With a plan a
// session that is not ready was not sent: the log counts it apart from the
// errors and labels its line, so the log and the summary agree.
func writePushErrorLog(result *push.PushResult, counts pushCounts, annSummary *push.AnnotationPushSummary, annErr error, villageURL string, stateDirOv string) (string, error) {
	logDir := filepath.Join(defaults.ResolveStateDirPathWith(stateDirOv).String(), "logs")
	if err := os.MkdirAll(logDir, defaults.PrivateDirPerm); err != nil {
		return "", fmt.Errorf("create log directory %s: %w", logDir, err)
	}
	now := time.Now()
	path := filepath.Join(logDir, fmt.Sprintf("push--error--%s.log", now.Format("2006-01-02T15-04-05")))

	var b strings.Builder
	fmt.Fprintf(&b, "peasant push error log — %s\n", now.Format(time.RFC3339))
	fmt.Fprintf(&b, "village: %s\n", villageURL)
	if result != nil {
		fmt.Fprintf(&b, "transcripts: %d new, %d updated, %d error(s), %d skipped, %d held",
			counts.New, counts.Updated, counts.Errors, counts.Skipped, counts.Held)
		if counts.fromPlan {
			fmt.Fprintf(&b, ", %d not sent because not ready (not errors)", counts.NotReady)
		}
		b.WriteString("\n")
	}
	if annSummary != nil {
		fmt.Fprintf(&b, "annotations: %d created, %d updated, %d skipped, %d error(s)\n",
			annSummary.Created, annSummary.Updated, annSummary.Skipped, annSummary.Errors)
	}
	b.WriteString("\n")

	if result != nil {
		for _, sr := range result.Sessions {
			if sr.Status == push.PushStatusError && sr.Error != nil {
				label := ""
				if _, notReady := push.NotReadyReasonOf(sr.Error); notReady && counts.fromPlan {
					label = "not sent (not ready): "
				}
				fmt.Fprintf(&b, "%s/%s\t%s%s\n", sr.HostSlug, sr.SessionID, label, sr.Error.Error())
			}
		}
	}
	if annErr != nil {
		fmt.Fprintf(&b, "\nannotations error: %v\n", annErr)
	}

	if err := os.WriteFile(path, []byte(b.String()), defaults.PrivateFilePerm); err != nil {
		return "", fmt.Errorf("write log file %s: %w", path, err)
	}
	return path, nil
}

// writeTimingLog writes the per-upload JSONL timing log (one line per transcript
// upload: sessionId / setupMs / serverMs / reused) to a timestamped file under
// the XDG state directory, returning the path. It mirrors writePushErrorLog's
// location/permission convention. An empty collector produces an empty file
// (header-less JSONL), which is harmless and keeps the path stable for tooling.
func writeTimingLog(c *perf.Collector, stateDirOv, label string) (string, error) {
	logDir := filepath.Join(defaults.ResolveStateDirPathWith(stateDirOv).String(), "logs")
	if err := os.MkdirAll(logDir, defaults.PrivateDirPerm); err != nil {
		return "", fmt.Errorf("create log directory %s: %w", logDir, err)
	}
	path := filepath.Join(logDir, fmt.Sprintf("%s--timing--%s.jsonl", label, time.Now().Format("2006-01-02T15-04-05")))

	var b bytes.Buffer
	if err := perf.WriteJSONL(&b, c); err != nil {
		return "", fmt.Errorf("encode timing log: %w", err)
	}
	if err := os.WriteFile(path, b.Bytes(), defaults.PrivateFilePerm); err != nil {
		return "", fmt.Errorf("write timing log %s: %w", path, err)
	}
	return path, nil
}

// validateProfilePaths checks the --profile-output / --profile-trace flag pair
// before any village-contacting work starts (shared by push and pull). An unwritable profile path must refuse the run
// rather than publish and then report the evidence is missing, so every failure
// here precedes session reads and transfers. Temporary writability probes are
// removed before returning.
func validateProfilePaths(command, when, nothingDone string, profileOutput, profileTrace string, outputChanged, traceChanged bool) error {
	where := command + " flag validation"
	impact := strings.ToUpper(nothingDone[:1]) + nothingDone[1:] + " and no profile file was written."

	// A trace sidecar is referenced from the JSON profile document, so it is
	// only meaningful alongside --profile-output.
	if strings.TrimSpace(profileTrace) != "" && strings.TrimSpace(profileOutput) == "" {
		return fmt.Errorf(
			"%s: --profile-trace %q was given without --profile-output\n"+
				"What went wrong: the JSONL trace is a sidecar referenced from the JSON v1 profile, so a trace file alone is not a complete profile.\n"+
				"Why: --profile-trace only names the optional trace file; the profile document it belongs to is named by --profile-output.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: add --profile-output <file> alongside --profile-trace, or drop --profile-trace to write only the JSON profile",
			command, profileTrace, where, when, impact)
	}
	if outputChanged && strings.TrimSpace(profileOutput) == "" {
		return errors.New(
			command + ": --profile-output was given an empty value\n" +
				"What went wrong: an empty value names no file, so the profile would have nowhere to go.\n" +
				"Why: the flag was passed explicitly with nothing after it (for example --profile-output \"\").\n" +
				"Where: " + where + ".\n" +
				"When: " + when + ".\n" +
				"Impact: " + impact + "\n" +
				"Fix: pass a writable file path such as --profile-output /tmp/opencode/push-profile.json, or drop the flag to run without profiling")
	}
	if traceChanged && strings.TrimSpace(profileTrace) == "" {
		return errors.New(
			command + ": --profile-trace was given an empty value\n" +
				"What went wrong: an empty value names no file, so the trace would have nowhere to go.\n" +
				"Why: the flag was passed explicitly with nothing after it (for example --profile-trace \"\").\n" +
				"Where: " + where + ".\n" +
				"When: " + when + ".\n" +
				"Impact: " + impact + "\n" +
				"Fix: pass a writable file path such as --profile-trace /tmp/opencode/push-profile.jsonl, or drop the flag to write only the JSON profile")
	}
	if strings.TrimSpace(profileOutput) == "" {
		return nil
	}
	if err := checkProfilePathWritable(command, nothingDone, "--profile-output", profileOutput, where, when, impact); err != nil {
		return err
	}
	if strings.TrimSpace(profileTrace) == "" {
		return nil
	}
	if err := checkProfilePathWritable(command, nothingDone, "--profile-trace", profileTrace, where, when, impact); err != nil {
		return err
	}
	outputCanonical, err := canonicalProfilePath(command, nothingDone, profileOutput)
	if err != nil {
		return err
	}
	traceCanonical, err := canonicalProfilePath(command, nothingDone, profileTrace)
	if err != nil {
		return err
	}
	outputInfo, _ := os.Stat(profileOutput)
	traceInfo, _ := os.Stat(profileTrace)
	if outputCanonical == traceCanonical || (outputInfo != nil && traceInfo != nil && os.SameFile(outputInfo, traceInfo)) {
		return fmt.Errorf(
			"%s: --profile-output and --profile-trace name the same file %q\n"+
				"What went wrong: the JSON profile and the JSONL trace are different documents and cannot share one file.\n"+
				"Why: both flags were given the same path, so writing the second document would destroy the first.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: give the two documents different paths, for example --profile-output /tmp/opencode/push-profile.json --profile-trace /tmp/opencode/push-profile.jsonl",
			command, profileOutput, where, when, impact)
	}
	return nil
}

// Resolve directory aliases as well as relative spellings without creating the
// destination. The parent was checked for existence by checkProfilePathWritable.
func canonicalProfilePath(command, nothingDone, path string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err == nil {
		parent, err = filepath.Abs(parent)
	}
	if err != nil {
		return "", fmt.Errorf("%s: profile destination could not be resolved during startup path validation: %w; "+nothingDone+"; Fix: check the parent directory and retry", command, err)
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

// checkProfilePathWritable proves a profile path can receive a file before the
// run starts: the path must not be an existing directory, its parent directory
// must exist, and a temporary file must be creatable there (then removed).
func checkProfilePathWritable(command, nothingDone, flag, path, where, when, impact string) error {
	fix := fmt.Sprintf("pass a writable file path for %s (its parent directory must already exist), or drop the flag to run without profiling", flag)
	if info, statErr := os.Lstat(path); statErr == nil {
		if info.IsDir() {
			return fmt.Errorf(
				"%s: %s names %q, which is a directory\n"+
					"What went wrong: the profile is one file, and a directory cannot be overwritten with it.\n"+
					"Why: %s already exists as a directory.\n"+
					"Where: %s.\n"+
					"When: %s.\n"+
					"Impact: %s\n"+
					"Fix: %s",
				command, flag, path, path, where, when, impact, fix)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: %s destination %q is not a regular file (symbolic links and special files are refused); Where: %s; When: %s; Impact: %s Fix: %s", command, flag, path, where, when, impact, fix)
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf(
			"%s: %s path %q could not be checked: %v\n"+
				"What went wrong: the profile destination could not even be inspected, so the run cannot promise to write it.\n"+
				"Why: checking the path failed before any push work started.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: %s",
			command, flag, path, statErr, where, when, impact, fix)
	}
	parent := filepath.Dir(path)
	if info, statErr := os.Stat(parent); statErr != nil || !info.IsDir() {
		return fmt.Errorf(
			"%s: %s names %q, whose parent directory %q does not exist\n"+
				"What went wrong: the profile file cannot be created because the directory it would live in is missing.\n"+
				"Why: the run never creates parent directories for profile output, so a path under a missing directory can never be written.\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: create the directory first (for example mkdir -p %s), or %s",
			command, flag, path, parent, where, when, impact, parent, fix)
	}
	probe, probeErr := os.CreateTemp(parent, ".profile-writable-*.tmp")
	if probeErr != nil {
		return fmt.Errorf(
			"%s: %s names %q, which is not writable: %v\n"+
				"What went wrong: a probe file could not be created in the destination directory, so the profile could not be written there.\n"+
				"Why: the destination directory refused the write (permissions or disk state).\n"+
				"Where: %s.\n"+
				"When: %s.\n"+
				"Impact: %s\n"+
				"Fix: %s",
			command, flag, path, probeErr, where, when, impact, fix)
	}
	probeName := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(probeName)
	if err := errors.Join(closeErr, removeErr); err != nil {
		return fmt.Errorf("%s: %s destination probe failed during startup path validation: %w; "+nothingDone+"; Fix: check directory permissions and disk state, then retry", command, flag, err)
	}
	return nil
}

// profileTraceFile retains write errors because the shared collector deliberately
// does not propagate sink failures into push operations. It is written by the
// sink under its mutex and finalized only after both push stages have joined.
type profileTraceFile struct {
	*os.File
	command  string
	noun     string
	writeErr error
}

var _ io.Writer = (*profileTraceFile)(nil)

func (f *profileTraceFile) Write(p []byte) (int, error) {
	n, err := f.File.Write(p)
	if err != nil && f.writeErr == nil {
		f.writeErr = err
	}
	return n, err
}

func (f *profileTraceFile) discard() {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

func (f *profileTraceFile) finish(path string) error {
	err := errors.Join(f.writeErr, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("%s: profile trace could not be committed after the "+f.noun+" stages: %w; trace evidence is unavailable, but the "+f.noun+" result is unchanged; check --profile-trace directory permissions and disk space before the next run", f.command, err)
	}
	return nil
}

// A private temporary file prevents streaming through symlinks, truncating
// existing content, or inheriting broad permissions from a previous trace.
func openProfileTraceFile(command, nothingDone, path string) (*profileTraceFile, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".profile-trace-*.tmp")
	if err != nil {
		return nil, fmt.Errorf(
			"%s: the profile trace file %q could not be opened: %v; "+
				nothingDone+"; pass a writable --profile-trace path, or drop the flag to write only the JSON profile",
			command, path, err)
	}
	return &profileTraceFile{File: f, command: command, noun: strings.TrimPrefix(command, "village ")}, nil
}

// writePushProfile builds the JSON v1 profile document from the run collector
// and writes it to outputPath (mode 0600), then prints the human summary. A
// profile that cannot be built or written is a warning, never a push failure:
// the upload already happened, and profiling must not mark a failed push as
// successful nor a successful push as failed. The summary goes to w (stderr),
// so --json and --quiet stdout stay exactly what they are without profiling.
func writePushProfile(w io.Writer, collector *perf.Collector, outputPath, tracePath string, run perf.ProfileRun, showSummary bool) {
	writeCommandProfile(w, collector, outputPath, tracePath, run, showSummary, "village push", "push")
}

// writePullProfile is the pull twin of writePushProfile: same document, same
// file convention, pull's own producer command and subject.
func writePullProfile(w io.Writer, collector *perf.Collector, outputPath, tracePath string, run perf.ProfileRun, showSummary bool) {
	writeCommandProfile(w, collector, outputPath, tracePath, run, showSummary, "village pull", "pull")
}

// isProfileRunStage reports whether a profile bottleneck stage is a
// whole-command run wrapper (push or pull). It is not an actionable child
// stage, so the human summary keeps the reducer's child ranking.
func isProfileRunStage(stage perf.StageID) bool {
	return stage == perf.StagePushRun || stage == perf.StagePullRun
}

// writeCommandProfile is the shared body of writePushProfile/writePullProfile;
// subject is the short noun ("push" / "pull") used in the warnings.
func writeCommandProfile(w io.Writer, collector *perf.Collector, outputPath, tracePath string, run perf.ProfileRun, showSummary bool, command, subject string) {
	traceRef := ""
	if strings.TrimSpace(tracePath) != "" {
		// Even a basename can contain private project history. Keep an opaque
		// logical reference; only human stderr names the user-selected file.
		traceRef = "profile-trace"
	}
	doc, err := perf.BuildProfileDocument(collector,
		perf.ProfileProducer{App: "peasant", Command: command, Version: defaults.Version.String()},
		run, traceRef)
	if err != nil {
		fmt.Fprintf(w, "warning: build %s profile: %v\n", subject, err)
		return
	}
	if err := perf.WriteProfileJSONFile(outputPath, doc); err != nil {
		fmt.Fprintf(w, "warning: write %s profile: %v\n", subject, err)
		return
	}
	if showSummary {
		printProfileSummary(w, outputPath, doc)
		if traceRef != "" {
			fmt.Fprintf(w, "profile trace written to %s\n", tracePath)
		}
	}
}

// printProfileSummary prints the short human summary for a written profile: the
// file path plus the top bottleneck hints from the stage summaries. Only closed
// stage identifiers, totals, and shares are named in the hints — never
// transcript content or project history. The destination path is human-only.
func printProfileSummary(w io.Writer, profilePath string, doc perf.ProfileDocument) {
	fmt.Fprintf(w, "profile written to %s\n", profilePath)
	printed := false
	for _, bottleneck := range doc.Summaries.TopBottlenecks {
		// The whole-run wrapper is not an actionable stage, even if a
		// supplied summary includes it. Keep the reducer's child ranking.
		if isProfileRunStage(bottleneck.Stage) {
			continue
		}
		if !printed {
			fmt.Fprintln(w, "profile bottlenecks:")
			printed = true
		}
		fmt.Fprintf(w, "  %-28s total=%-9s %5.1f%% of run time\n",
			bottleneck.Stage.String(), formatProfileDurationMs(bottleneck.TotalMs), bottleneck.ShareOfRun*100)
	}
	if !printed {
		fmt.Fprintln(w, "profile bottlenecks: no child stage timings recorded")
	}
}

// formatProfileDurationMs renders whole milliseconds compactly for the human
// summary (for example "12.0ms").
func formatProfileDurationMs(ms int64) string {
	return fmt.Sprintf("%.1fms", float64(ms))
}

// resolveOutputLevel maps the --quiet/--verbose flags to a typed outputLevel.
// Passing both is an error: the flags request opposite things, so the
// command refuses rather than silently picking one.
func resolveOutputLevel(quiet, verbose bool) (outputLevel, error) {
	if quiet && verbose {
		return outputNormal, fmt.Errorf(
			"--quiet and --verbose are mutually exclusive: --quiet suppresses output while --verbose expands it — pass at most one")
	}
	switch {
	case quiet:
		return outputQuiet, nil
	case verbose:
		return outputVerbose, nil
	default:
		return outputNormal, nil
	}
}

// printPushResultLine prints the single terse result line used in --quiet mode.
// It omits the multi-line "Summary:" block and per-session detail, keeping only
// the final tally so scripts get a confirmation without noise.
func printPushResultLine(w io.Writer, counts pushCounts, dryRun bool) {
	if dryRun {
		fmt.Fprintf(w, "pushed 0 (dry run): %d would push\n", counts.New+counts.Updated)
	} else {
		fmt.Fprintf(w, "pushed %d session(s), %d error(s)\n", counts.New+counts.Updated, counts.Errors)
	}
}

// printPushSummary outputs the human-readable push summary.
// Per-session detail rows are only printed when verbose=true. The counts are
// runCounts: a plan's tally when the push names its sessions.
func printPushSummary(w io.Writer, result *push.PushResult, counts pushCounts, dryRun bool, verbose bool) {
	if verbose {
		for _, sr := range result.Sessions {
			var statusLabel string
			switch sr.Status {
			case push.PushStatusNew:
				statusLabel = "new "
			case push.PushStatusUpdated:
				statusLabel = "upd "
			case push.PushStatusError:
				statusLabel = "err "
			case push.PushStatusSkipped:
				statusLabel = "skip"
			case push.PushStatusHeld:
				statusLabel = "held"
			default:
				statusLabel = sr.Status.String()
			}

			if sr.Error != nil {
				fmt.Fprintf(w, "  %s %s/%s  %s\n", statusLabel, sr.HostSlug, sr.SessionID, sr.Error.Error())
			} else if sr.Title != "" {
				fmt.Fprintf(w, "  %s %s/%s  %s\n", statusLabel, sr.HostSlug, sr.SessionID, sr.Title)
			} else {
				fmt.Fprintf(w, "  %s %s/%s\n", statusLabel, sr.HostSlug, sr.SessionID)
			}
		}
		fmt.Fprintln(w)
	}

	if dryRun {
		wouldPush := counts.New + counts.Updated
		if counts.fromPlan {
			fmt.Fprintf(w, "Dry run summary: %d would push (%d new, %d updated), %d unchanged, %d held, %d failed, %d not ready, %d excluded, %d unknown (nothing uploaded)\n",
				wouldPush, counts.New, counts.Updated, counts.Skipped, counts.Held, counts.Errors, counts.NotReady, counts.Excluded, counts.UnknownSession)
		} else {
			fmt.Fprintf(w, "Dry run summary: %d would push, %d unchanged, %d held, %d error(s) (nothing uploaded)\n",
				wouldPush, counts.Skipped, counts.Held, counts.Errors)
		}
		if required := requiredCapabilitiesAcross(result); len(required) > 0 {
			fmt.Fprintf(w, "Dry run: receiver support was not checked; this selection requires: %s\n", strings.Join(required, ", "))
		}
	} else if counts.fromPlan {
		fmt.Fprintf(w, "Summary: %d new, %d updated, %d error(s), %d skipped, %d held, %d not ready, %d excluded, %d unknown\n",
			counts.New, counts.Updated, counts.Errors, counts.Skipped, counts.Held, counts.NotReady, counts.Excluded, counts.UnknownSession)
	} else {
		fmt.Fprintf(w, "Summary: %d new, %d updated, %d error(s), %d skipped, %d held\n",
			counts.New, counts.Updated, counts.Errors, counts.Skipped, counts.Held)
	}
}

// requiredCapabilitiesAcross returns the sorted, deduplicated union of the
// receiver capability tokens the run's durable payloads require. It is derived
// from the offline scan, so it reflects the payloads alone and never a
// receiver's support.
func requiredCapabilitiesAcross(result *push.PushResult) []string {
	if result == nil {
		return nil
	}
	seen := make(map[string]struct{})
	for _, session := range result.Sessions {
		for _, capability := range session.RequiredCapabilities {
			seen[string(capability)] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	required := make([]string, 0, len(seen))
	for token := range seen {
		required = append(required, token)
	}
	sort.Strings(required)
	return required
}

// printErrorSummaryTable prints an "Errors by type:" breakdown grouping the
// run's failed sessions by typed push.PushErrorCategory (deterministic order).
// It is a no-op when there were no errors. This complements the per-session
// detail in writePushErrorLog (which carries full messages); the table gives an
// at-a-glance count per category. Callers must NOT invoke it under --quiet or on
// the --json path.
func printErrorSummaryTable(w io.Writer, result *push.PushResult) {
	rows := push.SummarizePushErrors(result)
	if len(rows) == 0 {
		return
	}
	fmt.Fprintln(w, "Errors by type:")
	for _, r := range rows {
		fmt.Fprintf(w, "  %-18s %d  (e.g. %s)\n", r.Category.String(), r.Count, r.Example)
	}
}

type publicationWizardStore interface {
	push.CandidateStore
	ingest.PublicationMetadataReader
}

var _ publicationWizardStore = (*store.Store)(nil)

// buildPushWizardSessions assembles the exact []push.PushWizardSession the TUI
// will display: it runs the SHARED base query (QueryPushCandidates), partitions
// the rows with command-prepared branch-aware decisions (WizardCandidates — kept
// first, then withheld/Locked), and attaches per-session metadata for the
// redaction-status column.
//
// It is PURE of TTY (no BubbleTea), so tests can call it directly to assert the
// wizard's VIEW equals the selected set, with branch-conflict sessions surfaced
// as Locked. The base query is the same one the pipeline's getTargetSessions
// uses, so the wizard view and the dry-run/real push set cannot diverge.
func buildPushWizardSessions(
	ctx context.Context,
	db publicationWizardStore,
	q push.PushCandidateQuery,
	selection *push.SessionSelection,
) ([]push.PushWizardSession, error) {
	sessions, err := push.QueryPushCandidates(ctx, db, q)
	if err != nil {
		return nil, fmt.Errorf("query sessions for wizard: %w", err)
	}

	wizSessions := push.WizardCandidates(sessions, selection)
	metadataRows := make([]ingest.PushSessionRow, 0, len(wizSessions))
	for _, session := range wizSessions {
		metadataRows = append(metadataRows, session.Row)
	}
	metadata, metadataErr := push.LoadPublicationMetadata(ctx, db, metadataRows)
	for i := range wizSessions {
		sess := wizSessions[i].Row
		input := metadata[sess.SessionID]
		if metadataErr != nil || !push.PublicationMetadataReady(input) {
			wizSessions[i].NeedsIngest = true
			continue
		}
		wizSessions[i].Meta = &input.Metadata
	}
	return wizSessions, nil
}

// pushWizardEnabled reports whether this run opens the interactive push wizard.
// --last-good skips it: the wizard's preview reads the session's available
// (latest attempt) content while the flag publishes the last-good authority,
// and a session with a latest attempt is not even selectable in the wizard
// (it reads as NeedsIngest). The flag does not imply --non-interactive: the
// public-consent prompt still applies.
//
// A run that names its sessions (--session, --sessions-from) skips it too: the
// selection is already made.
func pushWizardEnabled(dryRun, jsonOutput, isTTY, nonInteractive, lastGood, explicitSessions bool) bool {
	interactive := isTTY && !jsonOutput && !nonInteractive
	selectionPending := !dryRun && !lastGood && !explicitSessions
	return interactive && selectionPending
}

// runPushWizard is a thin TTY wrapper over buildPushWizardSessions: it builds the
// selection-aware session list, runs the interactive BubbleTea program, and
// returns the session IDs the user confirmed for push (nil if cancelled, empty
// slice if there was nothing to show).
func runPushWizard(
	ctx context.Context,
	db publicationWizardStore,
	th theme.Theme,
	q push.PushCandidateQuery,
	selection *push.SessionSelection,
	turns push.PublishedTurnsFunc,
) ([]string, error) {
	wizSessions, err := buildPushWizardSessions(ctx, db, q, selection)
	if err != nil {
		return nil, err
	}
	if len(wizSessions) == 0 {
		// No sessions — skip wizard, let the pipeline handle the empty-state message.
		return []string{}, nil
	}

	model := push.NewPushWizard(th, wizSessions, turns)
	p := tea.NewProgram(model)
	finalModel, err := p.Run()
	if err != nil {
		return nil, fmt.Errorf("push wizard: %w", err)
	}

	result := finalModel.(push.PushWizardModel)
	if result.Quitting() {
		return nil, nil // user cancelled
	}

	return result.SelectedSessionIDs(), nil
}

// availableContentReader is the one store read the share preview needs: the
// content a session ACTUALLY has, full when its capture is complete and the
// bounded projection otherwise, never gated on completeness or publication
// readiness.
//
// It is declared here, where it is consumed, so the preview depends on the read
// it needs rather than on everything a Store can do.
type availableContentReader interface {
	ReadSessionAvailable(ctx context.Context, sessionID ingest.SessionID) (*store.SessionContentSnapshot, error)
}

// storedSessionEntries reads one session's AVAILABLE stored entries. The wizard
// preview redacts them and renders the result, so the pane shows the text a push
// would send rather than a second reading of the recorded file.
//
// It does not ask whether the session is ready to publish. The readiness gate
// lives at the publish action, in push.Pipeline.preflight: a preview that first
// demanded a complete capture showed nothing at all for exactly the sessions a
// user opens the previewer to inspect. Nothing here certifies completeness, and
// nothing here writes, recovers, or reads a native source.
func storedSessionEntries(ctx context.Context, reader availableContentReader) push.StoredEntriesFunc {
	return func(sessionID string) (push.StoredContent, error) {
		id, err := ingest.NewSessionID(sessionID)
		if err != nil {
			return push.StoredContent{}, fmt.Errorf("preview session %q: %w", sessionID, err)
		}
		snapshot, err := readPublicationSnapshot(ctx, reader, id)
		if err != nil {
			return push.StoredContent{}, err
		}
		if snapshot == nil {
			return push.StoredContent{}, nil
		}
		// The snapshot already proves what the entries stand for, so the preview
		// reports completeness from the SAME read that produced them rather than
		// asking the store a second, separately-timed question.
		return push.StoredContent{
			Entries:       snapshot.Entries,
			PartialNotice: store.PartialPreviewNeeded(snapshot.Capture),
		}, nil
	}
}

// preparePushSelection reads every pushable row before pushed-at, provider,
// wizard, or repository filtering can narrow the cohort. This makes --force an
// eligibility switch only: it cannot change clone multiplicity or widen the
// configured selection.
func preparePushSelection(
	ctx context.Context,
	store push.CandidateStore,
	matcher ingest.SelectionMatcher,
	resolver ingest.PathIdentityResolver,
) (*push.SessionSelection, error) {
	rows, err := store.AllPushableSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("prepare push selection: read the complete stored-session cohort before matching clones: %w; nothing was uploaded; repair the local analytics store and retry", err)
	}
	inputs := make([]selectionCandidateInput, len(rows))
	for index, row := range rows {
		branch := ""
		if row.GitBranch != nil {
			branch = *row.GitBranch
		}
		inputs[index] = selectionCandidateInput{
			Harness:     ingest.Harness(row.ModelHarness),
			GitRemote:   row.GitRemote,
			ProjectName: row.ProjectName,
			ProjectHash: row.ProjectHash,
			ProjectPath: row.ProjectPath,
			Branch:      branch,
			SessionID:   ingest.SessionID(row.SessionID),
		}
	}
	candidates, err := prepareSelectionCandidates(ctx, inputs, resolver)
	if err != nil {
		return nil, fmt.Errorf("prepare push selection: resolve the complete stored-session cohort before matching clones: %w; nothing was uploaded; retry the command", err)
	}
	decisions := make(map[ingest.SessionID]ingest.BranchMatch, len(candidates))
	for _, candidate := range candidates {
		decisions[candidate.SessionID] = matcher.MatchBranchCandidate(candidate)
	}
	return push.NewSessionSelection(decisions), nil
}

// pushCandidates reads the sessions this run would publish, using the same query
// the pipeline uses for the same flags.
func pushCandidates(
	ctx context.Context, db *store.Store, force bool, sourceHarness string,
) ([]ingest.PushSessionRow, error) {
	switch {
	case force:
		return db.AllPushableSessions(ctx)
	case sourceHarness != "":
		return db.UnpushedSessionsByProvider(ctx, sourceHarness)
	default:
		return db.UnpushedSessions(ctx)
	}
}

// configSourceDescription names where a configured value came from, so a refusal
// tells the user which file to edit rather than leaving them to guess which of
// several possible configuration paths was actually loaded.
func configSourceDescription(cfgPath string) string {
	if strings.TrimSpace(cfgPath) == "" {
		return "the default configuration (no configuration file was loaded)"
	}
	return "your configuration file " + cfgPath
}

// quietAware picks the form of a disclosure that suits the output level. A Git
// hook runs with --quiet on every commit, so a multi-line statement whose own
// content is "nothing to do" would arrive there forever; the one-line form says
// the same thing once per line.
func quietAware(level outputLevel, full, brief string) string {
	if level == outputQuiet {
		return brief
	}
	return full
}

// redactionRecord is the published-content record: what protection this push
// applies to what it is about to send.
//
// It used to be derived from the RedactionInfo stamped into each session's
// metadata file on disk, described as "the ground truth". That stopped being
// true. Nothing on the import path stamps it any more - there is no supported
// level that redacts while ingest writes - so every session on disk carries
// applied=false, and the record printed "redacted: 0 of N" and "(mixed or
// unknown)" on every push. It was reporting a field nobody sets rather than the
// protection actually being applied.
//
// The direction of that error mattered: it under-claimed, so nothing was ever
// over-shared. It was still worse than no record, because a record that always
// says zero invites the conclusion that nothing is redacted.
//
// So the record now describes the OUTWARD path, which is where redaction
// actually happens: the push re-redacts each session's metadata immediately
// before upload, at one known level, with the compiled rule set. Those two
// values are exact, identical for every session in the push, and known before
// the first byte leaves - which is what a record has to be.
type redactionRecord struct {
	// SessionCount is the number of sessions about to be published.
	SessionCount int
	// Level is the level this push applies to metadata on the way out.
	Level redact.RedactionLevel
	// RuleSetVersion is the compiled rule set this push applies. There is no
	// "stale" case: the outward redaction always runs the current rules,
	// whatever an older import happened to record.
	RuleSetVersion string
	// MissingMetadataCount counts sessions without publishable database inputs.
	// It is an early warning, not a claim about redaction coverage.
	MissingMetadataCount int
}

// buildRedactionRecord assembles the record for a push at the given level.
//
// It checks database capture readiness, not RedactionInfo: that field
// describes what happened at import, and what happens at import is no longer
// what is published.
func buildRedactionRecord(
	ctx context.Context,
	sessions []ingest.PushSessionRow,
	db ingest.PublicationMetadataReader,
	level redact.RedactionLevel,
) redactionRecord {
	record := redactionRecord{
		SessionCount:   len(sessions),
		Level:          level,
		RuleSetVersion: redact.RuleSetVersion,
	}
	metadata, err := push.LoadPublicationMetadata(ctx, db, sessions)
	for _, sess := range sessions {
		if err != nil || !push.PublicationMetadataReady(metadata[sess.SessionID]) {
			record.MissingMetadataCount++
		}
	}
	return record
}

// redactionRecordEntrySeparator joins the labelled entries of the
// published-content record.
//
// It is named because the boundary is load-bearing for anything reading the
// record back. Each entry has to be findable as ONE run of text rather than
// assembled from pieces of several: the metadata and transcript-content entries
// both carry the phrase "redacted at <level> on upload", so a whole-output
// search for it is satisfied by either, and the content entry's level went
// unpinned that way while reading as covered. Anything asserting about one entry
// splits on this same constant, so a sibling cannot supply what the entry under
// test is missing.
const redactionRecordEntrySeparator = "\n"

// redactionRecordEntry renders one labelled entry of the published-content
// record, label and body together in a single segment.
func redactionRecordEntry(label, body string) string {
	return fmt.Sprintf("  %-20s %s", label, body)
}

// printRedactionReport writes the published-content record to w (stderr).
//
// Every line has to be true of the push that is about to run. The content line is
// the one that is easiest to leave out and the most important to keep, and what
// it must SAY has now changed once: content used to be published as recorded and
// is now redacted at the same level as metadata, through the same function the
// redact command uses. A record that listed only metadata would let a reader
// infer content was untouched - which is what it said while that was true, and
// what would understate the product now.
func printRedactionReport(w io.Writer, record redactionRecord) {
	// The header states the count only. It used to say "publicly", which was the
	// one visibility this version never publishes at, and the report is printed
	// for every push rather than for one visibility.
	fmt.Fprintf(w, "You are about to publish %d session(s).\n", record.SessionCount)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Redaction report:")
	entries := []string{
		redactionRecordEntry("metadata:",
			fmt.Sprintf("redacted at %s on upload, all %d session(s)", record.Level, record.SessionCount)),
		redactionRecordEntry("rule set version:", "v"+record.RuleSetVersion),
		redactionRecordEntry("transcript content:",
			fmt.Sprintf("redacted at %s on upload, matched patterns replaced", record.Level)),
	}
	if record.MissingMetadataCount > 0 {
		entries = append(entries, redactionRecordEntry("note:",
			fmt.Sprintf("%d session(s) need database metadata and matching entries - run 'peasant ingest' with the stored source available before upload",
				record.MissingMetadataCount)))
	}
	fmt.Fprintln(w, strings.Join(entries, redactionRecordEntrySeparator))
	fmt.Fprintln(w)
	// The scope sentence is the same one the refusals and the wizard use. It says
	// what redaction finds and admits what it cannot promise; a completeness claim
	// here would be a defect.
	fmt.Fprintf(w, "%s\n", config.RedactionScopeSentence())
	fmt.Fprintln(w)
}

// promptPublicConsent prints the "Continue? [y/N]" prompt and reads the user's
// response from r.
//
// Returns (true, nil) when the user consents (response is "y" or "Y", or
// autoConfirm is set).
// Returns (false, nil) when the user declines or the environment is non-TTY
// without autoConfirm.
// Returns (false, err) only on unexpected I/O errors.
func promptPublicConsent(r io.Reader, w io.Writer, autoConfirm bool, isTTY bool) (bool, error) {
	if autoConfirm {
		return true, nil
	}
	if !isTTY {
		// Non-TTY without --yes: print a clear message and abort (exit 0).
		fmt.Fprintln(w, "note: public push requires confirmation; re-run with --yes to skip the prompt in non-interactive environments")
		return false, nil
	}

	fmt.Fprint(w, "Continue? [y/N] ")
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return false, fmt.Errorf("read consent response: %w", err)
		}
		// EOF without input — treat as "no".
		return false, nil
	}
	response := strings.TrimSpace(scanner.Text())
	return response == "y" || response == "Y", nil
}
