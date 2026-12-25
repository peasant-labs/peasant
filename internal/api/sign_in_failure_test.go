package api

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/sign_in_failure.yaml
var signInFailureYAML []byte

// The words of the fixture that are no cause of the login log.
const (
	stepSignedIn = "signed-in"
	stepNoCause  = "no-cause"
	stepNoReason = "no-reason"
)

const (
	// credentialsHeld is how long a hold step keeps the credentials lock.
	credentialsHeld = 10 * time.Millisecond
	// loginEnds outlasts the longest wait for that lock, on the test's own clock.
	loginEnds = time.Minute
)

type signInFailureStep struct {
	Start  string `yaml:"start"`
	End    string `yaml:"end"`
	With   string `yaml:"with"`
	Before string `yaml:"before"`
	Read   string `yaml:"read"`
	Hold   bool   `yaml:"hold"`
}

// TestSignInFailureIsReportedToTheWaitingPage drives the two mounted handlers
// with logins that end the way the fixture says. Only the browser is replaced.
func TestSignInFailureIsReportedToTheWaitingPage(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames   []string            `yaml:"requiredNames"`
		NeverAfterStart []auth.LoginFailure `yaml:"neverAfterStart"`
		Cases           []struct {
			Name  string              `yaml:"name"`
			Steps []signInFailureStep `yaml:"steps"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(signInFailureYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	covered := slices.Clone(fixture.NeverAfterStart)
	for _, tc := range fixture.Cases {
		for _, step := range tc.Steps {
			covered = append(covered, auth.LoginFailure(step.With))
		}
	}
	for _, cause := range auth.AllLoginFailures {
		if !slices.Contains(covered, cause) {
			t.Errorf("no case ends a login with %q", cause)
		}
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			hs := newTestXDGHomes(t)
			synctest.Test(t, func(t *testing.T) {
				logins := &endedLogins{t: t, hs: hs, running: map[string]chan string{}}
				logins.handler = hs.handler(nil, config.BaseConfig())
				for _, step := range tc.Steps {
					logins.run(step)
				}
				for _, end := range logins.running {
					close(end)
				}
			})
		})
	}
}

// endedLogins runs logins that wait until a step ends them.
type endedLogins struct {
	t       *testing.T
	hs      testXDGHomes
	handler *syncHandler
	running map[string]chan string
}

func (l *endedLogins) run(step signInFailureStep) {
	l.t.Helper()
	switch {
	case step.Start != "":
		end := make(chan string, 1)
		l.running[step.Start] = end
		l.handler.login = func(_ context.Context, opts auth.LoginOptions) (*auth.Credentials, error) {
			opts.OnReady()
			return l.ended(<-end)
		}
		if answer := l.ask(l.handler.handleSyncLogin, http.MethodPost, defaults.RouteSyncLogin); answer.Code != http.StatusOK {
			l.t.Fatalf("a login that started answers %d: %s", answer.Code, answer.Body)
		}
	case step.End != "":
		l.running[step.End] <- step.With
		// A login that finds the credentials locked retries on a timer. Wait alone
		// returns at that timer, before the login has ended, so let the time pass.
		time.Sleep(loginEnds)
		synctest.Wait()
	case step.Hold:
		saved, err := auth.CaptureCredentials(l.t.Context(), l.hs.Config)
		if err != nil {
			l.t.Fatal(err)
		}
		go func() {
			if err := saved.WithCurrent(context.Background(), func() error { time.Sleep(credentialsHeld); return nil }); err != nil {
				l.t.Errorf("hold the credentials lock: %v", err)
			}
		}()
		synctest.Wait()
	case step.Before != "":
		l.handler.login = func(context.Context, auth.LoginOptions) (*auth.Credentials, error) {
			return l.ended(step.Before)
		}
		if answer := l.ask(l.handler.handleSyncLogin, http.MethodPost, defaults.RouteSyncLogin); answer.Code < http.StatusInternalServerError {
			l.t.Fatalf("a login that could not start answers %d: %s", answer.Code, answer.Body)
		}
	default:
		answer := l.ask(l.handler.handleSyncAuth, http.MethodGet, defaults.RouteSyncAuth)
		var got schema.SyncAuthResponse
		decodeContract(l.t, answer.Code, answer.Body.Bytes(), &got)
		if err := got.Validate(); err != nil {
			l.t.Fatal(err)
		}
		want := schema.SyncAuthResponse{LoginFailure: schema.SyncLoginFailure(step.Read)}
		switch step.Read {
		case stepNoReason:
			want.LoginFailure = ""
		case stepSignedIn:
			want = schema.SyncAuthResponse{Authenticated: true, Username: "wren", VillageURL: "https://online.example", VillageConfigured: true}
		}
		if got != want {
			l.t.Errorf("auth = %+v, want %+v", got, want)
		}
	}
}

func (l *endedLogins) ask(handle http.HandlerFunc, method string, route defaults.Route) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	handle(answer, httptest.NewRequest(method, route.String(), nil))
	return answer
}

// ended is what a login returns when it ends with a cause of the fixture.
func (l *endedLogins) ended(with string) (*auth.Credentials, error) {
	switch with {
	case stepSignedIn:
		creds := &auth.Credentials{APIKey: "key", KeyID: "id", UserID: "user", Username: "wren", VillageURL: "https://online.example"}
		return creds, auth.SaveCredentialsFrom(creds, l.hs.Config)
	case stepNoCause, "":
		return nil, errors.New("an error with no cause")
	}
	return nil, &auth.LoginError{Failure: auth.LoginFailure(with)}
}
