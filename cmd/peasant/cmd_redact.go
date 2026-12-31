package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/spf13/cobra"
)

// RedactStatusEnum represents the outcome status of redacting a single session.
type RedactStatusEnum string

// String implements fmt.Stringer.
func (s RedactStatusEnum) String() string { return string(s) }

// RedactStatus namespaces redact outcome identifiers for dot-notation usage.
// Example: RedactStatus.Redacted, RedactStatus.NotIngested
var RedactStatus = struct {
	// Redacted means the rules read the session and the list of what to redact
	// in it was stored, or would be with --dry-run.
	Redacted RedactStatusEnum
	// Skipped means the stored list is up to date.
	Skipped RedactStatusEnum
	// NotIngested means the database does not hold the session in full, so the
	// user needs to run 'peasant harvest' first.
	NotIngested RedactStatusEnum
	// Error means the attempt failed.
	Error RedactStatusEnum
}{
	Redacted:    "redacted",
	Skipped:     "skipped",
	NotIngested: "not_ingested",
	Error:       "error",
}

// redactSessionResult records the outcome of redacting a single session.
type redactSessionResult struct {
	SessionID string           `json:"session_id"`
	Status    RedactStatusEnum `json:"status"`
	Reason    string           `json:"reason,omitempty"`
	// Details counts the different details to redact in the session.
	Details int `json:"details"`
	// GenerationID and PolicyDigest name the saved version of the session and
	// the redaction settings the list belongs to.
	GenerationID string `json:"generation_id,omitempty"`
	PolicyDigest string `json:"policy_digest,omitempty"`
	// ProjectionStored reports whether this run stored the list.
	ProjectionStored bool `json:"projection_stored"`

	title string
}

// redactDocument is the --json output of peasant redact.
type redactDocument struct {
	DryRun      bool `json:"dry_run"`
	Redacted    int  `json:"redacted"`
	Skipped     int  `json:"skipped"`
	NotIngested int  `json:"not_ingested"`
	Errors      int  `json:"errors"`
	Details     int  `json:"details"`
	// FilesChanged is always false. An earlier version rewrote the saved files,
	// and a script that relied on that can see here that it no longer happens.
	FilesChanged bool                  `json:"files_changed"`
	Sessions     []redactSessionResult `json:"sessions"`
	Warnings     []clicontract.Warning `json:"warnings,omitempty"`
}

// BuildRedactCommand constructs the `peasant redact` command.
func BuildRedactCommand() *cobra.Command {
	var (
		sessionIDs []string
		all        bool
		level      string
		dryRun     bool
		jsonOutput bool
	)

	cmd := &cobra.Command{
		Use:   "redact",
		Short: "Find what to redact in saved sessions",
		Long: "Find the keys, passwords, emails and other details to redact in saved sessions, and store a list of where they are. " +
			"The sessions on this computer are not changed.\n\n" +
			"You never have to run this. Peasant redacts what you publish or export in any case.\n\n" +
			customPatternsHelp,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Before the settings, the database and the files are opened.
			if runByInstalledService(cmd, all) {
				fmt.Fprintln(cmd.OutOrStdout(), serviceRedactRetired)
				return nil
			}
			// --sessions-from replaces --session and --all; the resolver
			// refuses a combination and an empty list, so a list never widens.
			fromList, fromSet, fromErr := clicontract.ResolveSessionsFrom(cmd)
			if fromErr != nil {
				cmd.SilenceUsage = true
				return fromErr
			}
			if fromSet {
				sessionIDs = fromList.IDs
			}
			inputWarnings := clicontract.NewCollector(cmd.ErrOrStderr(), jsonOutput)
			for _, warning := range fromList.Warnings() {
				inputWarnings.Warn(warning)
			}

			// Require at least one filter.
			if !all && len(sessionIDs) == 0 {
				return fmt.Errorf("at least one filter is required (--session, --sessions-from or --all)")
			}

			built, err := buildRedactor(cmd, level, redactOperationRefusal, loadConfig)
			if err != nil {
				return err
			}
			redactor, redactLevel := built.Redactor, built.Level

			policy := store.CurrentRedactionPolicy(redactLevel, built.Patterns, built.XDG)
			recorder, err := push.NewFindingsRecorder(policy)
			if err != nil {
				return fmt.Errorf("create redactor: %w", err)
			}

			contentRoot, err := redactSyncDir(cmd, built.Config)
			if err != nil {
				return err
			}
			db, err := openRunStore(cmd, false, contentRoot, ingest.WriteConfig{}, storeUpgradeProgressAuto)
			if err != nil {
				return fmt.Errorf("open analytics store: %w", err)
			}
			defer db.Close()

			ctx := cmd.Context()

			// Resolve session IDs.
			var targetIDs []ingest.SessionID
			if all {
				ids, dbErr := db.AllSessionIDs(ctx)
				if dbErr != nil {
					return fmt.Errorf("query all sessions: %w", dbErr)
				}
				for _, raw := range ids {
					sid, sidErr := ingest.NewSessionID(raw)
					if sidErr != nil {
						continue // skip invalid IDs from DB
					}
					targetIDs = append(targetIDs, sid)
				}
			} else {
				for _, raw := range sessionIDs {
					sid, sidErr := ingest.NewSessionID(raw)
					if sidErr != nil {
						return fmt.Errorf("invalid session ID %q: %w", raw, sidErr)
					}
					targetIDs = append(targetIDs, sid)
				}
			}

			document := redactDocument{DryRun: dryRun, Sessions: []redactSessionResult{}}
			run := redactRun{db: db, recorder: recorder, policy: policy, redactor: redactor, dryRun: dryRun}
			for _, sid := range targetIDs {
				result := run.session(ctx, sid)
				document.Sessions = append(document.Sessions, result)
				document.Details += result.Details
				switch result.Status {
				case RedactStatus.Redacted:
					document.Redacted++
				case RedactStatus.Skipped:
					document.Skipped++
				case RedactStatus.NotIngested:
					document.NotIngested++
				case RedactStatus.Error:
					document.Errors++
				}
				if !jsonOutput {
					result.print(cmd.OutOrStdout(), cmd.ErrOrStderr())
				}
			}
			switch {
			case jsonOutput:
				// Present only for a review document's dropped sessions, so
				// every other run prints the document it always printed.
				if inputWarnings.Count() > 0 {
					document.Warnings = inputWarnings.Meta("", "").Warnings
				}
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(document); err != nil {
					return err
				}
			case len(targetIDs) == 0:
				fmt.Fprintln(cmd.OutOrStdout(), "no sessions found")
			case all || len(targetIDs) > 1:
				read := document.Redacted + document.Skipped
				fmt.Fprintf(cmd.OutOrStdout(), "found %s to redact in %s\n",
					counted(document.Details, "detail", "details"), counted(read, "session", "sessions"))
			}
			// A failed session must exit non-zero. The lines above name what
			// failed; SilenceUsage keeps cobra from printing its usage after them.
			if document.Errors > 0 {
				cmd.SilenceUsage = true
				return fmt.Errorf("%d session(s) failed to redact", document.Errors)
			}
			return nil
		},
	}

	cmd.Flags().StringSliceVar(&sessionIDs, "session", nil, "Session to read (repeatable)")
	cmd.Flags().BoolVar(&all, "all", false, "Read all saved sessions")
	clicontract.RegisterSessionsFrom(cmd)
	// The help text is derived from the offered set rather than written out, so a
	// level removed from the menu cannot keep being advertised here. This flag was
	// the single loudest place minimal and maximum were offered to users.
	cmd.Flags().StringVar(&level, "level", "",
		fmt.Sprintf("Override redaction level (%s)", config.RedactionLevelMenu()))
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Count the details and store nothing")
	cmd.Flags().BoolVar(&jsonOutput, defaults.JSONFlagName, false, "Output results as JSON")

	return cmd
}

// resolveOutputSyncDir returns the peasant-sync directory path under the data
// dir, honoring the --data-dir flag override on cmd (falling back to
// $XDG_DATA_HOME at call time), so it stays consistent with where openDB(cmd)
// opens the database.
func resolveOutputSyncDir(cmd *cobra.Command) string {
	return filepath.Join(string(defaults.ResolveDataDirPathWith(dataDirOverride(cmd))), "peasant-sync")
}

// redactSyncDir is the directory the saved sessions are in: the configured
// output.basePath when the config sets one, because that is where harvest wrote
// them; otherwise the peasant-sync under the data dir (resolveOutputSyncDir). A
// basePath equal to the environment default is not a choice the user made, so
// it keeps following --data-dir like openDB.
func redactSyncDir(cmd *cobra.Command, cfg *config.Config) (string, error) {
	basePath := cfg.Output.BasePath
	if basePath == "" || basePath == defaults.ResolveOutputBasePath().String() {
		return resolveOutputSyncDir(cmd), nil
	}
	resolved, err := ingest.NewResolvedPath(basePath)
	if err != nil {
		return "", fmt.Errorf("resolve output.basePath %q: %w", basePath, err)
	}
	return string(resolved), nil
}

// redactRun is what one run of the command reads each session with.
type redactRun struct {
	db       *store.Store
	recorder *push.FindingsRecorder
	policy   store.RedactionPolicy
	redactor redact.Redactor
	dryRun   bool
}

// session finds what to redact in one session and stores the list. It writes
// nothing else: the saved text and the saved files stay as they are.
func (r redactRun) session(ctx context.Context, sid ingest.SessionID) redactSessionResult {
	result, err := r.attempt(ctx, sid)
	// The session was harvested again in between, or the stored list is damaged.
	// Neither is a reason to stop: the list can always be made again.
	switch {
	case errors.Is(err, store.ErrGenerationNotActive):
		result, err = r.attempt(ctx, sid)
	case !r.dryRun && staleFindings(err):
		if err = r.db.InvalidateRedactedProjection(ctx, sid); err == nil {
			result, err = r.attempt(ctx, sid)
		}
	}
	result.SessionID = string(sid)
	switch {
	case errors.Is(err, store.ErrSessionNotFound):
		result.Status, result.Reason = RedactStatus.Error, "session not found in database"
	case err != nil:
		result.Status, result.Reason = RedactStatus.Error, err.Error()
	}
	return result
}

// staleFindings reports whether the stored list cannot be used and has to be
// made again.
func staleFindings(err error) bool {
	return errors.Is(err, store.ErrProjectionCorrupt) || errors.Is(err, store.ErrProjectionImmutable) || errors.Is(err, push.ErrFindingsMismatch)
}

func (r redactRun) attempt(ctx context.Context, sid ingest.SessionID) (redactSessionResult, error) {
	var input ingest.PublicationInputBundle
	var generationID string
	// The entries a publication redacts, and the generation they are from, in
	// one read.
	if err := r.db.WithCommittedPublicationInput(ctx, sid, func(read ingest.PublicationInputBundle) error {
		input = read
		if read.Generation != nil {
			generationID = read.Generation.GenerationID
		}
		return nil
	}); err != nil {
		return redactSessionResult{}, err
	}
	if input.Readiness != ingest.PublicationReady || generationID == "" {
		return redactSessionResult{Status: RedactStatus.NotIngested, Reason: "not saved in full yet: run `peasant harvest` first"}, nil
	}
	digest, err := r.policy.Digest()
	if err != nil {
		return redactSessionResult{}, err
	}
	stored, err := r.db.RedactionFindings(ctx, sid, digest)
	if err != nil {
		return redactSessionResult{}, err
	}
	redacted, err := r.recorder.RedactEntries(input.Entries, stored)
	if err != nil {
		return redactSessionResult{}, err
	}
	result := redactSessionResult{
		GenerationID: generationID, PolicyDigest: digest,
		title: push.PublicationTitle(push.PublicationSource{Input: input, Redactor: r.redactor}),
	}
	if result.Details, err = r.recorder.CountDetails(input.Entries, redacted.Records); err != nil {
		return redactSessionResult{}, err
	}
	projection, found, err := r.db.RedactedProjection(ctx, sid, generationID, digest, store.NoRedactionChoices)
	if err != nil {
		return redactSessionResult{}, err
	}
	if found && projection.OutputDigest == redacted.Output.String() {
		result.Status, result.Reason = RedactStatus.Skipped, "already up to date"
		return result, nil
	}
	result.Status = RedactStatus.Redacted
	if r.dryRun {
		return result, nil
	}
	if err := r.db.StoreRedactedProjection(ctx, store.RedactedProjection{
		SessionID: sid, GenerationID: generationID, RedactionPolicyDigest: digest, ChoicesDigest: store.NoRedactionChoices,
		RedactionLevel: r.policy.Level, RuleSetVersion: r.policy.RuleSetVersion, EngineIdentity: r.policy.EngineIdentity,
		OutputDigest: redacted.Output.String(), CreatedAtMs: time.Now().UnixMilli(),
	}, redacted.Records); err != nil {
		return redactSessionResult{}, err
	}
	result.ProjectionStored = true
	return result, nil
}

// print writes the one line of a session.
func (r redactSessionResult) print(out, errOut io.Writer) {
	name := "session " + r.SessionID
	if title := strings.Join(strings.Fields(ansi.Strip(r.title)), " "); title != "" {
		name = `session "` + title + `"`
	}
	switch r.Status {
	case RedactStatus.NotIngested:
		fmt.Fprintf(errOut, "%s is not saved in full yet. run `peasant harvest` first.\n", name)
	case RedactStatus.Error:
		fmt.Fprintf(errOut, "  error: %s: %s\n", r.SessionID, r.Reason)
	default:
		fmt.Fprintf(out, "found %s to redact in %s\n", counted(r.Details, "detail", "details"), name)
	}
}

// builtRedactor is the redactor a command runs with, and the configuration and
// effective level that decided it.
type builtRedactor struct {
	Redactor redact.Redactor
	Level    redact.RedactionLevel
	Config   *config.Config
	// Patterns and XDG are what the redactor was built with besides the level.
	Patterns []redact.UserPattern
	XDG      redact.XDGPaths
}

// buildRedactor is the one construction of the configured redactor: the level
// from --level or the configuration, its refusals and disclosure, the custom
// patterns, and redact.NewRedactor. load reads the configuration, which lets a
// read-only command read it without migrating the file. A configuration that
// cannot be read stops the command.
func buildRedactor(cmd *cobra.Command, level string, refusal redactionRefusalText, load func(string) (*config.Config, error)) (builtRedactor, error) {
	// Load config for default redaction level.
	//
	// Through resolveConfigPath, NOT the raw --config flag. Reading the flag
	// directly returns its DEFAULT when it is unset, so --config-dir - a
	// supported root flag - was ignored here: a configuration carrying a
	// level this version refuses ran to completion and exited 0, while the
	// same file passed via --config refused correctly. The refusal this
	// command owns was bypassed by a supported flag.
	cfgPath := resolveConfigPath(cmd)
	cfg, err := load(cfgPath)
	if err != nil {
		// A missing file loads as the defaults, so this is a file that holds a
		// mistake or cannot be read. Its custom patterns are unknown, and going on
		// without them would leave the person's own words in.
		cmd.SilenceUsage = true
		return builtRedactor{}, settingsError(refusal.Nothing, cfgPath, err)
	}

	// Resolve redaction level: --level flag overrides config.
	requestedLevel := cfg.Redaction.Level
	if level != "" {
		requestedLevel = redact.RedactionLevel(level)
	}
	if !requestedLevel.IsValid() {
		return builtRedactor{}, fmt.Errorf("invalid redaction level %q (the level this version offers is %s)",
			requestedLevel, config.RedactionLevelMenu())
	}
	if refused := refusal.of(requestedLevel, level != "", configSourceDescription(cfgPath)); refused != nil {
		cmd.SilenceUsage = true
		return builtRedactor{}, refused
	}
	redactionPolicy := config.ResolveRedactionPolicy(requestedLevel)
	if redactionPolicy.Raised() {
		fmt.Fprintln(cmd.ErrOrStderr(), redactionPolicy.Disclosure())
	}

	// Convert custom patterns from config.
	userPatterns, err := config.CustomPatternsToUserPatterns(cfg.Redaction.CustomPatterns)
	if err != nil {
		return builtRedactor{}, fmt.Errorf("invalid custom patterns: %w", err)
	}

	// Create redactor.
	xdg := resolveXDGPaths(cmd)
	redactor, err := redact.NewRedactor(redactionPolicy.Effective, userPatterns, xdg)
	if err != nil {
		return builtRedactor{}, fmt.Errorf("create redactor: %w", err)
	}
	return builtRedactor{Redactor: redactor, Level: redactionPolicy.Effective, Config: cfg, Patterns: userPatterns, XDG: xdg}, nil
}

// redactionRefusalText names, in a level refusal, the command that refused and
// what it had not yet done.
type redactionRefusalText struct {
	Operation string
	Step      string
	Impact    string
	// Nothing says that a mistake in the settings file stopped the command
	// before it did anything.
	Nothing string
}

// redactOperationRefusal is the refusal text of `peasant redact`.
var redactOperationRefusal = redactionRefusalText{
	Operation: "peasant redact",
	Step:      "before any saved session was read",
	Impact:    config.NothingRedacted,
	Nothing:   config.NothingRedacted,
}

// redactionLevelRefusal is what `peasant redact` does with a level before it
// opens anything, or nil when the run may proceed.
//
// It is a function rather than a block inside RunE so its arms can be driven
// directly. One of them - an unknown disposition - is not reachable through the
// command today, because a level with no entry in the policy table would have to
// pass redact.RedactionLevel.IsValid first, and nothing does. That is precisely
// why it needs to be reachable from a test: an arm nobody can exercise is an arm
// that can be deleted without anything going red, and this one is the fail-closed
// one. Deleting it lets a level nobody classified run at full strength.
//
// askedByFlag is where the level came from, and it changes two things. It changes
// what the user is told to edit - a file path or the flag - and, for a level that
// is merely no longer OFFERED, it changes the outcome: a level typed by name is
// refused, because a caller who names one must not be handed a different one,
// while the same level sitting in a configuration is raised and disclosed, there
// being nobody at the keyboard to tell at the moment it is read.
func redactionLevelRefusal(level redact.RedactionLevel, askedByFlag bool, configSource string) error {
	return redactOperationRefusal.of(level, askedByFlag, configSource)
}

// of applies the level policy for the command this text names. The policy is
// shared; only the words differ.
func (t redactionRefusalText) of(level redact.RedactionLevel, askedByFlag bool, configSource string) error {
	source := configSource
	if askedByFlag {
		source = "the --level flag"
	}
	operation, step, impact := t.Operation, t.Step, t.Impact
	switch config.RedactionLevelDispositionOf(level) {
	case config.RedactionLevelDispositionRefused, config.RedactionLevelDispositionUnknown:
		return &config.UnsupportedRedactionLevelError{
			Level: level, Source: source, Operation: operation, Step: step, Impact: impact,
		}
	case config.RedactionLevelDispositionRaised:
		if askedByFlag {
			return &config.UnofferedRedactionLevelError{
				Level: level, Source: source, Operation: operation, Step: step, Impact: impact,
			}
		}
	}
	return nil
}
