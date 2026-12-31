package defaults

import "github.com/peasant-labs/schema"

// AutomaticAnnotations is the one switch of the rule-based annotations. While
// it is false:
//
//   - harvest, kickstart and the dashboard's sync create none
//   - a push publishes none that village does not hold yet
//   - a push retracts none of those village holds, whatever happened to the
//     local copy; it only replaces their text when redaction changes it
//
// The rules, their types and what is already stored stay. Set it to true to
// turn all of this back.
const AutomaticAnnotations = false

// automaticAnnotations names the rule that writes each type a push may hold on
// village. The fifth type, metadata.session_scope, is not listed because no
// push sends it.
var automaticAnnotations = map[string]string{
	"quality.session_outcome":     "outcome-classifier",
	"quality.user_frustration":    "frustration-classifier",
	"quality.frustration_signal":  "frustration-signal-classifier",
	"quality.resolution_evidence": "resolution-evidence-classifier",
}

// IsAutomaticAnnotation reports whether one of Peasant's own rules made the
// annotation. A person or an agent can use the same types, and an import can
// bring annotations of another tool's rules. Those are not automatic.
func IsAutomaticAnnotation(typeID, annotatorName string, annotatorKind schema.AnnotatorKind) bool {
	name, ok := automaticAnnotations[typeID]
	return ok && annotatorName == name && annotatorKind == schema.AnnotatorRule
}
