package pull_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/pull"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/annotation-identity-revision.yaml
var annotationIdentityRevisionFixtureYAML []byte

type annotationIdentityRevisionFixtures struct {
	RequiredNames []string                        `yaml:"requiredNames"`
	Gate          []annotationIdentityGateFixture `yaml:"gate"`
	Pull          []annotationIdentityPullFixture `yaml:"pull"`
}

type annotationIdentityGateFixture struct {
	Name                string              `yaml:"name"`
	ManifestRaw         string              `yaml:"manifestRaw"`
	StoredOwner         storedPersonFixture `yaml:"storedOwner"`
	StoredProfileAuthor bool                `yaml:"storedProfileAuthor"`
	StoredRevision      *int64              `yaml:"storedRevision"`
	ListedOwner         publicPersonFixture `yaml:"listedOwner"`
	ListedRevision      *int64              `yaml:"listedRevision"`
	WantCurrent         bool                `yaml:"wantCurrent"`
}

type annotationIdentityPullFixture struct {
	Name                string                `yaml:"name"`
	PreviousRevision    *int64                `yaml:"previousRevision"`
	PreviousAuthors     []publicPersonFixture `yaml:"previousAuthors"`
	Owner               publicPersonFixture   `yaml:"owner"`
	Authors             []publicPersonFixture `yaml:"authors"`
	Revision            *int64                `yaml:"revision"`
	WantStatus          pull.PullStatus       `yaml:"wantStatus"`
	WantDownloads       int                   `yaml:"wantDownloads"`
	WantAnnotationCalls int                   `yaml:"wantAnnotationCalls"`
	WantStoredRevision  *int64                `yaml:"wantStoredRevision"`
}

func loadAnnotationIdentityRevisionFixtures(t *testing.T) annotationIdentityRevisionFixtures {
	t.Helper()
	var f annotationIdentityRevisionFixtures
	decoder := yaml.NewDecoder(strings.NewReader(string(annotationIdentityRevisionFixtureYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&f); err != nil {
		t.Fatalf("decode annotation identity revision fixtures: %v", err)
	}
	present := map[string]bool{}
	for _, c := range f.Gate {
		present[c.Name] = true
	}
	for _, c := range f.Pull {
		present[c.Name] = true
	}
	for _, name := range f.RequiredNames {
		if !present[name] {
			t.Fatalf("annotation identity revision fixture %q is required but missing", name)
		}
	}
	return f
}

// TestHeldIdentityCurrent_RevisionFixtures pins the skip gate: a stored
// profile author is current only under a matching, present, nonnegative
// revision on both sides; everything else fails closed to a pipeline pull.
func TestHeldIdentityCurrent_RevisionFixtures(t *testing.T) {
	for _, c := range loadAnnotationIdentityRevisionFixtures(t).Gate {
		t.Run(c.Name, func(t *testing.T) {
			manifestBytes := []byte(c.ManifestRaw)
			if c.ManifestRaw == "" {
				manifest := pull.PullManifest{
					OwnerUserID:                c.StoredOwner.ID,
					OwnerUsername:              c.StoredOwner.Username,
					AnnotationIdentityRevision: c.StoredRevision,
				}
				if c.StoredProfileAuthor {
					manifest.Annotations = []pull.ManifestAnnotation{{
						ContentHash:    strings.Repeat("a", 64),
						AuthorUserID:   "0a000000-0000-4000-8000-000000000002",
						AuthorUsername: "bob",
					}}
				}
				var err error
				manifestBytes, err = json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
			}
			listed := schema.PullTranscriptInfo{
				Owner:                      c.ListedOwner.person(),
				AnnotationIdentityRevision: c.ListedRevision,
			}
			if got := pull.HeldIdentityCurrent(manifestBytes, listed); got != c.WantCurrent {
				t.Errorf("HeldIdentityCurrent = %v, want %v", got, c.WantCurrent)
			}
		})
	}
}

// TestPullTranscript_AnnotationIdentityRevisionFixtures drives the production
// pipeline twice per case: the revision recorded by the first pull governs
// whether the second pull must re-read annotations to confirm their authors.
func TestPullTranscript_AnnotationIdentityRevisionFixtures(t *testing.T) {
	for _, c := range loadAnnotationIdentityRevisionFixtures(t).Pull {
		t.Run(c.Name, func(t *testing.T) {
			fs := testutil.NewMemFS()
			st := &testutil.StubPullStore{}
			reader := happyReader()
			p := newPipeline(reader, fs, st, testutil.NewFixedClock(), testCreds(), testPullsRoot)

			metaFor := func(revision *int64) *schema.PullTranscriptInfo {
				meta := *happyMeta()
				meta.Owner = c.Owner.person()
				meta.AnnotationIdentityRevision = revision
				return &meta
			}

			if c.PreviousAuthors != nil {
				reader.Meta = metaFor(c.PreviousRevision)
				reader.Annotations = authoredAnnotations(c.PreviousAuthors)
				if _, err := p.PullTranscript(context.Background(), newRef(t), pull.PullOptions{}); err != nil {
					t.Fatalf("previous pull: %v", err)
				}
			}
			reader.Meta = metaFor(c.Revision)
			reader.Annotations = authoredAnnotations(c.Authors)
			res, err := p.PullTranscript(context.Background(), newRef(t), pull.PullOptions{})
			if err != nil {
				t.Fatalf("PullTranscript: %v", err)
			}
			if res.Status != c.WantStatus {
				t.Fatalf("status = %q, want %q", res.Status, c.WantStatus)
			}
			if reader.ContentCalls != c.WantDownloads {
				t.Errorf("content downloads = %d, want %d", reader.ContentCalls, c.WantDownloads)
			}
			if reader.AnnotationsCalls != c.WantAnnotationCalls {
				t.Errorf("annotation fetches = %d, want %d", reader.AnnotationsCalls, c.WantAnnotationCalls)
			}

			dir := filepath.Join(testPullsRoot, testutil.TestVillageHost, testutil.TestTranscriptUUID)
			manifestBytes, err := fs.ReadFile(filepath.Join(dir, pull.ManifestFilename))
			if err != nil {
				t.Fatal(err)
			}
			var manifest pull.PullManifest
			if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
				t.Fatal(err)
			}
			switch {
			case c.WantStoredRevision == nil:
				if manifest.AnnotationIdentityRevision != nil {
					t.Errorf("stored revision = %d, want absent (nil)", *manifest.AnnotationIdentityRevision)
				}
				if strings.Contains(string(manifestBytes), "annotationIdentityRevision") {
					t.Errorf("manifest records a revision key beside an absent revision: %s", manifestBytes)
				}
			case manifest.AnnotationIdentityRevision == nil:
				t.Errorf("stored revision = absent, want %d", *c.WantStoredRevision)
			case *manifest.AnnotationIdentityRevision != *c.WantStoredRevision:
				t.Errorf("stored revision = %d, want %d", *manifest.AnnotationIdentityRevision, *c.WantStoredRevision)
			}
		})
	}
}
