package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/onboarding"
)

// A harness that could not be read can hold projects nobody saw. They would pass
// for new ones later, so the switch stays off and the file stays as it was.
func TestNewProjectsStayOffWhenAHarnessCouldNotBeRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const written = "version: 1\nselection:\n  mode: selected\n"
	if err := os.WriteFile(path, []byte(written), 0o600); err != nil {
		t.Fatal(err)
	}
	st := newKickstartSessions(kickstartEnv{
		scan: func(context.Context, *config.Config, ingest.KnownSessionIndex, discovery.ScanProgress) (discovery.ProviderInventory, []onboarding.SessionListing, discovery.SubagentRelation) {
			return discovery.ProviderInventory{defaults.HarnessCodex: {State: discovery.DiscoveryFailed, Detail: "permission denied"}}, nil, nil
		},
	})
	handler := newTestSettingsHandler(t, path)
	handler.projects = st.findProjects
	recorder := httptest.NewRecorder()
	body := strings.NewReader(`{"key": "daemon.projectMode", "value": "opt-out"}`)
	handler.handleUpdateSetting(recorder, httptest.NewRequest(http.MethodPatch, defaults.RouteSettings.String(), body))
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), "permission denied") {
		t.Errorf("status = %d, body = %s; want the reason nothing was turned on", recorder.Code, recorder.Body)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != written {
		t.Errorf("the file changed: %v\n%s", err, after)
	}
}
