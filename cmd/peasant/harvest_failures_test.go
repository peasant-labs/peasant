package main

import (
	"bytes"
	_ "embed"
	"errors"
	"io/fs"
	"strings"
	"syscall"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/harvest_failures.yaml
var harvestFailuresData []byte

const harvestFailuresPath = "cmd/peasant/testdata/harvest_failures.yaml"

type harvestFailureCase struct {
	Name      string   `yaml:"name"`
	Failed    string   `yaml:"failed"`
	Ended     string   `yaml:"ended"`
	WantError string   `yaml:"wantError"`
	WantShown []string `yaml:"wantShown"`
}

func TestHarvestSaysWhySessionsWereLeftBehind(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string             `yaml:"requiredNames"`
		Cases         []harvestFailureCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(harvestFailuresData, &fixture); err != nil {
		t.Fatal(err)
	}
	causes := map[string]error{
		"disk":       &fs.PathError{Op: "mkdir", Path: "/data/peasant", Err: syscall.ENOSPC},
		"unreadable": errors.New("the source can't be read"),
	}
	present := map[string]bool{}
	for _, test := range fixture.Cases {
		present[test.Name] = true
		execution := harvestExecution{kind: harvestCompletionSucceeded, result: &ingest.PipelineResult{}}
		if test.Failed != "" {
			execution.result.Summary.Errors = 1
			execution.result.Sessions = []ingest.SessionResult{{SessionID: "agent-a1", Harness: ingest.HarnessClaudeCode, Status: ingest.DiffNew, NotStored: causes[test.Failed]}}
		}
		if test.Ended != "" {
			execution = harvestExecution{kind: harvestCompletionFailed, runErr: causes[test.Ended]}
		}
		cmd, _, err := buildRootCommand().Find([]string{"harvest"})
		if err != nil {
			t.Fatal(err)
		}
		var shown bytes.Buffer
		cmd.SetOut(&shown)
		cmd.SetErr(&shown)
		got := ""
		if err := outputHarvest(cmd, execution, harvestOutputOptions{flags: &harvestFlags{}, stateDir: t.TempDir()}); err != nil {
			got = err.Error()
		}
		if got != test.WantError {
			t.Errorf("%s: harvest ends with %q, want %q", test.Name, got, test.WantError)
		}
		for _, want := range test.WantShown {
			if !strings.Contains(shown.String(), want) {
				t.Errorf("%s: harvest doesn't say %q:\n%s", test.Name, want, shown.String())
			}
		}
	}
	if err := testutil.RequireFixtureNames(harvestFailuresPath, "case", fixture.RequiredNames, present); err != nil {
		t.Fatal(err)
	}
}
