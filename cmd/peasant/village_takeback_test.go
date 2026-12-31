package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

// takeBackState is what a site holds.
type takeBackState struct {
	Transcripts []struct {
		ID           string `yaml:"id"`
		Title        string `yaml:"title"`
		Parent       string `yaml:"parent"`
		Agent        bool   `yaml:"agent"`
		Public       bool   `yaml:"public"`
		Private      bool   `yaml:"private"`
		SomeoneElses bool   `yaml:"someoneElses"`
	} `yaml:"transcripts"`
	Shares []struct {
		Transcript string                    `yaml:"transcript"`
		Collective string                    `yaml:"collective"`
		Status     schema.VillageShareStatus `yaml:"status"`
	} `yaml:"shares"`
}

func (s takeBackState) putOn(site *testutil.CollectiveVillage) {
	for _, one := range s.Transcripts {
		id := schema.TranscriptID(expandTakeBack(one.ID))
		site.AddTranscript(id, testutil.VillageTranscriptDetails{Title: one.Title, Parent: schema.TranscriptID(expandTakeBack(one.Parent)), Agent: one.Agent, SomeoneElses: one.SomeoneElses, Private: one.Private})
		site.SetPublic(id, one.Public)
	}
	for _, share := range s.Shares {
		at := slices.IndexFunc(takeBackCollectives, func(one testutil.VillageCollective) bool { return one.Name == share.Collective })
		site.Share(schema.TranscriptID(expandTakeBack(share.Transcript)), takeBackCollectives[at].ID, share.Status)
	}
}

type takeBackCase struct {
	Name          string `yaml:"name"`
	takeBackState `yaml:",inline"`
	Shown         *struct {
		takeBackState `yaml:",inline"`
		// Ask is the transcript that was shown, {a} when empty.
		Ask string `yaml:"ask"`
	} `yaml:"shown"`
	WhileAsked *takeBackState `yaml:"whileAsked"`

	Faults    []testutil.VillageFault `yaml:"faults"`
	AlsoTakes string                  `yaml:"alsoTakes"`
	// BothSites runs the case a second time on a site that takes the subagent
	// transcripts out of a collective by itself.
	BothSites bool     `yaml:"bothSites"`
	Older     []string `yaml:"older"`
	LoggedOut bool     `yaml:"loggedOut"`
	TTY       bool     `yaml:"tty"`
	Stdin     string   `yaml:"stdin"`
	Args      []string `yaml:"args"`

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
	// Audience is the collectives each named transcript is in afterwards.
	Audience map[string][]string `yaml:"audience"`
}

// takeBackSite puts what the case names on a new double.
func takeBackSite(t *testing.T, tc takeBackCase) *testutil.CollectiveVillage {
	t.Helper()
	site := testutil.NewCollectiveVillage(t, takeBackCollectives...)
	tc.putOn(site)
	if tc.AlsoTakes != "" {
		site.DeleteAlso(schema.TranscriptID(expandTakeBack(tc.AlsoTakes)))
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
		case "unsharesSubagents":
			site.UnshareSubagents()
		case "keepsShared":
			site.KeepShared()
		default:
			t.Fatalf("unknown older behaviour %q", older)
		}
	}
	return site
}

// deletionCode is the code the command shows for the case's transcript, had
// from a site of its own.
func deletionCode(t *testing.T, tc takeBackCase) string {
	t.Helper()
	state, ask := tc.takeBackState, "{a}"
	if tc.Shown != nil {
		state = tc.Shown.takeBackState
		if tc.Shown.Ask != "" {
			ask = tc.Shown.Ask
		}
	}
	site, dir := takeBackSite(t, takeBackCase{takeBackState: state}), t.TempDir()
	writeTestCredentialsFor(t, dir, site.URL())
	out := runVillageCommand(t, dir, false, strings.NewReader(""), []string{"delete", expandTakeBack(ask), "--json"})
	var shown struct {
		Command string `json:"confirm_command"`
	}
	if err := json.Unmarshal([]byte(out.stdout), &shown); err != nil {
		t.Fatalf("show the transcript: %v\n%s", err, out.stdout)
	}
	_, code, found := strings.Cut(shown.Command, "--confirm ")
	if !found {
		return "none" // not a transcript this account can delete
	}
	return code
}

// TestVillageDeleteCodeBelongsToTheLogin pins that the code cannot be worked out
// from what the transcript page shows: another login gets another one.
func TestVillageDeleteCodeBelongsToTheLogin(t *testing.T) {
	t.Parallel()
	const id = "bbbbbbbb-0000-4000-8000-00000000000a"
	site, dir := testutil.NewCollectiveVillage(t), t.TempDir()
	site.AddTranscript(id, testutil.VillageTranscriptDetails{Title: "Fix the login page"})
	writeTestCredentialsFor(t, dir, site.URL())
	show := func() string {
		out := runVillageCommand(t, dir, false, strings.NewReader(""), []string{"delete", id, "--json"})
		_, code, found := strings.Cut(out.stdout, "--confirm ")
		if !found {
			t.Fatalf("no command to confirm: %v\n%s", out.err, out.stdout)
		}
		code, _, _ = strings.Cut(code, `"`)
		return code
	}
	first := show()
	if again := show(); again != first {
		t.Errorf("the same login got %q and then %q", first, again)
	}
	path := filepath.Join(string(defaults.ResolveConfigDirPathWith(dir)), string(defaults.CredentialsFile))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(string(raw), "test-api-key-abc", "test-api-key-xyz", 1)
	if err := os.WriteFile(path, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if second := show(); second == first {
		t.Errorf("another login got the same code %q", second)
	}
}

// changingInput changes the site when the first answer is read.
type changingInput struct {
	io.Reader
	change func()
}

func (r *changingInput) Read(p []byte) (int, error) {
	if r.change != nil {
		r.change()
		r.change = nil
	}
	return r.Reader.Read(p)
}

// runVillageCommand runs one `peasant village` command the way the program does.
func runVillageCommand(t *testing.T, dir string, tty bool, stdin io.Reader, args []string) runOutcome {
	t.Helper()
	answers := func() bool { return tty }
	reads := func(io.Reader) bool { return tty }
	group := &cobra.Command{Use: "village"}
	group.AddCommand(buildVillageDeleteCommand(reads), BuildVillageUnshareCommand(), buildVillageShareCommand(pushCommandDependencies{isTTY: answers}), buildPushCommand(pushCommandDependencies{isTTY: answers}), BuildVillageTranscriptsCommand())
	readableRefusals(group)
	root := newTestRoot()
	root.Use = "peasant"
	root.AddCommand(group)
	root.SilenceErrors = true
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(stdin)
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
	cases := fixture.Cases
	for _, tc := range fixture.Cases {
		if tc.BothSites {
			tc.Name += "_on_a_site_that_does_it"
			tc.Older = append(slices.Clone(tc.Older), "unsharesSubagents")
			cases = append(cases, tc)
		}
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			site, dir := takeBackSite(t, tc), t.TempDir()
			if !tc.LoggedOut {
				writeTestCredentialsFor(t, dir, site.URL())
			}
			code := "none"
			if strings.Contains(strings.Join(tc.Args, " ")+tc.Error+fmt.Sprint(tc.Document), "{code}") || slices.Contains(tc.Args, "{part}") {
				code = deletionCode(t, tc)
			}
			args := make([]string, len(tc.Args))
			for i, arg := range tc.Args {
				args[i] = strings.NewReplacer("{code}", code, "{part}", code[:len(code)-1]).Replace(expandTakeBack(arg))
			}
			stdin := &changingInput{Reader: strings.NewReader(tc.Stdin)}
			if tc.WhileAsked != nil {
				stdin.change = func() { tc.WhileAsked.putOn(site) }
			}
			out := runVillageCommand(t, dir, tc.TTY, stdin, args)
			// The folders are the run's own, so the fixture names the program
			// and its flags with one word.
			program := clicommand.Prefix(clicommand.Binding{ConfigDir: dir, DataDir: dir, StateDir: dir})
			out.stdout = strings.ReplaceAll(out.stdout, program, "{peasant}")
			if out.err != nil {
				out.err = &readableError{text: strings.NewReplacer(program, "{peasant}", code, "{code}").Replace(out.err.Error()), cause: out.err}
			}
			out.stdout = strings.ReplaceAll(out.stdout, "--confirm "+code, "--confirm {code}")
			assertTakeBack(t, tc, site, out)
		})
	}
}

func assertTakeBack(t *testing.T, tc takeBackCase, site *testutil.CollectiveVillage, out runOutcome) {
	t.Helper()
	exit, message := defaults.ExitOK, ""
	if out.err != nil {
		exit, message = exitCodeFor(out.err), out.err.Error()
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
	for id, names := range tc.Audience {
		var got []string
		for held := range site.Audience(schema.TranscriptID(expandTakeBack(id))) {
			at := slices.IndexFunc(takeBackCollectives, func(one testutil.VillageCollective) bool { return one.ID == held })
			got = append(got, takeBackCollectives[at].Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, names) {
			t.Errorf("%s is in %v, want %v", id, got, names)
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
	out := runVillageCommand(t, w.dir, false, strings.NewReader(""), []string{"unshare", "--session", published, "--session", unpublished, "--collective", "research"})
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

// TestVillageDeleteAsksOnlyAtATerminal runs the command as the program builds
// it: a yes from anything but a terminal deletes nothing.
func TestVillageDeleteAsksOnlyAtATerminal(t *testing.T) {
	t.Parallel()
	const id = "bbbbbbbb-0000-4000-8000-00000000000a"
	run := func(t *testing.T, in io.Reader) (*testutil.CollectiveVillage, error) {
		t.Helper()
		site, dir := testutil.NewCollectiveVillage(t), t.TempDir()
		site.AddTranscript(id, testutil.VillageTranscriptDetails{Title: "Fix the login page"})
		writeTestCredentialsFor(t, dir, site.URL())
		root := newTestRoot()
		root.AddCommand(BuildVillageDeleteCommand())
		root.SetIn(in)
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs([]string{"--data-dir", dir, "--config-dir", dir, "--state-dir", dir, "delete", id})
		return site, root.Execute()
	}
	t.Run("a pipe is refused", func(t *testing.T) {
		t.Parallel()
		in, out, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		_, _ = out.WriteString("y\n")
		_ = out.Close()
		site, err := run(t, in)
		if err == nil || exitCodeFor(err) != defaults.ExitNothingAttempted || !site.Holds(id) {
			t.Errorf("err = %v, still online = %v, want a refusal and the transcript", err, site.Holds(id))
		}
	})
	t.Run("a terminal is asked", func(t *testing.T) {
		t.Parallel()
		master, terminal := openTestTerminal(t)
		_, _ = master.WriteString("y\n")
		site, err := run(t, terminal)
		if err != nil || site.Holds(id) {
			t.Errorf("err = %v, still online = %v, want it deleted", err, site.Holds(id))
		}
	})
}
