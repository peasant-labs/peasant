package sessionreview

import (
	"reflect"
	"strings"
	"testing"

	"github.com/peasant-labs/schema"
)

// TestDocumentMembersAreContractMembers fails when the contract renames a member
// the walk of a published document knows, which would leave a turn, a tool or an
// attached image unnamed without an error.
func TestDocumentMembersAreContractMembers(t *testing.T) {
	t.Parallel()
	for _, group := range []struct {
		holder  any
		members []string
	}{
		{schema.SessionDetailPayload{}, []string{memberTurns, memberEarlierHistory}},
		{schema.EarlierHistorySection{}, []string{memberTurns}},
		{schema.TurnDetail{}, []string{memberToolCalls, memberRole, memberSourceRef}},
		{schema.ToolCallDetail{}, []string{memberName, memberID, memberArguments, memberResult, memberCallRef, memberResultRef}},
		{schema.TurnContentPart{}, []string{memberImage}},
		{schema.ImagePart{}, []string{memberOmittedReason}},
		{schema.SessionEntry{}, []string{memberExtra}},
	} {
		holder := reflect.TypeOf(group.holder)
		known := map[string]bool{}
		for i := range holder.NumField() {
			// The JSON field name, not a transcript source format.
			// ast-grep-ignore: no-bare-format-literals
			name, _, _ := strings.Cut(holder.Field(i).Tag.Get("json"), ",")
			known[name] = true
		}
		for _, name := range group.members {
			if !known[name] {
				t.Errorf("%s has no member %q", holder, name)
			}
		}
	}
}
