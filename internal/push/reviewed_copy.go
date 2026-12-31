package push

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/schema"
)

// ErrNotAsReviewed says that what would be sent is not what the person
// reviewed: the rules, their choices or the content are other ones now.
var ErrNotAsReviewed = errors.New("this session, your choices or your redaction settings changed since you reviewed it, so nothing was published; look at it again, then publish")

// OutputDigest names everything in a publication that a person can read: the
// messages, the title and the details of the session. The counts, the times and
// the license are not in it. They change while a session goes on, and they are
// not what a review is about. A field this does not name is in the digest.
func (p *Publication) OutputDigest() (findings.Digest, error) {
	fail := func(err error) (findings.Digest, error) {
		return findings.Digest{}, fmt.Errorf("name what a publication shows: %w; nothing was sent", err)
	}
	var content schema.TranscriptContent
	if err := json.Unmarshal(p.Transcript, &content); err != nil {
		return fail(err)
	}
	if detail := content.SessionDetail; detail != nil {
		detail.EndTime, detail.DurationMins = time.Time{}, 0
		detail.TotalTokens, detail.TokensIn, detail.TokensOut = 0, 0, 0
		detail.TurnCount, detail.ToolCallCount = 0, 0
		detail.InputSubmissionCount, detail.ConversationTurnCount = nil, nil
		detail.Scorecard, detail.Outcome = nil, ""
	}
	request := p.Request
	request.Timestamp, request.Stats = schema.AuthoritativeTimestampInfo{}, schema.AuthoritativeSessionStats{}
	request.License, request.ContentHash, request.Client, request.VisibilityIntent = "", "", nil, ""
	if quality := request.Quality; quality != nil {
		request.Quality = &schema.AuthoritativeQualityMetrics{TitleGenerated: quality.TitleGenerated}
	}
	parts := make([]string, 0, 2)
	for _, part := range []any{content, request} {
		raw, err := json.Marshal(part)
		if err != nil {
			return fail(err)
		}
		parts = append(parts, string(raw))
	}
	return findings.DigestOf("peasant/publication-output/v1", parts...), nil
}
