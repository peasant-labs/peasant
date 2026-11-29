package ingest

import (
	_ "embed"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/opencode_part_projection_omissions.yaml
var openCodePartProjectionOmissionsYAML []byte

//go:embed testdata/opencode_part_projection_omissions.manifest.yaml
var openCodePartProjectionOmissionsManifestYAML []byte

type openCodePartProjectionOmissionCase struct {
	Name       string `yaml:"name"`
	PartType   string `yaml:"part_type"`
	Data       string `yaml:"data"`
	WantCode   string `yaml:"want_code"`
	WantReason string `yaml:"want_reason"`
}

func loadOpenCodePartProjectionOmissionCases(t testing.TB) (string, []openCodePartProjectionOmissionCase) {
	t.Helper()
	var document struct {
		MessageData string                               `yaml:"message_data"`
		Cases       []openCodePartProjectionOmissionCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(openCodePartProjectionOmissionsYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode OpenCode part projection omission fixture: %v", err)
	}
	var manifest struct {
		RequiredNames []string `yaml:"requiredNames"`
	}
	if err := yaml.Unmarshal(openCodePartProjectionOmissionsManifestYAML, &manifest); err != nil {
		t.Fatalf("decode OpenCode part projection omission manifest: %v", err)
	}
	if document.MessageData == "" || len(document.Cases) == 0 {
		t.Fatal("OpenCode part projection omission fixture is empty")
	}
	present := make(map[string]bool, len(document.Cases))
	for _, testCase := range document.Cases {
		if testCase.Name == "" || present[testCase.Name] {
			t.Fatalf("OpenCode part projection omission case name %q is empty or repeated", testCase.Name)
		}
		present[testCase.Name] = true
		if err := OpenCodeGraphDiagnosticCode(testCase.WantCode).Validate(); err != nil {
			t.Fatalf("case %q names invalid code %q: %v", testCase.Name, testCase.WantCode, err)
		}
		if reason := (OpenCodeCurrentPartDropReason{value: testCase.WantReason}); !reason.IsValid() {
			t.Fatalf("case %q names reason %q outside the typed closed set", testCase.Name, testCase.WantReason)
		}
	}
	for _, required := range manifest.RequiredNames {
		if !present[required] {
			t.Fatalf("OpenCode part projection omission fixture is missing required case %q", required)
		}
	}
	if len(manifest.RequiredNames) != len(document.Cases) {
		t.Fatalf("OpenCode part projection omission manifest names %d cases but the fixture declares %d", len(manifest.RequiredNames), len(document.Cases))
	}
	return document.MessageData, document.Cases
}

// TestOpenCodeCurrentPartProjectionOmissions proves every projection-level part
// check records a typed, accounted omission instead of failing the enclosing
// message: the closed-set type guard, JSON decoding, the type-column agreement,
// and the content decoder each have a case here.
func TestOpenCodeCurrentPartProjectionOmissions(t *testing.T) {
	messageData, cases := loadOpenCodePartProjectionOmissionCases(t)
	for _, testCase := range cases {
		t.Run(testCase.Name, func(t *testing.T) {
			id, err := NewOpenCodeCurrentMessageID("msg_part_omission")
			if err != nil {
				t.Fatal(err)
			}
			sessionID, err := NewOpenCodeCurrentSessionID("ses_part_omission")
			if err != nil {
				t.Fatal(err)
			}
			rowType, err := NewOpenCodeCurrentMessageType("assistant")
			if err != nil {
				t.Fatal(err)
			}
			registry := &openCodeCurrentIdentityRegistry{kinds: make(map[string]string)}
			var omissions []openCodeCurrentPartOmission
			message, err := normalizeOpenCodeCurrentRowWithTraversal(OpenCodeCurrentMessageRow{
				ID:          id,
				SessionID:   sessionID,
				Type:        rowType,
				TimeCreated: 1000,
				TimeUpdated: 1000,
				Data:        messageData,
				Parts: []OpenCodeCurrentPartRow{{
					MessageID:   id,
					Ordinal:     0,
					Type:        OpenCodeCurrentPartType{value: testCase.PartType},
					TimeCreated: 1000,
					TimeUpdated: 1000,
					Data:        testCase.Data,
				}},
			}, registry, UnknownSourcePosition{SourceID: id.String()}, nil, &omissions)
			if err != nil {
				t.Fatalf("normalize assistant row with an undecodable part failed the message: %v", err)
			}
			if len(message.Parts) != 0 {
				t.Fatalf("undecodable part was attached to the message: %+v", message.Parts)
			}
			if len(omissions) != 1 {
				t.Fatalf("recorded %d omissions, want one: %+v", len(omissions), omissions)
			}
			omission := omissions[0]
			if got := string(omission.Code); got != testCase.WantCode {
				t.Errorf("omission code = %q, want %q", got, testCase.WantCode)
			}
			if got := omission.Reason.String(); got != testCase.WantReason {
				t.Errorf("omission reason = %q, want %q", got, testCase.WantReason)
			}
			if omission.Type != testCase.PartType {
				t.Errorf("omission type = %q, want %q", omission.Type, testCase.PartType)
			}
			if omission.Detail == "" {
				t.Error("omission carries no detail")
			}
			if omission.MessageID != id.String() || omission.Ordinal != 0 {
				t.Errorf("omission names %q ordinal %d, want %q ordinal 0", omission.MessageID, omission.Ordinal, id.String())
			}
		})
	}
}
