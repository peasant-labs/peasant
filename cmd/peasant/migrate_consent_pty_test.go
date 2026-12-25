package main

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/migrate_mounted.yaml
var migrateMountedYAML []byte

type migrateMountedStore string

const (
	// migrateMountedNothing is behind by quick steps and holds no session.
	migrateMountedNothing migrateMountedStore = "nothing-to-convert"
	// migrateMountedSession owes a long step and holds one session to convert.
	migrateMountedSession migrateMountedStore = "one-session"
)

func seedMigrateMounted(t *testing.T, dir string, kind migrateMountedStore) {
	t.Helper()
	switch kind {
	case migrateMountedNothing:
		seedPolicyStore(t, dir, "real-quick")
	case migrateMountedSession:
		if err := os.MkdirAll(string(defaults.ResolveDataDirPathWith(dir)), defaults.PrivateDirPerm); err != nil {
			t.Fatal(err)
		}
		seedMigrateCmdStore(t, dir, filepath.Join(dir, "sync"))
		conn, err := sqlite.OpenConn(string(defaults.ResolveDBFilePathWith(dir)), sqlite.OpenReadWrite)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(sqlitex.ExecuteTransient(conn, `INSERT INTO pending_recounts(name) VALUES('turn_counts')`, nil), conn.Close()); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown store %q", kind)
	}
}

// TestMigrateMounted runs `peasant migrate` on a terminal over a store that is
// behind, and answers each question when it is on screen.
func TestMigrateMounted(t *testing.T) {
	const childEnabled = "1"
	if os.Getenv("PEASANT_TEST_MIGRATE_CHILD") == childEnabled {
		root := newTestRoot()
		root.AddCommand(BuildMigrateCommand())
		dir := os.Getenv("PEASANT_TEST_MIGRATE_DIR")
		root.SetArgs([]string{"--data-dir", dir, "--config-dir", dir, "--state-dir", dir, "--config", filepath.Join(dir, "migrate.yaml"), "migrate"})
		if err := root.Execute(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name       string              `yaml:"name"`
			Store      migrateMountedStore `yaml:"store"`
			Questions  []string            `yaml:"questions"`
			WantShown  []string            `yaml:"wantShown"`
			WantAbsent []string            `yaml:"wantAbsent"`
			WantLogged []string            `yaml:"wantLogged"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(migrateMountedYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			master, terminal := openTestTerminal(t)
			setTestTerminalSize(t, terminal, 24, 80)
			dir := t.TempDir()
			seedMigrateMounted(t, dir, c.Store)
			if err := os.WriteFile(filepath.Join(dir, "migrate.yaml"), []byte("version: 1\noutput:\n  basePath: "+filepath.Join(dir, "sync")+"\n"), defaults.PrivateFilePerm); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMigrateMounted$")
			child.Env = append(os.Environ(), "PEASANT_TEST_MIGRATE_CHILD="+childEnabled, "PEASANT_TEST_MIGRATE_DIR="+dir)
			child.Stdin, child.Stdout, child.Stderr = terminal, terminal, terminal
			var asked []*signalWriter
			writers := []io.Writer{newSignalWriter("")}
			for _, question := range c.Questions {
				asked = append(asked, newSignalWriter(question))
				writers = append(writers, asked[len(asked)-1])
			}
			output := writers[0].(*signalWriter)
			drained := make(chan error, 1)
			go func() { _, err := io.Copy(io.MultiWriter(writers...), master); drained <- err }()
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- child.Wait() }()
			for i, question := range asked {
				select {
				case <-question.seen:
				case err := <-done:
					t.Fatalf("migrate exited before it asked %q: %v\n%s", c.Questions[i], err, output.String())
				case <-ctx.Done():
					t.Fatalf("migrate did not ask %q: %v\n%s", c.Questions[i], ctx.Err(), output.String())
				}
				if _, err := master.Write([]byte("y\n")); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("migrate failed: %v\n%s", err, output.String())
				}
			case <-ctx.Done():
				t.Fatalf("migrate did not finish: %v\n%s", ctx.Err(), output.String())
			}
			_ = terminal.Close()
			if err := <-drained; err != nil && !errors.Is(err, syscall.EIO) {
				t.Fatal(err)
			}
			text := ansi.Strip(output.String())
			for _, want := range c.WantShown {
				if !strings.Contains(text, want) {
					t.Errorf("not shown: %q\n%s", want, text)
				}
			}
			for _, unwanted := range c.WantAbsent {
				if strings.Contains(text, unwanted) {
					t.Errorf("shown: %q\n%s", unwanted, text)
				}
			}
			logged := readUpgradeLog(t, dir)
			for _, want := range c.WantLogged {
				if !strings.Contains(logged, want) {
					t.Errorf("not logged: %q\n%s", want, logged)
				}
			}
		})
	}
}

// readUpgradeLog returns the one upgrade log under the state directory dir.
func readUpgradeLog(t *testing.T, dir string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, string(defaults.AppName), "logs", storeUpgradeLogPrefix+"*.log"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("upgrade logs = %v, %v, want one", paths, err)
	}
	body, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
