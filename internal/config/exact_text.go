package config

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/peasant-labs/redact"
	regexp "github.com/wasilibs/go-re2"
	"gopkg.in/yaml.v3"
)

// exactTextID starts the id of a custom pattern that stands for one exact text a
// person chose to redact in every transcript.
const exactTextID = "always-"

// exactTextReplacement is what readers see in place of such a text.
const exactTextReplacement = "[redacted]"

// ExactText returns the text of a custom pattern that AddExactText made. ok is
// false for a pattern the person wrote themselves.
func (p CustomPattern) ExactText() (text string, ok bool) {
	if !strings.HasPrefix(p.ID, exactTextID) {
		return "", false
	}
	var out strings.Builder
	escaped := false
	for _, char := range p.Pattern {
		if char == '\\' && !escaped {
			escaped = true
			continue
		}
		escaped = false
		out.WriteRune(char)
	}
	text = out.String()
	return text, regexp.QuoteMeta(text) == p.Pattern
}

// longExactText is the length in characters from which only the characters that
// programs often write as an escape are looked for in that form.
const longExactText = 200

// anyForm returns the pattern that a custom pattern is applied with. One that
// stands for an exact text also finds it where it is written with escapes, as in
// a JSON document or in one inside another. The configuration file keeps the
// text as the person knows it.
func (p CustomPattern) anyForm() string {
	text, ok := p.ExactText()
	if !ok {
		return p.Pattern
	}
	short := map[rune]string{'\b': "b", '\f': "f", '\n': "n", '\r': "r", '\t': "t"}
	long := utf8.RuneCountInString(text) > longExactText
	var out strings.Builder
	for _, char := range text {
		plain := regexp.QuoteMeta(string(char))
		units := utf16.Encode([]rune{char})
		escaped := ""
		for _, unit := range units {
			escaped += fmt.Sprintf(`\\+u(?i:%04x)`, unit)
		}
		switch {
		case char == '\\':
			fmt.Fprintf(&out, `(?:\\+(?:u(?i:005c))?)`)
		case char == '"' || char == '/':
			fmt.Fprintf(&out, `(?:\\*%s|%s)`, plain, escaped)
		case short[char] != "":
			fmt.Fprintf(&out, `(?:%s|\\+%s|%s)`, plain, short[char], escaped)
		case long && char < utf8.RuneSelf && (unicode.IsLetter(char) || unicode.IsDigit(char) || char == ' '):
			out.WriteString(plain)
		default:
			fmt.Fprintf(&out, `(?:%s|%s)`, plain, escaped)
		}
	}
	return out.String()
}

// IsExactText reports whether a pattern, as CustomPatternsToUserPatterns returns
// it, redacts exactly this text in every transcript.
func IsExactText(pattern redact.UserPattern, text string) bool {
	return strings.HasPrefix(pattern.ID, exactTextID) && CustomPattern{ID: pattern.ID, Pattern: regexp.QuoteMeta(text)}.anyForm() == pattern.Pattern
}

// WithExactText returns patterns with one that redacts text, or patterns as they
// are when they do that already.
func WithExactText(patterns []CustomPattern, text string) []CustomPattern {
	used := map[string]bool{}
	for _, pattern := range patterns {
		if saved, ok := pattern.ExactText(); ok && saved == text {
			return patterns
		}
		used[pattern.ID] = true
	}
	added := CustomPattern{Category: CategoryPII, Pattern: regexp.QuoteMeta(text), Replacement: exactTextReplacement}
	for n := 1; added.ID == "" || used[added.ID]; n++ {
		added.ID = fmt.Sprintf("%s%d", exactTextID, n)
	}
	return append(slices.Clone(patterns), added)
}

// AddExactText saves text in the configuration file at path as a pattern that
// redacts it in every transcript from now on, and returns the configuration as
// saved. A text that is there already is not added again. Nothing else in the
// file changes.
func AddExactText(ctx context.Context, path, text string, deadline time.Time) (*Config, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("save a text to redact in every transcript: the text is blank; nothing was changed")
	}
	file, err := OpenConfigFile(path, deadline)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, document, current, err := file.Read(ctx)
	if err != nil {
		return nil, err
	}
	with := WithExactText(current.Redaction.CustomPatterns, text)
	if len(with) == len(current.Redaction.CustomPatterns) {
		return current, nil
	}
	pattern := with[len(with)-1]
	var node yaml.Node
	if err := node.Encode(pattern); err != nil {
		return nil, fmt.Errorf("save a text to redact in every transcript: %w; nothing was changed", err)
	}
	root, err := documentRoot(document)
	if err != nil {
		return nil, err
	}
	redaction, err := childOf(root, "redaction", yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	patterns, err := childOf(redaction, "custom_patterns", yaml.SequenceNode)
	if err != nil {
		return nil, err
	}
	patterns.Style = 0
	patterns.Content = append(patterns.Content, &node)
	updated, err := yaml.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("save a text to redact in every transcript: %w; nothing was changed", err)
	}
	saved, err := Parse(updated)
	if err != nil {
		return nil, err
	}
	if err := file.Swap(data, updated); err != nil {
		return nil, err
	}
	return saved, nil
}

// documentRoot returns the mapping of a configuration document, and makes one
// for an empty file.
func documentRoot(document *yaml.Node) (*yaml.Node, error) {
	if document.Kind == 0 || len(document.Content) == 0 {
		document.Kind = yaml.DocumentNode
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	root := document.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		*root = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("the configuration file is not a list of settings; nothing was changed")
	}
	return root, nil
}

func childOf(mapping *yaml.Node, key string, kind yaml.Kind) (*yaml.Node, error) {
	index := -1
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			index = i + 1
		}
	}
	tag := map[yaml.Kind]string{yaml.MappingNode: "!!map", yaml.SequenceNode: "!!seq"}[kind]
	if index < 0 {
		child := &yaml.Node{Kind: kind, Tag: tag}
		mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, child)
		return child, nil
	}
	child := mapping.Content[index]
	if child.Kind == yaml.ScalarNode && child.Tag == "!!null" {
		*child = yaml.Node{Kind: kind, Tag: tag}
	}
	if child.Kind != kind {
		return nil, fmt.Errorf("the setting %q in the configuration file has another form than expected; nothing was changed", key)
	}
	return child, nil
}
