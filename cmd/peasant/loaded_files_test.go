package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/loaded_files_commands.yaml
var loadedFilesCommandsYAML []byte

// TestCommandsAndTheFilesTheAgentLoaded runs the commands that read the same
// decision as village push. The fixture of village push holds its own cases.
func TestCommandsAndTheFilesTheAgentLoaded(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name         string   `yaml:"name"`
			Kind         string   `yaml:"kind"`
			Settings     string   `yaml:"settings"`
			Args         []string `yaml:"args"`
			Holds        []string `yaml:"holds"`
			Misses       []string `yaml:"misses"`
			Stderr       []string `yaml:"stderr"`
			StderrMisses []string `yaml:"stderrMisses"`
			StdoutIsJSON bool     `yaml:"stdoutIsJSON"`
			// Error is a part of the error, or any.
			Error string `yaml:"error"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(loadedFilesCommandsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	const session = "0a0a0a0a-0000-4000-8000-00000000000a"
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			kind := c.Kind
			if kind == "" {
				kind = "loaded_files"
			}
			w := newSelectedWorld(t, selectedCase{Seeds: []selectedSeed{{ID: session, Kind: kind}}})
			settings, err := os.ReadFile(w.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(w.cfgPath, append(settings, c.Settings...), 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "out")
			fill := strings.NewReplacer("{session}", session)
			args := []string{"--data-dir", w.dir, "--config-dir", w.dir, "--state-dir", w.dir, "--config", w.cfgPath}
			for _, arg := range c.Args {
				args = append(args, fill.Replace(arg))
			}
			if c.Args[0] == "export" && !c.StdoutIsJSON {
				args = append(args, "--output-dir", out)
			}
			root := buildRootCommand()
			var stdout, stderr bytes.Buffer
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs(args)
			err = root.Execute()
			written := stdout.String()
			if err == nil && c.Args[0] == "export" && !c.StdoutIsJSON {
				written += filesUnder(t, out)
			}
			asked := (err != nil) == (c.Error != "")
			if asked && err != nil && c.Error != "any" {
				asked = strings.Contains(err.Error(), c.Error)
			}
			if !asked {
				t.Fatalf("error = %v, want %q\n%s%s", err, c.Error, written, stderr.String())
			}
			if c.StdoutIsJSON && !json.Valid(stdout.Bytes()) {
				t.Errorf("stdout is not one JSON document:\n%s", stdout.String())
			}
			for _, want := range c.Holds {
				if !strings.Contains(written, fill.Replace(want)) {
					t.Errorf("the output misses %q:\n%s", want, written)
				}
			}
			for _, other := range c.Misses {
				if strings.Contains(written, other) {
					t.Errorf("the output holds %q:\n%s", other, written)
				}
			}
			for _, other := range c.StderrMisses {
				if strings.Contains(stderr.String(), other) {
					t.Errorf("stderr holds %q:\n%s", other, stderr.String())
				}
			}
			for _, want := range c.Stderr {
				if !strings.Contains(stderr.String(), fill.Replace(want)) {
					t.Errorf("stderr misses %q:\n%s", want, stderr.String())
				}
			}
		})
	}
}
