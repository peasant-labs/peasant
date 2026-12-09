package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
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
	RequiredNames []string          `yaml:"requiredNames"`
	Cases         []scanRefusalCase `yaml:"cases"`
}

// scanRefusalCase raises one failure of the review scan (exactly one of the
// error fields) and names the refusal the handler writes for it. Line is the
// popup's line, which the web test reads.
type scanRefusalCase struct {
	Name     string `yaml:"name"`
	TooLarge *struct {
		DocumentBytes int `yaml:"documentBytes"`
		CapBytes      int `yaml:"capBytes"`
	} `yaml:"tooLarge"`
	NotReady        string `yaml:"notReady"`
	EvidenceField   string `yaml:"evidenceField"`
	LegacyPosition  bool   `yaml:"legacyPosition"`
	Text            string `yaml:"text"`
	Canceled        bool   `yaml:"canceled"`
	Status          int    `yaml:"status"`
	Code            string `yaml:"code"`
	Message         string `yaml:"message"`
	MessageContains string `yaml:"messageContains"`
	Line            string `yaml:"line"`
}

func loadScanRefusalFixture(t *testing.T) scanRefusalFixture {
	t.Helper()
	var fixture scanRefusalFixture
	if err := testutil.DecodeNamedFixtureYAML(syncRedactionsRefusalsYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", scanRefusalFixturePath, err)
	}
	return fixture
}

// raise builds the case's error the way the publication path raises it. The
// size refusal is built with the sizes a real over-cap session carries, which
// no test session reaches; TestScanRefusalThroughTheHandler raises the real one.
func (c scanRefusalCase) raise(t *testing.T) error {
	t.Helper()
	sources := 0
	for _, set := range []bool{c.TooLarge != nil, c.NotReady != "", c.EvidenceField != "", c.LegacyPosition, c.Text != ""} {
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
		ctx, cancel := context.WithCancel(t.Context())
		if c.Canceled {
			cancel()
		}
		refusal := scanRefusalFor(ctx, c.raise(t))
		cancel()
		t.Run(c.Name, func(t *testing.T) {
			c.check(t, refusal.status, refusal.code.String(), refusal.message)
		})
		reached = append(reached, refusal.code.String())
	}
	// Exact membership: every code is reached by a case, and no case reaches a
	// code the fixture does not list.
	slices.Sort(reached)
	reached = slices.Compact(reached)
	listed := slices.Sorted(slices.Values(fixture.Codes))
	if !slices.Equal(reached, listed) {
		t.Fatalf("the cases reach codes %v, but the fixture lists %v", reached, listed)
	}
	for _, code := range fixture.Unanswered {
		if !slices.Contains(fixture.Codes, code) {
			t.Fatalf("unanswered code %q is not a listed code", code)
		}
	}
}

// TestScanRefusalThroughTheHandler drives GET /api/v1/sync/redactions through
// the request logger the server installs, over a session the publication path
// really refuses, and reads the answer and the log line.
//
// It stays serial because slog.SetDefault changes process-wide state.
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
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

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
		c := want("entries-over-the-cap")
		if response.Code != c.Status || code != c.Code {
			t.Fatalf("answer = %d %s, want %d %s; body %s", response.Code, code, c.Status, c.Code, response.Body)
		}
		if !strings.HasPrefix(message, "this session is too big to publish: ") || !strings.HasSuffix(message, ", and the limit is 0 MiB. nothing left this computer.") {
			t.Fatalf("message = %q, want the size-and-limit line", message)
		}
		for _, internal := range []string{"document", "materializes", "bytes", "push"} {
			if strings.Contains(message, internal) {
				t.Fatalf("message %q carries the internal wording %q", message, internal)
			}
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

	t.Run("a client that left before the scan", func(t *testing.T) {
		hs := newTestXDGHomes(t)
		db := seedSyncDoorSession(t, hs.dbPath(), testutil.TestSessionUUID, filepath.Join(hs.Data, "output"))
		t.Cleanup(func() { _ = db.Close() })
		handler := hs.handler(db, config.BaseConfig())
		handler.detectReview = func(string) []redact.Match {
			t.Fatal("detect ran for a client that had left")
			return nil
		}
		ctx, leave := context.WithCancel(t.Context())
		leave()
		response, line := scan(t, handler, ctx)
		code, message := refusalOf(t, response)
		want("client-left").check(t, response.Code, code, message)
		if !strings.Contains(line, "code=scan_canceled") {
			t.Fatalf("the request log line %q does not name the code", line)
		}
	})
}

// leavingRedactor stands in for the engine. During the whole-entries pass it
// plays the client leaving: it cancels the scan's context, as the server does
// when the popup gives up, then finishes the pass. It counts every call that
// starts after that, from any later pass.
type leavingRedactor struct {
	mu         sync.Mutex
	leave      context.CancelFunc
	left       bool
	callsAfter int
	passes     []string
}

var _ redact.JSONRedactor = (*leavingRedactor)(nil)

func (r *leavingRedactor) RedactJSON(value any) any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.left {
		r.callsAfter++
		return value
	}
	switch value.(type) {
	case []any:
		r.passes = append(r.passes, "entries")
		r.left = true
		r.leave()
	case map[string]any:
		r.passes = append(r.passes, "document")
	}
	return value
}

// TestReviewScanStopsAfterThePassItIsIn proves the review scan stops with its
// client: the pass in progress when the context ends runs to its end, and no
// later pass starts.
func TestReviewScanStopsAfterThePassItIsIn(t *testing.T) {
	t.Parallel()
	hs := newTestXDGHomes(t)
	db := seedSyncDoorSession(t, hs.dbPath(), testutil.TestSessionUUID, filepath.Join(hs.Data, "output"))
	t.Cleanup(func() { _ = db.Close() })
	handler := hs.handler(db, config.BaseConfig())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	redactor := &leavingRedactor{leave: cancel}

	_, err := handler.readReviewDocument(ctx, testutil.TestSessionUUID, redactor)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("readReviewDocument = %v, want the scan to stop with its context", err)
	}
	if !redactor.left {
		t.Fatalf("the whole-entries pass never ran (passes %v); the scan did not reach the pass this test stops in", redactor.passes)
	}
	if redactor.callsAfter != 0 {
		t.Fatalf("%d redaction calls started after the client left; no later pass may start", redactor.callsAfter)
	}
	if got := scanRefusalFor(ctx, err); got.code != scanRefusalCanceled {
		t.Fatalf("the stopped scan is refused as %s, want %s", got.code, scanRefusalCanceled)
	}

	// The control: with the client still there, the same redactor sees the
	// later passes, so the assertion above is not vacuous.
	control := &leavingRedactor{leave: func() {}}
	if _, err := handler.readReviewDocument(t.Context(), testutil.TestSessionUUID, control); err != nil {
		t.Fatalf("the control scan failed: %v", err)
	}
	if control.callsAfter == 0 {
		t.Fatalf("the control scan made no call after the whole-entries pass (passes %v); the later passes are not observed", control.passes)
	}
}
