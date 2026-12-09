package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// scanRefusalFixturePath is the fixture of the review scan's refusals, also
// read by the web's scan failure test.
const scanRefusalFixturePath = "testdata/sync_redactions_refusals.yaml"

//go:embed testdata/sync_redactions_refusals.yaml
var syncRedactionsRefusalsYAML []byte

type scanRefusalFixture struct {
	Codes         []string          `yaml:"codes"`
	Unanswered    []string          `yaml:"unanswered"`
	NeverInALine  []string          `yaml:"neverInALine"`
	RequiredNames []string          `yaml:"requiredNames"`
	Cases         []scanRefusalCase `yaml:"cases"`
}

// unsayable reports the first fragment of the fixture's neverInALine that line
// carries, compared without case.
func (f scanRefusalFixture) unsayable(line string) (string, bool) {
	lower := strings.ToLower(line)
	for _, fragment := range f.NeverInALine {
		if strings.Contains(lower, strings.ToLower(fragment)) {
			return fragment, true
		}
	}
	return "", false
}

// scanRefusalCase raises one failure of the review scan (exactly one of the
// error fields) and names the refusal the handler writes for it. Line and
// LineSaysAll are what the popup makes of it, which the web test reads; this
// test holds Line to the fixture's neverInALine.
type scanRefusalCase struct {
	Name     string `yaml:"name"`
	TooLarge *struct {
		DocumentBytes int `yaml:"documentBytes"`
		CapBytes      int `yaml:"capBytes"`
	} `yaml:"tooLarge"`
	NotReady        string `yaml:"notReady"`
	EvidenceField   string `yaml:"evidenceField"`
	LegacyPosition  bool   `yaml:"legacyPosition"`
	MissingSession  bool   `yaml:"missingSession"`
	Text            string `yaml:"text"`
	Canceled        bool   `yaml:"canceled"`
	Status          int    `yaml:"status"`
	Code            string `yaml:"code"`
	Message         string `yaml:"message"`
	MessageContains string `yaml:"messageContains"`
	Line            string `yaml:"line"`
	LineSaysAll     bool   `yaml:"lineSaysAll"`
}

func loadScanRefusalFixture(t *testing.T) scanRefusalFixture {
	t.Helper()
	var fixture scanRefusalFixture
	if err := testutil.DecodeNamedFixtureYAML(syncRedactionsRefusalsYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", scanRefusalFixturePath, err)
	}
	return fixture
}

// raise builds the case's error: a not-ready refusal from the publication
// policy itself, a stored-evidence refusal as the store's typed error, and the
// size refusal as its typed cause with the sizes a real over-cap session
// carries, which no test session reaches. TestScanRefusalThroughTheHandler
// raises the real size refusal, wrapped as push raises it.
func (c scanRefusalCase) raise(t *testing.T) error {
	t.Helper()
	sources := 0
	for _, set := range []bool{c.TooLarge != nil, c.NotReady != "", c.EvidenceField != "", c.LegacyPosition, c.MissingSession, c.Text != ""} {
		if set {
			sources++
		}
	}
	if sources != 1 {
		t.Fatalf("case %s names %d error sources; name exactly one", c.Name, sources)
	}
	switch {
	case c.TooLarge != nil:
		return fmt.Errorf("redact transcript entries for publication: %w", &push.TooLargeToPublishError{What: "transcript entries", DocumentBytes: c.TooLarge.DocumentBytes, CapBytes: c.TooLarge.CapBytes})
	case c.EvidenceField != "":
		return fmt.Errorf("load publication input from peasant.db before publication: %w; nothing uploaded; run peasant ingest and retry", &ingest.EvidenceIntegrityError{Field: c.EvidenceField})
	case c.LegacyPosition:
		return &ingest.LegacyPositionUnavailableError{}
	case c.MissingSession:
		// The real publication read of a store that does not hold the session.
		_, _, err := push.LoadPublicationInput(t.Context(), newPublishingWorld(t).db, "44445555-6666-4777-8888-9999aaaabbbb")
		if err == nil {
			t.Fatalf("case %s: the store loaded a session it does not hold", c.Name)
		}
		return err
	case c.Text != "":
		return errors.New(c.Text)
	}
	var bundle ingest.PublicationInputBundle
	switch c.NotReady {
	case "unverified-capture":
		bundle = ingest.PublicationInputBundle{Readiness: ingest.PublicationNeedsIngest}
	case "latest-attempt-pending":
		bundle = ingest.PublicationInputBundle{Readiness: ingest.PublicationReady, LatestAttemptPending: true}
	case "missing-model":
		bundle = ingest.PublicationInputBundle{Readiness: ingest.PublicationReady, Entries: []schema.SessionEntry{{Role: schema.RoleAssistant}}}
	case "no-model-reply":
		bundle = ingest.PublicationInputBundle{Readiness: ingest.PublicationReady, Entries: []schema.SessionEntry{{Role: schema.RoleUser}}}
	default:
		t.Fatalf("case %s names unknown notReady %q", c.Name, c.NotReady)
	}
	err := push.ValidatePublicationInput(bundle)
	if err == nil {
		t.Fatalf("case %s: the publication policy accepted the %s bundle", c.Name, c.NotReady)
	}
	return err
}

func (c scanRefusalCase) check(t *testing.T, status int, code, message string) {
	t.Helper()
	if status != c.Status || code != c.Code {
		t.Fatalf("refusal = %d %s, want %d %s; message %q", status, code, c.Status, c.Code, message)
	}
	if c.Message != "" && message != c.Message {
		t.Fatalf("message = %q, want %q", message, c.Message)
	}
	if c.MessageContains != "" && !strings.Contains(message, c.MessageContains) {
		t.Fatalf("message = %q, want it to contain %q", message, c.MessageContains)
	}
}

func TestScanRefusalFixtures(t *testing.T) {
	t.Parallel()
	fixture := loadScanRefusalFixture(t)
	var reached []string
	for _, c := range fixture.Cases {
		if c.Message == "" && c.MessageContains == "" {
			t.Fatalf("case %s pins no message; pin it exactly or by a fragment", c.Name)
		}
		// A case's status is the one the schema declares for its code, so the
		// handler's answer is held to the spec, not only to this fixture.
		if code, err := schema.NewSyncRedactionsErrorCode(c.Code); err == nil {
			if c.Status != code.HTTPStatus() {
				t.Fatalf("case %s pins status %d for %s, but the schema declares %d", c.Name, c.Status, c.Code, code.HTTPStatus())
			}
		} else if c.Code != scanCanceledCode || c.Status != statusClientClosedRequest {
			t.Fatalf("case %s pins %d %s, which is neither a schema code nor the canceled scan at %d", c.Name, c.Status, c.Code, statusClientClosedRequest)
		}
		ctx, cancel := context.WithCancel(t.Context())
		if c.Canceled {
			cancel()
		}
		refusal := scanRefusalFor(ctx, c.raise(t))
		cancel()
		t.Run(c.Name, func(t *testing.T) {
			c.check(t, refusal.status, refusal.code, refusal.message)
		})
		reached = append(reached, refusal.code)
		if fragment, found := fixture.unsayable(c.Line); found {
			t.Errorf("case %s: its line %q carries %q", c.Name, c.Line, fragment)
		}
	}
	// Exact membership: the fixture lists exactly the schema's codes, in the
	// schema's order, then the canceled scan's log-only code; every code is
	// reached by a case, and no case reaches a code the fixture does not list.
	declared := make([]string, 0, len(schema.AllSyncRedactionsErrorCodes)+1)
	for _, code := range schema.AllSyncRedactionsErrorCodes {
		declared = append(declared, code.String())
	}
	declared = append(declared, scanCanceledCode)
	if !slices.Equal(fixture.Codes, declared) {
		t.Fatalf("the fixture lists codes %v, but the schema and server declare %v", fixture.Codes, declared)
	}
	slices.Sort(reached)
	reached = slices.Compact(reached)
	listed := slices.Sorted(slices.Values(fixture.Codes))
	if !slices.Equal(reached, listed) {
		t.Fatalf("the cases reach codes %v, but the fixture lists %v", reached, listed)
	}
	// No client reads exactly the code outside the schema's set; the web
	// parses the rest.
	if !slices.Equal(fixture.Unanswered, []string{scanCanceledCode}) {
		t.Fatalf("the fixture's unanswered codes are %v, want only %s", fixture.Unanswered, scanCanceledCode)
	}
}

// TestScanRefusalThroughTheHandler drives GET /api/v1/sync/redactions through
// the request logger the server installs, over a session the publication path
// really refuses, and reads the answer and the log line.
//
// It stays serial because slog.SetDefault changes process-wide state: the
// default slog logger and, through it, the log package's output and flags.
// Both are put back, so later tests in the package log where they did before.
func TestScanRefusalThroughTheHandler(t *testing.T) {
	fixture := loadScanRefusalFixture(t)
	want := func(name string) scanRefusalCase {
		for _, c := range fixture.Cases {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("%s has no case %s", scanRefusalFixturePath, name)
		return scanRefusalCase{}
	}
	var logs bytes.Buffer
	previous, previousOutput, previousFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() {
		// Restoring the built-in default logger leaves the log package
		// writing to this buffer, so its output and flags are put back too.
		slog.SetDefault(previous)
		log.SetOutput(previousOutput)
		log.SetFlags(previousFlags)
	})

	scan := func(t *testing.T, handler *syncHandler, ctx context.Context) (*httptest.ResponseRecorder, string) {
		t.Helper()
		logs.Reset()
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+defaults.RouteSyncRedactions.String(), handler.handleSyncRedactions)
		response := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id="+testutil.TestSessionUUID, nil)
		requestLogger(mux, mux).ServeHTTP(response, request)
		return response, logs.String()
	}
	refusalOf := func(t *testing.T, response *httptest.ResponseRecorder) (string, string) {
		t.Helper()
		var envelope map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("the refusal is not a JSON error envelope: %v; body %s", err, response.Body)
		}
		if len(envelope) != 2 || envelope["error"] == "" || envelope["code"] == "" {
			t.Fatalf("the refusal is %v, want exactly a nonempty error and code", envelope)
		}
		return envelope["code"], envelope["error"]
	}

	t.Run("a session over the publication cap", func(t *testing.T) {
		hs := newTestXDGHomes(t)
		db := seedSyncDoorSession(t, hs.dbPath(), testutil.TestSessionUUID, filepath.Join(hs.Data, "output"))
		t.Cleanup(func() { _ = db.Close() })
		handler := hs.handler(db, config.BaseConfig())
		// The seeded entries are a few hundred bytes; a smaller cap reaches the
		// real refusal without a session of the real cap's size.
		handler.reviewInputCapBytes = 64
		response, line := scan(t, handler, t.Context())
		code, message := refusalOf(t, response)
		tooLarge := schema.SyncRedactionsErrorTooLargeToPublish
		if response.Code != tooLarge.HTTPStatus() || code != tooLarge.String() {
			t.Fatalf("answer = %d %s, want the schema's %d %s; body %s", response.Code, code, tooLarge.HTTPStatus(), tooLarge, response.Body)
		}
		// The seeded entries are under a tenth of a MiB and over the 64-byte
		// cap, so the size is rounded up rather than printed as the limit.
		if want := "this session is too big to publish: 0.1 MiB, and the limit is 0 MiB. nothing left this computer."; message != want {
			t.Fatalf("message = %q, want %q", message, want)
		}
		if fragment, found := fixture.unsayable(message); found {
			t.Fatalf("message %q carries %q", message, fragment)
		}
		if strings.Contains(response.Body.String(), syncDoorSecret) {
			t.Fatal("the refusal carried transcript content")
		}
		if !strings.Contains(line, "status=422") || !strings.Contains(line, "code=too_large_to_publish") {
			t.Fatalf("the request log line %q does not name the status and code", line)
		}
	})

	t.Run("a client that leaves during the last pass", func(t *testing.T) {
		hs := newTestXDGHomes(t)
		db := seedSyncDoorSession(t, hs.dbPath(), testutil.TestSessionUUID, filepath.Join(hs.Data, "output"))
		t.Cleanup(func() { _ = db.Close() })
		handler := hs.handler(db, config.BaseConfig())
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		detects := 0
		handler.detectReview = func(content string) []redact.Match {
			detects++
			leave()
			return nil
		}
		response, line := scan(t, handler, ctx)
		code, message := refusalOf(t, response)
		c := want("client-left")
		if detects != 1 {
			t.Fatalf("detect ran %d times, want once", detects)
		}
		c.check(t, response.Code, code, message)
		if !strings.Contains(line, "status=499") || !strings.Contains(line, "code=scan_canceled") {
			t.Fatalf("the request log line %q does not name the status and code", line)
		}
	})
}

// clientLeavesFixturePath is the fixture of a client leaving the review scan.
const clientLeavesFixturePath = "testdata/sync_redactions_client_leaves.yaml"

//go:embed testdata/sync_redactions_client_leaves.yaml
var syncRedactionsClientLeavesYAML []byte

// reviewPass names a pass of the review scan the way the client-leaves fixture
// does, and the two points outside every pass where a client can leave.
type reviewPass string

const (
	passEntries  reviewPass = "entries"
	passDocument reviewPass = "document"
	passDetect   reviewPass = "detect"
	// passOther is a redaction call of neither whole document; the seeded
	// session makes none.
	passOther reviewPass = "other"
	// leaveBefore is a client already gone when the scan starts.
	leaveBefore reviewPass = "before"
	// leaveNever is the control: a client that waits for the answer.
	leaveNever reviewPass = "never"
)

type clientLeavesFixture struct {
	RequiredNames []string           `yaml:"requiredNames"`
	Cases         []clientLeavesCase `yaml:"cases"`
}

// clientLeavesCase is a client that leaves the scan at the start of one pass,
// and how far the scan goes after.
type clientLeavesCase struct {
	Name     string       `yaml:"name"`
	Leaves   reviewPass   `yaml:"leaves"`
	Passes   []reviewPass `yaml:"passes"`
	Detected bool         `yaml:"detected"`
	Status   int          `yaml:"status"`
}

// leavingClient stands in for the engine's redactor and detector, and plays a
// client that leaves the scan at the start of one pass: it cancels the
// request's context there, as the server does when the popup gives up, and lets
// that pass finish. It records the passes that start, and counts every call
// from another pass that starts after the client left.
type leavingClient struct {
	mu         sync.Mutex
	leaveIn    reviewPass
	leave      context.CancelFunc
	left       bool
	leftDuring reviewPass
	passes     []reviewPass
	detected   bool
	callsAfter int
}

var _ redact.JSONRedactor = (*leavingClient)(nil)

// passOf names the review pass a redaction call belongs to: the whole entries
// arrive as a list, and the whole transcript content as an object.
func passOf(value any) reviewPass {
	switch value.(type) {
	case []any:
		return passEntries
	case map[string]any:
		return passDocument
	}
	return passOther
}

// goneBefore plays a client that left before the scan started.
func (c *leavingClient) goneBefore() {
	c.left = true
	c.leave()
}

func (c *leavingClient) RedactJSON(value any) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	pass := passOf(value)
	if c.enter(pass) && (len(c.passes) == 0 || c.passes[len(c.passes)-1] != pass) {
		c.passes = append(c.passes, pass)
	}
	return value
}

func (c *leavingClient) detect(string) []redact.Match {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.detected = true
	c.enter(passDetect)
	return nil
}

// enter takes a call from pass and reports whether the pass may run it: the
// first call of the pass the client leaves in cancels the request and runs,
// later calls of that pass run, and a call from any other pass after the
// client left is counted, because it should never have started.
func (c *leavingClient) enter(pass reviewPass) bool {
	if c.left && pass != c.leftDuring {
		c.callsAfter++
		return false
	}
	if !c.left && pass == c.leaveIn {
		c.left, c.leftDuring = true, pass
		c.leave()
	}
	return true
}

// TestReviewScanStopsWithItsClient proves the review scan stops with the
// request it answers: the pass in progress when the client leaves runs to its
// end, and no later pass starts. Each case runs through the handler, so the
// context the passes stop with is the request's own.
func TestReviewScanStopsWithItsClient(t *testing.T) {
	t.Parallel()
	var fixture clientLeavesFixture
	if err := testutil.DecodeNamedFixtureYAML(syncRedactionsClientLeavesYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", clientLeavesFixturePath, err)
	}
	points := []reviewPass{leaveBefore, passEntries, passDocument, passDetect, leaveNever}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if !slices.Contains(points, c.Leaves) {
				t.Fatalf("case %s leaves at %q, which is none of %v", c.Name, c.Leaves, points)
			}
			hs := newTestXDGHomes(t)
			db := seedSyncDoorSession(t, hs.dbPath(), testutil.TestSessionUUID, filepath.Join(hs.Data, "output"))
			t.Cleanup(func() { _ = db.Close() })
			handler := hs.handler(db, config.BaseConfig())
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			client := &leavingClient{leaveIn: c.Leaves, leave: leave}
			if c.Leaves == leaveBefore {
				client.goneBefore()
			}
			handler.redactReview = client
			handler.detectReview = client.detect

			response := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id="+testutil.TestSessionUUID, nil)
			handler.handleSyncRedactions(response, request)

			if response.Code != c.Status {
				t.Fatalf("answer = %d, want %d; body %s", response.Code, c.Status, response.Body)
			}
			if c.Status == statusClientClosedRequest {
				var envelope map[string]string
				if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope["code"] != scanCanceledCode {
					t.Fatalf("the stopped scan answered %s, want code %s", response.Body, scanCanceledCode)
				}
			}
			if !slices.Equal(client.passes, c.Passes) {
				t.Fatalf("passes %v started, want %v", client.passes, c.Passes)
			}
			if client.detected != c.Detected {
				t.Fatalf("detection started = %t, want %t", client.detected, c.Detected)
			}
			if client.callsAfter != 0 {
				t.Fatalf("%d calls from a later pass started after the client left (passes %v)", client.callsAfter, client.passes)
			}
		})
	}
}

// TestScanRefusalKeysASizeRefusalOnItsReason holds a size refusal push raises
// without its sizes to what it is: too large, never a re-index, which cannot
// make a session smaller. With no words, the popup's own line stands.
func TestScanRefusalKeysASizeRefusalOnItsReason(t *testing.T) {
	t.Parallel()
	refusal := scanRefusalFor(context.Background(), &push.NotReadyError{Reason: push.NotReadyTooLargeToPublish})
	tooLarge := schema.SyncRedactionsErrorTooLargeToPublish
	if refusal.status != tooLarge.HTTPStatus() || refusal.code != tooLarge.String() || refusal.message != "" {
		t.Fatalf("refusal = %d %s %q, want %d %s with no words", refusal.status, refusal.code, refusal.message, tooLarge.HTTPStatus(), tooLarge)
	}
}

// TestSyncRedactionsRefusesWithoutAStore answers a scan this server cannot
// run, before any scan, with 503 and no code: the refusal codes name why a
// scan did not finish.
func TestSyncRedactionsRefusesWithoutAStore(t *testing.T) {
	t.Parallel()
	handler := newTestXDGHomes(t).handler(nil, config.BaseConfig())
	response := httptest.NewRecorder()
	handler.handleSyncRedactions(response, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id=44445555-6666-4777-8888-9999aaaabbbb", nil))
	var refusal errorEnvelope
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != http.StatusServiceUnavailable || refusal.Code != "" {
		t.Fatalf("answer = %d %s, want 503 with no code (decode error %v)", response.Code, response.Body, err)
	}
}

// TestSyncRedactionsAnswersAnUnknownSessionNotFound scans a session the real
// store does not hold, through the handler: 404 session_not_found.
func TestSyncRedactionsAnswersAnUnknownSessionNotFound(t *testing.T) {
	t.Parallel()
	handler := newTestXDGHomes(t).handler(newPublishingWorld(t).db, config.BaseConfig())
	response := httptest.NewRecorder()
	handler.handleSyncRedactions(response, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+"?session_id=44445555-6666-4777-8888-9999aaaabbbb", nil))
	var refusal errorEnvelope
	notFound := schema.SyncRedactionsErrorSessionNotFound
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != notFound.HTTPStatus() || refusal.Code != notFound.String() {
		t.Fatalf("answer = %d %s, want %d with code %s (decode error %v)", response.Code, response.Body, notFound.HTTPStatus(), notFound, err)
	}
}

// TestSyncRedactionsRefusesAMalformedSessionID answers an id that is not a
// session id as a bad request before the scan reaches the store: this handler
// has none, so a later check would answer that the store is unavailable.
func TestSyncRedactionsRefusesAMalformedSessionID(t *testing.T) {
	t.Parallel()
	assertRefusedBeforeAnyScan(t, "?session_id=not-a-session", "invalid session_id parameter")
}

// TestSyncRedactionsRefusesAMissingSessionID answers a request that names no
// session as a bad request, before any scan.
func TestSyncRedactionsRefusesAMissingSessionID(t *testing.T) {
	t.Parallel()
	assertRefusedBeforeAnyScan(t, "", "missing session_id parameter")
}

// assertRefusedBeforeAnyScan holds a request the handler refuses before any
// scan to the schema's 400: the message names the parameter, and the answer
// carries no code, because the code set names why a scan did not finish and
// this one never started.
func assertRefusedBeforeAnyScan(t *testing.T, query, wantMessage string) {
	t.Helper()
	handler := newTestXDGHomes(t).handler(nil, config.BaseConfig())
	response := httptest.NewRecorder()
	handler.handleSyncRedactions(response, httptest.NewRequest(http.MethodGet, defaults.RouteSyncRedactions.String()+query, nil))
	var refusal errorEnvelope
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != http.StatusBadRequest || !strings.Contains(refusal.Error, wantMessage) || refusal.Code != "" {
		t.Fatalf("answer = %d %s, want 400 containing %q with no code (decode error %v)", response.Code, response.Body, wantMessage, err)
	}
}
