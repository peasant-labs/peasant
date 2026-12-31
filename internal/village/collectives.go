package village

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"io"
	"net/http"
	"net/url"

	"github.com/peasant-labs/schema"
)

// CollectiveIDPattern is the lowercase form Village emits for a collective,
// and the pattern the contract declares for schema.VillageUUID.
const CollectiveIDPattern = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

var canonicalUUID = regexp.MustCompile(CollectiveIDPattern)

// IsCollectiveID reports whether id is a collective identifier in the form
// Village emits.
func IsCollectiveID(id schema.VillageUUID) bool { return canonicalUUID.MatchString(string(id)) }

// collectivesEndpoint lists the collectives the signed-in user belongs to.
const collectivesEndpoint = "/api/v1/collectives"

// ErrUnreadableAnswer is an answer this version of Peasant cannot read.
var ErrUnreadableAnswer = errors.New("decode peasant online's answer")

// collectiveResponseLimit bounds how much of one collective or share answer is
// read. The answers are small rows; the limit keeps a misbehaving server from
// holding the local server's memory.
const collectiveResponseLimit = 4 << 20

func collectiveRepositoriesPath(id schema.VillageUUID) string {
	return collectivesEndpoint + "/" + url.PathEscape(id.String()) + "/repositories"
}

func transcriptPath(id schema.TranscriptID) string {
	return transcriptEndpoint + url.PathEscape(id.String())
}

func transcriptSharePath(id schema.TranscriptID) string {
	return transcriptPath(id) + "/share"
}

func transcriptUnsharePath(id schema.TranscriptID, collective schema.VillageUUID) string {
	return transcriptSharePath(id) + "/" + url.PathEscape(collective.String())
}

func shareEventsPath(id schema.TranscriptID, collective schema.VillageUUID) string {
	return "/api/v1/users/me/collectives/" + url.PathEscape(collective.String()) + "/transcripts/" + url.PathEscape(id.String()) + "/events"
}

// StatusError is a Village answer outside 2xx to a collective read or a share
// change. Message is Village's own error text when it sent one, so a caller can
// show why Village refused. Code is the machine-readable reason of the routes
// that send one.
type StatusError struct {
	Operation  string
	Path       string
	StatusCode int
	Message    string
	Code       string

	excerpt string
}

func (e *StatusError) Error() string {
	status := refusalWords{code: e.Code}.status(e.StatusCode)
	return fmt.Sprintf("%s: peasant online answered %s for %s: %s", e.Operation, status, e.Path, e.Message)
}

// Sentence is Message when Village wrote it for people, and "" otherwise.
func (e *StatusError) Sentence() string { return sentenceForPeople(e.Message) }

// Excerpt is the start of an answer that had no error text.
func (e *StatusError) Excerpt() string { return e.excerpt }

// statusError is the error of one refused request, remembered for the command
// that made it (see Refusals).
func statusError(ctx context.Context, operation, path string, statusCode int, raw []byte) *StatusError {
	words := readRefusal(raw)
	refusal := &StatusError{Operation: operation, Path: path, StatusCode: statusCode, Message: words.text, Code: words.code, excerpt: words.excerpt}
	RefusalsFrom(ctx).note(refusal)
	return refusal
}

// ListCollectives returns the collectives the signed-in user belongs to, with
// their role in each (GET /api/v1/collectives).
func (c *VillageClient) ListCollectives(ctx context.Context) ([]schema.VillageUserCollective, error) {
	var collectives []schema.VillageUserCollective
	if err := c.readCollectiveJSON(ctx, "list collectives", collectivesEndpoint, &collectives); err != nil {
		return nil, err
	}
	if collectives == nil {
		collectives = []schema.VillageUserCollective{}
	}
	return collectives, nil
}

// ListCollectiveRepositories returns the GitHub repositories linked to one
// collective (GET /api/v1/collectives/{id}/repositories). Village shows a member
// only the rows of accounts their own GitHub account controls.
func (c *VillageClient) ListCollectiveRepositories(ctx context.Context, id schema.VillageUUID) ([]schema.VillageLinkedRepository, error) {
	var response schema.VillageLinkedRepositoriesResponse
	if err := c.readCollectiveJSON(ctx, "list the repositories of collective "+id.String(), collectiveRepositoriesPath(id), &response); err != nil {
		return nil, err
	}
	if response.Repositories == nil {
		response.Repositories = []schema.VillageLinkedRepository{}
	}
	return response.Repositories, nil
}

// TranscriptShare is one collective's current share of a transcript.
type TranscriptShare struct {
	CollectiveID schema.VillageUUID
	Name         string
	Status       schema.VillageShareStatus
}

// TranscriptAccess is who can read one owned transcript on Village now, from
// one read of it.
type TranscriptAccess struct {
	Visibility schema.VillageTranscriptVisibility
	Shares     []TranscriptShare
}

// TranscriptAccess returns the visibility of one owned transcript and every
// collective that holds a current share row of it, with the row's status. The
// transcript read (GET /api/v1/transcripts/{id}) lists every current row in
// "shares" but reports a status only for approved rows, in "enriched_shares".
// The status of any other row, pending or rejected, is the latest event of that
// collective's share history (see LatestShareStatus). A visibility or a status
// outside its closed set fails the read, so a caller never reports access it
// cannot name.
func (c *VillageClient) TranscriptAccess(ctx context.Context, id schema.TranscriptID) (TranscriptAccess, error) {
	var response transcriptAccessAnswer
	operation := accessOperation(id)
	if err := c.readCollectiveJSON(ctx, operation, transcriptPath(id), &response); err != nil {
		return TranscriptAccess{}, err
	}
	return c.accessOf(ctx, id, response)
}

func accessOperation(id schema.TranscriptID) string {
	return "read who can read transcript " + id.String()
}

// transcriptAccessAnswer is what the transcript read says about access.
type transcriptAccessAnswer struct {
	transcriptVisibility
	Shares         []schema.VillageTranscriptShare         `json:"shares"`
	EnrichedShares []schema.VillageEnrichedTranscriptShare `json:"enriched_shares"`
}

// accessOf reads the statuses the answer leaves out and returns the access.
func (c *VillageClient) accessOf(ctx context.Context, id schema.TranscriptID, response transcriptAccessAnswer) (TranscriptAccess, error) {
	operation := accessOperation(id)
	visibility, err := response.known(operation)
	if err != nil {
		return TranscriptAccess{}, err
	}
	approved := make(map[schema.VillageUUID]bool, len(response.EnrichedShares))
	for _, share := range response.EnrichedShares {
		if share.Status != schema.VillageShareStatusApproved {
			return TranscriptAccess{}, fmt.Errorf("%s: peasant online listed collective %q with status %q among the approved shares; the access cannot be reported; update Peasant or check the peasant online version", operation, share.GroupID, share.Status)
		}
		approved[share.GroupID] = true
	}
	shares := make([]TranscriptShare, 0, len(response.Shares))
	for _, row := range response.Shares {
		if row.GroupID == "" {
			return TranscriptAccess{}, fmt.Errorf("%s: peasant online listed a share with no collective; the access cannot be reported; check the peasant online version", operation)
		}
		status := schema.VillageShareStatusApproved
		if !approved[row.GroupID] {
			latest, err := c.LatestShareStatus(ctx, id, row.GroupID)
			if err != nil {
				return TranscriptAccess{}, err
			}
			if latest == "" {
				continue
			}
			status = latest
		}
		shares = append(shares, TranscriptShare{CollectiveID: row.GroupID, Name: row.GroupName, Status: status})
	}
	return TranscriptAccess{Visibility: visibility, Shares: shares}, nil
}

// transcriptVisibility is the visibility of the transcript read.
type transcriptVisibility struct {
	Transcript struct {
		Visibility schema.VillageTranscriptVisibility `json:"visibility"`
	} `json:"transcript"`
}

// known refuses a visibility outside the closed set, so a caller never acts on
// access it cannot name.
func (v transcriptVisibility) known(operation string) (schema.VillageTranscriptVisibility, error) {
	switch visibility := v.Transcript.Visibility; visibility {
	case schema.VillageTranscriptVisibilityPrivate, schema.VillageTranscriptVisibilityShared, schema.VillageTranscriptVisibilityPublic:
		return visibility, nil
	default:
		return "", fmt.Errorf("%s: peasant online returned visibility %q, which is outside the closed set, so the access cannot be reported; update Peasant or check the peasant online version", operation, visibility)
	}
}

// LatestShareStatus returns the status of the latest event of one owned
// transcript's share history in one collective
// (GET /api/v1/users/me/collectives/{groupId}/transcripts/{transcriptId}/events),
// or "" when the transcript was never offered there. Village records every
// share, approval, rejection, and withdrawal as an event, so the latest event
// says what the collective did with the last share. A status outside the
// closed set fails the read.
func (c *VillageClient) LatestShareStatus(ctx context.Context, id schema.TranscriptID, collective schema.VillageUUID) (schema.VillageShareStatus, error) {
	var events []schema.VillageShareEvent
	operation := "read the share history of transcript " + id.String() + " in collective " + collective.String()
	if err := c.readCollectiveJSON(ctx, operation, shareEventsPath(id, collective), &events); err != nil {
		return "", err
	}
	var latest *schema.VillageShareEvent
	for i := range events {
		if !isShareStatus(events[i].Status) {
			return "", fmt.Errorf("%s: peasant online returned status %q, which is outside the closed set, so the access cannot be reported; update Peasant or check the peasant online version", operation, events[i].Status)
		}
		if latest == nil || events[i].EventNum > latest.EventNum {
			latest = &events[i]
		}
	}
	if latest == nil {
		return "", nil
	}
	return latest.Status, nil
}

// TranscriptVisibility returns who can read one owned transcript on Village
// now, from the transcript read (GET /api/v1/transcripts/{id}). A value
// outside the closed set is refused, so a caller never acts on access it
// cannot name.
func (c *VillageClient) TranscriptVisibility(ctx context.Context, id schema.TranscriptID) (schema.VillageTranscriptVisibility, error) {
	var response transcriptVisibility
	operation := "read who can read transcript " + id.String()
	if err := c.readCollectiveJSON(ctx, operation, transcriptPath(id), &response); err != nil {
		return "", err
	}
	return response.known(operation)
}

// ShareTranscript offers one owned transcript to one collective
// (POST /api/v1/transcripts/{id}/share). A 2xx answer means Village took the
// request; it does not say whether the collective accepted the share, holds it
// for its owner's approval, or skipped it, so a caller reads LatestShareStatus
// to learn that. Village answers 409 when the collective already holds a live
// share of the transcript, and also when another request shared it at the same
// moment.
func (c *VillageClient) ShareTranscript(ctx context.Context, id schema.TranscriptID, collective schema.VillageUUID) error {
	return c.ShareTranscriptCollectives(ctx, id, []schema.VillageUUID{collective})
}

// ShareTranscriptCollectives sends the caller's complete requested target set
// in one mutation. Village must validate all targets under its transaction;
// splitting this request into one call per target would lose that atomicity.
func (c *VillageClient) ShareTranscriptCollectives(ctx context.Context, id schema.TranscriptID, collectives []schema.VillageUUID) error {
	if len(collectives) == 0 {
		return fmt.Errorf("share transcript %s: no collective targets were requested; no mutation was sent; explicitly choose at least one collective", id)
	}
	for _, collective := range collectives {
		if !IsCollectiveID(collective) {
			return fmt.Errorf("share transcript %s: a requested collective identifier is malformed; no mutation was sent; choose canonical collective UUIDs", id)
		}
	}
	body, err := json.Marshal(schema.VillageShareTranscriptRequest{GroupIDs: collectives})
	if err != nil {
		return fmt.Errorf("share transcript %s with requested collectives: encode request: %w", id, err)
	}
	return c.sendChange(ctx, http.MethodPost, fmt.Sprintf("share transcript %s with requested collectives %v", id, collectives), transcriptSharePath(id), body)
}

// UnshareTranscript takes one owned transcript back from one collective
// (DELETE /api/v1/transcripts/{id}/share/{groupID}). Its members lose access.
// Village answers 2xx also when the collective held no live share.
func (c *VillageClient) UnshareTranscript(ctx context.Context, id schema.TranscriptID, collective schema.VillageUUID) error {
	return c.sendChange(ctx, http.MethodDelete, "take transcript "+id.String()+" back from collective "+collective.String(), transcriptUnsharePath(id, collective), nil)
}

// These reads and share changes do not go through c.do: they are not stages of
// the push pipeline, so they are neither profiled as one nor reported to the
// run's request observer.
func (c *VillageClient) readCollectiveJSON(ctx context.Context, operation, path string, into any) error {
	req, err := c.newAuthedGet(ctx, c.baseURL+path)
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: reach peasant online: %w", operation, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, collectiveResponseLimit+1))
	if err != nil {
		return fmt.Errorf("%s: read peasant online's answer: %w", operation, err)
	}
	if len(raw) > collectiveResponseLimit {
		return fmt.Errorf("%s: peasant online's answer exceeds the complete-response byte limit; no partial metadata is usable; narrow the source or upgrade peasant online and retry", operation)
	}
	if resp.StatusCode != http.StatusOK {
		return statusError(ctx, operation, path, resp.StatusCode, raw)
	}
	if err := decodeVillageJSON(raw, into); err != nil {
		return fmt.Errorf("%s: %w: %w", operation, ErrUnreadableAnswer, err)
	}
	return nil
}

// sendChange sends one change. It follows no redirect: a client that follows
// one turns a DELETE into a GET, and the page it finds would read as success.
func (c *VillageClient) sendChange(ctx context.Context, method, operation, path string, body []byte) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("%s: create request: %w", operation, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: reach peasant online: %w", operation, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, collectiveResponseLimit))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return statusError(ctx, operation, path, resp.StatusCode, raw)
	}
	return nil
}

func isShareStatus(status schema.VillageShareStatus) bool {
	for _, known := range schema.AllVillageShareStatuses {
		if status == known {
			return true
		}
	}
	return false
}
