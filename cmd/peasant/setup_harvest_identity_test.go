package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/salt"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/setup_harvest_identity.yaml
var setupHarvestIdentityYAML []byte

type setupHarvestIdentityCase struct {
	Name             string `yaml:"name"`
	EarlierRelease   bool   `yaml:"earlierRelease"`
	InUse            string `yaml:"inUse"`
	HarvestUpdated   int    `yaml:"harvestUpdated"`
	HarvestUnchanged int    `yaml:"harvestUnchanged"`
	ProjectIDsChange bool   `yaml:"projectIdsChange"`
	NextPush         string `yaml:"nextPush"`
}

func loadSetupHarvestIdentityFixture(t *testing.T) ([]selectionRunnerSourceSession, []setupHarvestIdentityCase) {
	t.Helper()
	var fixture struct {
		RequiredNames []string                       `yaml:"requiredNames"`
		Sessions      []selectionRunnerSourceSession `yaml:"sessions"`
		Cases         []setupHarvestIdentityCase     `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(setupHarvestIdentityYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	required := []string{"setup-import", "setup-import-of-a-session-in-use", "import-before-one-project-id"}
	seen := map[string]bool{}
	for _, row := range fixture.Cases {
		seen[row.Name] = true
	}
	if !slices.Equal(required, fixture.RequiredNames) {
		t.Fatalf("required names = %v, want %v", fixture.RequiredNames, required)
	}
	if err := testutil.RequireFixtureNames("setup and harvest identity", "case", required, seen); err != nil {
		t.Fatal(err)
	}
	return fixture.Sessions, fixture.Cases
}

// TestSetupAndHarvestGiveAProjectOneID runs setup's import, publishes one
// session, and then runs the harvest command, all on the production paths and
// one store. Only the online service is a fake.
//
// Serial: setup's runner replaces slog.Default while it runs.
func TestSetupAndHarvestGiveAProjectOneID(t *testing.T) {
	sessions, cases := loadSetupHarvestIdentityFixture(t)
	for _, row := range cases {
		t.Run(row.Name, func(t *testing.T) {
			root := t.TempDir()
			output, source := filepath.Join(root, "output"), filepath.Join(root, "source")
			writeSelectionRunnerSources(t, source, sessions)
			cfg := config.BaseConfig()
			cfg.Output.BasePath = output
			cfg.Selection.Mode = config.SelectionModeAll
			cfg.Push.Method = "all"
			cfg.Sources = config.SourcesConfig{ClaudeCode: config.SourceProviderConfig{Enabled: true, Paths: []string{source}}}
			configPath := filepath.Join(root, "setup.yaml")
			if err := config.SaveAtomic(configPath, cfg); err != nil {
				t.Fatal(err)
			}
			open := func() *store.Store {
				t.Helper()
				db, err := openPreparedStore(t, defaults.ResolveDBFilePathWith(root).String(), mustGenerationStoreOptions(t, output)...)
				if err != nil {
					t.Fatal(err)
				}
				return db
			}
			village := newAudienceVillage(t)
			writeTestCredentialsFor(t, root, village.server.URL)
			owner := testutil.VillageFixtureAccountID.String()
			published := sessions[0].SessionID

			for _, session := range sessions {
				if session.SessionID == row.InUse {
					now := time.Now()
					if err := os.Chtimes(filepath.Join(source, session.ProjectDir, session.SessionID+".jsonl"), now, now); err != nil {
						t.Fatal(err)
					}
				}
			}
			// setup runs setup's import and checks what it tells the person.
			setup := func(isNew, updated, unchanged int) {
				t.Helper()
				cmd := &cobra.Command{Use: "kickstart"}
				cmd.Flags().String("data-dir", root, "")
				cmd.Flags().String("config-dir", root, "")
				run, _ := kickstartLocalIngest(cmd, configPath, selectionRunnerListings(sessions))
				result, err := run(t.Context())
				if err != nil || result == nil || result.New != isNew || result.Updated != updated || result.Unchanged != unchanged {
					t.Fatalf("setup import = %+v, %v; want %d new, %d updated, %d unchanged", result, err, isNew, updated, unchanged)
				}
				perHarness := 0
				for _, counts := range result.ProviderCounts {
					perHarness += counts.New + counts.Updated
				}
				if perHarness != isNew+updated {
					t.Fatalf("setup import counts %d sessions per harness, want %d", perHarness, isNew+updated)
				}
			}

			if row.EarlierRelease {
				db := open()
				importWithoutInstallationSalt(t, db, source, output, len(sessions))
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				setup(len(sessions), 0, 0)
			}
			before := storedProjectIDs(t, open)
			if before[published] != before[sessions[1].SessionID] || before[published] == before[sessions[2].SessionID] {
				t.Fatalf("the import did not group the sessions into two projects: %v", before)
			}

			publish := func(flags ...string) string {
				t.Helper()
				return pushOneSession(t, root, configPath, published, flags...)
			}
			if got := publish(); got != push.PushStatusNew.String() {
				t.Fatalf("first push = %q, want %q", got, push.PushStatusNew.String())
			}
			first := publicationOf(t, open, village.server.URL, owner, published)

			text, err := executeHarvestCmd(t, root, []string{"--config", configPath, "--verbose"})
			if err != nil {
				t.Fatalf("harvest: %v\n%s", err, text)
			}
			for label, count := range map[string]int{"new": 0, "updated": row.HarvestUpdated, "unchanged": row.HarvestUnchanged} {
				if !harvestSummaryHasCount(text, count, label) {
					t.Errorf("harvest summary lacks %d %s:\n%s", count, label, text)
				}
			}
			after := storedProjectIDs(t, open)
			if changed := !reflect.DeepEqual(before, after); changed != row.ProjectIDsChange {
				t.Fatalf("project ids changed = %t, want %t\nbefore %v\nafter  %v", changed, row.ProjectIDsChange, before, after)
			}

			// The session is still the one the account published.
			if got := publicationOf(t, open, village.server.URL, owner, published); !reflect.DeepEqual(got, first) {
				t.Fatalf("the harvest changed the publication:\n got %+v\nwant %+v", got, first)
			}
			local := localPublicationOf(t, open, root, published)
			if local.State != schema.LocalPublicationPublished || local.TranscriptID == nil || *local.TranscriptID != first.Receipt.TranscriptID {
				t.Fatalf("peasant web reports %+v, want the published transcript %s", local, first.Receipt.TranscriptID)
			}
			// The forecast and the push agree, and the push keeps the transcript.
			if got := publish("--dry-run"); got != row.NextPush {
				t.Fatalf("push forecast = %q, want %q", got, row.NextPush)
			}
			if got := publish(); got != row.NextPush {
				t.Fatalf("push after the harvest = %q, want %q", got, row.NextPush)
			}
			last := publicationOf(t, open, village.server.URL, owner, published)
			if last.Receipt.TranscriptID != first.Receipt.TranscriptID || last.ProjectHash.String() != after[published] {
				t.Fatalf("publication after the push = %+v, want transcript %s in project %s", last, first.Receipt.TranscriptID, after[published])
			}
			// Once the online copy has the project's id, nothing is left to send.
			if got := publish(); got != push.PushStatusSkipped.String() {
				t.Fatalf("push with nothing changed = %q, want %q", got, push.PushStatusSkipped.String())
			}
			// Setup run again finds every session there.
			setup(0, 0, len(sessions))
		})
	}
}

// importWithoutInstallationSalt stores the sources the way setup did in
// v0.35.0 and earlier: the import pipeline without the store's salt.
func importWithoutInstallationSalt(t *testing.T, db *store.Store, source, output string, want int) {
	t.Helper()
	fs := &ingest.OSFileSystem{}
	pipeline, err := ingest.NewPipeline(fs, &ingest.ExecGitResolver{}, ingest.DefaultAdapterRegistry, ingest.PipelineConfig{
		Sources:   map[defaults.Harness]ingest.SourceConfig{defaults.HarnessClaudeCode: {Enabled: true, Paths: []ingest.ResolvedPath{ingest.ResolvedPath(source)}}},
		OutputDir: ingest.ResolvedPath(output),
		Validator: db,
	},
		ingest.WithStore(db),
		ingest.WithMetricsStore(db),
		ingest.WithSalt(salt.Salt{}),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
		ingest.WithAnalyzer(metrics.NewEngineWithModels(db, db)),
		ingest.WithClassifier(metrics.NewClassifierAnnotator(db, db)),
		ingest.WithLogger(db),
		ingest.WithIndexLogger(db),
		ingest.WithGitDiffAnalyzer(ingest.NewExecGitDiffAnalyzer()),
	)
	if err != nil {
		t.Fatal(err)
	}
	result, err := pipeline.Run(t.Context())
	if err != nil || result.Summary.New != want {
		t.Fatalf("earlier import = %+v, %v; want %d new", result, err, want)
	}
}

func storedProjectIDs(t *testing.T, open func() *store.Store) map[string]string {
	t.Helper()
	db := open()
	defer db.Close()
	rows, err := db.AllPushableSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, row := range rows {
		ids[row.SessionID] = row.ProjectHash
	}
	return ids
}

func publicationOf(t *testing.T, open func() *store.Store, origin, owner, sessionID string) store.PublicationRecord {
	t.Helper()
	db := open()
	defer db.Close()
	records, err := db.SessionPublications(t.Context(), origin, owner, []string{sessionID})
	if err != nil {
		t.Fatal(err)
	}
	record, ok := records[sessionID]
	if !ok {
		t.Fatalf("session %s has no publication", sessionID)
	}
	return record
}

// pushOneSession runs `peasant push` for one session and returns the status the
// command reports for it.
func pushOneSession(t *testing.T, root, configPath, sessionID string, flags ...string) string {
	t.Helper()
	stdout, stderr, err := executePushCmdSeparate(t, root, append([]string{"--non-interactive", "--json", "--session", sessionID, "--config=" + configPath}, flags...))
	if err != nil {
		t.Fatalf("push %v: %v\n%s\n%s", flags, err, stdout, stderr)
	}
	var result struct {
		Sessions []jsonPushSession `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("push %v printed no JSON document: %v\n%s", flags, err, stdout)
	}
	if len(result.Sessions) != 1 || result.Sessions[0].SessionID != sessionID || result.Sessions[0].Error != "" {
		t.Fatalf("push %v = %+v, want only session %s", flags, result.Sessions, sessionID)
	}
	return result.Sessions[0].Status
}

// localPublicationOf asks the server behind `peasant web` for the session's
// publication state.
func localPublicationOf(t *testing.T, open func() *store.Store, root, sessionID string) schema.LocalPublication {
	t.Helper()
	db := open()
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	server := api.NewServer(api.ServerConfig{Port: 0, Store: db, Config: config.BaseConfig(), Provider: api.NewStoreDataProvider(db, sessionvisibility.Browsing()), ConfigHome: root, DataHome: root, StateHome: root})
	if err := server.Listen(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	response, err := http.Get("http://" + server.Addr().String() + defaults.RoutePublications.String() + "?sessionIds=" + sessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body schema.LocalPublicationsResponse
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusOK || len(body.Publications) != 1 {
		t.Fatalf("publications read: status %d, %+v, %v", response.StatusCode, body, err)
	}
	return body.Publications[0]
}
