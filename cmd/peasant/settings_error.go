package main

import (
	"fmt"
	"os"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/spf13/cobra"
)

// settingsError reports settings a command could not use. outcome is one of
// the config sentences, or empty where none is true. path is empty when no file was
// read.
func settingsError(outcome, path string, err error) error {
	mistake := &config.Mistake{Outcome: outcome, Err: err}
	if path != "" {
		mistake.File = discovery.DisplayFolder(path)
	}
	return mistake
}

// noSettingsNotice tells a person that a run uses the defaults because there is
// no settings file. It names the path only when the person chose it, because
// then the path may be the mistake.
func noSettingsNotice(cmd *cobra.Command, path string) string {
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return ""
	}
	if cmd.Flags().Changed("config") || cmd.Flags().Changed("config-dir") {
		return fmt.Sprintf("there is no settings file at %s, so peasant uses the defaults.", discovery.DisplayFolder(path))
	}
	return "peasant isn't set up yet, so it uses the defaults. run `peasant kickstart`."
}
