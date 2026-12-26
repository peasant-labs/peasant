package main

import (
	"errors"
	"os"
	"syscall"

	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/spf13/cobra"
)

// commands is the static registry of all top-level command builders.
// Each entry returns a fully configured *cobra.Command subtree.
var commands = [...]func() *cobra.Command{
	BuildTUICommand,
	BuildWebCommand,
	BuildOpenCommand,
	BuildIngestCommand,
	BuildMetricsCommand,
	BuildVillageCommand,
	BuildModelsCommand,
	BuildSessionsCommand,
	BuildUserCommand,
	BuildVersionCommand,
	BuildUpgradeCommand,
	BuildKickstartCommand,
	BuildConfigCommand,
	BuildAnnotateCommand,
	BuildMemoryCommand,
	BuildExportCommand,
	BuildPruneCommand,
	BuildReclaimCommand,
	BuildMigrateCommand,
	BuildRedactCommand,
	BuildServiceCommand,
	BuildDocgenCommand,
	BuildLayoutCommand,
	BuildPlayIngestCommand,
	BuildPlayPushCommand,
}

func main() {
	sweepUpgradeSidecar()
	rootCmd := buildRootCommand()
	if err := rootCmd.Execute(); err != nil {
		os.Exit(exitCodeFor(err).Int())
	}
}

// buildRootCommand assembles the production Cobra root from the one static
// command registry used by main. Tests may resolve commands from this exact
// tree without executing external command dependencies.
func buildRootCommand() *cobra.Command {
	rootCmd := newRootCommand()
	for _, build := range commands {
		rootCmd.AddCommand(build())
	}
	// Cobra only reaches PersistentPreRunE for a RUNNABLE command; a command
	// that merely groups subcommands short-circuits with flag.ErrHelp first
	// inside execute(). Those groups get a help-printing RunE below, so the
	// version alias reaches `peasant web`, `peasant metrics`, and every other
	// parent exactly like it reaches a leaf command.
	showAllCommands(rootCmd)
	makeGroupCommandsRunnable(rootCmd)
	quietInterruptedQuestions(rootCmd)
	return rootCmd
}

// newRootCommand is the root with its persistent flags and no subcommands.
func newRootCommand() *cobra.Command {
	rootCmd := &cobra.Command{
		Use:   "peasant",
		Short: "Developer observability for AI coding agent sessions",
		// The root has no work of its own: with no subcommand it prints help,
		// which is what Cobra's non-runnable-root path (flag.ErrHelp) shows
		// today. Being runnable matters only because that same path returns
		// ErrHelp BEFORE PersistentPreRunE runs, which would make the
		// -v/--version alias below unreachable for `peasant -v` itself.
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	// The flag's default is the resolved path, which Cobra already prints as
	// (default "..."); the usage text must not carry a second default.
	rootCmd.PersistentFlags().String("config", string(defaults.Config.FilePath), "Path to config file")
	rootCmd.PersistentFlags().String("data-dir", "", "Override the data directory (default: $XDG_DATA_HOME or ~/.local/share); the DB + peasant-sync live under <data-dir>/peasant")
	rootCmd.PersistentFlags().String("config-dir", "", "Override the config directory (default: $XDG_CONFIG_HOME or ~/.config); config lives under <config-dir>/peasant")
	rootCmd.PersistentFlags().String("state-dir", "", "Override the state directory (default: $XDG_STATE_HOME or ~/.local/state); logs/PID live under <state-dir>/peasant")
	// -v / --version alias the version subcommand. They are persistent on
	// purpose: `peasant web --version` prints the version and stops before the
	// subcommand runs, which is normal CLI behavior for a persistent flag. The
	// -v shorthand is deliberately reserved: no command under cmd/peasant may
	// claim it while the alias exists.
	//
	// A child command's OWN --version flag shadows this one (verified for
	// `upgrade`, whose --version is a release-tag string): name collisions
	// resolve to the child flag, and the pre-run below ignores a --version
	// that is not the root boolean.
	rootCmd.PersistentFlags().BoolP("version", "v", false, "Print the version")
	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		requested, err := cmd.Flags().GetBool("version")
		if err != nil || !requested {
			return silenceUsageAfterInvocationChecks(cmd)
		}
		// Same print path as the version subcommand; the sentinel error is
		// then mapped to exit 0 by main. Cobra would otherwise echo the empty
		// sentinel message and the usage block after the pre-run, so silence
		// them for this invocation before returning.
		printVersion(cmd.OutOrStdout())
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		return &versionRequestedError{}
	}
	setHelpScreen(rootCmd, rootHelp, nil)
	return rootCmd
}

// makeGroupCommandsRunnable gives every command that only groups subcommands a
// help-printing RunE. Without it, `peasant web --version` would show help
// instead of the version line: a non-runnable command returns flag.ErrHelp
// from execute() BEFORE the persistent pre-run chain runs.
//
// The visible behavior of the group commands is unchanged: `peasant web` still
// prints web's help and exits 0, exactly where the non-runnable ErrHelp path
// ended. Commands that already run something (a builder-owned Run/RunE, such
// as `sessions`) keep their RunE.
//
// Every group, the ones given a RunE here and builder-owned ones alike, also
// refuses positional arguments unless its builder declared an Args validator.
// Cobra checks for unknown subcommands only at the root, so without this
// `peasant sessions bogus` or `peasant village bogus` would print help and
// exit 0. With it they fail like `peasant bogus`: an unknown-command error,
// the usage block, and exit 1.
func makeGroupCommandsRunnable(cmd *cobra.Command) {
	for _, sub := range cmd.Commands() {
		if len(sub.Commands()) > 0 {
			if !sub.Runnable() {
				sub.RunE = func(c *cobra.Command, args []string) error {
					return c.Help()
				}
			}
			if sub.Args == nil {
				sub.Args = cobra.NoArgs
			}
		}
		makeGroupCommandsRunnable(sub)
	}
}

// quietInterruptedQuestions keeps Cobra from printing an error for a question
// that ctrl+c or a terminate signal ended: the question already said so.
func quietInterruptedQuestions(cmd *cobra.Command) {
	for _, sub := range cmd.Commands() {
		if run := sub.RunE; run != nil {
			sub.RunE = func(c *cobra.Command, args []string) error {
				err := run(c, args)
				if ask.Interrupted(err) {
					c.SilenceErrors = true
				}
				return err
			}
		}
		quietInterruptedQuestions(sub)
	}
}

// silenceUsageAfterInvocationChecks turns the usage block off once the
// invocation itself is known to be well formed, so a runtime failure (a failed
// harvest, an unreadable config, a missing session) prints only its error.
//
// When the persistent pre-run fires, Cobra has already parsed the flags and
// validated the positional arguments; those failures still print usage. Cobra
// validates required flags and flag groups only AFTER this hook, so they are
// checked here first: a missing required flag or a broken flag group is an
// invocation error and keeps its usage block.
func silenceUsageAfterInvocationChecks(cmd *cobra.Command) error {
	if err := cmd.ValidateRequiredFlags(); err != nil {
		return err
	}
	if err := cmd.ValidateFlagGroups(); err != nil {
		return err
	}
	cmd.SilenceUsage = true
	return nil
}

// exitCodeFor maps a command failure to the status peasant exits with.
//
// The distinctions exist for a reader that cannot read the message: a generated
// Git hook sees the status and nothing else. A push that failed before sending
// anything must not be reported by that hook as one that published part of its
// work, and a review that found residue is not a review that failed. The version alias is the mirror image: its
// sentinel error is a success, and main maps it to exit 0.
func exitCodeFor(err error) defaults.ExitCode {
	var versionRequested *versionRequestedError
	if errors.As(err, &versionRequested) {
		return defaults.ExitOK
	}
	var interrupted *ask.InterruptedError
	if errors.As(err, &interrupted) {
		if interrupted.Signal == syscall.SIGTERM {
			return defaults.ExitTerminated
		}
		return defaults.ExitInterrupted
	}
	var nothingAttempted *pushNothingAttemptedError
	if errors.As(err, &nothingAttempted) {
		return defaults.ExitNothingAttempted
	}
	var next *nextCommandError
	if errors.As(err, &next) && next.code > defaults.ExitOK {
		return next.code
	}
	var findings *sessionsReviewFindingsError
	if errors.As(err, &findings) {
		return defaults.ExitFindings
	}
	var usage *clicontract.UsageError
	if errors.As(err, &usage) {
		return defaults.ExitUsage
	}
	return defaults.ExitFailure
}
