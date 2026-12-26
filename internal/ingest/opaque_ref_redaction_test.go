package ingest_test

import (
	_ "embed"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/export"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/opaque_ref_redaction.yaml
var opaqueRefRedactionYAML []byte

// TestRedactionLeavesOpaqueRefsAsTheyAre exports a session detail that has the
// reference in every place a detail holds one, and scans it the way the publish
// screens count what is hidden.
func TestRedactionLeavesOpaqueRefsAsTheyAre(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name string `yaml:"name"`
			Raw  string `yaml:"raw"`
		} `yaml:"cases"`
	}
	if err := yaml.Unmarshal(opaqueRefRedactionYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	names := make(map[string]bool, len(fixture.Cases))
	for _, test := range fixture.Cases {
		names[test.Name] = true
	}
	if err := testutil.RequireFixtureNames("opaque_ref_redaction.yaml", "cases", fixture.RequiredNames, names); err != nil {
		t.Fatal(err)
	}
	baseline, err := export.NewBaselineRedactor()
	if err != nil {
		t.Fatal(err)
	}
	scanner, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			var raw [16]byte
			if n, err := hex.Decode(raw[:], []byte(test.Raw)); err != nil || n != len(raw) {
				t.Fatalf("raw = %q: %d bytes, %v; want %d", test.Raw, n, err, len(raw))
			}
			entry, submission := ingest.EncodeOpaqueRef("e", raw), ingest.EncodeOpaqueRef("s", raw)
			if capitals := strings.ToUpper(entry); scanner.RedactText(capitals) == capitals {
				t.Fatalf("these bytes do not spell a key shape in capitals, so the case proves nothing: %s", test.Raw)
			}
			ref := schema.SourceEntryRef(entry)
			detail := schema.SessionDetailPayload{Turns: []schema.TurnDetail{{
				SourceEntryRef: ref,
				Provenance:     &schema.ContentProvenance{SubmissionRef: schema.SubmissionRef(submission)},
				ToolCalls:      []schema.ToolCallDetail{{CallEntryRef: ref, ResultEntryRef: ref}},
			}}}
			exported, err := export.RedactExported(detail, baseline, "session detail")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(exported.Turns, detail.Turns) {
				t.Errorf("the export changed a reference:\nwas %+v\nis  %+v", detail.Turns, exported.Turns)
			}
			if found := scanner.Detect(entry + "\n" + submission); len(found) != 0 {
				t.Errorf("the scan counts a reference as something to hide: %+v", found)
			}
		})
	}
}
