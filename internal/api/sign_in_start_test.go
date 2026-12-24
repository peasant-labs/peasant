package api

import (
	_ "embed"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/sign_in_start.yaml
var signInStartYAML []byte

type signInStartCase struct {
	Name   string `yaml:"name"`
	Health int    `yaml:"health"`
	Want   struct {
		Status int    `yaml:"status"`
		Code   string `yaml:"code"`
		Text   string `yaml:"text"`
	} `yaml:"want"`
}

// TestSignInThatCannotStartIsNotPending asks the route for a sign-in while
// peasant online is down or broken: the answer is the reason, and no browser
// opens.
func TestSignInThatCannotStartIsNotPending(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string          `yaml:"requiredNames"`
		Cases         []signInStartCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(signInStartYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			var other atomic.Value
			online := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/health" {
					other.Store(r.URL.Path)
				}
				if tc.Health == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.Health)
			}))
			defer online.Close()
			hs := newTestXDGHomes(t)
			cfg := config.BaseConfig()
			cfg.Village.URL = online.URL
			handler := &syncHandler{config: newLiveConfig(cfg), configHome: hs.Config, stateHome: hs.State}

			answer := httptest.NewRecorder()
			handler.handleSyncLogin(answer, httptest.NewRequest(http.MethodPost, defaults.RouteSyncLogin.String(), nil))
			refusal := decodeRefusal(t, answer.Code, answer.Body.Bytes(), tc.Want.Status, tc.Want.Code)
			if want := tc.Want.Text + " details are in " + hs.State; !strings.HasPrefix(refusal.Error, want) {
				t.Errorf("refusal = %q, want it to start with %q", refusal.Error, want)
			}
			if path := other.Load(); path != nil {
				t.Errorf("peasant online was asked for %v; a sign-in that cannot start only asks if it is up", path)
			}
		})
	}
}
