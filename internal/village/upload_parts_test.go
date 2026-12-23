package village_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
)

//go:embed testdata/upload_parts.yaml
var uploadPartsYAML []byte

type uploadPartsAnswer struct {
	To   string `yaml:"to"`
	With string `yaml:"with"`
}

type uploadPartsCase struct {
	Name      string              `yaml:"name"`
	Small     bool                `yaml:"small"`
	Publishes int                 `yaml:"publishes"`
	Answers   []uploadPartsAnswer `yaml:"answers"`
	Refuse    string              `yaml:"refuse"`
	Cancel    string              `yaml:"cancel"`
	Requests  []string            `yaml:"requests"`
	Error     string              `yaml:"error"`
	Unsettled bool                `yaml:"unsettled"`
}

const (
	answerDrop    = "drop"
	answerSucceed = "ok"
	errorCanceled = "canceled"
	refusePublish = "publish"
	fakePartBytes = 4 << 20
	fakeUploadID  = "5b0f7d1e-6a53-4c51-9f38-0d6f2a1c7e44"
)

// scriptedVillage serves both ways to publish and answers as the case says. It
// keeps the parts it got, so the test can compare what was published with what
// was sent.
type scriptedVillage struct {
	t       *testing.T
	receipt []byte
	// cancelIn is the request during which cancel runs.
	cancelIn string
	cancel   context.CancelFunc

	mu        sync.Mutex
	answers   []uploadPartsAnswer
	requests  []string
	sizes     schema.VillageTranscriptUploadRequest
	parts     map[int][]byte
	published [][]byte
}

func (v *scriptedVillage) routes() http.Handler {
	mux := http.NewServeMux()
	handle := func(route schemaroute.Route, name func(*http.Request) string, succeed func(http.ResponseWriter, *http.Request, []byte)) {
		mux.HandleFunc(route.Method().String()+" "+route.Pattern(), func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return // the caller ended the request, so Village never had it whole
			}
			if r.Header.Get("Authorization") != "Bearer "+testAPIKey {
				v.t.Errorf("%s %s came without the session", r.Method, r.URL.Path)
			}
			v.mu.Lock()
			defer v.mu.Unlock()
			request := name(r)
			v.requests = append(v.requests, request)
			if request == v.cancelIn {
				v.cancel()
				<-r.Context().Done()
				return
			}
			at := slices.IndexFunc(v.answers, func(a uploadPartsAnswer) bool { return a.To == request })
			if at < 0 {
				succeed(w, r, body)
				return
			}
			with := v.answers[at].With
			v.answers = slices.Delete(v.answers, at, at+1)
			if with == answerSucceed {
				succeed(w, r, body)
				return
			}
			if with == answerDrop {
				resetConnection(v.t, w)
				return
			}
			status, err := strconv.Atoi(with)
			if err != nil {
				v.t.Errorf("unknown answer %q", with)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":"scripted"}`)
		})
	}
	named := func(name string) func(*http.Request) string { return func(*http.Request) string { return name } }
	publish := func(w http.ResponseWriter, documents []byte) {
		v.published = append(v.published, documents)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(v.receipt)
	}
	handle(schemaroute.VillagePublishTranscript, named("whole"), func(w http.ResponseWriter, _ *http.Request, _ []byte) { publish(w, nil) })
	handle(schemaroute.VillageStartTranscriptUpload, named("start"), func(w http.ResponseWriter, _ *http.Request, body []byte) {
		v.parts = map[int][]byte{}
		if err := json.Unmarshal(body, &v.sizes); err != nil || v.sizes.Validate() != nil {
			v.t.Errorf("start body %s is not a valid request", body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"uploadId":%q,"partBytes":%d}`, fakeUploadID, fakePartBytes)
	})
	handle(schemaroute.VillagePutTranscriptUploadPart, func(r *http.Request) string { return "part " + r.PathValue("number") }, func(w http.ResponseWriter, r *http.Request, body []byte) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil || r.PathValue("id") != fakeUploadID || r.Header.Get("Content-Type") != "application/octet-stream" {
			v.t.Errorf("part request %s with %q is malformed", r.URL.Path, r.Header.Get("Content-Type"))
		}
		v.parts[number] = body
		w.WriteHeader(http.StatusNoContent)
	})
	handle(schemaroute.VillageCompleteTranscriptUpload, named("complete"), func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		var documents []byte
		for number := 1; v.parts[number] != nil; number++ {
			documents = append(documents, v.parts[number]...)
		}
		publish(w, documents)
	})
	handle(schemaroute.VillageCancelTranscriptUpload, named("cancel"), func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.WriteHeader(http.StatusNoContent) })
	return mux
}

// partsProgress ends the publish where the case says and checks the count.
type partsProgress struct {
	refuse          string
	total, part     int64
	done, published int64
	broken          string
}

func (p *partsProgress) UploadStarts(total, part int64) error {
	p.total, p.part, p.done = total, part, 0
	return nil
}

func (p *partsProgress) UploadSends(done int64) error {
	if done > p.total {
		p.broken = "the count passed the total"
	}
	if p.refuse == "part 2" && p.part > 0 && done > p.part {
		return errUploadRefused
	}
	p.done = done
	return nil
}

func (p *partsProgress) UploadPublishes() error {
	if p.refuse == refusePublish {
		return errUploadRefused
	}
	p.published++
	return nil
}

func (p *partsProgress) UploadRests(kept int64) error {
	if kept > p.done || (p.part > 0 && kept%p.part != 0 && kept != p.total) {
		p.broken = fmt.Sprintf("%d bytes were kept of %d sent, which is not a whole number of parts", kept, p.done)
	}
	return nil
}

func TestPublishSendsLargeTranscriptsInParts(t *testing.T) {
	var fixture struct {
		RequiredNames []string          `yaml:"requiredNames"`
		Cases         []uploadPartsCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(uploadPartsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			request := publishRetryRequest(t)
			receipt, err := testutil.AuthoritativePublishReceiptFromRequest(request, true)
			if err != nil {
				t.Fatal(err)
			}
			fake := &scriptedVillage{t: t, receipt: receipt, answers: slices.Clone(c.Answers), cancelIn: c.Cancel}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fake.cancel = cancel
			server := httptest.NewServer(fake.routes())
			defer server.Close()
			var sleeps []time.Duration
			client := village.NewVillageClient(server.URL, testAPIKey, nil)
			client.SetRetryPolicy(recordingRetryPolicy(&sleeps))
			transcript := strings.Repeat("session ", 9<<20/8)
			if c.Small {
				transcript = "session"
			}
			progress := &partsProgress{refuse: c.Refuse}
			for range max(c.Publishes, 1) {
				_, _, err = client.PublishAuthoritative(village.ContextWithUploadProgress(ctx, progress), request, strings.NewReader(transcript), "session.json")
			}
			switch {
			case c.Error == "" && err != nil:
				t.Fatalf("the publish failed: %v", err)
			case c.Error == uploadErrorRefused && !errors.Is(err, errUploadRefused):
				t.Fatalf("the publish ended with %v, want the caller's refusal", err)
			case c.Error == errorCanceled:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("the publish ended with %v, want the end of its context", err)
				}
			case c.Error != "" && c.Error != uploadErrorRefused && (err == nil || !strings.Contains(err.Error(), c.Error)):
				t.Fatalf("the publish ended with %v, want %q", err, c.Error)
			}
			if got := village.PublishUnsettled(err); got != c.Unsettled {
				t.Errorf("%v leaves open whether Village published: %t, want %t", err, got, c.Unsettled)
			}
			server.Close()
			if !slices.Equal(fake.requests, c.Requests) {
				t.Fatalf("Village got %q, want %q", fake.requests, c.Requests)
			}
			if len(fake.answers) != 0 {
				t.Fatalf("the case scripts answers nobody asked for: %v", fake.answers)
			}
			if progress.broken != "" {
				t.Fatal(progress.broken)
			}
			if c.Error == "" && progress.published == 0 {
				t.Fatal("the publish reached Village without saying so first")
			}
			for _, documents := range fake.published {
				if documents == nil {
					continue
				}
				metadata, content := documents[:fake.sizes.MetadataBytes], documents[fake.sizes.MetadataBytes:]
				if _, err := schema.DecodeAuthoritativePublishMetadataRaw(metadata); err != nil {
					t.Errorf("the published metadata is not the request: %v", err)
				}
				if string(content) != transcript {
					t.Errorf("the published transcript has %d bytes and is not the one that was sent (%d)", len(content), len(transcript))
				}
				if progress.total != int64(len(documents)) || progress.part != fakePartBytes || progress.done != progress.total {
					t.Errorf("the publish counted %d of %d in parts of %d, want all %d in parts of %d", progress.done, progress.total, progress.part, len(documents), fakePartBytes)
				}
			}
		})
	}
}
