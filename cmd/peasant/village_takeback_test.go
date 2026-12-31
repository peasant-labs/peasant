package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
	"github.com/spf13/cobra"
)

//go:embed testdata/village_takeback.yaml
var villageTakeBackYAML []byte

// takeBackCollectives are the collectives the double knows, one per policy.
// The signed-in user has left "former".
var takeBackCollectives = []testutil.VillageCollective{
	{ID: "aaaaaaaa-0000-4000-8000-000000000001", Name: "research", Acceptance: schema.VillageGroupAcceptanceOpen, Member: true},
	{ID: "aaaaaaaa-0000-4000-8000-000000000002", Name: "review", Acceptance: schema.VillageGroupAcceptanceCurated, Member: true},
	{ID: "aaaaaaaa-0000-4000-8000-000000000003", Name: "team", Acceptance: schema.VillageGroupAcceptanceOpen, Member: true},
	{ID: "aaaaaaaa-0000-4000-8000-000000000004", Name: "open house", Acceptance: schema.VillageGroupAcceptanceOpen, DataAccess: schema.VillageGroupDataAccessContributors, Member: true},
	{ID: "aaaaaaaa-0000-4000-8000-000000000005", Name: "commons", Acceptance: schema.VillageGroupAcceptanceOpen, DataAccess: schema.VillageGroupDataAccessPublic, Member: true},
	{ID: "aaaaaaaa-0000-4000-8000-000000000006", Name: "former", Acceptance: schema.VillageGroupAcceptanceOpen},
	{ID: "aaaaaaaa-0000-4000-8000-000000000007", Name: "extra", Acceptance: schema.VillageGroupAcceptanceOpen, Member: true},
	{ID: "aaaaaaaa-0000-4000-8000-000000000008", Name: "twin", Acceptance: schema.VillageGroupAcceptanceOpen, Member: true},
	{ID: "aaaaaaaa-0000-4000-8000-000000000009", Name: "twin", Acceptance: schema.VillageGroupAcceptanceOpen, Member: true},
}

var expandTakeBack = func() func(string) string {
	pairs := []string{
		"{a}", "bbbbbbbb-0000-4000-8000-00000000000a",
		"{A}", "BBBBBBBB-0000-4000-8000-00000000000A",
		"{b}", "bbbbbbbb-0000-4000-8000-00000000000b",
		"{s1}", "bbbbbbbb-0000-4000-8000-000000000011",
		"{s2}", "bbbbbbbb-0000-4000-8000-000000000012",
		"{s3}", "bbbbbbbb-0000-4000-8000-000000000013",
		"{other}", "bbbbbbbb-0000-4000-8000-00000000000e",
		"{none}", "bbbbbbbb-0000-4000-8000-00000000000f",
		"{me}", testutil.VillageFixtureAccountID.String(),
		"{twin1}", string(takeBackCollectives[7].ID),
		"{twin2}", string(takeBackCollectives[8].ID),
	}
	for _, collective := range takeBackCollectives[:7] {
		pairs = append(pairs, "{"+collective.Name+"}", string(collective.ID))
	}
	return strings.NewReplacer(pairs...).Replace
}()

type takeBackCase struct {
	Name        string `yaml:"name"`
	Transcripts []struct {
		ID           string `yaml:"id"`
		Title        string `yaml:"title"`
		Parent       string `yaml:"parent"`
		Agent        bool   `yaml:"agent"`
		Public       bool   `yaml:"public"`
		SomeoneElses bool   `yaml:"someoneElses"`
	} `yaml:"transcripts"`
	Shares []struct {
		Transcript string                    `yaml:"transcript"`
		Collective string                    `yaml:"collective"`
		Status     schema.VillageShareStatus `yaml:"status"`
	} `yaml:"shares"`
	Faults    []testutil.VillageFault `yaml:"faults"`
	Older     []string                `yaml:"older"`
	LoggedOut bool                    `yaml:"loggedOut"`
	TTY       bool                    `yaml:"tty"`
	Stdin     string                  `yaml:"stdin"`
	Args      []string                `yaml:"args"`

	Exit           int            `yaml:"exit"`
	Stdout         string         `yaml:"stdout"`
	StdoutContains []string       `yaml:"stdoutContains"`
	Stderr         string         `yaml:"stderr"`
	StderrContains []string       `yaml:"stderrContains"`
	Error          string         `yaml:"error"`
	Document       map[string]any `yaml:"document"`
	Writes         []string       `yaml:"writes"`
	NoRequests     bool           `yaml:"noRequests"`
	Gone           []string       `yaml:"gone"`
	Held           []string       `yaml:"held"`
}

// takeBackSite puts what the case names on a new double.
func takeBackSite(t *testing.T, tc takeBackCase) *testutil.CollectiveVillage {
	t.Helper()
	site := testutil.NewCollectiveVillage(t, takeBackCollectives...)
	for _, one := range tc.Transcripts {
		id := schema.TranscriptID(expandTakeBack(one.ID))
		site.AddTranscript(id, testutil.VillageTranscriptDetails{Title: one.Title, Parent: schema.TranscriptID(expandTakeBack(one.Parent)), Agent: one.Agent, SomeoneElses: one.SomeoneElses})
		site.SetPublic(id, one.Public)
	}
	for _, share := range tc.Shares {
		at := slices.IndexFunc(takeBackCollectives, func(one testutil.VillageCollective) bool { return one.Name == share.Collective })
		site.Share(schema.TranscriptID(expandTakeBack(share.Transcript)), takeBackCollectives[at].ID, share.Status)
	}
	for _, fault := range tc.Faults {
		fault.Path, fault.Body = expandTakeBack(fault.Path), expandTakeBack(fault.Body)
		site.Fail(fault)
	}
	for _, older := range tc.Older {
		switch older {
		case "leavesSubagents":
			site.LeaveSubagents()
		case "namesNoPeople":
			site.NameNoPeople()
		case "keepsShared":
			site.KeepShared()
		default:
			t.Fatalf("unknown older behaviour %q", older)
		}
	}
	return site
}

// runVillageCommand runs one `peasant village` command the way the program does.
func runVillageCommand(t *testing.T, dir string, tty bool, stdin string, args []string) runOutcome {
	t.Helper()
	answers := func() bool { return tty }
	group := &cobra.Command{Use: "village"}
	group.AddCommand(buildVillageDeleteCommand(answers), BuildVillageUnshareCommand(), buildVillageShareCommand(pushCommandDependencies{isTTY: answers}), buildPushCommand(pushCommandDependencies{isTTY: answers}), BuildVillageTranscriptsCommand())
	readableRefusals(group)
	root := newTestRoot()
	root.Use = "peasant"
	root.AddCommand(group)
	root.SilenceErrors = true
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"--data-dir", dir, "--config-dir", dir, "--state-dir", dir, "village"}, args...))
	err := root.Execute()
	return runOutcome{stdout: stdout.String(), stderr: stderr.String(), err: err}
}

func TestVillageTakeBack(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string       `yaml:"requiredNames"`
		Cases         []takeBackCase `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(villageTakeBackYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			site, dir := takeBackSite(t, tc), t.TempDir()
			if !tc.LoggedOut {
				writeTestCredentialsFor(t, dir, site.URL())
			}
			args := make([]string, len(tc.Args))
			for i, arg := range tc.Args {
				args[i] = expandTakeBack(arg)
			}
			out := runVillageCommand(t, dir, tc.TTY, tc.Stdin, args)
			// The folders are the run's own, so the fixture names the program
			// and its flags with one word.
			program := clicommand.Prefix(clicommand.Binding{ConfigDir: dir, DataDir: dir, StateDir: dir})
			out.stdout = strings.ReplaceAll(out.stdout, program, "{peasant}")
			assertTakeBack(t, tc, site, out, program)
		})
	}
}

func assertTakeBack(t *testing.T, tc takeBackCase, site *testutil.CollectiveVillage, out runOutcome, program string) {
	t.Helper()
	exit, message := defaults.ExitOK, ""
	if out.err != nil {
		exit, message = exitCodeFor(out.err), strings.ReplaceAll(out.err.Error(), program, "{peasant}")
	}
	if exit.Int() != tc.Exit {
		t.Errorf("exit = %d, want %d", exit, tc.Exit)
	}
	if want := expandTakeBack(tc.Error); message != want {
		t.Errorf("error:\n%s\nwant:\n%s", message, want)
	}
	if want := expandTakeBack(tc.Stdout); tc.Document == nil && tc.StdoutContains == nil && out.stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", out.stdout, want)
	}
	if want := expandTakeBack(tc.Stderr); tc.StderrContains == nil && strings.TrimRight(out.stderr, "\n") != strings.TrimRight(want, "\n") {
		t.Errorf("stderr:\n%s\nwant:\n%s", out.stderr, want)
	}
	for _, want := range tc.StdoutContains {
		if !strings.Contains(out.stdout, expandTakeBack(want)) {
			t.Errorf("stdout misses %q:\n%s", want, out.stdout)
		}
	}
	for _, want := range tc.StderrContains {
		if !strings.Contains(out.stderr, expandTakeBack(want)) {
			t.Errorf("stderr misses %q:\n%s", want, out.stderr)
		}
	}
	var writes []string
	for _, request := range site.Requests() {
		if !strings.HasPrefix(request, "GET ") {
			writes = append(writes, request)
		}
	}
	var wantWrites []string
	for _, want := range tc.Writes {
		wantWrites = append(wantWrites, expandTakeBack(want))
	}
	if !slices.Equal(writes, wantWrites) {
		t.Errorf("changes sent = %v, want %v", writes, wantWrites)
	}
	if tc.NoRequests && len(site.Requests()) > 0 {
		t.Errorf("requests = %v, want none", site.Requests())
	}
	for _, id := range tc.Gone {
		if site.Holds(schema.TranscriptID(expandTakeBack(id))) {
			t.Errorf("%s is still online", id)
		}
	}
	for _, id := range tc.Held {
		if !site.Holds(schema.TranscriptID(expandTakeBack(id))) {
			t.Errorf("%s is no longer online", id)
		}
	}
	if tc.Document != nil {
		assertDocumentHolds(t, tc.Document, out.stdout)
	}
}

// assertDocumentHolds compares the keys the case names, each one exactly.
func assertDocumentHolds(t *testing.T, want map[string]any, stdout string) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, stdout)
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]any
	if err := json.Unmarshal([]byte(expandTakeBack(string(raw))), &expected); err != nil {
		t.Fatal(err)
	}
	for key, value := range expected {
		if !reflect.DeepEqual(got[key], value) {
			t.Errorf("%s = %#v, want %#v\n%s", key, got[key], value, stdout)
		}
	}
}

// TestVillageUnshareBySession resolves a session through its receipt, as
// village share does, and refuses one that was never published.
func TestVillageUnshareBySession(t *testing.T) {
	t.Parallel()
	const published, unpublished = "11111111-0000-4000-8000-00000000000a", "11111111-0000-4000-8000-00000000000c"
	w := newSelectedWorld(t, selectedCase{Seeds: []selectedSeed{
		{ID: published, Kind: "ready", Where: "repo", Published: true},
		{ID: unpublished, Kind: "ready", Where: "repo"},
	}})
	w.village.Share(published, selectedCollectiveID(t, "research"), schema.VillageShareStatusApproved)
	out := runVillageCommand(t, w.dir, false, "", []string{"unshare", "--session", published, "--session", unpublished, "--collective", "research"})
	if want := "Session " + unpublished + " was not published from this computer with this login. Give the transcript's id or page address instead.\n"; out.stderr != want {
		t.Errorf("stderr = %q, want %q", out.stderr, want)
	}
	if out.err == nil || exitCodeFor(out.err) != defaults.ExitFailure || !strings.Contains(out.stdout, "is no longer shared with the collective \"research\".\nOnly you can read it.\n") {
		t.Errorf("err = %v, stdout:\n%s", out.err, out.stdout)
	}
	if held := w.village.Audience(published); len(held) != 0 {
		t.Errorf("collectives after unshare = %v, want none", held)
	}
}
