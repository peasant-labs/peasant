package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
)

// The flags that choose what happens to the files the agent loaded by itself.
// Their values are the ones the settings use.
const (
	instructionsFlag = "instructions"
	memoryFlag       = "memory"
)

func registerLoadedFileFlags(cmd *cobra.Command) {
	cmd.Flags().String(instructionsFlag, "", "include or leave-out: the instruction files your agent loaded, such as CLAUDE.md and AGENTS.md")
	cmd.Flags().String(memoryFlag, "", "include or leave-out: the memory files your agent loaded")
}

// loadedFilePolicy is the decision of this run about those files: its flags and
// the settings. The choices saved for a session come with the session.
func loadedFilePolicy(cmd *cobra.Command, cfg *config.Config) (push.LoadedFilePolicy, error) {
	policy := push.NewLoadedFilePolicy(cfg)
	for name, choice := range map[string]*config.LoadedFileChoice{instructionsFlag: &policy.Now.Instructions, memoryFlag: &policy.Now.Memory} {
		flag := cmd.Flags().Lookup(name)
		if flag == nil || !flag.Changed {
			continue
		}
		*choice = config.LoadedFileChoice(flag.Value.String())
		if *choice != config.LoadedFileInclude && *choice != config.LoadedFileLeaveOut {
			return push.LoadedFilePolicy{}, fmt.Errorf("--%s must be %q or %q, not %q", name, config.LoadedFileInclude, config.LoadedFileLeaveOut, *choice)
		}
	}
	return policy, nil
}

// savedFileChoices reads what a person chose about those files in a session. An
// id that names no session has no choice, and the export says what is wrong.
func savedFileChoices(ctx context.Context, db *store.Store, sessionID string) (push.FileChoices, error) {
	id, err := ingest.NewSessionID(sessionID)
	if err != nil {
		return push.FileChoices{}, nil
	}
	choices, err := db.RedactionChoices(ctx, id)
	return push.SavedFileChoices(choices.Set(db.RedactionKey())), err
}

// askAboutLoadedFiles asks once about the files nobody has decided about in the
// sessions that are about to be published. Without an answer the policy stays as
// it is, and the files are left out.
func askAboutLoadedFiles(ctx context.Context, in io.Reader, out io.Writer, reader ingest.PublicationInputReader, policy push.LoadedFilePolicy, sessionIDs []string) (push.LoadedFilePolicy, error) {
	files, err := policy.Undecided(ctx, reader, sessionIDs)
	if err != nil {
		return policy, err
	}
	instructions, memory := files.Count(loadedfiles.Instructions), files.Count(loadedfiles.Memory)
	if instructions+memory == 0 {
		return policy, nil
	}
	fmt.Fprintf(out, "Your agent loaded files that you may want to keep private: %s.\n", files.List())
	question, answers, all := "Publish them too? [y/N] ", "y or n", []string{"y", "yes"}
	none := []string{"", "n", "no"}
	if instructions+memory == 1 {
		question = "Publish it too? [y/N] "
	}
	if instructions > 0 && memory > 0 {
		answers = "none, instructions, memory or all"
		question = "Publish them too? " + answers + " [none] "
		all, none = []string{"all"}, []string{"", "none"}
	}
	for {
		answer, err := ask.Line(ctx, in, out, question, "nothing was published")
		if ask.Interrupted(err) {
			return policy, err
		}
		answer = strings.ToLower(strings.TrimSpace(answer))
		ended := errors.Is(err, io.EOF)
		if err != nil && !ended {
			return policy, fmt.Errorf("read the answer: %w", err)
		}
		kind := loadedfiles.Kind(answer)
		keep := loadedfiles.Keep{Instructions: kind == loadedfiles.Instructions, Memory: kind == loadedfiles.Memory}
		switch {
		case ended && answer == "":
			return policy, nil
		case slices.Contains(all, answer):
			keep = loadedfiles.Keep{Instructions: true, Memory: true}
		case slices.Contains(none, answer):
			keep = loadedfiles.Keep{}
		case instructions > 0 && memory > 0 && keep != (loadedfiles.Keep{}):
		default:
			fmt.Fprintf(out, "Please answer %s.\n", answers)
			if ended {
				return policy, nil
			}
			continue
		}
		chosen := push.FileChoicesFor(keep)
		if instructions > 0 {
			policy.Answer.Instructions = chosen.Instructions
		}
		if memory > 0 {
			policy.Answer.Memory = chosen.Memory
		}
		return policy, nil
	}
}

// loadedFilesReport is what a run did with the files over all its sessions.
type loadedFilesReport struct {
	leftOut, included loadedfiles.Found
	// needsBoth says that some files stay only when both kinds are included.
	needsBoth bool
	// decided holds the same files by what decided about them.
	decided        map[fileDecision]*loadedfiles.Found
	unknown        []string
	unplaced       bool
	stillPublished int
	sessions       []string
}

type fileDecision struct {
	included bool
	by       push.FileDecider
	reason   push.FileReason
}

// words say what happened to files and, when it was not this run, what decided.
func (d fileDecision) words(dryRun bool) string {
	what := "Left out"
	switch {
	case d.reason != "" && dryRun:
		return "Dry run: would also be left out, because " + string(d.reason) + ": "
	case d.reason != "":
		return "Also left out, because " + string(d.reason) + ": "
	case d.included && dryRun:
		what = "Dry run: would be included"
	case d.included:
		what = "Included"
	case dryRun:
		what = "Dry run: would be left out"
	}
	switch {
	case d.by == push.DecidedBefore:
		what += " by your saved choice"
	case d.by == push.DecidedBySetting:
		what += " by your settings"
	case d.by == push.DecidedByNobody && dryRun:
		what += " unless you include them"
	}
	return what + ": "
}

// fileDecisions are all of them, in the order they are printed.
var fileDecisions = func() (all []fileDecision) {
	for _, what := range []fileDecision{{}, {reason: push.ReasonSameText}, {reason: push.ReasonUnclear}, {included: true}} {
		for _, what.by = range []push.FileDecider{push.DecidedNow, push.DecidedByNobody, push.DecidedBefore, push.DecidedBySetting} {
			all = append(all, what)
		}
	}
	return all
}()

// leftOutByNobody reports whether files were left out because nobody chose.
func (r loadedFilesReport) leftOutByNobody() bool {
	for what := range r.decided {
		if !what.included && what.by == push.DecidedByNobody {
			return true
		}
	}
	return false
}

func reportLoadedFiles(sessions []push.SessionPushResult) loadedFilesReport {
	var report loadedFilesReport
	for _, session := range sessions {
		files := session.LoadedFiles
		if files.StillPublished {
			report.stillPublished++
			continue
		}
		if session.Status != push.PushStatusNew && session.Status != push.PushStatusUpdated {
			continue
		}
		report.add(session.SessionID, files)
	}
	return report
}

func (r *loadedFilesReport) add(sessionID string, files push.LoadedFilesResult) {
	for _, kind := range files.Kinds {
		found := kind.Files
		if kind.Included {
			r.included.Merge(found)
		} else {
			r.leftOut.Merge(found)
		}
		decision := fileDecision{kind.Included, kind.Decided, kind.Reason}
		r.needsBoth = r.needsBoth || kind.Reason != ""
		if r.decided == nil {
			r.decided = map[fileDecision]*loadedfiles.Found{}
		}
		if r.decided[decision] == nil {
			r.decided[decision] = &loadedfiles.Found{}
		}
		r.decided[decision].Merge(found)
	}
	for _, kind := range files.Found.UnknownKinds {
		if !slices.Contains(r.unknown, kind) {
			r.unknown = append(r.unknown, kind)
		}
	}
	r.unplaced = r.unplaced || files.Found.Unplaced
	if len(files.Kinds)+len(files.Found.UnknownKinds) > 0 {
		r.sessions = append(r.sessions, sessionID)
	}
}

// session is the session a command names: the one the report is about, or the
// place for its id when there are several.
func (r loadedFilesReport) session() string {
	if len(r.sessions) == 1 {
		return r.sessions[0]
	}
	return "<id>"
}

// changeCommand is the command that turns the choice around for the session it
// is about, or for one the person names when there are several.
func (r loadedFilesReport) changeCommand(command string) string {
	command += " --session " + r.session()
	for _, kind := range []struct {
		flag string
		kind loadedfiles.Kind
	}{{instructionsFlag, loadedfiles.Instructions}, {memoryFlag, loadedfiles.Memory}} {
		switch {
		case r.needsBoth || r.leftOut.Count(kind.kind) > 0:
			command += " --" + kind.flag + " " + config.LoadedFileInclude.String()
		case r.included.Count(kind.kind) > 0:
			command += " --" + kind.flag + " " + config.LoadedFileLeaveOut.String()
		}
	}
	return command
}

func (r loadedFilesReport) empty() bool {
	return r.leftOut.List() == "" && r.included.List() == ""
}

// withoutAnswered returns the report without what the person chose in this run.
// They know that, and nothing is left to do about it.
func (r loadedFilesReport) withoutAnswered() loadedFilesReport {
	all := r.decided
	r.decided, r.leftOut, r.included = map[fileDecision]*loadedfiles.Found{}, loadedfiles.Found{}, loadedfiles.Found{}
	for what, found := range all {
		if what.by == push.DecidedNow && what.reason == "" {
			continue
		}
		r.decided[what] = found
		if what.included {
			r.included.Merge(*found)
		} else {
			r.leftOut.Merge(*found)
		}
	}
	return r
}

// print says what happened to the files, and how to change it.
func (r loadedFilesReport) print(w io.Writer, command string, dryRun bool) {
	if !dryRun {
		r = r.withoutAnswered()
	}
	// Decisions that read the same share a line.
	var lines []string
	files := map[string]*loadedfiles.Found{}
	for _, decision := range fileDecisions {
		if found := r.decided[decision]; found != nil {
			words := decision.words(dryRun)
			if files[words] == nil {
				lines, files[words] = append(lines, words), &loadedfiles.Found{}
			}
			files[words].Merge(*found)
		}
	}
	for _, words := range lines {
		fmt.Fprintln(w, words+files[words].List())
	}
	if !r.empty() {
		fmt.Fprintln(w, "To change that: "+r.changeCommand(command))
	}
	r.printDoubts(w, command)
	if r.stillPublished > 0 {
		transcripts := "1 published transcript contains files your agent loaded, such as CLAUDE.md."
		if r.stillPublished > 1 {
			transcripts = fmt.Sprintf("%d published transcripts contain files your agent loaded, such as CLAUDE.md.", r.stillPublished)
		}
		fmt.Fprintf(w, "%s\nTo take them out: %s --session <id> --%s %s --%s %s\n", transcripts, command,
			instructionsFlag, config.LoadedFileLeaveOut, memoryFlag, config.LoadedFileLeaveOut)
	}
}

// printDoubts says where the harness wrote something this build does not know.
func (r loadedFilesReport) printDoubts(w io.Writer, command string) {
	if len(r.unknown) > 0 {
		fmt.Fprintf(w, "Left out: data from your agent that peasant doesn't know (%s). It could be private.\n", strings.Join(r.unknown, ", "))
		fmt.Fprintf(w, "To include it: %s --session %s --%s %s --%s %s\n", command, r.session(),
			instructionsFlag, config.LoadedFileInclude, memoryFlag, config.LoadedFileInclude)
	}
	if r.unplaced {
		fmt.Fprintln(w, "Peasant can't find AGENTS.md in the transcript, so it could not leave it out. Check the transcript for it.")
	}
}

// jsonLoadedFiles is what a run did with the files of one kind in one session.
type jsonLoadedFiles struct {
	Kind     string `json:"kind"`
	Count    int    `json:"count"`
	Files    string `json:"files"`
	Included bool   `json:"included"`
	// DecidedBy is this_run, saved_choice, setting or nobody.
	DecidedBy string `json:"decided_by"`
	// Reason says why files are left out that the choice about their kind would
	// include. DecidedBy is then about the other kind.
	Reason string `json:"reason,omitempty"`
	// Change is the command that turns the choice around.
	Change string `json:"change"`
}

// jsonLoadedFilesOf returns the files of one session for a --json document.
func jsonLoadedFilesOf(sessionID string, files push.LoadedFilesResult, command string) []jsonLoadedFiles {
	var out []jsonLoadedFiles
	for _, kind := range files.Kinds {
		var one loadedFilesReport
		one.add(sessionID, push.LoadedFilesResult{Kinds: []push.LoadedFilesOfKind{kind}})
		out = append(out, jsonLoadedFiles{
			Kind: string(kind.Kind), Count: kind.Files.Count(kind.Kind), Files: kind.Files.List(), Included: kind.Included,
			DecidedBy: string(kind.Decided), Reason: string(kind.Reason), Change: one.changeCommand(command),
		})
	}
	return out
}
