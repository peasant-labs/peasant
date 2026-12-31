package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/spf13/cobra"
)

// settingsError reports settings a command could not use. outcome is one of
// the config sentences, or empty where none is true. path is empty when no file was
// read. An error about an old config.toml names that file instead.
func settingsError(outcome, path string, err error) error {
	var old *oldSettingsError
	if errors.As(err, &old) {
		if outcome == "" {
			return old
		}
		return fmt.Errorf("%s %w", outcome, old)
	}
	var other *config.FileError
	if errors.As(err, &other) {
		path = other.Path
	}
	mistake := &config.Mistake{Outcome: outcome, Err: err}
	if path != "" {
		mistake.File = discovery.DisplayFolder(path)
	}
	return mistake
}

// oldSettingsError stops a command that only reads when the settings are still in
// a config.toml, which it would have to convert first. It is no mistake.
type oldSettingsError struct{ path string }

func (e *oldSettingsError) Error() string {
	return fmt.Sprintf("Your settings are still in an old file, %s, and this command can't convert it. Run `peasant config` once, then try again.", discovery.DisplayFolder(e.path))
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
