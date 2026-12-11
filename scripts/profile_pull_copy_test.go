package scripts_test

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/testutil"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/profile_pull_copy/*.yaml
var profilePullScriptFixtures embed.FS

const profilePullCasesPath = "testdata/profile_pull_copy/cases.yaml"
const profilePullManifestPath = "testdata/profile_pull_copy/manifest.yaml"

// profilePullChildCaseEnv names the fixture case whose child steps this test
// binary performs when the production pull script runs it as the profiled
// command. It is dispatched from the package's single TestMain (see
// profile_push_copy_test.go).
const profilePullChildCaseEnv = "PEASANT_PULL_PROFILE_CHILD_CASE"

type profilePullScriptCase struct {
	Name string `yaml:"name"`
	// Setup is performed by the test below the case root before the script runs.
	Setup []profileStep `yaml:"setup"`
	Args  []string      `yaml:"args"`
	// Child is what the profiled command does; when it is empty no command is
	// passed after --.
	Child      []profileStep     `yaml:"child"`
	Status     int               `yaml:"status"`
	Output     string            `yaml:"output"`
	Files      map[string]string `yaml:"files"`
	ExactFiles map[string]string `yaml:"exactFiles"`
	Absent     []string          `yaml:"absent"`
	EmptyDirs  []string          `yaml:"emptyDirs"`
	PrivateDir string            `yaml:"privateDir"`
}

// loadProfilePullScriptFixtures decodes the pull harness cases and enforces the
// exact required-names manifest, mirroring the push harness loader.
func loadProfilePullScriptFixtures(t *testing.T) []profilePullScriptCase {
	t.Helper()
	data, err := profilePullScriptFixtures.ReadFile(profilePullCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	var cases []profilePullScriptCase
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		t.Fatalf("fixture must have exactly one document: %v", err)
	}
	data, err = profilePullScriptFixtures.ReadFile(profilePullManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(data, "pull profile script")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		names = append(names, c.Name)
		if err := validateProfileSteps(c.Setup, "pull profile script case "+c.Name+" setup"); err != nil {
			t.Fatal(err)
		}
		if err := validateProfileSteps(c.Child, "pull profile script case "+c.Name+" child"); err != nil {
			t.Fatal(err)
		}
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "pull profile script"); err != nil {
		t.Fatal(err)
	}
	return cases
}

// runProfilePullChild is the profiled command for the pull harness: it performs
// the named case's child steps in the environment the production script gives
// it and returns the status to exit with. Dispatched from TestMain.
func runProfilePullChild(name string, args []string) int {
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "profiled command for fixture case %q in scripts/profile_pull_copy_test.go failed: %v\n", name, err)
		return profileChildStepFailed
	}
	var cases []profilePullScriptCase
	if err := func() error {
		// Reuse the push fixture loader's decoding discipline by decoding the
		// pull fixtures with the same strictness here.
		data, err := profilePullScriptFixtures.ReadFile(profilePullCasesPath)
		if err != nil {
			return err
		}
		decoder := yaml.NewDecoder(strings.NewReader(string(data)))
		decoder.KnownFields(true)
		return decoder.Decode(&cases)
	}(); err != nil {
		return fail(err)
	}
	index := slices.IndexFunc(cases, func(c profilePullScriptCase) bool { return c.Name == name })
	if index < 0 {
		return fail(fmt.Errorf("no fixture case has this name; %s must name a case in %s", profilePullChildCaseEnv, profilePullCasesPath))
	}
	root := os.Getenv("ROOT")
	if !filepath.IsAbs(root) {
		return fail(fmt.Errorf("ROOT is %q, not the absolute case root the test exports", root))
	}
	err := profileStepRunner{root: root, lookup: os.LookupEnv, args: args}.run(cases[index].Child)
	var exit errProfileExit
	switch {
	case errors.As(err, &exit):
		return exit.status
	case err != nil:
		return fail(err)
	}
	return 0
}

// TestProfilePullCopy exercises scripts/profile-pull-copy.sh against the same
// structural security cases the push harness proves, with the pull workspace
// prefix and pull dry-run banner.
func TestProfilePullCopy(t *testing.T) {
	if err := prepareProfileScriptBase("/tmp/opencode"); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("profile-pull-copy.sh")
	if err != nil {
		t.Fatal(err)
	}
	// The profiled command is this test binary: TestMain runs the case's child
	// steps when it sees profilePullChildCaseEnv.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range loadProfilePullScriptFixtures(t) {
		t.Run(c.Name, func(t *testing.T) {
			root, err := os.MkdirTemp("/tmp/opencode", "peasant-pull-profile-test-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(root) })
			if err := os.WriteFile(filepath.Join(root, "sentinel"), []byte("untouched"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := (profileStepRunner{root: root}).run(c.Setup); err != nil {
				t.Fatalf("setup: %v", err)
			}
			args := []string{script}
			for _, arg := range c.Args {
				args = append(args, strings.ReplaceAll(arg, "{root}", root))
			}
			if len(c.Child) > 0 {
				args = append(args, "--", self, "argument with spaces")
			}
			cmd := exec.CommandContext(ctx, "bash", args...)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "ROOT="+root, profilePullChildCaseEnv+"="+c.Name)
			out, runErr := cmd.CombinedOutput()
			status := 0
			if runErr != nil {
				var exit *exec.ExitError
				if !errors.As(runErr, &exit) {
					t.Fatalf("run production script: %v", runErr)
				}
				status = exit.ExitCode()
			}
			if status != c.Status || !strings.Contains(string(out), c.Output) {
				t.Errorf("status=%d want=%d; want output %q\n%s", status, c.Status, c.Output, out)
			}
			assertFile := func(name, want string, exact bool) {
				t.Helper()
				got, err := os.ReadFile(filepath.Join(root, name))
				if err != nil || !strings.Contains(string(got), want) || (exact && string(got) != want) {
					t.Errorf("%s: got %q, err=%v; want %q (exact=%v)", name, got, err, want, exact)
				}
			}
			assertFile("sentinel", "untouched", true)
			for name, want := range c.Files {
				assertFile(name, want, false)
			}
			for name, want := range c.ExactFiles {
				assertFile(name, want, true)
			}
			for _, name := range c.Absent {
				if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
					t.Errorf("%s should be absent: %v", name, err)
				}
			}
			for _, name := range c.EmptyDirs {
				entries, err := os.ReadDir(filepath.Join(root, name))
				if err != nil || len(entries) != 0 {
					t.Errorf("%s should be an empty directory: %v, %v", name, entries, err)
				}
			}
			if c.PrivateDir != "" {
				info, err := os.Stat(filepath.Join(root, c.PrivateDir))
				if err != nil || info.Mode().Perm() != 0700 {
					t.Errorf("%s must have private mode 0700: %v, %v", c.PrivateDir, info, err)
				}
			}
		})
	}
}
