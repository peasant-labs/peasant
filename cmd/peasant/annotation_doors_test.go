package main

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/annotation_doors.yaml
var annotationDoorsYAML []byte

type annotationDoorsFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Stored        []struct {
		Type      string `yaml:"type"`
		Annotator string `yaml:"annotator"`
		Value     string `yaml:"value"`
		Reason    string `yaml:"reason"`
		Local     bool   `yaml:"local"`
	} `yaml:"stored"`
	Published []string `yaml:"published"`
	Hidden    []string `yaml:"hidden"`
	Cases     []struct {
		Name  string         `yaml:"name"`
		Doors []audienceDoor `yaml:"doors"`
	} `yaml:"cases"`
	RequiredFailures []string `yaml:"requiredFailures"`
	Failures         []struct {
		Name           string         `yaml:"name"`
		Doors          []audienceDoor `yaml:"doors"`
		UnusableRecord bool           `yaml:"unusableRecord"`
		SiteRefuses    bool           `yaml:"siteRefuses"`
		SiteFailsEach  bool           `yaml:"siteFailsEach"`
		Says           string         `yaml:"says"`
	} `yaml:"failures"`
}

func loadAnnotationDoorsFixture(t *testing.T) annotationDoorsFixture {
	t.Helper()
	var fixture annotationDoorsFixture
	if err := testutil.DecodeFixtureYAML(annotationDoorsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "annotation doors"); err != nil {
		t.Fatal(err)
	}
	names = nil
	for _, c := range fixture.Failures {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredFailures}, names, "annotation failures"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// annotationVillage keeps annotations by content hash as the site does, and
// leaves every other request to the audience village.
type annotationVillage struct {
	mu       sync.Mutex
	held     map[string]schema.AnnotationPushItem
	requests []string
	// refuse answers an upload with an error, and failEach reports an error
	// for each annotation in it.
	refuse, failEach bool
}

func newAnnotationVillage(t *testing.T) (*annotationVillage, *httptest.Server) {
	t.Helper()
	v := &annotationVillage{held: map[string]schema.AnnotationPushItem{}}
	rest := newAudienceVillage(t).server.Config.Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/annotations") {
			rest.ServeHTTP(w, r)
			return
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		if r.Method == http.MethodGet {
			var hashes []string
			for hash := range v.held {
				hashes = append(hashes, hash)
			}
			_ = json.NewEncoder(w).Encode(schema.NewAnnotationManifestResponse(hashes))
			return
		}
		body, err := io.ReadAll(r.Body)
		var request schema.AnnotationPushRequest
		if err == nil {
			err = json.Unmarshal(body, &request)
		}
		if err != nil {
			t.Error(err)
		}
		v.requests = append(v.requests, string(body))
		if v.refuse {
			http.Error(w, "made-up failure", http.StatusBadRequest)
			return
		}
		if v.failEach {
			response := schema.AnnotationPushResponse{Errors: len(request.Annotations)}
			for _, item := range request.Annotations {
				response.Results = append(response.Results, schema.AnnotationPushResult{ContentHash: item.ContentHash, Status: schema.PushStatusError, Error: "made-up failure"})
			}
			_ = json.NewEncoder(w).Encode(response)
			return
		}
		for _, item := range request.Annotations {
			v.held[item.ContentHash] = item
		}
		for _, hash := range request.Retractions {
			delete(v.held, hash)
		}
		_ = json.NewEncoder(w).Encode(schema.AnnotationPushResponse{Created: len(request.Annotations)})
	}))
	t.Cleanup(server.Close)
	return v, server
}

func (v *annotationVillage) snapshot() (held, requests []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, item := range v.held {
		reason := ""
		if item.Reason != nil {
			reason = *item.Reason
		}
		held = append(held, item.Value+" | "+reason)
	}
	slices.Sort(held)
	return held, slices.Clone(v.requests)
}

// seedAnnotationDoors stores the fixture's annotations on one session, and
// puts on the site what a version before the redaction published of them.
func seedAnnotationDoors(t *testing.T, fixture annotationDoorsFixture, settings string) (*annotationVillage, *audienceDoors) {
	t.Helper()
	dir := t.TempDir()
	village, server := newAnnotationVillage(t)
	writeTestCredentialsFor(t, dir, server.URL)
	seedUploadableSession(t, dir, audienceSessionID)
	seedEntryCarrying(t, dir, audienceSessionID, "a session about birds")
	doors := startAudienceDoors(t, dir, writeCfg(t, dir, "annotations.yaml", "version: 1\noutput:\n  basePath: "+filepath.Join(dir, "peasant-sync")+"\n"+settings))
	session := audienceSessionID
	for _, stored := range fixture.Stored {
		annotator, err := doors.db.GetAnnotatorIDByName(t.Context(), stored.Annotator)
		if err != nil {
			t.Fatal(err)
		}
		annotationType, err := doors.db.GetAnnotationTypeID(t.Context(), stored.Type)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := doors.db.CreateAnnotation(t.Context(), store.CreateAnnotationParams{
			SessionID: &session, AnnotatorID: annotator, AnnotationTypeID: annotationType, Value: stored.Value, Reason: &stored.Reason,
		}); err != nil {
			t.Fatal(err)
		}
		if stored.Local {
			continue
		}
		raw := schema.AnnotationPushItem{TargetKind: schema.TargetSession, SessionID: &session, TypeID: stored.Type, Value: stored.Value, Reason: &stored.Reason, AnnotatorName: stored.Annotator}
		raw.ContentHash = raw.ComputeContentHash()
		village.held[raw.ContentHash] = raw
	}
	return village, doors
}

const annotationDoorsPattern = "redaction:\n  custom_patterns:\n    - id: own\n      category: project\n      pattern: '(?i)bluefinch|approve'\n      replacement: '<OWN>'\n"

// TestAnnotationsAreRedactedThroughEveryDoor publishes one session whose
// annotations are already on the site unredacted.
func TestAnnotationsAreRedactedThroughEveryDoor(t *testing.T) {
	t.Parallel()
	fixture := loadAnnotationDoorsFixture(t)
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			village, doors := seedAnnotationDoors(t, fixture, annotationDoorsPattern)
			for number, door := range c.Doors {
				_, before := village.snapshot()
				failed, said := doors.run(t, audienceRun{Door: door})
				held, requests := village.snapshot()
				if failed {
					t.Fatalf("door %s failed: %s", door, said)
				}
				if want := slices.Sorted(slices.Values(fixture.Published)); !slices.Equal(held, want) {
					t.Fatalf("after door %s the site holds\n%q\nwant\n%q\n%s", door, held, want, said)
				}
				if number > 0 && len(requests) != len(before) {
					t.Errorf("door %s sent the annotations again: %q", door, requests[len(before):])
				}
				for _, request := range requests {
					for _, hidden := range fixture.Hidden {
						if strings.Contains(request, hidden) {
							t.Errorf("door %s sent %q:\n%s", door, hidden, request)
						}
					}
				}
			}
		})
	}
}

// TestAnnotationsStayHereWhileTheSettingsAreBroken breaks the settings after
// the local app started, and publishes through the command and the hook.
func TestAnnotationsStayHereWhileTheSettingsAreBroken(t *testing.T) {
	t.Parallel()
	fixture := loadAnnotationDoorsFixture(t)
	for _, door := range []audienceDoor{audienceDoorCLI, audienceDoorHook} {
		t.Run(string(door), func(t *testing.T) {
			t.Parallel()
			village, doors := seedAnnotationDoors(t, fixture, annotationDoorsPattern)
			broken := strings.Replace(annotationDoorsPattern, "(?i)bluefinch|approve", "[", 1)
			if err := os.WriteFile(doors.cfgPath, []byte("version: 1\n"+broken), 0o600); err != nil {
				t.Fatal(err)
			}
			if failed, said := doors.run(t, audienceRun{Door: door}); !failed {
				t.Errorf("the push did not say that the settings are broken: %s", said)
			}
			if _, requests := village.snapshot(); len(requests) != 0 {
				t.Errorf("annotations were sent: %q", requests)
			}
		})
	}
}

// TestAnnotationsThatWereNotPublishedAreReported publishes a session whose
// transcript goes out and whose annotations do not. Every door has to say so,
// in words for a person: the cause belongs in the log.
func TestAnnotationsThatWereNotPublishedAreReported(t *testing.T) {
	t.Parallel()
	fixture := loadAnnotationDoorsFixture(t)
	for _, c := range fixture.Failures {
		for _, door := range c.Doors {
			t.Run(c.Name+"/"+string(door), func(t *testing.T) {
				t.Parallel()
				village, doors := seedAnnotationDoors(t, fixture, annotationDoorsPattern)
				village.refuse, village.failEach = c.SiteRefuses, c.SiteFailsEach
				state := string(defaults.ResolveStateDirPathWith(doors.dir))
				record := filepath.Join(state, "sent-annotations.jsonl")
				if c.UnusableRecord {
					if err := os.MkdirAll(record, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				failed, said := doors.run(t, audienceRun{Door: door})
				if want := strings.Replace(c.Says, "RECORD", record, 1); !failed || !strings.Contains(said, want) {
					t.Errorf("failed = %v, the door said\n%s\nwant\n%s", failed, said, want)
				}
				if !c.UnusableRecord {
					return
				}
				cause := "read " + record + ": "
				if strings.Contains(said, cause) {
					t.Errorf("the door said the cause:\n%s", said)
				}
				if logs, _ := filepath.Glob(filepath.Join(state, "logs", "push--error--*.log")); len(logs) == 1 {
					log, err := os.ReadFile(logs[0])
					if err != nil || !strings.Contains(string(log), cause) {
						t.Errorf("the log has no cause, err %v:\n%s", err, log)
					}
				} else if door != audienceDoorWeb {
					t.Errorf("%d push error logs, want 1", len(logs))
				}
				if door != audienceDoorCLI {
					return
				}
				if _, said := doors.run(t, audienceRun{Door: door, Flags: []string{"--json"}}); !strings.Contains(said, `"cause": "read `) {
					t.Errorf("--json has no cause:\n%s", said)
				}
			})
		}
	}
}
