package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

//go:embed testdata/review_routes.yaml
var reviewRoutesYAML []byte

//go:embed testdata/review_routes.manifest.yaml
var reviewRoutesManifestYAML []byte

// The made-up sessions of the review cases: one, and its subagent session.
const (
	reviewSessionID  = "8c8c8c8c-0000-4000-8000-000000000001"
	reviewSubagentID = "8c8c8c8c-0000-4000-8000-000000000002"
)

type reviewMessage struct {
	Role   schema.Role `yaml:"role"`
	Text   string      `yaml:"text"`
	Tool   string      `yaml:"tool"`
	Output string      `yaml:"output"`
}

// reviewCall is a request of a review case.
type reviewCall string

const (
	callStart  reviewCall = "start"
	callRead   reviewCall = "read"
	callChoose reviewCall = "choose"
	callResult reviewCall = "result"
	callAgent  reviewCall = "agent"
	callImage  reviewCall = "image"
	callFiles  reviewCall = "files"
	callPush   reviewCall = "push"
)

type reviewRouteCase struct {
	Name     string          `yaml:"name"`
	Messages []reviewMessage `yaml:"messages"`
	Subagent []reviewMessage `yaml:"subagent"`
	Steps    []struct {
		Do reviewCall `yaml:"do"`
		// Body is the JSON body. {{group}} is the id of the first item of a group,
		// and {{approval}} the last approval. {{group:n}} is the id of place n of
		// that item, from 0.
		Body string `yaml:"body"`
		// Path is the image, for "image". {{image}} is the one in the review.
		Path    string          `yaml:"path"`
		Grow    []reviewMessage `yaml:"grow"`
		Change  []reviewMessage `yaml:"change"` // all messages, read again
		Prune   bool            `yaml:"prune"`  // the session is pruned and read again
		Status  int             `yaml:"status"`
		Code    string          `yaml:"code"`
		Has     []string        `yaml:"has"`
		HasNot  []string        `yaml:"hasNot"`
		Suggest string          `yaml:"suggest"`
	} `yaml:"steps"`
	// Sent and NotSent are texts in what reached the site; Uploads counts it.
	Uploads int      `yaml:"uploads"`
	Sent    []string `yaml:"sent"`
	NotSent []string `yaml:"notSent"`
	// Settings are texts in the settings file afterwards.
	Settings []string `yaml:"settings"`
}

type reviewWorld struct {
	db        *store.Store
	server    *Server
	village   *testutil.CollectiveVillage
	base      string
	settings  string
	xdg       redact.XDGPaths
	copies    int
	messages  []reviewMessage
	items     map[schema.PrivacyReviewGroup]string
	places    map[string]string
	approvals []string
	image     string
}

func newReviewWorld(t *testing.T, tc reviewRouteCase) *reviewWorld {
	t.Helper()
	hs := newTestXDGHomes(t)
	w := &reviewWorld{db: storetest.OpenForCopies(t), village: testutil.NewCollectiveVillage(t), messages: tc.Messages, settings: filepath.Join(t.TempDir(), "config.yaml"), items: map[schema.PrivacyReviewGroup]string{}}
	w.xdg = redact.XDGPaths{DataHome: hs.Data, ConfigHome: hs.Config, StateHome: hs.State}
	writeSyncDoorCredentials(t, hs.Config, w.village.URL())
	if err := os.WriteFile(w.settings, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.save(t, reviewSessionID, nil, w.messages)
	if len(tc.Subagent) > 0 {
		parent := schema.SessionID(reviewSessionID)
		w.save(t, reviewSubagentID, &parent, tc.Subagent)
	}
	cfg := config.BaseConfig()
	cfg.Output.BasePath = filepath.Join(hs.Data, "peasant-sync")
	w.server = NewServer(hs.config(ServerConfig{Port: 0, Store: w.db, Config: cfg, ConfigPath: w.settings}))
	ctx, cancel := context.WithCancel(context.Background())
	if err := w.server.Listen(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- w.server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	w.base = "http://" + w.server.Addr().String()
	return w
}

func (w *reviewWorld) save(t *testing.T, id schema.SessionID, parent *schema.SessionID, messages []reviewMessage) {
	t.Helper()
	w.copies++
	ingested := int64(1740312400000 + w.copies)
	meta := ingest.NewUnifiedMetadata()
	meta.SessionID, meta.ParentUUID, meta.HostSlug, meta.ModelHarness, meta.Model = id, parent, testutil.TestHostSlug, schema.HarnessClaudeCode, testutil.TestModel
	meta.Timestamp = ingest.TimestampInfo{Start: 1740312000000, End: 1740312360000 + int64(w.copies), Ingested: &ingested}
	meta.Project = ingest.ProjectInfo{Hash: testutil.TestProjectHash, Name: "tools", FilePath: "/srv/tools"}
	meta.Source = ingest.SourceInfo{FilePath: string(id) + ".jsonl", Format: ingest.SourceFormatJSONL}
	var entries []schema.SessionEntry
	for _, m := range messages {
		parentIndex, text := len(entries), testutil.FillImages(m.Text)
		entries = append(entries, schema.SessionEntry{EntryType: schema.EntryTypeText, Role: m.Role, ContentPreview: &text})
		if m.Tool != "" {
			tool, call, input, output := m.Tool, fmt.Sprintf("call-%d", parentIndex), "{}", testutil.FillImages(m.Output)
			entries = append(entries,
				schema.SessionEntry{EntryType: schema.EntryTypeToolUse, Role: schema.RoleAssistant, Depth: 1, ParentIndex: &parentIndex, HasToolUse: true, ToolNamesCSV: &tool, ToolCallID: &call, ToolInput: &input},
				schema.SessionEntry{EntryType: schema.EntryTypeToolResult, Role: schema.RoleUser, Depth: 1, ParentIndex: &parentIndex, ToolCallID: &call, ToolOutput: &output})
		}
	}
	storetest.SaveSessionCopy(t, w.db, meta, fmt.Sprintf("copy-%d", w.copies), entries)
}

func (w *reviewWorld) send(t *testing.T, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	for group, id := range w.items {
		body = strings.ReplaceAll(body, "{{"+string(group)+"}}", id)
	}
	for name, id := range w.places {
		body = strings.ReplaceAll(body, "{{"+name+"}}", id)
	}
	if n := len(w.approvals); n > 0 {
		body = strings.ReplaceAll(body, "{{approval}}", w.approvals[n-1])
	}
	request, err := http.NewRequestWithContext(t.Context(), method, w.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, raw
}

// keep notes the items of a review and checks it against the contract.
func (w *reviewWorld) keep(t *testing.T, raw []byte) {
	t.Helper()
	var review schema.PrivacyReview
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&review); err != nil {
		t.Fatalf("decode the review: %v: %s", err, raw)
	}
	if err := review.Validate(); err != nil {
		t.Fatal(err)
	}
	w.items, w.places = map[schema.PrivacyReviewGroup]string{}, map[string]string{}
	for _, item := range review.Items {
		if w.items[item.Group] == "" {
			w.items[item.Group] = item.ID
			for n, place := range item.Places {
				w.places[fmt.Sprintf("%s:%d", item.Group, n)] = place.ID
			}
		}
		if item.Image != nil {
			w.image = item.Image.ID
		}
	}
}

func TestReviewRoutes(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Cases []reviewRouteCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(reviewRoutesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(reviewRoutesManifestYAML, "review routes")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tc := range fixture.Cases {
		names = append(names, tc.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "review routes"); err != nil {
		t.Fatal(err)
	}
	route := func(pattern schemaroute.Route) string {
		return strings.Replace(pattern.Pattern(), "{sessionId}", reviewSessionID, 1)
	}
	routes := map[reviewCall]struct{ method, path string }{
		callStart:  {http.MethodPost, route(schemaroute.LocalStartPrivacyReview)},
		callRead:   {http.MethodGet, route(schemaroute.LocalGetPrivacyReview)},
		callChoose: {http.MethodPut, route(schemaroute.LocalSetPrivacyReviewChoices)},
		callResult: {http.MethodPost, route(schemaroute.LocalPreparePrivacyReview)},
		callAgent:  {http.MethodPut, route(schemaroute.LocalSetPrivacyReviewAgent)},
		callImage:  {http.MethodGet, route(schemaroute.LocalGetPrivacyReviewImage)},
		callFiles:  {http.MethodGet, route(schemaroute.LocalGetPrivacyReviewFiles)},
		callPush:   {http.MethodPost, defaults.RouteSyncPush.String()},
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newReviewWorld(t, tc)
			for i, step := range tc.Steps {
				if len(step.Grow) > 0 {
					w.messages = append(slices.Clone(w.messages), step.Grow...)
					w.save(t, reviewSessionID, nil, w.messages)
					continue
				}
				if len(step.Change) > 0 {
					w.messages = step.Change
					w.save(t, reviewSessionID, nil, w.messages)
					continue
				}
				if step.Prune {
					if _, err := w.db.PruneSessions(t.Context(), []ingest.SessionID{reviewSessionID}); err != nil {
						t.Fatal(err)
					}
					w.save(t, reviewSessionID, nil, w.messages)
					continue
				}
				if step.Suggest != "" {
					w.suggest(t, step.Suggest)
					continue
				}
				route, ok := routes[step.Do]
				if !ok {
					t.Fatalf("step %d does %q, which is no route", i, step.Do)
				}
				if step.Do == callImage {
					route.path = strings.Replace(route.path, "{imageId}", strings.ReplaceAll(step.Path, "{{image}}", w.image), 1)
				}
				response, raw := w.send(t, route.method, route.path, step.Body)
				if response.StatusCode != step.Status {
					t.Fatalf("step %d, %s, answers %d, want %d: %s", i, step.Do, response.StatusCode, step.Status, raw)
				}
				if step.Code != "" {
					var refusal struct {
						Code  string `json:"code"`
						Error string `json:"error"`
					}
					if err := json.Unmarshal(raw, &refusal); err != nil || refusal.Code != step.Code || refusal.Error == "" {
						t.Fatalf("step %d, %s, is refused with %s, want the code %q", i, step.Do, raw, step.Code)
					}
				}
				for _, text := range step.Has {
					if !bytes.Contains(raw, []byte(text)) {
						t.Errorf("step %d, %s, does not have %q: %s", i, step.Do, text, raw)
					}
				}
				for _, text := range step.HasNot {
					if bytes.Contains(raw, []byte(text)) {
						t.Errorf("step %d, %s, has %q", i, step.Do, text)
					}
				}
				if response.StatusCode != http.StatusOK {
					continue
				}
				if step.Do != callPush && response.Header.Get("Cache-Control") != "no-store" {
					t.Errorf("step %d, %s, can be cached", i, step.Do)
				}
				switch step.Do {
				case callFiles:
					var files schema.PrivacyReviewFiles
					if err := json.Unmarshal(raw, &files); err != nil {
						t.Fatal(err)
					}
					if err := files.Validate(); err != nil {
						t.Fatal(err)
					}
				case callStart, callRead, callChoose:
					w.keep(t, raw)
				case callResult:
					var result schema.PrivacyReviewResult
					if err := json.Unmarshal(raw, &result); err != nil {
						t.Fatal(err)
					}
					w.approvals = append(w.approvals, result.Approval)
				}
			}
			uploads := w.village.Publishes()
			if len(uploads) != tc.Uploads {
				t.Fatalf("%d sessions were sent, want %d", len(uploads), tc.Uploads)
			}
			sent, err := json.Marshal(uploads)
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range tc.Sent {
				if !bytes.Contains(sent, []byte(text)) {
					t.Errorf("%q was not sent: %s", text, sent)
				}
			}
			for _, text := range tc.NotSent {
				if bytes.Contains(sent, []byte(text)) {
					t.Errorf("%q was sent", text)
				}
			}
			saved, err := os.ReadFile(w.settings)
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range tc.Settings {
				if !bytes.Contains(saved, []byte(text)) {
					t.Errorf("the settings do not have %q:\n%s", text, saved)
				}
			}
		})
	}
}

// suggest hands in one suggestion as the command of an agent does, through a
// service of its own on the same store.
func (w *reviewWorld) suggest(t *testing.T, text string) {
	t.Helper()
	service, err := privacyreview.New(w.db, privacyreview.Options{Rules: func() (privacyreview.Rules, error) {
		return privacyreview.Rules{Policy: store.CurrentRedactionPolicy(config.ResolveRedactionPolicy("").Effective, nil, w.xdg)}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.FromAgent(t.Context(), reviewSessionID, string(schema.HarnessCodex), []privacyreview.AgentSuggestion{{Text: text, Reason: "a made-up name"}}); err != nil {
		t.Fatal(err)
	}
}
