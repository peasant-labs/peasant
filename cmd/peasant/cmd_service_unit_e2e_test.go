package main

import (
	"bytes"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"gopkg.in/yaml.v3"
)

// unitRun is what running the service unit produced.
type unitRun struct {
	harvestExit int
	// stopPostExits holds the exit status of each ExecStopPost= line. Only a
	// unit written by an older version has one.
	stopPostExits  []int
	stopPostOutput string
	output         string
}

// systemdEnvValue unquotes one Environment= value: C escapes \\ and \"
// inside double quotes and %% for a literal %.
func systemdEnvValue(t *testing.T, quoted string) string {
	t.Helper()
	if len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
		t.Fatalf("Environment= value %q is not double-quoted", quoted)
	}
	var b strings.Builder
	body := quoted[1 : len(quoted)-1]
	for i := 0; i < len(body); i++ {
		switch {
		case body[i] == '\\':
			i++
			b.WriteByte(body[i])
		case body[i] == '%':
			i++
			b.WriteByte('%')
		default:
			b.WriteByte(body[i])
		}
	}
	return b.String()
}

// runServiceUnit runs peasant-harvest.service the way systemd runs a
// oneshot: ExecStart=, then every ExecStopPost= whether ExecStart= failed or
// not, each in a subprocess whose environment is only HOME, PATH and the
// unit's Environment= lines (the user manager's environment, not the test's).
// systemd adds SERVICE_RESULT, EXIT_CODE and EXIT_STATUS for ExecStopPost=
// (systemd.exec(5)). The unit names the real peasant binary, so this is the
// production path. afterHarvest runs between the two steps and may be nil.
func runServiceUnit(t *testing.T, unitText, home string, afterHarvest func()) unitRun {
	t.Helper()
	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	for _, value := range unitDirectiveValues(unitText, "Environment=") {
		env = append(env, systemdEnvValue(t, value))
	}
	var out bytes.Buffer
	exec1 := func(line string, extraEnv ...string) int {
		words := splitSystemdExec(t, line)
		cmd := exec.Command(words[0], words[1:]...)
		cmd.Env = append(append([]string{}, env...), extraEnv...)
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		if err != nil {
			t.Fatalf("start %q: %v", words[0], err)
		}
		return 0
	}
	starts := execStartsOf(unitText)
	if len(starts) != 1 {
		t.Fatalf("unit has %d ExecStart= lines, want 1", len(starts))
	}
	run := unitRun{harvestExit: exec1(starts[0])}
	if afterHarvest != nil {
		afterHarvest()
	}
	result := "success"
	if run.harvestExit != 0 {
		result = "exit-code"
	}
	harvestBytes := out.Len()
	for _, line := range unitDirectiveValues(unitText, "ExecStopPost=") {
		run.stopPostExits = append(run.stopPostExits, exec1(line,
			defaults.EnvSystemdServiceResult.String()+"="+result, "EXIT_CODE=exited", "EXIT_STATUS="+strconv.Itoa(run.harvestExit)))
	}
	run.output = out.String()
	run.stopPostOutput = run.output[harvestBytes:]
	return run
}

// installServiceForE2E installs the unit for the real peasant binary into a
// fresh HOME with a Claude Code source holding one seeded-token session.
func installServiceForE2E(t *testing.T, configYAML string) (*serviceHarness, string, string) {
	t.Helper()
	return installServiceForE2EIn(t, newServiceHarness(t, "home dir"), configYAML)
}

// transcriptCopies lists the peasant-sync transcript copies under root.
func transcriptCopies(t *testing.T, root string) []string {
	t.Helper()
	var copies []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, "--transcript.jsonl") {
			copies = append(copies, path)
		}
		return err
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return copies
}

// assertCopiesAsRecorded requires at least one copy, each with the text the
// session was recorded with.
func assertCopiesAsRecorded(t *testing.T, root string) {
	t.Helper()
	copies := transcriptCopies(t, root)
	if len(copies) == 0 {
		t.Fatalf("no transcript copy under %s", root)
	}
	for _, path := range copies {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(serviceSeededToken)) {
			t.Errorf("%s no longer holds the text it was recorded with", path)
		}
	}
}

// storedFiles reads every file below the data directory, the database and its
// write-ahead log included.
func storedFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func assertSameFiles(t *testing.T, before, after map[string]string) {
	t.Helper()
	for path, data := range before {
		if got, ok := after[path]; !ok || got != data {
			t.Errorf("%s changed (still there: %v)", path, ok)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("%s was added", path)
		}
	}
}

// storedText is the full text the database holds for the session.
func storedText(t *testing.T, h *serviceHarness, sid string) string {
	t.Helper()
	cmd := exec.Command(h.exe, "--data-dir", h.dir, "--config-dir", h.dir, "--state-dir", h.dir,
		"export", "sessions", "--session", sid, "--stdout", "--unredacted")
	cmd.Env = []string{"HOME=" + h.dir, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("export the stored session: %v", err)
	}
	return string(out)
}

// TestServiceUnitKeepsTheOriginal: the copy and the database keep the recorded
// text over two runs, the second one after the harness deleted its own file.
// Before, the first run redacted the copy and the second run read that copy
// back into the database, so the recorded text was gone everywhere.
func TestServiceUnitKeepsTheOriginal(t *testing.T) {
	t.Parallel()
	h, home, src := installServiceForE2E(t, "")
	unit := h.read(t, serviceUnitName)
	sync := filepath.Join(home, "peasant", "peasant-sync")
	if run := runServiceUnit(t, unit, home, nil); run.harvestExit != 0 {
		t.Fatalf("first run: harvest exit %d\n%s", run.harvestExit, run.output)
	}
	assertCopiesAsRecorded(t, sync)
	if err := os.RemoveAll(filepath.Join(src, "-svc-demo")); err != nil {
		t.Fatal(err)
	}
	if run := runServiceUnit(t, unit, home, nil); run.harvestExit != 0 {
		t.Fatalf("second run: harvest exit %d\n%s", run.harvestExit, run.output)
	}
	assertCopiesAsRecorded(t, sync)
	if !strings.Contains(storedText(t, h, serviceSessionID), serviceSeededToken) {
		t.Error("the database no longer holds the recorded text")
	}
}

//go:embed testdata/service_installed_units.yaml
var serviceInstalledUnitsYAML []byte

type serviceInstalledUnitCase struct {
	Name         string `yaml:"name"`
	Unit         string `yaml:"unit"`
	BreaksConfig bool   `yaml:"breaks_config"`
}

func loadServiceInstalledUnitCases(t *testing.T) []serviceInstalledUnitCase {
	t.Helper()
	var f struct {
		RequiredNames []string                   `yaml:"required_names"`
		Cases         []serviceInstalledUnitCase `yaml:"cases"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(serviceInstalledUnitsYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tc := range f.Cases {
		names[tc.Name] = true
	}
	for _, name := range f.RequiredNames {
		if !names[name] {
			t.Errorf("service_installed_units.yaml lost the case %q", name)
		}
	}
	return f.Cases
}

// TestInstalledServiceUnitNoLongerRewrites: the unit an older version wrote
// stays on the computer after an update. Its redact line must succeed, print
// nothing, and change no stored file and no byte of the database.
func TestInstalledServiceUnitNoLongerRewrites(t *testing.T) {
	t.Parallel()
	for _, tc := range loadServiceInstalledUnitCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			h, home, _ := installServiceForE2E(t, "output: {}\n")
			unit := strings.NewReplacer("{{EXE}}", h.exe, "{{DIR}}", home).Replace(tc.Unit)
			store := filepath.Join(home, "peasant")
			var before map[string]string
			run := runServiceUnit(t, unit, home, func() {
				if tc.BreaksConfig {
					if err := os.WriteFile(filepath.Join(store, "config.yaml"), []byte("redaction: [\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				before = storedFiles(t, store)
			})
			if run.harvestExit != 0 {
				t.Fatalf("harvest exit %d\n%s", run.harvestExit, run.output)
			}
			if len(run.stopPostExits) != 1 || run.stopPostExits[0] != 0 {
				t.Errorf("redact step exits = %v, want one success\n%s", run.stopPostExits, run.output)
			}
			if run.stopPostOutput != "" {
				t.Errorf("the redact step printed %q, want nothing", run.stopPostOutput)
			}
			assertSameFiles(t, before, storedFiles(t, store))
			assertCopiesAsRecorded(t, filepath.Join(store, "peasant-sync"))
		})
	}
}

// installServiceForE2EIn is installServiceForE2E on an existing harness.
func installServiceForE2EIn(t *testing.T, h *serviceHarness, configYAML string) (*serviceHarness, string, string) {
	t.Helper()
	h.exe = buildPeasantMatrixBinary(t)
	home := h.dir
	src := filepath.Join(home, ".claude", "projects")
	writeServiceClaudeSession(t, src, "demo")
	if configYAML != "" {
		cfgDir := filepath.Join(home, "peasant")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYAML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := h.run(t, "install"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	return h, home, src
}
