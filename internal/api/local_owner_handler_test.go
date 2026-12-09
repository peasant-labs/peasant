package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/claimprompt"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	schema "github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// The local owner web routes: GET /api/v1/local-owner, POST
// /api/v1/local-owner/claim, and POST /api/v1/local-owner/decline. Every test
// drives a real server over HTTP against a real store, a real credential file,
// and the real prompt-decision file, so the web surface's semantics — a decline
// that is not a claim, a claim that completes the prompt, one decision shared
// with the CLI sign-in prompt — are asserted on the production path.

const (
	localOwnerFixtureUserID = "11111111-1111-4111-8111-111111111111"
	localOwnerFixtureURL    = "https://village.example/team"
	localOwnerFixtureUser   = "alice"
)

// The three routes, taken from the schema contract's route members: a renamed
// or moved path fails this test at compile time instead of 404ing at runtime.
var (
	localOwnerStatusPath  = schemaroute.LocalGetLocalOwnerStatus.Pattern()
	localOwnerClaimPath   = schemaroute.LocalClaimLocalOwner.Pattern()
	localOwnerDeclinePath = schemaroute.LocalDeclineLocalOwnerPrompt.Pattern()
)

// localOwnerFixtureCredentials returns the one signed-in account the tests use.
func localOwnerFixtureCredentials() *auth.Credentials {
	return &auth.Credentials{
		APIKey:     "fixture-key",
		KeyID:      "fixture-key-id",
		UserID:     localOwnerFixtureUserID,
		Username:   localOwnerFixtureUser,
		VillageURL: localOwnerFixtureURL,
	}
}

type localOwnerTestServer struct {
	base       string
	store      *store.Store
	configHome string
	stateHome  string
	client     *http.Client
}

// startLocalOwnerServer mounts the three routes on a real server. credentials
// signs the computer in when non-nil; stateHome overrides the XDG state root
// the prompt-decision file lives under.
func startLocalOwnerServer(t *testing.T, credentials *auth.Credentials, stateHome string) *localOwnerTestServer {
	t.Helper()
	s := storetest.Open(t)
	configHome := t.TempDir()
	if credentials != nil {
		if err := auth.SaveCredentialsFrom(credentials, configHome); err != nil {
			t.Fatalf("save fixture credentials: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := api.NewServer(api.ServerConfig{
		Port:       0,
		Store:      s,
		ConfigHome: configHome,
		StateHome:  stateHome,
	})
	if err := srv.Listen(ctx); err != nil {
		cancel()
		t.Fatalf("startLocalOwnerServer: Listen: %v", err)
	}
	go srv.Serve(ctx) //nolint:errcheck // shutdown via cancel
	t.Cleanup(func() {
		cancel()
		_ = srv.Shutdown(context.Background())
	})
	return &localOwnerTestServer{
		base:       "http://" + srv.Addr().String(),
		store:      s,
		configHome: configHome,
		stateHome:  stateHome,
		client:     &http.Client{},
	}
}

// get performs GET /api/v1/local-owner?before=... and decodes the status.
func (ts *localOwnerTestServer) get(t *testing.T, before string) (int, *schema.LocalOwnerStatus) {
	t.Helper()
	path := localOwnerStatusPath
	if before != "" {
		path += "?before=" + url.QueryEscape(before)
	}
	resp, err := ts.client.Get(ts.base + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET answer: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	var status schema.LocalOwnerStatus
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatalf("decode GET answer: %v\n%s", err, body)
	}
	if err := status.Validate(); err != nil {
		t.Fatalf("GET answer breaks its contract: %v", err)
	}
	return resp.StatusCode, &status
}

// post performs a POST with a JSON body and returns the status code plus the
// raw answer, so each route's own shape is decoded by its caller.
func (ts *localOwnerTestServer) post(t *testing.T, path, body string) (int, []byte) {
	t.Helper()
	resp, err := ts.client.Post(ts.base+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST answer: %v", err)
	}
	return resp.StatusCode, raw
}

// claim posts the claim request and decodes the contract answer.
func (ts *localOwnerTestServer) claim(t *testing.T, all bool) (int, *schema.LocalOwnerClaimResult, []byte) {
	t.Helper()
	body := fmt.Sprintf(`{"all":%t}`, all)
	code, raw := ts.post(t, localOwnerClaimPath, body)
	if code != http.StatusOK {
		return code, nil, raw
	}
	var result schema.LocalOwnerClaimResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode claim answer: %v\n%s", err, raw)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("claim answer breaks its contract: %v", err)
	}
	return code, &result, raw
}

// decline posts the decline request the way production does — bodyless, since
// the route declares no body (web/src/lib/api/localOwner.ts posts none) — and
// decodes the status answer.
func (ts *localOwnerTestServer) decline(t *testing.T) (int, *schema.LocalOwnerStatus, []byte) {
	t.Helper()
	code, raw := ts.post(t, localOwnerDeclinePath, "")
	if code != http.StatusOK {
		return code, nil, raw
	}
	var status schema.LocalOwnerStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		t.Fatalf("decode decline answer: %v\n%s", err, raw)
	}
	if err := status.Validate(); err != nil {
		t.Fatalf("decline answer breaks its contract: %v", err)
	}
	return code, &status, raw
}

// promptStatePath names the decision file for the server's state root.
func (ts *localOwnerTestServer) promptStatePath() string {
	return filepath.Join(ts.stateHome, string(defaults.AppName), claimprompt.FileName)
}

// seedSession inserts one unclaimed local session row.
func (ts *localOwnerTestServer) seedSession(t *testing.T, id string) {
	t.Helper()
	storetest.SeedSession(t, ts.store, id)
}

// errorOf decodes the {error} envelope a refused route answers with.
func errorOf(t *testing.T, raw []byte) string {
	t.Helper()
	var envelope struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v\n%s", err, raw)
	}
	return envelope.Error
}

func TestLocalOwnerStatusSignedOutIsNotApplicable(t *testing.T) {
	ts := startLocalOwnerServer(t, nil, t.TempDir())
	ts.seedSession(t, "sess-signed-out-1")
	ts.seedSession(t, "sess-signed-out-2")

	code, status := ts.get(t, "")
	if code != http.StatusOK {
		t.Fatalf("GET %s signed out: status %d, want 200", localOwnerStatusPath, code)
	}
	if status.Prompt.State != schema.LocalOwnerPromptStateNotApplicable || status.Prompt.Account != nil {
		t.Fatalf("prompt = %+v, want not_applicable without an account", status.Prompt)
	}
	if status.Ownership.Sessions.Total != 2 || status.Ownership.Sessions.Unclaimed != 2 || status.Ownership.Sessions.Mine != 0 {
		t.Fatalf("session counts = %+v, want two unclaimed and mine 0 signed out", status.Ownership.Sessions)
	}
	if len(status.Claims) != 0 || status.TotalClaims != 0 || status.NextBefore != nil {
		t.Fatalf("claims = %+v total %d cursor %v, want an empty first page", status.Claims, status.TotalClaims, status.NextBefore)
	}
	if status.Owner.ID == "" {
		t.Fatal("the status read created no local owner")
	}
}

func TestLocalOwnerStatusSignedInIsDue(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-due-1")

	code, status := ts.get(t, "")
	if code != http.StatusOK {
		t.Fatalf("GET %s signed in: status %d, want 200", localOwnerStatusPath, code)
	}
	if status.Prompt.State != schema.LocalOwnerPromptStateDue {
		t.Fatalf("prompt state = %q, want due", status.Prompt.State)
	}
	if status.Prompt.Account == nil || status.Prompt.Account.VillageURL != localOwnerFixtureURL || string(status.Prompt.Account.UserID) != localOwnerFixtureUserID {
		t.Fatalf("prompt account = %+v, want the normalized signed-in scope", status.Prompt.Account)
	}
	if status.Ownership.Sessions.Mine != 0 {
		t.Fatalf("session counts = %+v, want mine 0 before any claim", status.Ownership.Sessions)
	}
}

func TestLocalOwnerDeclineRecordsNotNowAndCompletesNothing(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-decline-1")

	_, before := ts.get(t, "")
	if before.Prompt.State != schema.LocalOwnerPromptStateDue {
		t.Fatalf("prompt state = %q, want due before the decline", before.Prompt.State)
	}
	code, status, raw := ts.decline(t)
	if code != http.StatusOK {
		t.Fatalf("POST decline: status %d (%s), want 200", code, errorOf(t, raw))
	}
	if status.Prompt.State != schema.LocalOwnerPromptStateDeclined || status.Prompt.DecidedAt == nil {
		t.Fatalf("prompt after decline = %+v, want declined with decidedAt", status.Prompt)
	}
	if status.TotalClaims != 0 {
		t.Fatalf("total claims after decline = %d, want 0: a decline is not a claim", status.TotalClaims)
	}
	if status.Ownership.Sessions.Unclaimed != 1 {
		t.Fatalf("session counts after decline = %+v, want the session still unclaimed", status.Ownership.Sessions)

	}
	// The decision lives in the same file and scope key the CLI sign-in prompt
	// reads, so the CLI never asks again for this account scope.
	state, err := claimprompt.Load(ts.promptStatePath())
	if err != nil {
		t.Fatalf("load prompt state: %v", err)
	}
	decision, ok := state.Decisions[claimprompt.ScopeKey(status.Owner.ID, localOwnerFixtureURL, localOwnerFixtureUserID)]
	if !ok || decision.Choice != claimprompt.NotNow {
		t.Fatalf("recorded decision = %+v found %t, want not_now under the CLI scope key", decision, ok)
	}

	_, after := ts.get(t, "")
	if after.Prompt.State != schema.LocalOwnerPromptStateDeclined {
		t.Fatalf("prompt state on reread = %q, want declined", after.Prompt.State)
	}
}

func TestLocalOwnerDeclineSignedOutIsUnauthorized(t *testing.T) {
	ts := startLocalOwnerServer(t, nil, t.TempDir())
	code, raw := ts.post(t, localOwnerDeclinePath, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("POST decline signed out: status %d, want 401 (%s)", code, errorOf(t, raw))
	}
}

// A second decline is idempotent state-wise: the decision stays "not now", no
// claim entry appears, and the answer still satisfies the contract.
func TestLocalOwnerDeclineTwiceIsIdempotent(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-decline-twice-1")

	code, status, raw := ts.decline(t)
	if code != http.StatusOK {
		t.Fatalf("first POST decline: status %d (%s), want 200", code, errorOf(t, raw))
	}
	if status.Prompt.State != schema.LocalOwnerPromptStateDeclined {
		t.Fatalf("prompt after first decline = %+v, want declined", status.Prompt)
	}
	code, twice, raw := ts.decline(t)
	if code != http.StatusOK {
		t.Fatalf("second POST decline: status %d (%s), want 200", code, errorOf(t, raw))
	}
	if twice.Prompt.State != schema.LocalOwnerPromptStateDeclined {
		t.Fatalf("prompt after second decline = %+v, want declined", twice.Prompt)
	}
	if twice.TotalClaims != 0 {
		t.Fatalf("total claims after two declines = %d, want 0: a decline is never a claim", twice.TotalClaims)
	}
	if twice.Ownership.Sessions.Unclaimed != 1 {
		t.Fatalf("session counts after two declines = %+v, want the session still unclaimed", twice.Ownership.Sessions)
	}
}

func TestLocalOwnerClaimClaimsUnclaimedAndCompletesPrompt(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-claim-1")
	ts.seedSession(t, "sess-claim-2")

	// An earlier decline is replaced by the claim, per Round 3 Decision 3.
	if code, raw := ts.post(t, localOwnerDeclinePath, ""); code != http.StatusOK {
		t.Fatalf("POST decline: status %d (%s)", code, errorOf(t, raw))
	}

	code, result, raw := ts.claim(t, false)
	if code != http.StatusOK {
		t.Fatalf("POST claim: status %d (%s), want 200", code, errorOf(t, raw))
	}
	if result.Claimed != 2 || result.AlreadyClaimed != 0 {
		t.Fatalf("claim result = %+v, want two claimed and none already claimed", result)
	}
	if result.ClaimID == "" {
		t.Fatal("claim answered no claimId; every explicit claim appends an entry")
	}
	if result.Status.Prompt.State != schema.LocalOwnerPromptStateCompleted || result.Status.Prompt.DecidedAt == nil {
		t.Fatalf("prompt after claim = %+v, want completed with decidedAt", result.Status.Prompt)
	}
	if result.Status.Ownership.Sessions.Mine != 2 || result.Status.Ownership.Sessions.Unclaimed != 0 {
		t.Fatalf("session counts after claim = %+v, want both mine", result.Status.Ownership.Sessions)
	}
	if result.Status.TotalClaims != 1 || len(result.Status.Claims) != 1 {
		t.Fatalf("claims after claim = %+v total %d, want exactly the appended entry", result.Status.Claims, result.Status.TotalClaims)
	}
	if result.Status.Claims[0].Source != schema.LocalClaimSourceManual {
		t.Fatalf("claim source = %q, want manual for the web claim control", result.Status.Claims[0].Source)
	}
	if result.Status.Claims[0].Username != localOwnerFixtureUser {
		t.Fatalf("username snapshot = %q, want the display snapshot at claim time", result.Status.Claims[0].Username)
	}

	// The completed decision is shared with the CLI sign-in prompt.
	state, err := claimprompt.Load(ts.promptStatePath())
	if err != nil {
		t.Fatalf("load prompt state: %v", err)
	}
	decision, ok := state.Decisions[claimprompt.ScopeKey(result.Status.Owner.ID, localOwnerFixtureURL, localOwnerFixtureUserID)]
	if !ok || decision.Choice != claimprompt.Unclaimed {
		t.Fatalf("recorded decision = %+v found %t, want the unclaimed choice under the CLI scope key", decision, ok)
	}

	// A later read reports completed, so a later sign-in does not prompt again.
	_, status := ts.get(t, "")
	if status.Prompt.State != schema.LocalOwnerPromptStateCompleted {
		t.Fatalf("prompt state on reread = %q, want completed", status.Prompt.State)
	}
}

func TestLocalOwnerClaimAllCountsAlreadyClaimed(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-all-1")
	ts.seedSession(t, "sess-all-2")

	if code, _, raw := ts.claim(t, false); code != http.StatusOK {
		t.Fatalf("POST claim unclaimed: status %d (%s)", code, errorOf(t, raw))
	}
	code, result, raw := ts.claim(t, true)
	if code != http.StatusOK {
		t.Fatalf("POST claim all: status %d (%s), want 200", code, errorOf(t, raw))
	}
	if result.Claimed != 0 || result.AlreadyClaimed != 2 {
		t.Fatalf("claim-all result = %+v, want nothing moved and two already claimed", result)
	}
	if result.ClaimID == "" || result.Status.TotalClaims != 2 {
		t.Fatalf("claim-all appended no entry: id %q total %d; every explicit claim appends", result.ClaimID, result.Status.TotalClaims)
	}
}

func TestLocalOwnerClaimSignedOutIsUnauthorized(t *testing.T) {
	ts := startLocalOwnerServer(t, nil, t.TempDir())
	if code, _, raw := ts.claim(t, false); code != http.StatusUnauthorized {
		t.Fatalf("POST claim signed out: status %d, want 401 (%s)", code, errorOf(t, raw))
	}
}

func TestLocalOwnerClaimUnparsableBodyIsBadRequest(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	code, raw := ts.post(t, localOwnerClaimPath, `{"all":"yes"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("POST claim with a non-boolean all: status %d, want 400 (%s)", code, errorOf(t, raw))
	}
}

func TestLocalOwnerOlderClaimPage(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-page-1")
	if code, _, raw := ts.claim(t, false); code != http.StatusOK {
		t.Fatalf("POST claim one: status %d (%s)", code, errorOf(t, raw))
	}
	ts.seedSession(t, "sess-page-2")
	if code, _, raw := ts.claim(t, true); code != http.StatusOK {
		t.Fatalf("POST claim two: status %d (%s)", code, errorOf(t, raw))
	}

	code, status := ts.get(t, "")
	if code != http.StatusOK {
		t.Fatalf("GET first page: status %d", code)
	}
	if len(status.Claims) != 2 || status.NextBefore != nil {
		t.Fatalf("first page = %+v cursor %v, want both entries and no cursor on a short page", status.Claims, status.NextBefore)
	}
	// The page is newest first by write order, never by claimedAt.
	if !status.Claims[0].ClaimedAt.After(status.Claims[1].ClaimedAt) {
		t.Fatalf("claim order = %v then %v, want the newest appended entry first", status.Claims[0].ClaimedAt, status.Claims[1].ClaimedAt)
	}

	code, older := ts.get(t, status.Claims[0].ID)
	if code != http.StatusOK {
		t.Fatalf("GET older page: status %d", code)
	}
	if len(older.Claims) != 1 || older.Claims[0].ID != status.Claims[1].ID {
		t.Fatalf("older page = %+v, want only the first claim entry", older.Claims)
	}

	// An unknown cursor is a 400, the one read failure the route declares.
	resp, err := ts.client.Get(ts.base + localOwnerStatusPath + "?before=clm_does_not_exist")
	if err != nil {
		t.Fatalf("GET with an unknown cursor: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET with an unknown before cursor: status %d (%s), want 400", resp.StatusCode, raw)
	}
}

// A claim log longer than one page — the store pages owner claims at
// store.OwnerClaimsPageSize (100) entries — walks to its older entries
// through nextBefore at HTTP level: the first read answers a full page with a
// cursor, and the cursor's page carries the rest with no further cursor.
func TestLocalOwnerClaimLogPagesPastOneHundredEntries(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	// An explicit claim always appends an entry, even with nothing to move, so
	// 101 bodyless claims build a 101-entry log with no seeded artifacts.
	for i := 0; i < 101; i++ {
		if code, _, raw := ts.claim(t, false); code != http.StatusOK {
			t.Fatalf("claim %d: status %d (%s)", i+1, code, errorOf(t, raw))
		}
	}

	code, status := ts.get(t, "")
	if code != http.StatusOK {
		t.Fatalf("GET first page: status %d", code)
	}
	if status.TotalClaims != 101 {
		t.Fatalf("total claims = %d, want all 101 entries counted across pages", status.TotalClaims)
	}
	if len(status.Claims) != store.OwnerClaimsPageSize || status.NextBefore == nil {
		t.Fatalf("first page = %d entries, cursor %v; want a full page and a cursor", len(status.Claims), status.NextBefore)
	}
	code, older := ts.get(t, *status.NextBefore)
	if code != http.StatusOK {
		t.Fatalf("GET cursor page: status %d", code)
	}
	if len(older.Claims) != 101-store.OwnerClaimsPageSize || older.NextBefore != nil {
		t.Fatalf("cursor page = %d entries, cursor %v; want the remaining entry and no cursor", len(older.Claims), older.NextBefore)
	}
	if older.TotalClaims != 101 {
		t.Fatalf("cursor page total claims = %d, want 101", older.TotalClaims)
	}
	// No entry appears on both pages.
	seen := make(map[string]bool, len(status.Claims))
	for _, claim := range status.Claims {
		seen[claim.ID] = true
	}
	for _, claim := range older.Claims {
		if seen[claim.ID] {
			t.Fatalf("claim %s appears on both pages", claim.ID)
		}
	}
}

func TestLocalOwnerClaimPromptStateSharedWithCLIStateFile(t *testing.T) { // One decision file serves both surfaces: a decision the CLI recorded
	// suppresses the web prompt, and the web reads the same state root the
	// server was started with.
	stateHome := t.TempDir()
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), stateHome)

	_, status := ts.get(t, "")
	if status.Prompt.State != schema.LocalOwnerPromptStateDue {
		t.Fatalf("prompt state = %q, want due before any decision", status.Prompt.State)
	}
	// Record the decision exactly as `peasant user claim` does.
	path := filepath.Join(stateHome, string(defaults.AppName), claimprompt.FileName)
	state, err := claimprompt.Load(path)
	if err != nil {
		t.Fatalf("load prompt state: %v", err)
	}
	state.Record(status.Owner.ID, localOwnerFixtureURL, localOwnerFixtureUserID, claimprompt.All, 1763500000000)
	if err := claimprompt.Save(path, state); err != nil {
		t.Fatalf("save prompt state: %v", err)
	}
	_, after := ts.get(t, "")
	if after.Prompt.State != schema.LocalOwnerPromptStateCompleted || after.Prompt.DecidedAt == nil {
		t.Fatalf("prompt after the CLI-recorded decision = %+v, want completed with decidedAt", after.Prompt)
	}
}

func TestLocalOwnerRoutesWithoutStoreAreUnavailable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := api.NewServer(api.ServerConfig{Port: 0})
	if err := srv.Listen(ctx); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	go srv.Serve(ctx) //nolint:errcheck // shutdown via cancel
	base := "http://" + srv.Addr().String()
	client := &http.Client{}
	// The read is a GET; the two controls are POSTs. Each route is probed with
	// its own method, so a miss falls through to the SPA page and fails loudly.
	probes := []struct {
		method string
		path   string
	}{
		{string(schemaroute.LocalGetLocalOwnerStatus.Method()), localOwnerStatusPath},
		{string(schemaroute.LocalClaimLocalOwner.Method()), localOwnerClaimPath},
		{string(schemaroute.LocalDeclineLocalOwnerPrompt.Method()), localOwnerDeclinePath},
	}
	for _, probe := range probes {
		req, err := http.NewRequestWithContext(ctx, probe.method, base+probe.path, bytes.NewReader([]byte("{}")))
		if err != nil {
			t.Fatalf("build %s %s: %v", probe.method, probe.path, err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", probe.method, probe.path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s %s without a store: status %d (%s), want 503", probe.method, probe.path, resp.StatusCode, raw)
		}
	}
}

func TestLocalOwnerEmptyBeforeCursorIsBadRequest(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	// The contract declares the before parameter minLength 1: an empty cursor
	// is not the first page, it is a bad cursor.
	resp, err := ts.client.Get(ts.base + localOwnerStatusPath + "?before=")
	if err != nil {
		t.Fatalf("GET with an empty cursor: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET with an empty before cursor: status %d (%s), want 400", resp.StatusCode, raw)
	}
}

func TestLocalOwnerCorruptCredentialRefusesWithServerError(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-corrupt-1")
	// Corrupt the saved credential. Neither control may answer 401: that
	// reads as "sign in first", while a broken credential file needs repair.
	credentialPath := filepath.Join(defaults.ResolveConfigDirPathWith(ts.configHome).String(), defaults.CredentialsFile.String())
	if err := os.WriteFile(credentialPath, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("corrupt fixture credential: %v", err)
	}
	code, raw := ts.post(t, localOwnerClaimPath, `{"all":false}`)
	if code != http.StatusInternalServerError {
		t.Fatalf("POST claim with a corrupt credential: status %d (%s), want 500", code, errorOf(t, raw))
	}
	code, raw = ts.post(t, localOwnerDeclinePath, "")
	if code != http.StatusInternalServerError {
		t.Fatalf("POST decline with a corrupt credential: status %d (%s), want 500", code, errorOf(t, raw))
	}
}

func TestLocalOwnerOwnershipCountsCoverAForeignClaim(t *testing.T) {
	ts := startLocalOwnerServer(t, localOwnerFixtureCredentials(), t.TempDir())
	ts.seedSession(t, "sess-counts-1")
	ts.seedSession(t, "sess-counts-2")

	// The signed-in account claims the two unclaimed sessions over HTTP.
	code, result, raw := ts.claim(t, false)
	if code != http.StatusOK {
		t.Fatalf("POST claim: status %d (%s), want 200", code, errorOf(t, raw))
	}
	if result.Status.Ownership.Sessions.Mine != 2 || result.Status.Ownership.Sessions.Others != 0 {
		t.Fatalf("session counts after the own claim = %+v, want both mine", result.Status.Ownership.Sessions)
	}

	// Another account claims two later sessions through the same store. The
	// HTTP read must report them as others', never as mine or unclaimed.
	ts.seedSession(t, "sess-counts-3")
	ts.seedSession(t, "sess-counts-4")
	otherHome := t.TempDir()
	other := &auth.Credentials{
		APIKey:     "other-key",
		KeyID:      "other-key-id",
		UserID:     "22222222-2222-4222-8222-222222222222",
		Username:   "bob",
		VillageURL: localOwnerFixtureURL,
	}
	if err := auth.SaveCredentialsFrom(other, otherHome); err != nil {
		t.Fatalf("save the other account's fixture credentials: %v", err)
	}
	snapshot, err := auth.CaptureCredentials(context.Background(), otherHome)
	if err != nil {
		t.Fatalf("capture the other account's credentials: %v", err)
	}
	if _, err := ts.store.ClaimArtifacts(context.Background(), snapshot, false, store.ClaimSourceManual, 1763500000000); err != nil {
		t.Fatalf("claim as the other account: %v", err)
	}

	code, status := ts.get(t, "")
	if code != http.StatusOK {
		t.Fatalf("GET after the foreign claim: status %d", code)
	}
	sessions := status.Ownership.Sessions
	if sessions.Total != 4 || sessions.Unclaimed != 0 || sessions.Mine != 2 || sessions.Others != 2 {
		t.Fatalf("session counts = %+v, want two mine and two others", sessions)
	}
	if sessions.Total != sessions.Unclaimed+sessions.Mine+sessions.Others {
		t.Fatalf("session counts = %+v, break total = unclaimed + mine + others", sessions)
	}
	annotations := status.Ownership.Annotations
	if annotations.Total != annotations.Unclaimed+annotations.Mine+annotations.Others {
		t.Fatalf("annotation counts = %+v, break total = unclaimed + mine + others", annotations)
	}
}
