package auth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/htmlpage"
)

// LoginResult holds the outcome of a login callback. Err is nil or a
// *LoginError.
type LoginResult struct {
	Credentials *Credentials
	Err         error
}

// callbackServer is a local HTTP server that receives the OAuth callback.
type callbackServer struct {
	httpSrv    *http.Server
	listener   net.Listener
	state      string
	villageURL string
	resultCh   chan<- LoginResult

	// turn is held while a callback with this login's state is answered. The
	// first one decides the login. A later one, such as a reloaded tab, waits
	// for it and gets the same page: the code works once, so asking again would
	// turn a login that worked into a refusal.
	turn    sync.Mutex
	settled *callbackPage

	mu        sync.Mutex
	code      string
	strangers int
}

// callbackPage is what the browser is shown.
type callbackPage struct {
	status int
	body   []byte
}

func (p callbackPage) write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(p.status)
	_, _ = w.Write(p.body)
}

// strangerAnswers counts the callbacks that were not for this login.
func (s *callbackServer) strangerAnswers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.strangers
}

// receivedCode is the login code the browser brought back, for the log to hide.
func (s *callbackServer) receivedCode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code
}

// newCallbackServer creates a callback server that listens for the OAuth redirect.
func newCallbackServer(listener net.Listener, state string, villageURL string, resultCh chan<- LoginResult) *callbackServer {
	s := &callbackServer{
		listener:   listener,
		state:      state,
		villageURL: villageURL,
		resultCh:   resultCh,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", s.handleCallback)

	s.httpSrv = &http.Server{Handler: mux}
	return s
}

// serve starts accepting connections. Blocks until the server is shut down.
func (s *callbackServer) serve() error {
	err := s.httpSrv.Serve(s.listener)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// callbackShutdownGrace is how long a finished login waits for the browser to
// receive its page. A browser also opens spare connections it sends nothing on,
// and an unbounded shutdown would wait for those.
const callbackShutdownGrace = time.Second

// shutdown lets the page in flight finish, then closes every connection.
func (s *callbackServer) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), callbackShutdownGrace)
	defer cancel()
	if err := s.httpSrv.Shutdown(ctx); err != nil {
		_ = s.httpSrv.Close()
	}
}

// handleCallback receives the OAuth redirect from the village with code+state,
// then calls the exchange endpoint to obtain credentials.
//
// Any page in the browser can request this address, and so can a tab left over
// from an earlier login. A callback without this login's state gets a page and
// decides nothing.
func (s *callbackServer) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("state") != s.state {
		s.mu.Lock()
		s.strangers++
		s.mu.Unlock()
		callbackPage{http.StatusBadRequest, renderErrorPage("the login could not be verified",
			"the login state that came back does not match the one this computer sent.")}.write(w)
		return
	}

	s.turn.Lock()
	defer s.turn.Unlock()
	if s.settled != nil {
		s.settled.write(w)
		return
	}
	page, result := s.answer(q)
	s.settled = &page
	page.write(w)
	s.resultCh <- result
}

// answer turns this login's callback into the page to show and the outcome.
func (s *callbackServer) answer(q url.Values) (callbackPage, LoginResult) {
	fail := func(status int, heading, detail string, failure *LoginError) (callbackPage, LoginResult) {
		return callbackPage{status, renderErrorPage(heading, detail)}, LoginResult{Err: failure}
	}

	// peasant online names a login it could not finish with the OAuth error
	// parameter, so this computer stops waiting at once.
	switch reason := q.Get("error"); reason {
	case "":
	case oauthErrorAccessDenied:
		return fail(http.StatusOK, "the login was refused", "github was told not to share your account with peasant online.",
			loginFailure(LoginFailureDenied, nil))
	default:
		return fail(http.StatusBadGateway, "the login could not finish", "peasant online could not finish the login.",
			loginFailure(LoginFailureProvider, nil))
	}

	code := q.Get("code")
	if code == "" {
		return fail(http.StatusBadRequest, "the login came back incomplete", "peasant online sent this computer no login code.",
			loginFailure(LoginFailureNoCode, errors.New("the answer has no code parameter")))
	}
	s.mu.Lock()
	s.code = code
	s.mu.Unlock()

	creds, failure := exchangeCode(s.villageURL, code, s.state)
	if failure != nil {
		return fail(http.StatusBadGateway, "the login could not finish", "peasant online did not accept the login code from this computer.", failure)
	}
	return callbackPage{http.StatusOK, renderSuccessPage(creds.Username, s.villageURL)}, LoginResult{Credentials: creds}
}

// oauthErrorAccessDenied is the OAuth 2.0 error code (RFC 6749, 4.1.2.1) for a
// login the person refused.
const oauthErrorAccessDenied = "access_denied"

// exchangeCodeRequest is the JSON body sent to the village exchange endpoint.
type exchangeCodeRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

// exchangeCodeResponse is the JSON response from the village exchange endpoint.
type exchangeCodeResponse struct {
	APIKey   string `json:"api_key"`
	KeyID    string `json:"key_id"`
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

// onlineHealthPath answers without a login and changes nothing.
const onlineHealthPath = "/health"

// onlineClient is the HTTP client of a login. The check before the browser
// opens and the code exchange share it, so a server the check cannot reach is
// one the exchange could not have reached either.
func onlineClient(villageURL string) *http.Client {
	client := &http.Client{
		Timeout: defaults.LoginHTTPTimeout,
	}

	// For local development, allow insecure TLS if the village is on localhost.
	// This helps with self-signed certificates in dev environments.
	if u, err := url.Parse(villageURL); err == nil {
		if u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" {
			client.Transport = &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			}
		}
	}
	return client
}

// checkOnline reports why peasant online cannot take a login now, or nil. Only
// a server that does not answer, or answers that it is broken, stops the login:
// any other answer comes from a server that is up.
func checkOnline(ctx context.Context, villageURL string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, villageURL+onlineHealthPath, nil)
	if err != nil {
		return loginFailure(LoginFailureUnreachable, fmt.Errorf("build the health request: %w", err))
	}
	resp, err := onlineClient(villageURL).Do(request)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return fmt.Errorf("login cancelled: %w", ctx.Err())
		}
		return loginFailure(LoginFailureUnreachable, fmt.Errorf("ask peasant online if it is up: %w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusInternalServerError {
		return &LoginError{
			Failure: LoginFailureStatus, Status: resp.StatusCode,
			Err: fmt.Errorf("the health check returned status %d", resp.StatusCode),
		}
	}
	return nil
}

// exchangeCode posts {code, state} to the village exchange endpoint and
// returns Credentials on success.
func exchangeCode(villageURL, code, state string) (*Credentials, *LoginError) {
	reqBody, err := json.Marshal(exchangeCodeRequest{Code: code, State: state})
	if err != nil {
		return nil, loginFailure(LoginFailureInternal, fmt.Errorf("marshal exchange request: %w", err))
	}

	resp, err := onlineClient(villageURL).Post(
		villageURL+"/api/v1/auth/cli/exchange",
		"application/json",
		bytes.NewReader(reqBody),
	)
	if err != nil {
		return nil, loginFailure(LoginFailureUnreachable, fmt.Errorf("post to exchange endpoint: %w", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, &LoginError{
			Failure: LoginFailureStatus, Status: resp.StatusCode,
			Err: fmt.Errorf("exchange endpoint returned status %d", resp.StatusCode),
		}
	}

	var exchResp exchangeCodeResponse
	if err := json.NewDecoder(resp.Body).Decode(&exchResp); err != nil {
		return nil, loginFailure(LoginFailureAnswer, fmt.Errorf("decode exchange response: %w", err))
	}

	if exchResp.APIKey == "" || exchResp.KeyID == "" || exchResp.UserID == "" || exchResp.Username == "" {
		return nil, loginFailure(LoginFailureAnswer, errors.New("exchange response missing required fields"))
	}

	return &Credentials{
		APIKey:   exchResp.APIKey,
		KeyID:    exchResp.KeyID,
		UserID:   exchResp.UserID,
		Username: exchResp.Username,
	}, nil
}

// The pages a browser lands on when the login comes back to this terminal.
// They name the hosted app "peasant online" and leave the account handle in
// its own case; html/template escapes it.
const (
	loginPageTitleOK     = "logged in | peasant"
	loginPageTitleFailed = "login failed | peasant"
	loginPageHintOK      = "you can close this tab and go back to peasant."
	loginPageHintFailed  = "close this tab and log in again from peasant."
)

func renderSuccessPage(username, villageURL string) []byte {
	page := htmlpage.Page{
		Title:   loginPageTitleOK,
		Heading: "welcome to peasant",
		Lines:   []htmlpage.Line{{htmlpage.Text("logged in as "), htmlpage.Value(username)}},
		Status:  &htmlpage.Status{Tone: htmlpage.ToneSuccess, Text: "linked to peasant online"},
		Hint:    loginPageHintOK,
	}
	if u, err := url.Parse(villageURL); err == nil {
		h := u.Hostname()
		if h == "localhost" || h == "127.0.0.1" {
			page.Note = "test server · " + u.Host
		}
	}
	return htmlpage.MustRender(page)
}

func renderErrorPage(heading, detail string) []byte {
	return htmlpage.MustRender(htmlpage.Page{
		Title:   loginPageTitleFailed,
		Heading: heading,
		Lines:   []htmlpage.Line{{htmlpage.Text(detail)}},
		Status:  &htmlpage.Status{Tone: htmlpage.ToneDanger, Text: "not logged in"},
		Hint:    loginPageHintFailed,
	})
}

// startListener creates a TCP listener on the loopback interface.
// It tries the preferred port first, then falls back to an ephemeral port.
func startListener() (net.Listener, error) {
	addr := "127.0.0.1:" + strconv.Itoa(defaults.LoginCallbackPort)
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}

	// Fall back to ephemeral port.
	ln, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start listener: %w", err)
	}
	return ln, nil
}
