package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

func helpOutput(t *testing.T, args ...string) string {
	t.Helper()
	root := buildRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		t.Fatalf("peasant %s: %v", strings.Join(args, " "), err)
	}
	return out.String()
}

// assertHelpFits keeps a help screen readable in an 80-column terminal.
func assertHelpFits(t *testing.T, text string) {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if len(line) > 80 {
			t.Errorf("help line is %d columns, want at most 80: %q", len(line), line)
		}
	}
}

// TestRootHelpNamesEveryCommand keeps the grouped help and the command tree in
// step: a command a person can run is on the page once, and nothing else is.
func TestRootHelpNamesEveryCommand(t *testing.T) {
	t.Parallel()
	root := buildRootCommand()
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	listed := map[string]int{}
	for _, group := range rootHelpCommands {
		for _, row := range group.rows {
			path := helpCommandPath(row.term)
			command, rest, err := root.Find(path)
			if err != nil || len(rest) != 0 || command.Hidden {
				t.Errorf("help names %q, which is not a command a person can run (%v)", row.term, err)
				continue
			}
			for _, word := range strings.Fields(row.term)[len(path):] {
				if name, isFlag := strings.CutPrefix(word, "--"); isFlag && command.Flags().Lookup(name) == nil {
					t.Errorf("help shows %q, and %q has no such flag", row.term, command.CommandPath())
				}
			}
			listed[path[0]]++
		}
	}
	for _, command := range root.Commands() {
		if command.IsAvailableCommand() && listed[command.Name()] == 0 {
			t.Errorf("`peasant %s` is not on the help page", command.Name())
		}
	}
	assertHelpFits(t, helpOutput(t, "help", "--all"))
	bare, asked := helpOutput(t), helpOutput(t, "--help")
	if bare != asked {
		t.Errorf("`peasant` and `peasant --help` differ:\n%s\n%s", bare, asked)
	}
	assertHelpFits(t, asked)
	// The page leaves a row for the command and one for the next prompt.
	if rows := strings.Count(asked, "\n"); rows > 22 {
		t.Errorf("`peasant` prints %d rows, which don't fit a 24-row window:\n%s", rows, asked)
	}
	for _, group := range rootHelp().groups {
		for _, row := range group.rows {
			words, isCommand := strings.CutPrefix(row.term, "peasant ")
			if !isCommand || strings.HasPrefix(words, "<") {
				continue
			}
			if command, rest, err := root.Find(helpCommandPath(words)); err != nil || len(rest) != 0 || command == root {
				t.Errorf("`peasant` names %q, which is not a command (%v)", row.term, err)
			}
		}
	}
	// Setting the root's help must not replace a subcommand's own.
	if sub := helpOutput(t, "web", "--help"); !strings.Contains(sub, "Available Commands:") {
		t.Errorf("`peasant web --help` lost its command list:\n%s", sub)
	}
}

// TestVillagePushHelp checks the short page against the real flags, and that
// the complete reference is one flag away.
func TestVillagePushHelp(t *testing.T) {
	t.Parallel()
	command, _, err := buildRootCommand().Find([]string{"village", "push"})
	if err != nil {
		t.Fatal(err)
	}
	screen := villagePushHelp()
	for _, group := range screen.groups {
		for _, row := range group.rows {
			for _, word := range strings.Fields(strings.ReplaceAll(row.term, ",", "")) {
				if name, isFlag := strings.CutPrefix(word, "--"); isFlag && command.Flags().Lookup(name) == nil {
					t.Errorf("help shows %q, and push has no such flag", row.term)
				}
			}
		}
	}
	short := helpOutput(t, "village", "push", "--help")
	if strings.Contains(short, "--concurrency") || !strings.Contains(short, "--help --verbose") {
		t.Errorf("the short help is not the grouped page:\n%s", short)
	}
	assertHelpFits(t, short)
	full := helpOutput(t, "village", "push", "--help", "--verbose")
	command.Flags().VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden && !strings.Contains(full, "--"+flag.Name) {
			t.Errorf("the complete help misses --%s", flag.Name)
		}
	})
	if !strings.Contains(full, "Exit status") {
		t.Errorf("the complete help lost its description:\n%s", full)
	}
}
