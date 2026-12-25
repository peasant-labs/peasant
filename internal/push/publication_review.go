package push

import (
	"encoding/json"
	"fmt"

	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// unreadPartsError refuses a transcript that still holds something peasant
// could not read. Every production path leaves those parts out when it reads
// the session, so this is the last check, not the rule.
func unreadPartsError(count int) error {
	return fmt.Errorf("build the transcript content for publication: it still holds %d part(s) peasant can't read, which no review can show; nothing uploaded; read the session through push.LoadPublicationInput, which leaves them out", count)
}

// PublicationReviewText validates the upload's actual redaction path, then
// exposes unredacted text to the local consent scanner. The content holds only
// what is published: the parts peasant could not read are already left out.
func PublicationReviewText(content schema.TranscriptContent, redactor redact.JSONRedactor) (string, error) {
	if _, err := marshalBuiltTranscriptContent(content, redactor); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
