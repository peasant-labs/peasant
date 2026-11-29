package main

import (
	"bufio"
	_ "embed"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testkit/testwait"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/web_stop_eof_cases.yaml
var webStopEOFCasesYAML []byte

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// fn wrote to standard output. Callers must not run concurrently with other
// tests that touch os.Stdout.
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	orig := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = orig })

	outCh := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		_ = r.Close()
		outCh <- string(data)
	}()

	runErr := fn()
	_ = w.Close()
	os.Stdout = orig

	return <-outCh, runErr
}

// TestStopWebEOFThenGone reproduces the shutdown race deterministically without
// timing luck: a fake listener accepts the POST /api/v1/shutdown request,
// closes the connection without a response (producing EOF), and closes the
// listener. When the port is free, stopWebWithDeps must succeed without
// signalling a non-server PID; when no shutdown was delivered or the port is
// still served, the stale-PID error and no-signal safety remain enforced.
func TestStopWebEOFThenGone(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name            string `yaml:"name"`
			HTTPMode        string `yaml:"httpMode"`
			WritePIDFile    bool   `yaml:"writePidFile"`
			IsServer        bool   `yaml:"isServer"`
			ProcessGone     bool   `yaml:"processGone"`
			PortStillServed bool   `yaml:"portStillServed"`
			WantErr         bool   `yaml:"wantErr"`
			WantErrSubstr   string `yaml:"wantErrSubstr"`
			WantOutput      string `yaml:"wantOutput"`
			WantPIDRemoved  bool   `yaml:"wantPidRemoved"`
			WantSignalled   bool   `yaml:"wantSignalled"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(webStopEOFCasesYAML, &fixture); err != nil {
		t.Fatal(err)
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Setenv(defaults.EnvXDGStateHome.String(), t.TempDir())

			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen on loopback: %v", err)
			}
			port := ln.Addr().(*net.TCPAddr).Port

			delivered := make(chan string, 1)
			switch tc.HTTPMode {
			case "eof_and_close":
				go func() {
					conn, acceptErr := ln.Accept()
					if acceptErr != nil {
						return
					}
					req, readErr := http.ReadRequest(bufio.NewReader(conn))
					if readErr == nil {
						delivered <- req.Method + " " + req.URL.Path
						_ = req.Body.Close()
					}
					_ = conn.Close()
					_ = ln.Close()
				}()
			case "conn_refused":
				_ = ln.Close()
			default:
				_ = ln.Close()
				t.Fatalf("unknown httpMode %q", tc.HTTPMode)
			}

			pidFile := pidFilePath(port)
			if tc.WritePIDFile {
				if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			signalled := false
			deps := webStopDependencies{
				isPeasantWebServer: func(pid, gotPort int) (bool, error) {
					return tc.IsServer, nil
				},
				processGone: func(pid int) (bool, error) {
					return tc.ProcessGone, nil
				},
				portServed: func(gotPort int) (string, bool) {
					if tc.PortStillServed {
						return net.JoinHostPort("127.0.0.1", strconv.Itoa(gotPort)), true
					}
					return "", false
				},
				terminateProcess: func(proc *os.Process) error {
					signalled = true
					return nil
				},
			}

			stdout, err := captureStdout(t, func() error {
				return stopWebWithDeps(port, deps)
			})

			if tc.HTTPMode == "eof_and_close" {
				gotReq := testwait.Receive(t, delivered, "fake server shutdown request")
				wantReq := http.MethodPost + " " + defaults.RouteShutdown.String()
				if gotReq != wantReq {
					t.Fatalf("delivered request = %q, want %q", gotReq, wantReq)
				}
			}

			if tc.WantErr {
				if err == nil {
					t.Fatalf("stopWebWithDeps(%d) = nil, want error containing %q", port, tc.WantErrSubstr)
				}
				if tc.WantErrSubstr != "" && !strings.Contains(err.Error(), tc.WantErrSubstr) {
					t.Fatalf("stopWebWithDeps(%d) error = %q, want substring %q", port, err, tc.WantErrSubstr)
				}
			} else if err != nil {
				t.Fatalf("stopWebWithDeps(%d) = %v, want nil", port, err)
			}

			if tc.WantOutput != "" {
				if got := strings.TrimSpace(stdout); got != tc.WantOutput {
					t.Fatalf("stdout = %q, want %q", got, tc.WantOutput)
				}
			}

			if signalled != tc.WantSignalled {
				t.Fatalf("signalled = %v, want %v", signalled, tc.WantSignalled)
			}

			if tc.WantPIDRemoved {
				if _, statErr := os.Stat(pidFile); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("PID file %s still exists (stat err: %v)", pidFile, statErr)
				}
			}
		})
	}
}
