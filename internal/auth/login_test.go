package auth

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/defaults"
)

const expectedLoginConfigDirRows = 2

type loginCredentialStore string

const (
	loginStoreDefault  loginCredentialStore = "default-only"
	loginStoreOverride loginCredentialStore = "override-only"
)

func (s loginCredentialStore) valid() bool {
	return s == loginStoreDefault || s == loginStoreOverride
}

type loginConfigDirFixture struct {
	Name              string               `yaml:"name"`
	SeededStore       loginCredentialStore `yaml:"seededStore"`
	Username          string               `yaml:"username"`
	WantErrorContains []string             `yaml:"wantErrorContains"`
	WantErrorMissing  []string             `yaml:"wantErrorMissing"`
}

type loginConfigDirDocument struct {
	ExpectedRowCount int                     `yaml:"expectedRowCount"`
	Rows             []loginConfigDirFixture `yaml:"rows"`
}

//go:embed testdata/login_config_dir.yaml
var loginConfigDirData []byte

func loadLoginConfigDirDocument(t *testing.T) loginConfigDirDocument {
	t.Helper()
	var document loginConfigDirDocument
	decoder := yaml.NewDecoder(bytes.NewReader(loginConfigDirData))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode login config-dir fixture: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatal("login config-dir fixture must contain exactly one YAML document")
	}
	if document.ExpectedRowCount != expectedLoginConfigDirRows || len(document.Rows) != expectedLoginConfigDirRows {
		t.Fatalf("login config-dir rows: declared=%d actual=%d required=%d",
			document.ExpectedRowCount, len(document.Rows), expectedLoginConfigDirRows)
	}
	seen := map[string]bool{}
	for _, row := range document.Rows {
		if strings.TrimSpace(row.Name) == "" || seen[row.Name] || !row.SeededStore.valid() ||
			strings.TrimSpace(row.Username) == "" || len(row.WantErrorContains) == 0 {
			t.Fatalf("login config-dir row is incomplete or duplicated: %#v", row)
		}
		seen[row.Name] = true
	}
	return document
}

// mockExchangeServer creates a test HTTP server that simulates the village
// exchange endpoint. It validates that the correct code+state are posted and
// returns a canned credentials response.
func mockExchangeServer(t *testing.T, expectedCode, expectedState string, resp exchangeCodeResponse) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/cli/exchange" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method: %s", r.Method)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req exchangeCodeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request body: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if req.Code != expectedCode {
			t.Errorf("exchange code = %q, want %q", req.Code, expectedCode)
		}
		if req.State != expectedState {
			t.Errorf("exchange state = %q, want %q", req.State, expectedState)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
}

func TestCallbackServer_Success(t *testing.T) {
	exchangeResp := exchangeCodeResponse{
		APIKey:   "peasant_key123",
		KeyID:    "kid",
		UserID:   "uid",
		Username: "octocat",
	}

	state := "test-state-123"
	code := "exchange-code-abc"

	village := mockExchangeServer(t, code, state, exchangeResp)
	defer village.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	resultCh := make(chan LoginResult, 1)
	srv := newCallbackServer(ln, state, village.URL, resultCh)

	go func() {
		_ = srv.serve()
	}()
	defer srv.shutdown()

	port := ln.Addr().(*net.TCPAddr).Port
	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s&state=%s",
		port,
		url.QueryEscape(code),
		url.QueryEscape(state),
	)

	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	// The exchange server is on 127.0.0.1, so the page also names the test
	// server the login went to.
	assertLoginPage(t, resp,
		`logged in as <strong class="pg-value">octocat</strong>`,
		"linked to peasant online",
		"test server · 127.0.0.1:",
	)

	result := <-resultCh
	if result.Err != nil {
		t.Fatalf("result error: %v", result.Err)
	}
	if result.Credentials.APIKey != "peasant_key123" {
		t.Errorf("APIKey = %q, want %q", result.Credentials.APIKey, "peasant_key123")
	}
	if result.Credentials.Username != "octocat" {
		t.Errorf("Username = %q, want %q", result.Credentials.Username, "octocat")
	}
	if result.Credentials.KeyID != "kid" {
		t.Errorf("KeyID = %q, want %q", result.Credentials.KeyID, "kid")
	}
	if result.Credentials.UserID != "uid" {
		t.Errorf("UserID = %q, want %q", result.Credentials.UserID, "uid")
	}
}

// A callback for another login gets its page and decides nothing.
func TestCallbackServer_InvalidState(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	resultCh := make(chan LoginResult, 1)
	// Use a dummy village URL — it should never be called because state
	// validation fails before the exchange.
	srv := newCallbackServer(ln, "correct-state", "http://127.0.0.1:0", resultCh)

	go func() {
		_ = srv.serve()
	}()
	defer srv.shutdown()

	port := ln.Addr().(*net.TCPAddr).Port
	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?code=c&state=wrong-state", port)

	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	assertLoginPage(t, resp, "the login could not be verified", "not logged in")

	if len(resultCh) != 0 {
		t.Fatalf("a callback for another login decided this one: %v", <-resultCh)
	}
}

// TestCallbackServer_SuccessPageEscapesHandle proves the handle the exchange
// returns is shown as text: markup in it is escaped, never parsed.
func TestCallbackServer_SuccessPageEscapesHandle(t *testing.T) {
	const state, code = "escape-state", "escape-code"
	village := mockExchangeServer(t, code, state, exchangeCodeResponse{
		APIKey: "k", KeyID: "kid", UserID: "uid", Username: `<img src=x onerror=alert(1)>`,
	})
	defer village.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	resultCh := make(chan LoginResult, 1)
	srv := newCallbackServer(ln, state, village.URL, resultCh)
	go func() {
		_ = srv.serve()
	}()
	defer srv.shutdown()

	port := ln.Addr().(*net.TCPAddr).Port
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s&state=%s", port, code, state))
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	defer resp.Body.Close()
	body := assertLoginPage(t, resp, `<strong class="pg-value">&lt;img src=x onerror=alert(1)&gt;</strong>`)
	if strings.Contains(body, "<img") {
		t.Fatalf("success page carries the handle's markup unescaped:\n%s", body)
	}
	if result := <-resultCh; result.Err != nil {
		t.Fatalf("result error: %v", result.Err)
	}
}

// assertLoginPage reads a login page response and asserts it is HTML carrying
// every wanted fragment. It returns the body.
func assertLoginPage(t *testing.T, resp *http.Response, want ...string) string {
	t.Helper()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read login page: %v", err)
	}
	body := string(raw)
	for _, fragment := range want {
		if !strings.Contains(body, fragment) {
			t.Errorf("login page is missing %q:\n%s", fragment, body)
		}
	}
	return body
}

func TestCallbackServer_MissingCode(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	resultCh := make(chan LoginResult, 1)
	state := "test-state"
	// Use a dummy village URL — it should never be called.
	srv := newCallbackServer(ln, state, "http://127.0.0.1:0", resultCh)

	go func() {
		_ = srv.serve()
	}()
	defer srv.shutdown()

	port := ln.Addr().(*net.TCPAddr).Port
	// Missing code param
	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?state=%s", port, state)

	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}

	result := <-resultCh
	if result.Err == nil {
		t.Fatal("expected error for missing code")
	}
}

func TestStartListener_Loopback(t *testing.T) {
	ln, err := startListener()
	if err != nil {
		t.Fatalf("startListener: %v", err)
	}
	defer ln.Close()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	if tcpAddr.IP.String() != "127.0.0.1" {
		t.Errorf("listener IP = %s, want 127.0.0.1", tcpAddr.IP)
	}
}

func TestLoginChecksOnlySelectedCredentialStore(t *testing.T) {
	for _, row := range loadLoginConfigDirDocument(t).Rows {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			defaultHome := t.TempDir()
			customHome := t.TempDir()
			t.Setenv(defaults.EnvXDGConfigHome.String(), defaultHome)
			credentials := &Credentials{
				APIKey: "fixture-key", KeyID: "fixture-key-id", UserID: "fixture-user-id", Username: row.Username,
			}
			var err error
			switch row.SeededStore {
			case loginStoreDefault:
				err = SaveCredentials(credentials)
			case loginStoreOverride:
				err = SaveCredentialsFrom(credentials, customHome)
			}
			if err != nil {
				t.Fatalf("seed %s credentials: %v", row.SeededStore, err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, loginErr := LoginWith(ctx, LoginOptions{VillageURL: "https://village.example.test", ConfigHome: customHome, StateHome: t.TempDir()})
			if loginErr == nil {
				t.Fatal("LoginFrom unexpectedly succeeded with a cancelled test context")
			}
			message := loginErr.Error()
			for _, want := range row.WantErrorContains {
				if !strings.Contains(message, want) {
					t.Errorf("LoginFrom error %q does not contain %q", message, want)
				}
			}
			for _, forbidden := range row.WantErrorMissing {
				if strings.Contains(message, forbidden) {
					t.Errorf("LoginFrom error %q contains default-profile collision %q", message, forbidden)
				}
			}
		})
	}
}

func TestLoginSavesSuccessfulCallbackIntoSelectedStore(t *testing.T) {
	defaultHome := t.TempDir()
	customHome := t.TempDir()
	t.Setenv(defaults.EnvXDGConfigHome.String(), defaultHome)
	defaultCredentials := &Credentials{
		APIKey: "default-key", KeyID: "default-key-id", UserID: "default-user-id", Username: "default-user",
	}
	if err := SaveCredentials(defaultCredentials); err != nil {
		t.Fatalf("seed unrelated default credentials: %v", err)
	}
	wantTime := time.Date(2026, time.August, 9, 12, 30, 0, 0, time.UTC)
	callbackCalls := 0
	var reportedURL string
	got, err := loginFromWith(
		context.Background(),
		LoginOptions{
			VillageURL: "https://village.example.test",
			ConfigHome: customHome,
			StateHome:  t.TempDir(),
			OnURL:      func(url string) { reportedURL = url },
		},
		func(_ context.Context, attempt *loginAttempt, opts LoginOptions) (*Credentials, error) {
			callbackCalls++
			if opts.OnURL != nil {
				opts.OnURL(attempt.villageURL + "/reported")
			}
			return &Credentials{
				APIKey: "custom-key", KeyID: "custom-key-id", UserID: "custom-user-id", Username: "custom-user",
			}, nil
		},
		func() time.Time { return wantTime },
	)
	if err != nil {
		t.Fatalf("LoginFrom successful callback: %v", err)
	}
	if callbackCalls != 1 || got == nil || got.Username != "custom-user" {
		t.Fatalf("callback calls/result=%d/%#v, want one custom-profile result", callbackCalls, got)
	}
	if reportedURL != "https://village.example.test/reported" {
		t.Fatalf("onURL reported = %q, want the exact URL the runner reported", reportedURL)
	}
	customCredentials, err := LoadCredentialsFrom(customHome)
	if err != nil || customCredentials == nil {
		t.Fatalf("load custom credentials after LoginFrom: %#v, %v", customCredentials, err)
	}
	if customCredentials.Username != "custom-user" || customCredentials.VillageURL != "https://village.example.test" ||
		!customCredentials.LinkedAt.Equal(wantTime) {
		t.Errorf("saved custom credentials = %#v, want callback identity with resolved village/time", customCredentials)
	}
	loadedDefault, err := LoadCredentials()
	if err != nil || loadedDefault == nil || loadedDefault.Username != defaultCredentials.Username {
		t.Fatalf("successful custom login changed default credentials = %#v, %v", loadedDefault, err)
	}
}
