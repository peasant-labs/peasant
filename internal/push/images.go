package push

import (
	"strings"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/schema"
)

// publishImages rewrites a detail into the published image shape and strips
// local image fields from its entries. Text parts stay. Image parts become
// {type:image, omittedReason:not_published}. Bytes, refs, media, size, and
// dimensions are removed from entries, extras, parts, and earlier history.
func publishImages(detail *schema.SessionDetailPayload, entries []schema.SessionEntry) []schema.SessionEntry {
	if detail != nil {
		publishDetailImages(detail)
	}
	if len(entries) == 0 {
		return entries
	}
	out := make([]schema.SessionEntry, len(entries))
	for i, entry := range entries {
		entry.Extra = ingest.StripPublishedImageExtra(entry.Extra)
		entry.ContentPreview = stripRecordedSizePreview(entry.ContentPreview)
		out[i] = entry
	}
	return out
}

// cloneSessionDetail copies the slices publication rewrites so the caller's
// detail is left unchanged. Scalar fields are copied by the struct assignment.
func cloneSessionDetail(in *schema.SessionDetailPayload) schema.SessionDetailPayload {
	if in == nil {
		return schema.SessionDetailPayload{}
	}
	detail := *in
	detail.Turns = cloneTurns(in.Turns)
	if in.EarlierHistory != nil {
		detail.EarlierHistory = make([]schema.EarlierHistorySection, len(in.EarlierHistory))
		for i, section := range in.EarlierHistory {
			section.Turns = cloneTurns(section.Turns)
			detail.EarlierHistory[i] = section
		}
	}
	return detail
}

func cloneTurns(turns []schema.TurnDetail) []schema.TurnDetail {
	if turns == nil {
		return nil
	}
	out := make([]schema.TurnDetail, len(turns))
	for i, turn := range turns {
		if turn.ContentParts != nil {
			turn.ContentParts = append([]schema.TurnContentPart(nil), turn.ContentParts...)
			for j, part := range turn.ContentParts {
				if part.Image != nil {
					copied := *part.Image
					turn.ContentParts[j].Image = &copied
				}
			}
		}
		out[i] = turn
	}
	return out
}

func stripRecordedSizePreview(text *string) *string {
	if text == nil || !strings.HasPrefix(*text, "image omitted:") {
		return text
	}
	return nil
}

func publishDetailImages(detail *schema.SessionDetailPayload) {
	publishTurns(detail.Turns)
	for i := range detail.EarlierHistory {
		publishTurns(detail.EarlierHistory[i].Turns)
	}
}

func publishTurns(turns []schema.TurnDetail) {
	for i := range turns {
		if strings.HasPrefix(turns[i].Content, "image omitted:") {
			turns[i].Content = ""
		}
		if len(turns[i].ContentParts) == 0 {
			continue
		}
		next := make([]schema.TurnContentPart, len(turns[i].ContentParts))
		for j, part := range turns[i].ContentParts {
			if part.Type != schema.TurnPartTypeImage {
				if part.Type == schema.TurnPartTypeText && strings.HasPrefix(part.Text, "image omitted:") {
					part.Text = ""
				}
				next[j] = part
				continue
			}
			next[j] = schema.TurnContentPart{
				Type:  schema.TurnPartTypeImage,
				Image: &schema.ImagePart{OmittedReason: schema.OmittedReasonNotPublished},
			}
		}
		turns[i].ContentParts = next
	}
}
