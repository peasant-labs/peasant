package privacycheck

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/peasant-labs/redact"
)

// TestCountingRedactorChangesNothing proves that the redactor of a check returns
// what the redactor of a publish returns, and that a value hidden because its
// member names a secret counts as a key although no rule matches it.
func TestCountingRedactorChangesNothing(t *testing.T) {
	t.Parallel()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal([]byte(`{"password": "FAKEcanary-99", "notes": ["mail first@example.org", "nothing here"]}`), &document); err != nil {
		t.Fatal(err)
	}
	counting := newCountingRedactor(redactor)
	if got, want := counting.RedactJSON(document), redactor.RedactJSON(document); !reflect.DeepEqual(got, want) {
		t.Errorf("redacted = %v, want %v", got, want)
	}
	kinds := map[HiddenKind]int{}
	for value := range counting.values {
		kinds[value.kind]++
	}
	if want := map[HiddenKind]int{HiddenKeys: 1, HiddenEmails: 1}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("hidden = %v, want %v", kinds, want)
	}
}

// TestHiddenKindRefusesUnknownCategory proves the count fails closed.
func TestHiddenKindRefusesUnknownCategory(t *testing.T) {
	t.Parallel()
	if kind, err := hiddenKindOf(redact.Match{Rule: "custom", Category: "unheard_of"}); err == nil {
		t.Errorf("kind = %q, want an error", kind)
	}
	for _, kind := range AllHiddenKinds {
		if err := kind.Category().Validate(); err != nil {
			t.Errorf("kind %s has no category: %v", kind, err)
		}
	}
}
