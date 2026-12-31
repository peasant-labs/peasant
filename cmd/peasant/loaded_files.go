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
	choices, err := db.RedactionChoices(ctx, id, "")
	if err != nil {
		return push.FileChoices{}, err
	}
	return push.FileChoicesAmong(choices)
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
	question := "Publish them too? [y/N] "
	if instructions+memory == 1 {
		question = "Publish it too? [y/N] "
	}
	both := instructions > 0 && memory > 0
	if both {
		question = "Publish them too? none, instructions, memory or all [none] "
	}
	answer, err := ask.Line(ctx, in, out, question, "nothing was published")
	if ask.Interrupted(err) {
		return policy, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	if err != nil && (!errors.Is(err, io.EOF) || answer == "") {
		if errors.Is(err, io.EOF) {
			return policy, nil
		}
		return policy, fmt.Errorf("read the answer: %w", err)
	}
	chosen := func(included bool) config.LoadedFileChoice {
		if included {
			return config.LoadedFileInclude
		}
		return config.LoadedFileLeaveOut
	}
	everything := []string{"y", "yes"}
	if both {
		everything = []string{"a", "all"}
	}
	all := slices.Contains(everything, answer)
	if instructions > 0 {
		policy.Answer.Instructions = chosen(all || both && slices.Contains([]string{"i", "instructions"}, answer))
	}
	if memory > 0 {
		policy.Answer.Memory = chosen(all || both && slices.Contains([]string{"m", "memory"}, answer))
	}
	return policy, nil
}

// loadedFilesReport is what a run did with the files over all its sessions.
type loadedFilesReport struct {
	leftOut, included loadedfiles.Found
	byNobody          bool
	unknown           []string
	unplaced          bool
	stillPublished    int
	sessions          []string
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
		if kind.Included {
			r.included.Merge(files.Found.Only(kind.Kind))
		} else {
			r.leftOut.Merge(files.Found.Only(kind.Kind))
			r.byNobody = r.byNobody || kind.Decided == push.DecidedByNobody
		}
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
		case r.leftOut.Count(kind.kind) > 0:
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

// print says what happened to the files, and how to change it.
func (r loadedFilesReport) print(w io.Writer, command string, dryRun bool) {
	leftOut, included := "Left out: ", "Included: "
	if dryRun {
		leftOut, included = "Dry run: would be left out: ", "Dry run: would be included: "
		if r.byNobody {
			leftOut = "Dry run: would be left out unless you include them: "
		}
	}
	if files := r.leftOut.List(); files != "" {
		fmt.Fprintln(w, leftOut+files)
	}
	if files := r.included.List(); files != "" {
		fmt.Fprintln(w, included+files)
	}
	if !r.empty() {
		fmt.Fprintln(w, "To change that: "+r.changeCommand(command))
	}
	r.printDoubts(w, command)
	if r.stillPublished > 0 {
		transcripts := "1 transcript you published before still has such files, because it did not change since."
		if r.stillPublished > 1 {
			transcripts = fmt.Sprintf("%d transcripts you published before still have such files, because they did not change since.", r.stillPublished)
		}
		fmt.Fprintf(w, "%s\nTo take them out: %s --session <id> --%s %s --%s %s\n", transcripts, command,
			instructionsFlag, config.LoadedFileLeaveOut, memoryFlag, config.LoadedFileLeaveOut)
	}
}

// printDoubts says where the harness wrote something this build does not know.
func (r loadedFilesReport) printDoubts(w io.Writer, command string) {
	if len(r.unknown) > 0 {
		fmt.Fprintf(w, "Left out: data from your agent that peasant doesn't know (%s). It could hold such files.\n", strings.Join(r.unknown, ", "))
		fmt.Fprintf(w, "To include it: %s --session %s --%s %s --%s %s\n", command, r.session(),
			instructionsFlag, config.LoadedFileInclude, memoryFlag, config.LoadedFileInclude)
	}
	if r.unplaced {
		fmt.Fprintln(w, "Your agent loaded AGENTS.md, but peasant can't find it in the transcript. Check the transcript for it.")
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
	// Change is the command that turns the choice around.
	Change string `json:"change"`
}

// jsonLoadedFilesOf returns the files of one session for a --json document.
func jsonLoadedFilesOf(sessionID string, files push.LoadedFilesResult, command string) []jsonLoadedFiles {
	var out []jsonLoadedFiles
	for _, kind := range files.Kinds {
		var one loadedFilesReport
		one.add(sessionID, push.LoadedFilesResult{Found: files.Found.Only(kind.Kind), Kinds: []push.LoadedFilesOfKind{kind}})
		out = append(out, jsonLoadedFiles{
			Kind: string(kind.Kind), Count: kind.Count, Files: kind.Files, Included: kind.Included,
			DecidedBy: string(kind.Decided), Change: one.changeCommand(command),
		})
	}
	return out
}
