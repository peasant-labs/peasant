package privacycheck_test

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/privacycheck"
	"github.com/peasant-labs/peasant/internal/sessionreview"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/checks.yaml
var checksYAML []byte

//go:embed testdata/checks.manifest.yaml
var checksManifestYAML []byte

type checkEntry struct {
	Role     string  `yaml:"role"`
	Text     string  `yaml:"text"`
	Tool     string  `yaml:"tool"`
	Call     string  `yaml:"call"`
	Input    string  `yaml:"input"`
	Output   string  `yaml:"output"`
	Extra    *string `yaml:"extra"`
	Attached bool    `yaml:"attached"`
}

// seedCapture is how a fixture session is stored: in full, or as a preview.
type seedCapture string

const seedPreview seedCapture = "preview"

type checkSession struct {
	Parent  bool         `yaml:"parent"`
	Capture seedCapture  `yaml:"capture"`
	NoModel bool         `yaml:"noModel"`
	Title   bool         `yaml:"title"`
	Entries []checkEntry `yaml:"entries"`
}

type checkCase struct {
	Name     string         `yaml:"name"`
	Check    string         `yaml:"check"`
	Sessions []checkSession `yaml:"sessions"`
	Want     struct {
		Hidden        map[privacycheck.HiddenKind]int   `yaml:"hidden"`
		Decisions     map[privacycheck.DecisionCode]int `yaml:"decisions"`
		Attached      int                               `yaml:"attached"`
		TitleWithheld bool                              `yaml:"titleWithheld"`
		Images        []struct {
			Tool  string `yaml:"tool"`
			Type  string `yaml:"type"`
			Bytes int    `yaml:"bytes"`
			Turns []int  `yaml:"turns"`
		} `yaml:"images"`
		Findings []struct {
			Rule  string `yaml:"rule"`
			Part  string `yaml:"part"`
			Turns []int  `yaml:"turns"`
		} `yaml:"findings"`
		Reasons []struct {
			Session int                     `yaml:"session"`
			Code    privacycheck.ReasonCode `yaml:"code"`
		} `yaml:"reasons"`
	} `yaml:"want"`
}

func loadCheckCases(t *testing.T) []checkCase {
	t.Helper()
	var fixture struct {
		Cases []checkCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(checksYAML, &fixture); err != nil {
		t.Fatalf("decode checks.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(checksManifestYAML, "privacy checks")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "privacy checks"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

func sessionIDAt(index int) string {
	return fmt.Sprintf("7a7a7a7a-0000-4000-8000-0000000000%02x", index)
}

func seedCheckSession(t *testing.T, db *store.Store, index int, session checkSession) {
	t.Helper()
	id := schema.SessionID(sessionIDAt(index))
	meta := ingest.NewUnifiedMetadata()
	meta.SessionID, meta.HostSlug, meta.ModelHarness = id, testutil.TestHostSlug, schema.HarnessClaudeCode
	if !session.NoModel {
		meta.Model = testutil.TestModel
	}
	ingested := int64(1740312400000)
	meta.Timestamp = ingest.TimestampInfo{Start: 1740312000000, End: 1740312360000, Ingested: &ingested}
	meta.Project = ingest.ProjectInfo{Hash: testutil.TestProjectHash, Name: "tools", FilePath: "/srv/tools"}
	meta.Source = ingest.SourceInfo{FilePath: "session.jsonl", Format: ingest.SourceFormatJSONL}
	if session.Parent {
		parent := schema.SessionID(sessionIDAt(0))
		meta.ParentUUID = &parent
	}
	text := func(value string) *string {
		if value == "" {
			return nil
		}
		value = testutil.FillImages(value)
		return &value
	}
	entries := make([]schema.SessionEntry, len(session.Entries))
	for i, e := range session.Entries {
		entries[i] = schema.SessionEntry{
			SessionID: id, EntryIndex: i, Harness: schema.HarnessClaudeCode, EntryType: schema.EntryTypeText,
			Role: schema.Role(e.Role), ContentPreview: text(e.Text), ToolInput: text(e.Input), ToolOutput: text(e.Output),
			ToolCallID: text(e.Call), ToolNamesCSV: text(e.Tool), HasToolUse: e.Tool != "", Extra: e.Extra,
		}
		if e.Attached {
			parent, part, extra := i-1, "image", `{"ref":"fake-image"}`
			entries[i].EntryType, entries[i].Depth, entries[i].ParentIndex = schema.EntryTypeImage, 1, &parent
			entries[i].PartType, entries[i].Extra = &part, &extra
		}
	}
	if session.Capture == seedPreview {
		if err := db.InsertSessions(t.Context(), []ingest.StoreEntry{{Metadata: &meta}}); err != nil {
			t.Fatal(err)
		}
		if err := db.IndexSessionEntries(t.Context(), id, entries); err != nil {
			t.Fatal(err)
		}
		return
	}
	testutil.SeedReadyPublication(t, db, &meta, entries)
	if session.Title {
		if _, err := metrics.NewEngine(db).ComputeMetrics(t.Context(), []ingest.SessionID{id}); err != nil {
			t.Fatal(err)
		}
	}
}

func newChecker(t *testing.T, db *store.Store, sessions int) *privacycheck.Checker {
	t.Helper()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	checker, err := privacycheck.New(t.Context(), db, privacycheck.Options{
		Redactor: redactor, Fields: config.PushFieldVisibility{},
		Subagents: func(context.Context, string) ([]string, error) {
			var ids []string
			for i := 1; i < sessions; i++ {
				ids = append(ids, sessionIDAt(i))
			}
			return ids, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return checker
}

func placesOf(places []sessionreview.Place) []int {
	turns := make([]int, len(places))
	for i, place := range places {
		turns[i] = place.EntryIndex
	}
	return turns
}

func TestCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range loadCheckCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			for i, session := range tc.Sessions {
				seedCheckSession(t, db, i, session)
			}
			id := tc.Check
			if id == "" {
				id = sessionIDAt(0)
			}
			check, err := newChecker(t, db, len(tc.Sessions)).Check(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			assertCheck(t, tc, check)
		})
	}
}

func assertCheck(t *testing.T, tc checkCase, check privacycheck.Check) {
	t.Helper()
	hidden := map[privacycheck.HiddenKind]int{}
	for _, item := range check.Hidden {
		hidden[item.Kind] = item.Items
	}
	if !maps.Equal(hidden, tc.Want.Hidden) {
		t.Errorf("hidden = %v, want %v", hidden, tc.Want.Hidden)
	}
	decisions := map[privacycheck.DecisionCode]int{}
	for _, item := range check.Decisions {
		decisions[item.Code] = item.Items
	}
	if !maps.Equal(decisions, tc.Want.Decisions) {
		t.Errorf("decisions = %v, want %v", decisions, tc.Want.Decisions)
	}
	if check.AttachedImages != tc.Want.Attached {
		t.Errorf("attached images = %d, want %d", check.AttachedImages, tc.Want.Attached)
	}
	if got := check.Sessions[0].TitleWithheld; got != tc.Want.TitleWithheld {
		t.Errorf("title withheld = %t, want %t (title %q)", got, tc.Want.TitleWithheld, check.Sessions[0].Title)
	}
	var images, wantImages, findings, wantFindings, reasons, wantReasons []string
	for _, session := range check.Sessions {
		for _, image := range session.Images {
			images = append(images, fmt.Sprintf("%s %s %d %v", image.Tool, image.MediaType, image.Bytes, placesOf(image.Places)))
		}
		for _, finding := range session.Findings {
			if !finding.Advisory {
				findings = append(findings, fmt.Sprintf("%s %s %v", finding.Rule, finding.Places[0].Part, placesOf(finding.Places)))
			}
		}
	}
	for _, want := range tc.Want.Images {
		wantImages = append(wantImages, fmt.Sprintf("%s %s %d %v", want.Tool, want.Type, want.Bytes, want.Turns))
	}
	for _, want := range tc.Want.Findings {
		wantFindings = append(wantFindings, fmt.Sprintf("%s %s %v", want.Rule, want.Part, want.Turns))
	}
	for _, reason := range check.Reasons {
		reasons = append(reasons, reason.SessionID+" "+string(reason.Code))
	}
	for _, want := range tc.Want.Reasons {
		id := sessionIDAt(want.Session)
		if tc.Check != "" {
			id = tc.Check
		}
		wantReasons = append(wantReasons, id+" "+string(want.Code))
	}
	for _, pair := range []struct {
		what      string
		got, want []string
	}{{"images", images, wantImages}, {"findings", findings, wantFindings}, {"reasons", reasons, wantReasons}} {
		if !slices.Equal(pair.got, pair.want) {
			t.Errorf("%s = %q, want %q", pair.what, pair.got, pair.want)
		}
	}
	if check.Publishable() != (len(tc.Want.Reasons) == 0) {
		t.Errorf("publishable = %t with reasons %q", check.Publishable(), reasons)
	}
	// "Not checked" is said whatever was found.
	for _, always := range []privacycheck.Unchecked{privacycheck.UncheckedNames, privacycheck.UncheckedPlaces, privacycheck.UncheckedFaces, privacycheck.UncheckedPrivateTalk} {
		if !slices.Contains(check.NotChecked, always) {
			t.Errorf("not checked = %v, misses %s", check.NotChecked, always)
		}
	}
}
