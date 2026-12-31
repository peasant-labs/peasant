package village

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

var (
	// ErrNotYours is a transcript the signed-in account can read and does not
	// own.
	ErrNotYours = errors.New("the transcript belongs to someone else")
	// ErrOwnerNotNamed is a transcript read that does not say who owns it, as a
	// Village before the public owner answers.
	ErrOwnerNotNamed = errors.New("peasant online did not say who owns the transcript")
	// ErrParentNotNamed is a transcript list that does not say which transcript
	// started each one, so its subagent transcripts cannot be counted.
	ErrParentNotNamed = errors.New("peasant online did not say which transcripts are subagents")
	// ErrListChanged is a transcript list that changed while it was read, so no
	// count taken from it holds.
	ErrListChanged = errors.New("the transcript list changed while it was read")
)

// OwnTranscript is one transcript the signed-in account owns.
type OwnTranscript struct {
	ID schema.TranscriptID
	// Title is the title Village shows, or "" when it has none.
	Title  string
	Access TranscriptAccess
}

// OwnTranscript reads one transcript and who can read it, and refuses with
// ErrNotYours when owner is not the account that owns it
// (GET /api/v1/transcripts/{id}).
func (c *VillageClient) OwnTranscript(ctx context.Context, owner schema.VillageUUID, id schema.TranscriptID) (OwnTranscript, error) {
	var raw json.RawMessage
	operation := accessOperation(id)
	if err := c.readCollectiveJSON(ctx, operation, transcriptPath(id), &raw); err != nil {
		return OwnTranscript{}, err
	}
	var named struct {
		Transcript struct {
			Title          *string `json:"title"`
			TitleGenerated *string `json:"title_generated"`
		} `json:"transcript"`
		Owner *schema.VillagePublicOwner `json:"owner"`
	}
	var access transcriptAccessAnswer
	for _, into := range []any{&named, &access} {
		if err := decodeVillageJSON(raw, into); err != nil {
			return OwnTranscript{}, fmt.Errorf("%s: %w: %w", operation, ErrUnreadableAnswer, err)
		}
	}
	if named.Owner == nil {
		return OwnTranscript{}, fmt.Errorf("%s: %w", operation, ErrOwnerNotNamed)
	}
	// Village always shows an account its own profile, so an anonymous owner is
	// someone else.
	if !named.Owner.IsAccount(owner) {
		return OwnTranscript{}, fmt.Errorf("%s: %w", operation, ErrNotYours)
	}
	own := OwnTranscript{ID: id}
	for _, title := range []*string{named.Transcript.TitleGenerated, named.Transcript.Title} {
		if title != nil && *title != "" {
			own.Title = *title
		}
	}
	var err error
	own.Access, err = c.accessOf(ctx, id, access)
	return own, err
}

// DeleteTranscript deletes one owned transcript and its stored content
// (DELETE /api/v1/transcripts/{id}). Village decides which subagent transcripts
// go with it, and its answer does not say.
func (c *VillageClient) DeleteTranscript(ctx context.Context, id schema.TranscriptID) error {
	return c.sendChange(ctx, http.MethodDelete, "delete transcript "+id.String(), transcriptPath(id), nil)
}

// listReads is how often the list is read from the start when it changes while
// it is read.
const listReads = 3

// SubagentTranscripts returns the transcripts that are under id, at any depth,
// among everything owner has published. No read answers that for one
// transcript, so this reads owner's whole list. Its number is for a sentence:
// what a deletion takes is Village's to decide.
func (c *VillageClient) SubagentTranscripts(ctx context.Context, owner schema.VillageUser, id schema.TranscriptID) ([]schema.TranscriptID, error) {
	list, err := c.ReadOwnList(ctx, owner)
	if err != nil {
		return nil, err
	}
	return list.SubagentsOf(id)
}

// StillListed returns which of ids owner's list still holds.
func (c *VillageClient) StillListed(ctx context.Context, owner schema.VillageUser, ids []schema.TranscriptID) ([]schema.TranscriptID, error) {
	list, err := c.ReadOwnList(ctx, owner)
	if err != nil {
		return nil, err
	}
	listed := make(map[schema.TranscriptID]bool, len(list.rows))
	for _, row := range list.rows {
		listed[row.id] = true
	}
	left := []schema.TranscriptID{}
	for _, id := range ids {
		if listed[id] {
			left = append(left, id)
		}
	}
	return left, nil
}

// listedTranscript is one row of the list and the transcript that started it.
type listedTranscript struct{ id, parent schema.TranscriptID }

// OwnList is everything one account has published, from one read of its list.
type OwnList struct{ rows []listedTranscript }

// SubagentsOf returns the transcripts that are under id, at any depth. It
// follows the parents the way Village does: when transcripts name
// each other in a circle none is under another, so a step never goes back to
// one above id.
func (l OwnList) SubagentsOf(id schema.TranscriptID) ([]schema.TranscriptID, error) {
	rows := l.rows
	parents := make(map[schema.TranscriptID]schema.TranscriptID, len(rows))
	children := map[schema.TranscriptID][]schema.TranscriptID{}
	for _, row := range rows {
		parents[row.id] = row.parent
		if row.parent != "" {
			children[row.parent] = append(children[row.parent], row.id)
		}
	}
	if _, listed := parents[id]; !listed {
		return nil, fmt.Errorf("transcript %s is not in its owner's list: %w", id, ErrListChanged)
	}
	seen := map[schema.TranscriptID]bool{id: true}
	for above := parents[id]; above != "" && !seen[above]; above = parents[above] {
		seen[above] = true
	}
	under := []schema.TranscriptID{}
	for reached := []schema.TranscriptID{id}; len(reached) > 0; reached = reached[1:] {
		for _, child := range children[reached[0]] {
			if !seen[child] {
				seen[child] = true
				under = append(under, child)
				reached = append(reached, child)
			}
		}
	}
	return under, nil
}

// ReadOwnList reads every transcript owner has published. The list leaves out the
// sessions an agent started and counts them, so those are read as well.
func (c *VillageClient) ReadOwnList(ctx context.Context, owner schema.VillageUser) (OwnList, error) {
	var err error
	for range listReads {
		var rows, agents []listedTranscript
		var agentTotal int
		rows, agentTotal, err = c.wholeList(ctx, owner, "")
		if err == nil && agentTotal > 0 {
			agents, _, err = c.wholeList(ctx, owner, schema.SessionOriginAgent)
		}
		if err == nil {
			return OwnList{rows: append(rows, agents...)}, nil
		}
		if !errors.Is(err, ErrListChanged) {
			break
		}
	}
	return OwnList{}, err
}

func (c *VillageClient) wholeList(ctx context.Context, owner schema.VillageUser, origin schema.SessionOrigin) ([]listedTranscript, int, error) {
	const operation = "list the transcripts you published"
	var rows []listedTranscript
	seen := map[schema.TranscriptID]bool{}
	// An answer carries the page asked for and the next one.
	for page := 1; ; page += 2 {
		query := url.Values{
			"owner":    {owner.GithubUsername},
			"per_page": {strconv.Itoa(int(schema.PageSize100))},
			"page":     {strconv.Itoa(page)},
		}
		if origin != "" {
			query.Set("origin", string(origin))
		}
		var answer listAnswer
		if err := c.readCollectiveJSON(ctx, operation, schemaroute.VillageListTranscripts.Pattern()+"?"+query.Encode(), &answer); err != nil {
			return nil, 0, err
		}
		if !answer.whole() {
			return nil, 0, fmt.Errorf("%s: peasant online did not send the whole page: %w", operation, ErrParentNotNamed)
		}
		for _, row := range append(answer.Transcripts, answer.NextItems...) {
			if !row.Owner.IsAccount(owner.ID) {
				return nil, 0, fmt.Errorf("%s: peasant online listed someone else's transcript: %w", operation, ErrNotYours)
			}
			if row.Transcript.Parent == nil {
				return nil, 0, fmt.Errorf("%s: %w", operation, ErrParentNotNamed)
			}
			var parent *schema.TranscriptID
			if err := json.Unmarshal(row.Transcript.Parent, &parent); err != nil {
				return nil, 0, fmt.Errorf("%s: %w: %w", operation, ErrUnreadableAnswer, err)
			}
			if seen[row.Transcript.ID] {
				return nil, 0, fmt.Errorf("%s: %w", operation, ErrListChanged)
			}
			seen[row.Transcript.ID] = true
			listed := listedTranscript{id: row.Transcript.ID}
			if parent != nil {
				listed.parent = *parent
			}
			rows = append(rows, listed)
		}
		if len(answer.NextItems) == answer.PerPage && len(rows) < *answer.Total {
			continue
		}
		if len(rows) != *answer.Total {
			return nil, 0, fmt.Errorf("%s: %w", operation, ErrListChanged)
		}
		return rows, *answer.AgentTotal, nil
	}
}

// listAnswer is the part of schema.VillageTranscriptListResponse a count needs.
// A field that is absent, as an older Village leaves it, must not read as zero.
type listAnswer struct {
	Transcripts []listRow `json:"transcripts"`
	NextItems   []listRow `json:"next_items"`
	Total       *int      `json:"total"`
	AgentTotal  *int      `json:"agent_total"`
	PerPage     int       `json:"per_page"`
}

// whole reports whether the answer has every field a count needs.
func (a listAnswer) whole() bool {
	counted := a.Total != nil && a.AgentTotal != nil
	return counted && a.NextItems != nil && a.PerPage > 0
}

type listRow struct {
	Transcript struct {
		ID schema.TranscriptID `json:"id"`
		// Parent is the JSON null of a transcript nothing started, and nil only
		// when the key is absent.
		Parent json.RawMessage `json:"parent_transcript_id"`
	} `json:"transcript"`
	Owner schema.VillagePublicOwner `json:"owner"`
}
