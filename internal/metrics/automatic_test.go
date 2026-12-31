package metrics

import (
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/schema"
)

// TestAutomaticAnnotationsAreOneSet holds the rules to the types a push
// recognizes as automatic. A rule added to one place only would be published,
// or retracted, while automatic annotations are off.
func TestAutomaticAnnotationsAreOneSet(t *testing.T) {
	t.Parallel()
	engine := NewClassifierEngine()
	var rules []string
	for _, rule := range engine.classifiers {
		rules = append(rules, rule.name)
	}
	for _, rule := range engine.entryClassifiers {
		rules = append(rules, rule.name)
	}
	if len(rules) != len(typeAnnotatorNames) {
		t.Errorf("%d rules run and %d types have an annotator", len(rules), len(typeAnnotatorNames))
	}
	for _, rule := range rules {
		// No push sends the session scope at all, so it needs no rule there.
		if want := rule != typeIDSessionScope; defaults.IsAutomaticAnnotation(rule, typeAnnotatorNames[rule], schema.AnnotatorRule) != want {
			t.Errorf("a push reads %s by a rule as automatic: %v, want %v", rule, !want, want)
		}
		if defaults.IsAutomaticAnnotation(rule, "made-up-classifier", schema.AnnotatorRule) || defaults.IsAutomaticAnnotation(rule, typeAnnotatorNames[rule], schema.AnnotatorHuman) {
			t.Errorf("a push reads %s by someone else as automatic", rule)
		}
	}
}

// TestAutomaticAnnotationsSwitch pins that off means no classifier, not one
// without rules: that one would retire every stored annotation.
func TestAutomaticAnnotationsSwitch(t *testing.T) {
	t.Parallel()
	if got := AutomaticAnnotations(nil, nil) != nil; got != defaults.AutomaticAnnotations {
		t.Errorf("a classifier is built: %v, switch: %v", got, defaults.AutomaticAnnotations)
	}
}
