package auth

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/defaults"
)

//go:embed testdata/login_failures.yaml
var loginFailuresYAML []byte

type loginFailureCase struct {
	Name        string `yaml:"name"`
	Query       string `yaml:"query"`
	OpenerFails bool   `yaml:"openerFails"`
	WaitsOut    bool   `yaml:"waitsOut"`
	Health      *int   `yaml:"health"`
	Exchange    struct {
		Status int    `yaml:"status"`
		Body   string `yaml:"body"`
	} `yaml:"exchange"`
	Want struct {
		Failure string   `yaml:"failure"`
		Cause   string   `yaml:"cause"`
		Log     []string `yaml:"log"`
		Absent  []string `yaml:"absent"`
	} `yaml:"want"`
}

const (
	testLoginCode = "code-5f1c"
	testLoginKey  = "key-77aa"
	// testLoginWait stands in for the real wait where a case has no answer, and
	// is far longer than any other case takes.
	testLoginWait   = 300 * time.Millisecond
	testLoginAnswer = 20 * time.Second
)

// get is the browser following an address. It reports the page's status.
func get(address string) (int, error) {
	client := &http.Client{Timeout: testLoginAnswer}
	resp, err := client.Get(address)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// callbackAddress is where the browser returns to from loginURL, with query.
func callbackAddress(loginURL, query string) (address, state string, err error) {
	parsed, err := url.Parse(loginURL)
	if err != nil {
		return "", "", err
	}
	state = parsed.Query().Get("state")
	query = strings.ReplaceAll(query, "{state}", state)
	return fmt.Sprintf("http://127.0.0.1:%s/callback?%s", parsed.Query().Get("port"), query), state, nil
}

func TestLoginFailures(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string           `yaml:"requiredNames"`
		Cases         []loginFailureCase `yaml:"cases"`
	}
	// internal/testutil imports this package, so its fixture reader cannot be
	// used here.
	decoder := yaml.NewDecoder(bytes.NewReader(loginFailuresYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Fatalf("login_failures.yaml holds the cases %q, want %q", names, fixture.RequiredNames)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			runLoginFailure(t, tc)
		})
	}
}

func runLoginFailure(t *testing.T, tc loginFailureCase) {
	online := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, body := tc.Exchange.Status, tc.Exchange.Body
		if r.URL.Path == onlineHealthPath {
			status, body = http.StatusOK, ""
			if tc.Health != nil {
				status = *tc.Health
			}
		}
		if status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer online.Close()

	var state string
	var ready bool
	run := browserLoginRun{wait: testLoginAnswer, open: func(loginURL string) error {
		address, sent, err := callbackAddress(loginURL, tc.Query)
		if err != nil {
			return err
		}
		state = sent
		if tc.OpenerFails {
			return fmt.Errorf("no launcher for %q", loginURL)
		}
		if tc.WaitsOut {
			_, err := get(address)
			return err
		}
		if tc.Query != "" {
			go func() { _, _ = get(address) }()
		}
		return nil
	}}
	if tc.Health == nil && (tc.Query == "" || tc.WaitsOut) {
		run.wait = testLoginWait
	}
	configHome, stateHome := t.TempDir(), t.TempDir()
	started := time.Now()
	credentials, err := loginFromWith(context.Background(), LoginOptions{
		VillageURL: online.URL, ConfigHome: configHome, StateHome: stateHome, OnURL: func(string) {}, OnReady: func() { ready = true },
	}, run.login, time.Now)
	if credentials != nil || err == nil {
		t.Fatalf("login = (%v, %v), want a failure", credentials, err)
	}
	if elapsed := time.Since(started); elapsed >= testLoginAnswer {
		t.Errorf("the failed login took %s, so it waited instead of ending", elapsed)
	}
	failure, ok := AsLoginError(err)
	if !ok {
		t.Fatalf("error %T is not a login failure: %v", err, err)
	}
	if failure.Failure.String() != tc.Want.Failure || failure.Cause() != tc.Want.Cause {
		t.Errorf("failure = %q %q, want %q %q", failure.Failure, failure.Cause(), tc.Want.Failure, tc.Want.Cause)
	}
	if want := "log in didn't finish: " + tc.Want.Cause + "\ndetails are in " + failure.LogPath; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}

	if dir := filepath.Join(stateHome, string(defaults.AppName), "logs"); filepath.Dir(failure.LogPath) != dir {
		t.Fatalf("log path = %q, want a file in %q", failure.LogPath, dir)
	}
	info, statErr := os.Stat(failure.LogPath)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != defaults.PrivateFilePerm {
		t.Errorf("log mode = %v, want %v", info.Mode().Perm(), defaults.PrivateFilePerm)
	}
	data, readErr := os.ReadFile(failure.LogPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, fragment := range append(tc.Want.Log, "cause     "+tc.Want.Cause, "kind      "+tc.Want.Failure, "server    "+online.URL) {
		if !strings.Contains(string(data), fragment) {
			t.Errorf("log misses %q:\n%s", fragment, data)
		}
	}
	if opened := state != ""; opened != (tc.Health == nil) || ready != opened {
		t.Fatalf("a browser opened: %t, ready: %t; both only happen when peasant online is up", opened, ready)
	}
	absent := append(tc.Want.Absent, testLoginCode, testLoginKey)
	if state != "" {
		absent = append(absent, state)
	}
	for _, secret := range absent {
		if bytes.Contains(data, []byte(secret)) || strings.Contains(err.Error(), secret) {
			t.Errorf("%q is in the log or the error:\n%s\n%v", secret, data, err)
		}
	}
	if saved, loadErr := LoadCredentialsFrom(configHome); loadErr != nil || saved != nil {
		t.Errorf("credentials after a failed login = (%v, %v), want none", saved, loadErr)
	}
}

// onlineUp is peasant online where a test needs no more than that it is up.
func onlineUp(t *testing.T) string {
	t.Helper()
	online := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(online.Close)
	return online.URL
}

// TestLoginEndsWhenTheTabIsReloaded holds the hang down: a second callback used
// to wait forever for a reader, and the finished login waited for it.
func TestLoginEndsWhenTheTabIsReloaded(t *testing.T) {
	t.Parallel()
	pages := make(chan int, 2)
	run := browserLoginRun{wait: testLoginAnswer, open: func(loginURL string) error {
		address, _, err := callbackAddress(loginURL, "error=access_denied&state={state}")
		if err != nil {
			return err
		}
		// Both requests are answered before the login reads its result.
		for range cap(pages) {
			status, err := get(address)
			if err != nil {
				return err
			}
			pages <- status
		}
		return nil
	}}
	started := time.Now()
	_, err := loginFromWith(context.Background(), LoginOptions{
		VillageURL: onlineUp(t), ConfigHome: t.TempDir(), StateHome: t.TempDir(), OnURL: func(string) {},
	}, run.login, time.Now)
	if elapsed := time.Since(started); elapsed >= testLoginAnswer {
		t.Errorf("the login took %s, so the second page was never answered", elapsed)
	}
	failure, ok := AsLoginError(err)
	if !ok || failure.Failure != LoginFailureDenied {
		t.Fatalf("login = %v, want %q", err, LoginFailureDenied)
	}
	if len(pages) != cap(pages) {
		t.Errorf("%d of %d callbacks were answered", len(pages), cap(pages))
	}
}

// TestLoginSurvivesAReloadDuringTheExchange reloads the tab while the code is
// being exchanged, over a stand-in that takes a code once. An answer for
// another login arrives first and changes nothing.
func TestLoginSurvivesAReloadDuringTheExchange(t *testing.T) {
	t.Parallel()
	var exchanges atomic.Int32
	reloaded := make(chan struct{})
	online := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == onlineHealthPath {
			return
		}
		if exchanges.Add(1) > 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		<-reloaded
		// Long enough for the reload to reach the callback server.
		time.Sleep(100 * time.Millisecond)
		_, _ = io.WriteString(w, `{"api_key":"key-77aa","key_id":"k1","user_id":"u1","username":"sam"}`)
	}))
	defer online.Close()

	pages := make(chan int, 2)
	run := browserLoginRun{wait: testLoginAnswer, open: func(loginURL string) error {
		stranger, _, err := callbackAddress(loginURL, "code=code-5f1c&state=someone-elses")
		if err != nil {
			return err
		}
		if status, err := get(stranger); err != nil || status != http.StatusBadRequest {
			return fmt.Errorf("another login's answer = (%d, %v), want 400", status, err)
		}
		address, _, err := callbackAddress(loginURL, "code=code-5f1c&state={state}")
		if err != nil {
			return err
		}
		visit := func() { status, _ := get(address); pages <- status }
		go visit()
		go func() {
			for exchanges.Load() == 0 {
				time.Sleep(time.Millisecond)
			}
			go visit()
			close(reloaded)
		}()
		return nil
	}}
	credentials, err := loginFromWith(context.Background(), LoginOptions{
		VillageURL: online.URL, ConfigHome: t.TempDir(), StateHome: t.TempDir(), OnURL: func(string) {},
	}, run.login, time.Now)
	if err != nil || credentials == nil || credentials.Username != "sam" {
		t.Fatalf("login = (%v, %v), want sam logged in", credentials, err)
	}
	for range cap(pages) {
		if status := <-pages; status != http.StatusOK {
			t.Errorf("a page answered %d, want both to say the login worked", status)
		}
	}
	if got := exchanges.Load(); got != 1 {
		t.Errorf("the code was exchanged %d times, want once", got)
	}
}

// TestLoginEndsWithASpareConnectionOpen covers the connection a browser opens
// ahead of time and sends nothing on.
func TestLoginEndsWithASpareConnectionOpen(t *testing.T) {
	t.Parallel()
	run := browserLoginRun{wait: testLoginAnswer, open: func(loginURL string) error {
		address, _, err := callbackAddress(loginURL, "error=access_denied&state={state}")
		if err != nil {
			return err
		}
		parsed, err := url.Parse(address)
		if err != nil {
			return err
		}
		spare, err := net.Dial("tcp", parsed.Host)
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = spare.Close() })
		_, err = get(address)
		return err
	}}
	started := time.Now()
	_, err := loginFromWith(context.Background(), LoginOptions{
		VillageURL: onlineUp(t), ConfigHome: t.TempDir(), StateHome: t.TempDir(), OnURL: func(string) {},
	}, run.login, time.Now)
	if _, ok := AsLoginError(err); !ok {
		t.Fatalf("login = %v, want a login failure", err)
	}
	if elapsed := time.Since(started); elapsed > callbackShutdownGrace+2*time.Second {
		t.Errorf("the login ended after %s, so it waited for the spare connection", elapsed)
	}
}

// TestStoppedLoginLeavesNoLog keeps a login the person stopped out of the logs.
func TestStoppedLoginLeavesNoLog(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	stateHome := t.TempDir()
	run := browserLoginRun{wait: testLoginAnswer, open: func(string) error { cancel(); return nil }}
	_, err := loginFromWith(ctx, LoginOptions{
		VillageURL: onlineUp(t), ConfigHome: t.TempDir(), StateHome: stateHome, OnURL: func(string) {},
	}, run.login, time.Now)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("login = %v, want a cancelled login", err)
	}
	if _, ok := AsLoginError(err); ok {
		t.Error("a stopped login is reported as a failure")
	}
	if entries, _ := os.ReadDir(stateHome); len(entries) != 0 {
		t.Errorf("a stopped login wrote %v", entries)
	}
}

// TestLoginLogHidesTheServersUserInfo keeps a password in a configured address
// out of the log, and gives two failures in one second a file each.
func TestLoginLogHidesTheServersUserInfo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 14, 2, 11, 0, time.UTC)
	attempt := &loginAttempt{villageURL: "https://user:pass-91@online.example.test/x?token=tok-3", started: now}
	stateHome := t.TempDir()
	var paths []string
	for range 2 {
		path, err := writeLoginLog(stateHome, attempt, loginFailure(LoginFailureInternal, nil), now)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.Base(path))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if text := string(data); strings.Contains(text, "pass-91") || strings.Contains(text, "tok-3") || !strings.Contains(text, "https://online.example.test\n") {
			t.Errorf("log server line is wrong:\n%s", text)
		}
	}
	if got, want := strings.Join(paths, " "), "login--error--2026-12-23T14-02-11.log login--error--2026-12-23T14-02-11--2.log"; got != want {
		t.Errorf("log files = %s, want %s", got, want)
	}
}

// TestLoginFailureCausesAreDistinct gives every failure its own words.
func TestLoginFailureCausesAreDistinct(t *testing.T) {
	t.Parallel()
	seen := map[string]LoginFailure{}
	for _, failure := range AllLoginFailures {
		cause := loginFailure(failure, nil).Cause()
		if other, dup := seen[cause]; dup {
			t.Errorf("%q and %q both say %q", failure, other, cause)
		}
		seen[cause] = failure
	}
}
