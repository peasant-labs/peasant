package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/clicontract"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

const (
	deleteConfirmFlag = "confirm"
	nothingDeleted    = "Nothing was deleted."
)

type villageDeleteOptions struct {
	confirm    string
	jsonOutput bool
}

// BuildVillageDeleteCommand constructs `peasant village delete`.
func BuildVillageDeleteCommand() *cobra.Command {
	return buildVillageDeleteCommand(func() bool { return term.IsTerminal(int(os.Stdin.Fd())) })
}

func buildVillageDeleteCommand(isTTY func() bool) *cobra.Command {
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
deleting this transcript. That command names the transcript in --confirm, so one
yes never covers another transcript. An agent must ask the person first.

To take a transcript out of a collective and keep it online, use
'peasant village unshare'.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			return runVillageDelete(cmd, opts, args, isTTY)
		},
	}
	cmd.Flags().StringVar(&opts.confirm, deleteConfirmFlag, "", "The id of this same transcript, given after the person has said yes to deleting it")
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
	// ConfirmCommand deletes the transcript, for after the person said yes.
	ConfirmCommand string         `json:"confirm_command,omitempty"`
	Error          *onlineFailure `json:"error,omitempty"`
	Notes          []string       `json:"notes"`
	clicontract.Meta
	// Refusal names why the run stopped before it deleted anything.
	Refusal string `json:"refusal,omitempty"`
}

func runVillageDelete(cmd *cobra.Command, opts villageDeleteOptions, args []string, isTTY func() bool) error {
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
	if confirmed && !strings.EqualFold(strings.TrimSpace(opts.confirm), id.String()) {
		return refuseText(fmt.Sprintf("The id in --%s is not the id of this transcript. %s Run the command without --%s to see what it would delete.", deleteConfirmFlag, nothingDeleted, deleteConfirmFlag))
	}
	creds, err := takeBackCredentials(cmd, nothingDeleted)
	if err != nil {
		return refuse(err, err.Error())
	}

	client := village.NewVillageClient(creds.VillageURL, creds.APIKey, village.NewPooledHTTPClient(creds.VillageURL, 1))
	owner, err := client.VerifyUser(ctx)
	if err != nil {
		return refuseFailure(whyFailed(err)+" "+nothingDeleted, err)
	}
	own, err := client.OwnTranscript(ctx, owner.ID, id)
	if err != nil {
		return refuseFailure(whyNotRead(id, "delete", err)+" "+nothingDeleted, err)
	}
	doc.Title, doc.Visibility, doc.Collectives = own.Title, own.Access.Visibility, liveShares(own.Access)
	var policies collectivePolicies
	if own.Access.Visibility == schema.VillageTranscriptVisibilityShared && len(doc.Collectives) > 0 {
		// A failed read only makes the sentence less precise.
		memberships, _ := client.ListCollectives(ctx)
		policies = policiesOf(memberships)
	}
	doc.Readers = readersOf(own.Access, policies)
	subagents, err := client.SubagentTranscripts(ctx, owner, id)
	if err != nil {
		return refuseFailure("Its subagent transcripts could not be counted, so nothing was deleted. "+whyFailed(err), err)
	}
	count := len(subagents)
	doc.Subagents = &count

	name := transcriptName(own.Title, id)
	if !confirmed {
		if opts.jsonOutput || !isTTY() {
			doc.ConfirmCommand = fmt.Sprintf("%s village delete %s --%s %s", clicommand.Prefix(commandBinding(cmd)), id, deleteConfirmFlag, id)
			return refuse(errors.New(deleteNeedsYes(name, doc)), "Nothing was deleted yet. Show the person the title, the readers and the number of subagent transcripts, and ask them about this transcript. A general or earlier yes does not count. After they say yes, run confirm_command.")
		}
		question := "This deletes a transcript from peasant online for good:\n\n" + deletePlan(name, doc) + "\nDelete it? [y/N] "
		yes, err := readConfirmation(ctx, cmd.InOrStdin(), cmd.ErrOrStderr(), question, "nothing was deleted")
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintln(cmd.ErrOrStderr(), nothingDeleted)
			return nil
		}
	}

	deletion := deleteTranscript(ctx, client, owner, id, subagents)
	doc.Deleted, doc.SubagentsLeft, doc.Error = deletion.deleted, deletion.left, deletion.failure
	if doc.Deleted {
		doc.Notes = append(doc.Notes, "The copy on this computer stays. "+copiesStay, "If the session is published again, by you or by an auto-publish rule, it goes back online.")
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
	if deletion.failure != nil {
		return &readableError{text: deletion.failure.Message, cause: errors.New(deletion.failure.Detail)}
	}
	return nil
}

// deletePlan is what a deletion takes and what it leaves, before it is
// confirmed.
func deletePlan(name string, doc deleteDocument) string {
	lines := []string{name, doc.Readers}
	switch count := *doc.Subagents; count {
	case 0:
	case 1:
		lines = append(lines, "This also deletes its 1 subagent transcript. If it stays online, you will be told.")
	default:
		lines = append(lines, fmt.Sprintf("This also deletes its %d subagent transcripts. If any of them stay online, you will be told which.", count))
	}
	lines = append(lines, "The copy on this computer stays. "+copiesStay)
	return "  " + strings.Join(lines, "\n  ") + "\n"
}

// deleteNeedsYes is the refusal where nobody can answer a question. It is
// written for an agent as much as for a person.
func deleteNeedsYes(name string, doc deleteDocument) string {
	return "Nothing was deleted yet. A person has to say yes to this first.\n\n" +
		"This would be deleted from peasant online for good:\n\n" +
		deletePlan(name, doc) +
		"\nIf you are an agent, show the person these lines and ask them about this transcript.\n" +
		"A general or earlier yes does not count. After they say yes to it, run:\n\n" +
		"  " + doc.ConfirmCommand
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
	left    *[]schema.TranscriptID
	failure *onlineFailure
}

// deleteTranscript asks for the deletion once and then reads what is left. A
// failed answer does not say that nothing was deleted: peasant online deletes
// first and removes the stored content afterwards, and an answer can be lost.
func deleteTranscript(ctx context.Context, client *village.VillageClient, owner schema.VillageUser, id schema.TranscriptID, subagents []schema.TranscriptID) transcriptDeletion {
	deleteErr := client.DeleteTranscript(ctx, id)
	deletion := transcriptDeletion{deleted: deleteErr == nil}
	if deleteErr != nil {
		_, readErr := client.TranscriptVisibility(ctx, id)
		switch {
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
	left := []schema.TranscriptID{}
	if len(subagents) > 0 {
		var err error
		if left, err = client.StillListed(ctx, owner, subagents); err != nil {
			deletion.failure = newOnlineFailure("The transcript was deleted, but it could not be checked whether its subagent transcripts are gone. "+whyFailed(err), err)
			return deletion
		}
	}
	deletion.left = &left
	if len(left) > 0 {
		lines := make([]string, 0, len(left))
		for _, one := range left {
			lines = append(lines, "  "+one.String())
		}
		text := fmt.Sprintf("%d of its subagent transcripts are still online:\n", len(left))
		if len(left) == 1 {
			text = "1 of its subagent transcripts is still online:\n"
		}
		text += strings.Join(lines, "\n") + "\nTo delete one, run 'peasant village delete' with its id."
		deletion.failure = newOnlineFailure(text, errors.New("subagent transcripts were still listed after the deletion"))
	}
	return deletion
}
