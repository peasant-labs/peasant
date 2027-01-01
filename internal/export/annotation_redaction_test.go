package export_test

import (
	_ "embed"
	"encoding/json"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/annotation_redaction.yaml
var annotationRedactionYAML []byte

// TestRedactAnnotations keeps the words of the contract and hides the rest.
func TestRedactAnnotations(t *testing.T) {
	t.Parallel()
	type texts struct {
		Type      string `yaml:"type"`
		Value     string `yaml:"value"`
		Reason    string `yaml:"reason"`
		Annotator string `yaml:"annotator"`
	}
	var fixture struct {
		Pattern string   `yaml:"pattern"`
		Hidden  []string `yaml:"hidden"`
		Cases   []struct {
			Name        string            `yaml:"name"`
			Texts       texts             `yaml:",inline"`
			Origin      schema.TypeOrigin `yaml:"origin"`
			Permissible string            `yaml:"permissible"`
			Want        texts             `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(annotationRedactionYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	redactor, err := redact.NewRedactor(redact.Standard, []redact.UserPattern{{ID: "own", Category: redact.CategoryProject, Pattern: fixture.Pattern, Replacement: "<OWN>"}}, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	var stored, want []export.ExportedAnnotation
	var types []store.AnnotationTypeRow
	annotation := func(texts texts) export.ExportedAnnotation {
		return export.ExportedAnnotation{SessionID: testutil.TestSessionUUID, TypeID: texts.Type, Value: texts.Value, Reason: texts.Reason, Annotator: texts.Annotator}
	}
	for _, c := range fixture.Cases {
		stored, want = append(stored, annotation(c.Texts)), append(want, annotation(c.Want))
		kind := store.AnnotationTypeRow{TypeID: c.Texts.Type, Origin: c.Origin, ValueDomainKind: schema.DomainDescribed}
		if c.Permissible != "" {
			kind.ValueDomainKind, kind.ValueConstraint = schema.DomainEnumerated, c.Permissible
		}
		types = append(types, kind)
	}
	got, err := export.RedactAnnotations(stored, types, redactor)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.MarshalIndent(got, "", " ")
	wantJSON, _ := json.MarshalIndent(want, "", " ")
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("exported\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	for _, hidden := range fixture.Hidden {
		if strings.Contains(string(gotJSON), hidden) {
			t.Errorf("the export holds %q", hidden)
		}
	}
}
