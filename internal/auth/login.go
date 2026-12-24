package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/peasant-labs/peasant/internal/browser"
	"github.com/peasant-labs/peasant/internal/defaults"
)

// Login performs the full OAuth browser login flow.
// It starts a local callback server, opens the browser to the village's
// CLI login endpoint, and waits for the OAuth redirect with credentials.
// When forceReauth is true, the village is asked to force GitHub account
// selection (useful when switching accounts).
func Login(ctx context.Context, villageURL string, forceReauth bool) (*Credentials, error) {
	return LoginWith(ctx, LoginOptions{VillageURL: villageURL, ForceReauth: forceReauth})
}

// LoginOptions is one browser login.
type LoginOptions struct {
	VillageURL string
	// ForceReauth skips the check for a login that is already saved.
	ForceReauth bool
	// ConfigHome and StateHome override the XDG roots the login is saved under
	// and its error log is written under. Empty means the resolved defaults.
	// The check for a saved login and the save read the same ConfigHome, so a
	// login never collides with another profile.
	ConfigHome string
	StateHome  string
	// OnURL receives the address of this login before the browser opens and
	// before the wait for its answer. The address works on this computer only:
	// the answer comes back to a port here. A caller that sets it shows the
	// address itself, so nothing is written to stderr.
	OnURL func(string)
	// OnReady is called once this login can be answered: peasant online was
	// reached and the local port is open. A login that fails before it never
	// opened a browser, so a caller that must answer now can wait for whichever
	// comes first, this call or the error.
	OnReady func()
}

// LoginWith logs in through the browser. A login that did not finish returns a
// *LoginError and leaves a log file; one the caller cancelled leaves none.
func LoginWith(ctx context.Context, opts LoginOptions) (*Credentials, error) {
	return loginFromWith(ctx, opts, browserLoginRun{open: browser.Open, wait: defaults.LoginTimeout}.login, time.Now)
}

type browserLoginFunc func(context.Context, *loginAttempt, LoginOptions) (*Credentials, error)

func loginFromWith(ctx context.Context, opts LoginOptions, login browserLoginFunc, now func() time.Time) (*Credentials, error) {
	if login == nil {
		return nil, fmt.Errorf("perform browser login: callback boundary is nil")
	}
	if now == nil {
		return nil, fmt.Errorf("perform browser login: clock boundary is nil")
	}
	attempt := &loginAttempt{villageURL: opts.VillageURL, started: now()}
	// fail records why the login did not finish. The log is a help, so a log
	// that cannot be written never hides the login's own error.
	fail := func(failure *LoginError) error {
		if path, err := writeLoginLog(opts.StateHome, attempt, failure, now()); err == nil {
			failure.LogPath = path
		}
		return failure
	}
	if !opts.ForceReauth {
		existing, err := LoadCredentialsFrom(opts.ConfigHome)
		if err != nil {
			return nil, fail(loginFailure(LoginFailureStore, fmt.Errorf("check existing credentials: %w", err)))
		}
		if existing != nil && existing.IsValid() {
			return nil, fmt.Errorf("already logged in as %s (use 'peasant village logout' first)", existing.Username)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("login cancelled: %w", err)
	}
	credentials, err := login(ctx, attempt, opts)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		failure, ok := AsLoginError(err)
		if !ok {
			failure = loginFailure(LoginFailureInternal, err)
		}
		return nil, fail(failure)
	}
	if credentials == nil {
		return nil, fail(loginFailure(LoginFailureInternal, errors.New("the callback returned no credentials; no local credential file was changed")))
	}
	attempt.hide(credentials.APIKey, credentials.KeyID)
	credentials.VillageURL = opts.VillageURL
	credentials.LinkedAt = now()
	if err := SaveCredentialsFrom(credentials, opts.ConfigHome); err != nil {
		return nil, fail(loginFailure(LoginFailureStore, fmt.Errorf("save credentials: %w", err)))
	}
	return credentials, nil
}

// browserLoginRun is the browser and the wait of a login.
type browserLoginRun struct {
	open func(string) error
	wait time.Duration
}

// login performs the browser/callback exchange and returns the received
// credentials without choosing a local store. loginFromWith exclusively owns
// the path-aware pre-check and save on either side of this network boundary.
func (r browserLoginRun) login(ctx context.Context, attempt *loginAttempt, opts LoginOptions) (*Credentials, error) {
	// Nothing can come back from a server that is down: the browser would show
	// its own error page, and the wait below would run to its end. So the server
	// is asked first, and no browser opens for a login that cannot finish.
	if err := checkOnline(ctx, attempt.villageURL); err != nil {
		return nil, err
	}

	state, err := generateRandomState()
	if err != nil {
		return nil, loginFailure(LoginFailureInternal, fmt.Errorf("generate state: %w", err))
	}
	attempt.hide(state)

	listener, err := startListener()
	if err != nil {
		return nil, loginFailure(LoginFailureListen, err)
	}
	attempt.port = listener.Addr().(*net.TCPAddr).Port

	resultCh := make(chan LoginResult, 1)
	srv := newCallbackServer(listener, state, attempt.villageURL, resultCh)
	defer srv.shutdown()

	go func() {
		_ = srv.serve()
	}()

	loginURL := fmt.Sprintf("%s/api/v1/auth/cli/login?port=%d&state=%s", attempt.villageURL, attempt.port, state)
	if opts.OnReady != nil {
		opts.OnReady()
	}
	// Report the URL to the caller BEFORE opening the browser or blocking on the
	// callback below, so a caller that cannot rely on stderr (e.g. a TUI
	// alt-screen) can still surface it up front.
	if opts.OnURL != nil {
		opts.OnURL(loginURL)
	}
	// Opening the browser is best-effort, but a failure MUST be surfaced — the
	// login blocks on the OAuth callback, so the user has to know to open the
	// URL themselves if no browser appeared. A caller that took the URL already
	// shows it, and may own the whole screen.
	if attempt.browserErr = r.open(loginURL); attempt.browserErr != nil && opts.OnURL == nil {
		fmt.Fprintf(os.Stderr, "Warning: could not open browser automatically: %v\n", attempt.browserErr)
		fmt.Fprintf(os.Stderr, "Open this URL to continue login: %s\n", loginURL)
	}

	timeout := time.NewTimer(r.wait)
	defer timeout.Stop()
	select {
	case result := <-resultCh:
		attempt.hide(srv.receivedCode())
		return result.Credentials, result.Err

	case <-timeout.C:
		if others := srv.strangerAnswers(); others > 0 {
			return nil, loginFailure(LoginFailureState, fmt.Errorf("answers that were not for this login: %d", others))
		}
		return nil, loginFailure(LoginFailureTimedOut, fmt.Errorf("no answer reached port %d within %s", attempt.port, r.wait))

	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, loginFailure(LoginFailureTimedOut, ctx.Err())
		}
		return nil, fmt.Errorf("login cancelled: %w", ctx.Err())
	}
}

func generateRandomState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}
