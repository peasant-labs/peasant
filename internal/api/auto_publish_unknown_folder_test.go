package api

import (
	_ "embed"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/auto_publish_unknown_folder.yaml
var autoPublishUnknownFolderYAML []byte

// TestAutoPublishLeavesOutASessionWithNoKnownFolder imports transcripts beside a
// rule and its hook. Only a session whose folder is known is shown as automatic and
// can turn a rule on.
func TestAutoPublishLeavesOutASessionWithNoKnownFolder(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name       string `yaml:"name"`
			ID         string `yaml:"id"`
			CWD        bool   `yaml:"cwd"`
			Automatic  bool   `yaml:"automatic"`
			RuleStatus int    `yaml:"ruleStatus"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(autoPublishUnknownFolderYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	world := newAutoPublishWorld(t, autoPublishWorldOptions{selectAll: true})
	world.save(t, "all", schema.AutoPublishRuleRequest{Kind: schema.AutoPublishRuleFolder, Match: world.recorded, Events: []schema.AutoPublishEvent{schema.AutoPublishPrePush}, Collectives: []schema.VillageUUID{}})
	var installed schema.AutoPublishRepository
	status, body := world.request(t, http.MethodPost, installRoute("all"), schema.AutoPublishInstallRequest{Path: world.recorded})
	decodeContract(t, status, body, &installed)
	startRules(t, world.rulesPath())

	source := filepath.Join(world.recorded, "notes")
	folder := filepath.Join(source, "transcripts")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		cwd := ""
		if c.CWD {
			cwd = world.recorded
		}
		writeClaudeSession(t, filepath.Join(folder, c.ID+".jsonl"), c.ID, cwd, "main")
	}
	runWebIngest(t, world.hs.handler(nil, webIngestConfig(t, source, filepath.Join(world.dir, "managed"), ingestSelectionCase{Mode: "all"}, "", "")), false)

	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var publications schema.LocalPublicationsResponse
			world.decode(t, http.MethodGet, defaults.RoutePublications.String()+"?sessionIds="+c.ID, &publications)
			if len(publications.Publications) != 1 || publications.Publications[0].AutoPublish != c.Automatic {
				t.Errorf("publication = %+v, want automatic %t", publications.Publications, c.Automatic)
			}
			if row := publications.Publications[0]; row.FolderUnknown == c.CWD || row.AutoPublishSince != nil {
				t.Errorf("publication = %+v, want an unknown folder: %t, and no start", row, !c.CWD)
			}
			var home schema.LocalSyncSessionPage
			world.decode(t, http.MethodGet, defaults.RouteSyncSessions.String()+"?view=home&publication=auto", &home)
			listed := slices.ContainsFunc(home.Items, func(row schema.LocalSyncSessionRow) bool { return row.Sync.ID == c.ID })
			if listed != c.Automatic {
				t.Errorf("home's automatic view lists it = %t, want %t", listed, c.Automatic)
			}
			id := schema.SessionID(c.ID)
			status, body := world.request(t, http.MethodPut, ruleRoute("one"), schema.AutoPublishRuleRequest{SessionID: &id, Events: []schema.AutoPublishEvent{schema.AutoPublishPrePush}, Collectives: []schema.VillageUUID{}})
			if status != c.RuleStatus {
				t.Errorf("turning it on from the session = %d, want %d: %s", status, c.RuleStatus, body)
			}
		})
	}
}
