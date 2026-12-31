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

The subagent transcripts of a transcript leave the same collectives with it, also
when the transcript itself is no longer there. With --all-collectives they leave
every collective they are in. If they cannot be counted, nothing is changed.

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
	// Subagents are the subagent transcripts that a change was meant for, or
	// that other people can still read.
	Subagents []unshareTranscript `json:"subagents,omitempty"`
	Error     *onlineFailure      `json:"error,omitempty"`

	names map[schema.VillageUUID]string
	// family is how many subagent transcripts there are, and named those of them
	// that the run names as well, so they have an entry of their own.
	family int
	named  []unshareTranscript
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
	families, err := readFamilies(ctx, client, owner, before)
	if err != nil {
		return refuse(&readableError{text: "Its subagent transcripts could not be counted, so nothing was unshared. " + whyFailed(err), cause: err})
	}
	if !opts.all && len(owned) > 0 {
		doc.Collectives, err = namedCollectives(opts.collectives, memberships, slices.Concat(before, slices.Concat(families...)))
		if err != nil {
			return refuse(err)
		}
	}
	// leaves is where one transcript of the run is taken out of: with
	// --all-collectives wherever it is, and else the named collectives.
	leaves := func(own village.OwnTranscript) []shareCollective {
		if !opts.all {
			return doc.Collectives
		}
		held := heldBy(own.Access)
		for _, one := range held {
			if !slices.Contains(doc.Collectives, one) {
				doc.Collectives = append(doc.Collectives, one)
			}
		}
		return held
	}

	named := map[schema.TranscriptID]bool{}
	for _, own := range before {
		named[own.ID] = true
	}
	sharer := &unsharer{cmd: cmd, db: db, creds: creds, client: client}
	for i, target := range owned {
		entry := sharer.unshare(ctx, target, before[i], leaves(before[i]), policies)
		entry.family = len(families[i])
		for _, subagent := range families[i] {
			if named[subagent.ID] {
				continue // it has its own turn
			}
			held := heldBy(subagent.Access)
			there := slices.DeleteFunc(slices.Clone(leaves(subagent)), func(one shareCollective) bool {
				return !slices.ContainsFunc(held, func(share shareCollective) bool { return share.ID == one.ID })
			})
			if len(there) > 0 || openToOthers(subagent.Access.Visibility, len(held)) {
				entry.Subagents = append(entry.Subagents, sharer.unshare(ctx, shareTarget{Transcript: subagent.ID}, subagent, there, policies))
			}
		}
		doc.Transcripts = append(doc.Transcripts, entry)
	}
	for i := range doc.Transcripts {
		entry := &doc.Transcripts[i]
		for _, other := range doc.Transcripts {
			if slices.ContainsFunc(families[i], func(own village.OwnTranscript) bool { return own.ID == other.TranscriptID }) {
				entry.named = append(entry.named, other)
			}
		}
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
		for i := range doc.Transcripts {
			var readers []string
			for _, line := range doc.Transcripts[i].readerLines() {
				readers = append(readers, line.text+".")
			}
			doc.Transcripts[i].Readers = strings.Join(readers, " ")
		}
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

// readFamilies reads the subagent transcripts of each transcript, and who can read
// them, before anything is changed. What is counted afterwards is what was read
// here, because peasant online may take them out by itself with the transcript.
func readFamilies(ctx context.Context, client *village.VillageClient, owner schema.VillageUser, transcripts []village.OwnTranscript) ([][]village.OwnTranscript, error) {
	families := make([][]village.OwnTranscript, len(transcripts))
	if len(transcripts) == 0 {
		return families, nil
	}
	list, err := client.ReadOwnList(ctx, owner)
	if err != nil {
		return nil, err
	}
	read := map[schema.TranscriptID]village.OwnTranscript{}
	for i, own := range transcripts {
		under, err := list.SubagentsOf(own.ID)
		if err != nil {
			return nil, err
		}
		for _, id := range under {
			subagent, known := read[id]
			if !known {
				access, err := client.TranscriptAccess(ctx, id)
				if transcriptGone(err) {
					continue
				}
				if err != nil {
					return nil, err
				}
				subagent = village.OwnTranscript{ID: id, Access: access}
				read[id] = subagent
			}
			families[i] = append(families[i], subagent)
		}
	}
	return families, nil
}

// openToOthers reports whether anyone but the owner can read a transcript that
// is in this many collectives.
func openToOthers(visibility schema.VillageTranscriptVisibility, collectives int) bool {
	if visibility == schema.VillageTranscriptVisibilityShared {
		return collectives > 0
	}
	return visibility == schema.VillageTranscriptVisibilityPublic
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

// unshare takes one transcript out of collectives. Once an answer was lost, it
// sends nothing more and reads again what is true before it says so.
func (u *unsharer) unshare(ctx context.Context, target shareTarget, before village.OwnTranscript, collectives []shareCollective, policies collectivePolicies) unshareTranscript {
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
	if sent || u.lost {
		var err error
		if after, err = u.client.TranscriptAccess(ctx, target.Transcript); err != nil {
			for i := range entry.Steps {
				if entry.Steps[i].Reason == unshareNotTried {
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
			if entry.subagentsLeft() {
				line = "The %s was not shared with %s.\n"
			}
			fmt.Fprintf(stdout, line, name, namedCollective(never...))
		}
		if len(entry.Steps) == 0 {
			line := "The %s is not shared with any collective, so nothing changed.\n"
			if entry.subagentsLeft() {
				line = "The %s is not shared with any collective.\n"
			}
			fmt.Fprintf(stdout, line, name)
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
		if entry.Readers == "" && entry.Error != nil {
			fmt.Fprintln(stderr, entry.Error.Message)
		}
		for _, line := range entry.readerLines() {
			if len(line.ids) == 0 {
				fmt.Fprintln(stdout, line.text+".")
				continue
			}
			fmt.Fprintf(stdout, "%s:\n%s\n", line.text, idLines(line.ids))
		}
	}
	for _, failed := range doc.Errors {
		fmt.Fprintln(stderr, failed.Message)
	}
	for _, note := range doc.Notes {
		fmt.Fprintln(stdout, note)
	}
}

// readerLine is one sentence, without its end, about who can read what, and the
// subagent transcripts it is about.
type readerLine struct {
	text string
	ids  []schema.TranscriptID
}

// readerLines say who can read the transcript and its subagent transcripts. "It"
// would hide a subagent transcript that somebody else can read, so the lines
// then name the transcript. One that could not be taken out has a line of its
// own already.
func (t *unshareTranscript) readerLines() []readerLine {
	var shared, public []schema.TranscriptID
	var with []string
	private := true
	for _, one := range slices.Concat(t.Subagents, t.named) {
		open := openToOthers(one.Visibility, len(one.Collectives))
		private = private && !open && !one.failed()
		switch {
		case !open || one.stepFailed() != nil:
		case one.Visibility == schema.VillageTranscriptVisibilityPublic:
			public = append(public, one.TranscriptID)
		default:
			shared = append(shared, one.TranscriptID)
			for _, collective := range one.Collectives {
				if !slices.Contains(with, collective.Name) {
					with = append(with, collective.Name)
				}
			}
		}
	}
	var lines []readerLine
	if len(shared) > 0 {
		who, is := someSubagents(len(shared), t.family)
		lines = append(lines, readerLine{fmt.Sprintf("%s %s still shared with %s", who, is, namedCollective(with...)), shared})
	}
	if len(public) > 0 {
		who, is := someSubagents(len(public), t.family)
		them := map[string]string{"is": "it", "are": "them"}[is]
		lines = append(lines, readerLine{fmt.Sprintf("%s %s still public, so anyone with the link can read %s", who, is, them), public})
	}
	switch {
	case t.Readers == "":
		return lines
	case private || openToOthers(t.Visibility, len(t.Collectives)):
		return append([]readerLine{{text: strings.TrimSuffix(t.Readers, ".")}}, lines...)
	}
	name := "transcript " + t.TranscriptID.String()
	if strings.TrimSpace(t.Title) != "" {
		name = quoted(t.Title)
	}
	only := "Only you can read " + name
	if len(lines) == 0 {
		return []readerLine{{text: only}}
	}
	lines[0].text = only + ", but " + strings.Replace(lines[0].text, "Its", "its", 1)
	return lines
}

// subagentsLeft reports whether a change was meant for a subagent transcript.
func (t *unshareTranscript) subagentsLeft() bool {
	return slices.ContainsFunc(t.Subagents, func(one unshareTranscript) bool { return len(one.Steps) > 0 })
}

// printUnsharedSubagents says what happened to the subagent transcripts, and
// names each one that a person still has to look at.
func printUnsharedSubagents(stdout, stderr io.Writer, entry unshareTranscript) {
	var left, still, unread []subagentsBecause
	own := entry.stepNames(schema.SyncPushStepSucceeded)
	there := true
	for _, subagent := range entry.Subagents {
		id := subagent.TranscriptID
		if step := subagent.stepFailed(); step != nil {
			still = because(still, step.Reason, subagent.stepNames(schema.SyncPushStepFailed), id)
			continue
		}
		if out := subagent.stepNames(schema.SyncPushStepSucceeded); len(out) > 0 {
			left = because(left, "", out, id)
			for _, name := range out {
				there = there && slices.Contains(own, name)
			}
		}
		if subagent.Error != nil {
			unread = because(unread, subagent.Error.Message, nil, id)
		}
	}
	if there && len(left) > 1 {
		merged := subagentsBecause{}
		for _, group := range left {
			merged.ids = append(merged.ids, group.ids...)
		}
		left = []subagentsBecause{merged}
	}
	for _, group := range left {
		who, is := someSubagents(len(group.ids), entry.family)
		if there {
			fmt.Fprintf(stdout, "%s %s no longer shared there either.\n", who, is)
			continue
		}
		fmt.Fprintf(stdout, "%s %s no longer shared with %s.\n", who, is, namedCollective(group.collectives...))
	}
	for _, group := range still {
		who, is := someSubagents(len(group.ids), entry.family)
		collective := namedCollective(group.collectives...)
		line := fmt.Sprintf("%s %s still shared with %s. %s", who, is, collective, group.reason)
		if group.reason == unshareUndecided {
			line = fmt.Sprintf("Peasant online did not answer, so %s may or may not still be shared with %s.", strings.Replace(who, "Its", "its", 1), collective)
		}
		fmt.Fprintf(stderr, "%s\n%s\nTo take one out, run 'peasant village unshare' with its id.\n", line, idLines(group.ids))
	}
	for _, group := range unread {
		fmt.Fprintf(stderr, "%s This is about its subagent transcripts:\n%s\n", group.reason, idLines(group.ids))
	}
}

// stepNames are the collectives of the steps that ended this way.
func (t *unshareTranscript) stepNames(outcome schema.SyncPushStepOutcome) []string {
	var names []string
	for _, step := range t.Steps {
		if step.Outcome == outcome {
			names = append(names, t.names[*step.CollectiveID])
		}
	}
	return names
}

// subagentsBecause are the subagent transcripts that share a reason and the
// collectives it is about.
type subagentsBecause struct {
	reason      string
	collectives []string
	ids         []schema.TranscriptID
}

func because(groups []subagentsBecause, reason string, collectives []string, id schema.TranscriptID) []subagentsBecause {
	for i := range groups {
		if groups[i].reason == reason && slices.Equal(groups[i].collectives, collectives) {
			groups[i].ids = append(groups[i].ids, id)
			return groups
		}
	}
	return append(groups, subagentsBecause{reason: reason, collectives: collectives, ids: []schema.TranscriptID{id}})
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
