package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/autopublish/autopublishtest"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/githooks"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/tui/ftue"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/broken_settings.yaml
var brokenSettingsYAML []byte

type brokenSettingsCommand struct {
	Name       string   `yaml:"name"`
	Args       []string `yaml:"args"`
	AsHook     bool     `yaml:"asHook"`
	AlwaysRuns bool     `yaml:"alwaysRuns"`
	WantExit   int      `yaml:"wantExit"`
	Says       string   `yaml:"says"`
}

type brokenSettingsCase struct {
	Name     string   `yaml:"name"`
	Document string   `yaml:"document"`
	Folder   bool     `yaml:"folder"`
	Absent   bool     `yaml:"absent"`
	Want     []string `yaml:"want"`
	WantNot  string   `yaml:"wantNot"`
}

const brokenSettingsSession = "dddddddd-dddd-4ddd-8ddd-000000000451"

// TestRedactionStopsOnBrokenSettings runs every command that redacts, that says
// what redaction leaves, or that installs a hook that publishes, while
// config.yaml holds a mistake. Each one must stop, write nothing, send nothing,
// and not print what the file holds. Reading a hook's state and removing it go on.
func TestRedactionStopsOnBrokenSettings(t *testing.T) {
	t.Parallel()
	var fixture struct {
		OwnWords         string                  `yaml:"ownWords"`
		RequiredCommands []string                `yaml:"requiredCommands"`
		Commands         []brokenSettingsCommand `yaml:"commands"`
		RequiredNames    []string                `yaml:"requiredNames"`
		Cases            []brokenSettingsCase    `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(brokenSettingsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	commands := make([]string, 0, len(fixture.Commands))
	for _, c := range fixture.Commands {
		commands = append(commands, c.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredCommands}, commands, "broken settings commands"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newBrokenSettingsWorld(t, tc, fixture.OwnWords)
			for _, c := range fixture.Commands {
				t.Run(c.Name, func(t *testing.T) { w.check(t, tc, c, fixture.OwnWords) })
			}
			w.checkKickstart(t, tc)
			if published := len(w.village.Publishes()) > 0; published != (len(tc.Want) == 0) {
				t.Errorf("published = %t, want %t", published, len(tc.Want) == 0)
			}
		})
	}
}

// brokenSettingsWorld is a computer signed in to a Village, with automatic
// publishing on for its repository, one stored session that holds the person's
// own words, and the saved copy `peasant redact` rewrites.
type brokenSettingsWorld struct {
	*autoPublishWorld
	config string
}

func newBrokenSettingsWorld(t *testing.T, tc brokenSettingsCase, ownWords string) brokenSettingsWorld {
	t.Helper()
	rules := autopublishtest.Load(t)
	var covered autopublishtest.Case
	for _, c := range rules.For(t, autopublishtest.DriverPush) {
		if c.Name == "covered-push-publishes-private-and-shares" {
			covered = c
		}
	}
	w := brokenSettingsWorld{autoPublishWorld: newAutoPublishWorld(t, rules, covered)}
	w.writeRules(t, covered)

	db := w.openStore(t)
	seedReviewSession(t, db, reviewSeed{ID: brokenSettingsSession}, []reviewBodyEntry{
		{Role: "user", Text: "please rename " + ownWords},
		{Role: "assistant", Text: "renamed"},
	}, 0)
	input, err := db.LoadPublicationInput(t.Context(), brokenSettingsSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	transcript := []byte(`{"role":"user","content":"please rename ` + ownWords + `"}` + "\n")
	meta := input.Metadata
	meta.ContentHash = schema.ComputeTranscriptHash(transcript)
	meta.MetadataHash = schema.ComputeMetadataHash(&meta)
	raw, err := json.Marshal(&meta)
	if err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(string(defaults.ResolveDataDirPathWith(w.dir)), "peasant-sync", "github.com-acme-tools", brokenSettingsSession)
	if err := os.MkdirAll(saved, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		brokenSettingsSession + defaults.TranscriptPrefix + schema.SourceFormatJSONL.String(): transcript,
		brokenSettingsSession + defaults.MetadataSuffix:                                       raw,
	} {
		if err := os.WriteFile(filepath.Join(saved, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	w.config = defaults.ResolveConfigFilePathWith(w.dir).String()
	switch {
	case tc.Folder:
		err = os.MkdirAll(w.config, 0o700)
	case !tc.Absent:
		err = os.WriteFile(w.config, []byte(tc.Document), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// checkKickstart publishes from setup, whose saved settings broke after it wrote
// them.
func (w brokenSettingsWorld) checkKickstart(t *testing.T, tc brokenSettingsCase) {
	t.Helper()
	if len(tc.Want) == 0 {
		return
	}
	root := newTestRoot()
	if err := root.ParseFlags([]string{"--data-dir", w.dir, "--config-dir", w.dir, "--state-dir", w.dir}); err != nil {
		t.Fatal(err)
	}
	answers := ftue.WizardAnswers{FinalConsent: true, Destination: ftue.DestinationVillage, ProviderSelections: []ftue.ProviderSelection{{Harness: defaults.HarnessClaudeCode.String()}}, SelectedSessions: []ftue.SessionListing{{Harness: defaults.HarnessClaudeCode.String(), SessionID: brokenSettingsSession}}}
	publish := buildKickstartJourneyOperations(root, w.config, nil, nil, true, nil, kickstartJourneyDeps{})[ftue.StagePublication]
	effects, _, err := publish(t.Context(), ftue.JourneyRequest{Answers: answers})
	if err == nil || len(effects) != 0 {
		t.Fatalf("setup published: %+v", effects)
	}
	for _, want := range tc.Want {
		if want = strings.ReplaceAll(want, "{config}", w.config); !strings.Contains(err.Error(), want) {
			t.Errorf("the setup error does not say %q:\n%v", want, err)
		}
	}
}

func (w brokenSettingsWorld) check(t *testing.T, tc brokenSettingsCase, c brokenSettingsCommand, ownWords string) {
	outDir := filepath.Join(t.TempDir(), "out")
	args := []string{"--data-dir", w.dir, "--config-dir", w.dir, "--state-dir", w.dir}
	for _, arg := range c.Args {
		args = append(args, strings.NewReplacer("{session}", brokenSettingsSession, "{out}", outDir, "{repo}", w.repo).Replace(arg))
	}
	if c.AsHook {
		args = githooks.RepositoryArgv(w.repo, w.binding())[1:]
	}
	root := newTestRoot()
	root.AddCommand(BuildRedactCommand(), BuildSessionsCommand(), BuildExportCommand(), BuildPushCommand(), BuildHarvestCommand(), BuildVillageCommand())
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	before, hooksBefore := directoryDigest(t, w.dir), directoryDigest(t, w.repo)
	err := root.Execute()
	output := stdout.String() + stderr.String()
	if strings.Contains(output+fmt.Sprint(err), ownWords) && len(tc.Want) > 0 {
		t.Errorf("the output holds the words the person wants hidden:\n%s\n%v", output, err)
	}
	if len(tc.Want) == 0 || c.AlwaysRuns {
		if err != nil {
			t.Fatalf("the command did not run: %v\n%s", err, output)
		}
		return
	}
	if err == nil {
		t.Fatalf("the command ran without the person's own patterns:\n%s", output)
	}
	if exit := exitCodeFor(err); exit.Int() != c.WantExit {
		t.Errorf("exit = %d, want %d", exit, c.WantExit)
	}
	for _, want := range tc.Want {
		if want = strings.ReplaceAll(want, "{config}", w.config); !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q:\n%v", want, err)
		}
	}
	if tc.WantNot != "" && strings.Contains(err.Error(), tc.WantNot) {
		t.Errorf("the error says %q:\n%v", tc.WantNot, err)
	}
	if !strings.HasPrefix(err.Error(), c.Says+" There's a mistake") {
		t.Errorf("the error does not start with %q:\n%v", c.Says, err)
	}
	if !strings.Contains(stderr.String(), err.Error()) {
		t.Errorf("the person is not told:\n%s", output)
	}
	if stdout.Len() != 0 {
		t.Errorf("a stopped command wrote a result:\n%s", stdout.String())
	}
	if after := directoryDigest(t, w.dir); fmt.Sprint(before) != fmt.Sprint(after) {
		t.Errorf("a stopped command changed files:\nbefore %v\nafter  %v", before, after)
	}
	if after := directoryDigest(t, w.repo); fmt.Sprint(hooksBefore) != fmt.Sprint(after) {
		t.Errorf("a stopped command changed the repository:\nbefore %v\nafter  %v", hooksBefore, after)
	}
	if _, statErr := os.Stat(outDir); !os.IsNotExist(statErr) {
		t.Errorf("a stopped command created %s", outDir)
	}
}
