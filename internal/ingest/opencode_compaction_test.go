package ingest

import (
	_ "embed"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/peasant-labs/schema"
	"gopkg.in/yaml.v3"
)

//go:embed testdata/opencode_compaction.yaml
var openCodeCompactionYAML []byte

//go:embed testdata/opencode_compaction.manifest.yaml
var openCodeCompactionManifestYAML []byte

type openCodeCompactionCase struct {
	Name          string `yaml:"name"`
	Data          string `yaml:"data"`
	ErrorContains string `yaml:"error_contains"`
	Want          struct {
		Completed        bool           `yaml:"completed"`
		Settled          bool           `yaml:"settled"`
		Notice           bool           `yaml:"notice"`
		Native           bool           `yaml:"native"`
		Content          string         `yaml:"content"`
		ContentContains  string         `yaml:"content_contains"`
		KeptText         string         `yaml:"kept_text"`
		KeptMessageCount int            `yaml:"kept_message_count"`
		Origin           string         `yaml:"origin"`
		NoPart           bool           `yaml:"no_part"`
		Forbidden        []string       `yaml:"forbidden"`
		Extra            map[string]any `yaml:"extra"`
	} `yaml:"want"`
}

func loadOpenCodeCompactionCases(t testing.TB) []openCodeCompactionCase {
	t.Helper()
	var document struct {
		Cases []openCodeCompactionCase `yaml:"cases"`
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(openCodeCompactionYAML)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode OpenCode compaction fixture: %v", err)
	}
	var manifest struct {
		RequiredNames []string `yaml:"requiredNames"`
	}
	if err := yaml.Unmarshal(openCodeCompactionManifestYAML, &manifest); err != nil {
		t.Fatalf("decode OpenCode compaction manifest: %v", err)
	}
	present := make(map[string]bool, len(document.Cases))
	for _, testCase := range document.Cases {
		if testCase.Name == "" || present[testCase.Name] {
			t.Fatalf("OpenCode compaction case name %q is empty or repeated", testCase.Name)
		}
		present[testCase.Name] = true
	}
	for _, required := range manifest.RequiredNames {
		if !present[required] {
			t.Fatalf("OpenCode compaction fixture is missing required case %q", required)
		}
	}
	if len(manifest.RequiredNames) != len(document.Cases) {
		t.Fatalf("OpenCode compaction manifest names %d cases but the fixture declares %d; add the new case to the required-name list", len(manifest.RequiredNames), len(document.Cases))
	}
	return document.Cases
}

func assertOpenCodeCompactionContent(t testing.TB, testCase openCodeCompactionCase, content, extra string) {
	t.Helper()
	switch {
	case testCase.Want.ContentContains != "":
		if !strings.Contains(content, testCase.Want.ContentContains) {
			t.Errorf("content %q does not contain %q", content, testCase.Want.ContentContains)
		}
	default:
		if content != testCase.Want.Content {
			t.Errorf("content = %q, want %q", content, testCase.Want.Content)
		}
	}
	for _, forbidden := range testCase.Want.Forbidden {
		if strings.Contains(content, forbidden) || strings.Contains(extra, forbidden) {
			t.Errorf("content %q or extra %q carries forbidden %q", content, extra, forbidden)
		}
	}
}

func openCodeJSONNormalize(t testing.TB, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("normalize extra expectation: %v", err)
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		t.Fatalf("normalize extra expectation: %v", err)
	}
	return normalized
}

func assertOpenCodeCompactionExtra(t testing.TB, testCase openCodeCompactionCase, extra string) {
	t.Helper()
	if len(testCase.Want.Extra) == 0 {
		return
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(extra), &decoded); err != nil {
		t.Fatalf("decode compaction extra %q: %v", extra, err)
	}
	if !openCodeJSONSubset(openCodeJSONNormalize(t, testCase.Want.Extra), openCodeJSONNormalize(t, decoded)) {
		t.Errorf("extra %q does not carry the expected subset %v", extra, testCase.Want.Extra)
	}
}

// openCodeJSONSubset reports whether every value in want appears in got. It
// walks nested objects so a token object is compared field by field without
// naming a member literal.
func openCodeJSONSubset(want, got any) bool {
	switch expected := want.(type) {
	case map[string]any:
		actual, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range expected {
			gotValue, present := actual[key]
			if !present || !openCodeJSONSubset(value, gotValue) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(want, got)
	}
}

// TestOpenCodeCompactionProvenanceDecode proves the provenance decoder accepts
// every current compaction shape without a top-level recent, reads kept text
// from either optional location, and turns a native or empty-summary row into
// a notice without copying the encrypted checkpoint.
func TestOpenCodeCompactionProvenanceDecode(t *testing.T) {
	for _, testCase := range loadOpenCodeCompactionCases(t) {
		t.Run(testCase.Name, func(t *testing.T) {
			if testCase.ErrorContains != "" {
				t.Skip("refusal is enforced by the current projection")
			}
			msg, settled, err := DecodeOpenCodeProvenanceRow(OpenCodeProvenanceRow{
				ID: "msg_comp", SessionID: "ses_compaction", Type: "compaction", TimeCreated: 1000, Data: testCase.Data,
			}, OpenCodeProvenanceScope{SessionID: "ses_compaction", Shape: OpenCodeProvenanceCurrent, ParentNullProven: true})
			if err != nil {
				t.Fatalf("decode compaction: %v", err)
			}
			if settled != testCase.Want.Settled {
				t.Errorf("settled = %t, want %t", settled, testCase.Want.Settled)
			}
			if msg.CompactionCompleted != testCase.Want.Completed {
				t.Errorf("completed = %t, want %t", msg.CompactionCompleted, testCase.Want.Completed)
			}
			if msg.CompactionNotice != testCase.Want.Notice {
				t.Errorf("notice = %t, want %t", msg.CompactionNotice, testCase.Want.Notice)
			}
			if msg.CompactionNative != testCase.Want.Native {
				t.Errorf("native = %t, want %t", msg.CompactionNative, testCase.Want.Native)
			}
			blocks, err := ClassifyOpenCodeMessage(msg, OpenCodeMessageAttribution{Ownership: schema.ContentOwnershipLocal})
			if err != nil {
				t.Fatalf("classify compaction: %v", err)
			}
			if len(blocks) != 1 {
				t.Fatalf("classified %d blocks, want one system block", len(blocks))
			}
			block := blocks[0]
			assertOpenCodeCompactionContent(t, testCase, block.Content, block.Extra)
			if block.Provenance == nil || string(block.Provenance.Origin) != testCase.Want.Origin {
				t.Errorf("provenance origin = %+v, want %q", block.Provenance, testCase.Want.Origin)
			}
			assertOpenCodeCompactionExtra(t, testCase, block.Extra)
		})
	}
}

// TestOpenCodeCompactionProjection proves the managed projection emits the
// same compaction shape: the summary or notice as the message content, kept
// text on the compaction part, and the native marker, model, kept count, cost
// and tokens as the message extra.
func TestOpenCodeCompactionProjection(t *testing.T) {
	for _, testCase := range loadOpenCodeCompactionCases(t) {
		t.Run(testCase.Name, func(t *testing.T) {
			id, err := NewOpenCodeCurrentMessageID("msg_comp")
			if err != nil {
				t.Fatal(err)
			}
			sessionID, err := NewOpenCodeCurrentSessionID("ses_compaction")
			if err != nil {
				t.Fatal(err)
			}
			rowType, err := NewOpenCodeCurrentMessageType("compaction")
			if err != nil {
				t.Fatal(err)
			}
			registry := &openCodeCurrentIdentityRegistry{kinds: make(map[string]string)}
			message, err := normalizeOpenCodeCurrentRow(OpenCodeCurrentMessageRow{
				ID: id, SessionID: sessionID, Type: rowType, TimeCreated: 1000, TimeUpdated: 1000, Data: testCase.Data,
			}, registry)
			if testCase.ErrorContains != "" {
				if err == nil || !strings.Contains(err.Error(), testCase.ErrorContains) {
					t.Fatalf("normalize compaction error = %v, want %q", err, testCase.ErrorContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalize compaction: %v", err)
			}
			var data struct {
				Content string          `json:"content"`
				Extra   json.RawMessage `json:"extra"`
			}
			if err := json.Unmarshal(message.Data, &data); err != nil {
				t.Fatalf("decode projected message: %v", err)
			}
			assertOpenCodeCompactionContent(t, testCase, data.Content, string(data.Extra))
			assertOpenCodeCompactionExtra(t, testCase, string(data.Extra))
			encodedMessage, err := json.Marshal(message)
			if err != nil {
				t.Fatalf("encode projected compaction message: %v", err)
			}
			for _, forbidden := range testCase.Want.Forbidden {
				if strings.Contains(string(encodedMessage), forbidden) {
					t.Errorf("projected message carries forbidden %q: %s", forbidden, encodedMessage)
				}
			}
			if len(testCase.Want.Extra) > 0 {
				// The adapter-owned extra must survive the indexer, not only the
				// projection, because it is what a stored entry carries.
				projection := openCodeCurrentProjection{
					Format:    openCodeCurrentProjectionFormat,
					Version:   openCodeCurrentProjectionVersion,
					SessionID: sessionID.String(),
					Messages:  []openCodeLegacyProjectionMessage{message},
				}
				encoded, err := json.Marshal(projection)
				if err != nil {
					t.Fatalf("encode projected compaction: %v", err)
				}
				indexer := NewOpenCodeIndexer(&OSFileSystem{}, WithOpenCodeFullDepth(true), WithOpenCodeFullContent(true))
				entries, err := indexer.IndexTranscriptBytes(t.Context(), DiscoveredSession{
					SessionID:        SessionID(sessionID.String()),
					Harness:          HarnessOpenCode,
					TranscriptOrigin: TranscriptOriginOpenCodeCurrentSQLite,
				}, encoded)
				if err != nil {
					t.Fatalf("index projected compaction: %v", err)
				}
				found := false
				for _, entry := range entries {
					if entry.Extra == nil {
						continue
					}
					var stored map[string]any
					if err := json.Unmarshal([]byte(*entry.Extra), &stored); err != nil {
						t.Fatalf("decode indexed extra %q: %v", *entry.Extra, err)
					}
					if !openCodeJSONSubset(openCodeJSONNormalize(t, testCase.Want.Extra), openCodeJSONNormalize(t, stored)) {
						t.Errorf("indexed extra %q does not carry the projected native extra %v", *entry.Extra, testCase.Want.Extra)
					}
					found = true
				}
				if !found {
					t.Fatalf("indexed compaction carries no extra; entries=%+v", entries)
				}
			}
			if testCase.Want.NoPart {
				if len(message.Parts) != 0 {
					t.Fatalf("failed compaction carries %d parts, want none", len(message.Parts))
				}
				return
			}
			if len(message.Parts) != 1 {
				t.Fatalf("projected compaction carries %d parts, want one", len(message.Parts))
			}
			var part struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal(message.Parts[0].Data, &part); err != nil {
				t.Fatalf("decode projected compaction part: %v", err)
			}
			if part.Type != openCodeCompactionPartType {
				t.Errorf("part type = %q, want %q", part.Type, openCodeCompactionPartType)
			}
			if part.Content != testCase.Want.KeptText {
				t.Errorf("part kept text = %q, want %q", part.Content, testCase.Want.KeptText)
			}
			if part.Text != strings.TrimSpace(data.Content) {
				t.Errorf("part text = %q, want the message content %q", part.Text, data.Content)
			}
		})
	}
}
