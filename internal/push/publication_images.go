package push

import (
	"slices"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/schema"
)

// takeRedactedImages leaves the images a person redacted out of the entries and
// the transcript before their size is measured, so redacting images can bring a
// session under the limit. The redactor still reads what is left. The values it
// is given are not changed.
func takeRedactedImages(redactor ingest.TextRedactor, entries []schema.SessionEntry, detail *schema.SessionDetailPayload) ([]schema.SessionEntry, *schema.SessionDetailPayload) {
	chosen, ok := redactor.(*redactchoice.Redactor)
	if !ok {
		return entries, detail
	}
	entries = slices.Clone(entries)
	for i := range entries {
		for _, text := range []**string{&entries[i].ContentPreview, &entries[i].ToolInput, &entries[i].ToolOutput, &entries[i].Extra} {
			if *text != nil {
				taken := chosen.TakeImages(**text)
				*text = &taken
			}
		}
	}
	if detail == nil {
		return entries, nil
	}
	smaller := *detail
	smaller.Turns = slices.Clone(detail.Turns)
	for i := range smaller.Turns {
		turn := &smaller.Turns[i]
		turn.Content = chosen.TakeImages(turn.Content)
		turn.ToolCalls = slices.Clone(turn.ToolCalls)
		for j := range turn.ToolCalls {
			call := &turn.ToolCalls[j]
			call.Arguments, call.Result = chosen.TakeImages(call.Arguments), chosen.TakeImages(call.Result)
		}
	}
	return entries, &smaller
}

// WithoutImages returns entries without the data of any image.
func WithoutImages(redactor ingest.TextRedactor, entries []schema.SessionEntry) ([]schema.SessionEntry, error) {
	all, err := redactchoice.NewRedactor(redactor, redactchoice.Set{AllImages: true})
	if err != nil {
		return nil, err
	}
	entries, _ = takeRedactedImages(all, entries, nil)
	return entries, nil
}
