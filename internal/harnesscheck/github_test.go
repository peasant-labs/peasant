package harnesscheck

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type githubTestRequest struct {
	Method string
	Path   string
	Query  string
	Body   string
	Token  string
}

type ghTestLabel struct {
	Name string `json:"name"`
}

type ghTestIssue struct {
	Number      int           `json:"number"`
	Labels      []ghTestLabel `json:"labels"`
	PullRequest *struct{}     `json:"pull_request,omitempty"`
}

type ghTestPull struct {
	Number int `json:"number"`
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

type ghTestRef struct {
	Object struct {
		SHA string `json:"sha"`
	} `json:"object"`
}

type ghTestTree struct {
	SHA string `json:"sha"`
}

type ghTestCommit struct {
	SHA string `json:"sha"`
}

type ghTestCommitTree struct {
	Tree struct {
		SHA string `json:"sha"`
	} `json:"tree"`
}

type ghTestBlob struct {
	SHA string `json:"sha"`
}

type ghTestCreatedIssue struct {
	Number int `json:"number"`
}

type ghTestRefCreate struct {
	Ref string `json:"ref"`
}

type ghTestCounter struct {
	Count int `json:"count"`
}

const (
	gwClosedState  = "closed"
	queryStateOpen = "open"
)

type githubTestServer struct {
	mu            sync.Mutex
	requests      []githubTestRequest
	server        *httptest.Server
	branchExists  bool
	content       []byte
	defaultBranch string
}

func newGitHubTestServer(t *testing.T, content []byte) *githubTestServer {
	t.Helper()
	fake := &githubTestServer{content: content, defaultBranch: "develop"}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.handle))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *githubTestServer) record(r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, githubTestRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(raw), Token: r.Header.Get("Authorization")})
	f.mu.Unlock()
}

func (f *githubTestServer) handle(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	writeJSON := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r":
		writeJSON(map[string]string{"default_branch": f.defaultBranch})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues":
		writeJSON([]ghTestIssue{
			{Number: 3, Labels: []ghTestLabel{{Name: LabelDrift}, {Name: HarnessLabel(harnessClaudeCode)}}, PullRequest: &struct{}{}},
			{Number: 4, Labels: []ghTestLabel{{Name: HarnessLabel(harnessClaudeCode)}}},
			{Number: 5, Labels: []ghTestLabel{{Name: LabelDrift}}},
			{Number: 6, Labels: []ghTestLabel{{Name: LabelDefect}, {Name: HarnessLabel(harnessClaudeCode)}}},
			{Number: 7, Labels: []ghTestLabel{{Name: LabelDrift}, {Name: HarnessLabel(harnessClaudeCode)}}},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues":
		w.WriteHeader(http.StatusCreated)
		writeJSON(ghTestCreatedIssue{Number: 12})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		w.WriteHeader(http.StatusCreated)
		writeJSON(ghTestCounter{Count: 1})
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/"):
		writeJSON(ghTestCreatedIssue{Number: 12})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls":
		var wrongBranch, otherRepo, pull ghTestPull
		wrongBranch.Number = 34
		wrongBranch.Head.Ref = BumpBranch(harnessCodex)
		wrongBranch.Head.Repo.FullName = "o/r"
		wrongBranch.Base.Ref = "develop"
		otherRepo.Number = 35
		otherRepo.Head.Ref = BumpBranch(harnessClaudeCode)
		otherRepo.Head.Repo.FullName = "other/repo"
		otherRepo.Base.Ref = "develop"
		var otherBase ghTestPull
		otherBase.Number = 36
		otherBase.Head.Ref = BumpBranch(harnessClaudeCode)
		otherBase.Head.Repo.FullName = "o/r"
		otherBase.Base.Ref = "feature"
		pull.Number = 33
		pull.Head.Ref = BumpBranch(harnessClaudeCode)
		pull.Head.Repo.FullName = "o/r"
		pull.Base.Ref = "develop"
		writeJSON([]ghTestPull{wrongBranch, otherRepo, otherBase, pull})
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls":
		w.WriteHeader(http.StatusCreated)
		writeJSON(ghTestCreatedIssue{Number: 33})
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/o/r/pulls/"):
		writeJSON(ghTestCreatedIssue{Number: 33})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/contents/"):
		if strings.HasSuffix(r.URL.Path, "/bad-encoding") {
			writeJSON(map[string]string{"encoding": "utf-8", "content": "text"})
			return
		}
		writeJSON(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(f.content)})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/git/ref/heads/develop":
		var ref ghTestRef
		ref.Object.SHA = "basecommit"
		writeJSON(ref)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/git/commits/basecommit":
		var commit ghTestCommitTree
		commit.Tree.SHA = "basetree"
		writeJSON(commit)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/blobs":
		w.WriteHeader(http.StatusCreated)
		writeJSON(ghTestBlob{SHA: "blob1"})
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/trees":
		w.WriteHeader(http.StatusCreated)
		writeJSON(ghTestTree{SHA: "tree1"})
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/commits":
		w.WriteHeader(http.StatusCreated)
		writeJSON(ghTestCommit{SHA: "commit1"})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/git/refs/heads/harness-drift/claude-code":
		if !f.branchExists {
			http.NotFound(w, r)
			return
		}
		var ref ghTestRef
		ref.Object.SHA = "oldbranch"
		writeJSON(ref)
	case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/git/refs/heads/harness-drift/claude-code":
		var ref ghTestRef
		ref.Object.SHA = "commit1"
		writeJSON(ref)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/refs":
		w.WriteHeader(http.StatusCreated)
		writeJSON(ghTestRefCreate{Ref: "refs/heads/harness-drift/claude-code"})
	default:
		http.NotFound(w, r)
	}
}

func newGitHubTestClient(server *githubTestServer) *GitHubClient {
	client := NewGitHubClient("o/r", "test-token")
	client.BaseURL = server.server.URL
	client.HTTP = server.server.Client()
	return client
}

func (f *githubTestServer) find(method, path string) *githubTestRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.requests {
		if f.requests[i].Method == method && f.requests[i].Path == path {
			return &f.requests[i]
		}
	}
	return nil
}

func decodeGithubBody[T any](t *testing.T, raw string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatalf("decode request body %q: %v", raw, err)
	}
	return value
}

func TestGitHubClientIssueBoundary(t *testing.T) {
	t.Parallel()
	server := newGitHubTestServer(t, []byte("registry"))
	client := newGitHubTestClient(server)
	ctx := context.Background()
	number, found, err := client.FindOpenIssue(ctx, harnessClaudeCode, ClassDrift)
	if err != nil {
		t.Fatal(err)
	}
	if !found || number != 7 {
		t.Fatalf("FindOpenIssue = %d, %v; want 7, true", number, found)
	}
	findRequest := server.find(http.MethodGet, "/repos/o/r/issues")
	if findRequest == nil || findRequest.Token != "Bearer test-token" {
		t.Fatalf("find issue request = %+v", findRequest)
	}
	issueQuery, err := url.ParseQuery(findRequest.Query)
	if err != nil {
		t.Fatal(err)
	}
	if issueQuery.Get("state") != queryStateOpen || issueQuery.Get("per_page") != "100" || issueQuery.Get("labels") != HarnessLabel(harnessClaudeCode) {
		t.Fatalf("find issue query = %v, want state=open per_page=100 labels=%s", issueQuery, HarnessLabel(harnessClaudeCode))
	}
	created, err := client.CreateIssue(ctx, "title", "issue body text", IssueLabels(harnessCodex, ClassDefect))
	if err != nil || created != 12 {
		t.Fatalf("CreateIssue = %d, %v", created, err)
	}
	create := server.find(http.MethodPost, "/repos/o/r/issues")
	if create == nil || create.Token != "Bearer test-token" {
		t.Fatalf("create issue request = %+v", create)
	}
	if strings.Contains(create.Body, "assignee") {
		t.Fatalf("issue payload carries an assignee: %s", create.Body)
	}
	issueBody := decodeGithubBody[githubIssueRequest](t, create.Body)
	if issueBody.Title != "title" || issueBody.Body != "issue body text" || len(issueBody.Labels) != 2 || issueBody.Labels[0] != LabelDefect || issueBody.Labels[1] != HarnessLabel(harnessCodex) {
		t.Fatalf("issue payload = %+v", issueBody)
	}
	if err := client.CommentIssue(ctx, 12, "comment body"); err != nil {
		t.Fatal(err)
	}
	comment := server.find(http.MethodPost, "/repos/o/r/issues/12/comments")
	if comment == nil || decodeGithubBody[githubCommentRequest](t, comment.Body).Body != "comment body" {
		t.Fatalf("comment request = %+v", comment)
	}
	if err := client.CloseIssue(ctx, 12); err != nil {
		t.Fatal(err)
	}
	closeReq := server.find(http.MethodPatch, "/repos/o/r/issues/12")
	if closeReq == nil || decodeGithubBody[githubStateRequest](t, closeReq.Body).State != gwClosedState {
		t.Fatalf("close request = %+v", closeReq)
	}
	assertGitHubRequestsClean(t, server)
}
func TestGitHubClientBumpBranchAndPrBoundary(t *testing.T) {
	t.Parallel()
	server := newGitHubTestServer(t, []byte("original registry"))
	client := newGitHubTestClient(server)
	ctx := context.Background()
	content, err := client.ReadDefaultBranchFile(ctx, "internal/harnesscheck/registry.yaml")
	if err != nil || string(content) != "original registry" {
		t.Fatalf("ReadDefaultBranchFile = %q, %v", content, err)
	}
	contentsRequest := server.find(http.MethodGet, "/repos/o/r/contents/internal/harnesscheck/registry.yaml")
	if contentsRequest == nil {
		t.Fatal("no contents request recorded")
	}
	contentsQuery, err := url.ParseQuery(contentsRequest.Query)
	if err != nil || contentsQuery.Get("ref") != "develop" {
		t.Fatalf("contents query = %v", contentsQuery)
	}
	pr, found, err := client.FindOpenBumpPR(ctx, harnessClaudeCode)
	if err != nil || !found || pr != 33 {
		t.Fatalf("FindOpenBumpPR = %d, %v, %v", pr, found, err)
	}
	pullsRequest := server.find(http.MethodGet, "/repos/o/r/pulls")
	if pullsRequest == nil {
		t.Fatal("no pulls list request recorded")
	}
	pullsQuery, err := url.ParseQuery(pullsRequest.Query)
	if err != nil {
		t.Fatal(err)
	}
	if pullsQuery.Get("state") != queryStateOpen || pullsQuery.Get("per_page") != "100" {
		t.Fatalf("pulls query = %v", pullsQuery)
	}
	if _, err := client.WriteBumpBranch(ctx, harnessClaudeCode, map[string][]byte{"internal/harnesscheck/registry.yaml": []byte("new registry")}, "harness: validate"); err != nil {
		t.Fatal(err)
	}
	blob := server.find(http.MethodPost, "/repos/o/r/git/blobs")
	if blob == nil {
		t.Fatal("no blob request recorded")
	}
	blobBody := decodeGithubBody[githubBlobRequest](t, blob.Body)
	decoded, err := base64.StdEncoding.DecodeString(blobBody.Content)
	if err != nil || blobBody.Encoding != "base64" || string(decoded) != "new registry" {
		t.Fatalf("blob content = %q encoding=%q err=%v", decoded, blobBody.Encoding, err)
	}
	tree := server.find(http.MethodPost, "/repos/o/r/git/trees")
	if tree == nil {
		t.Fatal("no tree request recorded")
	}
	treeBody := decodeGithubBody[githubTreeRequest](t, tree.Body)
	if treeBody.BaseTree != "basetree" || len(treeBody.Tree) != 1 || treeBody.Tree[0].Path != "internal/harnesscheck/registry.yaml" || treeBody.Tree[0].Mode != "100644" || treeBody.Tree[0].Type != "blob" || treeBody.Tree[0].SHA != "blob1" {
		t.Fatalf("tree request = %+v", treeBody)
	}
	commit := server.find(http.MethodPost, "/repos/o/r/git/commits")
	if commit == nil {
		t.Fatal("no commit request recorded")
	}
	commitBody := decodeGithubBody[githubCommitRequest](t, commit.Body)
	if commitBody.Tree != "tree1" || commitBody.Message != "harness: validate" || len(commitBody.Parents) != 1 || commitBody.Parents[0] != "basecommit" {
		t.Fatalf("commit request = %+v", commitBody)
	}
	ref := server.find(http.MethodPost, "/repos/o/r/git/refs")
	if ref == nil {
		t.Fatal("no ref create request recorded")
	}
	refBody := decodeGithubBody[githubRefCreate](t, ref.Body)
	if refBody.Ref != "refs/heads/harness-drift/claude-code" || refBody.SHA != "commit1" {
		t.Fatalf("ref create = %+v", refBody)
	}
	server.branchExists = true
	if _, err := client.WriteBumpBranch(ctx, harnessClaudeCode, map[string][]byte{"internal/harnesscheck/registry.yaml": []byte("second registry")}, "harness: validate second"); err != nil {
		t.Fatal(err)
	}
	patch := server.find(http.MethodPatch, "/repos/o/r/git/refs/heads/harness-drift/claude-code")
	if patch == nil {
		t.Fatal("no branch update request recorded")
	}
	patchBody := decodeGithubBody[githubRefUpdate](t, patch.Body)
	if patchBody.SHA != "commit1" || !patchBody.Force {
		t.Fatalf("branch update = %+v", patchBody)
	}
	if _, err := client.CreateBumpPR(ctx, BumpBranch(harnessClaudeCode), "harness: validate claude-code 2.2.0", "body text"); err != nil {
		t.Fatal(err)
	}
	prCreate := server.find(http.MethodPost, "/repos/o/r/pulls")
	if prCreate == nil {
		t.Fatal("no PR create request recorded")
	}
	prCreateBody := decodeGithubBody[githubPRCreateRequest](t, prCreate.Body)
	if prCreateBody.Title != "harness: validate claude-code 2.2.0" || prCreateBody.Head != "harness-drift/claude-code" || prCreateBody.Base != "develop" || prCreateBody.Body != "body text" {
		t.Fatalf("PR create payload = %+v", prCreateBody)
	}
	if err := client.UpdateBumpPR(ctx, 33, "new title", "new body"); err != nil {
		t.Fatal(err)
	}
	prUpdate := server.find(http.MethodPatch, "/repos/o/r/pulls/33")
	if prUpdate == nil {
		t.Fatal("no PR update request recorded")
	}
	prUpdateBody := decodeGithubBody[githubPRUpdateRequest](t, prUpdate.Body)
	if prUpdateBody.Title != "new title" || prUpdateBody.Body != "new body" {
		t.Fatalf("PR update payload = %+v", prUpdateBody)
	}
	if err := client.CommentBumpPR(ctx, 33, "new verdict"); err != nil {
		t.Fatal(err)
	}
	prComment := server.find(http.MethodPost, "/repos/o/r/issues/33/comments")
	if prComment == nil || decodeGithubBody[githubCommentRequest](t, prComment.Body).Body != "new verdict" {
		t.Fatalf("PR comment payload = %+v", prComment)
	}
	assertGitHubRequestsClean(t, server)
}

func TestGitHubClientStatusErrors(t *testing.T) {
	t.Parallel()
	server := newGitHubTestServer(t, []byte("registry"))
	client := newGitHubTestClient(server)
	if _, err := client.ReadDefaultBranchFile(context.Background(), "bad-encoding"); err == nil || !strings.Contains(err.Error(), "base64") {
		t.Fatalf("bad encoding error = %v", err)
	}
	client.BaseURL = server.server.URL + "/missing"
	if _, err := client.ReadDefaultBranchFile(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("404 error = %v", err)
	}
	assertGitHubRequestsClean(t, server)
}

func assertGitHubRequestsClean(t *testing.T, server *githubTestServer) {
	t.Helper()
	server.mu.Lock()
	defer server.mu.Unlock()
	for _, request := range server.requests {
		method := strings.ToUpper(request.Method)
		lowered := strings.ToLower(request.Method + " " + request.Path)
		if strings.Contains(lowered, "merge") || strings.Contains(request.Body, "APPROVE") || strings.Contains(request.Body, "\"approve\"") {
			t.Fatalf("GitHub client called a merge or approval endpoint: %s %s", request.Method, request.Path)
		}
		if method != http.MethodGet && strings.Contains(request.Path, "/reviews") {
			t.Fatalf("GitHub client submitted a review: %s %s", request.Method, request.Path)
		}
		if method != http.MethodGet && strings.Contains(request.Path, "/contents/") {
			t.Fatalf("GitHub client wrote repository contents: %s %s", request.Method, request.Path)
		}
		if method != http.MethodGet && strings.Contains(request.Path, "/git/refs") && (strings.Contains(request.Path, "heads/develop") || strings.Contains(request.Body, "refs/heads/develop")) {
			t.Fatalf("GitHub client wrote the default branch: %s %s", request.Method, request.Path)
		}
	}
}

func TestReporterBoundaryExcludesMergeAndDefaultBranchWrite(t *testing.T) {
	t.Parallel()
	reportType := reflect.TypeOf((*ReportClient)(nil)).Elem()
	clientType := reflect.TypeOf(&GitHubClient{})
	for _, typ := range []reflect.Type{reportType, clientType} {
		for i := 0; i < typ.NumMethod(); i++ {
			name := strings.ToLower(typ.Method(i).Name)
			for _, forbidden := range []string{"merge", "approve", "push"} {
				if strings.Contains(name, forbidden) {
					t.Fatalf("%s exposes forbidden method %s", typ, typ.Method(i).Name)
				}
			}
		}
	}
}
