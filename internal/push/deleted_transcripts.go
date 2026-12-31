package push

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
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
		return "you deleted its transcript from peasant online; to publish it again, " + again
	case LeftOutParentDeleted:
		return "you deleted the transcript of the session that started it from peasant online; to publish it again, " + again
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
		lines = append(lines, "1 session was left out because you deleted its transcript from peasant online. To publish it again, name it with --session.")
	case deleted > 1:
		lines = append(lines, fmt.Sprintf("%d sessions were left out because you deleted their transcripts from peasant online. To publish one again, name it with --session.", deleted))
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
	return fmt.Sprintf("peasant online did not say whether this transcript is still there (%s), so nothing was sent; %s", why, next)
}

func (e *transcriptStateError) Unwrap() []error {
	wrapped := []error{ErrTranscriptStateUnknown, e.cause}
	var unreached *url.Error
	if errors.As(e.cause, &unreached) {
		wrapped = append(wrapped, ErrNetwork)
	}
	return wrapped
}

// onlineState is what a run knows about one session's transcript before it
// sends anything. The zero value is a session with nothing against sending it:
// Village holds its transcript, or this account never published it there.
type onlineState struct {
	leftOut LeftOutReason
	// republish is that the transcript was deleted and the person named the
	// session, so it is published as if it never had been.
	republish bool
	// unknown is why Village's answer is missing, for a session it was asked
	// about.
	unknown error
}

// onlineStates is the state of every session of a run, by session id. A session
// it does not hold has the zero state.
type onlineStates map[string]onlineState

// readOnlineStates decides, before a run sends anything, which of its sessions
// stay out because their transcripts were deleted. It makes no request when
// this account published none of them to this Village.
func (p *Pipeline) readOnlineStates(ctx context.Context, sessions []ingest.PushSessionRow) (onlineStates, error) {
	parents, err := p.parentsOf(ctx, sessions)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(sessions))
	seen := map[string]bool{}
	for _, session := range sessions {
		for id := session.SessionID; id != "" && !seen[id]; id = parents[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	receipts, err := p.store.SessionPublications(ctx, p.creds.VillageURL, p.creds.UserID, ids)
	p.recorder(ctx).Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
	if err != nil {
		return nil, fmt.Errorf("read which sessions were published before: %w; nothing was sent", err)
	}
	if len(receipts) == 0 {
		return onlineStates{}, nil
	}
	asked := make([]schema.TranscriptID, 0, len(receipts))
	for _, id := range ids {
		if receipt, published := receipts[id]; published {
			asked = append(asked, receipt.Receipt.TranscriptID)
		}
	}
	held, readErr := p.transport.HeldTranscripts(ctx, asked)

	named := make(map[string]bool, len(p.runCfg.NamedSessionIDs))
	for _, id := range p.runCfg.NamedSessionIDs {
		named[id] = true
	}
	// gone and unknown answer for one session's own transcript.
	gone := func(id string) bool {
		receipt, published := receipts[id]
		return published && readErr == nil && !held[receipt.Receipt.TranscriptID]
	}
	unknown := func(id string) bool {
		_, published := receipts[id]
		return published && readErr != nil
	}

	states := onlineStates{}
	for _, session := range sessions {
		id := session.SessionID
		var state onlineState
		ancestors := ancestorsOf(id, parents)
		switch {
		case unknown(id):
			state.unknown = readErr
		case named[id] || anySession(ancestors, func(a string) bool { return named[a] }):
			state.republish = gone(id)
		case gone(id):
			state.leftOut = LeftOutDeleted
		case anySession(ancestors, gone):
			state.leftOut = LeftOutParentDeleted
		case anySession(ancestors, unknown):
			state.unknown = readErr
		}
		states[id] = state
	}
	return states, nil
}

// parentsOf maps each session, and each session above it, to the session that
// started it. A session that has none, or whose parent is not known, is absent.
func (p *Pipeline) parentsOf(ctx context.Context, sessions []ingest.PushSessionRow) (map[string]string, error) {
	parents := map[string]string{}
	read := map[string]bool{}
	for level := sessions; len(level) > 0; {
		for _, session := range level {
			read[session.SessionID] = true
		}
		rows, err := p.store.SyncParentIdentities(ctx, level)
		p.recorder(ctx).Count(perf.CounterPushDBReads, 1, perf.UnitCount, nil)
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

// ancestorsOf lists the sessions above id, nearest first. Recorded parents can
// form a loop, which ends the walk.
func ancestorsOf(id string, parents map[string]string) []string {
	var out []string
	seen := map[string]bool{id: true}
	for parent := parents[id]; parent != "" && !seen[parent]; parent = parents[parent] {
		seen[parent] = true
		out = append(out, parent)
	}
	return out
}

func anySession(ids []string, is func(string) bool) bool {
	for _, id := range ids {
		if is(id) {
			return true
		}
	}
	return false
}

// leaveOut splits the sessions a run left out from the ones it goes on with,
// and gives each one it left out its result.
func (s onlineStates) leaveOut(sessions []ingest.PushSessionRow) (kept []ingest.PushSessionRow, out []SessionPushResult) {
	kept = make([]ingest.PushSessionRow, 0, len(sessions))
	for _, session := range sessions {
		reason := s[session.SessionID].leftOut
		if reason == "" {
			kept = append(kept, session)
			continue
		}
		out = append(out, SessionPushResult{SessionID: session.SessionID, HostSlug: session.HostSlug, Status: PushStatusHeld, LeftOut: reason})
	}
	return kept, out
}
