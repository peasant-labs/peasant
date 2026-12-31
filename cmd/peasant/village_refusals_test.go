package main

import (
	_ "embed"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/village_refusals.yaml
var villageRefusalsYAML []byte

func TestVillageRefusalsAreReadable(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name    string                `yaml:"name"`
			Refused testutil.VillageFault `yaml:"refused"`
			Args    []string              `yaml:"args"`
			Exit    int                   `yaml:"exit"`
			Shows   []string              `yaml:"shows"`
			Hides   []string              `yaml:"hides"`
			JSON    []string              `yaml:"json"`
			Log     []string              `yaml:"log"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(villageRefusalsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	const ready, public = "11111111-0000-4000-8000-00000000000a", "11111111-0000-4000-8000-00000000000c"
	expand := strings.NewReplacer("{ready}", ready, "{public}", public).Replace
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newSelectedWorld(t, selectedCase{Seeds: []selectedSeed{
				{ID: ready, Kind: "ready", Where: "repo"},
				{ID: public, Kind: "ready", Where: "repo", Published: true},
			}})
			tc.Refused.Path = expand(tc.Refused.Path)
			w.village.Fail(tc.Refused)
			var args []string
			for _, arg := range tc.Args {
				args = append(args, expand(arg))
			}
			out := runVillageCommand(t, w.dir, false, strings.NewReader(""), append(args, "--config", w.cfgPath))
			if out.err == nil {
				t.Fatalf("the command succeeded:\n%s\n%s", out.stdout, out.stderr)
			}
			if got := exitCodeFor(out.err).Int(); got != tc.Exit {
				t.Errorf("exit = %d, want %d", got, tc.Exit)
			}
			// The address and the folders are the run's own, and a port or a
			// folder's number can hold any digits.
			own := strings.NewReplacer(w.village.URL(), "{site}", w.dir, "{dir}", w.repo, "{repo}")
			seen := out.stdout + "\n" + out.stderr + "\n" + out.err.Error() + "\n"
			seen = own.Replace(seen)
			for _, want := range tc.Shows {
				if !strings.Contains(seen, want) {
					t.Errorf("a person does not see %q:\n%s", want, seen)
				}
			}
			for _, hidden := range tc.Hides {
				if strings.Contains(seen, hidden) {
					t.Errorf("a person sees %q:\n%s", hidden, seen)
				}
			}
			for _, want := range tc.JSON {
				if !json.Valid([]byte(out.stdout)) || !strings.Contains(out.stdout, want) {
					t.Errorf("--json misses %q:\n%s", want, out.stdout)
				}
			}
			if len(tc.Log) == 0 {
				return
			}
			log := pushErrorLogUnder(t, w.dir)
			for _, want := range tc.Log {
				if !strings.Contains(log, want) {
					t.Errorf("the log misses %q:\n%s", want, log)
				}
			}
		})
	}
}

// pushErrorLogUnder returns the text of the error logs a push wrote under dir.
func pushErrorLogUnder(t *testing.T, dir string) string {
	t.Helper()
	var text strings.Builder
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".log") {
			return err
		}
		raw, err := os.ReadFile(path)
		text.Write(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return text.String()
}
