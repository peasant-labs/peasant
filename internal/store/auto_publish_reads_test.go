package store_test

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"testing"

	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

const (
	latestPublicationPath = "testdata/latest_publication.yaml"
	knownDirectoriesPath  = "testdata/known_directories.yaml"
)

//go:embed testdata/latest_publication.yaml
var latestPublicationYAML []byte

//go:embed testdata/known_directories.yaml
var knownDirectoriesYAML []byte

// TestLatestPublicationIsTheAccountsLastReceipt runs
// testdata/latest_publication.yaml: the read `peasant village auto` takes the
// collectives from is the receipt Village updated last, for the one account on
// the one Village, never another account's.
func TestLatestPublicationIsTheAccountsLastReceipt(t *testing.T) {
	t.Parallel()
	var fixture struct {
		Receipts []struct {
			Name       string `yaml:"name"`
			Origin     string `yaml:"origin"`
			Owner      string `yaml:"owner"`
			Session    string `yaml:"session"`
			Transcript string `yaml:"transcript"`
			UpdatedAt  int64  `yaml:"updatedAt"`
		} `yaml:"receipts"`
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string `yaml:"name"`
			Origin string `yaml:"origin"`
			Owner  string `yaml:"owner"`
			Want   string `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(latestPublicationYAML, &fixture); err != nil {
		t.Fatalf("%s: %v", latestPublicationPath, err)
	}
	template := publicationRecordFromFixture(t, loadPublicationFixture(t).Records[0])
	s := openTestStore(t)
	defer s.Close()
	ctx := context.Background()
	sessions := map[string]string{}
	for _, r := range fixture.Receipts {
		storetest.SeedSessionInProject(t, s, r.Session, template.ProjectHash)
		record := template
		record.VillageOrigin, record.OwnerUserID, record.SessionID = r.Origin, r.Owner, r.Session
		record.Receipt.TranscriptID = schema.TranscriptID(r.Transcript)
		record.Receipt.TranscriptURL = "https://village.example/transcripts/" + r.Transcript
		record.Receipt.UpdatedAt = r.UpdatedAt
		if err := s.SavePublication(ctx, record); err != nil {
			t.Fatalf("save receipt %s: %v", r.Name, err)
		}
		sessions[r.Name] = r.Session
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := s.LatestPublication(ctx, c.Origin, c.Owner)
			if err != nil {
				t.Fatal(err)
			}
			if c.Want == "" {
				if got != nil {
					t.Fatalf("LatestPublication() = %+v; the account has no receipt", got)
				}
				return
			}
			if got == nil || got.SessionID != sessions[c.Want] || got.VillageOrigin != c.Origin || got.OwnerUserID != c.Owner {
				t.Fatalf("LatestPublication() = %+v; want receipt %s", got, c.Want)
			}
		})
	}
}

// TestRecordedDirectoriesFallBackToTheProjectDirectory pins where a session
// was recorded: its git worktree when ingest captured one, else its project's
// working directory. Each directory is listed once.
func TestRecordedDirectoriesFallBackToTheProjectDirectory(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	defer s.Close()
	ctx := context.Background()
	project := schema.ProjectHash("cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc")
	withoutWorktree := []string{"30d59925-36bc-424c-a789-8be54d970201", "30d59925-36bc-424c-a789-8be54d970202"}
	for _, id := range withoutWorktree {
		storetest.SeedSessionInProject(t, s, id, project)
	}
	withWorktree := "30d59925-36bc-424c-a789-8be54d970203"
	worktree := "/work/tools/services"
	ingested := int64(3)
	if err := s.InsertSessions(ctx, []ingest.StoreEntry{{Metadata: &schema.UnifiedMetadata{
		SessionID: schema.SessionID(withWorktree), ModelHarness: ingest.HarnessClaudeCode, Model: schema.ModelID("claude-opus-4-6"),
		HostSlug:  schema.HostSlug("testslug"),
		Project:   schema.ProjectContext{Hash: project, Name: "testproj", FilePath: "/testproj"},
		Timestamp: schema.TimestampInfo{Start: 1, End: 2, Ingested: &ingested},
		Source:    schema.SourceInfo{FilePath: "/f", Format: schema.SourceFormatJSONL},
		Git:       schema.GitContext{Worktree: &worktree},
	}}}); err != nil {
		t.Fatal(err)
	}

	dirs, err := s.RecordedDirectories(ctx)
	if err != nil || !slices.Equal(dirs, []string{"/testproj", worktree}) {
		t.Fatalf("RecordedDirectories() = %v, %v; want the project directory once and the worktree", dirs, err)
	}
}

// TestKnownDirectories runs
// testdata/known_directories.yaml: a session has the folder its harness led to, its
// git worktree when ingest captured one, and none when no folder is known, whatever
// folder the store files it under. Each directory is listed once.
func TestKnownDirectories(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name       string                   `yaml:"name"`
			Parent     string                   `yaml:"parent"`
			Harness    schema.Harness           `yaml:"harness"`
			Provenance ingest.CWDProvenanceKind `yaml:"provenance"`
			Worktree   *string                  `yaml:"worktree"`
			Project    string                   `yaml:"project"`
			Known      string                   `yaml:"known"`
			Listed     string                   `yaml:"listed"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(knownDirectoriesYAML, &fixture); err != nil {
		t.Fatalf("%s: %v", knownDirectoriesPath, err)
	}
	s := openTestStore(t)
	defer s.Close()
	ctx := context.Background()
	ingested := int64(3)
	var ids, all []string
	byName := map[string]schema.SessionID{}
	for i, c := range fixture.Cases {
		id := fmt.Sprintf("50d59925-36bc-424c-a789-%012d", i)
		meta := ingest.NewUnifiedMetadata()
		meta.SessionID, meta.ModelHarness, meta.Model = schema.SessionID(id), c.Harness, schema.ModelID("claude-opus-4-6")
		meta.HostSlug = schema.HostSlug("testslug")
		meta.Project = schema.ProjectContext{Hash: schema.ProjectHash(fmt.Sprintf("%064d", i+1)), Name: "testproj", FilePath: c.Project}
		meta.Timestamp = schema.TimestampInfo{Start: 1, End: 2, Ingested: &ingested}
		meta.Source = schema.SourceInfo{FilePath: "/f", Format: schema.SourceFormatJSONL}
		meta.Git = schema.GitContext{Worktree: c.Worktree}
		byName[c.Name] = meta.SessionID
		if c.Parent != "" {
			parent, stored := byName[c.Parent]
			if !stored {
				t.Fatalf("%s: parent %q is not an earlier case", c.Name, c.Parent)
			}
			meta.ParentUUID = &parent
		}
		if c.Provenance == ingest.CWDSourceExact {
			meta.CWD = c.Project
		}
		meta.ContentHash = schema.ComputeTranscriptHash([]byte("[]"))
		meta.MetadataHash = schema.ComputeMetadataHash(&meta)
		if err := s.InsertSessions(ctx, []ingest.StoreEntry{{Metadata: &meta, PublicationCapture: c.Provenance != ingest.CWDNotRecovered, CWDProvenance: c.Provenance}}); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		ids = append(ids, id)
		if listed := c.Known + c.Listed; listed != "" {
			all = append(all, listed)
		}
	}
	// More identifiers than one batch reads, none of them stored, so the cases
	// after them are read in the second batch.
	asked := ids[:1:1]
	for i := range 300 {
		asked = append(asked, fmt.Sprintf("40d59925-36bc-424c-a789-%012d", i))
	}
	byID, err := s.SessionDirectories(ctx, append(asked, ids[1:]...))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range asked[1:] {
		if dir, stored := byID[id]; stored {
			t.Errorf("a session that is not stored has the directory %q", dir)
		}
	}
	for i, c := range fixture.Cases {
		if got := byID[ids[i]]; got != c.Known {
			t.Errorf("%s: directory = %q, want %q", c.Name, got, c.Known)
		}
	}
	slices.Sort(all)
	all = slices.Compact(all)
	if dirs, err := s.RecordedDirectories(ctx); err != nil || !slices.Equal(dirs, all) {
		t.Errorf("RecordedDirectories() = %v, %v; want %v", dirs, err, all)
	}
}

//go:embed testdata/session_starts.yaml
var sessionStartsYAML []byte

// TestSessionStarts runs testdata/session_starts.yaml: the start of the last
// session of each case.
func TestSessionStarts(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name     string `yaml:"name"`
			Sessions []struct {
				ID     string `yaml:"id"`
				Parent string `yaml:"parent"`
				Start  int64  `yaml:"start"`
				End    int64  `yaml:"end"`
			} `yaml:"sessions"`
			Want int64 `yaml:"want"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(sessionStartsYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			defer s.Close()
			identifier := func(alias string) string { return "50d59925-36bc-424c-a789-00000000000" + alias }
			last := ""
			for _, session := range c.Sessions {
				last = identifier(session.ID)
				metadata := ingest.NewUnifiedMetadata()
				metadata.SessionID = schema.SessionID(last)
				// The one harness whose session is stored before the one above it.
				metadata.ModelHarness = ingest.HarnessOpenCode
				metadata.Model = schema.ModelID("claude-opus-4-6")
				metadata.HostSlug = schema.HostSlug("testslug")
				metadata.Project = schema.ProjectContext{Hash: schema.ProjectHash("cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"), Name: "testproj", FilePath: "/testproj"}
				metadata.Timestamp = schema.TimestampInfo{Start: session.Start, End: session.End, Ingested: &session.End}
				metadata.Source = schema.SourceInfo{FilePath: "/f", Format: schema.SourceFormatJSONL}
				if session.Parent != "" {
					parent := schema.SessionID(identifier(session.Parent))
					metadata.ParentUUID = &parent
				}
				metadata.ContentHash = schema.ComputeTranscriptHash([]byte("null"))
				metadata.MetadataHash = schema.ComputeMetadataHash(&metadata)
				if _, err := s.InsertSessionsWithRevisions(t.Context(), []ingest.StoreEntry{{Metadata: &metadata, PublicationCapture: true, CWDProvenance: ingest.CWDSourceAbsent}}); err != nil {
					t.Fatal(err)
				}
			}
			unknown := identifier("f")
			starts, err := s.SessionStarts(t.Context(), []string{last, unknown})
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := starts[last]; !ok || got != c.Want {
				t.Errorf("SessionStarts() = %v; want %d", starts, c.Want)
			}
			if _, ok := starts[unknown]; ok {
				t.Error("a session the store does not hold has a start")
			}
		})
	}
}
