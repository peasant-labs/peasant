package store_test

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
	"github.com/peasant-labs/schema/route"
)

//go:embed testdata/annotation-repair/returning-messages.yaml
var returningMessagesYAML []byte

// TestAnnotationComesBackWithItsMessage reads a session three times and
// publishes after each: the annotation leaves the site with its message, and is
// published again once the message is certainly back.
func TestAnnotationComesBackWithItsMessage(t *testing.T) {
	t.Parallel()
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string              `yaml:"name"`
			Before [][]string          `yaml:"before"`
			From   int                 `yaml:"from"`
			To     int                 `yaml:"to"`
			Gone   [][]string          `yaml:"gone"`
			Back   [][]string          `yaml:"back"`
			Parts  map[string][]string `yaml:"parts"`
			Long   string              `yaml:"long"`
			Lands  []int               `yaml:"lands"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeFixtureYAML(returningMessagesYAML, &fixture); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range fixture.Cases {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, fixture.RequiredNames) {
		t.Fatalf("the fixture has %q, want %q", names, fixture.RequiredNames)
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			seedReindexSession(t, s)
			reads := 0
			read := func(messages [][]string) {
				t.Helper()
				var entries []schema.SessionEntry
				for i, message := range messages {
					words := message[0]
					if c.Long != "" {
						reads++
						words = strings.Repeat(words+" ", defaults.ContentPreviewLimit)[:defaults.ContentPreviewLimit-3]
						words = cutLikeThePreview(fmt.Sprintf("%s%s end %d", words, c.Long, reads))
					}
					entry := reindexContentEntry(i, words)
					if part := c.Parts[message[0]]; part != nil {
						entry.EntryType, entry.PartType = schema.EntryType(part[0]), &part[1]
					}
					if len(message) == 2 {
						entry.EntryID = strPtr(message[1])
					}
					entries = append(entries, entry)
				}
				indexReindexCustomEntries(t, s, entries)
			}
			site, publish := annotationSite(t, s)
			read(c.Before)
			id := annotateReindexEntryWith(t, s, c.From, c.To, "human-web", reindexTypeID)
			publish()
			if want := [][]int{{c.From, c.To}}; !slices.EqualFunc(site(), want, slices.Equal) {
				t.Fatalf("the site has it at %v, want %v", site(), want)
			}
			read(c.Gone)
			assertAnchorState(t, s, id, store.AnnotationTargetAnchorUnresolved)
			publish()
			if len(site()) != 0 {
				t.Fatalf("the site has it at %v after its message is gone", site())
			}
			read(c.Back)
			publish()
			var want [][]int
			state := store.AnnotationTargetAnchorUnresolved
			if c.Lands != nil {
				want, state = [][]int{c.Lands}, store.AnnotationTargetAnchorResolved
			}
			assertAnchorState(t, s, id, state)
			if !slices.EqualFunc(site(), want, slices.Equal) {
				t.Errorf("the site has it at %v, want %v", site(), want)
			}
		})
	}
}

// cutLikeThePreview cuts text where the stored preview ends: at the limit, or
// before the character that does not fit.
func cutLikeThePreview(text string) string {
	end := defaults.ContentPreviewLimit
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

// TestAnnotationComesBackInAStoredGeneration does the same where a session is
// stored in generations: its last message goes with one and returns with the
// next, while no other annotation is on the session.
func TestAnnotationComesBackInAStoredGeneration(t *testing.T) {
	t.Parallel()
	w := newReferenceWorld(t, "renamed")
	db, last := w.seeded.db, []int{6, 7}
	id := annotateSessionEntryWith(t, db, string(w.seeded.sid), last[0], last[1], "human-web", reindexTypeID)
	whole := slices.Clone(w.seeded.transcript)
	lines := strings.Split(strings.TrimRight(string(whole), "\n"), "\n")
	shorter := []byte(strings.Join(lines[:len(lines)-1], "\n") + "\n")
	site, publish := annotationSite(t, db)
	publish()
	for number, step := range []struct {
		transcript []byte
		generation string
		state      store.AnnotationTargetAnchorState
		want       [][]int
	}{
		{shorter, "generation-shorter", store.AnnotationTargetAnchorUnresolved, nil},
		{whole, "generation-whole", store.AnnotationTargetAnchorResolved, [][]int{last}},
	} {
		recorded := w.seeded.recorded
		recorded.ContentHash = schema.ComputeTranscriptHash(step.transcript)
		recorded.MetadataHash = schema.ComputeMetadataHash(&recorded)
		w.seeded.transcript = step.transcript
		w.seeded.corpus.ClockMs = time.Now().UnixMilli() + int64(number+1)*10_000
		w.seeded.allocator = &countingRefAllocator{entries: 100 * (number + 1), submissions: 100 * (number + 1)}
		if outcome, err := w.seeded.parse(t, recorded, step.generation, strings.Repeat(string(rune('a'+number)), 64)); err != nil || outcome.Disposition != ingest.ActivationCommittedNow {
			t.Fatalf("read %s: %+v %v", step.generation, outcome, err)
		}
		assertAnchorState(t, db, id, step.state)
		publish()
		if !slices.EqualFunc(site(), step.want, slices.Equal) {
			t.Fatalf("after %s the site has it at %v, want %v", step.generation, site(), step.want)
		}
	}
}

// annotationSite is a site that keeps the annotations it is sent. It returns
// where it holds them, and a function that publishes those of s to it.
func annotationSite(t *testing.T, s *store.Store) (places func() [][]int, publish func()) {
	t.Helper()
	held := map[string]schema.AnnotationPushItem{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == route.VillageGetAnnotationManifest.Pattern() {
			hashes := []string{}
			for hash := range held {
				hashes = append(hashes, hash)
			}
			_ = json.NewEncoder(w).Encode(schema.AnnotationManifestResponse{Hashes: hashes})
			return
		}
		var request schema.AnnotationPushRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("read the request: %v", err)
		}
		for _, hash := range request.Retractions {
			delete(held, hash)
		}
		for _, item := range request.Annotations {
			held[item.ContentHash] = item
		}
		_ = json.NewEncoder(w).Encode(schema.AnnotationPushResponse{Created: len(request.Annotations)})
	}))
	t.Cleanup(server.Close)
	client := village.NewVillageClient(server.URL, "test-api-key", nil)
	redaction := annotationRedaction(t)
	places = func() [][]int {
		var at [][]int
		for _, item := range held {
			at = append(at, []int{item.EntryTarget.EntryIndex, item.EntryTarget.EndIndex})
		}
		return at
	}
	return places, func() {
		t.Helper()
		if _, err := push.PushAnnotationsSelected(t.Context(), client, s, redaction, push.AnnotationSelection{}, false, 1); err != nil {
			t.Fatal(err)
		}
	}
}
