package store_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// annotationRedaction is a push's redaction with the built-in rules.
func annotationRedaction(t *testing.T) push.AnnotationRedaction {
	t.Helper()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	return push.AnnotationRedaction{Redactor: redactor, Sent: push.NewSentAnnotations(defaults.StateDirPath(t.TempDir()), nil)}
}

// TestPushAfterReindex_RetractsAnAgentsUnredactedCopy covers the way a published
// annotation gets out of sight: a re-index moves it to another turn, and the
// next one finds no turn for it. Its content hash was never stored.
func TestPushAfterReindex_RetractsAnAgentsUnredactedCopy(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedReindexSession(t, s)
	indexReindexCustomEntries(t, s, []schema.SessionEntry{reindexContentEntry(0, "alpha"), reindexContentEntry(1, "bravo"), reindexContentEntry(2, "charlie")})
	model, provider := "judge-model", "judge-provider"
	if err := s.EnsureModelMinimal(t.Context(), model, provider); err != nil {
		t.Fatal(err)
	}
	annotator, err := s.CreateAnnotator(t.Context(), store.CreateAnnotatorParams{Kind: schema.AnnotatorAgent, Name: "judge", DisplayName: "judge", ModelID: &model, ProviderKey: &provider})
	if err != nil {
		t.Fatal(err)
	}
	annotationType, err := s.GetAnnotationTypeID(t.Context(), reindexTypeID)
	if err != nil {
		t.Fatal(err)
	}
	reason := "asked dana@example.com"
	id, err := s.CreateEntryAnnotation(t.Context(), ingest.EntryAnnotationParams{
		SessionID: reindexSessionID, EntryIndex: 1, EndIndex: 2, AnnotatorID: annotator, AnnotationTypeID: annotationType, Value: "detected", Reason: &reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	published := schema.AnnotationPushItem{
		TargetKind: schema.TargetEntry, EntryTarget: &schema.AnnotationEntryTarget{SessionID: reindexSessionID, EntryIndex: 1, EndIndex: 2},
		TypeID: reindexTypeID, Value: "detected", Reason: &reason, AnnotatorName: "judge",
	}
	raw := published.ComputeContentHash()

	if err := reindexCustomEntries(s, []schema.SessionEntry{reindexContentEntry(0, "alpha"), reindexContentEntry(1, "new"), reindexContentEntry(2, "bravo"), reindexContentEntry(3, "charlie")}); err != nil {
		t.Fatal(err)
	}
	assertReindexTargetSpan(t, s, id, 2, 3)
	if err := reindexCustomEntries(s, []schema.SessionEntry{reindexContentEntry(0, "alpha")}); err != nil {
		t.Fatal(err)
	}
	assertAnchorState(t, s, id, store.AnnotationTargetAnchorSuperseded)

	var received schema.AnnotationPushRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(schema.NewAnnotationManifestResponse([]string{raw}))
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(schema.AnnotationPushResponse{})
	}))
	defer server.Close()
	if _, err := push.PushAnnotationsSelected(t.Context(), village.NewVillageClient(server.URL, "test-api-key", nil), s, annotationRedaction(t), push.AnnotationSelection{}, false, 1); err != nil {
		t.Fatal(err)
	}
	if len(received.Annotations) != 0 || len(received.Retractions) != 1 || received.Retractions[0] != raw {
		t.Errorf("sent %+v, want only the retraction of %s", received, raw)
	}
}
