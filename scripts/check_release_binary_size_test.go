package scripts_test

import (
	"bytes"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/check-release-binary-size/cases.yaml
var releaseBinarySizeCasesYAML []byte

//go:embed testdata/check-release-binary-size/manifest.yaml
var releaseBinarySizeManifestYAML []byte

type releaseBinaryFixture struct {
	Path       string `yaml:"path"`
	SizeOffset int64  `yaml:"sizeOffset"`
}

type releaseBinarySizeCase struct {
	Name       string                 `yaml:"name"`
	Binaries   []releaseBinaryFixture `yaml:"binaries"`
	RawFiles   []string               `yaml:"rawFiles"`
	WantStatus int                    `yaml:"wantStatus"`
	WantStdout []string               `yaml:"wantStdout"`
	WantStderr []string               `yaml:"wantStderr"`
}

func loadReleaseBinarySizeCases(t *testing.T) []releaseBinarySizeCase {
	t.Helper()
	var cases []releaseBinarySizeCase
	if err := testutil.DecodeFixtureYAML(releaseBinarySizeCasesYAML, &cases); err != nil {
		t.Fatalf("decode check-release-binary-size cases: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("check-release-binary-size cases fixture declares no cases")
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(releaseBinarySizeManifestYAML, "check-release-binary-size")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "check-release-binary-size"); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestCheckReleaseBinarySize(t *testing.T) {
	const limitBytes int64 = 128 << 20
	script, err := filepath.Abs("check-release-binary-size")
	if err != nil {
		t.Fatalf("resolve check-release-binary-size script: %v", err)
	}

	for _, c := range loadReleaseBinarySizeCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			distDir := filepath.Join(t.TempDir(), "dist")
			if err := os.MkdirAll(distDir, 0o755); err != nil {
				t.Fatalf("mkdir dist: %v", err)
			}

			for _, raw := range c.RawFiles {
				target := filepath.Join(distDir, raw)
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatalf("mkdir parent for %s: %v", raw, err)
				}
				if err := os.WriteFile(target, []byte("fixture\n"), 0o644); err != nil {
					t.Fatalf("write raw file %s: %v", raw, err)
				}
			}

			for _, bin := range c.Binaries {
				target := filepath.Join(distDir, bin.Path)
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatalf("mkdir parent for %s: %v", bin.Path, err)
				}
				size := limitBytes + bin.SizeOffset
				f, err := os.Create(target)
				if err != nil {
					t.Fatalf("create %s: %v", target, err)
				}
				if err := f.Truncate(size); err != nil {
					_ = f.Close()
					t.Fatalf("truncate %s to %d bytes: %v", target, size, err)
				}
				if err := f.Close(); err != nil {
					t.Fatalf("close %s: %v", target, err)
				}
			}

			cmd := exec.Command("bash", script, distDir)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			runErr := cmd.Run()

			status := 0
			if runErr != nil {
				var exit *exec.ExitError
				if !errors.As(runErr, &exit) {
					t.Fatalf("run %s: %v", script, runErr)
				}
				status = exit.ExitCode()
			}
			if status != c.WantStatus {
				t.Fatalf("exit status = %d, want %d\nstdout:\n%s\nstderr:\n%s", status, c.WantStatus, stdout.String(), stderr.String())
			}
			for _, want := range c.WantStdout {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("stdout missing %q\nstdout:\n%s", want, stdout.String())
				}
			}
			for _, want := range c.WantStderr {
				if !strings.Contains(stderr.String(), want) {
					t.Fatalf("stderr missing %q\nstderr:\n%s", want, stderr.String())
				}
			}
		})
	}
}
