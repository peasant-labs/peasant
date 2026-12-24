package main

import (
	"bytes"
	_ "embed"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/flag_error_status.yaml
var flagErrorStatusYAML []byte

func TestFlagErrorStatus(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string   `yaml:"name"`
			Args      []string `yaml:"args"`
			WantExit  int      `yaml:"wantExit"`
			WantSaid  []string `yaml:"wantSaid"`
			WantUsage bool     `yaml:"wantUsage"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(flagErrorStatusYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			home := t.TempDir()
			root := buildRootCommand()
			var out, said bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&said)
			root.SetArgs(append([]string{"--config-dir=" + home, "--data-dir=" + home, "--state-dir=" + home}, test.Args...))
			err := root.Execute()
			if err == nil {
				t.Fatal("the command succeeded")
			}
			if got := exitCodeFor(err).Int(); got != test.WantExit {
				t.Errorf("exit = %d, want %d: %v", got, test.WantExit, err)
			}
			for _, want := range test.WantSaid {
				if !strings.Contains(said.String(), want) {
					t.Errorf("stderr doesn't say %q:\n%s", want, said.String())
				}
			}
			if usage := strings.Contains(out.String()+said.String(), "Usage:"); usage != test.WantUsage {
				t.Errorf("usage printed = %v, want %v:\n%s%s", usage, test.WantUsage, out.String(), said.String())
			}
		})
	}
}
