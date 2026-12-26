package push_test

import (
	"bytes"
	_ "embed"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/chosen_sessions.yaml
var chosenSessionsYAML []byte

// TestPipelineSendsOnlyTheChosenSessions runs a push after a choice, no choice,
// and a choice of nothing. A push that sends nothing says why.
func TestPipelineSendsOnlyTheChosenSessions(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string   `yaml:"name"`
			Chosen   []string `yaml:"chosen"`
			WantSent []string `yaml:"wantSent"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(chosenSessionsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{"a": "0a0a0a0a-0000-4000-8000-00000000000a", "b": "0b0b0b0b-0000-4000-8000-00000000000b"}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			fs := testutil.NewMemFS()
			var ready []ingest.PushSessionRow
			for _, name := range []string{"a", "b"} {
				session := makeSession(ids[name], testutil.TestHostSlug, string(defaults.HarnessClaudeCode), nil)
				seedMemFSForRow(t, fs, session)
				ready = append(ready, session)
			}
			var chosen []string
			if c.Chosen != nil {
				chosen = make([]string, 0, len(c.Chosen))
			}
			for _, name := range c.Chosen {
				chosen = append(chosen, ids[name])
			}
			store := &testutil.StubPushStore{Sessions: ready, AllSessions: ready}
			var stderr bytes.Buffer
			result, err := newTestPipeline(store, &testutil.StubPublisher{}, fs, baseTestConfig(),
				push.PipelineConfig{FilterSessionIDs: chosen}, &stderr).Run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			sent := []string{}
			for _, name := range []string{"a", "b"} {
				if slices.Contains(store.SavedPublicationIDs, ingest.SessionID(ids[name])) {
					sent = append(sent, name)
				}
			}
			if !slices.Equal(sent, c.WantSent) || result.New != len(c.WantSent) {
				t.Errorf("sent %v (%d new), want %v", sent, result.New, c.WantSent)
			}
			if len(c.WantSent) == 0 && result.EmptyReason == "" {
				t.Error("a push that sent nothing does not say why")
			}
		})
	}
}
