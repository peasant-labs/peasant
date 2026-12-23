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

	// The first callback decides the login. A later one, such as a reloaded
	// tab, still gets its page, and never waits for a reader that has gone.
	once sync.Once
	mu   sync.Mutex
	code string
}

// deliver reports the first outcome and drops the rest.
func (s *callbackServer) deliver(result LoginResult) {
	s.once.Do(func() { s.resultCh <- result })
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
func (s *callbackServer) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fail := func(status int, heading, detail string, failure *LoginError) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write(renderErrorPage(heading, detail))
		s.deliver(LoginResult{Err: failure})
	}

	if q.Get("state") != s.state {
		fail(http.StatusBadRequest, "the login could not be verified", "the login state that came back does not match the one this computer sent.",
			loginFailure(LoginFailureState, errors.New("the state that came back is not the one this login sent")))
		return
	}

	// peasant online names a login it could not finish with the OAuth error
	// parameter, so this computer stops waiting at once.
	switch reason := q.Get("error"); reason {
	case "":
	case oauthErrorAccessDenied:
		fail(http.StatusOK, "the login was refused", "github was told not to share your account with peasant online.",
			loginFailure(LoginFailureDenied, nil))
		return
	default:
		fail(http.StatusBadGateway, "the login could not finish", "peasant online could not finish the login.",
			loginFailure(LoginFailureProvider, nil))
		return
	}

	code := q.Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "the login came back incomplete", "peasant online sent this computer no login code.",
			loginFailure(LoginFailureNoCode, errors.New("the answer has no code parameter")))
		return
	}
	s.mu.Lock()
	s.code = code
	s.mu.Unlock()

	creds, failure := exchangeCode(s.villageURL, code, s.state)
	if failure != nil {
		fail(http.StatusBadGateway, "the login could not finish", "peasant online did not accept the login code from this computer.", failure)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(renderSuccessPage(creds.Username, s.villageURL))
	s.deliver(LoginResult{Credentials: creds})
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

// exchangeCode posts {code, state} to the village exchange endpoint and
// returns Credentials on success.
func exchangeCode(villageURL, code, state string) (*Credentials, *LoginError) {
	reqBody, err := json.Marshal(exchangeCodeRequest{Code: code, State: state})
	if err != nil {
		return nil, loginFailure(LoginFailureInternal, fmt.Errorf("marshal exchange request: %w", err))
	}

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

	resp, err := client.Post(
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
