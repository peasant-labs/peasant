package export

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/peasant-labs/schema"
)

// Made-up texts a redacted export must not hold.
const (
	everyTextToken = "ghp_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	everyTextEmail = "dana@example.com"
	everyTextHome  = "/Users/dana"
	everyTextValue = everyTextToken + " and " + everyTextEmail + " and " + everyTextHome + "/dev/widgets"
)

// fillEveryText puts the private texts into every free-text field a session
// detail can hold, through every nested object, so a field added to the
// contract later is covered without changing this test. Closed sets and typed
// identifiers keep their zero value: they cannot hold free text. The place of an
// unread part gets a valid coordinate. A model name is left empty because an
// export keeps the exact observed model, as a publication does.
func fillEveryText(value reflect.Value, field string, depth int) int {
	if depth > 12 {
		return 0
	}
	switch value.Kind() {
	case reflect.String:
		if value.Type() != reflect.TypeFor[string]() || strings.Contains(strings.ToLower(field), "model") {
			return 0
		}
		text := everyTextValue
		switch field {
		case "Payload":
			encoded, _ := json.Marshal(map[string]string{"text": everyTextValue})
			text = string(encoded)
		case "SourceRef":
			// Coordinates an adapter builds from fixed paths, never from text.
			text = "source-0"
		case "Pointer":
			text = "/payload"
		}
		value.SetString(text)
		return 1
	case reflect.Pointer:
		next := reflect.New(value.Type().Elem())
		filled := fillEveryText(next.Elem(), field, depth+1)
		if filled > 0 {
			value.Set(next)
		}
		return filled
	case reflect.Slice:
		if value.Type() == reflect.TypeFor[json.RawMessage]() {
			encoded, _ := json.Marshal(everyTextValue)
			value.SetBytes(encoded)
			return 1
		}
		next := reflect.MakeSlice(value.Type(), 1, 1)
		filled := fillEveryText(next.Index(0), field, depth+1)
		if filled > 0 {
			value.Set(next)
		}
		return filled
	case reflect.Struct:
		filled := 0
		for i := range value.NumField() {
			if value.Type().Field(i).IsExported() {
				filled += fillEveryText(value.Field(i), value.Type().Field(i).Name, depth+1)
			}
		}
		return filled
	}
	return 0
}

// TestExportRedactsEveryTextOfASessionDetail fills every text of the exported
// document and looks for what is left.
func TestExportRedactsEveryTextOfASessionDetail(t *testing.T) {
	t.Parallel()
	var detail schema.SessionDetailPayload
	filled := fillEveryText(reflect.ValueOf(&detail).Elem(), "", 0)
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if found := strings.Count(string(raw), everyTextToken); filled < 30 || found < 30 {
		t.Fatalf("filled %d texts and encoded %d; the test no longer covers the document", filled, found)
	}
	engine, err := NewBaselineRedactor()
	if err != nil {
		t.Fatal(err)
	}
	redacted, err := redactPayload(&detail, engine)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(redacted)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{everyTextToken, everyTextEmail, everyTextHome} {
		if at := strings.Index(string(encoded), private); at >= 0 {
			t.Errorf("the export still holds %q: …%s", private, encoded[max(0, at-120):min(len(encoded), at+80)])
		}
	}
	if after, _ := json.Marshal(detail); string(after) != string(raw) {
		t.Error("redacting the export changed the payload it was given")
	}
}
