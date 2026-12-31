package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/syncjobs"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// heldPublish is one publish that Village has whole and has not answered.
type heldPublish struct {
	world *publishingWorld
	// answer lets Village answer.
	answer func()
	// leave closes the page that sent the publish.
	leave context.CancelFunc
	// gone is closed when that page's request has ended.
	gone chan struct{}
}

func holdPublish(t *testing.T, w *publishingWorld, sessionID string, add ...string) *heldPublish {
	t.Helper()
	w.scan(t, sessionID)
	arrived, answered := make(chan struct{}, 1), make(chan struct{})
	w.village.OnPublish(func(schema.SessionID) {
		arrived <- struct{}{}
		<-answered
	})
	push := schema.SyncPushRequest{SessionIDs: []string{sessionID}, Collectives: &schema.SyncPushCollectives{}}
	for _, alias := range add {
		push.Collectives.Add = append(push.Collectives.Add, publishingCollectives[alias].ID)
	}
	body, err := json.Marshal(push)
	if err != nil {
		t.Fatal(err)
	}
	ctx, leave := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, w.baseURL+defaults.RouteSyncPush.String(), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	held := &heldPublish{world: w, answer: sync.OnceFunc(func() { close(answered) }), leave: leave, gone: make(chan struct{})}
	t.Cleanup(leave)
	t.Cleanup(held.answer)
	go func() {
		defer close(held.gone)
		if response, err := http.DefaultClient.Do(request); err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-arrived:
	case <-time.After(30 * time.Second):
		t.Fatal("the publish did not reach Village")
	}
	return held
}

func (w *publishingWorld) jobs(t *testing.T) []schema.SyncJob {
	t.Helper()
	var response schema.SyncJobsResponse
	w.decode(t, http.MethodGet, schemaroute.LocalListSyncJobs.Pattern(), &response)
	return response.Jobs
}

func (w *publishingWorld) waitForJobs(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); len(w.jobs(t)) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still running: %+v", w.jobs(t))
		}
	}
}

// cancelJob stops a job and returns the status and body once the server answers.
func (w *publishingWorld) cancelJob(t *testing.T, sessionID string) (int, []byte) {
	t.Helper()
	path, err := schemaroute.LocalCancelSyncJobPath(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, w.baseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(response.Body); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body.Bytes()
}

// published reads whether this computer holds a receipt for the session.
func (w *publishingWorld) published(t *testing.T, sessionID string) bool {
	t.Helper()
	var response schema.LocalPublicationsResponse
	w.decode(t, http.MethodGet, defaults.RoutePublications.String()+"?sessionIds="+sessionID, &response)
	if len(response.Publications) != 1 {
		t.Fatalf("publications = %+v, want one row", response.Publications)
	}
	return response.Publications[0].State != schema.LocalPublicationUnpublished
}

// A publish belongs to the server. Any page can find it after its own page
// closed, and it finishes, its collective step included.
func TestSyncPushGoesOnWhenItsPageLeaves(t *testing.T) {
	w := newPublishingWorld(t)
	held := holdPublish(t, w, outsideSessionID, "platform")
	held.leave()
	<-held.gone

	jobs := w.jobs(t)
	if len(jobs) != 1 || jobs[0].SessionID != outsideSessionID || jobs[0].Step != schema.SyncJobStepConfirming {
		t.Fatalf("jobs = %+v, want the publish waiting for Village's answer", jobs)
	}
	if c := jobs[0].Collectives; c == nil || !slices.Equal(c.Add, []schema.VillageUUID{publishingCollectives["platform"].ID}) {
		t.Errorf("collectives = %+v, want the ones the push asked for", c)
	}

	w.scan(t, insideSessionID)
	status, body := w.request(t, http.MethodPost, defaults.RouteSyncPush.String(), schema.SyncPushRequest{SessionIDs: []string{insideSessionID, outsideSessionID}})
	decodeRefusal(t, status, body, http.StatusConflict, schema.SyncJobErrorPushRunning.String())

	held.answer()
	w.waitForJobs(t)
	if !w.published(t, outsideSessionID) {
		t.Error("the publish did not finish after its page left")
	}
	if w.published(t, insideSessionID) {
		t.Error("the refused push published a session")
	}
	if got := w.village.Audience(outsideSessionID)[publishingCollectives["platform"].ID]; got != schema.VillageShareStatusApproved {
		t.Errorf("the collective holds the transcript as %q, want approved", got)
	}
}

// A stop that comes when Village has the whole request answers only when the
// answer is written down, so the page can then read that it was published.
func TestSyncJobStopWaitsForVillagesAnswer(t *testing.T) {
	w := newPublishingWorld(t)
	held := holdPublish(t, w, outsideSessionID, "platform")
	type answer struct {
		status int
		body   []byte
	}
	stopped := make(chan answer, 1)
	go func() {
		status, body := w.cancelJob(t, outsideSessionID)
		stopped <- answer{status, body}
	}()
	select {
	case got := <-stopped:
		t.Fatalf("the stop answered %d %s while Village had not", got.status, got.body)
	case <-time.After(100 * time.Millisecond):
	}
	held.answer()
	if got := <-stopped; got.status != http.StatusNoContent {
		t.Fatalf("the stop answered %d %s, want 204", got.status, got.body)
	}
	if !w.published(t, outsideSessionID) {
		t.Error("the stop answered before the receipt was saved")
	}
	<-held.gone
	if audience := w.village.Audience(outsideSessionID); len(audience) != 0 {
		t.Errorf("the stopped publish was shared all the same: %v", audience)
	}
}

func TestSyncJobStopWithNothingRunning(t *testing.T) {
	w := newPublishingWorld(t)
	if jobs := w.jobs(t); len(jobs) != 0 {
		t.Errorf("jobs = %+v, want none", jobs)
	}
	status, body := w.cancelJob(t, outsideSessionID)
	decodeRefusal(t, status, body, http.StatusNotFound, schema.SyncJobErrorNotFound.String())
}

// The server shuts down with a publish whose page left. It saves the answer
// Village gives before it lets the store close.
func TestServerShutdownSavesAPublishInFlight(t *testing.T) {
	w := newPublishingWorld(t)
	held := holdPublish(t, w, outsideSessionID)
	held.leave()
	<-held.gone
	done := make(chan error, 1)
	go func() { done <- w.stop() }()
	select {
	case err := <-done:
		t.Fatalf("the server stopped (%v) under a publish that waits for its answer", err)
	case <-time.After(100 * time.Millisecond):
	}
	held.answer()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	receipts, err := w.db.SessionPublications(context.Background(), w.village.URL(), testVillageUserID(t, w), []string{outsideSessionID})
	if err != nil {
		t.Fatal(err)
	}
	if _, saved := receipts[outsideSessionID]; !saved {
		t.Error("the server stopped without the receipt of a transcript Village holds")
	}
}

func testVillageUserID(t *testing.T, w *publishingWorld) string {
	t.Helper()
	handler := &syncHandler{configHome: w.hs.Config}
	creds, err := handler.credentials()
	if err != nil {
		t.Fatal(err)
	}
	return creds.UserID
}

// firstPass is a redactor that changes nothing and says when its first call comes.
type firstPass struct {
	once  sync.Once
	comes func()
}

func (f *firstPass) RedactJSON(value any) any {
	f.once.Do(f.comes)
	return value
}

// A privacy check is listed while it scans, with how much there is to read from
// its first pass on and how much of it is done, and a stop ends it before its
// next pass.
func TestPrivacyCheckIsListedAndStopped(t *testing.T) {
	w := newPublishingWorld(t)
	registry := syncjobs.NewRegistry()
	var atStart, during []schema.SyncJob
	detected := 0
	handler := &syncHandler{store: w.db, config: newLiveConfig(config.BaseConfig()), configHome: w.hs.Config, dataHome: w.hs.Data, stateHome: w.hs.State, jobs: registry,
		redactReview: &firstPass{comes: func() { atStart = registry.List().Jobs }},
		detectReview: func(string) []redact.Match {
			detected++
			during = registry.List().Jobs
			if err := registry.Stop(context.Background(), outsideSessionID); err != nil {
				t.Errorf("stop the check: %v", err)
			}
			return nil
		}}
	path := defaults.RouteSyncRedactions.String() + "?session_id=" + outsideSessionID
	recorder := httptest.NewRecorder()
	handler.handleSyncRedactions(recorder, httptest.NewRequest(http.MethodGet, path, nil))

	if detected != 1 || len(during) != 1 || during[0].Step != schema.SyncJobStepChecking {
		t.Fatalf("while it scanned, jobs = %+v, want the check", during)
	}
	if len(atStart) != 1 || atStart[0].Bytes == nil || atStart[0].Bytes.Done != 0 || atStart[0].Bytes.Total <= 0 {
		t.Fatalf("as the first pass started, jobs = %+v, want the check with nothing read of a known total", atStart)
	}
	if b := during[0].Bytes; b == nil || b.Done <= 0 || b.Done >= b.Total {
		t.Errorf("bytes = %+v, want the first two passes done and the last one left", b)
	}
	if recorder.Code != statusClientClosedRequest {
		t.Errorf("the stopped check answered %d %s", recorder.Code, recorder.Body)
	}
	if left := registry.List().Jobs; len(left) != 0 {
		t.Errorf("the check left %+v running", left)
	}
	if err := registry.Stop(context.Background(), outsideSessionID); !errors.Is(err, syncjobs.ErrNotFound) {
		t.Errorf("a finished check answered a stop with %v", err)
	}
}
