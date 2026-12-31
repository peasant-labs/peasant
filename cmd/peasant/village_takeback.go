package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/pull"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// What village unshare and village delete share: whose transcript it is, who
// can read it, and what a person is told when peasant online does not answer.

// copiesStay is said by both commands: taking a transcript back reaches no copy.
const copiesStay = "Anyone who already downloaded a copy keeps it."

// notTranscriptMessage refuses a reference that is neither an id nor a page.
func notTranscriptMessage(ref string) string {
	return fmt.Sprintf("%s is not a transcript. Give its id, or the address of its page on peasant online.", quoted(ref))
}

// takeBackRef reads one transcript id or page address.
func takeBackRef(raw string) (schema.TranscriptID, error) {
	ref, err := pull.ParseTranscriptRef(raw)
	if err != nil {
		return "", errors.New(notTranscriptMessage(raw))
	}
	return ref.ID, nil
}

// takeBackCredentials returns the saved login. nothing is a sentence that says
// what the command did not do.
func takeBackCredentials(cmd *cobra.Command, nothing string) (*auth.Credentials, error) {
	creds, err := auth.LoadCredentialsFrom(configDirOverride(cmd))
	if err != nil {
		return nil, fmt.Errorf("load credentials: %w", err)
	}
	if creds == nil || !creds.IsValid() || creds.VillageURL == "" {
		return nil, fmt.Errorf("You are not logged in. %s Run 'peasant village login' first.", nothing)
	}
	return creds, nil
}

const maxShownTitle = 100

// quoted is text from a transcript or the command line on one line, unable to
// drive the terminal.
func quoted(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1 // such as a character that reverses what follows it
		}
		return r
	}, text)
	text = escapeSnippetControls(strings.TrimSpace(text))
	if utf8.RuneCountInString(text) > maxShownTitle {
		text = string([]rune(text)[:maxShownTitle]) + "..."
	}
	return `"` + text + `"`
}

// transcriptName is how a sentence names a transcript.
func transcriptName(title string, id schema.TranscriptID) string {
	if strings.TrimSpace(title) == "" {
		return "Transcript " + id.String()
	}
	return quoted(title)
}

// namedTranscript is a transcript in a sentence that also names a collective,
// where a bare title could be either.
func namedTranscript(title string, id schema.TranscriptID) string {
	if strings.TrimSpace(title) == "" {
		return "transcript " + id.String()
	}
	return "transcript " + quoted(title)
}

// namedCollective is one or more collectives in a sentence.
func namedCollective(names ...string) string {
	in := make([]string, 0, len(names))
	for _, name := range names {
		in = append(in, quoted(name))
	}
	if len(in) == 1 {
		return "the collective " + in[0]
	}
	return "the collectives " + inWords(in)
}

// accessShare is one collective that holds a transcript, or holds it for its
// owners' approval.
type accessShare struct {
	ID     schema.VillageUUID        `json:"id"`
	Name   string                    `json:"name"`
	Status schema.VillageShareStatus `json:"status"`
}

func liveShare(status schema.VillageShareStatus) bool {
	return status == schema.VillageShareStatusApproved || status == schema.VillageShareStatusPending
}

// liveShares are the collectives of access that hold the transcript now.
func liveShares(access village.TranscriptAccess) []accessShare {
	live := []accessShare{}
	for _, share := range access.Shares {
		if liveShare(share.Status) {
			live = append(live, accessShare{ID: share.CollectiveID, Name: share.Name, Status: share.Status})
		}
	}
	return live
}

// collectivePolicies is who each collective the caller belongs to lets read. A
// collective that is missing has a policy the caller cannot see.
type collectivePolicies map[schema.VillageUUID]schema.VillageGroupDataAccess

func policiesOf(collectives []schema.VillageUserCollective) collectivePolicies {
	policies := make(collectivePolicies, len(collectives))
	for _, collective := range collectives {
		policies[collective.ID] = collective.DataAccess
	}
	return policies
}

// readersOf says who can read a transcript, from peasant online's answer. It
// restates each collective's own policy and decides nothing.
func readersOf(access village.TranscriptAccess, policies collectivePolicies) string {
	switch access.Visibility {
	case schema.VillageTranscriptVisibilityPublic:
		return "It is still public: anyone with the link can read it. To stop that, make it private on peasant online."
	case schema.VillageTranscriptVisibilityPrivate:
		return "Only you can read it."
	}
	var members, waiting, others []string
	for _, share := range liveShares(access) {
		if share.Status == schema.VillageShareStatusPending {
			waiting = append(waiting, share.Name)
			continue
		}
		switch policies[share.ID] {
		case schema.VillageGroupDataAccessMembersOnly:
			members = append(members, share.Name)
		case schema.VillageGroupDataAccessContributors:
			others = append(others, fmt.Sprintf("The members of %s, and everyone who publishes to it, can read it.", namedCollective(share.Name)))
		case schema.VillageGroupDataAccessPublic:
			others = append(others, fmt.Sprintf("The collective %s is public, so anyone may be able to read it.", quoted(share.Name)))
		default:
			others = append(others, fmt.Sprintf("The people who can read %s can read it.", namedCollective(share.Name)))
		}
	}
	var lines []string
	if len(members) > 0 {
		lines = append(lines, fmt.Sprintf("The members of %s can read it.", namedCollective(members...)))
	}
	lines = append(lines, others...)
	if len(waiting) > 0 {
		lines = append(lines, fmt.Sprintf("The owners of %s can read it, to review it.", namedCollective(waiting...)))
	}
	if len(lines) == 0 {
		return "No collective holds it, so only you can read it."
	}
	return strings.Join(lines, " ")
}

// idLines lists transcripts, one on each line.
func idLines(ids []schema.TranscriptID) string {
	lines := make([]string, 0, len(ids))
	for _, id := range ids {
		lines = append(lines, "  "+id.String())
	}
	return strings.Join(lines, "\n")
}

// inWords joins names as a sentence does.
func inWords(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// onlineFailure is a failed request in a --json document: the message a person
// reads, and the status, the code and the whole error behind it.
type onlineFailure struct {
	Message string `json:"message"`
	Status  int    `json:"status,omitempty"`
	Code    string `json:"code,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

func newOnlineFailure(message string, err error) *onlineFailure {
	failure := &onlineFailure{Message: message, Detail: village.ForLog(err)}
	var refusal *village.StatusError
	if errors.As(err, &refusal) {
		failure.Status, failure.Code = refusal.StatusCode, refusal.Code
	}
	return failure
}

// answered reports whether peasant online answered the request behind err, and
// with which status.
func answered(err error) (int, bool) {
	var refusal *village.StatusError
	if errors.As(err, &refusal) {
		return refusal.StatusCode, true
	}
	return 0, false
}

// unanswered reports a request that may have been carried out all the same: the
// connection was lost, or a proxy gave up on peasant online.
func unanswered(err error) bool {
	if status, ok := answered(err); ok {
		gateway := []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}
		return slices.Contains(gateway, status) && village.RefusalSentence(err) == ""
	}
	var transport *url.Error
	return errors.As(err, &transport) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// transcriptGone reports a transcript peasant online no longer serves.
func transcriptGone(err error) bool {
	status, ok := answered(err)
	return ok && (status == http.StatusNotFound || status == http.StatusGone)
}

// whyFailed says in one or two sentences why a request failed and what to do.
func whyFailed(err error) string {
	if sentence := village.RefusalSentence(err); sentence != "" {
		return sentence
	}
	var refusal *village.StatusError
	var transport *url.Error
	switch {
	case errors.As(err, &refusal) && refusal.StatusCode == http.StatusUnauthorized:
		return "Your login no longer works. Run 'peasant village login'."
	case errors.As(err, &refusal):
		return fmt.Sprintf("Peasant online answered with an error (%d). Try again in a few minutes.", refusal.StatusCode)
	case errors.Is(err, village.ErrOwnerNotNamed), errors.Is(err, village.ErrParentNotNamed):
		return "This peasant online is too old for this command."
	case errors.Is(err, village.ErrUnreadableAnswer):
		return "This version of peasant cannot read what peasant online answered. Update peasant, then run the command again."
	case errors.Is(err, village.ErrListChanged):
		return "Your list of transcripts changed at the same time. Run the command again."
	case errors.Is(err, context.Canceled):
		return "The command was stopped."
	case errors.As(err, &transport), errors.Is(err, context.DeadlineExceeded):
		return "Peasant online could not be reached. Check your connection, then run the command again."
	default:
		return err.Error()
	}
}

// whyNotRead says why a transcript could not be taken as the caller's own.
// action is what the command does, as in "delete".
func whyNotRead(id schema.TranscriptID, action string, err error) string {
	switch {
	case transcriptGone(err):
		return fmt.Sprintf("There is no transcript %s that you can read. It may already be deleted.", id)
	case errors.Is(err, village.ErrNotYours):
		return fmt.Sprintf("Transcript %s belongs to someone else. You can only %s your own.", id, action)
	default:
		return fmt.Sprintf("Transcript %s could not be read. %s", id, whyFailed(err))
	}
}
