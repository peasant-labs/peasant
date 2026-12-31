package redactchoice_test

import (
	_ "embed"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

//go:embed testdata/text_members.manifest.yaml
var textMembersYAML []byte

// TestEveryPublishedMemberIsKnown reads the published schema. A member with a
// closed set of words, a pattern or a format is never a text of the session, and
// a new member has to be put on one side.
func TestEveryPublishedMemberIsKnown(t *testing.T) {
	t.Parallel()
	texts, err := testutil.DecodeRequiredNamesManifest(textMembersYAML, "text members")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(schema.VillageAPISpecJSON(), &spec); err != nil {
		t.Fatal(err)
	}
	// constrained says of each string member whether the schema restricts it.
	constrained, seen := map[string]bool{}, map[string]bool{}
	var walk func(node map[string]any, member string)
	walk = func(node map[string]any, member string) {
		if ref, ok := node["$ref"].(string); ok {
			name := ref[strings.LastIndex(ref, "/")+1:]
			node = spec.Components.Schemas[name]
			if key := name + " " + member; node == nil || seen[key] {
				return
			} else {
				seen[key] = true
			}
		}
		for _, kind := range []string{"anyOf", "oneOf", "allOf"} {
			list, _ := node[kind].([]any)
			for _, one := range list {
				walk(one.(map[string]any), member)
			}
		}
		if items, ok := node["items"].(map[string]any); ok {
			walk(items, member)
		}
		raw, _ := json.Marshal(node["type"])
		if member != "" && strings.Contains(string(raw), `"string"`) {
			is := false
			for _, rule := range []string{"enum", "const", "pattern", "format"} {
				_, has := node[rule]
				is = is || has
			}
			constrained[member] = constrained[member] || is
		}
		properties, _ := node["properties"].(map[string]any)
		for name, one := range properties {
			// Which program published it and what it cost hold no text at all.
			if name != "client" && name != "cost" {
				walk(one.(map[string]any), name)
			}
		}
	}
	for _, root := range []string{"SchemaAuthoritativePublishRequest", "SchemaTranscriptContent"} {
		if spec.Components.Schemas[root] == nil {
			t.Fatalf("the published schema has no %s", root)
		}
		walk(map[string]any{"$ref": "#/components/schemas/" + root}, "")
	}
	var found []string
	for _, member := range slices.Sorted(maps.Keys(constrained)) {
		text := redactchoice.IsText(member, "word")
		if constrained[member] && text {
			t.Errorf("the schema restricts %q, and a person could redact in it", member)
		}
		if text {
			found = append(found, member)
		}
	}
	if err := testutil.ValidateRequiredNames(texts, found, "text members"); err != nil {
		t.Error(err)
	}
}
