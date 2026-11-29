//go:build linux

package main

import (
	_ "embed"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"

	"github.com/peasant-labs/peasant/internal/testkit/testwait"
	"github.com/peasant-labs/peasant/internal/testutil"
)

const (
	linuxZombieChildEnv   = "PEASANT_TEST_LINUX_ZOMBIE_CHILD"
	linuxZombieChildValue = "exit-as-zombie"
)

// Exit before TestMain or flag parsing so the child terminates immediately
// and remains a zombie until the parent calls Wait.
func init() {
	if os.Getenv(linuxZombieChildEnv) == linuxZombieChildValue {
		os.Exit(0)
	}
}

//go:embed testdata/web_process_linux_stat.yaml
var webProcessLinuxStatYAML []byte

func TestIsProcStatGone(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name string `yaml:"name"`
			Stat string `yaml:"stat"`
			Want bool   `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(webProcessLinuxStatYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			if got := isProcStatGone([]byte(tc.Stat)); got != tc.Want {
				t.Fatalf("isProcStatGone(%q) = %v, want %v", tc.Stat, got, tc.Want)
			}
		})
	}
}

// TestProcessGoneReportsExitedUnwaitedChildAsGone proves processGone treats a
// real Linux zombie (exited child whose /proc/<pid> directory still exists
// until Wait reaps it) as gone.
func TestProcessGoneReportsExitedUnwaitedChildAsGone(t *testing.T) {
	t.Parallel()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("create exit pipe: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), linuxZombieChildEnv+"="+linuxZombieChildValue)
	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		_ = w.Close()
		t.Fatalf("start child: %v", err)
	}
	_ = w.Close()
	t.Cleanup(func() { _ = cmd.Wait() })

	// Closing the child's stdout fd during do_exit wakes this read.
	if _, err := io.ReadAll(r); err != nil {
		t.Fatalf("wait for child stdout EOF: %v", err)
	}

	pid := cmd.Process.Pid
	statPath := fmt.Sprintf("/proc/%d/stat", pid)
	testwait.Until(t, fmt.Sprintf("PID %d to enter zombie state", pid), func() bool {
		stat, readErr := os.ReadFile(statPath)
		return readErr == nil && isProcStatGone(stat)
	})

	// Confirm the /proc/<pid> directory is still present (not yet reaped).
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err != nil {
		t.Fatalf("/proc/%d disappeared before Wait: %v", pid, err)
	}

	gone, err := processGone(pid)
	if err != nil {
		t.Fatalf("processGone(%d) error = %v, want nil", pid, err)
	}
	if !gone {
		t.Fatalf("processGone(%d) = false for unwaited zombie child, want true", pid)
	}
}
