package harnesscheck

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// GitHubClient is the real ReportClient backed by the GitHub REST API. It
// carries only the endpoints the reporter needs: issue create/comment/close,
// branch and commit creation, and pull request create/update/comment. It holds
// no merge or approval method.
type GitHubClient struct {
	BaseURL string
	Token   string
	Repo    string
	HTTP    *http.Client

	mu            sync.Mutex
	defaultBranch string
}

// NewGitHubClient builds a client for one repository.
func NewGitHubClient(repo, token string) *GitHubClient {
	return &GitHubClient{
		BaseURL: "https://api.github.com",
		Token:   token,
		Repo:    repo,
		HTTP:    &http.Client{Timeout: 60 * time.Second},
	}
}

type githubIssue struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	PullRequest *struct{} `json:"pull_request,omitempty"`
}

type githubIssueRequest struct {
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Labels []string `json:"labels,omitempty"`
}

type githubCommentRequest struct {
	Body string `json:"body"`
}

type githubStateRequest struct {
	State string `json:"state"`
}

type githubBlobRequest struct {
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

type githubTreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

type githubTreeRequest struct {
	BaseTree string            `json:"base_tree"`
	Tree     []githubTreeEntry `json:"tree"`
}

type githubCommitRequest struct {
	Message string   `json:"message"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
}

type githubRefUpdate struct {
	SHA   string `json:"sha"`
	Force bool   `json:"force,omitempty"`
}

type githubRefCreate struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type githubPRCreateRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
}

type githubPRUpdateRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type githubPull struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Head   struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// FindOpenIssue finds the one open issue for a harness and class by label.
func (c *GitHubClient) FindOpenIssue(ctx context.Context, harness string, class IssueClass) (int, bool, error) {
	classLabel := LabelDefect
	if class == ClassDrift {
		classLabel = LabelDrift
	}
	query := url.Values{}
	query.Set("state", "open")
	query.Set("labels", HarnessLabel(harness))
	query.Set("per_page", "100")
	var issues []githubIssue
	if err := c.do(ctx, http.MethodGet, "/repos/"+c.Repo+"/issues?"+query.Encode(), nil, &issues); err != nil {
		return 0, false, err
	}
	for _, issue := range issues {
		if issue.PullRequest != nil {
			continue
		}
		hasClass := false
		hasHarness := false
		for _, label := range issue.Labels {
			switch label.Name {
			case classLabel:
				hasClass = true
			case HarnessLabel(harness):
				hasHarness = true
			}
		}
		if hasClass && hasHarness {
			return issue.Number, true, nil
		}
	}
	return 0, false, nil
}

// CreateIssue files one unassigned issue.
func (c *GitHubClient) CreateIssue(ctx context.Context, title, body string, labels []string) (int, error) {
	payload := githubIssueRequest{Title: title, Body: body, Labels: labels}
	var created githubIssue
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.Repo+"/issues", payload, &created); err != nil {
		return 0, err
	}
	if created.Number == 0 {
		return 0, fmt.Errorf("github: issue creation returned no number")
	}
	return created.Number, nil
}

// CommentIssue adds one comment to an issue.
func (c *GitHubClient) CommentIssue(ctx context.Context, number int, body string) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", c.Repo, number), githubCommentRequest{Body: body}, nil)
}

// CloseIssue closes an issue.
func (c *GitHubClient) CloseIssue(ctx context.Context, number int) error {
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/issues/%d", c.Repo, number), githubStateRequest{State: "closed"}, nil)
}

// defaultRef returns and caches the repository default branch.
func (c *GitHubClient) defaultRef(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.defaultBranch != "" {
		branch := c.defaultBranch
		c.mu.Unlock()
		return branch, nil
	}
	c.mu.Unlock()
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+c.Repo, nil, &repo); err != nil {
		return "", err
	}
	if repo.DefaultBranch == "" {
		return "", fmt.Errorf("github: repository %s reports no default branch", c.Repo)
	}
	c.mu.Lock()
	c.defaultBranch = repo.DefaultBranch
	c.mu.Unlock()
	return repo.DefaultBranch, nil
}

// FindOpenBumpPR finds the one open bump pull request for a harness branch.
func (c *GitHubClient) FindOpenBumpPR(ctx context.Context, harness string) (int, bool, error) {
	baseRef, err := c.defaultRef(ctx)
	if err != nil {
		return 0, false, err
	}
	query := url.Values{}
	query.Set("state", "open")
	query.Set("per_page", "100")
	var pulls []githubPull
	if err := c.do(ctx, http.MethodGet, "/repos/"+c.Repo+"/pulls?"+query.Encode(), nil, &pulls); err != nil {
		return 0, false, err
	}
	branch := BumpBranch(harness)
	for _, pull := range pulls {
		if pull.Head.Ref == branch && pull.Base.Ref == baseRef && (pull.Head.Repo.FullName == "" || pull.Head.Repo.FullName == c.Repo) {
			return pull.Number, true, nil
		}
	}
	return 0, false, nil
}

// ReadDefaultBranchFile reads one committed file from the default branch.
func (c *GitHubClient) ReadDefaultBranchFile(ctx context.Context, path string) ([]byte, error) {
	branch, err := c.defaultRef(ctx)
	if err != nil {
		return nil, err
	}
	var content struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	endpoint := fmt.Sprintf("/repos/%s/contents/%s?ref=%s", c.Repo, path, url.QueryEscape(branch))
	if err := c.do(ctx, http.MethodGet, endpoint, nil, &content); err != nil {
		return nil, err
	}
	if content.Encoding != "base64" {
		return nil, fmt.Errorf("github: contents response encoding %q is not base64", content.Encoding)
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(content.Content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("github: decode file %s: %w", path, err)
	}
	return data, nil
}

// WriteBumpBranch writes the given files as one commit on the harness's bump
// branch, based on the current default branch head, force-updating any existing
// branch of that name.
func (c *GitHubClient) WriteBumpBranch(ctx context.Context, harness string, files map[string][]byte, message string) (string, error) {
	branch, err := c.defaultRef(ctx)
	if err != nil {
		return "", err
	}
	var baseRef struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/git/ref/heads/%s", c.Repo, branch), nil, &baseRef); err != nil {
		return "", err
	}
	if baseRef.Object.SHA == "" {
		return "", fmt.Errorf("github: default branch %s has no head commit", branch)
	}
	var baseCommit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/git/commits/%s", c.Repo, baseRef.Object.SHA), nil, &baseCommit); err != nil {
		return "", err
	}
	var entries []githubTreeEntry
	for path, data := range files {
		var blob struct {
			SHA string `json:"sha"`
		}
		if err := c.do(ctx, http.MethodPost, "/repos/"+c.Repo+"/git/blobs", githubBlobRequest{
			Content:  base64.StdEncoding.EncodeToString(data),
			Encoding: "base64",
		}, &blob); err != nil {
			return "", err
		}
		entries = append(entries, githubTreeEntry{Path: path, Mode: "100644", Type: "blob", SHA: blob.SHA})
	}
	var tree struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.Repo+"/git/trees", githubTreeRequest{
		BaseTree: baseCommit.Tree.SHA,
		Tree:     entries,
	}, &tree); err != nil {
		return "", err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.Repo+"/git/commits", githubCommitRequest{
		Message: message,
		Tree:    tree.SHA,
		Parents: []string{baseRef.Object.SHA},
	}, &commit); err != nil {
		return "", err
	}
	bumpBranch := BumpBranch(harness)
	refPath := fmt.Sprintf("/repos/%s/git/refs/heads/%s", c.Repo, bumpBranch)
	var existing struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err = c.do(ctx, http.MethodGet, refPath, nil, &existing)
	if err == nil {
		if err := c.do(ctx, http.MethodPatch, refPath, githubRefUpdate{SHA: commit.SHA, Force: true}, nil); err != nil {
			return "", err
		}
		return commit.SHA, nil
	}
	var statusErr *githubStatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusNotFound {
		return "", err
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.Repo+"/git/refs", githubRefCreate{
		Ref: "refs/heads/" + bumpBranch,
		SHA: commit.SHA,
	}, nil); err != nil {
		return "", err
	}
	return commit.SHA, nil
}

// CreateBumpPR opens the one bump pull request for a harness branch.
func (c *GitHubClient) CreateBumpPR(ctx context.Context, branch, title, body string) (int, error) {
	base, err := c.defaultRef(ctx)
	if err != nil {
		return 0, err
	}
	var created struct {
		Number int `json:"number"`
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.Repo+"/pulls", githubPRCreateRequest{
		Title: title,
		Body:  body,
		Head:  branch,
		Base:  base,
	}, &created); err != nil {
		return 0, err
	}
	if created.Number == 0 {
		return 0, fmt.Errorf("github: pull request creation returned no number")
	}
	return created.Number, nil
}

// UpdateBumpPR rewrites the title and body of the open bump pull request.
func (c *GitHubClient) UpdateBumpPR(ctx context.Context, number int, title, body string) error {
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", c.Repo, number), githubPRUpdateRequest{
		Title: title,
		Body:  body,
	}, nil)
}

// CommentBumpPR comments one verdict on the open bump pull request.
func (c *GitHubClient) CommentBumpPR(ctx context.Context, number int, body string) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", c.Repo, number), githubCommentRequest{Body: body}, nil)
}

type githubStatusError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *githubStatusError) Error() string {
	return fmt.Sprintf("github: %s %s: status %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func (c *GitHubClient) do(ctx context.Context, method, path string, body any, target any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &githubStatusError{Method: method, Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
	}
	if target != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, target); err != nil {
			return fmt.Errorf("github: %s %s: decode response: %w", method, path, err)
		}
	}
	return nil
}
