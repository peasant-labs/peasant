package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/collectiveobservations"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

const (
	unshareAllFlag  = "all-collectives"
	nothingUnshared = "Nothing was unshared."
)

type villageUnshareOptions struct {
	collectives []string
	all         bool
	jsonOutput  bool
}

// BuildVillageUnshareCommand constructs `peasant village unshare`.
func BuildVillageUnshareCommand() *cobra.Command {
	var opts villageUnshareOptions
	var sessions []string
	cmd := &cobra.Command{
		Use:   "unshare [<transcript-uuid|url>]...",
		Short: "Take your transcripts out of a collective",
		Long: `Take your own transcripts out of one or more collectives, or out of all of them.

Name a transcript by its UUID or page URL, or a local session by --session or
--sessions-from, and a collective by its name, UUID or page URL, as in
'peasant village share'.

The subagent transcripts of a transcript leave the same collectives with it. If
they cannot be counted, nothing is changed. One that you shared with another
collective stays there.

The command does not ask first. When a transcript leaves its last collective, only
you can read it. A public transcript stays public. The command says who can read
each transcript afterwards. Anyone who already downloaded a copy keeps it. To share
a transcript with the same collective again, use its page on peasant online.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			return runVillageUnshare(cmd, opts, args)
		},
	}
	cmd.Flags().StringArrayVar(&opts.collectives, pushCollectiveFlag, nil, "Take each transcript out of this collective: a name, UUID or page URL (repeatable)")
	cmd.Flags().BoolVar(&opts.all, unshareAllFlag, false, "Take each transcript out of every collective that has it")
	cmd.Flags().StringArrayVar(&sessions, pushSessionFlag, nil, "Unshare the transcript this local session was published as (repeatable)")
	clicontract.RegisterSessionsFrom(cmd)
	cmd.Flags().BoolVar(&opts.jsonOutput, defaults.JSONFlagName, false, "Print one JSON document on stdout")
	flagErrorsSentNothing(cmd)
	return cmd
}

// unshareTranscript is one transcript of the --json document. Visibility,
// Readers and Collectives are peasant online's answer after the change.
type unshareTranscript struct {
	TranscriptID schema.TranscriptID                `json:"transcript_id"`
	SessionID    string                             `json:"session_id,omitempty"`
	Title        string                             `json:"title,omitempty"`
	Visibility   schema.VillageTranscriptVisibility `json:"visibility,omitempty"`
	Readers      string                             `json:"readers,omitempty"`
	Collectives  []accessShare                      `json:"collectives"`
	Steps        []schema.SyncPushStepResult        `json:"steps"`
	// Subagents are the subagent transcripts that were shared there too.
	Subagents []unshareTranscript `json:"subagents,omitempty"`
	Error     *onlineFailure      `json:"error,omitempty"`

	names map[schema.VillageUUID]string
	// family is how many subagent transcripts there are, shared there or not.
	family int
}

type unshareTargetError struct {
	Ref string `json:"ref"`
	onlineFailure
}

type unshareDocument struct {
	Collectives []shareCollective    `json:"collectives"`
	Transcripts []unshareTranscript  `json:"transcripts"`
	Errors      []unshareTargetError `json:"errors"`
	Notes       []string             `json:"notes"`
	clicontract.Meta
	// Refusal names why the run stopped before it changed anything.
	Refusal string `json:"refusal,omitempty"`
}

func runVillageUnshare(cmd *cobra.Command, opts villageUnshareOptions, args []string) error {
	ctx := cmd.Context()
	warnings := clicontract.NewCollector(cmd.ErrOrStderr(), opts.jsonOutput)
	doc := unshareDocument{Collectives: []shareCollective{}, Transcripts: []unshareTranscript{}, Errors: []unshareTargetError{}, Notes: []string{}}
	// refuse ends a run that changed nothing, exit status 3.
	refuse := func(cause error) error {
		if opts.jsonOutput {
			doc.Meta = warnings.Meta("", "")
			doc.Refusal = cause.Error()
			if err := clicontract.WriteJSON(cmd.OutOrStdout(), doc); err != nil {
				return err
			}
		}
		return &pushNothingAttemptedError{cause: cause}
	}

	selection, _, err := resolveExplicitSelection(cmd)
	if err != nil {
		return refuse(err)
	}
	for _, warning := range selection.Warnings {
		warnings.Warn(warning)
	}
	switch {
	case opts.all && len(opts.collectives) > 0:
		return refuse(fmt.Errorf("Give --collective or --%s, not both. %s", unshareAllFlag, nothingUnshared))
	case !opts.all && len(opts.collectives) == 0:
		return refuse(fmt.Errorf("Say which collective, with --collective and its name, or give --%s. %s", unshareAllFlag, nothingUnshared))
	case slices.ContainsFunc(opts.collectives, func(value string) bool { return strings.TrimSpace(value) == "" }):
		return refuse(fmt.Errorf("A --collective value is empty. %s", nothingUnshared))
	case len(args) == 0 && len(selection.IDs) == 0:
		return refuse(fmt.Errorf("Say which transcript: give its id or page address, or --session. %s", nothingUnshared))
	}
	creds, err := takeBackCredentials(cmd, nothingUnshared)
	if err != nil {
		return refuse(err)
	}
	// The history kept on this computer follows the change, as it does for a
	// share.
	db, closeDB, err := openDB(cmd)
	if err != nil {
		return refuse(err)
	}
	defer closeDB()

	client := village.NewVillageClient(creds.VillageURL, creds.APIKey, village.NewPooledHTTPClient(creds.VillageURL, 1))
	owner, err := client.VerifyUser(ctx)
	if err != nil {
		return refuse(&readableError{text: whyFailed(err) + " " + nothingUnshared, cause: err})
	}

	targets := unshareTargets(ctx, db, creds, &doc, args, selection.IDs)
	var owned []shareTarget
	var before []village.OwnTranscript
	for _, target := range targets {
		own, err := client.OwnTranscript(ctx, owner.ID, target.Transcript)
		if err != nil {
			doc.Errors = append(doc.Errors, unshareTargetError{Ref: targetRef(target), onlineFailure: *newOnlineFailure(whyNotRead(target.Transcript, "unshare", err), err)})
			continue
		}
		owned, before = append(owned, target), append(before, own)
	}

	// The collectives the caller belongs to give names to --collective and say
	// who each one lets read. Without a name to find, a failed read only makes
	// the closing sentence less precise.
	memberships, err := client.ListCollectives(ctx)
	if err != nil && !opts.all && len(owned) > 0 {
		return refuse(&readableError{text: fmt.Sprintf("Your collectives could not be read. %s %s", whyFailed(err), nothingUnshared), cause: err})
	}
	policies := policiesOf(memberships)
	if !opts.all && len(owned) > 0 {
		doc.Collectives, err = namedCollectives(opts.collectives, memberships, before)
		if err != nil {
			return refuse(err)
		}
	}

	from := make([][]shareCollective, len(owned))
	for i := range owned {
		from[i] = doc.Collectives
		if opts.all {
			from[i] = heldBy(before[i].Access)
		}
	}
	if opts.all {
		for _, one := range slices.Concat(from...) {
			if !slices.Contains(doc.Collectives, one) {
				doc.Collectives = append(doc.Collectives, one)
			}
		}
	}
	families, err := readFamilies(ctx, client, owner, before, from)
	if err != nil {
		return refuse(&readableError{text: "Its subagent transcripts could not be counted, so nothing was unshared. " + whyFailed(err), cause: err})
	}

	sharer := &unsharer{cmd: cmd, db: db, creds: creds, client: client}
	for i, target := range owned {
		entry := sharer.unshare(ctx, target, before[i], from[i], false, policies)
		entry.family = families[i].size
		for _, subagent := range families[i].shared {
			held := heldBy(subagent.Access)
			there := slices.DeleteFunc(slices.Clone(from[i]), func(one shareCollective) bool {
				return !slices.ContainsFunc(held, func(share shareCollective) bool { return share.ID == one.ID })
			})
			entry.Subagents = append(entry.Subagents, sharer.unshare(ctx, shareTarget{Transcript: subagent.ID}, subagent, there, true, policies))
		}
		doc.Transcripts = append(doc.Transcripts, entry)
	}
	if sharer.refusal != nil {
		doc.Transcripts = []unshareTranscript{}
		return refuse(sharer.refusal)
	}
	if sharer.changed {
		doc.Notes = append(doc.Notes, copiesStay)
	}
	if sharer.historyBehind {
		doc.Notes = append(doc.Notes, "The history on this computer could not be updated. Run 'peasant village collectives fetch' to update it.")
	}

	failures := unshareFailures(doc)
	empty, reason := clicontract.EmptyCode(""), ""
	if failures == 0 && !sharer.changed {
		empty, reason = clicontract.EmptyNothingChanged, "None of these transcripts was shared there, so nothing changed."
	}
	doc.Meta = warnings.Meta(empty, reason)
	var failed error
	switch {
	case failures > 0 && !sharer.sent:
		failed = errors.New(nothingUnshared)
		doc.Refusal = nothingUnshared
	case failures > 0:
		failed = errors.New("Not everything was unshared. What happened to each transcript is written above.")
	}
	if opts.jsonOutput {
		if err := clicontract.WriteJSON(cmd.OutOrStdout(), doc); err != nil {
			return err
		}
	} else {
		printUnshareDocument(cmd.OutOrStdout(), cmd.ErrOrStderr(), doc)
	}
	if failed != nil && !sharer.sent {
		return &pushNothingAttemptedError{cause: failed}
	}
	return failed
}

func targetRef(target shareTarget) string {
	if target.SessionID != "" {
		return target.SessionID
	}
	return target.Transcript.String()
}

// unshareTargets resolves the references and sessions as village share does,
// and records in doc each one that names no transcript.
func unshareTargets(ctx context.Context, db *store.Store, creds *auth.Credentials, doc *unshareDocument, refs, sessions []string) []shareTarget {
	targets, failed := resolveShareTargets(ctx, db, creds, refs, sessions)
	for _, one := range failed {
		message := one.Message
		switch {
		case one.unpublished:
			message = fmt.Sprintf("Session %s was not published from this computer with this login. Give the transcript's id or page address instead.", one.Ref)
		case slices.Contains(refs, one.Ref):
			message = notTranscriptMessage(one.Ref)
		}
		doc.Errors = append(doc.Errors, unshareTargetError{Ref: one.Ref, onlineFailure: onlineFailure{Message: message}})
	}
	return targets
}

// namedCollectives resolves each --collective value among the collectives the
// caller belongs to and those that have one of the transcripts: a transcript
// can stay in a collective its owner has left.
func namedCollectives(values []string, memberships []schema.VillageUserCollective, transcripts []village.OwnTranscript) ([]shareCollective, error) {
	var known []shareCollective
	add := func(id schema.VillageUUID, name string) {
		if !slices.ContainsFunc(known, func(one shareCollective) bool { return one.ID == id }) {
			known = append(known, shareCollective{ID: id, Name: name})
		}
	}
	for _, own := range transcripts {
		for _, share := range liveShares(own.Access) {
			add(share.ID, share.Name)
		}
	}
	for _, collective := range memberships {
		add(collective.ID, collective.Name)
	}
	named := []shareCollective{}
	for _, value := range values {
		candidate, err := collectiveRefCandidate(value)
		if err != nil {
			return nil, fmt.Errorf("%s is not a collective's page. Give the collective's name, id or page address. %s", quoted(value), nothingUnshared)
		}
		id, isID := collectiveRefUUID(candidate)
		var found []shareCollective
		for _, one := range known {
			matches := one.ID == id
			if !isID {
				matches = strings.EqualFold(strings.TrimSpace(one.Name), candidate)
			}
			if matches {
				found = append(found, one)
			}
		}
		switch {
		case len(found) == 0:
			return nil, fmt.Errorf("There is no collective %s among yours, or among those that have these transcripts. %s", quoted(candidate), nothingUnshared)
		case len(found) > 1:
			ids := make([]string, 0, len(found))
			for _, one := range found {
				ids = append(ids, one.ID.String())
			}
			return nil, fmt.Errorf("%d collectives are called %s. Give the id of the one you mean: %s. %s", len(found), quoted(candidate), strings.Join(ids, ", "), nothingUnshared)
		}
		if !slices.Contains(named, found[0]) {
			named = append(named, found[0])
		}
	}
	return named, nil
}

// heldBy are the collectives that hold a transcript now.
func heldBy(access village.TranscriptAccess) []shareCollective {
	held := []shareCollective{}
	for _, share := range liveShares(access) {
		held = append(held, shareCollective{ID: share.ID, Name: share.Name})
	}
	return held
}

// subagentFamily is the subagent transcripts of one transcript: how many there
// are, and those that are in a collective the transcript is taken out of.
type subagentFamily struct {
	size   int
	shared []village.OwnTranscript
}

// readFamilies reads the subagent transcripts of each transcript before anything
// is changed. What is counted afterwards is what was read here, because peasant
// online may take them out by itself together with the transcript. One that is
// named in the run as well is left to its own turn.
func readFamilies(ctx context.Context, client *village.VillageClient, owner schema.VillageUser, transcripts []village.OwnTranscript, from [][]shareCollective) ([]subagentFamily, error) {
	families := make([]subagentFamily, len(transcripts))
	if len(slices.Concat(from...)) == 0 {
		return families, nil
	}
	list, err := client.ReadOwnList(ctx, owner)
	if err != nil {
		return nil, err
	}
	named := map[schema.TranscriptID]bool{}
	for _, own := range transcripts {
		named[own.ID] = true
	}
	read := map[schema.TranscriptID]village.TranscriptAccess{}
	for i, own := range transcripts {
		if len(from[i]) == 0 {
			continue
		}
		under, err := list.SubagentsOf(own.ID)
		if err != nil {
			return nil, err
		}
		families[i].size = len(under)
		for _, id := range under {
			if named[id] {
				continue
			}
			access, known := read[id]
			if !known {
				if access, err = client.TranscriptAccess(ctx, id); transcriptGone(err) {
					continue
				}
				if err != nil {
					return nil, err
				}
				read[id] = access
			}
			there := slices.ContainsFunc(heldBy(access), func(share shareCollective) bool {
				return slices.ContainsFunc(from[i], func(one shareCollective) bool { return one.ID == share.ID })
			})
			if there {
				families[i].shared = append(families[i].shared, village.OwnTranscript{ID: id, Access: access})
			}
		}
	}
	return families, nil
}

// unsharer sends the changes of one run.
type unsharer struct {
	cmd    *cobra.Command
	db     *store.Store
	creds  *auth.Credentials
	client *village.VillageClient

	sharer push.CollectiveSharer
	// refusal is a run that could not start changing anything.
	refusal error
	// lost is that peasant online stopped answering, so nothing more is sent.
	lost bool
	// sent is that a change request went out, and changed that one took effect.
	sent, changed bool
	// historyBehind is that the history on this computer misses a change.
	historyBehind bool
}

const (
	unshareNotTried = "This was not tried, because peasant online stopped answering."
	// unshareUndecided is a change whose answer was lost. It can still be under
	// way, so a share that is still there now proves nothing.
	unshareUndecided = "Peasant online did not answer, so this may or may not be done. Run the command again to check."
)

// unshare takes one transcript out of collectives. subagent is that it follows
// another transcript, which peasant online may have taken it out with already.
func (u *unsharer) unshare(ctx context.Context, target shareTarget, before village.OwnTranscript, collectives []shareCollective, subagent bool, policies collectivePolicies) unshareTranscript {
	entry := unshareTranscript{TranscriptID: target.Transcript, SessionID: target.SessionID, Title: before.Title, Steps: []schema.SyncPushStepResult{}, names: map[schema.VillageUUID]string{}}
	held := map[schema.VillageUUID]bool{}
	for _, share := range liveShares(before.Access) {
		held[share.ID] = true
	}
	sent := false
	for _, collective := range collectives {
		id := collective.ID
		entry.names[id] = collective.Name
		step := schema.SyncPushStepResult{Step: schema.SyncPushStepRemoveCollective, CollectiveID: &id}
		switch {
		case !held[id]:
			step.Outcome, step.Reason = schema.SyncPushStepSkipped, "it was not shared there"
		case u.lost:
			step.Outcome, step.Reason = schema.SyncPushStepFailed, unshareNotTried
		default:
			if !u.ready(ctx) {
				return entry
			}
			sent, u.sent = true, true
			step.Outcome = schema.SyncPushStepSucceeded
			err := u.sharer.UnshareTranscript(ctx, target.Transcript, id)
			if push.WithdrawalConfirmed(err) {
				u.historyBehind, err = true, nil
			}
			if err != nil {
				step.Outcome, step.Reason = schema.SyncPushStepFailed, whyFailed(err)
				if unanswered(err) {
					u.lost, step.Reason = true, unshareUndecided
				}
				entry.Error = newOnlineFailure(step.Reason, err)
			}
		}
		entry.Steps = append(entry.Steps, step)
	}

	after := before.Access
	if sent || (subagent && u.lost) {
		var err error
		if after, err = u.client.TranscriptAccess(ctx, target.Transcript); err != nil {
			if !sent {
				for i := range entry.Steps {
					entry.Steps[i].Reason = unshareUndecided
				}
			}
			u.changed = u.changed || entry.took()
			entry.Error = newOnlineFailure("Who can read it now could not be read. "+whyFailed(err), err)
			return entry
		}
	}
	entry.Visibility, entry.Collectives, entry.Readers = after.Visibility, liveShares(after), readersOf(after, policies)
	entry.settle()
	u.changed = u.changed || entry.took()
	return entry
}

// ready prepares the recorded sharer before the first change.
func (u *unsharer) ready(ctx context.Context) bool {
	if u.sharer != nil || u.refusal != nil {
		return u.refusal == nil
	}
	observations := collectiveobservations.New(collectiveobservations.Dependencies{Store: u.db, ConfigHome: configDirOverride(u.cmd), NewIdentityReader: func(auth.Credentials) collectiveobservations.IdentityReader { return u.client }})
	sharer, err := push.ObserveSharer(ctx, observations, time.Now, u.creds, u.client)
	if err != nil {
		u.refusal = &readableError{text: whyFailed(err) + " " + nothingUnshared, cause: err}
		return false
	}
	u.sharer = sharer
	return true
}

// took reports whether a collective lost the transcript.
func (t *unshareTranscript) took() bool {
	return slices.ContainsFunc(t.Steps, func(step schema.SyncPushStepResult) bool { return step.Outcome == schema.SyncPushStepSucceeded })
}

// settle corrects each step by what peasant online says afterwards: a change
// whose answer was lost may have been made, and one it confirmed must show.
func (t *unshareTranscript) settle() {
	still := map[schema.VillageUUID]bool{}
	for _, share := range t.Collectives {
		still[share.ID] = true
	}
	failed := false
	for i := range t.Steps {
		step := &t.Steps[i]
		switch {
		case step.Outcome == schema.SyncPushStepFailed && !still[*step.CollectiveID]:
			step.Outcome, step.Reason = schema.SyncPushStepSucceeded, ""
		case step.Outcome == schema.SyncPushStepSucceeded && still[*step.CollectiveID]:
			step.Outcome, step.Reason = schema.SyncPushStepFailed, "Peasant online confirmed the change, but still lists the transcript there."
		}
		failed = failed || step.Outcome == schema.SyncPushStepFailed
	}
	if !failed {
		t.Error = nil
	}
}

func unshareFailures(doc unshareDocument) int {
	failures := len(doc.Errors)
	for _, entry := range doc.Transcripts {
		if entry.failed() {
			failures++
		}
		for _, subagent := range entry.Subagents {
			if subagent.failed() {
				failures++
			}
		}
	}
	return failures
}

func (t *unshareTranscript) failed() bool {
	return t.Error != nil || t.stepFailed() != nil
}

// stepFailed is the first change that did not work, or nil.
func (t *unshareTranscript) stepFailed() *schema.SyncPushStepResult {
	for i := range t.Steps {
		if t.Steps[i].Outcome == schema.SyncPushStepFailed {
			return &t.Steps[i]
		}
	}
	return nil
}

func printUnshareDocument(stdout, stderr io.Writer, doc unshareDocument) {
	for _, entry := range doc.Transcripts {
		name := namedTranscript(entry.Title, entry.TranscriptID)
		var out, never []string
		for _, step := range entry.Steps {
			collective := entry.names[*step.CollectiveID]
			switch step.Outcome {
			case schema.SyncPushStepSucceeded:
				out = append(out, collective)
			case schema.SyncPushStepSkipped:
				never = append(never, collective)
			}
		}
		if len(out) > 0 {
			fmt.Fprintf(stdout, "The %s is no longer shared with %s.\n", name, namedCollective(out...))
		}
		if len(never) > 0 {
			line := "The %s was not shared with %s, so nothing changed there.\n"
			if len(entry.Subagents) > 0 {
				line = "The %s was not shared with %s.\n"
			}
			fmt.Fprintf(stdout, line, name, namedCollective(never...))
		}
		if len(entry.Steps) == 0 {
			fmt.Fprintf(stdout, "The %s is not shared with any collective, so nothing changed.\n", name)
		}
		for _, step := range entry.Steps {
			if step.Outcome != schema.SyncPushStepFailed {
				continue
			}
			collective := namedCollective(entry.names[*step.CollectiveID])
			if step.Reason == unshareUndecided {
				fmt.Fprintf(stderr, "Peasant online did not answer, so the %s may or may not still be shared with %s. Run the command again to check.\n", name, collective)
				continue
			}
			fmt.Fprintf(stderr, "The %s is still shared with %s. %s\n", name, collective, step.Reason)
		}
		printUnsharedSubagents(stdout, stderr, entry)
		if entry.Readers == "" {
			if entry.Error != nil {
				fmt.Fprintln(stderr, entry.Error.Message)
			}
			continue
		}
		fmt.Fprintln(stdout, entry.Readers)
	}
	for _, failed := range doc.Errors {
		fmt.Fprintln(stderr, failed.Message)
	}
	for _, note := range doc.Notes {
		fmt.Fprintln(stdout, note)
	}
}

// printUnsharedSubagents says what happened to the subagent transcripts that
// were shared there too. It names each one that a person still has to look at.
func printUnsharedSubagents(stdout, stderr io.Writer, entry unshareTranscript) {
	var out, open []schema.TranscriptID
	var still, unread []subagentsBecause
	for _, subagent := range entry.Subagents {
		id := subagent.TranscriptID
		if step := subagent.stepFailed(); step != nil {
			still = because(still, step.Reason, id)
			continue
		}
		out = append(out, id)
		switch {
		case subagent.Error != nil:
			unread = because(unread, subagent.Error.Message, id)
		case subagent.Visibility == schema.VillageTranscriptVisibilityPublic, len(subagent.Collectives) > 0:
			open = append(open, id)
		}
	}
	if len(out) > 0 {
		who, is := someSubagents(len(out), entry.family)
		if entry.took() {
			fmt.Fprintf(stdout, "%s %s no longer shared there either.\n", who, is)
		} else {
			was := map[string]string{"is": "was", "are": "were"}[is]
			fmt.Fprintf(stdout, "%s %s shared there, and no longer %s.\n", who, was, is)
		}
	}
	for _, group := range still {
		who, is := someSubagents(len(group.ids), entry.family)
		line := fmt.Sprintf("%s %s still shared there. %s", who, is, group.reason)
		if group.reason == unshareUndecided {
			line = fmt.Sprintf("Peasant online did not answer, so %s may or may not still be shared there.", strings.Replace(who, "Its", "its", 1))
		}
		fmt.Fprintf(stderr, "%s\n%s\nTo take one out, run 'peasant village unshare' with its id.\n", line, idLines(group.ids))
	}
	for _, group := range unread {
		fmt.Fprintf(stderr, "%s This is about its subagent transcripts:\n%s\n", group.reason, idLines(group.ids))
	}
	if len(open) > 0 {
		who, is := someSubagents(len(open), entry.family)
		they := map[string]string{"is": "it is", "are": "they are"}[is]
		fmt.Fprintf(stdout, "%s can still be read by other people, because %s public or shared with another collective:\n%s\n", who, they, idLines(open))
	}
}

// subagentsBecause are the subagent transcripts that share one reason.
type subagentsBecause struct {
	reason string
	ids    []schema.TranscriptID
}

func because(groups []subagentsBecause, reason string, id schema.TranscriptID) []subagentsBecause {
	for i := range groups {
		if groups[i].reason == reason {
			groups[i].ids = append(groups[i].ids, id)
			return groups
		}
	}
	return append(groups, subagentsBecause{reason: reason, ids: []schema.TranscriptID{id}})
}

// someSubagents names count of the family subagent transcripts of one
// transcript, with the verb that fits.
func someSubagents(count, family int) (who, is string) {
	switch {
	case count == 1 && family == 1:
		return "Its subagent transcript", "is"
	case count == family:
		return fmt.Sprintf("Its %d subagent transcripts", count), "are"
	case count == 1:
		return "1 of its subagent transcripts", "is"
	default:
		return fmt.Sprintf("%d of its subagent transcripts", count), "are"
	}
}
