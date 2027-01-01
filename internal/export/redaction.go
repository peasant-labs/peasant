package export

// Export redaction: what the store holds stays as recorded. Everything
// `peasant export` writes is redacted on the way out with the engine and the
// level publishing uses, unless the caller asks for the full text. A redaction
// that fails refuses the export; it never writes the unredacted form.
//
// The local viewer shows the owner their own data and does not come through
// here.

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/imageclean"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// NewBaselineRedactor builds the engine at the standard level without custom
// patterns. An export that is given no redactor uses it. The export command
// gives the configured one, so custom patterns apply there as they do in a
// publication.
func NewBaselineRedactor() (redact.JSONRedactor, error) {
	engine, err := redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
	if err != nil {
		return nil, fmt.Errorf("export retained evidence: build standard baseline redactor: %w; nothing exported; retry the export", err)
	}
	if engine == nil {
		return nil, fmt.Errorf("export retained evidence: standard baseline redactor unavailable; nothing exported; retry the export")
	}
	return engine, nil
}

// RedactExportRetained rewrites retained payload, kind, and namespace with the
// baseline engine. Stored bytes stay raw; only the egress projection is edited.
// A nil engine with retained records present refuses fail-closed: emitting raw
// stored evidence without redaction is never an export option. Errors name a
// safe module/operation/owned field only, never raw payload bytes, labels, or
// position strings.
func RedactExportRetained(records []schema.RetainedUnknownRecord, redactor redact.JSONRedactor) ([]schema.RetainedUnknownRecord, error) {
	if len(records) == 0 {
		return records, nil
	}
	if redactor == nil {
		return nil, fmt.Errorf("export retained evidence for publication: baseline redactor unavailable with %d retained record(s) present; nothing exported; rebuild the standard baseline engine and retry", len(records))
	}
	out := append([]schema.RetainedUnknownRecord(nil), records...)
	for i := range out {
		kind, namespace, err := redactExportLabels(out[i].Kind, out[i].Namespace, redactor)
		if err != nil {
			return nil, err
		}
		out[i].Kind = kind
		out[i].Namespace = namespace
		payload, err := ingest.RedactRetainedJSON(imageclean.String(out[i].Payload), redactor, 0)
		if err != nil {
			return nil, fmt.Errorf("export retained evidence for publication: baseline redaction failed for retained payload; nothing exported; correct the baseline engine and retry")
		}
		out[i].Payload = payload
	}
	if err := schema.ValidateRetainedUnknown(schema.SessionDetailPayload{RetainedUnknown: out, Diagnostics: &schema.InterpretationDiagnostics{Partial: true}}); err != nil {
		return nil, fmt.Errorf("export retained evidence for publication: redacted evidence failed public validation: %w; nothing exported; re-index the source and retry", err)
	}
	return out, nil
}

func redactExportLabels(kind, namespace string, redactor redact.JSONRedactor) (string, string, error) {
	rewrite := func(text, field string) (string, error) {
		value := redactor.RedactJSON(text)
		result, ok := value.(string)
		if !ok || strings.TrimSpace(result) == "" || !utf8.ValidString(result) {
			return "", fmt.Errorf("export retained evidence for publication: baseline redaction of %s produced an empty, non-string, or invalid label; nothing exported; correct the baseline engine and retry", field)
		}
		return result, nil
	}
	kindOut, err := rewrite(kind, "retained kind")
	if err != nil {
		return "", "", err
	}
	namespaceOut, err := rewrite(namespace, "retained namespace")
	if err != nil {
		return "", "", err
	}
	return kindOut, namespaceOut, nil
}

// ValidateExportPayload checks public limits and the actual final serialized
// detail bytes before anything is exposed or written. Typed validation alone
// cannot catch redaction growth, escaping growth, or aggregate size: the
// emitted bytes are what the cap constrains. The payload is serialized with
// MarshalIndent because that is the exact shape the sessions command writes
// to the target file; validating the compact form would understate the
// emitted bytes.
func ValidateExportPayload(payload *schema.SessionDetailPayload) error {
	if payload == nil {
		return fmt.Errorf("export session: no detail payload was built; nothing exported; re-index the source and retry")
	}
	if err := schema.ValidateSessionDetailPayload(*payload); err != nil {
		return fmt.Errorf("export session: public validation failed: %w; nothing exported; re-index the source and retry", err)
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("export session: serialize validated detail: %w; nothing exported; re-index the source and retry", err)
	}
	if err := schema.ScanRawJSONDocument(encoded, schema.RawJSONPathPolicy{MaxDocumentBytes: defaults.SessionDetailDocumentCapBytes, MaxDocumentDepth: 64}); err != nil {
		return fmt.Errorf("export session: final serialized detail exceeds the public transfer limit: %w; local evidence is unchanged and nothing exported; use a receiver and contract supporting larger transfers when available", err)
	}
	if _, err := schema.DecodeSessionDetailPayloadRaw(encoded); err != nil {
		return fmt.Errorf("export session: final serialized detail failed contract decode: %w; nothing exported; re-index the source and retry", err)
	}
	return nil
}

// applyExportRedaction returns the redacted, validated form of the payload.
// Failure refuses the export with the existing target untouched and stdout
// silent (the caller writes only on nil error).
func applyExportRedaction(payload *schema.SessionDetailPayload, redactor redact.JSONRedactor) (*schema.SessionDetailPayload, error) {
	if payload == nil {
		return nil, fmt.Errorf("export session: no detail payload was built; nothing exported; re-index the source and retry")
	}
	out, err := redactPayload(payload, redactor)
	if err != nil {
		return nil, err
	}
	if err := ValidateExportPayload(out); err != nil {
		return nil, err
	}
	return out, nil
}

// redactPayload redacts every text of the detail, and the retained evidence as
// the JSON it is. The payload it is given is not changed.
func redactPayload(payload *schema.SessionDetailPayload, redactor redact.JSONRedactor) (*schema.SessionDetailPayload, error) {
	retained, err := RedactExportRetained(payload.RetainedUnknown, redactor)
	if err != nil {
		return nil, err
	}
	readable := *payload
	readable.RetainedUnknown = nil
	out, err := push.RedactSessionDetail(readable, redactor, defaults.SessionDetailDocumentCapBytes)
	if err != nil {
		return nil, fmt.Errorf("export session: %w; nothing exported", err)
	}
	out.RetainedUnknown = retained
	return &out, nil
}

// RedactExported returns any other exported value with every text in it
// redacted, for the formats that are not a session detail. what names the
// value in a refusal.
func RedactExported[T any](value T, redactor redact.JSONRedactor, what string) (T, error) {
	redacted, err := push.RedactDocument(value, redactor, what, defaults.SessionDetailDocumentCapBytes)
	if err != nil {
		return redacted, fmt.Errorf("export: %w; nothing exported", err)
	}
	return redacted, nil
}

// RedactAnnotations hides in exported annotations what publishing them hides,
// with the same code. types are the annotation types of the store. The name of
// a type Peasant defines stays, because `peasant annotate import` reads it. The
// name of a type a person defined is text, and is redacted.
func RedactAnnotations(annotations []ExportedAnnotation, types []store.AnnotationTypeRow, redactor redact.JSONRedactor) ([]ExportedAnnotation, error) {
	byName := make(map[string]store.AnnotationTypeRow, len(types))
	for _, row := range types {
		byName[row.TypeID] = row
	}
	redacted := make([]ExportedAnnotation, len(annotations))
	for i, annotation := range annotations {
		kind := byName[annotation.TypeID]
		text, err := push.RedactAnnotationText(push.AnnotationText{
			Value: annotation.Value, Reason: &annotation.Reason, AnnotatorName: annotation.Annotator,
		}, kind.PermissibleValues(), redactor)
		if err != nil {
			return nil, fmt.Errorf("export: %w; nothing exported", err)
		}
		if kind.Origin != schema.OriginSystem {
			if annotation.TypeID, err = RedactExported(annotation.TypeID, redactor, "annotation type"); err != nil {
				return nil, err
			}
		}
		annotation.Value, annotation.Reason, annotation.Annotator = text.Value, *text.Reason, text.AnnotatorName
		redacted[i] = annotation
	}
	return redacted, nil
}
