package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

const (
	deleteConfirmFlag = "confirm"
	nothingDeleted    = "Nothing was deleted."
	// notAsShown refuses a code that is empty, wrong or no longer fits.
	notAsShown = nothingDeleted + " The code in --" + deleteConfirmFlag + " doesn't match this transcript as it is now. Run the command without --" + deleteConfirmFlag + " to see it again."
)

type villageDeleteOptions struct {
	confirm    string
	jsonOutput bool
}

// BuildVillageDeleteCommand constructs `peasant village delete`.
func BuildVillageDeleteCommand() *cobra.Command {
	return buildVillageDeleteCommand(commandInputIsTerminal)
}

func buildVillageDeleteCommand(isTTY func(io.Reader) bool) *cobra.Command {
	var opts villageDeleteOptions
	cmd := &cobra.Command{
		Use:   "delete <transcript-uuid|url>",
		Short: "Delete one of your transcripts from peasant online for good",
		Long: `Delete one of your own transcripts from peasant online for good. This cannot be
undone. The copy on this computer stays, and anyone who already downloaded a copy
keeps it.

The command always asks first. It shows the title, who can read the transcript now,
and how many subagent transcripts go with it. If it cannot count them, it deletes
nothing.

With --json or without a terminal it cannot ask. It then deletes nothing, shows
what it would delete, and prints the command to run after the person has said yes to
deleting this transcript. An agent must ask the person first. The code in that
command stands for exactly what was shown. If the title, the readers or the
subagent transcripts have changed since, it deletes nothing.

To take a transcript out of a collective and keep it online, use
'peasant village unshare'.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			return runVillageDelete(cmd, opts, args, isTTY)
		},
	}
	cmd.Flags().StringVar(&opts.confirm, deleteConfirmFlag, "", "The code this command showed for the transcript, given after the person has said yes to deleting it")
	cmd.Flags().BoolVar(&opts.jsonOutput, defaults.JSONFlagName, false, "Print one JSON document on stdout")
	flagErrorsSentNothing(cmd)
	return cmd
}

// deleteDocument is the --json document. What it says about the transcript is
// what peasant online answered before the deletion.
type deleteDocument struct {
	TranscriptID schema.TranscriptID                `json:"transcript_id,omitempty"`
	Title        string                             `json:"title,omitempty"`
	Visibility   schema.VillageTranscriptVisibility `json:"visibility,omitempty"`
	Readers      string                             `json:"readers,omitempty"`
	Collectives  []accessShare                      `json:"collectives"`
	// Subagents is how many subagent transcripts go with it, absent until they
	// are counted.
	Subagents *int `json:"subagents,omitempty"`
	Deleted   bool `json:"deleted"`
	// SubagentsLeft are the counted subagent transcripts that are still online
	// after the deletion, absent when that is not known.
	SubagentsLeft *[]schema.TranscriptID `json:"subagents_left,omitempty"`
	// AlsoGone are the other transcripts that were online when the plan was
	// read, were not part of it, and are gone after the deletion.
	AlsoGone []schema.TranscriptID `json:"also_gone,omitempty"`
	// ConfirmCommand deletes the transcript, for after the person said yes.
	ConfirmCommand string         `json:"confirm_command,omitempty"`
	Error          *onlineFailure `json:"error,omitempty"`
	Notes          []string       `json:"notes"`
	clicontract.Meta
	// Refusal names why the run stopped before it deleted anything.
	Refusal string `json:"refusal,omitempty"`
}

func runVillageDelete(cmd *cobra.Command, opts villageDeleteOptions, args []string, isTTY func(io.Reader) bool) error {
	ctx := cmd.Context()
	doc := deleteDocument{Collectives: []accessShare{}, Notes: []string{}, Meta: clicontract.NewMeta()}
	// refuse ends a run that asked peasant online to delete nothing, exit
	// status 3. short is the message under --json, where the document already
	// holds the rest.
	refuse := func(cause error, short string) error {
		if opts.jsonOutput {
			doc.Refusal = short
			if err := clicontract.WriteJSON(cmd.OutOrStdout(), doc); err != nil {
				return err
			}
			return &pushNothingAttemptedError{cause: errors.New(short)}
		}
		return &pushNothingAttemptedError{cause: cause}
	}
	refuseText := func(text string) error { return refuse(errors.New(text), text) }
	refuseFailure := func(text string, err error) error {
		doc.Error = newOnlineFailure(text, err)
		return refuse(&readableError{text: text, cause: err}, text)
	}

	switch len(args) {
	case 0:
		return refuseText("Say which transcript: give its id, or the address of its page on peasant online. " + nothingDeleted)
	case 1:
	default:
		return refuseText("Delete one transcript at a time, so that each one gets its own yes. " + nothingDeleted)
	}
	id, err := takeBackRef(args[0])
	if err != nil {
		return refuseText(err.Error() + " " + nothingDeleted)
	}
	doc.TranscriptID = id
	confirmed := cmd.Flags().Changed(deleteConfirmFlag)
	creds, err := takeBackCredentials(cmd, nothingDeleted)
	if err != nil {
		return refuse(err, err.Error())
	}

	client := village.NewVillageClient(creds.VillageURL, creds.APIKey, village.NewPooledHTTPClient(creds.VillageURL, 1))
	owner, err := client.VerifyUser(ctx)
	if err != nil {
		return refuseFailure(whyFailed(err)+" "+nothingDeleted, err)
	}
	reader := deletionReader{client: client, owner: owner, key: creds.APIKey}
	shown, failed := reader.read(ctx, id)
	if failed != nil {
		return refuseFailure(failed.text, failed.cause)
	}
	doc.show(shown)
	switch {
	case confirmed && !shown.confirmedBy(opts.confirm):
		return refuseText(notAsShown)
	case confirmed:
	case opts.jsonOutput || !isTTY(cmd.InOrStdin()):
		doc.ConfirmCommand = fmt.Sprintf("%s village delete %s --%s %s", clicommand.Prefix(commandBinding(cmd)), id, deleteConfirmFlag, shown.code)
		return refuse(errors.New(deleteNeedsYes(shown, doc.ConfirmCommand)), "Nothing was deleted yet. Show the person the title, the readers and the number of subagent transcripts, and ask them about this transcript. A general or earlier yes does not count. After they say yes, run confirm_command.")
	default:
		lead := "This deletes a transcript from peasant online for good:"
		for {
			question := lead + "\n\n" + shown.lines() + "\nIf you are an agent, ask the person first.\nDelete it? [y/N] "
			yes, err := readConfirmation(ctx, cmd.InOrStdin(), cmd.ErrOrStderr(), question, "nothing was deleted")
			if err != nil {
				return err
			}
			if !yes {
				fmt.Fprintln(cmd.ErrOrStderr(), nothingDeleted)
				return nil
			}
			// The yes is for what was shown, so what the site says now must
			// still be that.
			now, failed := reader.read(ctx, id)
			if failed != nil {
				return refuseFailure(failed.text, failed.cause)
			}
			if now.confirmedBy(shown.code) {
				break
			}
			lead = "\nNothing was deleted yet. This transcript changed since it was shown. This would be deleted now:"
			shown = now
			doc.show(shown)
		}
	}

	name, count := shown.name(), len(shown.subagents)
	deletion := deleteTranscript(ctx, client, owner, shown)
	doc.Deleted, doc.SubagentsLeft, doc.AlsoGone, doc.Error = deletion.deleted, deletion.left, deletion.alsoGone, deletion.failure
	if doc.Deleted {
		doc.Notes = append(doc.Notes, "The copy on this computer stays. "+copiesStay, "If you publish the session again, it goes back online.")
	}
	if opts.jsonOutput {
		if err := clicontract.WriteJSON(cmd.OutOrStdout(), doc); err != nil {
			return err
		}
	} else if doc.Deleted {
		fmt.Fprintf(cmd.OutOrStdout(), "%s was deleted from peasant online.\n", name)
		if deletion.left != nil && count > len(*deletion.left) {
			fmt.Fprintln(cmd.OutOrStdout(), subagentsGone(count-len(*deletion.left)))
		}
		for _, note := range doc.Notes {
			fmt.Fprintln(cmd.OutOrStdout(), note)
		}
	}
	if doc.Deleted {
		if err := markDeletedHere(cmd, creds, append([]schema.TranscriptID{id}, deletion.alsoGone...)); err != nil {
			slog.DebugContext(ctx, "record the deletion on this computer", "error", err)
		}
	}
	if deletion.failure != nil {
		return &readableError{text: deletion.failure.Message, cause: errors.New(deletion.failure.Detail)}
	}
	return nil
}

// markDeletedHere records on this computer that transcripts were deleted. The
// deletion itself is done, so a failure here is no failure of the command.
func markDeletedHere(cmd *cobra.Command, creds *auth.Credentials, ids []schema.TranscriptID) error {
	if _, err := os.Stat(string(defaults.ResolveDBFilePathWith(dataDirOverride(cmd)))); err != nil {
		return err
	}
	db, done, err := openDB(cmd)
	if err != nil {
		return err
	}
	defer done()
	return db.MarkTranscriptsDeleted(cmd.Context(), creds.VillageURL, creds.UserID, ids)
}

// deletionPlan is what one deletion takes, as a person is shown it.
type deletionPlan struct {
	own       village.OwnTranscript
	readers   string
	subagents []schema.TranscriptID
	// code stands for everything above.
	code string
	// online is everything the account had published when this was read.
	online []schema.TranscriptID
}

func (p deletionPlan) name() string { return transcriptName(p.own.Title, p.own.ID) }

// confirmedBy reports whether code was given for this same plan.
func (p deletionPlan) confirmedBy(code string) bool {
	return hmac.Equal([]byte(strings.TrimSpace(code)), []byte(p.code))
}

// lines are the plan for a person, before it is confirmed.
func (p deletionPlan) lines() string {
	lines := []string{p.name(), p.readers}
	switch count := len(p.subagents); count {
	case 0:
	case 1:
		lines = append(lines, "This also deletes its 1 subagent transcript.")
	default:
		lines = append(lines, fmt.Sprintf("This also deletes its %d subagent transcripts.", count))
	}
	lines = append(lines, "The copy on this computer stays. "+copiesStay)
	return "  " + strings.Join(lines, "\n  ") + "\n"
}

// deletionCodeLength is how many characters of the code a person or an agent
// copies: enough that nobody hits one by trying.
const deletionCodeLength = 10

// planCode is a short code of the plan. It is keyed by the login, so that it
// can only be had from this command, which shows the plan with it.
func planCode(key string, plan deletionPlan) (string, error) {
	shares := liveShares(plan.own.Access)
	slices.SortFunc(shares, func(a, b accessShare) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	whole, err := json.Marshal(struct {
		ID         schema.TranscriptID
		Title      string
		Visibility schema.VillageTranscriptVisibility
		Shares     []accessShare
		Readers    string
		Subagents  []schema.TranscriptID
	}{plan.own.ID, plan.own.Title, plan.own.Access.Visibility, shares, plan.readers, slices.Sorted(slices.Values(plan.subagents))})
	if err != nil {
		return "", fmt.Errorf("encode what would be deleted: %w", err)
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("village delete\n"))
	mac.Write(whole)
	return hex.EncodeToString(mac.Sum(nil))[:deletionCodeLength], nil
}

// deletionReader reads what a deletion would take.
type deletionReader struct {
	client *village.VillageClient
	owner  schema.VillageUser
	key    string
}

// deletionRefusal is why a plan could not be had, for a person and in full.
type deletionRefusal struct {
	text  string
	cause error
}

func (r deletionReader) read(ctx context.Context, id schema.TranscriptID) (deletionPlan, *deletionRefusal) {
	own, err := r.client.OwnTranscript(ctx, r.owner.ID, id)
	if err != nil {
		return deletionPlan{}, &deletionRefusal{text: whyNotRead(id, "delete", err) + " " + nothingDeleted, cause: err}
	}
	plan := deletionPlan{own: own}
	var policies collectivePolicies
	if own.Access.Visibility == schema.VillageTranscriptVisibilityShared && len(liveShares(own.Access)) > 0 {
		// A failed read only makes the sentence less precise.
		memberships, _ := r.client.ListCollectives(ctx)
		policies = policiesOf(memberships)
	}
	plan.readers = readersOf(own.Access, policies)
	list, err := r.client.ReadOwnList(ctx, r.owner)
	if err == nil {
		plan.online = list.IDs()
		plan.subagents, err = list.SubagentsOf(id)
	}
	if err != nil {
		return deletionPlan{}, &deletionRefusal{text: "Its subagent transcripts could not be counted, so nothing was deleted. " + whyFailed(err), cause: err}
	}
	plan.code, err = planCode(r.key, plan)
	if err != nil {
		return deletionPlan{}, &deletionRefusal{text: err.Error() + ". " + nothingDeleted, cause: err}
	}
	return plan, nil
}

func (d *deleteDocument) show(plan deletionPlan) {
	count := len(plan.subagents)
	d.Title, d.Visibility, d.Readers = plan.own.Title, plan.own.Access.Visibility, plan.readers
	d.Collectives, d.Subagents = liveShares(plan.own.Access), &count
}

// deleteNeedsYes is the refusal where nobody can answer a question. It is
// written for an agent as much as for a person.
func deleteNeedsYes(plan deletionPlan, command string) string {
	return "Nothing was deleted yet. A person has to say yes to this first.\n\n" +
		"This would be deleted from peasant online for good:\n\n" +
		plan.lines() +
		"\nIf you are an agent, show the person these lines and ask them about this transcript.\n" +
		"A general or earlier yes does not count. After they say yes to it, run:\n\n" +
		"  " + command
}

func subagentsGone(count int) string {
	if count == 1 {
		return "Its subagent transcript was deleted too."
	}
	return fmt.Sprintf("Its %d subagent transcripts were deleted too.", count)
}

// transcriptDeletion is how a deletion ended, by what peasant online says after
// it.
type transcriptDeletion struct {
	deleted bool
	// left is nil when it is not known which subagent transcripts are online.
	left *[]schema.TranscriptID
	// alsoGone are transcripts outside the plan that went as well.
	alsoGone []schema.TranscriptID
	failure  *onlineFailure
}

// deleteTranscript asks for the deletion once and then reads what is left. A
// failed answer does not say that nothing was deleted: peasant online deletes
// first and removes the stored content afterwards, and an answer can be lost.
func deleteTranscript(ctx context.Context, client *village.VillageClient, owner schema.VillageUser, plan deletionPlan) transcriptDeletion {
	id := plan.own.ID
	deleteErr := client.DeleteTranscript(ctx, id)
	deletion := transcriptDeletion{deleted: deleteErr == nil}
	if deleteErr != nil {
		_, readErr := client.TranscriptVisibility(ctx, id)
		switch {
		case unanswered(deleteErr) && !transcriptGone(readErr):
			// The deletion can still be under way, so a transcript that is
			// still there now proves nothing.
			deletion.failure = newOnlineFailure("Peasant online did not answer, so it may or may not be deleted. Run the command again to check.", deleteErr)
			return deletion
		case readErr == nil:
			deletion.failure = newOnlineFailure("The transcript is still online. "+whyFailed(deleteErr), deleteErr)
			return deletion
		case !transcriptGone(readErr):
			deletion.failure = newOnlineFailure("It is not known whether the transcript was deleted. "+whyFailed(deleteErr), deleteErr)
			return deletion
		}
		deletion.deleted = true
		if status, ok := answered(deleteErr); ok && !transcriptGone(deleteErr) {
			deletion.failure = newOnlineFailure(fmt.Sprintf("The transcript is gone, but peasant online reported a problem while it deleted it (%d). %s", status, village.RefusalSentence(deleteErr)), deleteErr)
			deletion.failure.Message = strings.TrimSpace(deletion.failure.Message)
		}
	}
	list, err := client.ReadOwnList(ctx, owner)
	if err != nil {
		text := "The transcript was deleted, but it could not be checked whether its subagent transcripts are gone. "
		if len(plan.subagents) == 0 {
			text = "The transcript was deleted, but it could not be checked whether anything else went with it. "
		}
		deletion.failure = newOnlineFailure(text+whyFailed(err), err)
		return deletion
	}
	now := list.IDs()
	left := []schema.TranscriptID{}
	for _, one := range plan.online {
		planned, online := slices.Contains(plan.subagents, one), slices.Contains(now, one)
		switch {
		case planned && online:
			left = append(left, one)
		case !planned && !online && one != id:
			deletion.alsoGone = append(deletion.alsoGone, one)
		}
	}
	deletion.left = &left
	if count := len(deletion.alsoGone); count > 0 {
		text := fmt.Sprintf("%d more of your transcripts are gone from peasant online, and you were not shown them:\n", count)
		if count == 1 {
			text = "1 more of your transcripts is gone from peasant online, and you were not shown it:\n"
		}
		deletion.failure = newOnlineFailure(text+idLines(deletion.alsoGone), errors.New("transcripts outside the confirmed plan were gone after the deletion"))
	}
	if len(left) > 0 {
		text := fmt.Sprintf("%d of its subagent transcripts are still online:\n", len(left))
		if len(left) == 1 {
			text = "1 of its subagent transcripts is still online:\n"
		}
		text += idLines(left) + "\nTo delete one, run 'peasant village delete' with its id."
		if deletion.failure != nil {
			text = deletion.failure.Message + "\n" + text
		}
		deletion.failure = newOnlineFailure(text, errors.New("subagent transcripts were still listed after the deletion"))
	}
	return deletion
}
