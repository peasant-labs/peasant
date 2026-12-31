package main

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/spf13/cobra"
)

//go:embed testdata/settings_messages.yaml
var settingsMessagesYAML []byte

type settingsMessageCase struct {
	Name string `yaml:"name"`
	// Path is under the test's home folder. Empty means no file was read.
	Path    string `yaml:"path"`
	Outcome string `yaml:"outcome"`
	Err     string `yaml:"err"`
	Exists  bool   `yaml:"exists"`
	Flag    string `yaml:"flag"`
	WantErr string `yaml:"want_err"`
	Notice  string `yaml:"notice"`
}

func TestSettingsMessages(t *testing.T) {
	var doc struct {
		RequiredNames []string              `yaml:"requiredNames"`
		Cases         []settingsMessageCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(settingsMessagesYAML, &doc); err != nil {
		t.Fatal(err)
	}
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			path := ""
			if tc.Path != "" {
				path = filepath.Join(home, tc.Path)
			}
			if tc.Err != "" {
				cause := errors.New(tc.Err)
				err := settingsError(tc.Outcome, path, cause)
				if err.Error() != tc.WantErr || !errors.Is(err, cause) {
					t.Fatalf("settings error\n got: %q\nwant: %q", err.Error(), tc.WantErr)
				}
				return
			}
			if tc.Exists {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := &cobra.Command{}
			cmd.Flags().String("config", "", "")
			cmd.Flags().String("config-dir", "", "")
			if tc.Flag != "" {
				if err := cmd.Flags().Set(tc.Flag, "x"); err != nil {
					t.Fatal(err)
				}
			}
			if got := noSettingsNotice(cmd, path); got != tc.Notice {
				t.Fatalf("notice\n got: %q\nwant: %q", got, tc.Notice)
			}
		})
	}
}
