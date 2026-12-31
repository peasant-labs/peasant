package push

import (
	"bytes"
	_ "embed"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/annotations_left_out.yaml
var annotationsLeftOutYAML []byte

// TestAnnotationsOfADeletedTranscriptStayHere reads one annotation of each kind
// through the selection a push gives the store.
func TestAnnotationsOfADeletedTranscriptStayHere(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name        string            `yaml:"name"`
			Target      schema.TargetKind `yaml:"target"`
			Session     string            `yaml:"session"`
			Association string            `yaml:"association"`
			Want        bool              `yaml:"want"`
		} `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(annotationsLeftOutYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, c := range fixture.Cases {
		names[c.Name] = true
	}
	if err := testutil.RequireFixtureNames("annotations_left_out.yaml", "case", fixture.RequiredNames, names); err != nil {
		t.Fatal(err)
	}
	result := &PushResult{Sessions: []SessionPushResult{
		{SessionID: "deleted", Status: PushStatusHeld, LeftOut: LeftOutDeleted},
		{SessionID: "online", Status: PushStatusSkipped},
	}}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			reader := &annotationReader{AnnotationSelection: AnnotationSelection{}.WithoutLeftOut(result), kept: map[string]bool{}, sessions: map[string]bool{}}
			row := ingest.AnnotationPushRow{TargetKind: c.Target}
			if c.Session != "" {
				row.SessionID = &c.Session
			}
			if c.Association != "" {
				id := schema.SessionID(c.Association)
				row.AssociationSessionID = &id
			}
			if got := reader.IncludesAnnotation(row); got != c.Want {
				t.Errorf("sent = %v, want %v", got, c.Want)
			}
			if got := reader.IncludesLost(row); got != c.Want {
				t.Errorf("read although its message is gone = %v, want %v", got, c.Want)
			}
			if got := reader.IncludesRetraction(row); got != c.Want {
				t.Errorf("retracted = %v, want %v", got, c.Want)
			}
		})
	}
}
