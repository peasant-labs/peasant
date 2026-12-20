package harnesscheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ResolvedRelease is the newest release a resolver found for one harness.
type ResolvedRelease struct {
	Version         string
	ResolvedFrom    string
	ResolvedAt      time.Time
	UpstreamSignal  UpstreamSignal
	UpstreamURL     string
	UpstreamSummary string
}

// ReleaseResolver resolves the newest release for one declared source. It is
// the seam tests replace with a fake; production uses HTTPResolver.
type ReleaseResolver interface {
	Resolve(ctx context.Context, source ReleaseSource) (ResolvedRelease, error)
}

// HTTPResolver resolves the newest release from npm and GitHub. It performs no
// retries; an error is returned to the watcher, which records it and produces
// no item.
type HTTPResolver struct {
	Client        *http.Client
	Now           func() time.Time
	NPMBase       string
	GitHubAPIBase string
	GitHubRawBase string
}

// NewHTTPResolver returns the production resolver.
func NewHTTPResolver() *HTTPResolver {
	return &HTTPResolver{
		Client:        &http.Client{Timeout: 30 * time.Second},
		Now:           func() time.Time { return time.Now().UTC() },
		NPMBase:       "https://registry.npmjs.org",
		GitHubAPIBase: "https://api.github.com",
	}
}

// Resolve implements ReleaseResolver.
func (r *HTTPResolver) Resolve(ctx context.Context, source ReleaseSource) (ResolvedRelease, error) {
	now := time.Now().UTC()
	if r.Now != nil {
		now = r.Now().UTC()
	}
	switch source.Kind {
	case ReleaseSourceNPM:
		return r.resolveNPM(ctx, source, now)
	case ReleaseSourceGitHubRelease:
		return r.resolveGitHubRelease(ctx, source, now)
	default:
		return ResolvedRelease{}, fmt.Errorf("release resolver: unsupported source kind %q", source.Kind)
	}
}

func (r *HTTPResolver) resolveNPM(ctx context.Context, source ReleaseSource, now time.Time) (ResolvedRelease, error) {
	endpoint := strings.TrimRight(r.NPMBase, "/") + "/" + url.PathEscape(source.Identifier) + "/latest"
	var payload struct {
		Version     string `json:"version"`
		Description string `json:"description"`
		Repository  struct {
			URL string `json:"url"`
		} `json:"repository"`
	}
	if err := r.getJSON(ctx, endpoint, &payload); err != nil {
		return ResolvedRelease{}, fmt.Errorf("npm %s: %w", source.Identifier, err)
	}
	if strings.TrimSpace(payload.Version) == "" {
		return ResolvedRelease{}, fmt.Errorf("npm %s: latest metadata names no version", source.Identifier)
	}
	version := strings.TrimSpace(payload.Version)
	if err := ValidateReleaseVersion(version); err != nil {
		return ResolvedRelease{}, fmt.Errorf("npm %s: %w", source.Identifier, err)
	}
	resolved := ResolvedRelease{
		Version:        version,
		ResolvedFrom:   string(source.Kind),
		ResolvedAt:     now,
		UpstreamSignal: source.UpstreamSignal,
		UpstreamURL:    "https://www.npmjs.com/package/" + source.Identifier + "/v/" + payload.Version,
	}
	if source.UpstreamSignal == UpstreamSignalChangelog {
		resolved.UpstreamSummary = fmt.Sprintf("upstream changelog tracking for %s %s at %s", source.Identifier, payload.Version, resolved.UpstreamURL)
	}
	return resolved, nil
}

func (r *HTTPResolver) resolveGitHubRelease(ctx context.Context, source ReleaseSource, now time.Time) (ResolvedRelease, error) {
	endpoint := strings.TrimRight(r.GitHubAPIBase, "/") + "/repos/" + source.Identifier + "/releases/latest"
	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
	}
	if err := r.getJSON(ctx, endpoint, &payload); err != nil {
		return ResolvedRelease{}, fmt.Errorf("github release %s: %w", source.Identifier, err)
	}
	version := normalizeReleaseTag(payload.TagName)
	if version == "" {
		return ResolvedRelease{}, fmt.Errorf("github release %s: latest release names no tag", source.Identifier)
	}
	if err := ValidateReleaseVersion(version); err != nil {
		return ResolvedRelease{}, fmt.Errorf("github release %s: %w", source.Identifier, err)
	}
	resolved := ResolvedRelease{
		Version:        version,
		ResolvedFrom:   string(source.Kind),
		ResolvedAt:     now,
		UpstreamSignal: source.UpstreamSignal,
		UpstreamURL:    payload.HTMLURL,
	}
	switch source.UpstreamSignal {
	case UpstreamSignalChangelog:
		resolved.UpstreamSummary = strings.TrimSpace(payload.Body)
	case UpstreamSignalSourceTags:
		resolved.UpstreamSummary = "release tag " + payload.TagName
	}
	return resolved, nil
}

func (r *HTTPResolver) getJSON(ctx context.Context, endpoint string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "peasant-harness-test")
	client := r.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s: status %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// normalizeReleaseTag strips the tag prefix families release sources use so
// the registry compares the release version itself (Codex tags are rust-vX).
func normalizeReleaseTag(tag string) string {
	trimmed := strings.TrimSpace(tag)
	trimmed = strings.TrimPrefix(trimmed, "rust-v")
	trimmed = strings.TrimPrefix(trimmed, "v")
	return trimmed
}

// ChangedHarness is one harness stage one routed to a lane.
type ChangedHarness struct {
	Harness         string `json:"harness"`
	From            string `json:"from"`
	To              string `json:"to"`
	ResolvedFrom    string `json:"resolved_from"`
	ResolvedAt      string `json:"resolved_at"`
	UpstreamSignal  string `json:"upstream_signal"`
	UpstreamURL     string `json:"upstream_url,omitempty"`
	UpstreamSummary string `json:"upstream_summary,omitempty"`
	Forced          bool   `json:"forced,omitempty"`
}

// UnresolvedHarness records a release the watcher could not resolve. It
// produces no item and no lane.
type UnresolvedHarness struct {
	Harness string `json:"harness"`
	Error   string `json:"error"`
}

// WatchResult is the stage-one run record.
type WatchResult struct {
	RunID       string              `json:"run_id"`
	EvaluatedAt string              `json:"evaluated_at"`
	ForceAll    bool                `json:"force_all"`
	Changed     []ChangedHarness    `json:"changed"`
	Unchanged   []string            `json:"unchanged"`
	Unresolved  []UnresolvedHarness `json:"unresolved"`
}

// Watch resolves every registry-supported harness's newest release and routes
// a version difference to a lane. A version difference never sets an outcome.
func Watch(ctx context.Context, registry Registry, resolver ReleaseResolver, now time.Time, forceAll bool) WatchResult {
	result := WatchResult{
		RunID:       newRunID(now),
		EvaluatedAt: now.UTC().Format(time.RFC3339),
		ForceAll:    forceAll,
		Changed:     []ChangedHarness{},
		Unchanged:   []string{},
		Unresolved:  []UnresolvedHarness{},
	}
	for _, harness := range registry.SupportedHarnesses() {
		record, ok := registry.Record(harness)
		if !ok {
			continue
		}
		resolved, err := resolver.Resolve(ctx, record.ReleaseSource)
		if err != nil {
			result.Unresolved = append(result.Unresolved, UnresolvedHarness{Harness: harness, Error: err.Error()})
			continue
		}
		if resolved.Version == record.ValidatedThrough && !forceAll {
			result.Unchanged = append(result.Unchanged, harness)
			continue
		}
		result.Changed = append(result.Changed, ChangedHarness{
			Harness:         harness,
			From:            record.ValidatedThrough,
			To:              resolved.Version,
			ResolvedFrom:    resolved.ResolvedFrom,
			ResolvedAt:      resolved.ResolvedAt.UTC().Format(time.RFC3339),
			UpstreamSignal:  string(resolved.UpstreamSignal),
			UpstreamURL:     resolved.UpstreamURL,
			UpstreamSummary: resolved.UpstreamSummary,
			Forced:          forceAll && resolved.Version == record.ValidatedThrough,
		})
	}
	return result
}

func newRunID(now time.Time) string {
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Sprintf("run-%d", now.UTC().UnixNano())
	}
	return fmt.Sprintf("run-%d-%s", now.UTC().UnixNano(), hex.EncodeToString(suffix))
}
