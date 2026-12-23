package village_test

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
)

//go:embed testdata/upload_progress.yaml
var uploadProgressYAML []byte

type uploadProgressCase struct {
	Name      string `yaml:"name"`
	Refuse    string `yaml:"refuse"`
	Failures  int64  `yaml:"failures"`
	Whole     int64  `yaml:"whole"`
	Tries     int    `yaml:"tries"`
	Error     string `yaml:"error"`
	Unsettled bool   `yaml:"unsettled"`
}

const (
	refuseStarts = "starts"
	refuseRests  = "rests"

	uploadErrorRefused = "refused"
	uploadErrorVillage = "village"
)

var errUploadRefused = errors.New("the test ended this publish")

// recordingProgress records one publish and refuses where the case says.
type recordingProgress struct {
	mu     sync.Mutex
	refuse string
	tries  int
	total  int64
	done   int64
	broken string
	// published is the try that was last allowed to finish.
	published int
}

func (p *recordingProgress) UploadStarts(total, _ int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refuse == refuseStarts && p.tries == 1 {
		return errUploadRefused
	}
	p.tries, p.total, p.done = p.tries+1, total, 0
	return nil
}

func (p *recordingProgress) UploadSends(done int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if done <= p.done || done > p.total {
		p.broken = "the count did not grow toward the total"
	}
	p.done = done
	return nil
}

func (p *recordingProgress) UploadPublishes() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refuse == refusePublish {
		return errUploadRefused
	}
	p.published = p.tries
	return nil
}

func (p *recordingProgress) UploadRests(int64) error {
	if p.refuse == refuseRests {
		return errUploadRefused
	}
	return nil
}

func TestPublishReportsItsProgressAndCanBeEnded(t *testing.T) {
	var fixture struct {
		RequiredNames []string             `yaml:"requiredNames"`
		Cases         []uploadProgressCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(uploadProgressYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			request := publishRetryRequest(t)
			receipt, err := testutil.AuthoritativePublishReceiptFromRequest(request, true)
			if err != nil {
				t.Fatal(err)
			}
			var whole atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return
				}
				if whole.Add(1) <= c.Failures {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(receipt)
			}))
			defer server.Close()

			progress := &recordingProgress{refuse: c.Refuse}
			var sleeps []time.Duration
			client := village.NewVillageClient(server.URL, testAPIKey, nil)
			client.SetRetryPolicy(recordingRetryPolicy(&sleeps))
			// Larger than one read of the connection, so the count moves in steps.
			transcript := strings.Repeat("a", 1<<20)
			_, _, err = client.PublishAuthoritative(village.ContextWithUploadProgress(context.Background(), progress), request, strings.NewReader(transcript), "session.json")

			got := ""
			switch {
			case errors.Is(err, errUploadRefused):
				got = uploadErrorRefused
			case err != nil && strings.Contains(err.Error(), "503"):
				got = uploadErrorVillage
			case err != nil:
				got = err.Error()
			}
			if got != c.Error {
				t.Errorf("the publish ended with %q (%v), want %q", got, err, c.Error)
			}
			if got := village.PublishUnsettled(err); got != c.Unsettled {
				t.Errorf("%v leaves open whether Village published: %t, want %t", err, got, c.Unsettled)
			}
			server.Close() // waits for the handlers, so the count is final
			if whole.Load() != c.Whole || progress.tries != c.Tries {
				t.Errorf("Village got %d whole requests in %d tries, want %d in %d", whole.Load(), progress.tries, c.Whole, c.Tries)
			}
			if progress.broken != "" {
				t.Error(progress.broken)
			}
			if c.Error == "" && (progress.published != progress.tries || progress.done == 0 || progress.total <= int64(len(transcript))) {
				t.Errorf("counted %d of %d bytes for a transcript of %d", progress.done, progress.total, len(transcript))
			}
		})
	}
}
