package syncjobs

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/jobs.yaml
var jobsYAML []byte

type jobsOp struct {
	Do      string    `yaml:"do"`
	ID      string    `yaml:"id"`
	IDs     []string  `yaml:"ids"`
	Add     []string  `yaml:"add"`
	Done    int64     `yaml:"done"`
	Total   int64     `yaml:"total"`
	Error   string    `yaml:"error"`
	Answers string    `yaml:"answers"`
	Cancels *bool     `yaml:"cancels"`
	Lists   *[]string `yaml:"lists"`
}

type jobsFixture struct {
	RequiredNames []string `yaml:"required_names"`
	Cases         []struct {
		Name string   `yaml:"name"`
		Ops  []jobsOp `yaml:"ops"`
	} `yaml:"cases"`
}

var errorNames = map[string]error{"stopped": ErrStopped, "running": ErrPushRunning, "missing": ErrNotFound}

func loadJobsFixture(t *testing.T) jobsFixture {
	t.Helper()
	var fixture jobsFixture
	decoder := yaml.NewDecoder(strings.NewReader(string(jobsYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode testdata/jobs.yaml: %v", err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	want := slices.Clone(fixture.RequiredNames)
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("testdata/jobs.yaml cases %q differ from its required names %q", names, want)
	}
	return fixture
}

func describe(jobs []schema.SyncJob) []string {
	rows := []string{}
	for _, job := range jobs {
		row := job.SessionID + " " + job.Step.String()
		if job.Bytes != nil {
			row += fmt.Sprintf(" %d/%d", job.Bytes.Done, job.Bytes.Total)
		}
		if job.Collectives != nil {
			for _, id := range job.Collectives.Add {
				row += " +" + string(id)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func TestRegistry(t *testing.T) {
	for _, c := range loadJobsFixture(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			registry := NewRegistry()
			defer registry.Close()
			jobs := map[string]*Job{}
			contexts := map[string]context.Context{}
			var stopping chan error
			for i, op := range c.Ops {
				where := fmt.Sprintf("operation %d (%s %s)", i, op.Do, op.ID)
				var err error
				job := jobs[op.ID]
				bind := func(id string) {
					ctx, release := jobs[id].Bind(context.Background())
					t.Cleanup(release)
					contexts[id] = ctx
				}
				switch op.Do {
				case "push":
					var change *schema.SyncPushCollectives
					if len(op.Add) > 0 {
						change = &schema.SyncPushCollectives{}
						for _, id := range op.Add {
							change.Add = append(change.Add, schema.VillageUUID(id))
						}
					}
					var push *Push
					push, err = registry.StartPush(op.IDs, change)
					if err == nil {
						for _, id := range op.IDs {
							jobs[id] = push.Session(id)
							bind(id)
						}
					}
				case "check":
					jobs[op.ID] = registry.StartCheck(op.ID)
					bind(op.ID)
				case "prepare":
					err = job.Prepare()
				case "upload":
					err = job.UploadStarts(op.Total)
				case "send":
					err = job.UploadSends(op.Done)
				case "rest":
					err = job.UploadRests()
				case "settle":
					job.Settle()
				case "share":
					err = job.Share()
				case "next":
					err = job.Next()
				case "cover":
					job.Cover(op.Done, op.Total)
				case "end":
					job.End()
				case "stop":
					stopping = make(chan error, 1)
					go func() { stopping <- registry.Stop(context.Background(), op.ID) }()
					if op.Error != "" {
						err = <-stopping
					}
				default:
					t.Fatalf("%s: unknown operation", where)
				}
				if want := errorNames[op.Error]; !errors.Is(err, want) || (want == nil && err != nil) {
					t.Fatalf("%s answered %v, want %v", where, err, want)
				}
				switch op.Answers {
				case "":
				case "ended":
					select {
					case err := <-stopping:
						if err != nil {
							t.Fatalf("%s: the stop answered %v", where, err)
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("%s: the stop did not answer", where)
					}
				case "waits":
					select {
					case err := <-stopping:
						t.Fatalf("%s: the stop answered (%v) before the work ended", where, err)
					case <-time.After(30 * time.Millisecond):
					}
				default:
					t.Fatalf("%s: unknown answer %q", where, op.Answers)
				}
				if op.Cancels != nil {
					if op.Answers == "waits" && *op.Cancels {
						<-contexts[op.ID].Done()
					}
					canceled := contexts[op.ID].Err() != nil
					if canceled != *op.Cancels {
						t.Errorf("%s: its context is canceled: %t, want %t", where, canceled, *op.Cancels)
					}
				}
				list := registry.List()
				if err := list.Validate(); err != nil {
					t.Errorf("%s: the list breaks the contract: %v", where, err)
				}
				if op.Lists != nil {
					if got := describe(list.Jobs); !slices.Equal(got, *op.Lists) {
						t.Errorf("%s: the list is %q, want %q", where, got, *op.Lists)
					}
				}
			}
		})
	}
}

// A run without a registry, such as a push from the terminal, has no job.
func TestNilJobAllowsEverything(t *testing.T) {
	var push *Push
	job := push.Session("a")
	ctx, release := job.Bind(context.Background())
	defer release()
	for _, err := range []error{job.Prepare(), job.UploadStarts(1), job.UploadSends(1), job.UploadRests(), job.Share(), job.Next(), ctx.Err()} {
		if err != nil {
			t.Errorf("a run without jobs was refused: %v", err)
		}
	}
	job.Settle()
	job.End()
	push.End()
	if job.Stopped() || job.Arrived() {
		t.Error("a run without jobs reports a stop")
	}
}

// A server that shuts down lets a publish that Village may already hold write
// its answer down, and gives up on it only when it is abandoned.
func TestCloseStopsWhatRuns(t *testing.T) {
	registry := NewRegistry()
	push, err := registry.StartPush([]string{"a", "sent"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, release := push.Session("a").Bind(context.Background())
	defer release()
	sent := push.Session("sent")
	page, leave := context.WithCancel(context.Background())
	work, releaseWork := registry.Detach(page)
	defer releaseWork()
	sentCtx, releaseSent := sent.Bind(work)
	defer releaseSent()
	leave()
	if err := errors.Join(sent.Prepare(), sent.UploadStarts(1), sent.UploadSends(1)); err != nil {
		t.Fatal(err)
	}
	registry.Close()
	<-ctx.Done()
	if sentCtx.Err() != nil {
		t.Error("a publish that waits for its answer was canceled when its page left or the registry closed")
	}
	registry.Abandon()
	<-sentCtx.Done()
	if _, err := registry.StartPush([]string{"b"}, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("a closed registry answered %v, want ErrClosed", err)
	}
}
