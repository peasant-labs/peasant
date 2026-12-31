package privacyreview_test

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// textMembersPath is a fixture of the redactor.
const textMembersPath = "../redactchoice/testdata/text_members.manifest.yaml"

// textMembers are the members of a published document that hold a text of the
// session. The list is that of the redactor, which a test holds against the
// published schema.
func textMembers(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(textMembersPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := testutil.DecodeRequiredNamesManifest(raw, "text members")
	if err != nil {
		t.Fatal(err)
	}
	members := map[string]bool{}
	for _, name := range manifest.RequiredNames {
		members[name] = true
	}
	return members
}

// eachPublished calls visit for every member name and every string of what is
// published.
func eachPublished(t *testing.T, publication *push.Publication, visit func(member, text string)) {
	t.Helper()
	request, err := json.Marshal(publication.Request)
	if err != nil {
		t.Fatal(err)
	}
	var walk func(member string, value any)
	walk = func(member string, value any) {
		switch v := value.(type) {
		case string:
			visit(member, v)
		case []any:
			for _, one := range v {
				walk(member, one)
			}
		case map[string]any:
			for name, one := range v {
				if redactchoice.HoldsText(name) {
					walk(name, one)
				}
			}
		}
	}
	for _, raw := range [][]byte{request, publication.Transcript} {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		walk("", value)
	}
}

// withoutMarks replaces the marks that stand for something redacted.
var withoutMarks = strings.NewReplacer(redactchoice.TextPlaceholder, "¤", redactchoice.ImagePlaceholder, "¤")

// saidIn returns the texts of the session in what is published, without the
// marks of what was redacted. Of a document in extra only the values count.
func saidIn(t *testing.T, members map[string]bool, publication *push.Publication) []string {
	t.Helper()
	var texts []string
	eachPublished(t, publication, func(member, text string) {
		if !members[member] || strings.TrimPrefix(text, "project-") == string(testutil.TestProjectHash)[:12] {
			return // the project is named by a part of its digest
		}
		var document map[string]any
		if member == "extra" && json.Unmarshal([]byte(text), &document) == nil {
			delete(document, "model_id")
			for _, inner := range recorded(document) {
				texts = append(texts, withoutMarks.Replace(inner))
			}
			return
		}
		texts = append(texts, withoutMarks.Replace(text))
	})
	return texts
}

// recorded returns the texts of a document that a program recorded beside a
// message: its values, and the names that are none of Peasant's.
func recorded(value any) (texts []string) {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []any:
		for _, inner := range v {
			texts = append(texts, recorded(inner)...)
		}
	case map[string]any:
		for name, inner := range v {
			if !redactchoice.IsContractName(name) {
				texts = append(texts, name)
			}
			texts = append(texts, recorded(inner)...)
		}
	}
	return texts
}

// TestEveryWordCanBeRedacted redacts each member name, each value and each
// letter of a publication, once as a person's choice and once in the settings.
// It must stay a publication, and must not say the word.
func TestEveryWordCanBeRedacted(t *testing.T) {
	t.Parallel()
	w := newWorld(t, []message{
		{Role: schema.RoleUser, Text: "look into /srv/tools, 47 times"},
		{Role: schema.RoleAssistant, Text: "a private user", Tool: "Bash", Call: "call-1", Input: `{"command":"cat x\ty","n":47,"ok":true}`, Output: "null", Extra: `{"model_id":"claude-fake-1","note":"a user, 47","n":0.47,"id":"text"}`},
	})
	if _, err := w.service.Start(t.Context(), reviewedSession); err != nil {
		t.Fatal(err)
	}
	reviewed, err := push.LoadReviewedCopy(t.Context(), w.db, reviewedSession, false)
	if err != nil {
		t.Fatal(err)
	}
	build := func(word string, chosen bool) (*push.Publication, error) {
		source := push.PublicationSource{Input: reviewed.Input, Detail: reviewed.Detail, Emit: defaults.PublishSchemaVersion}
		var patterns []redact.UserPattern
		if word != "" && chosen {
			key := w.db.RedactionKey()
			source.Input.Choices = redactchoice.Set{Key: key, Redact: []redactchoice.Text{key.Text(word, false)}}
		} else if word != "" {
			if patterns, err = config.CustomPatternsToUserPatterns(config.WithExactText(nil, word)); err != nil {
				t.Fatal(err)
			}
		}
		if source.Redactor, err = redact.NewRedactor(redact.Standard, patterns, redact.XDGPaths{}); err != nil {
			t.Fatal(err)
		}
		return push.BuildPublication(t.Context(), source)
	}
	plain, err := build("", true)
	if err != nil {
		t.Fatal(err)
	}
	words := map[string]bool{}
	eachPublished(t, plain, func(member, text string) {
		words[member], words[text] = true, true
		for _, char := range text {
			words[string(char)] = true
		}
	})
	members := textMembers(t)
	for _, word := range slices.Sorted(maps.Keys(words)) {
		if strings.TrimSpace(word) == "" {
			continue
		}
		for _, chosen := range []bool{true, false} {
			publication, err := build(word, chosen)
			if err != nil {
				t.Errorf("with %q redacted (a choice: %t) nothing can be published: %v", word, chosen, err)
				continue
			}
			for _, text := range saidIn(t, members, publication) {
				if says(text, word) {
					t.Errorf("with %q redacted (a choice: %t) this is sent: %q", word, chosen, text)
				}
			}
		}
	}
}
