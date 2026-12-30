package main

import (
	"bytes"
	_ "embed"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/autopublish/autopublishtest"
	"github.com/peasant-labs/peasant/internal/githooks"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/village_hooks_status_starts.yaml
var villageHooksStatusStartsYAML []byte

// statusHook is the pre-push hook a status case reads.
type statusHook string

const (
	statusHookInstalled        statusHook = "installed"
	statusHookInstalledNoStart statusHook = "installed-no-start"
	statusHookByHandNoStart    statusHook = "by-hand-no-start"
)

// TestVillageHooks_StatusSaysWhenAHookStarts pins what status says about the
// start of a hook installed without a rule, and that reading it changes nothing.
func TestVillageHooks_StatusSaysWhenAHookStarts(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name  string     `yaml:"name"`
			Hook  statusHook `yaml:"hook"`
			Says  []string   `yaml:"says"`
			Omits []string   `yaml:"omits"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(villageHooksStatusStartsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			w := newAutoPublishWorld(t, autopublishtest.Load(t), autopublishtest.Case{})
			slot := filepath.Join(w.repo, ".git", "hooks", "pre-push")
			switch c.Hook {
			case statusHookInstalled:
				if stdout, stderr, err := w.run(t, BuildVillageCommand(), "hooks", "install", "--event", "pre-push", "--dir", w.repo); err != nil {
					t.Fatalf("hooks install: %v\n%s%s", err, stdout, stderr)
				}
			case statusHookInstalledNoStart:
				w.installHookWithoutStart(t)
			case statusHookByHandNoStart:
				section, err := githooks.ManualSnippet(githooks.EventPrePush, w.repo, slot, githooks.Binding{})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(slot), 0o700); err != nil {
					t.Fatal(err)
				}
				// ast-grep-ignore: no-unsafe-executable-write -- not executed: only the status reads it.
				if err := os.WriteFile(slot, []byte("#!/bin/sh\n"+section+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatalf("unknown hook %q", c.Hook)
			}
			before, err := os.ReadFile(slot)
			if err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := w.run(t, BuildVillageCommand(), "hooks", "status", "--dir", w.repo)
			if err != nil {
				t.Fatalf("hooks status: %v\n%s", err, stderr)
			}
			for _, want := range c.Says {
				if !strings.Contains(stdout, want) {
					t.Errorf("status does not say %q:\n%s", want, stdout)
				}
			}
			for _, omitted := range c.Omits {
				if strings.Contains(stdout, omitted) {
					t.Errorf("status says %q:\n%s", omitted, stdout)
				}
			}
			after, err := os.ReadFile(slot)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("status changed the hook:\n%s", after)
			}
		})
	}
}
