package ingest

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed testdata/commit_rollup.yaml
var commitRollupYAML []byte

type commitRollupFixtures struct {
	RequiredNames []string           `yaml:"required_names"`
	Cases         []commitRollupCase `yaml:"cases"`
}

type commitRollupCase struct {
	Name                     string                    `yaml:"name"`
	Sessions                 []commitRollupSessionSeed `yaml:"sessions"`
	Installed                []commitRollupInstalled   `yaml:"installed"`
	FailListCommits          []string                  `yaml:"fail_list_commits"`
	FailChildCommitSessions  bool                      `yaml:"fail_child_commit_sessions"`
	Expect                   []commitRollupExpect      `yaml:"expect"`
	ExpectWriteCalls         *int                      `yaml:"expect_write_calls"`
	ExpectDiagnostics        []string                  `yaml:"expect_diagnostics"`
}

type commitRollupSessionSeed struct {
	ID       string               `yaml:"id"`
	ParentID string               `yaml:"parent_id"`
	Remote   string               `yaml:"remote"`
	Commits  []commitRollupCommit `yaml:"commits"`
}

type commitRollupCommit struct {
	Hash       string `yaml:"hash"`
	Message    string `yaml:"message"`
	Repository string `yaml:"repository"`
}

type commitRollupInstalled struct {
	ID       string `yaml:"id"`
	ParentID string `yaml:"parent_id"`
}

type commitRollupExpect struct {
	ID      string               `yaml:"id"`
	Commits []commitRollupCommit `yaml:"commits"`
}

type rollupTestStore struct {
	SessionStore
	sessions                map[SessionID]commitRollupSessionSeed
	commits                 map[SessionID][]CommitInfo
	failListCommits         map[SessionID]bool
	failChildCommitSessions bool
	writeCalls              int
}

var _ SessionCommitFamilyStore = (*rollupTestStore)(nil)

func newRollupTestStore(seeds []commitRollupSessionSeed) *rollupTestStore {
	s := &rollupTestStore{
		sessions: make(map[SessionID]commitRollupSessionSeed, len(seeds)),
		commits:  make(map[SessionID][]CommitInfo, len(seeds)),
	}
	for _, seed := range seeds {
		id := SessionID(seed.ID)
		s.sessions[id] = seed
		list := make([]CommitInfo, 0, len(seed.Commits))
		for _, c := range seed.Commits {
			list = append(list, CommitInfo{
				Hash:       c.Hash,
				Message:    c.Message,
				Repository: c.Repository,
			})
		}
		s.commits[id] = list
	}
	return s
}

func (s *rollupTestStore) ReadStoredMetadata(_ context.Context, sid SessionID) ([]byte, error) {
	seed, ok := s.sessions[sid]
	if !ok {
		return nil, nil
	}
	var remote *string
	if seed.Remote != "" {
		r := seed.Remote
		remote = &r
	}
	var parent *SessionID
	if seed.ParentID != "" {
		p := SessionID(seed.ParentID)
		parent = &p
	}
	return json.Marshal(UnifiedMetadata{
		SessionID:  sid,
		ParentUUID: parent,
		Git:        GitContext{Remote: remote},
	})
}

func (s *rollupTestStore) ChildCommitSessions(_ context.Context, parentID SessionID) ([]ChildCommitSession, error) {
	if s.failChildCommitSessions && parentID == "parent-1" {
		return nil, errors.New("synthetic child list failure")
	}
	var children []ChildCommitSession
	for id, seed := range s.sessions {
		if SessionID(seed.ParentID) == parentID {
			children = append(children, ChildCommitSession{
				SessionID: id,
				Remote:    seed.Remote,
			})
		}
	}
	return children, nil
}

func (s *rollupTestStore) ListSessionCommits(_ context.Context, sid SessionID) ([]CommitInfo, error) {
	if s.failListCommits[sid] {
		return nil, errors.New("synthetic commit read failure")
	}
	return slices.Clone(s.commits[sid]), nil
}

func (s *rollupTestStore) WriteSessionCommitProjection(_ context.Context, sid SessionID, commits []CommitInfo, preserveExisting bool) error {
	s.writeCalls++
	if _, ok := s.sessions[sid]; !ok {
		return errors.New("FOREIGN KEY constraint failed")
	}
	if !preserveExisting {
		s.commits[sid] = slices.Clone(commits)
		return nil
	}
	existing := s.commits[sid]
	for _, c := range commits {
		if !slices.ContainsFunc(existing, func(e CommitInfo) bool { return e.Hash == c.Hash }) {
			existing = append(existing, c)
		}
	}
	s.commits[sid] = existing
	return nil
}

func TestRollUpChildSessionCommits(t *testing.T) {
	t.Parallel()
	var fixtures commitRollupFixtures
	if err := yaml.Unmarshal(commitRollupYAML, &fixtures); err != nil {
		t.Fatalf("decode commit_rollup.yaml: %v", err)
	}
	present := make(map[string]bool, len(fixtures.Cases))
	for _, c := range fixtures.Cases {
		present[c.Name] = true
	}
	for _, req := range fixtures.RequiredNames {
		if !present[req] {
			t.Fatalf("commit_rollup.yaml missing required case %q", req)
		}
	}
	for _, c := range fixtures.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			store := newRollupTestStore(c.Sessions)
			store.failChildCommitSessions = c.FailChildCommitSessions
			if len(c.FailListCommits) > 0 {
				store.failListCommits = make(map[SessionID]bool, len(c.FailListCommits))
				for _, id := range c.FailListCommits {
					store.failListCommits[SessionID(id)] = true
				}
			}
			p := &Pipeline{store: store}
			results := make([]SessionResult, 0, len(c.Installed))
			for _, inst := range c.Installed {
				var parent *SessionID
				if inst.ParentID != "" {
					pid := SessionID(inst.ParentID)
					parent = &pid
				}
				results = append(results, SessionResult{
					SessionID:  SessionID(inst.ID),
					ParentUUID: parent,
					OutputPath: "/synthetic/out",
				})
			}
			p.rollUpChildSessionCommits(context.Background(), results)

			var gotDiags []string
			for _, d := range p.diagnostics {
				gotDiags = append(gotDiags, d.ErrorType)
			}
			if !slices.Equal(gotDiags, c.ExpectDiagnostics) {
				t.Errorf("diagnostics = %v, want %v", gotDiags, c.ExpectDiagnostics)
			}
			if c.ExpectWriteCalls != nil && store.writeCalls != *c.ExpectWriteCalls {
				t.Errorf("writeCalls = %d, want %d", store.writeCalls, *c.ExpectWriteCalls)
			}
			for _, want := range c.Expect {
				got := store.commits[SessionID(want.ID)]
				if len(got) != len(want.Commits) {
					t.Fatalf("session %s commits = %+v, want %+v", want.ID, got, want.Commits)
				}
				for i, wc := range want.Commits {
					if got[i].Hash != wc.Hash || got[i].Repository != wc.Repository {
						t.Errorf("session %s commit[%d] = (%s, %q), want (%s, %q)", want.ID, i, got[i].Hash, got[i].Repository, wc.Hash, wc.Repository)
					}
				}
			}
		})
	}
}
