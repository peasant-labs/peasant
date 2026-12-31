package push_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/republish_deleted.yaml
var republishDeletedYAML []byte

type republishDeletedCase struct {
	Name           string `yaml:"name"`
	SetVisibility  string `yaml:"setVisibility"`
	SetLicense     string `yaml:"setLicense"`
	WantStatus     string `yaml:"wantStatus"`
	WantLicense    string `yaml:"wantLicense"`
	WantVisibility string `yaml:"wantVisibility"`
}

// TestPipeline_RepublishesADeletedTranscriptWithThisRunsChoices publishes a
// session publicly with a license, deletes its transcript, and names the
// session again.
func TestPipeline_RepublishesADeletedTranscriptWithThisRunsChoices(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string               `yaml:"requiredNames"`
		Cases         []republishDeletedCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(republishDeletedYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			fs := testutil.NewMemFS()
			id := testutil.TestSessionUUID
			seedMemFS(t, fs, testutil.TestHostSlug, id, defaults.HarnessClaudeCode)
			db := &testutil.StubPushStore{Sessions: []ingest.PushSessionRow{makeSession(id, testutil.TestHostSlug, defaults.HarnessClaudeCode.String(), nil)}}
			cfg := baseTestConfig()
			cfg.Push.Visibility, cfg.Push.License = config.VisibilityPublic, config.License(schema.LicenseCCBY)
			site := &testutil.StubPublisher{StatusCode: 201}
			run := func(runCfg push.PipelineConfig) push.SessionPushResult {
				var stderr bytes.Buffer
				result, err := newTestPipeline(db, site, fs, cfg, runCfg, &stderr).Run(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return result.Sessions[0]
			}
			if first := run(push.PipelineConfig{}); first.Status != push.PushStatusNew || first.Republished {
				t.Fatalf("first publish = %+v", first)
			}
			if len(site.OwnerUpdates) != 1 {
				t.Fatalf("control: the first publish follows the configuration and opens public; owner updates = %+v", site.OwnerUpdates)
			}
			site.DeletedTranscripts = map[schema.TranscriptID]bool{}
			for _, record := range db.Publications {
				site.DeletedTranscripts[record.Receipt.TranscriptID] = true
			}
			again := run(push.PipelineConfig{
				FilterSessionIDs: []string{id}, NamedSessionIDs: []string{id},
				Visibility: schema.Visibility(tc.SetVisibility), ChangeVisibility: tc.SetVisibility != "",
				License: schema.License(tc.SetLicense), ChangeLicense: tc.SetLicense != "",
			})
			if again.Status.String() != tc.WantStatus || !again.Republished {
				t.Fatalf("named again = %+v, want status %s", again, tc.WantStatus)
			}
			calls := site.AuthoritativeCalls
			raw, err := json.Marshal(calls[len(calls)-1])
			if err != nil {
				t.Fatal(err)
			}
			for _, license := range schema.AllLicenses {
				if got := bytes.Contains(raw, []byte(`"`+string(license)+`"`)); got != (string(license) == tc.WantLicense) {
					t.Errorf("request carries license %s: %v, want license %q", license, got, tc.WantLicense)
				}
			}
			visibility := string(schema.VisibilityPrivate)
			if updates := site.OwnerUpdates[1:]; len(updates) > 0 {
				visibility = string(*updates[len(updates)-1].Visibility)
			}
			if visibility != tc.WantVisibility {
				t.Errorf("published as %s, want %s", visibility, tc.WantVisibility)
			}
		})
	}
}
