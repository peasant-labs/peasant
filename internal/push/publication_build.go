package push

import (
	"context"
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/title"
	"github.com/peasant-labs/schema"
)

// PublicationSource is everything the two uploaded parts of one session are
// built from. Input and Detail come from LoadPublicationInput, and Input has
// passed ValidatePublicationInput.
type PublicationSource struct {
	Input  ingest.PublicationInputBundle
	Detail *schema.SessionDetailPayload
	Emit   schema.PushContractVersion
	Fields config.PushFieldVisibility
	// Redactor is required: nothing is built without one.
	Redactor ingest.TextRedactor
	// Titles is the title pipeline, or nil for the default one.
	Titles title.Pipeline
	// License returns the license to send, or "" to send none. It runs after
	// the transcript is built. Nil sends none.
	License func() (schema.License, error)
}

// Publication is one session as `village push` sends it: redacted, mapped and
// validated, and not sent.
type Publication struct {
	// Metadata is the session's metadata after redaction.
	Metadata ingest.UnifiedMetadata
	// Scan names the receiver capabilities the transcript requires.
	Scan PublicationScan
	// Request is the metadata part of the upload.
	Request schema.AuthoritativePublishRequest
	// Transcript is the transcript part of the upload, byte for byte.
	Transcript []byte
}

// publicationObserver times the steps of a build. Its zero value watches
// nothing.
type publicationObserver struct {
	stage    func(perf.StageID)
	redacted func(time.Duration)
}

func (o publicationObserver) next(stage perf.StageID) {
	if o.stage != nil {
		o.stage(stage)
	}
}

// BuildPublication builds what publishing the session would send, and sends
// nothing. The upload builds through the same steps, so a check that reads the
// result reads what leaves the computer.
func BuildPublication(ctx context.Context, source PublicationSource) (*Publication, error) {
	return buildPublication(ctx, source, publicationObserver{})
}

func buildPublication(ctx context.Context, source PublicationSource, observer publicationObserver) (*Publication, error) {
	if source.Redactor == nil {
		return nil, fmt.Errorf("build the publication of a session: no redactor was given; nothing was built or uploaded; build one with redact.NewRedactor and retry")
	}
	input := source.Input
	meta := input.Metadata
	redactor, err := publicationRedactor(source)
	if err != nil {
		return nil, err
	}
	// A pass over a large session takes a while and cannot be interrupted, so an
	// ended run or a stopped session is noticed between the passes.
	ended := func() error {
		if ctx.Err() == nil {
			return nil
		}
		return fmt.Errorf("prepare the session for publication: %w; nothing was sent", ctx.Err())
	}

	// Safety-net redaction: re-redact metadata before upload.
	// This catches sessions ingested before redaction was added or with minimal level.
	// The redactor is never nil: NewPipeline and this function refuse one.
	//
	// Coarse redaction stages share the recorder with combined redaction metrics.
	observer.next(perf.StagePushSessionRedact)
	redactStart := time.Now()
	redacted := redactor.RedactMetadata(&meta)
	if observer.redacted != nil {
		observer.redacted(time.Since(redactStart))
	}
	meta = *redacted
	if err := ended(); err != nil {
		return nil, err
	}

	observer.next(perf.StagePushSessionLoad)

	// Redact them ONCE, here, before anything can attach them to a request.
	//
	// The entries are the transcript's text: contentPreview, toolInput and
	// toolOutput are what was recorded. They reach the wire TWICE - through the
	// transcript part below, and through PublishRequest.Entries in the metadata
	// part - and only the transcript part was ever redacted, so a publish carried
	// the recorded text verbatim in the part beside it. Redacting at the point
	// they are READ rather than at each point they are USED is what makes that
	// unrepeatable: a consumer added later cannot get the unredacted ones,
	// because after this line they do not exist.
	//
	// Like the coherent bundle read, redaction fails closed. A
	// redaction that cannot be completed must stop the session, not publish what
	// it failed to redact.
	//
	// WHY THIS STAYS, even though both published parts now redact themselves as
	// assembled documents and so cover the entries twice over.
	//
	// It defends what document-level redaction cannot: a consumer of `entries`
	// that is not one of those parts, or a part somebody forgets to redact. Both
	// observed leaks were exactly that - transcript text reaching the wire
	// through a route whose author was not thinking about redaction. Document
	// redaction fixes a route once it exists; this makes the unredacted values
	// unavailable to write the route with in the first place.
	//
	// The guarantee is scoped to THIS FUNCTION: `entries` holds the redacted
	// slice, and nothing below this line may read input.Entries.
	//
	// No measurement is quoted here on purpose. This comment used to say deleting
	// the call was green across the whole module. That was true when measured and
	// FALSE by the end of the same round, because the fail-closed guard added
	// afterwards reads this call - and the sentence went stale in the exact way
	// the sentences this work spent two rounds correcting did. The decision is
	// durable; a measurement of the suite at one moment is not, so the suite is
	// where it now lives: suppressing this call fails
	// TestPipeline_RedactionFailureStopsTheSessionInsteadOfPublishing, which
	// re-runs on every change instead of aging in a comment.
	observer.next(perf.StagePushSessionRedact)
	source.Input.Entries, source.Detail = takeRedactedImages(redactor, input.Entries, source.Detail)
	entries, err := RedactEntries(redactor, source.Input.Entries)
	if err != nil {
		return nil, err
	}
	if err := ended(); err != nil {
		return nil, err
	}

	observer.next(perf.StagePushPayloadBuild)

	// The committed input already pairs current metadata with its hydrated
	// detail. Apply publication consent without re-reading the active generation.
	content, err := BuildPublishTranscriptContent(source.Detail, &meta, entries, source.Emit, source.Fields, input.SessionOrigin, input.UnreadParts)
	if err != nil {
		return nil, fmt.Errorf("build structured content: %w: %w", ErrInvalidPublishBody, err)
	}
	if err := ended(); err != nil {
		return nil, err
	}

	var license schema.License
	if source.License != nil {
		if license, err = source.License(); err != nil {
			return nil, err
		}
	}

	publishJSON, err := MapMetadata(MapOptions{
		Meta:          &meta,
		Metrics:       input.Quality,
		Entries:       entries,
		Associations:  input.Associations,
		License:       license,
		Fields:        source.Fields.Resolve(),
		TitlePipeline: source.Titles,
		// The metadata part is redacted as an assembled DOCUMENT, the way the
		// transcript part always has been. Per-source redaction historically
		// missed user-derived quality fields attached from the store. MapMetadata
		// first canonicalizes the title, then applies whole-document rules to it
		// and every other assembled field.
		Redactor: redactor,
	})
	if err != nil {
		return nil, fmt.Errorf("map metadata: %w", err)
	}
	if err := ended(); err != nil {
		return nil, err
	}

	// Derive the receiver capabilities this durable payload requires BEFORE
	// anything can be uploaded. The scan is local (no network) and validates the
	// exact content that will be uploaded; it neither consults nor caches any
	// receiver's support, so it can never refuse for a receiver it did not query.
	scan, err := ScanPublication(content)
	if err != nil {
		return nil, fmt.Errorf("session %s: %w: %w", input.Metadata.SessionID, ErrInvalidPublishBody, err)
	}
	if err := ended(); err != nil {
		return nil, err
	}
	transcriptBytes, err := marshalBuiltTranscriptContent(content, redactor)
	if err != nil {
		return nil, fmt.Errorf("build structured content: %w", err)
	}
	if err := ended(); err != nil {
		return nil, err
	}

	// Client-side schema pre-flight. Validate the mapped
	// PublishRequest body against the SAME generated publish-request schema the
	// village vendors + enforces, so a body missing the required model object /
	// model.harness / model.model is rejected HERE — before any upload — with an
	// actionable error, rather than incurring a doomed round-trip that the village
	// answers with a 422. The village remains the authority; this is pre-flight.
	// (Single current contract version; the multi-version compatibility matrix is
	// contract.) This is part of the shared pre-flight both real-push and --dry-run
	// run, so a dry-run surfaces the same rejection.
	request, err := buildAuthoritativeRequest(publishJSON, transcriptBytes)
	if err != nil {
		return nil, fmt.Errorf("session %s: %w: %w", input.Metadata.SessionID, ErrInvalidPublishBody, err)
	}
	if err := verifyChoices(redactor, publishJSON, transcriptBytes); err != nil {
		return nil, fmt.Errorf("session %s: %w; nothing was sent", input.Metadata.SessionID, err)
	}
	return &Publication{Metadata: meta, Scan: scan, Request: request, Transcript: transcriptBytes}, nil
}

// publicationRedactor is the redactor of the source, with what the person chose
// for the session applied.
func publicationRedactor(source PublicationSource) (ingest.TextRedactor, error) {
	redactor, err := redactchoice.NewRedactor(source.Redactor, source.Input.Choices)
	if err != nil && source.Input.Choices.Empty() {
		return source.Redactor, nil // it has no rules that could be looked into
	}
	return redactor, err
}

// verifyChoices reads the finished parts and refuses them when one still holds
// something the person redacted.
func verifyChoices(redactor ingest.TextRedactor, parts ...[]byte) error {
	chosen, ok := redactor.(*redactchoice.Redactor)
	if !ok {
		return nil
	}
	for _, part := range parts {
		if err := chosen.Verify(part); err != nil {
			return err
		}
	}
	return nil
}

// PublicationTitle returns the redacted title of a session whose publication
// may be refused, so a refusal can name the session. It returns "" when the
// session has no title, or none that is safe to show.
func PublicationTitle(source PublicationSource) string {
	quality := source.Input.Quality
	if source.Redactor == nil || quality == nil || quality.TitleGenerated == nil {
		return ""
	}
	redactor, err := publicationRedactor(source)
	if err != nil {
		return ""
	}
	text, err := publishedTitle(source.Titles, redactor.RedactMetadata(&source.Input.Metadata), *quality.TitleGenerated)
	if err != nil {
		return ""
	}
	redacted, _ := redactor.RedactJSON(text).(string)
	return redacted
}
