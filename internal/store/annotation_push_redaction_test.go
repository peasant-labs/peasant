package store_test

import (
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/redact"
)

// annotationRedaction is a push's redaction with the built-in rules.
func annotationRedaction(t *testing.T) push.AnnotationRedaction {
	t.Helper()
	redactor, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		t.Fatal(err)
	}
	return push.AnnotationRedaction{Redactor: redactor, Sent: push.NewSentAnnotations(defaults.StateDirPath(t.TempDir()))}
}
