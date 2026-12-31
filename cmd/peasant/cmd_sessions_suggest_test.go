package main

import (
	"bytes"
	_ "embed"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/sessions_suggest.yaml
var sessionsSuggestYAML []byte

//go:embed testdata/sessions_suggest.manifest.yaml
var sessionsSuggestManifestYAML []byte

const suggestSessionID = "7c7c7c7c-0000-4000-8000-000000000001"

func TestSessionsSuggest(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Session []struct {
			Role schema.Role `yaml:"role"`
			Text string      `yaml:"text"`
		} `yaml:"session"`
		Cases []struct {
			Name  string `yaml:"name"`
			Steps []struct {
				Args    []string `yaml:"args"`
				Stdin   string   `yaml:"stdin"`
				Want    []string `yaml:"want"`
				NotWant []string `yaml:"notWant"`
				Error   string   `yaml:"error"`
			} `yaml:"steps"`
			Suggestions int `yaml:"suggestions"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(sessionsSuggestYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(sessionsSuggestManifestYAML, "sessions suggest")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "sessions suggest"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newReviewWorld(t, reviewFixture{}, nil)
			dbPath := string(defaults.ResolveDBFilePathWith(w.dir))
			for _, dir := range []string{w.ownedRoot, filepath.Dir(dbPath)} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			db, err := openPreparedStore(t, dbPath, mustGenerationStoreOptions(t, w.ownedRoot)...)
			if err != nil {
				t.Fatal(err)
			}
			image := ""
			var entries []schema.SessionEntry
			for _, m := range fixture.Session {
				text := testutil.FillImages(m.Text)
				if _, images := sessionreview.TakeImages(text); len(images) > 0 {
					image = redactchoice.ImageID(images[0].Digest).String()
				}
				entries = append(entries, schema.SessionEntry{Role: m.Role, EntryType: schema.EntryTypeText, ContentPreview: &text})
			}
			entry := makeCmdStoreEntry(t, suggestSessionID, "github.com-acme-tools", "", "main", 1700000000000, "/synthetic/repo")
			storetest.SaveSessionCopy(t, db, *entry.Metadata, "made-up-copy", entries)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			for i, step := range tc.Steps {
				out, err := w.suggest(t, strings.ReplaceAll(step.Stdin, "{{image}}", image), step.Args)
				if step.Error != "" {
					if err == nil || !strings.Contains(err.Error(), step.Error) {
						t.Fatalf("step %d ends with %v, want %q", i, err, step.Error)
					}
					continue
				}
				if err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				for _, want := range step.Want {
					if !strings.Contains(out, want) {
						t.Errorf("step %d does not print %q:\n%s", i, want, out)
					}
				}
				for _, text := range step.NotWant {
					if strings.Contains(out, testutil.FillImages(text)) {
						t.Errorf("step %d prints %q", i, text)
					}
				}
			}
			db, err = store.Open(dbPath, mustGenerationStoreOptions(t, w.ownedRoot)...)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			got, err := db.RedactionSuggestions(t.Context(), suggestSessionID, "made-up-copy")
			if err != nil || len(got) != tc.Suggestions {
				t.Errorf("%d suggestions are saved, %v; want %d", len(got), err, tc.Suggestions)
			}
			choices, err := db.RedactionChoices(t.Context(), suggestSessionID, "made-up-copy")
			if err != nil || len(choices) != 0 {
				t.Errorf("an agent made %d choices, %v", len(choices), err)
			}
		})
	}
}

func (w reviewWorld) suggest(t *testing.T, stdin string, args []string) (string, error) {
	t.Helper()
	root := newTestRoot()
	sessions := &cobra.Command{Use: "sessions"}
	sessions.AddCommand(buildSessionsSuggestCommand())
	root.AddCommand(sessions)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"--data-dir", w.dir, "--config-dir", w.dir, "--state-dir", w.dir, "--config", w.cfgPath, "sessions", "suggest", "--session", suggestSessionID}, args...))
	err := root.Execute()
	return out.String(), err
}
