package export

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil/testimage"
	"github.com/peasant-labs/schema"
)

// TestExportedImagesHaveNoMetadata exports a tool result, and a part Peasant
// could not read, that each hold a photo with a place in it.
func TestExportedImagesHaveNoMetadata(t *testing.T) {
	t.Parallel()
	encode := func(details ...testimage.Detail) string {
		picture, err := testimage.Build(testimage.Picture{Format: testimage.JPEG, Details: details})
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(picture)
	}
	photo, plain := encode(testimage.Place, testimage.Camera), encode()
	redactor, err := NewBaselineRedactor()
	if err != nil {
		t.Fatal(err)
	}
	payload := &schema.SessionDetailPayload{Turns: []schema.TurnDetail{{Role: schema.RoleAssistant, Content: "data:image/jpeg;base64," + photo}}}
	out, err := redactPayload(payload, redactor)
	if err != nil {
		t.Fatal(err)
	}
	if out.Turns[0].Content != "data:image/jpeg;base64,"+plain {
		t.Error("the exported turn does not hold the picture without its place")
	}
	if !strings.Contains(payload.Turns[0].Content, photo) {
		t.Error("the payload the caller holds changed")
	}
	raw, err := json.Marshal(map[string]string{"mimeType": "image/jpeg", "data": photo})
	if err != nil {
		t.Fatal(err)
	}
	retained, err := RedactExportRetained([]schema.RetainedUnknownRecord{{
		SourceRef: "source-0", RecordIndex: 1, Position: 3, Namespace: "record", Kind: "future", Payload: string(raw),
	}}, redactor)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(retained[0].Payload, plain) || strings.Contains(retained[0].Payload, photo) {
		t.Error("the exported unread part does not hold the picture without its place")
	}
}
