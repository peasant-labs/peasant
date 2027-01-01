package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/peasant/internal/autopublish"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/push_deleted_transcripts.yaml
var pushDeletedTranscriptsYAML []byte

//go:embed testdata/push_deleted_transcripts_manifest.yaml
var pushDeletedTranscriptsManifestYAML []byte

type deletedRun struct {
	Args  []string `yaml:"args"`
	Stdin string   `yaml:"stdin"`
	// Change records new content for these sessions before the run.
	Change []string `yaml:"change"`
	// Delete removes these sessions' transcripts from the site before the run.
	Delete []string `yaml:"delete"`
	// DeleteDuring removes a transcript when the upload of the key session
	// arrives.
	DeleteDuring map[string]string `yaml:"deleteDuring"`

	WantExit           int               `yaml:"wantExit"`
	WantPublished      []string          `yaml:"wantPublished"`
	WantAudience       map[string]string `yaml:"wantAudience"`
	WantOutputContains []string          `yaml:"wantOutputContains"`
	WantOutputOmits    []string          `yaml:"wantOutputOmits"`
	WantLeftOut        map[string]string `yaml:"wantLeftOut"`
	WantVerdicts       map[string]string `yaml:"wantVerdicts"`
	WantQuestions      int               `yaml:"wantQuestions"`
	// WantAnnotations is how many annotation uploads the run made.
	WantAnnotations int `yaml:"wantAnnotations"`
}

type deletedCase struct {
	Name  string         `yaml:"name"`
	Seeds []selectedSeed `yaml:"seeds"`
	// Later are sessions recorded after the first publish.
	Later []selectedSeed `yaml:"later"`
	// Annotated are the sessions that carry an annotation nobody has yet.
	Annotated []string `yaml:"annotated"`
	// RefusePublish has the site refuse the upload of these sessions.
	RefusePublish []string `yaml:"refusePublish"`
	// SharedWith shares each published transcript with this collective first.
	SharedWith string `yaml:"sharedWith"`
	// Rule binds the repository to the collective "research" on pre-push.
	Rule bool `yaml:"rule"`
	// CheckStatus makes the site answer the question about transcripts with
	// this status; Offline takes the site away.
	CheckStatus int `yaml:"checkStatus"`
	// AccountStatus is what the site answers when a run asks who is logged in.
	AccountStatus int  `yaml:"accountStatus"`
	Offline       bool `yaml:"offline"`
	// OtherAccount logs in as another account before the runs.
	OtherAccount bool         `yaml:"otherAccount"`
	Runs         []deletedRun `yaml:"runs"`
}

func loadDeletedCases(t *testing.T) []deletedCase {
	t.Helper()
	var fixture struct {
		Cases []deletedCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(pushDeletedTranscriptsYAML))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode push_deleted_transcripts.yaml: %v", err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(pushDeletedTranscriptsManifestYAML, "push deleted transcripts")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(fixture.Cases))
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if err := testutil.ValidateRequiredNames(manifest, names, "push deleted transcripts"); err != nil {
		t.Fatal(err)
	}
	return fixture.Cases
}

// TestPushCmd_DeletedTranscripts drives village push after a transcript was
// deleted on the site, through the production command against a real store and
// a stand-in site.
func TestPushCmd_DeletedTranscripts(t *testing.T) {
	t.Parallel()
	for _, tc := range loadDeletedCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			w := newSelectedWorld(t, selectedCase{Name: tc.Name, Seeds: tc.Seeds})
			for i, seed := range tc.Later {
				w.seed(t, seed, int64(100+i))
			}
			for _, id := range tc.Annotated {
				seedProfileAnnotation(t, w.dir, id, "approve", "")
			}
			for _, id := range tc.RefusePublish {
				w.village.RefusePublish(schema.SessionID(id))
			}
			if tc.SharedWith != "" {
				for _, seed := range tc.Seeds {
					w.village.Share(schema.TranscriptID(seed.ID), selectedCollectiveID(t, tc.SharedWith), schema.VillageShareStatusApproved)
				}
			}
			if tc.Rule {
				w.bindRule(t)
			}
			if tc.CheckStatus != 0 {
				w.village.AnswerSkipGate(tc.CheckStatus)
			}
			if tc.AccountStatus != 0 {
				w.village.AnswerAccount(tc.AccountStatus)
			}
			if tc.OtherAccount {
				w.logInAs(t, "bbbbbbbb-0000-4000-8000-00000000000b", "someoneelse")
			}
			if tc.Offline {
				w.village.Close()
			}
			for i, run := range tc.Runs {
				for _, id := range run.Change {
					seedEntryCarrying(t, w.dir, id, "what was said later")
				}
				for _, id := range run.Delete {
					w.village.DeleteTranscript(schema.TranscriptID(id))
				}
				w.village.OnPublish(func(id schema.SessionID) {
					if gone := run.DeleteDuring[string(id)]; gone != "" {
						w.village.DeleteTranscript(schema.TranscriptID(gone))
					}
				})
				published, questions, annotated := len(w.village.Publishes()), w.village.SkipGateCalls(), w.village.AnnotationUploads()
				context, out := w.push(t, run.Args, run.Stdin, false)
				context = "run " + string(rune('0'+i)) + " " + strings.Join(run.Args, " ") + "\n" + context
				exit := defaults.ExitOK
				if out.err != nil {
					exit = exitCodeFor(out.err)
				}
				if exit.Int() != run.WantExit {
					t.Fatalf("exit = %d, want %d; err: %v\n%s", exit, run.WantExit, out.err, context)
				}
				output := out.stdout + out.stderr
				for _, want := range run.WantOutputContains {
					if !strings.Contains(output, want) {
						t.Errorf("output misses %q\n%s", want, context)
					}
				}
				for _, forbidden := range run.WantOutputOmits {
					if strings.Contains(output, forbidden) {
						t.Errorf("output carries %q\n%s", forbidden, context)
					}
				}
				got := []string{}
				for _, request := range w.village.Publishes()[published:] {
					got = append(got, string(request.Identity.SessionID))
				}
				slices.Sort(got)
				if want := slices.Sorted(slices.Values(run.WantPublished)); !slices.Equal(got, want) {
					t.Errorf("published = %v, want %v\n%s", got, want, context)
				}
				if got := w.village.SkipGateCalls() - questions; got != run.WantQuestions {
					t.Errorf("questions about transcripts = %d, want %d\n%s", got, run.WantQuestions, context)
				}
				if got := w.village.AnnotationUploads() - annotated; got != run.WantAnnotations {
					t.Errorf("annotation uploads = %d, want %d\n%s", got, run.WantAnnotations, context)
				}
				for id, want := range run.WantAudience {
					if got := w.audienceOf(id); got != want {
						t.Errorf("audience of %s = %q, want %q\n%s", id, got, want, context)
					}
				}
				if run.WantLeftOut == nil && run.WantVerdicts == nil {
					continue
				}
				var doc struct {
					Sessions []struct {
						ID      string `json:"session_id"`
						Status  string `json:"status"`
						LeftOut string `json:"not_published"`
					} `json:"sessions"`
					Plan []planEntry `json:"plan"`
				}
				if err := json.Unmarshal([]byte(out.stdout), &doc); err != nil {
					t.Fatalf("stdout is not one JSON document: %v\n%s", err, context)
				}
				leftOut := map[string]string{}
				for _, session := range doc.Sessions {
					if session.LeftOut != "" {
						leftOut[session.ID] = session.LeftOut
						if session.Status != push.PushStatusHeld.String() {
							t.Errorf("left-out session %s has status %q\n%s", session.ID, session.Status, context)
						}
					}
				}
				assertSameMap(t, "left out", leftOut, run.WantLeftOut, context)
				verdicts := map[string]string{}
				for _, entry := range doc.Plan {
					for _, e := range append([]planEntry{entry}, entry.Subagents...) {
						verdicts[e.SessionID] = strings.TrimSpace(string(e.Verdict) + " " + string(e.Reason))
					}
				}
				assertSameMap(t, "verdicts", verdicts, run.WantVerdicts, context)
			}
		})
	}
}

func assertSameMap(t *testing.T, what string, got, want map[string]string, context string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s = %v, want %v\n%s", what, got, want, context)
		return
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s of %s = %q, want %q\n%s", what, key, got[key], value, context)
		}
	}
}

// audienceOf is who can read a transcript on the stand-in site: "public", or
// its collectives, sorted; "" is nobody but its owner.
func (w *selectedWorld) audienceOf(id string) string {
	if w.village.Public(schema.TranscriptID(id)) {
		return "public"
	}
	names := []string{}
	for collective := range w.village.Audience(schema.TranscriptID(id)) {
		for _, c := range selectedPushCollectives {
			if c.ID == collective {
				names = append(names, c.Name)
			}
		}
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

func (w *selectedWorld) bindRule(t *testing.T) {
	t.Helper()
	raw := []byte("version: 1\nautoPublish:\n  - id: bound\n    kind: folder\n    match: " + autopublish.FolderMatch(w.repo) +
		"\n    events: [pre-push]\n    since: \"2020-01-01T00:00:00Z\"\n    collectives: [" + string(selectedPushCollectives[0].ID) + "]\n")
	path := autopublish.Path(defaults.ResolveConfigDirPathWith(w.dir))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *selectedWorld) logInAs(t *testing.T, id schema.VillageUUID, username string) {
	t.Helper()
	w.village.SetAuthenticatedUser(id, username)
	path := filepath.Join(string(defaults.ResolveConfigDirPathWith(w.dir)), string(defaults.CredentialsFile))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var creds map[string]any
	if err := json.Unmarshal(raw, &creds); err != nil {
		t.Fatal(err)
	}
	creds["user_id"], creds["username"] = id.String(), username
	if raw, err = json.Marshal(creds); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
