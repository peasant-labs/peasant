package api_test

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/coder/websocket"
	"github.com/peasant-labs/peasant/internal/api"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/store/storetest"
	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/annotation_delete.yaml
var annotationDeleteYAML []byte

type annotationDeleteFixtures struct {
	Delete []struct {
		Name       string `yaml:"name"`
		TypeID     string `yaml:"type_id"`
		Annotator  string `yaml:"annotator"`
		Value      string `yaml:"value"`
		Entry      bool   `yaml:"entry"`
		WithReply  bool   `yaml:"with_reply"`
		WantStatus int    `yaml:"want_status"`
		WantLeft   int    `yaml:"want_left"`
	} `yaml:"delete"`
	ByType []struct {
		Name        string   `yaml:"name"`
		TypeID      string   `yaml:"type_id"`
		WantValues  []string `yaml:"want_values"`
		WantRefused bool     `yaml:"want_refused"`
	} `yaml:"by_type"`
}

// requiredAnnotationDeleteCases may gain names; losing one is a deleted guarantee.
var requiredAnnotationDeleteCases = []string{
	"a note on a turn",
	"a note with a reply on it takes the reply too",
	"a derived label stays",
	"a label the user chose from a system type stays",
	"an id nobody has",
	"notes of every session",
	"a type peasant derives is refused",
	"a type that does not exist is refused",
}

func loadAnnotationDeleteFixtures(t *testing.T) annotationDeleteFixtures {
	t.Helper()
	var fixtures annotationDeleteFixtures
	if err := yaml.Unmarshal(annotationDeleteYAML, &fixtures); err != nil {
		t.Fatalf("parse annotation delete fixtures: %v", err)
	}
	var names []string
	for _, tc := range fixtures.Delete {
		names = append(names, tc.Name)
	}
	for _, tc := range fixtures.ByType {
		names = append(names, tc.Name)
	}
	for _, name := range requiredAnnotationDeleteCases {
		if !slices.Contains(names, name) {
			t.Fatalf("annotation delete fixture %q is required", name)
		}
	}
	return fixtures
}

// seedAnnotation stores one annotation of typeID on the given target.
func seedAnnotation(t *testing.T, s *store.Store, target store.CreateAnnotationParams, typeID, annotator, value string) string {
	t.Helper()
	var err error
	if target.AnnotatorID, err = s.GetAnnotatorIDByName(t.Context(), annotator); err != nil {
		t.Fatal(err)
	}
	if target.AnnotationTypeID, err = s.GetAnnotationTypeID(t.Context(), typeID); err != nil {
		t.Fatal(err)
	}
	target.Value = value
	id, err := s.CreateAnnotation(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func onSession(sessionID string) store.CreateAnnotationParams {
	return store.CreateAnnotationParams{SessionID: &sessionID}
}

func onEntry(sessionID string) store.CreateAnnotationParams {
	return store.CreateAnnotationParams{EntryTarget: &store.EntryTarget{SessionID: sessionID, EntryIndex: 1}}
}

func TestDeleteAnnotation(t *testing.T) {
	t.Parallel()
	for _, tc := range loadAnnotationDeleteFixtures(t).Delete {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			baseURL, s := newAnnotationTestServer(t)
			const sessionID = "delete-session"
			storetest.SeedSession(t, s, sessionID)
			storetest.SeedSessionEntry(t, s, sessionID, 1)
			id := "00000000-0000-4000-8000-000000000000"
			if tc.TypeID != "" {
				target := onSession(sessionID)
				if tc.Entry {
					target = onEntry(sessionID)
				}
				id = seedAnnotation(t, s, target, tc.TypeID, tc.Annotator, tc.Value)
			}
			if tc.WithReply {
				seedAnnotation(t, s, store.CreateAnnotationParams{AnnotationID: &id}, tc.TypeID, tc.Annotator, "a reply")
			}

			request, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, baseURL+defaults.RouteAnnotations.String()+"/"+id, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != tc.WantStatus {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.WantStatus)
			}
			if left := countAnnotations(t, s, sessionID); left != tc.WantLeft {
				t.Fatalf("%d annotation(s) left on the session, want %d", left, tc.WantLeft)
			}
		})
	}
}

func countAnnotations(t *testing.T, s *store.Store, sessionID string) int {
	t.Helper()
	sessionRows, err := s.GetAnnotationsForSession(t.Context(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	entryRows, err := s.GetEntryAnnotationsForSession(t.Context(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return len(sessionRows) + len(entryRows)
}

func TestUserAnnotationsByType(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t)
	for _, seed := range []string{"first session", "second session"} {
		storetest.SeedSession(t, s, seed)
		storetest.SeedSessionEntry(t, s, seed, 1)
		seedAnnotation(t, s, onEntry(seed), "user.custom_label", "human-web", seed)
		seedAnnotation(t, s, onSession(seed), "quality.session_outcome", "outcome-classifier", "resolved")
	}
	hub := api.NewHub(api.NewStoreDataProvider(s, sessionvisibility.Browsing()))
	go hub.Run(t.Context())
	server := httptest.NewServer(http.HandlerFunc(hub.HandleUpgrade))
	t.Cleanup(server.Close)
	for _, tc := range loadAnnotationDeleteFixtures(t).ByType {
		t.Run(tc.Name, func(t *testing.T) {
			conn, _, err := websocket.Dial(t.Context(), "ws://"+server.Listener.Addr().String()+defaults.RouteWS.String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			if err := conn.Write(t.Context(), websocket.MessageText, mustMarshalJSON(api.ClientMessage{
				Type:     api.MsgSubscribe,
				Channels: []api.ChannelSubscription{{Topic: api.TopicAnnotations, Axis: api.AxisType, ID: tc.TypeID}},
			})); err != nil {
				t.Fatal(err)
			}
			var frame struct {
				Type string `json:"type"`
				Data struct {
					Annotations []schema.AnnotationSummary `json:"annotations"`
				} `json:"data"`
			}
			for frame.Type != string(api.MsgAnnotations) && frame.Type != string(api.MsgError) {
				_, data, err := conn.Read(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				var kind struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(data, &kind); err != nil {
					t.Fatal(err)
				}
				frame.Type = kind.Type
				if kind.Type == string(api.MsgAnnotations) {
					if err := json.Unmarshal(data, &frame); err != nil {
						t.Fatal(err)
					}
				}
			}
			if refused := frame.Type == string(api.MsgError); refused != tc.WantRefused {
				t.Fatalf("refused = %v, want %v", refused, tc.WantRefused)
			}
			got := frame.Data.Annotations
			var values []string
			for _, annotation := range got {
				values = append(values, annotation.Value)
				if annotation.TargetSessionID == nil || *annotation.TargetSessionID != annotation.Value {
					t.Errorf("note %q does not name its session: %+v", annotation.Value, annotation)
				}
			}
			slices.Sort(values)
			if !slices.Equal(values, tc.WantValues) {
				t.Fatalf("values = %v, want %v", values, tc.WantValues)
			}
		})
	}
}
