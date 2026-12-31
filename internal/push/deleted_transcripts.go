package push

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// Village keeps no list of deleted transcripts, and this computer is not told
// of a deletion. What a run has is its receipts: each names a transcript this
// account published to this Village. Before anything is sent, the run asks
// Village which of those it still holds, in one read for all of them. Only a
// transcript's owner can delete it there and its owner never changes, so one
// that a complete answer leaves out was deleted by this account.
//
// Every other end of that read (no network, a refused login, an older Village
// without the route, an answer that is not one) says nothing about any
// transcript, so the run then sends no session it holds a receipt for and does
// not call its transcript deleted.

// LeftOutReason says why a run leaves a session out for good, until the person
// names it. The empty value is a session that is not left out.
type LeftOutReason string

const (
	// LeftOutDeleted: this account deleted the session's transcript.
	LeftOutDeleted LeftOutReason = "transcript_deleted"
	// LeftOutParentDeleted: this account deleted the transcript of a session
	// that started this one, directly or through other subagent sessions.
	LeftOutParentDeleted LeftOutReason = "parent_transcript_deleted"
)

// Text is the reason as a person reads it after "nothing was sent" or beside
// the session. again is how this caller publishes the session once more.
func (r LeftOutReason) Text(again string) string {
	switch r {
	case LeftOutDeleted:
		return "you deleted its online transcript; to publish it again, " + again
	case LeftOutParentDeleted:
		return "you deleted the online transcript of the session that started it; to publish it again, " + again
	default:
		return ""
	}
}

// LeftOutSummary is what a run says about the sessions it left out, one
// sentence group per reason, or nothing when it left out none.
func LeftOutSummary(result *PushResult) []string {
	if result == nil {
		return nil
	}
	deleted, children := 0, 0
	for _, session := range result.Sessions {
		switch session.LeftOut {
		case LeftOutDeleted:
			deleted++
		case LeftOutParentDeleted:
			children++
		}
	}
	var lines []string
	switch {
	case deleted == 1:
		lines = append(lines, "1 session was left out because you deleted its transcript from village. To publish it again, name it with --session.")
	case deleted > 1:
		lines = append(lines, fmt.Sprintf("%d sessions were left out because you deleted their transcripts from village. To publish one again, name it with --session.", deleted))
	}
	switch {
	case children == 1:
		lines = append(lines, "1 subagent session was left out with the session that started it.")
	case children > 1:
		lines = append(lines, fmt.Sprintf("%d subagent sessions were left out with the sessions that started them.", children))
	}
	return lines
}

// ErrTranscriptStateUnknown marks a session a run did not send because it could
// not learn whether Village still holds the session's transcript.
var ErrTranscriptStateUnknown = errors.New("whether the transcript is still online is not known")

// transcriptStateError is ErrTranscriptStateUnknown with what kept the answer
// away, in words for a person. The answer's own text is not repeated.
type transcriptStateError struct{ cause error }

func (e *transcriptStateError) Error() string {
	var none *noneHeldError
	if errors.As(e.cause, &none) {
		return none.Error()
	}
	why, next := "its answer could not be read", "try again"
	var refusal *village.StatusError
	var unreached *url.Error
	switch {
	case errors.As(e.cause, &refusal) && refusal.StatusCode == http.StatusUnauthorized:
		why, next = "it did not accept your login", "run 'peasant village login', then try again"
	case errors.As(e.cause, &refusal):
		why = fmt.Sprintf("it answered %d", refusal.StatusCode)
	case errors.As(e.cause, &unreached):
		why = "it could not be reached"
	}
	return fmt.Sprintf("village did not say whether this transcript is still there (%s), so nothing was sent; %s", why, next)
}

func (e *transcriptStateError) Unwrap() []error {
	wrapped := []error{ErrTranscriptStateUnknown, e.cause}
	var unreached *url.Error
	if errors.As(e.cause, &unreached) {
		wrapped = append(wrapped, ErrNetwork)
	}
	return wrapped
}

// noneHeldLimit is how many transcripts an account must have published from
// this computer before a site that holds none of them is doubted. Someone can
// delete a few; a site that lost its data, or another one at the same address,
// answers the same way.
const noneHeldLimit = 5

// noneHeldError is a complete answer that holds none of many transcripts.
type noneHeldError struct{ published int }

func (e *noneHeldError) Error() string {
	return fmt.Sprintf("village has none of the %d transcripts published from this computer, so it is not clear that you deleted them, and nothing was sent; if you did, name a session with --session to publish it again", e.published)
}

// onlineState is what a run knows about one session's transcript before it
// sends anything. The zero value is a session with nothing against sending it:
// Village holds its transcript, or this account never published it there.
type onlineState struct {
	leftOut LeftOutReason
	// republish is that the transcript was deleted and the person named the
	// session, so it is published as if it never had been.
	republish bool
	// unknown is why it is not known whether the transcript was deleted.
	unknown error
}

// HeldTranscriptReader is the one read that says which of an account's
// transcripts Village still holds.
type HeldTranscriptReader interface {
	HeldTranscripts(context.Context, []schema.TranscriptID) (map[schema.TranscriptID]bool, error)
}

// receiptReader is what the check reads on this computer.
type receiptReader interface {
	AllPushableSessions(context.Context) ([]ingest.PushSessionRow, error)
	SessionPublications(context.Context, string, string, []string) (map[string]store.PublicationRecord, error)
	SyncParentIdentities(context.Context, []ingest.PushSessionRow) ([]store.ParentIdentityRow, error)
}

// onlineCheck is one run's answer to which transcripts are still online.
type onlineCheck struct {
	site     HeldTranscriptReader
	parents  map[string]string
	named    map[string]bool
	receipts map[string]store.PublicationRecord
	held     map[schema.TranscriptID]bool
	// readErr is why Village did not answer. doubt is why its answer does not
	// show that the person deleted what it leaves out.
	readErr, doubt error
}

// checkOnline asks once about every session of a run, and every session above
// one of them, that this account published. It makes no request when there is
// none.
func checkOnline(ctx context.Context, db receiptReader, site HeldTranscriptReader, creds *auth.Credentials, named []string, sessions []ingest.PushSessionRow) (*onlineCheck, error) {
	parents, err := parentsOf(ctx, db, sessions)
	if err != nil {
		return nil, err
	}
	c := &onlineCheck{site: site, parents: parents, named: make(map[string]bool, len(named))}
	for _, id := range named {
		c.named[id] = true
	}
	ids := make([]string, 0, len(sessions))
	seen := map[string]bool{}
	for _, session := range sessions {
		for id := session.SessionID; id != "" && !seen[id]; id = parents[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if c.receipts, err = receiptsOf(ctx, db, creds, ids); err != nil {
		return nil, err
	}
	asked := transcriptsOf(c.receipts)
	if len(asked) == 0 {
		return c, nil
	}
	if c.held, c.readErr = site.HeldTranscripts(ctx, asked); c.readErr != nil || holdsAny(c.held, asked) {
		return c, nil
	}
	// Village holds none of them. Its answer about everything else published
	// from here says whether that is a deletion or a site without the data.
	all, err := db.AllPushableSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the published sessions: %w; nothing was sent", err)
	}
	others := make([]string, 0, len(all))
	for _, session := range all {
		if !seen[session.SessionID] {
			others = append(others, session.SessionID)
		}
	}
	rest, err := receiptsOf(ctx, db, creds, others)
	if err != nil {
		return nil, err
	}
	published := len(asked) + len(rest)
	if published < noneHeldLimit {
		return c, nil
	}
	if more := transcriptsOf(rest); len(more) > 0 {
		held, err := site.HeldTranscripts(ctx, more)
		if err != nil {
			c.readErr = err
			return c, nil
		}
		if holdsAny(held, more) {
			return c, nil
		}
	}
	c.doubt = &noneHeldError{published: published}
	return c, nil
}

func receiptsOf(ctx context.Context, db receiptReader, creds *auth.Credentials, ids []string) (map[string]store.PublicationRecord, error) {
	receipts, err := db.SessionPublications(ctx, creds.VillageURL, creds.UserID, ids)
	perf.RecorderFromContext(ctx).Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
	if err != nil {
		return nil, fmt.Errorf("read which sessions were published before: %w; nothing was sent", err)
	}
	return receipts, nil
}

func transcriptsOf(receipts map[string]store.PublicationRecord) []schema.TranscriptID {
	ids := make([]schema.TranscriptID, 0, len(receipts))
	for _, receipt := range receipts {
		ids = append(ids, receipt.Receipt.TranscriptID)
	}
	slices.Sort(ids)
	return ids
}

func holdsAny(held map[schema.TranscriptID]bool, ids []schema.TranscriptID) bool {
	return slices.ContainsFunc(ids, func(id schema.TranscriptID) bool { return held[id] })
}

// gone reports whether Village answered and left out the session's transcript.
func (c *onlineCheck) gone(id string) bool {
	receipt, published := c.receipts[id]
	return published && c.readErr == nil && !c.held[receipt.Receipt.TranscriptID]
}

// state decides one session. Naming a session answers for it, and for a
// subagent session under it whose transcript went together with its parent's.
// A subagent session whose own transcript was deleted, while the one of the
// session that started it is still online, was deleted on its own, so it needs
// to be named itself.
func (c *onlineCheck) state(id string) onlineState {
	return c.stateBelow(id, map[string]bool{})
}

func (c *onlineCheck) stateBelow(id string, seen map[string]bool) onlineState {
	seen[id] = true
	_, published := c.receipts[id]
	if published && c.readErr != nil {
		return onlineState{unknown: c.readErr}
	}
	gone := c.gone(id)
	if c.named[id] {
		return onlineState{republish: gone}
	}
	var above onlineState
	// Recorded parents can form a loop, which ends the walk.
	if parent := c.parents[id]; parent != "" && !seen[parent] {
		above = c.stateBelow(parent, seen)
	}
	switch {
	case gone && above.republish:
		return onlineState{republish: true}
	case gone && c.doubt != nil:
		return onlineState{unknown: c.doubt}
	case gone:
		return onlineState{leftOut: LeftOutDeleted}
	case above.leftOut != "":
		return onlineState{leftOut: LeftOutParentDeleted}
	default:
		return onlineState{unknown: above.unknown}
	}
}

// recheck asks again, right before a session is sent, about the transcripts
// that let it through: its own, and those of the sessions above it up to the
// one the person named. An upload can come long after the run's first question.
func (c *onlineCheck) recheck(ctx context.Context, id string) onlineState {
	var chain []string
	seen := map[string]bool{}
	for at := id; at != "" && !seen[at]; at = c.parents[at] {
		seen[at] = true
		if receipt, published := c.receipts[at]; published && c.held[receipt.Receipt.TranscriptID] {
			chain = append(chain, at)
		}
		if c.named[at] {
			break
		}
	}
	if len(chain) == 0 {
		return onlineState{}
	}
	asked := make([]schema.TranscriptID, 0, len(chain))
	for _, at := range chain {
		asked = append(asked, c.receipts[at].Receipt.TranscriptID)
	}
	held, err := c.site.HeldTranscripts(ctx, asked)
	if err != nil {
		return onlineState{unknown: err}
	}
	for i, at := range chain {
		if held[asked[i]] {
			continue
		}
		if at == id {
			return onlineState{leftOut: LeftOutDeleted}
		}
		return onlineState{leftOut: LeftOutParentDeleted}
	}
	return onlineState{}
}

// RepublishedByName returns the sessions of a run that go online as new
// transcripts, because the person named them after deleting the old ones.
// Auto-publish rules leave them out.
func RepublishedByName(ctx context.Context, db receiptReader, site HeldTranscriptReader, creds *auth.Credentials, runCfg PipelineConfig) (map[string]bool, error) {
	all, err := db.AllPushableSessions(ctx)
	if err != nil {
		return nil, err
	}
	sessions, _ := NarrowCandidates(all, runCfg)
	check, err := checkOnline(ctx, db, site, creds, runCfg.NamedSessionIDs, sessions)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, session := range sessions {
		if check.state(session.SessionID).republish {
			out[session.SessionID] = true
		}
	}
	return out, nil
}

// parentsOf maps each session, and each session above it, to the session that
// started it. A session that has none, or whose parent is not known, is absent.
func parentsOf(ctx context.Context, db receiptReader, sessions []ingest.PushSessionRow) (map[string]string, error) {
	parents := map[string]string{}
	read := map[string]bool{}
	for level := sessions; len(level) > 0; {
		for _, session := range level {
			read[session.SessionID] = true
		}
		rows, err := db.SyncParentIdentities(ctx, level)
		perf.RecorderFromContext(ctx).Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
		if err != nil {
			return nil, fmt.Errorf("read which sessions started these sessions: %w; nothing was sent", err)
		}
		level = nil
		for _, row := range rows {
			if row.ParentIdentity == "" || row.ParentIdentity == row.SessionID {
				continue
			}
			parents[row.SessionID] = row.ParentIdentity
			if !read[row.ParentIdentity] {
				read[row.ParentIdentity] = true
				level = append(level, ingest.PushSessionRow{SessionID: row.ParentIdentity})
			}
		}
	}
	return parents, nil
}

// leaveOut splits the sessions a run does not send from the ones it goes on
// with, and gives each one its result. A site that holds none of many
// transcripts fails them all, changed or not: "unchanged" would say that they
// are online.
func (c *onlineCheck) leaveOut(sessions []ingest.PushSessionRow) (kept []ingest.PushSessionRow, out []SessionPushResult) {
	kept = make([]ingest.PushSessionRow, 0, len(sessions))
	for _, session := range sessions {
		state := c.state(session.SessionID)
		switch {
		case state.leftOut != "":
			out = append(out, leftOutResult(session, state.leftOut))
		case state.unknown != nil && c.doubt != nil:
			out = append(out, SessionPushResult{SessionID: session.SessionID, HostSlug: session.HostSlug, Status: PushStatusError, Error: &transcriptStateError{cause: state.unknown}})
		default:
			kept = append(kept, session)
		}
	}
	return kept, out
}

func leftOutResult(session ingest.PushSessionRow, reason LeftOutReason) SessionPushResult {
	return SessionPushResult{SessionID: session.SessionID, HostSlug: session.HostSlug, Status: PushStatusHeld, LeftOut: reason}
}
