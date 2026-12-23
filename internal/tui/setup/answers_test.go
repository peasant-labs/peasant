package setup

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/answers.yaml
var answersData []byte

type answersCase struct {
	Name            string            `yaml:"name"`
	Config          string            `yaml:"config"`
	Meanwhile       string            `yaml:"meanwhile"`
	ClaudeInstalled bool              `yaml:"claudeInstalled"`
	ClaudeDays      int               `yaml:"claudeDays"`
	ScanDone        bool              `yaml:"scanDone"`
	RetentionFails  bool              `yaml:"retentionFails"`
	Change          []string          `yaml:"change"`
	Show            map[string]string `yaml:"show"`
	Fixed           []string          `yaml:"fixed"`
	Want            struct {
		RefusedFirst bool     `yaml:"refusedFirst"`
		FileContains []string `yaml:"fileContains"`
		Retention    int      `yaml:"retention"`
		NoteContains string   `yaml:"noteContains"`
	} `yaml:"want"`
}

// testSource is a Source over a temporary folder. written holds the period the
// last save gave Claude Code.
func testSource(t *testing.T, configYAML string) (Source, *int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if configYAML != "" {
		if err := os.WriteFile(path, []byte(configYAML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	written := new(int)
	return Source{
		ConfigPath: path,
		Load: func() (*config.Config, error) {
			return config.Load(path, &ingest.OSFileSystem{}, &testutil.StubGitResolver{})
		},
		RetentionNow:    func() (int, bool) { return 0, false },
		Retention:       func(days int) error { *written = days; return nil },
		ClaudeInstalled: func() bool { return false },
		Stored:          func(context.Context) ([]store.IngestedSessionRow, error) { return nil, nil },
		Paths:           plainPaths{},
		Repositories:    plainRepositories{},
	}, written
}

func TestAnswers(t *testing.T) {
	var fixture struct {
		RequiredNames []string      `yaml:"requiredNames"`
		Cases         []answersCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(answersData, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			source, written := testSource(t, test.Config)
			source.ClaudeInstalled = func() bool { return test.ClaudeInstalled }
			source.RetentionNow = func() (int, bool) { return test.ClaudeDays, test.ClaudeDays > 0 }
			if test.RetentionFails {
				source.Retention = func(int) error { return errors.New("settings.json is read only") }
			}
			given, err := openAnswers(source)
			if err != nil {
				t.Fatal(err)
			}
			if test.ScanDone {
				given.scan = onboarding.ScanDone
			}
			for _, raw := range test.Change {
				key, err := onboarding.NewFieldKey(raw)
				if err != nil {
					t.Fatal(err)
				}
				if err := given.change(key); err != nil {
					t.Fatal(err)
				}
			}
			shown := map[string]string{}
			for _, field := range given.fields(onboarding.FlowImportPrivacy) {
				row, err := given.setting(field)
				if err != nil {
					t.Fatal(err)
				}
				shown[field.Label()] = row.value()
				if slices.Contains(test.Fixed, field.Label()) && row.changeable() {
					t.Errorf("%s can be changed, want it only shown", field.Label())
				}
			}
			if len(shown) != len(test.Show) {
				t.Errorf("shown = %v, want %v", shown, test.Show)
			}
			for label, want := range test.Show {
				if shown[label] != want {
					t.Errorf("%s = %q, want %q", label, shown[label], want)
				}
			}
			if test.Meanwhile != "" {
				if err := os.WriteFile(source.ConfigPath, []byte(test.Meanwhile), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			note, err := given.save(context.Background(), given.context())
			if test.Want.RefusedFirst {
				if !errors.Is(err, errConfigMoved) {
					t.Fatalf("first save = %v, want %v", err, errConfigMoved)
				}
				if data, _ := os.ReadFile(source.ConfigPath); string(data) != test.Meanwhile {
					t.Fatalf("a refused save wrote the file:\n%s", data)
				}
				note, err = given.save(context.Background(), given.context())
			}
			if err != nil {
				t.Fatal(err)
			}
			if *written != test.Want.Retention {
				t.Errorf("Claude Code's period written = %d, want %d", *written, test.Want.Retention)
			}
			if !strings.Contains(string(note), test.Want.NoteContains) || (test.Want.NoteContains == "" && note != "") {
				t.Errorf("note = %q, want it to contain %q", note, test.Want.NoteContains)
			}
			data, err := os.ReadFile(source.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range test.Want.FileContains {
				if !strings.Contains(string(data), want) {
					t.Errorf("config.yaml lacks %q:\n%s", want, data)
				}
			}
		})
	}
}
