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

// schemaNode is what the test reads of a part of the published schema.
type schemaNode struct {
	Ref        string                 `json:"$ref"`
	AnyOf      []schemaNode           `json:"anyOf"`
	OneOf      []schemaNode           `json:"oneOf"`
	AllOf      []schemaNode           `json:"allOf"`
	Items      *schemaNode            `json:"items"`
	Properties map[string]*schemaNode `json:"properties"`
	Type       json.RawMessage        `json:"type"`
	Enum       json.RawMessage        `json:"enum"`
	Const      json.RawMessage        `json:"const"`
	Pattern    string                 `json:"pattern"`
	Format     string                 `json:"format"`
}

func (n schemaNode) isString() bool { return strings.Contains(string(n.Type), `"string"`) }

func (n schemaNode) constrained() bool {
	return len(n.Enum)+len(n.Const)+len(n.Pattern)+len(n.Format) > 0
}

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
			Schemas map[string]*schemaNode `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(schema.VillageAPISpecJSON(), &spec); err != nil {
		t.Fatal(err)
	}
	// constrained says of each string member whether the schema restricts it.
	constrained, seen := map[string]bool{}, map[string]bool{}
	var walk func(node *schemaNode, member string)
	walk = func(node *schemaNode, member string) {
		if node.Ref != "" {
			name := node.Ref[strings.LastIndex(node.Ref, "/")+1:]
			node = spec.Components.Schemas[name]
			key := name + " " + member
			if node == nil || seen[key] {
				return
			}
			seen[key] = true
		}
		for _, one := range slices.Concat(node.AnyOf, node.OneOf, node.AllOf) {
			walk(&one, member)
		}
		if node.Items != nil {
			walk(node.Items, member)
		}
		if member != "" && node.isString() {
			constrained[member] = constrained[member] || node.constrained()
		}
		for name, one := range node.Properties {
			if redactchoice.HoldsText(name) {
				walk(one, name)
			}
		}
	}
	for _, root := range []string{"SchemaAuthoritativePublishRequest", "SchemaTranscriptContent"} {
		if spec.Components.Schemas[root] == nil {
			t.Fatalf("the published schema has no %s", root)
		}
		walk(spec.Components.Schemas[root], "")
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
