package main

import (
	"bytes"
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
	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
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
		Name          string         `yaml:"name"`
		Doors         []audienceDoor `yaml:"doors"`
		DamagedRecord bool           `yaml:"damagedRecord"`
	} `yaml:"cases"`
	RequiredFailures []string `yaml:"requiredFailures"`
	Failures         []struct {
		Name          string         `yaml:"name"`
		Doors         []audienceDoor `yaml:"doors"`
		RecordMode    *os.FileMode   `yaml:"recordMode"`
		SiteRefuses   bool           `yaml:"siteRefuses"`
		SiteFailsEach bool           `yaml:"siteFailsEach"`
		Says          string         `yaml:"says"`
		SaysAgain     string         `yaml:"saysAgain"`
		Cause         string         `yaml:"cause"`
	} `yaml:"failures"`
	Lost struct {
		Doors []audienceDoor `yaml:"doors"`
		Says  string         `yaml:"says"`
	} `yaml:"lost"`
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
			record := sentAnnotationsPath(doors)
			if c.DamagedRecord {
				if err := os.MkdirAll(record, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for number, door := range c.Doors {
				_, before := village.snapshot()
				failed, said := doors.run(t, audienceRun{Door: door})
				held, requests := village.snapshot()
				if failed {
					t.Fatalf("door %s failed: %s", door, said)
				}
				if c.DamagedRecord {
					if kept, _ := filepath.Glob(record + ".damaged-*"); len(kept) != 1 || strings.Contains(said, filepath.Base(record)) {
						t.Errorf("the damaged record is kept as %q, and the door said\n%s", kept, said)
					}
					note, err := os.ReadFile(filepath.Join(filepath.Dir(record), "logs", "sent-annotations.log"))
					if err != nil || strings.Count(string(note), "was damaged") != 1 {
						t.Errorf("the log says %q, err %v", note, err)
					}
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

func sentAnnotationsPath(doors *audienceDoors) string {
	return filepath.Join(string(defaults.ResolveStateDirPathWith(doors.dir)), "sent-annotations.jsonl")
}

// TestAnnotationsThatWereNotPublishedAreReported publishes a session whose
// transcript goes out and whose annotations do not. Every door has to say so
// once, in words for a person and true for that publish. The cause belongs in
// the log.
func TestAnnotationsThatWereNotPublishedAreReported(t *testing.T) {
	t.Parallel()
	fixture := loadAnnotationDoorsFixture(t)
	for _, c := range fixture.Failures {
		for _, door := range c.Doors {
			t.Run(c.Name+"/"+string(door), func(t *testing.T) {
				t.Parallel()
				if c.RecordMode != nil && os.Geteuid() == 0 {
					t.Skip("root may open every file")
				}
				village, doors := seedAnnotationDoors(t, fixture, annotationDoorsPattern)
				village.refuse, village.failEach = c.SiteRefuses, c.SiteFailsEach
				record := sentAnnotationsPath(doors)
				logDir := filepath.Join(filepath.Dir(record), "logs")
				if c.RecordMode != nil {
					if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(record, nil, 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(record, *c.RecordMode); err != nil {
						t.Fatal(err)
					}
				}
				for _, says := range []string{c.Says, c.SaysAgain} {
					if err := os.RemoveAll(logDir); err != nil {
						t.Fatal(err)
					}
					failed, said := doors.run(t, audienceRun{Door: door})
					if door == audienceDoorWeb {
						said = strings.ReplaceAll(said, `\n`, "\n")
					}
					logs, _ := filepath.Glob(filepath.Join(logDir, "push--error--*.log"))
					if door == audienceDoorWeb != (len(logs) == 0) || len(logs) > 1 {
						t.Fatalf("%d push error logs", len(logs))
					}
					want := strings.Replace(says, "RECORD", record, 1)
					if door != audienceDoorWeb {
						want = "Error: " + want // the helper says the returned error too
					}
					if len(logs) == 1 {
						want = strings.Replace(want, "LOG", logs[0], 1)
					}
					if !failed || strings.Count(said, want) != 1 {
						t.Errorf("failed = %v, the door said\n%s\nwant once\n%s", failed, said, want)
					}
					if c.Cause == "" || len(logs) == 0 {
						continue
					}
					text, err := os.ReadFile(logs[0])
					if err != nil || !strings.Contains(string(text), c.Cause) {
						t.Errorf("the log has no cause, err %v:\n%s", err, text)
					}
					for _, hidden := range fixture.Hidden {
						if strings.Contains(string(text), hidden) {
							t.Errorf("the log shows %q:\n%s", hidden, text)
						}
					}
				}
				if door != audienceDoorCLI {
					return
				}
				if _, said := doors.run(t, audienceRun{Door: door, Flags: []string{"--json"}}); !strings.Contains(said, `"cause": "`) {
					t.Errorf("--json has no cause:\n%s", said)
				}
			})
		}
	}
}

// TestAnnotationThatLostItsMessageIsReported publishes a session twice after
// the message of one annotation changed. Only the first run says it.
func TestAnnotationThatLostItsMessageIsReported(t *testing.T) {
	t.Parallel()
	fixture := loadAnnotationDoorsFixture(t)
	for _, door := range fixture.Lost.Doors {
		t.Run(string(door), func(t *testing.T) {
			t.Parallel()
			village, doors := seedAnnotationDoors(t, fixture, annotationDoorsPattern)
			annotator, err := doors.db.GetAnnotatorIDByName(t.Context(), "human-web")
			if err != nil {
				t.Fatal(err)
			}
			evidence, err := doors.db.GetAnnotationTypeID(t.Context(), "quality.resolution_evidence")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := doors.db.CreateEntryAnnotation(t.Context(), ingest.EntryAnnotationParams{
				SessionID: audienceSessionID, EntryIndex: 1, EndIndex: 2, AnnotatorID: annotator, AnnotationTypeID: evidence, Value: "present",
			}); err != nil {
				t.Fatal(err)
			}
			seedEntryCarrying(t, doors.dir, audienceSessionID, "a session about owls")
			// The dry runs come first: they say it, and do not count as saying it.
			for number, flags := range [][]string{{"--dry-run"}, {"--dry-run", "--json"}, nil, nil} {
				if door != audienceDoorCLI && flags != nil {
					continue
				}
				if flags != nil {
					// The helper wants a result line, which a dry run has not.
					root, output := buildRootCommand(), &bytes.Buffer{}
					root.SetOut(output)
					root.SetErr(output)
					root.SetArgs(append([]string{"--config", doors.cfgPath, "--config-dir", doors.dir, "--data-dir", doors.dir, "--state-dir", doors.dir, "village", "push", "--non-interactive"}, flags...))
					says := "1 annotation was not published"
					if slices.Contains(flags, "--json") {
						says = `"lost": [`
					}
					if err := root.Execute(); err != nil || !strings.Contains(output.String(), says) {
						t.Errorf("the dry run says, err %v:\n%s", err, output)
					}
					continue
				}
				failed, said := doors.run(t, audienceRun{Door: door, Flags: flags})
				says := strings.ReplaceAll(fixture.Lost.Says, "SESSION", audienceSessionID)
				if want := map[bool]int{true: 1}[door != audienceDoorWeb && number == 2]; failed || strings.Count(said, says) != want {
					t.Errorf("failed = %v, %d times the line expected in\n%s", failed, want, said)
				}
			}
			if door == audienceDoorWeb {
				// The dashboard cannot show it, so the next command says it.
				if _, said := doors.run(t, audienceRun{Door: audienceDoorCLI}); !strings.Contains(said, strings.ReplaceAll(fixture.Lost.Says, "SESSION", audienceSessionID)) {
					t.Errorf("the command after the dashboard says\n%s", said)
				}
			}
			held, _ := village.snapshot()
			if want := slices.Sorted(slices.Values(fixture.Published)); !slices.Equal(held, want) {
				t.Errorf("the site holds %q, want %q", held, want)
			}
		})
	}
}

// TestImportedAnnotationLeavesNoCopyWhereItWas imports an annotation on a
// message and publishes it. Then its message gets another number, and the
// record of what was sent is gone, as after a version that kept none.
func TestImportedAnnotationLeavesNoCopyWhereItWas(t *testing.T) {
	t.Parallel()
	village, doors := seedAnnotationDoors(t, loadAnnotationDoorsFixture(t), annotationDoorsPattern)
	file := filepath.Join(t.TempDir(), "annotations.jsonl")
	start, end := 1, 2
	line, err := json.Marshal(export.ExportedAnnotation{
		SessionID: audienceSessionID, StartEntry: &start, EndEntry: &end, TypeID: "quality.resolution_evidence", Value: "present",
		Annotator: "made-up-tool", AnnotatorKind: schema.AnnotatorHuman.String(), Reason: "said so", CreatedAt: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	root, output := buildRootCommand(), &bytes.Buffer{}
	root.SetOut(output)
	root.SetErr(output)
	root.SetArgs([]string{"--config", doors.cfgPath, "--config-dir", doors.dir, "--data-dir", doors.dir, "--state-dir", doors.dir, "annotate", "import", "--from-file", file})
	if err := root.Execute(); err != nil {
		t.Fatalf("import: %v\n%s", err, output)
	}
	turns := func() []int {
		village.mu.Lock()
		defer village.mu.Unlock()
		var turns []int
		for _, item := range village.held {
			if item.AnnotatorName == "made-up-tool" {
				turns = append(turns, item.EntryTarget.EntryIndex)
			}
		}
		return turns
	}
	doors.run(t, audienceRun{Door: audienceDoorCLI})
	if got := turns(); !slices.Equal(got, []int{1}) {
		t.Fatalf("the site has it on %v, want [1]\n%s", got, output)
	}
	for _, name := range []string{"sent-annotations.jsonl", "sent-annotations-copy.jsonl"} {
		if err := os.Remove(filepath.Join(string(defaults.ResolveStateDirPathWith(doors.dir)), name)); err != nil {
			t.Fatal(err)
		}
	}
	seedEntryCarryingAt(t, doors.dir, audienceSessionID, "a session about birds", 4)
	doors.run(t, audienceRun{Door: audienceDoorCLI})
	if got := turns(); !slices.Equal(got, []int{4}) {
		t.Errorf("the site has it on %v after its message moved, want [4]", got)
	}
}

// TestDryRunNeverSaysPublished gives the words for a dry run that stops at the
// annotations of a session it would publish.
func TestDryRunNeverSaysPublished(t *testing.T) {
	t.Parallel()
	result := &push.PushResult{Sessions: []push.SessionPushResult{{SessionID: audienceSessionID, Status: push.PushStatusNew}}}
	for dryRun, want := range map[bool]string{true: "the annotations weren't published. ", false: "the transcript was published, but not its annotations. "} {
		err := explainAnnotationFailure(&push.AnnotationPushError{Sessions: map[string]bool{audienceSessionID: true}}, result, "", dryRun)
		if !strings.HasPrefix(err.Error(), want) {
			t.Errorf("dry run %v says %q, want %q first", dryRun, err, want)
		}
	}
}
