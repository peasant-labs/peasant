package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/spf13/cobra"
)

// unreadableSettingsError says that the settings file stopped a command, and
// what to do about it. The cause stays reachable, so an exit code or a typed
// refusal inside it is not lost.
type unreadableSettingsError struct {
	path string
	err  error
}

// settingsError reports settings a command could not use. path is empty when no
// file was read.
func settingsError(path string, err error) error {
	return &unreadableSettingsError{path: path, err: err}
}

func (e *unreadableSettingsError) Error() string {
	text := "your settings can't be used: " + strings.TrimPrefix(e.err.Error(), "config: ")
	if e.path == "" {
		return text
	}
	return fmt.Sprintf("%s\nfix %s, then try again", strings.TrimRight(text, ". "), discovery.DisplayFolder(e.path))
}

func (e *unreadableSettingsError) Unwrap() error { return e.err }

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
	return "peasant isn't set up yet, so it uses the defaults. `peasant kickstart` sets it up."
}
