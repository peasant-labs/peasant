package api

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/sync_redactions_validation.yaml
var syncRedactionsValidationData []byte

// syncRedactionsValidationFixture is one request the handler refuses before
// any scan. SessionID and Level are what the query carries; an empty one is
// left out of it.
type syncRedactionsValidationFixture struct {
	Name           string                `yaml:"name"`
	SessionID      string                `yaml:"sessionId"`
	Level          redact.RedactionLevel `yaml:"level"`
	ExpectedStatus int                   `yaml:"expectedStatus"`
	ExpectedError  string                `yaml:"expectedError"`
}

type syncRedactionsValidationFixtures struct {
	RequiredNames []string                          `yaml:"requiredNames"`
	Cases         []syncRedactionsValidationFixture `yaml:"cases"`
}

func loadSyncRedactionsValidationFixtures() ([]syncRedactionsValidationFixture, error) {
	return decodeSyncRedactionsValidationFixtures(syncRedactionsValidationData)
}

func decodeSyncRedactionsValidationFixtures(data []byte) ([]syncRedactionsValidationFixture, error) {
	const path = "internal/api/testdata/sync_redactions_validation.yaml"
	var fixtures syncRedactionsValidationFixtures
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fixtures); err != nil {
		return nil, fmt.Errorf("api: could not parse %s while loading preview request-validation cases: %w; the GET boundary test cannot run; fix the key to one the typed schema declares", path, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("api: %s must contain exactly one YAML document; anything after the first is silently ignored, so cases below it prove nothing (%v); remove the second document", path, err)
	}
	names := make([]string, 0, len(fixtures.Cases))
	coveredArms := map[redactionRejectionArm]bool{}
	for index, fixture := range fixtures.Cases {
		for key, value := range map[string]string{
			"name":          fixture.Name,
			"expectedError": fixture.ExpectedError,
		} {
			if strings.TrimSpace(value) == "" {
				return nil, fmt.Errorf("api: %s case %d has a blank %s; an empty expected value matches whatever the handler returned, turning the assertion into a guaranteed pass; supply the exact value", path, index, key)
			}
		}
		if fixture.ExpectedStatus == 0 {
			return nil, fmt.Errorf("api: %s case %d has no expectedStatus, so the test cannot verify the response code", path, index)
		}
		names = append(names, fixture.Name)
		if fixture.Level != "" {
			coveredArms[redactionRejectionArmOf(fixture.Level)] = true
		}
	}
	if err := testutil.ValidateRequiredNames(testutil.RequiredNamesManifest{RequiredNames: fixtures.RequiredNames}, names, path); err != nil {
		return nil, fmt.Errorf("api: %s: %w; a corpus that silently loses a case still passes every assertion it still contains", path, err)
	}
	if err := assertEveryRedactionRejectionArmCovered(path, coveredArms); err != nil {
		return nil, err
	}
	return fixtures.Cases, nil
}

// TestHandleSyncRedactionsRejectsInvalidLevelAsJSON drives every request the
// handler refuses before any scan, for a missing or malformed session id or a
// level it does not offer: each answers the schema's 400 as JSON, with the
// exact message and no code.
func TestHandleSyncRedactionsRejectsInvalidLevelAsJSON(t *testing.T) {
	fixtures, err := loadSyncRedactionsValidationFixtures()
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			query := url.Values{}
			if fixture.SessionID != "" {
				query.Set("session_id", fixture.SessionID)
			}
			if fixture.Level != "" {
				query.Set("level", fixture.Level.String())
			}
			request := httptest.NewRequest("GET", defaults.RouteSyncRedactions.String()+"?"+query.Encode(), nil)
			response := httptest.NewRecorder()
			new(syncHandler).handleSyncRedactions(response, request)

			if response.Code != fixture.ExpectedStatus {
				t.Fatalf("%s status = %d, want %d; body: %s", fixture.Name, response.Code, fixture.ExpectedStatus, response.Body.String())
			}
			if got := response.Header().Get(defaults.HeaderContentType); got != defaults.ContentJSON.String() {
				t.Errorf("%s Content-Type = %q, want %q", fixture.Name, got, defaults.ContentJSON.String())
			}
			var payload map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatalf("%s response is not valid JSON: %v; body: %q", fixture.Name, err, response.Body.String())
			}
			if got := payload["error"]; got != fixture.ExpectedError {
				t.Errorf("%s error = %q, want %q", fixture.Name, got, fixture.ExpectedError)
			}
			// A request refused before any scan answers the schema's 400, which
			// carries no code: the code set names why a scan did not finish.
			if code, ok := payload["code"]; ok {
				t.Errorf("%s code = %q, want none on a request refused before any scan", fixture.Name, code)
			}
		})
	}
}
