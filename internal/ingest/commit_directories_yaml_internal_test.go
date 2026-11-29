package ingest

import (
	"context"
	_ "embed"
	"slices"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/commit_directories.yaml
var commitDirectoriesYAML []byte

type commitDirectoriesFixtures struct {
	RequiredNames []string                    `yaml:"required_names"`
	CommandCases  []commitDirCommandCase      `yaml:"command_cases"`
	ResolveCases  []commitDirResolveCase      `yaml:"resolve_cases"`
	DetectCases   []commitDirDetectCase       `yaml:"detect_cases"`
}

type commitDirCommandCase struct {
	Name string   `yaml:"name"`
	Line string   `yaml:"line"`
	Want []string `yaml:"want"`
}

type commitDirResolveCase struct {
	Name             string   `yaml:"name"`
	Line             string   `yaml:"line"`
	SessionDirectory string   `yaml:"session_directory"`
	Home             string   `yaml:"home"`
	Want             []string `yaml:"want"`
}

type commitDirDetectCommit struct {
	Hash       string `yaml:"hash"`
	Message    string `yaml:"message"`
	Repository string `yaml:"repository"`
}

type commitDirDetectCase struct {
	Name             string                  `yaml:"name"`
	Line             string                  `yaml:"line"`
	SessionDirectory string                  `yaml:"session_directory"`
	SessionRemote    *string                 `yaml:"session_remote"`
	MainCommits      []commitDirDetectCommit `yaml:"main_commits"`
	DirCommits       []commitDirDetectCommit `yaml:"dir_commits"`
	WantCommits      []commitDirDetectCommit `yaml:"want_commits"`
}

type stubDirGitResolver struct {
	GitResolver
}

func (stubDirGitResolver) UserEmail(context.Context) (string, error) { return "test@example.com", nil }
func (stubDirGitResolver) RemoteURL(_ context.Context, dir string) (string, error) {
	if dir == "/srv/repo" {
		return "git.example.com/org/repo", nil
	}
	return "", nil
}
func (stubDirGitResolver) WalkUpRemoteURL(_ context.Context, dir string) (string, string, error) {
	if dir == "/srv/parent/child" {
		return "https://git.example.com/org/parent.git", "/srv/parent", nil
	}
	return "", "", nil
}

type stubDirGitAnalyzer struct {
	GitDiffAnalyzer
	commitsByDir map[string][]CommitInfo
}

func (a stubDirGitAnalyzer) GetSessionCommitsWithMetadata(_ context.Context, repoPath string, _, _ time.Time) ([]CommitInfo, error) {
	return slices.Clone(a.commitsByDir[repoPath]), nil
}

type stubDirTranscriptReader struct {
	data []byte
}

func (r stubDirTranscriptReader) ReadTranscript(context.Context, string) ([]byte, error) {
	return r.data, nil
}

func TestCommitDirectoriesYAML(t *testing.T) {
	var fixtures commitDirectoriesFixtures
	if err := yaml.Unmarshal(commitDirectoriesYAML, &fixtures); err != nil {
		t.Fatalf("decode commit_directories.yaml: %v", err)
	}
	present := make(map[string]bool)
	for _, c := range fixtures.CommandCases {
		present[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			got := commitCommandDirectories([]byte(c.Line))
			if !slices.Equal(got, c.Want) {
				t.Errorf("commitCommandDirectories = %q, want %q", got, c.Want)
			}
		})
	}
	for _, c := range fixtures.ResolveCases {
		present[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			if c.Home != "" {
				t.Setenv("HOME", c.Home)
			}
			got := resolveCommitDirectories([]byte(c.Line), c.SessionDirectory)
			if !slices.Equal(got, c.Want) {
				t.Errorf("resolveCommitDirectories = %q, want %q", got, c.Want)
			}
		})
	}
	for _, c := range fixtures.DetectCases {
		present[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			mainCommits := make([]CommitInfo, 0, len(c.MainCommits))
			for _, mc := range c.MainCommits {
				mainCommits = append(mainCommits, CommitInfo{Hash: mc.Hash, Message: mc.Message, AuthorEmail: "test@example.com", Repository: mc.Repository})
			}
			dirCommits := make([]CommitInfo, 0, len(c.DirCommits))
			for _, dc := range c.DirCommits {
				dirCommits = append(dirCommits, CommitInfo{Hash: dc.Hash, Message: dc.Message, AuthorEmail: "test@example.com", Repository: dc.Repository})
			}
			analyzer := stubDirGitAnalyzer{
				commitsByDir: map[string][]CommitInfo{
					c.SessionDirectory:  mainCommits,
					"/srv/repo":         dirCommits,
					"/srv/parent/child": dirCommits,
				},
			}
			detector := newCommitDetectorWithReader(analyzer, "test@example.com", stubDirTranscriptReader{data: []byte(c.Line)})
			now := time.Now()
			sessionRemote := "git.example.com/org/other"
			if c.SessionRemote != nil {
				sessionRemote = *c.SessionRemote
			}
			got, _, _ := detectCommitsAcrossRepositories(context.Background(), detector, stubDirGitResolver{}, c.SessionDirectory, sessionRemote, c.SessionDirectory, now.Add(-time.Hour), now, "/synthetic/transcript.jsonl")
			if len(got) != len(c.WantCommits) {
				t.Fatalf("detectCommitsAcrossRepositories = %+v, want %+v", got, c.WantCommits)
			}
			for i, wc := range c.WantCommits {
				if got[i].Hash != wc.Hash || got[i].Repository != wc.Repository {
					t.Errorf("commit[%d] = (%s, %q), want (%s, %q)", i, got[i].Hash, got[i].Repository, wc.Hash, wc.Repository)
				}
			}
		})
	}
	for _, req := range fixtures.RequiredNames {
		if !present[req] {
			t.Fatalf("commit_directories.yaml missing required case %q", req)
		}
	}
}
