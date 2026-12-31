package push_test

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/annotation_redaction.yaml
var annotationRedactionYAML []byte

//go:embed testdata/annotation_replacement.yaml
var annotationReplacementYAML []byte

// annotationRedaction is the redaction of a push with the built-in rules, the
// given patterns of the person's own, and a record in a folder of its own.
func annotationRedaction(t *testing.T, patterns ...string) push.AnnotationRedaction {
	t.Helper()
	return annotationRedactionIn(t, t.TempDir(), patterns...)
}

func annotationRedactionIn(t *testing.T, stateDir string, patterns ...string) push.AnnotationRedaction {
	t.Helper()
	own := make([]redact.UserPattern, len(patterns))
	for i, pattern := range patterns {
		own[i] = redact.UserPattern{ID: "own-" + pattern, Category: redact.CategoryProject, Pattern: pattern, Replacement: "<OWN>"}
	}
	redactor, err := redact.NewRedactor(redact.Standard, own, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	return push.AnnotationRedaction{Redactor: redactor, Sent: push.NewSentAnnotations(defaults.StateDirPath(stateDir), nil), ConfigFile: "/made-up/config.yaml"}
}

// annotationSite is a stand-in that keeps annotations by content hash, as
// Village does: it never computes a hash, it adds before it retracts, and a
// hash it does not hold is no error.
type annotationSite struct {
	*httptest.Server
	mu           sync.Mutex // guards what an upload writes
	held         map[string]schema.AnnotationPushItem
	manifestDown bool
	refuse       bool
	failAfter    int // refuse uploads after this many; 0 accepts all
	uploads      int
	lastBody     string
}

func newAnnotationSite(t *testing.T) *annotationSite {
	t.Helper()
	site := &annotationSite{held: map[string]schema.AnnotationPushItem{}}
	site.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if site.manifestDown {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			hashes := make([]string, 0, len(site.held))
			for hash := range site.held {
				hashes = append(hashes, hash)
			}
			_ = json.NewEncoder(w).Encode(schema.NewAnnotationManifestResponse(hashes))
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var request schema.AnnotationPushRequest
		if err := json.Unmarshal(body, &request); err != nil {
			t.Error(err)
		}
		site.mu.Lock()
		defer site.mu.Unlock()
		site.uploads++
		if site.refuse || site.failAfter > 0 && site.uploads > site.failAfter {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		site.lastBody = string(body)
		for _, item := range request.Annotations {
			if item.ContentHash != item.ComputeContentHash() {
				t.Errorf("the hash of %q is not the hash of what was sent", item.Value)
			}
			site.held[item.ContentHash] = item
		}
		for _, hash := range request.Retractions {
			delete(site.held, hash)
		}
		_ = json.NewEncoder(w).Encode(schema.AnnotationPushResponse{Created: len(request.Annotations)})
	}))
	t.Cleanup(site.Close)
	return site
}

type annotationFixtureRow struct {
	Type        string   `yaml:"type"`
	Permissible []string `yaml:"permissible"`
	Value       string   `yaml:"value"`
	Reason      *string  `yaml:"reason"`
	Annotator   string   `yaml:"annotator"`
	Provenance  *struct {
		Method   string            `yaml:"method"`
		Function string            `yaml:"function"`
		Version  string            `yaml:"version"`
		Details  map[string]string `yaml:"details"`
	} `yaml:"provenance"`
}

func (f annotationFixtureRow) provenance() *schema.Provenance {
	if f.Provenance == nil {
		return nil
	}
	return &schema.Provenance{Method: f.Provenance.Method, Function: f.Provenance.Function, Version: f.Provenance.Version, Details: f.Provenance.Details}
}

func requireAnnotationCases(t *testing.T, what string, required, names []string) {
	t.Helper()
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: required}, names, what); err != nil {
		t.Fatal(err)
	}
}

// failureReason is why the annotations of a fixture row stayed here.
type failureReason string

const (
	failurePattern    failureReason = "pattern"
	failurePermission failureReason = "permission"
	failureOther      failureReason = "other"
)

type annotationRedactionFixture struct {
	RequiredNames []string `yaml:"requiredNames"`
	Cases         []struct {
		Name     string               `yaml:"name"`
		Patterns []string             `yaml:"patterns"`
		Row      annotationFixtureRow `yaml:"row"`
		Hidden   []string             `yaml:"hidden"`
		Want     annotationFixtureRow `yaml:"want"`
	} `yaml:"cases"`
	RequiredRefusals []string `yaml:"requiredRefusals"`
	Refusals         []struct {
		Name           string `yaml:"name"`
		NoRedactor     bool   `yaml:"noRedactor"`
		BrokenRedactor bool   `yaml:"brokenRedactor"`
		NoRecord       bool   `yaml:"noRecord"`
		DryRun         bool   `yaml:"dryRun"`
		Says           string `yaml:"says"`
		Names          bool   `yaml:"names"`
	} `yaml:"refusals"`
	RequiredLostNotices []string `yaml:"requiredLostNotices"`
	LostNotices         []struct {
		Name     string   `yaml:"name"`
		Sessions []string `yaml:"sessions"`
		Says     string   `yaml:"says"`
	} `yaml:"lostNotices"`
	RequiredFailures []string `yaml:"requiredFailures"`
	Failures         []struct {
		Name      string        `yaml:"name"`
		Reason    failureReason `yaml:"reason"`
		Published int           `yaml:"published"`
		Log       bool          `yaml:"log"`
		Says      string        `yaml:"says"`
	} `yaml:"failures"`
	Selections []struct {
		Text     string `yaml:"text"`
		Selected int    `yaml:"selected"`
	} `yaml:"selections"`
}

func loadAnnotationRedactionFixture(t *testing.T) annotationRedactionFixture {
	t.Helper()
	var fixture annotationRedactionFixture
	if err := testutil.DecodeFixtureYAML(annotationRedactionYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names, refusals []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	for _, c := range fixture.Refusals {
		refusals = append(refusals, c.Name)
	}
	requireAnnotationCases(t, "annotation redaction", fixture.RequiredNames, names)
	requireAnnotationCases(t, "annotation redaction refusals", fixture.RequiredRefusals, refusals)
	names = nil
	for _, c := range fixture.Failures {
		names = append(names, c.Name)
	}
	requireAnnotationCases(t, "annotation failures", fixture.RequiredFailures, names)
	names = nil
	for _, c := range fixture.LostNotices {
		names = append(names, c.Name)
	}
	requireAnnotationCases(t, "lost annotation notices", fixture.RequiredLostNotices, names)
	return fixture
}

// TestPushAnnotations_RedactsEveryText sends one annotation for each target
// kind and compares what arrives with the fixture.
func TestPushAnnotations_RedactsEveryText(t *testing.T) {
	t.Parallel()
	fixture := loadAnnotationRedactionFixture(t)
	session, annotation, project := testutil.TestSessionUUID, "22222222-2222-4222-8222-222222222222", testutil.TestProjectHash.String()
	start, end := 1, 2
	association, err := schema.NewAssociationID("33333333-3333-4333-8333-333333333333")
	if err != nil {
		t.Fatal(err)
	}
	targets := []ingest.AnnotationPushRow{
		{TargetKind: schema.TargetSession, SessionID: &session},
		{TargetKind: schema.TargetEntry, SessionID: &session, EntryIndex: &start, EntryEndIndex: &end},
		{TargetKind: schema.TargetAnnotation, AnnotationID: &annotation},
		{TargetKind: schema.TargetProject, ProjectHash: &project},
		{TargetKind: schema.TargetAssociation, TargetAssociationID: &association},
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			for _, row := range targets {
				row.ID, row.TypeID, row.PermissibleValues = "annotation-"+string(row.TargetKind), c.Row.Type, c.Row.Permissible
				row.Value, row.Reason, row.AnnotatorName, row.Provenance = c.Row.Value, c.Row.Reason, c.Row.Annotator, c.Row.provenance()
				site := newAnnotationSite(t)
				client := village.NewVillageClient(site.URL, testAPIKey, nil)
				rows := &stubAnnotationStore{rows: []ingest.AnnotationPushRow{row}}
				if _, err := push.PushAnnotationsSelected(t.Context(), client, rows, annotationRedaction(t, c.Patterns...), push.AnnotationSelection{}, false, 1); err != nil {
					t.Fatal(err)
				}
				for _, hidden := range c.Hidden {
					if strings.Contains(site.lastBody, hidden) {
						t.Errorf("target %s: the request carries %q:\n%s", row.TargetKind, hidden, site.lastBody)
					}
				}
				if len(site.held) != 1 {
					t.Fatalf("target %s: the site holds %d annotations, want 1", row.TargetKind, len(site.held))
				}
				for _, got := range site.held {
					want := schema.AnnotationPushItem{
						ContentHash: got.ContentHash, TargetKind: row.TargetKind, TypeID: c.Want.Type, Value: c.Want.Value,
						Reason: c.Want.Reason, AnnotatorName: c.Want.Annotator, Provenance: c.Want.provenance(),
						AnnotationID: row.AnnotationID, TargetAssociationID: row.TargetAssociationID,
					}
					switch row.TargetKind {
					case schema.TargetSession:
						want.SessionID = row.SessionID
					case schema.TargetEntry:
						want.EntryTarget = &schema.AnnotationEntryTarget{SessionID: session, EntryIndex: start, EndIndex: end}
					case schema.TargetProject:
						hash := testutil.TestProjectHash
						want.ProjectHash = &hash
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("target %s arrived as\n%s\nwant\n%s", row.TargetKind, asJSON(t, got), asJSON(t, want))
					}
				}
			}
		})
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestPushAnnotations_ReplacesWhatIsPublished runs pushes one after another
// against a site that keeps what it was sent.
func TestPushAnnotations_ReplacesWhatIsPublished(t *testing.T) {
	t.Parallel()
	type step struct {
		Active       []string       `yaml:"active"`
		Retired      []string       `yaml:"retired"`
		Lost         []string       `yaml:"lost"`
		Said         *int           `yaml:"said"`
		Unseen       bool           `yaml:"unseen"`
		Patterns     []string       `yaml:"patterns"`
		Only         []string       `yaml:"only"`
		OldVersion   bool           `yaml:"oldVersion"`
		ManifestDown bool           `yaml:"manifestDown"`
		Forget       bool           `yaml:"forget"`
		Damage       string         `yaml:"damage"`
		Refuse       bool           `yaml:"refuse"`
		Computer     string         `yaml:"computer"`
		NoUpload     bool           `yaml:"noUpload"`
		Turn         *int           `yaml:"turn"`
		Turns        map[string]int `yaml:"turns"`
		Made         *int           `yaml:"made"`
		Turnless     bool           `yaml:"turnless"`
		FailAfter    int            `yaml:"failAfter"`
		Held         int            `yaml:"held"`
		RawLeft      int            `yaml:"rawLeft"`
		Total        *int           `yaml:"total"`
		Retracted    *int           `yaml:"retracted"`
		Site         []string       `yaml:"site"`
	}
	var fixture struct {
		RequiredNames []string          `yaml:"requiredNames"`
		Annotations   map[string]string `yaml:"annotations"`
		Outcomes      map[string]bool   `yaml:"outcomes"`
		Cases         []struct {
			Name   string   `yaml:"name"`
			Others []string `yaml:"others"`
			Copies int      `yaml:"copies"`
			Steps  []step   `yaml:"steps"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(annotationReplacementYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	requireAnnotationCases(t, "annotation replacement", fixture.RequiredNames, names)
	rowsNamed := func(t *testing.T, ids []string, copies int, s step) []ingest.AnnotationPushRow {
		t.Helper()
		var rows []ingest.AnnotationPushRow
		for _, id := range ids {
			text, ok := fixture.Annotations[id]
			if !ok {
				t.Fatalf("the fixture names no annotation %q", id)
			}
			for number := range max(copies, 1) {
				row := newSessionAnnotationRow(fmt.Sprintf("session-%d", number), "quality.free_text", text)
				row.ID = fmt.Sprintf("%s-%d", id, number)
				row.AnnotatorKind = schema.AnnotatorHuman
				if strings.HasPrefix(id, "own_") || strings.HasPrefix(id, "imported_") || strings.HasPrefix(id, "rule_") {
					row.AnnotatorKind = schema.AnnotatorRule
				}
				if fixture.Outcomes[id] {
					row.TypeID, row.AnnotatorName = testutil.TestTypeIDSessionOutcome, "made-up-annotator"
				}
				if strings.HasPrefix(id, "own_") {
					row.AnnotatorName = "outcome-classifier"
				}
				turn := s.Turn
				if at, ok := s.Turns[id]; ok {
					turn = &at
				}
				if turn != nil {
					end := *turn + 1
					row.TargetKind, row.EntryIndex, row.EntryEndIndex = schema.TargetEntry, turn, &end
				}
				if s.Made != nil {
					row.AnnotationTypeID, row.AnnotatorID = "made-up-type", "made-up-annotator"
					end := *s.Made + 1
					hash := schema.ComputeAnnotationHash(row.AnnotationTypeID, row.AnnotatorID, row.Value, row.SessionID, s.Made, &end, row.Confidence, row.Reason, nil)
					row.ContentHash = &hash
				}
				if id == "session_scope" {
					row.TypeID = testutil.TestTypeIDSessionScope
				}
				rows = append(rows, row)
			}
		}
		return rows
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			site := newAnnotationSite(t)
			client := village.NewVillageClient(site.URL, testAPIKey, nil)
			for _, text := range c.Others {
				site.held["other-"+text] = schema.AnnotationPushItem{Value: text}
			}
			computers := t.TempDir()
			for number, s := range c.Steps {
				stateDir := filepath.Join(computers, "computer-"+s.Computer)
				rows := &stubAnnotationStore{rows: rowsNamed(t, s.Active, c.Copies, s), superseded: rowsNamed(t, s.Retired, c.Copies, s), lost: rowsNamed(t, s.Lost, c.Copies, s)}
				if s.Turnless {
					for i := range rows.superseded {
						hash := storedForm(rows.superseded[i]).ContentHash
						rows.superseded[i].ContentHash = &hash
						rows.superseded[i].EntryIndex, rows.superseded[i].EntryEndIndex = nil, nil
					}
				}
				site.manifestDown, site.failAfter, site.uploads = s.ManifestDown, s.FailAfter, 0
				site.refuse = s.Refuse
				if s.OldVersion {
					pushAsStored(t, client, rows.rows)
				} else {
					if s.Forget {
						if err := os.RemoveAll(stateDir); err != nil {
							t.Fatal(err)
						}
					}
					damageRecord(t, stateDir, s.Damage)
					selection := push.AnnotationSelection{IDs: map[string]bool{}}
					for _, id := range s.Only {
						selection.IDs[id+"-0"] = true
					}
					redaction := annotationRedactionIn(t, stateDir, s.Patterns...)
					redaction.LostUnseen = s.Unseen
					summary, err := push.PushAnnotationsSelected(t.Context(), client, rows, redaction, selection, false, 1)
					if (err != nil) != (s.FailAfter > 0 || s.Refuse) {
						t.Fatalf("step %d: %v", number+1, err)
					}
					said := len(s.Lost)
					if s.Said != nil {
						said = *s.Said
					}
					if summary != nil && len(summary.Lost) != said {
						t.Errorf("step %d reports %+v as lost, want %d", number+1, summary.Lost, said)
					}
					assertCopiesBeforeSearches(t, stateDir)
					if kept, _ := filepath.Glob(filepath.Join(stateDir, "*.damaged-*")); s.Damage != "" && len(kept) == 0 {
						t.Errorf("step %d kept no damaged file", number+1)
					}
					if s.Total != nil && summary.Total != *s.Total || s.Retracted != nil && summary.Retracted != *s.Retracted || summary.Errors != 0 {
						t.Errorf("step %d counted %+v", number+1, *summary)
					}
				}
				if s.NoUpload && site.uploads != 0 {
					t.Errorf("step %d sent %d requests, want none", number+1, site.uploads)
				}
				var held []string
				for _, item := range site.held {
					held = append(held, item.Value)
				}
				if c.Copies > 0 {
					raw := 0
					for _, text := range held {
						if strings.Contains(text, "dana") {
							raw++
						}
					}
					if len(held) != s.Held || raw != s.RawLeft {
						t.Fatalf("after step %d the site holds %d annotations, %d unredacted; want %d and %d", number+1, len(held), raw, s.Held, s.RawLeft)
					}
					continue
				}
				slices.Sort(held)
				want := slices.Sorted(slices.Values(s.Site))
				if !slices.Equal(held, want) {
					t.Fatalf("after step %d the site holds %q, want %q", number+1, held, want)
				}
			}
			records, err := filepath.Glob(filepath.Join(computers, "*"))
			if err != nil {
				t.Fatal(err)
			}
			for _, stateDir := range records {
				assertRecordHoldsNoText(t, stateDir, fixture.Annotations)
			}
		})
	}
}

// storedForm is a row as versions before the redaction sent it.
func storedForm(row ingest.AnnotationPushRow) schema.AnnotationPushItem {
	item := schema.AnnotationPushItem{
		TargetKind: row.TargetKind, SessionID: row.SessionID, TypeID: row.TypeID, Value: row.Value,
		IsPrimary: row.IsPrimary, AnnotatorName: row.AnnotatorName,
	}
	if row.TargetKind == schema.TargetEntry {
		item.SessionID = nil
		item.EntryTarget = &schema.AnnotationEntryTarget{SessionID: *row.SessionID, EntryIndex: *row.EntryIndex, EndIndex: *row.EntryEndIndex}
	}
	item.ContentHash = item.ComputeContentHash()
	return item
}

// pushAsStored sends rows the way versions before the redaction did.
func pushAsStored(t *testing.T, client *village.VillageClient, rows []ingest.AnnotationPushRow) {
	t.Helper()
	var request schema.AnnotationPushRequest
	for _, row := range rows {
		request.Annotations = append(request.Annotations, storedForm(row))
	}
	if _, _, err := client.UploadAnnotations(t.Context(), request); err != nil {
		t.Fatal(err)
	}
}

func assertRecordHoldsNoText(t *testing.T, stateDir string, texts map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stateDir, "sent-annotations.jsonl"))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range texts {
		if strings.Contains(string(raw), text) {
			t.Errorf("the record of sent annotations holds the text %q", text)
		}
	}
}

// reshapingRedactor returns valid JSON that is no longer the annotation.
type reshapingRedactor struct{}

func (reshapingRedactor) RedactJSON(any) any { return []any{} }

// TestPushAnnotations_SendsNothingWithoutRedaction covers each way redaction
// can be unable to run. None may reach the site, a dry run fails the same way,
// and no refusal repeats the text.
func TestPushAnnotations_SendsNothingWithoutRedaction(t *testing.T) {
	t.Parallel()
	const private = "ask dana@example.com"
	for _, c := range loadAnnotationRedactionFixture(t).Refusals {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			redaction := annotationRedaction(t)
			switch {
			case c.NoRedactor:
				redaction.Redactor = nil
			case c.BrokenRedactor:
				redaction.Redactor = reshapingRedactor{}
			case c.NoRecord:
				redaction.Sent = push.SentAnnotations{}
			}
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
			defer server.Close()
			rows := &stubAnnotationStore{rows: []ingest.AnnotationPushRow{newSessionAnnotationRow(testutil.TestSessionUUID, "quality.free_text", private)}}
			_, err := push.PushAnnotationsSelected(t.Context(), village.NewVillageClient(server.URL, testAPIKey, nil), rows, redaction, push.AnnotationSelection{}, c.DryRun, 1)
			if err == nil || !strings.Contains(err.Error(), c.Says) {
				t.Errorf("err = %v\nwant   %s", err, c.Says)
			}
			stopped, ok := errors.AsType[*push.AnnotationsNotPublished](err)
			if ok != strings.HasPrefix(c.Says, "annotations") {
				t.Errorf("err is %T", err)
			}
			if ok && (stopped.Cause == nil || strings.Contains(stopped.Cause.Error(), "dana") || (stopped.AnnotationID == rows.rows[0].ID) != c.Names) {
				t.Errorf("the log gets annotation %q and cause %v", stopped.AnnotationID, stopped.Cause)
			}
			if requests != 0 {
				t.Errorf("%d requests reached the site", requests)
			}
		})
	}
}

// TestAnnotationFailure pins the words for people, whatever was published.
func TestAnnotationFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	row := newSessionAnnotationRow(testutil.TestSessionUUID, "quality.free_text", "ask dana@example.com")
	closed := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(closed, "sent-annotations.jsonl")
	if err := os.WriteFile(record, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer server.Close()
	for _, c := range loadAnnotationRedactionFixture(t).Failures {
		if c.Reason == failurePermission && os.Geteuid() == 0 {
			continue // root may open every file
		}
		redaction := annotationRedaction(t)
		redaction.ConfigFile = filepath.Join(home, ".config", "peasant", "config.yaml")
		switch c.Reason {
		case failurePattern:
			redaction.Redactor = reshapingRedactor{}
		case failurePermission:
			redaction.Sent = push.NewSentAnnotations(defaults.StateDirPath(closed), nil)
		case failureOther: // the site refuses the request
		default:
			t.Fatalf("%s: unknown reason %q", c.Name, c.Reason)
		}
		_, err := push.PushAnnotationsSelected(t.Context(), village.NewVillageClient(server.URL, testAPIKey, nil), &stubAnnotationStore{rows: []ingest.AnnotationPushRow{row}}, redaction, push.AnnotationSelection{}, false, 1)
		if err == nil {
			t.Fatalf("%s: the push did not fail", c.Name)
		}
		logFile := ""
		if c.Log {
			logFile = filepath.Join(home, ".local", "state", "peasant", "logs", "made-up.log")
		}
		if got, want := push.AnnotationFailure(err, c.Published, logFile), strings.Replace(c.Says, "RECORD", record, 1); got != want {
			t.Errorf("%s:\n got %s\nwant %s", c.Name, got, want)
		}
	}
}

// assertCopiesBeforeSearches reads the lines of the last write. A write that
// stops in between must not say that a search is done and lose what it found.
func assertCopiesBeforeSearches(t *testing.T, stateDir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stateDir, "sent-annotations.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	// Each write starts with an empty line.
	writes := strings.Split(string(raw), "\n\n")
	last := writes[len(writes)-1]
	if search := strings.Index(last, "searchedFor"); search >= 0 && strings.LastIndex(last, "contentHash") > search {
		t.Errorf("a finished search is recorded before a copy:\n%s", last)
	}
}

// TestLostAnnotationsNotice pins the words about annotations whose message is
// gone.
func TestLostAnnotationsNotice(t *testing.T) {
	t.Parallel()
	for _, c := range loadAnnotationRedactionFixture(t).LostNotices {
		var lost []push.LostAnnotation
		for i, session := range c.Sessions {
			lost = append(lost, push.LostAnnotation{ID: fmt.Sprint(i), SessionID: session})
		}
		if got := push.LostAnnotationsNotice(lost); got != c.Says {
			t.Errorf("%s:\n got %s\nwant %s", c.Name, got, c.Says)
		}
	}
}

// damageRecord spoils every line that holds a hash in the named file of the
// record, and keeps the length of the file.
func damageRecord(t *testing.T, stateDir, which string) {
	t.Helper()
	files := map[string][]string{"record": {"sent-annotations.jsonl"}, "copy": {"sent-annotations-copy.jsonl"}, "both": {"sent-annotations.jsonl", "sent-annotations-copy.jsonl"}}[which]
	if which != "" && files == nil {
		t.Fatalf("the fixture damages %q", which)
	}
	for _, name := range files {
		path := filepath.Join(stateDir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		spoiled := false
		for i, line := range lines {
			if strings.Contains(line, "contentHash") {
				lines[i], spoiled = strings.Repeat("\x00", len(line)), true
			}
		}
		if !spoiled {
			t.Fatalf("%s has no line to damage", name)
		}
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPushAnnotations_SelectsByEitherHash accepts the hash of the stored text
// and the hash the annotation is published under.
func TestPushAnnotations_SelectsByEitherHash(t *testing.T) {
	t.Parallel()
	row := newSessionAnnotationRow(testutil.TestSessionUUID, "quality.free_text", "ask dana@example.com")
	for _, c := range loadAnnotationRedactionFixture(t).Selections {
		item := schema.AnnotationPushItem{TargetKind: row.TargetKind, SessionID: row.SessionID, TypeID: row.TypeID, Value: c.Text, IsPrimary: true, AnnotatorName: row.AnnotatorName}
		selection := push.AnnotationSelection{ContentHashes: map[string]bool{item.ComputeContentHash(): true}}
		summary, err := push.PushAnnotationsSelected(t.Context(), nil, &stubAnnotationStore{rows: []ingest.AnnotationPushRow{row}}, annotationRedaction(t), selection, true, 1)
		if err != nil || summary.Total != c.Selected {
			t.Errorf("the hash of %q selected %+v, err %v; want %d", c.Text, summary, err, c.Selected)
		}
	}
}
