package api

import (
	_ "embed"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
)

//go:embed testdata/log_lines.yaml
var logLinesYAML []byte

// Each of these is one word, so no quoting or escaping in a log line can hide it.
const (
	logLineText  = "quietharbourplan"
	logLineToken = "tokenforthisrequest"
	logLineBody  = "onlyinthebody"
)

// TestLogLinesHoldNoContent covers what a failed request leaves in the server's
// log: a line that says what failed, at any level, without transcript text, a
// token or the request's body.
func TestLogLinesHoldNoContent(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string `yaml:"name"`
			Method string `yaml:"method"`
			Path   string `yaml:"path"`
			Body   string `yaml:"body"`
			Logged string `yaml:"logged"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(logLinesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(configPath, []byte("push: [\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			server := startUnassembledServer(t, logLineText, configPath)
			content := strings.NewReplacer("{text}", logLineText, "{body}", logLineBody)
			request, err := http.NewRequest(tc.Method, server.url(content.Replace(tc.Path)), strings.NewReader(content.Replace(tc.Body)))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set(defaults.HeaderContentType, defaults.ContentJSON.String())
			request.Header.Set("Authorization", "Bearer "+logLineToken)
			request.Header.Set("Cookie", "session="+logLineToken)
			logs := captureLog(t, slog.LevelDebug)

			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()

			if response.StatusCode != http.StatusInternalServerError {
				t.Fatalf("%s %s = %d, want 500", tc.Method, tc.Path, response.StatusCode)
			}
			if !strings.Contains(logs.String(), tc.Logged) {
				t.Errorf("the log does not say %q: %s", tc.Logged, logs)
			}
			for what, content := range map[string]string{
				"transcript text": logLineText, "a header's token": logLineToken, "the group's token": server.scope, "the request body": logLineBody,
			} {
				if strings.Contains(logs.String(), content) {
					t.Errorf("a log line holds %s: %s", what, logs)
				}
			}
		})
	}
}
