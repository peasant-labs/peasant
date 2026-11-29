package ingest

import (
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest/testfixture"
)

// TestOpenCodeCurrentPartDropWaitsForItsMessage proves a source drop recorded
// for a message the budget stopped before is not charged to that slice, and is
// recorded exactly once when the next slice takes the message. The fixture has
// three messages: a user turn, an assistant the first budget covers, and an
// assistant whose invalid part the source already flagged on the same page.
func TestOpenCodeCurrentPartDropWaitsForItsMessage(t *testing.T) {
	const sessionID = "ses_opencode24budget00000001"
	materialized := testfixture.MaterializeByName(t, "opencode-24-drop-after-budget")
	source := openSemanticSource(t, materialized.Path)
	defer func() {
		if err := source.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	id, err := NewOpenCodeCurrentSessionID(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	pageSize, err := NewOpenCodeCurrentPageSize(10)
	if err != nil {
		t.Fatal(err)
	}

	// The source attaches parts for the whole page, so the drop for the third
	// message exists before the budget decides whether that message is taken.
	page, err := source.CurrentMessages(t.Context(), OpenCodeCurrentPageRequest{SessionID: id, PageSize: pageSize})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.DroppedParts) != 1 || page.DroppedParts[0].MessageID.String() != "msg_budget_second_assistant" {
		t.Fatalf("source drops = %+v, want one for msg_budget_second_assistant", page.DroppedParts)
	}
	var budget int64
	for _, row := range page.Messages {
		if row.Seq.Value() <= 1 {
			budget += openCodeCurrentRowPayloadBytes(row)
		}
	}
	if budget <= 0 {
		t.Fatalf("fixture budget = %d, want the first two messages' payload", budget)
	}

	first, _, omissions, truncation, stop, err := readOpenCodeCurrentProjectionSliceWithOmissions(t.Context(), source, id, pageSize, budget, OpenCodePayloadSize{}, nil, openCodeRowCeiling{})
	if err != nil {
		t.Fatalf("read budgeted first slice: %v", err)
	}
	if len(first.Messages) != 2 {
		t.Fatalf("first slice carried %d messages, want the user and first assistant", len(first.Messages))
	}
	if first.ContentOmitted {
		t.Fatalf("first slice was marked omitted for a message it never took: %+v", omissions)
	}
	if len(omissions) != 0 {
		t.Fatalf("first slice recorded %d omissions for an untaken message: %+v", len(omissions), omissions)
	}
	if !truncation.Truncated {
		t.Fatal("first slice reported no truncation after stopping before the second assistant")
	}
	if stop.cursor == nil || stop.cursor.Seq().Value() != 1 {
		t.Fatalf("first slice cursor = %+v, want the first assistant sequence", stop.cursor)
	}

	second, _, omissions, _, stop, err := readOpenCodeCurrentProjectionSliceWithOmissions(t.Context(), source, id, pageSize, 0, OpenCodePayloadSize{}, stop.cursor, openCodeRowCeiling{})
	if err != nil {
		t.Fatalf("read continuation slice: %v", err)
	}
	if len(second.Messages) != 1 || second.Messages[0].ID != "msg_budget_second_assistant" {
		t.Fatalf("continuation slice = %+v, want the second assistant only", second.Messages)
	}
	if !second.ContentOmitted {
		t.Fatal("continuation slice did not mark the taken message's dropped part omitted")
	}
	if len(omissions) != 1 {
		t.Fatalf("continuation slice recorded %d omissions, want one: %+v", len(omissions), omissions)
	}
	omission := omissions[0]
	if omission.Code != OpenCodeMalformedPartRow || omission.Reason != OpenCodeCurrentPartDropInvalidJSON {
		t.Errorf("omission = %+v, want malformed/data_not_valid_json", omission)
	}
	if omission.MessageID != "msg_budget_second_assistant" || omission.Ordinal != 1 {
		t.Errorf("omission names %q ordinal %d, want msg_budget_second_assistant ordinal 1", omission.MessageID, omission.Ordinal)
	}
	if stop.cursor == nil || stop.cursor.Seq().Value() != 2 || !stop.exhausted {
		t.Fatalf("continuation stop = %+v, want the second assistant and the end of the session", stop)
	}
}
