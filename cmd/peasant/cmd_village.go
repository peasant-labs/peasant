package main

import (
	"github.com/spf13/cobra"
)

// BuildVillageCommand constructs the village command group with push, login,
// and logout subcommands for interacting with the remote Peasant village.
func BuildVillageCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "village",
		Short: "Publish to village, and work with the transcripts there",
		Long:  "Village is the site where you share sessions with others. These commands log in, publish, share and pull.",
	}

	// push, login, and logout stay directly under `village` deliberately. They are not grouped under a
	// `transcripts` subcommand the way pull/list/context are: a `village
	// transcripts push` alias is a possible future addition, but the asymmetry here
	// is chosen, not an oversight.
	cmd.AddCommand(BuildPushCommand())
	cmd.AddCommand(BuildVillageShareCommand())
	cmd.AddCommand(BuildVillageUnshareCommand())
	cmd.AddCommand(BuildVillageDeleteCommand())
	cmd.AddCommand(BuildLoginCommand())
	cmd.AddCommand(BuildLogoutCommand())

	// transcripts {pull, list, context} and annotations {sync} are the pull-side
	// surface.
	cmd.AddCommand(BuildVillageTranscriptsCommand())
	cmd.AddCommand(BuildVillageAnnotationsCommand())

	// hooks {install, status, uninstall} manages the opt-in per-repository git
	// hooks that run the push above. It lives under `village` because the only
	// thing a managed hook does is a village upload.
	cmd.AddCommand(BuildVillageHooksCommand())

	// auto turns on auto-publish for one repository: a rule in hooks.yaml and
	// the hook that applies it.
	cmd.AddCommand(BuildVillageAutoCommand())
	cmd.AddCommand(BuildVillageCollectivesCommand())
	cmd.AddCommand(BuildVillageContributionsCommand())

	readableRefusals(cmd)
	return cmd
}
