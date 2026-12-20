package harnesscheck

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/testutil"
)

type fakeResolver struct {
	results map[string]fakeRelease
}

type fakeRelease struct {
	Version         string
	ResolvedFrom    string
	UpstreamSignal  string
	UpstreamSummary string
	Error           string
}

const watchCasesPath = "testdata/watch_cases.yaml"

func (r fakeResolver) Resolve(_ context.Context, source ReleaseSource) (ResolvedRelease, error) {
	row, ok := r.results[source.Identifier]
	if !ok {
		return ResolvedRelease{}, errors.New("no fake release for " + source.Identifier)
	}
	if row.Error != "" {
		return ResolvedRelease{}, errors.New(row.Error)
	}
	signal := UpstreamSignal(row.UpstreamSignal)
	if signal == "" {
		signal = UpstreamSignalNone
	}
	return ResolvedRelease{
		Version:         row.Version,
		ResolvedFrom:    row.ResolvedFrom,
		ResolvedAt:      time.Date(2026, 12, 20, 6, 23, 0, 0, time.UTC),
		UpstreamSignal:  signal,
		UpstreamSummary: row.UpstreamSummary,
	}, nil
}

func registryForWatch(t *testing.T, harnesses map[string]struct {
	ValidatedThrough string `yaml:"validated_through"`
}) Registry {
	t.Helper()
	registry := Registry{Version: RegistryFormatVersion, Harnesses: map[string]HarnessRecord{}}
	for harness, row := range harnesses {
		registry.Harnesses[harness] = HarnessRecord{
			MinimumSupported: "0.0.1",
			ValidatedThrough: row.ValidatedThrough,
			ReleaseSource:    ReleaseSource{Kind: ReleaseSourceNPM, Identifier: harness, UpstreamSignal: UpstreamSignalNone},
			Evidence: Evidence{
				Source:           EvidenceSourceSeed,
				VerdictAt:        "2026-11-09T04:12:00Z",
				CorpusDigest:     "sha256:seed",
				AdapterVersion:   1,
				IndexerVersion:   1,
				RedactionVersion: "3.2.1",
			},
		}
	}
	if err := registry.Validate(); err != nil {
		t.Fatal(err)
	}
	return registry
}

func TestWatchCases(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(watchCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	type harnessCase struct {
		ValidatedThrough string `yaml:"validated_through"`
		Resolved         string `yaml:"resolved"`
		ResolvedFrom     string `yaml:"resolved_from"`
		UpstreamSignal   string `yaml:"upstream_signal"`
		UpstreamSummary  string `yaml:"upstream_summary"`
		Error            string `yaml:"error"`
	}
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name      string                 `yaml:"name"`
			ForceAll  bool                   `yaml:"force_all"`
			Harnesses map[string]harnessCase `yaml:"harnesses"`
			Expect    struct {
				Changed []struct {
					Harness         string `yaml:"harness"`
					From            string `yaml:"from"`
					To              string `yaml:"to"`
					Forced          bool   `yaml:"forced"`
					UpstreamSummary string `yaml:"upstream_summary"`
				} `yaml:"changed"`
				Unchanged  []string `yaml:"unchanged"`
				Unresolved []struct {
					Harness       string `yaml:"harness"`
					ErrorContains string `yaml:"error_contains"`
				} `yaml:"unresolved"`
			} `yaml:"expect"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, row := range fixture.Cases {
		row := row
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			registryInput := map[string]struct {
				ValidatedThrough string `yaml:"validated_through"`
			}{}
			results := map[string]fakeRelease{}
			for harness, h := range row.Harnesses {
				registryInput[harness] = struct {
					ValidatedThrough string `yaml:"validated_through"`
				}{ValidatedThrough: h.ValidatedThrough}
				results[harness] = fakeRelease{
					Version:         h.Resolved,
					ResolvedFrom:    h.ResolvedFrom,
					UpstreamSignal:  h.UpstreamSignal,
					UpstreamSummary: h.UpstreamSummary,
					Error:           h.Error,
				}
			}
			registry := registryForWatch(t, registryInput)
			now := time.Date(2026, 12, 20, 6, 23, 0, 0, time.UTC)
			result := Watch(context.Background(), registry, fakeResolver{results: results}, now, row.ForceAll)
			if result.RunID == "" || result.EvaluatedAt != "2026-12-20T06:23:00Z" {
				t.Fatalf("watch record identity = %q %q", result.RunID, result.EvaluatedAt)
			}
			var changedNames []string
			for _, change := range result.Changed {
				changedNames = append(changedNames, change.Harness)
			}
			var wantChangedNames []string
			for _, change := range row.Expect.Changed {
				wantChangedNames = append(wantChangedNames, change.Harness)
			}
			if !reflect.DeepEqual(changedNames, wantChangedNames) {
				t.Fatalf("changed = %v, want %v", changedNames, wantChangedNames)
			}
			for i, change := range row.Expect.Changed {
				got := result.Changed[i]
				if got.From != change.From || got.To != change.To || got.Forced != change.Forced || got.UpstreamSummary != change.UpstreamSummary {
					t.Fatalf("changed[%d] = %+v, want %+v", i, got, change)
				}
			}
			if !reflect.DeepEqual(result.Unchanged, row.Expect.Unchanged) {
				t.Fatalf("unchanged = %v, want %v", result.Unchanged, row.Expect.Unchanged)
			}
			if len(result.Unresolved) != len(row.Expect.Unresolved) {
				t.Fatalf("unresolved = %+v, want %+v", result.Unresolved, row.Expect.Unresolved)
			}
			for i, expected := range row.Expect.Unresolved {
				got := result.Unresolved[i]
				if got.Harness != expected.Harness || !strings.Contains(got.Error, expected.ErrorContains) {
					t.Fatalf("unresolved[%d] = %+v, want %+v", i, got, expected)
				}
			}
		})
	}
}

func TestHTTPResolverParsesNPMAndGitHub(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "claude-code") && strings.HasSuffix(r.URL.Path, "/latest"):
			_, _ = w.Write([]byte(`{"version":"2.2.0","description":"cli"}`))
		case r.URL.Path == "/repos/openai/codex/releases/latest":
			_, _ = w.Write([]byte(`{"tag_name":"rust-v0.99.1","html_url":"https://example.test/release","body":"notes"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	resolver := &HTTPResolver{
		Client:        server.Client(),
		Now:           func() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC) },
		NPMBase:       server.URL,
		GitHubAPIBase: server.URL,
	}
	npm, err := resolver.Resolve(context.Background(), ReleaseSource{Kind: ReleaseSourceNPM, Identifier: "@anthropic-ai/claude-code", UpstreamSignal: UpstreamSignalChangelog})
	if err != nil {
		t.Fatal(err)
	}
	if npm.Version != "2.2.0" || npm.ResolvedFrom != string(ReleaseSourceNPM) || npm.UpstreamSignal != UpstreamSignalChangelog {
		t.Fatalf("npm resolved = %+v", npm)
	}
	gh, err := resolver.Resolve(context.Background(), ReleaseSource{Kind: ReleaseSourceGitHubRelease, Identifier: "openai/codex", UpstreamSignal: UpstreamSignalChangelog})
	if err != nil {
		t.Fatal(err)
	}
	if gh.Version != "0.99.1" || gh.UpstreamSummary != "notes" {
		t.Fatalf("github resolved = %+v", gh)
	}
	if _, err := resolver.Resolve(context.Background(), ReleaseSource{Kind: ReleaseSourceNPM, Identifier: "missing/pkg", UpstreamSignal: UpstreamSignalNone}); err == nil {
		t.Fatal("unresolved release returned no error")
	}
	unsafeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"rust-v0.99.0$(id)","html_url":"https://example.test/release"}`))
	}))
	defer unsafeServer.Close()
	unsafe := &HTTPResolver{Client: unsafeServer.Client(), GitHubAPIBase: unsafeServer.URL, Now: resolver.Now}
	if _, err := unsafe.Resolve(context.Background(), ReleaseSource{Kind: ReleaseSourceGitHubRelease, Identifier: "openai/codex", UpstreamSignal: UpstreamSignalNone}); err == nil || !strings.Contains(err.Error(), "contains characters outside") {
		t.Fatalf("unsafe release tag error = %v", err)
	}
}
