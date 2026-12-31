package main

import (
	_ "embed"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/annotate_list.yaml
var annotateListYAML []byte

type annotateListCase struct {
	Name        string   `yaml:"name"`
	Messages    []string `yaml:"messages"`
	Later       []string `yaml:"later"`
	ForgetWords bool     `yaml:"forgetWords"`
	Annotations []struct {
		Type    string `yaml:"type"`
		Value   string `yaml:"value"`
		Message *int   `yaml:"message"`
		Last    *int   `yaml:"last"`
	} `yaml:"annotations"`
	Shows map[string]string                     `yaml:"shows"`
	JSON  map[string]*annotateListMessageFields `yaml:"json"`
}

type annotateListMessageFields struct {
	Index    int    `yaml:"index" json:"index"`
	EndIndex int    `yaml:"endIndex" json:"endIndex"`
	Text     string `yaml:"text" json:"text"`
	Deleted  bool   `yaml:"deleted" json:"deleted"`
}

func loadAnnotateListCases(t *testing.T) []annotateListCase {
	t.Helper()
	var fixture struct {
		RequiredNames []string           `yaml:"requiredNames"`
		Cases         []annotateListCase `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(annotateListYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixture.RequiredNames}, names, "annotate list"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// TestAnnotateListShowsAnnotationsOnMessages adds annotations to a session and
// to its messages, reads the session again, and lists them.
func TestAnnotateListShowsAnnotationsOnMessages(t *testing.T) {
	t.Parallel()
	for _, c := range loadAnnotateListCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			seedTestSessionInto(t, dir, testSessionUUID)
			seedAnnotateList(t, dir, c)

			output, err := executeAnnotateCmd(t, dir, []string{"list", testSessionUUID})
			if err != nil {
				t.Fatalf("annotate list: %v\n%s", err, output)
			}
			shown := 0
			for value, message := range c.Shows {
				if !slices.ContainsFunc(strings.Split(output, "\n"), func(line string) bool {
					return strings.Contains(line, "  "+value+" ") && strings.HasSuffix(line, "  "+message)
				}) {
					t.Errorf("no line with %q and %q in\n%s", value, message, output)
				}
				shown++
			}
			if shown == 0 && !strings.Contains(output, "no annotations found") {
				t.Errorf("an empty list says\n%s", output)
			}

			output, err = executeAnnotateCmd(t, dir, []string{"list", "--json", testSessionUUID})
			if err != nil {
				t.Fatalf("annotate list --json: %v\n%s", err, output)
			}
			var document struct {
				SessionID       string `json:"sessionId"`
				AnnotationCount int    `json:"annotationCount"`
				EmptyCode       string `json:"empty_code"`
				Annotations     []struct {
					ID      string                     `json:"id"`
					Value   string                     `json:"value"`
					Message *annotateListMessageFields `json:"message"`
				} `json:"annotations"`
			}
			if err := json.Unmarshal([]byte(output), &document); err != nil {
				t.Fatalf("not one JSON document: %v\n%s", err, output)
			}
			got := map[string]*annotateListMessageFields{}
			for _, annotation := range document.Annotations {
				if annotation.ID == "" {
					t.Error("an annotation has no id")
				}
				got[annotation.Value] = annotation.Message
			}
			if len(got) != len(c.JSON) || len(c.JSON) > 0 && !reflect.DeepEqual(got, c.JSON) {
				t.Errorf("the document holds\n%s", output)
			}
			if document.SessionID != testSessionUUID || document.AnnotationCount != len(c.JSON) || (document.EmptyCode == "") != (len(c.JSON) > 0) || document.Annotations == nil {
				t.Errorf("the document says\n%s", output)
			}
		})
	}
}

func seedAnnotateList(t *testing.T, dir string, c annotateListCase) {
	t.Helper()
	ctx := t.Context()
	dbPath := string(defaults.ResolveDBFilePathWith(dir))
	db, err := openPreparedStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	index := func(texts []string) {
		t.Helper()
		var entries []schema.SessionEntry
		for i, text := range texts {
			entries = append(entries, schema.SessionEntry{
				SessionID: schema.SessionID(testSessionUUID), EntryIndex: i, Harness: ingest.HarnessClaudeCode,
				EntryType: schema.EntryTypeText, Role: schema.RoleAssistant, ContentPreview: &text,
			})
		}
		if err := db.IndexSessionEntries(ctx, schema.SessionID(testSessionUUID), entries); err != nil {
			t.Fatal(err)
		}
	}
	index(c.Messages)
	annotator, err := db.GetAnnotatorIDByName(ctx, "human-web")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range c.Annotations {
		name := a.Type
		switch {
		case name != "":
		case a.Message == nil:
			name = testutil.TestTypeIDSessionApproval
		default:
			name = "quality.turn_flag"
		}
		typeID, err := db.GetAnnotationTypeID(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if a.Message == nil {
			session := testSessionUUID
			_, err = db.CreateAnnotation(ctx, store.CreateAnnotationParams{SessionID: &session, AnnotatorID: annotator, AnnotationTypeID: typeID, Value: a.Value})
		} else {
			end := *a.Message + 1
			if a.Last != nil {
				end = *a.Last + 1
			}
			_, err = db.CreateEntryAnnotation(ctx, ingest.EntryAnnotationParams{
				SessionID: testSessionUUID, EntryIndex: *a.Message, EndIndex: end, AnnotatorID: annotator, AnnotationTypeID: typeID, Value: a.Value,
			})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if c.Later != nil {
		index(c.Later)
	}
	if c.ForgetWords {
		conn, err := sqlite.OpenConn(dbPath, sqlite.OpenReadWrite)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := sqlitex.ExecuteTransient(conn, `UPDATE annotation_target_anchors SET content_fingerprint = NULL`, nil); err != nil {
			t.Fatal(err)
		}
	}
}
