package metrics

import (
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
)

// AutomaticAnnotations is the classifier of every import: the rules of this
// package while defaults.AutomaticAnnotations is on, and none while it is off.
//
// Off means no classifier at all. A classifier with no rules would count each
// annotation it does not write again as obsolete, and retire it.
func AutomaticAnnotations(metricsStore ingest.MetricsStore, annotationStore ingest.AnnotationStore) ingest.SessionClassifier {
	if !defaults.AutomaticAnnotations {
		return nil
	}
	return NewClassifierAnnotator(metricsStore, annotationStore)
}
