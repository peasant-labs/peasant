package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// helpRow is one line of a help screen: what to type and what it does.
type helpRow struct{ term, meaning string }

// helpGroup is the rows one heading covers.
type helpGroup struct {
	title string
	rows  []helpRow
}

// helpScreen is a help page grouped by what a person wants to do.
type helpScreen struct {
	intro  []string
	groups []helpGroup
	// closing lines print after the groups.
	closing []string
}

// helpMeaningColumn is where a meaning starts, on every help screen.
const helpMeaningColumn = 28

func (h helpScreen) write(out io.Writer) {
	style := newCLIStyle(out)
	for _, line := range h.intro {
		fmt.Fprintln(out, line)
	}
	for _, group := range h.groups {
		fmt.Fprintf(out, "\n%s\n", style.strong(group.title))
		for _, row := range group.rows {
			fmt.Fprintf(out, "  %-*s%s\n", helpMeaningColumn-2, row.term, row.meaning)
		}
	}
	if len(h.closing) > 0 {
		fmt.Fprintln(out)
	}
	for _, line := range h.closing {
		fmt.Fprintln(out, line)
	}
}

// rootHelp is what `peasant` alone prints: where to start and the commands of
// an ordinary day. It fits an 80x24 window with room for the prompt.
func rootHelp() helpScreen {
	return helpScreen{
		intro: []string{"peasant keeps your coding sessions on this computer. you choose what to publish."},
		groups: []helpGroup{
			{"start here", []helpRow{
				{"peasant kickstart", "set up peasant, step by step"},
				{"peasant web start", "see your sessions in your browser"},
			}},
			{"every day", []helpRow{
				{"peasant harvest", "index new sessions now"},
				{"peasant open", "open this folder's newest session"},
				{"peasant sessions review", "check sessions before you publish"},
				{"peasant village push", "publish sessions"},
				{"peasant config", "change settings"},
				{"peasant upgrade", "update peasant"},
			}},
			{"more", []helpRow{
				{"peasant help --all", "every command"},
				{"peasant <command> --help", "one command"},
				{"peasantlabs.org/docs", "the docs"},
			}},
		},
	}
}

// showAllCommands gives `peasant help` an --all flag for the complete page.
func showAllCommands(root *cobra.Command) {
	root.InitDefaultHelpCmd()
	help, _, err := root.Find([]string{"help"})
	if err != nil || help == root {
		return
	}
	all := help.Flags().Bool("all", false, "Show every command")
	standard := help.Run
	help.Run = func(cmd *cobra.Command, args []string) {
		if *all && len(args) == 0 {
			allHelp().write(cmd.OutOrStdout())
			return
		}
		standard(cmd, args)
	}
}

// rootHelpCommands lists every command a person can run. Each term starts with
// the command's path; what follows it is an example of its flags.
var rootHelpCommands = []helpGroup{
	{"start here", []helpRow{
		{"kickstart", "set up peasant, step by step"},
		{"web start", "open peasant in your browser"},
	}},
	{"your sessions", []helpRow{
		{"open --session <id>", "open one session in your browser"},
		{"harvest", "index new sessions now"},
		{"sessions", "list, find and tag sessions"},
		{"annotate", "add notes to your sessions"},
		{"export", "export sessions and notes"},
		{"prune", "remove sessions from this computer"},
		{"redact", "hide secrets in saved sessions"},
		{"metrics", "session metrics"},
	}},
	{"peasant online", []helpRow{
		{"village login", "log in"},
		{"sessions review", "check sessions before you publish"},
		{"village push", "publish sessions"},
		{"village share", "share a published transcript"},
		{"village unshare", "take a transcript out of a collective"},
		{"village delete", "delete a transcript from peasant online"},
	}},
	{"this computer", []helpRow{
		{"config", "change settings"},
		{"upgrade", "update peasant"},
		{"version", "show the version"},
		{"help", "help for any command"},
	}},
	{"maintenance", []helpRow{
		{"migrate", "upgrade the local store"},
		{"reclaim", "free space from old copies"},
		{"service", "harvest on a schedule, linux only"},
		{"layout", "map tools peasant does not read yet"},
		{"models", "model reference data"},
		{"user", "who owns local sessions"},
		{"completion", "shell completion script"},
	}},
}

// allHelp is every command and the flags all of them share.
func allHelp() helpScreen {
	return helpScreen{
		intro: []string{
			"peasant keeps your coding sessions on this computer. you choose what to publish.",
			"",
			"usage  peasant <command> [flags]",
		},
		groups: append(append([]helpGroup(nil), rootHelpCommands...), helpGroup{"flags", []helpRow{
			{"--config <file>", "use another config file"},
			{"--config-dir <dir>", "where config lives"},
			{"--data-dir <dir>", "where sessions are stored"},
			{"--state-dir <dir>", "where logs live"},
			{"-h, --help", "this help"},
			{"-v, --version", "show the version"},
		}}),
		closing: []string{
			"one command in detail  peasant <command> --help",
			"docs                   https://peasantlabs.org/docs",
		},
	}
}

func villagePushHelp() helpScreen {
	return helpScreen{
		intro: []string{
			"publish sessions to peasant online. only you can read them until you add a",
			"collective or make them public.",
			"it shows what will leave this computer and asks before it sends anything.",
			"",
			"usage",
			"  peasant village push                 pick sessions step by step",
			"  peasant village push --session <id>  publish one",
			"  peasant village push --session <id> --collective <name>",
			"                                       publish one and share it",
		},
		groups: []helpGroup{
			{"pick sessions", []helpRow{
				{"--session <id>", "this session (repeat for more)"},
				{"--sessions-from <file>", "session ids from a file, or - for stdin"},
				{"--repository <path>", "only sessions from this repository"},
				{"--without-subagents", "leave out the sessions another session started"},
			}},
			{"choose who reads them", []helpRow{
				{"--collective <name>", "share with this collective (repeat for more)"},
				{"--visibility <who>", "private or public"},
			}},
			{"choose what goes along", []helpRow{
				{"--instructions <what>", "include or leave-out: CLAUDE.md, AGENTS.md"},
				{"--memory <what>", "include or leave-out: your agent's memory files"},
				{"", "for every transcript: see peasant config --help"},
			}},
			{"check first", []helpRow{
				{"peasant sessions review --session <id>", ""},
				{"", "see what is hidden, and what you should look at"},
				{"--dry-run", "show what would be published; send nothing"},
				{"--json", "output for scripts"},
			}},
			{"scripts and git hooks", []helpRow{
				{"-y, --yes", "no questions"},
				{"--timeout <duration>", "give up after this long, e.g. 30s"},
				{"--quiet", "print only errors and the result"},
			}},
			{"exit status", []helpRow{
				{"0", "done"},
				{"1", "stopped after sending began, some may be published"},
				{"3", "nothing was sent"},
			}},
		},
		closing: []string{"every flag and how it works  peasant village push --help --verbose"},
	}
}

// customPatternsHelp says how a person adds redaction rules of their own. The
// commands that apply or edit redaction settings share it.
const customPatternsHelp = `Peasant can also hide words of your own, such as the code name of a project.
Add them in the web dashboard (settings, redaction) or in config.yaml:

  redaction:
    custom_patterns:
      - id: code-name              # a name of your choice, used once
        category: project          # secrets, pii, paths or project
        pattern: "(?i)bluefinch"   # a regular expression (Go syntax)
        replacement: "<CODE_NAME>" # leave it empty to remove the match

They apply to what you publish from then on, not to what is already published.
They match text only, never what an image shows.`

// loadedFilesExample is the example the help and the docs give for the choice
// about the files an agent loads.
const loadedFilesExample = `push:
  instructionFiles: include   # files such as CLAUDE.md and AGENTS.md
  memoryFiles: leave-out      # what your agent remembers between sessions
`

// loadedFilesHelp says how a person, or their agent, sets that choice for every
// transcript.
var loadedFilesHelp = `Your agent loads instruction files, such as CLAUDE.md and AGENTS.md, and memory
files by itself. Set in config.yaml whether they are published:

  ` + strings.TrimSuffix(strings.ReplaceAll(loadedFilesExample, "\n", "\n  "), "  ") + `
Each of the two takes include or leave-out. Leave one out of config.yaml to be
asked when you publish in the terminal. Everything else then leaves its files out.
In the web dashboard (settings, redaction), one choice sets both.`

// setHelpScreen gives cmd a grouped help screen. Its subcommands keep Cobra's
// own help. When full reports true, cmd prints Cobra's complete reference too:
// its description and every flag.
func setHelpScreen(cmd *cobra.Command, screen func() helpScreen, full func() bool) {
	standard := cmd.HelpFunc()
	cmd.SetHelpFunc(func(asked *cobra.Command, args []string) {
		if asked != cmd || (full != nil && full()) {
			standard(asked, args)
			return
		}
		screen().write(asked.OutOrStdout())
	})
}

// helpCommandPath is the command a help row names: its words up to the first
// flag.
func helpCommandPath(term string) []string {
	var path []string
	for _, word := range strings.Fields(term) {
		if strings.HasPrefix(word, "-") {
			break
		}
		path = append(path, word)
	}
	return path
}
