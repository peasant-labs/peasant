//go:build unix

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

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
)

//go:embed testdata/question_interrupt.yaml
var questionInterruptYAML []byte

// questionStore is the store a stopped question is asked over.
type questionStore string

const (
	// questionStoreBehind owes a long step and holds a session to convert.
	questionStoreBehind questionStore = "behind"
	// questionStoreOld is from before the one-time harness rename.
	questionStoreOld questionStore = "before-the-rename"
	// questionStoreCurrent is up to date and holds sessions.
	questionStoreCurrent questionStore = "current"
)

func seedQuestionStore(t *testing.T, dir string, kind questionStore) {
	t.Helper()
	switch kind {
	case questionStoreBehind:
		seedMigrateMounted(t, dir, migrateMountedSession)
	case questionStoreOld:
		path := string(defaults.ResolveDBFilePathWith(dir))
		if err := os.MkdirAll(filepath.Dir(path), defaults.PrivateDirPerm); err != nil {
			t.Fatal(err)
		}
		conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite|sqlite.OpenCreate)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(sqlitex.ExecuteScript(conn, `CREATE TABLE sessions(session_id TEXT PRIMARY KEY, harness TEXT);
INSERT INTO sessions VALUES('one','claude');
PRAGMA user_version = 32;`, nil), conn.Close()); err != nil {
			t.Fatal(err)
		}
	case questionStoreCurrent:
		seedPruneTestSessions(t, dir)
	default:
		t.Fatalf("unknown store %q", kind)
	}
}

// questionWork is what a stopped command must have left undone.
type questionWork string

const (
	questionWorkUpgrade  questionWork = "upgrade"
	questionWorkConvert  questionWork = "convert"
	questionWorkSessions questionWork = "sessions"
)

func requireQuestionWorkLeft(t *testing.T, dir string, left questionWork) {
	t.Helper()
	path := string(defaults.ResolveDBFilePathWith(dir))
	switch left {
	case questionWorkUpgrade:
		plan, err := store.PlanUpgrade(path)
		if err != nil || !plan.HasLongStep() {
			t.Errorf("the long upgrade step is gone: %d step(s), %v", len(plan.Steps), err)
		}
	case questionWorkConvert:
		options, err := generationStoreOptionsReadOnly(filepath.Join(dir, "sync"))
		if err != nil {
			t.Fatal(err)
		}
		db, err := store.OpenReadOnlyWithOptions(path, options...)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		plan, err := db.PlanMigration(t.Context())
		if err != nil || !migrateHasWork(plan) {
			t.Errorf("no session is left to convert: %+v, %v", plan, err)
		}
	case questionWorkSessions:
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := db.QueryPrunableSessions(t.Context(), ingest.PruneFilter{All: true})
		if err != nil || len(rows) == 0 {
			t.Errorf("the sessions are gone: %d, %v", len(rows), err)
		}
	default:
		t.Fatalf("unknown work %q", left)
	}
}

// questionStop is how a person or a system ends a command that is waiting.
type questionStop string

const (
	questionStopCtrlC     questionStop = "ctrl+c"
	questionStopTerminate questionStop = "terminate"
)

const (
	peasantChildArgsEnv   = "PEASANT_TEST_CHILD_ARGS"
	peasantChildSeparator = "\x1f"
)

// peasantChild is the real command line as a process of its own, with its
// configuration, data and state in dir. TestStopAtAQuestion is its way in.
func peasantChild(t *testing.T, ctx context.Context, dir string, args ...string) *exec.Cmd {
	t.Helper()
	config := filepath.Join(dir, "peasant.yaml")
	if err := os.WriteFile(config, []byte("version: 1\noutput:\n  basePath: "+filepath.Join(dir, "sync")+"\n"), defaults.PrivateFilePerm); err != nil {
		t.Fatal(err)
	}
	args = append([]string{"--data-dir", dir, "--config-dir", dir, "--state-dir", dir, "--config", config}, args...)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStopAtAQuestion$")
	child.Env = append(os.Environ(), peasantChildArgsEnv+"="+strings.Join(args, peasantChildSeparator), "TMPDIR="+t.TempDir())
	return child
}

// TestStopAtAQuestion runs the real command line in a session of its own on a
// terminal, so ctrl+c is a key the terminal turns into the signal, and stops
// it while a question is on screen.
func TestStopAtAQuestion(t *testing.T) {
	if raw := os.Getenv(peasantChildArgsEnv); raw != "" {
		os.Args = append([]string{"peasant"}, strings.Split(raw, peasantChildSeparator)...)
		main()
		os.Exit(0)
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string            `yaml:"name"`
			Store    questionStore     `yaml:"store"`
			Args     []string          `yaml:"args"`
			Agree    []string          `yaml:"agree"`
			StopAt   string            `yaml:"stopAt"`
			Stop     questionStop      `yaml:"stop"`
			WantLast string            `yaml:"wantLast"`
			WantExit defaults.ExitCode `yaml:"wantExit"`
			WantLeft questionWork      `yaml:"wantLeft"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(questionInterruptYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			master, terminal := openTestTerminal(t)
			setTestTerminalSize(t, terminal, 24, 200)
			dir := t.TempDir()
			seedQuestionStore(t, dir, c.Store)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			child := peasantChild(t, ctx, dir, c.Args...)
			child.Stdin, child.Stdout, child.Stderr = terminal, terminal, terminal
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}

			questions := append(append([]string{}, c.Agree...), c.StopAt)
			output := newSignalWriter("")
			writers := []io.Writer{output}
			var asked []*signalWriter
			for _, question := range questions {
				asked = append(asked, newSignalWriter(question))
				writers = append(writers, asked[len(asked)-1])
			}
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
					t.Fatalf("the command ended before it asked %q: %v\n%s", questions[i], err, output.String())
				case <-ctx.Done():
					t.Fatalf("the command did not ask %q\n%s", questions[i], output.String())
				}
				if i < len(c.Agree) {
					if _, err := master.WriteString("y\n"); err != nil {
						t.Fatal(err)
					}
				}
			}
			switch c.Stop {
			case questionStopCtrlC:
				if _, err := master.WriteString("\x03"); err != nil {
					t.Fatal(err)
				}
			case questionStopTerminate:
				if err := child.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatalf("unknown stop %q", c.Stop)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Errorf("%s did not end the question\n%s", c.Stop, output.String())
				cancel()
				<-done
			}
			if got := child.ProcessState.ExitCode(); got != c.WantExit.Int() {
				t.Errorf("exit status = %d (%v), want %d", got, child.ProcessState, c.WantExit)
			}
			_ = terminal.Close()
			if err := <-drained; err != nil && !errors.Is(err, syscall.EIO) {
				t.Fatal(err)
			}
			// Everything after the question: the key as the terminal shows it,
			// then the one line, on a line of its own and ended.
			_, after, _ := strings.Cut(output.String(), c.StopAt)
			if _, last, _ := strings.Cut(after, "\r\n"); last != c.WantLast+"\r\n" {
				t.Errorf("after the question: %q, want the one line %q", after, c.WantLast)
			}
			requireQuestionWorkLeft(t, dir, c.WantLeft)
		})
	}
}

// TestAStoppedPublishKeepsItsStatus stops a publish at its question. Nothing was
// sent, and the status still says that a person stopped it.
func TestAStoppedPublishKeepsItsStatus(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := promptCollectiveConfirmation(ctx, strings.NewReader("y\n"), io.Discard, 1, []string{"garden"})
	if got := exitCodeFor(&pushNothingAttemptedError{cause: err}); got != defaults.ExitInterrupted {
		t.Errorf("exit status = %d (%v), want %d", got, err, defaults.ExitInterrupted)
	}
}
