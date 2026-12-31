package push

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/imageclean"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/perf"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// BuildTranscriptContent builds the versioned, structured push wire body (D2):
// a TranscriptContent envelope wrapping the SessionDetailPayload produced by the
// SAME builder the local dashboard uses (internal/transcript). Raw session-level
// identity is privacy-normalized first, so the shape matches the local viewer
// without bypassing publication field consent.
//
// Content comes from indexed entries rather than raw provider files. Stored
// entries are not redacted during ingest, so the production pipeline must pass
// the output of RedactEntries here before publication. Any user-facing summary
// must describe this as best-effort detection of known patterns; see
// config.RedactionScopeSentence.
//
// emit is the negotiated push-contract version: normally
// defaults.PublishSchemaVersion, but the village's current version when the CLI
// downgrade-emits (CLI-ahead). The envelope's ContractVersion and the embedded
// SessionDetailPayload.SchemaVersion are both stamped from emit in lockstep
// (envelope wins on any future disagreement; see schema.TranscriptContent).
func BuildTranscriptContent(meta *ingest.UnifiedMetadata, entries []schema.SessionEntry, emit schema.PushContractVersion, fields config.PushFieldVisibility, origin sessionorigin.Origin) schema.TranscriptContent {
	content, _ := BuildTranscriptContentValidated(meta, entries, emit, fields, origin)
	return content
}

// BuildTranscriptContentValidated builds content through the producer trust
// boundary and returns attribution failures to outward-facing callers.
//
// origin is the session's stored origin, a push CALL OPTION read from
// sessions.session_origin rather than from the metadata document, which is an
// alias to the external contract module and is not Peasant's to extend.
func BuildTranscriptContentValidated(meta *ingest.UnifiedMetadata, entries []schema.SessionEntry, emit schema.PushContractVersion, fields config.PushFieldVisibility, origin sessionorigin.Origin) (schema.TranscriptContent, error) {
	session := metadataToSession(meta, fields)
	projection, err := transcript.EntriesToProjectionValidated(entries, transcript.ProjectionOptions{Harness: meta.ModelHarness})
	if err != nil {
		return schema.TranscriptContent{}, err
	}
	payload, err := transcript.SessionToDetailValidatedWithProjection(session, projection)
	if err != nil {
		return schema.TranscriptContent{}, err
	}
	publishDetailImages(payload)
	payload.SchemaVersion = emit
	// Peasant ALWAYS declares, for all three stored values, and never refuses a
	// session on account of its origin. The stored menu and the wire menu are
	// the same three tokens, so there is no mapping step and no case where the
	// field is deliberately dropped; a published document carrying no origin can
	// only come from a build older than this one.
	//
	// It is NOT gated by push field visibility: origin names no person, path,
	// host, or repository, so gating it would defeat grouping at the server for
	// no privacy gain. It carries no per-field redaction handling either — the
	// assembled document is redacted whole (marshalBuiltTranscriptContent), which
	// is what covers a field nobody remembered to add a rule for.
	payload.SessionOrigin = declaredOrigin(origin)

	return schema.TranscriptContent{
		ContractVersion: emit,
		Kind:            schema.ContentKindSessionDetail,
		SessionDetail:   payload,
	}, nil
}

// BuildPublishTranscriptContent applies consent to the already-hydrated
// committed detail. Metadata and detail were selected together by the store;
// this function does no I/O and never selects a newer generation. Legacy inputs
// have no managed detail and use the preserved entries builder instead.
func BuildPublishTranscriptContent(
	committedDetail *schema.SessionDetailPayload,
	meta *ingest.UnifiedMetadata,
	entries []schema.SessionEntry,
	emit schema.PushContractVersion,
	fields config.PushFieldVisibility,
	origin sessionorigin.Origin,
	unreadParts int,
) (schema.TranscriptContent, error) {
	if committedDetail == nil {
		content, err := BuildTranscriptContentValidated(meta, entries, emit, fields, origin)
		if err == nil {
			markUnreadParts(content.SessionDetail, unreadParts)
			mirrorInterpretationDiagnostics(meta, content.SessionDetail)
		}
		return content, err
	}
	detail := cloneSessionDetail(committedDetail)
	markUnreadParts(&detail, unreadParts)
	publishDetailImages(&detail)
	applyPublishConsentOverlay(&detail, meta, fields)
	mirrorInterpretationDiagnostics(meta, &detail)
	return BuildTranscriptContentFromDetail(&detail, emit, origin), nil
}

// markUnreadParts states on the published detail that peasant did not read all
// of the session. diagnostics.partial is the mark the contract has for it; the
// contract has no field for the place or the count, so the review states the
// count before the person publishes.
func markUnreadParts(detail *schema.SessionDetailPayload, unreadParts int) {
	if unreadParts > 0 {
		detail.Diagnostics = &schema.InterpretationDiagnostics{Partial: true}
	}
}

// Only the built, selected content may supply interpretation partial state.
// Capture metadata may also describe older omission placeholders, so absence
// of detail diagnostics must not clear an existing omission indication.
func mirrorInterpretationDiagnostics(meta *ingest.UnifiedMetadata, detail *schema.SessionDetailPayload) {
	if meta != nil && detail != nil && detail.Diagnostics != nil {
		partial := detail.Diagnostics.Partial
		meta.Diagnostics.Partial = &partial
	}
}

// applyPublishConsentOverlay applies the publication field-consent gates to a
// hydrated durable detail.
//
// The snapshot boundary carries the session's stored identity — working
// directory, branch, remote and project — without the consent gates the legacy
// entries builder applies, so this overlay is the one place those gates are
// applied. It uses the SAME post-safety-net capture metadata the metadata part
// uses, so the two published parts cannot disagree about what the user chose to
// send. The gates are the legacy builder's: the repository label wins over the
// filesystem path, and the path is withheld whenever a label went out or the
// project-path field is hidden.
//
// Counts and graph identity are NOT recomputed. turnCount and toolCallCount
// stay the durable producer-folded mirrors (never len(Turns)), and the graph
// members, turns, native metadata, earlier history and provenance are the
// durable detail exactly as validated.
func applyPublishConsentOverlay(detail *schema.SessionDetailPayload, meta *ingest.UnifiedMetadata, fields config.PushFieldVisibility) {
	if detail == nil || meta == nil {
		return
	}
	resolved := fields.Resolve()
	project := privacySafeProjectLabel(string(meta.Project.Hash))
	label, sentLabel := projectWireLabel(meta, resolved)
	if sentLabel {
		project = label
	}
	detail.Project = project
	// The snapshot carries the recorded working directory; the overlay only
	// decides whether it may go out, never what it is.
	snapshotWorkingDirectory := detail.WorkingDirectory
	detail.WorkingDirectory = ""
	if !sentLabel && resolved.ProjectPath {
		detail.WorkingDirectory = snapshotWorkingDirectory
	}
	if !resolved.GitBranch {
		detail.GitBranch = ""
	}
	if !resolved.GitRemote {
		detail.GitRemote = ""
	}
	// The snapshot boundary does not carry the capture's token and duration
	// totals, so they are copied from the same capture metadata the metadata
	// part is built from. The detail's own counts are left alone.
	//
	// Pi is the exception for the TOKEN mirrors only: its validated detail
	// already derives them from per-turn usage (and deliberately zeroes them
	// when no usage exists), so copying the capture totals here would contradict
	// the harness mirror that SessionToDetailValidated just enforced. Duration
	// has no usage-derived equivalent in that mirror, so it is copied for every
	// harness; leaving it inside the exception silently published a zero
	// duration for a capture that recorded one.
	if detail.Harness != schema.HarnessPi {
		detail.TokensIn = meta.Stats.TokensIn
		detail.TokensOut = meta.Stats.TokensOut
		detail.TotalTokens = meta.Stats.TokensIn + meta.Stats.TokensOut
	}
	detail.DurationMins = (time.Duration(meta.Stats.DurationMs) * time.Millisecond).Minutes()
	detail.Source = "imported"
	detail.Status = "local"
}

// BuildTranscriptContentFromDetail wraps an already-validated detail payload
// in the versioned push envelope. It is the publication half of the single
// durable payload-construction boundary shared with detail reads and export:
// the detail comes from the snapshot boundary (hydration through serialization
// under the shared lock), and this constructor only stamps the negotiated
// emit contract version and the stored origin declaration. Redaction,
// capability negotiation and upload remain with the publish path that calls
// it; this function performs no network access and mutates no store.
func BuildTranscriptContentFromDetail(detail *schema.SessionDetailPayload, emit schema.PushContractVersion, origin sessionorigin.Origin) schema.TranscriptContent {
	if detail != nil {
		detail.SchemaVersion = emit
		detail.SessionOrigin = declaredOrigin(origin)
	}
	return schema.TranscriptContent{
		ContractVersion: emit,
		Kind:            schema.ContentKindSessionDetail,
		SessionDetail:   detail,
	}
}

// RedactEntries returns the stored entries with every string value redacted at
// the level the push applies.
//
// A publish is multipart: both the transcript envelope and metadata entries can
// carry transcript text. Redacting entries once at the pipeline read boundary
// gives both parts the same bytes and ensures newly added string fields pass
// through the same RedactJSON rules as `peasant redact`.
//
// Applying it twice is a no-op AT THE OFFERED LEVELS, so feeding both consumers
// from one redaction is safe: the canonical placeholders match no rule at
// minimal or standard. It is NOT idempotent at maximum, where the identifier
// anonymiser renames what the first pass already renamed (id1 becomes id2), so
// the two parts of one publish would carry different names for the same symbol.
// Maximum is refused by a single static row in internal/config, so no push runs
// there today - but this function takes a redact.JSONRedactor at any level, and
// the qualification is the difference between a safe assumption and a lucky one.
//
// It fails closed: redact.RedactJSONDocBytes
// returns its input UNCHANGED when the round trip fails, so routing through it
// alone would hand back the unredacted originals with no error and no way for a
// caller to tell. redactJSONDocumentWithInputCap repeats the round trip keeping the errors,
// and both outward seams use it.
//
// A nil redactor leaves the entries as recorded, the same explicit-choice
// convention marshalTranscriptContent uses; every production push builds one.
func RedactEntries(redactor redact.JSONRedactor, entries []schema.SessionEntry) ([]schema.SessionEntry, error) {
	return RedactEntriesWithInputCap(redactor, entries, defaults.PushRedactionInputCapBytes)
}

// RedactEntriesWithInputCap is RedactEntries with the redaction input cap of
// the marshalled entry list injected. A test passes a smaller cap to reach the
// too-large refusal without a document of that size. The cap only tightens:
// one above defaults.PushRedactionInputCapBytes is held to that bound, so no
// caller can redact more than publication does.
func RedactEntriesWithInputCap(redactor redact.JSONRedactor, entries []schema.SessionEntry, inputCapBytes int) (_ []schema.SessionEntry, err error) {
	inputCapBytes = min(inputCapBytes, defaults.PushRedactionInputCapBytes)
	if len(entries) == 0 {
		return entries, nil
	}
	if profiled, ok := redactor.(*profiledRedactor); ok {
		profiled.rec.Count(perf.CounterRedactionEntriesScanned, int64(len(entries)), perf.UnitCount, nil)
	}
	defer observeRedactionDocument(redactor, &err, redactionEntriesValidation)
	// Whoever asks for publishable entries gets none of the parts peasant could
	// not read, also a caller that did not come through LoadPublicationInput.
	entries, _, err = ingest.LeaveOutUnreadParts(entries)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return entries, nil
	}
	protected := make(map[int]*string)
	for i := range entries {
		if redactor != nil {
			entries[i].Extra = cleanImages(entries[i].Extra)
		}
		extra, pi, err := ingest.DecodePiEntryExtra(entries[i])
		if err != nil {
			return nil, err
		}
		if !pi {
			continue
		}
		rewrite := func(value string) (string, error) {
			if redactor == nil {
				return value, nil
			}
			result, ok := redactor.RedactJSON(value).(string)
			if !ok {
				return "", transcriptShapeRedactionError("metadata string changed shape")
			}
			return result, nil
		}
		for j := range extra.Metadata {
			m := &extra.Metadata[j]
			m.Data, err = ingest.SanitizePiMetadataData(m.Data, rewrite)
			if err != nil {
				return nil, err
			}
			if m.CustomType != "" {
				m.CustomType, err = rewrite(m.CustomType)
				if err != nil {
					return nil, err
				}
				if m.CustomType == "" {
					return nil, transcriptShapeRedactionError("customType became empty")
				}
			}
		}
		if extra.Namespace != nil {
			redactedNamespace, rewriteErr := rewrite(*extra.Namespace)
			if rewriteErr != nil {
				return nil, rewriteErr
			}
			extra.Namespace = &redactedNamespace
		}
		protected[i], err = ingest.EncodePiExtra(extra)
		if err != nil {
			return nil, err
		}
		entries[i].Extra = nil
	}
	for i := range entries {
		if entries[i].Harness == schema.HarnessAntigravityCLI && entries[i].Extra != nil {
			cleaned, stripErr := ingest.StripAntigravityCLIPrivateExtra(entries[i])
			if stripErr != nil {
				return nil, stripErr
			}
			entries[i].Extra = cleaned
		}
	}
	if redactor == nil {
		for i, extra := range protected {
			entries[i].Extra = extra
		}
		return entries, nil
	}
	// Every other Extra is redacted as the JSON document it is, and kept out
	// of the text pass below, which would read its escapes as text.
	documents, err := redactEntryExtras(redactor, entries, protected)
	if err != nil {
		return nil, err
	}
	for i, extra := range documents {
		protected[i] = extra
		entries[i].Extra = nil
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return nil, fmt.Errorf(
			"redact transcript entries for publication: marshalling %d stored entr(ies) failed: %w. "+
				"This ran in internal/push.RedactEntries, after the entries were read from the local store and before "+
				"anything was uploaded, so nothing was published and nothing local was changed. Publishing the entries "+
				"unredacted is not an option here: they carry the recorded transcript text, and peasant online does not "+
				"scan the metadata part for secrets. Re-run the push; if it recurs, run 'peasant harvest --json' to "+
				"check whether this session's indexed entries are readable",
			len(entries), err)
	}
	redactedRaw, err := redactJSONDocumentWithInputCap(redactor, raw, "transcript entries", inputCapBytes)
	if err != nil {
		return nil, err
	}
	var redactedEntries []schema.SessionEntry
	if err := json.Unmarshal(redactedRaw, &redactedEntries); err != nil {
		return nil, fmt.Errorf(
			"redact transcript entries for publication: the redacted entries could not be read back as entries: %w; nothing uploaded. "+
				"This ran in internal/push.RedactEntries, between redaction and upload. It "+
				"means the redactor returned something that is no longer a valid entry list, which would otherwise be "+
				"published as the transcript's content layer. Report this with the session id from the line above; the "+
				"push can be retried, but it will fail the same way until the rule that reshaped the document is fixed",
			err)
	}
	if len(redactedEntries) != len(entries) {
		return nil, fmt.Errorf("redact transcript entries for publication: entry count changed from %d to %d during redaction; schema-owned evidence cannot be matched safely, so nothing was uploaded; fix the custom redaction rule so it rewrites values without reshaping the entry list, then retry", len(entries), len(redactedEntries))
	}
	for index := range entries {
		if extra, ok := protected[index]; ok {
			redactedEntries[index].Extra = extra
			continue
		}
		modelID, present, err := observedModelFromExtra(entries[index].Extra)
		if err != nil {
			return nil, err
		}
		if present {
			restored, err := restoreObservedModelExtra(redactedEntries[index].Extra, modelID)
			if err != nil {
				return nil, err
			}
			redactedEntries[index].Extra = restored
		}
	}
	return redactedEntries, nil
}

func observedModelFromExtra(extra *string) (string, bool, error) {
	if extra == nil {
		return "", false, nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*extra), &document); err != nil {
		return "", false, nil
	}
	raw, present := document["model_id"]
	if !present {
		return "", false, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false, fmt.Errorf("preserve observed-model evidence during publication redaction: model_id is not a string: %w; nothing was uploaded; repair or re-index the entry, then retry", err)
	}
	return value, true, nil
}

func restoreObservedModelExtra(extra *string, value string) (*string, error) {
	if extra == nil {
		return nil, fmt.Errorf("preserve observed-model evidence during publication redaction: redaction removed the entry Extra document; nothing was uploaded; fix the custom rule so it does not reshape entries, then retry")
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*extra), &document); err != nil {
		return nil, fmt.Errorf("preserve observed-model evidence during publication redaction: redacted Extra is unreadable: %w; nothing was uploaded; fix the custom rule, then retry", err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	document["model_id"] = raw
	restored, err := json.Marshal(document)
	if err != nil {
		return nil, err
	}
	result := string(restored)
	return &result, nil
}

// cleanImages takes the place, camera, author and other descriptive data out of
// the images in an entry's Extra. The document passes read Extra apart from the
// rest of the entry, so it is cleaned apart from it too.
func cleanImages(text *string) *string {
	if text == nil {
		return nil
	}
	cleaned := imageclean.String(*text)
	return &cleaned
}

// redactJSONDocumentWithInputCap redacts a marshalled document and PROVES it did.
// It also cleans the images the document holds as base64.
//
// redact.RedactJSONDocBytes fails OPEN: if the decode or the re-marshal fails it
// returns its INPUT UNCHANGED, with no error. For a viewer that is survivable.
// On this path it is not - a silent pass-through publishes the document exactly
// as assembled, which is the recorded transcript text - and it is invisible,
// because the caller receives well-formed bytes either way. So the round trip is
// repeated here with the errors kept.
//
// ALL THREE outward seams go through the same fail-closed round trip: the
// entries at the point they are read, the assembled metadata document, and the
// transcript content part. One implementation, so a fail-open cannot be closed
// on one path and left open on another - which is what had happened, with an
// earlier comment claiming two seams while the third and largest one called the
// fail-open primitive directly. The entries and transcript seams pass
// defaults.PushRedactionInputCapBytes; the metadata seam passes its own larger
// cap. A document over the input cap is refused as too large to publish before
// it is decoded, so the session reports a not-ready reason instead of a scan
// failure.
func redactJSONDocumentWithInputCap(redactor redact.JSONRedactor, document []byte, what string, maxDocumentBytes int) ([]byte, error) {
	if len(document) > maxDocumentBytes {
		return nil, TooLargeToPublish(what, len(document), maxDocumentBytes)
	}
	// An image in the text is cleaned before the rules run, so a rule that
	// matches inside its base64 cannot hide the rest of it from the cleaning.
	document = imageclean.Text(document)
	if err := schema.ScanRawJSONDocument(document, schema.RawJSONPathPolicy{MaxDocumentBytes: maxDocumentBytes, MaxDocumentDepth: 64}); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, fmt.Errorf(
			"redact the %s for publication: it could not be decoded for redaction: %w. This ran in "+
				"internal/push.redactJSONDocumentWithInputCap, after the document was assembled and before anything was uploaded, so "+
				"nothing was published and nothing local changed. Publishing it unredacted is not an option: it carries "+
				"the session's own recorded text, and peasant online does not scan this part for secrets. Retry the push; if "+
				"it recurs the document is malformed and the session should be re-ingested",
			what, err)
	}
	encoded, err := json.Marshal(redactor.RedactJSON(decoded))
	if err != nil {
		return nil, fmt.Errorf(
			"redact the %s for publication: the redacted document could not be re-encoded: %w. This ran in "+
				"internal/push.redactJSONDocumentWithInputCap, between redaction and upload, so nothing was published. It means a "+
				"redaction rule produced a value that is not representable on the wire, and the UNREDACTED document "+
				"would otherwise have been sent in its place. Report this with the session id printed above; retrying "+
				"will fail the same way until the rule is corrected",
			what, err)
	}
	return encoded, nil
}

// RedactDocument redacts every string value of a value through the same
// fail-closed round trip the published parts use, and returns it as the same
// type. `peasant export` runs what it writes through it, so a file and a
// publication hide the same things. what names the value in a refusal. A nil
// redactor is refused: a caller that wants the full text must not call this.
func RedactDocument[T any](value T, redactor redact.JSONRedactor, what string, inputCapBytes int) (T, error) {
	var redacted T
	if redactor == nil {
		return redacted, fmt.Errorf("redact the %s: no redactor was given; nothing was written; build one with redact.NewRedactor and retry", what)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return redacted, fmt.Errorf("redact the %s: encode it: %w", what, err)
	}
	encoded, err := redactJSONDocumentWithInputCap(redactor, raw, what, inputCapBytes)
	if err != nil {
		return redacted, err
	}
	if err := json.Unmarshal(encoded, &redacted); err != nil {
		var zero T
		return zero, fmt.Errorf("redact the %s: a redaction rule changed its shape: %w; nothing was written; correct the rule so it only rewrites text", what, err)
	}
	return redacted, nil
}

// RedactSessionDetail redacts a whole session detail and keeps the exact
// observed models, as the published transcript does. The caller redacts
// retainedUnknown itself, because each payload is a JSON document in a string.
func RedactSessionDetail(detail schema.SessionDetailPayload, redactor redact.JSONRedactor, inputCapBytes int) (schema.SessionDetailPayload, error) {
	redacted, err := RedactDocument(detail, redactor, "session detail", inputCapBytes)
	if err != nil {
		return schema.SessionDetailPayload{}, err
	}
	if len(redacted.EarlierHistory) != len(detail.EarlierHistory) {
		return schema.SessionDetailPayload{}, transcriptShapeRedactionError("earlier history sections changed")
	}
	if err := restoreObservedModels(detail.Turns, redacted.Turns); err != nil {
		return schema.SessionDetailPayload{}, err
	}
	for i := range detail.EarlierHistory {
		if err := restoreObservedModels(detail.EarlierHistory[i].Turns, redacted.EarlierHistory[i].Turns); err != nil {
			return schema.SessionDetailPayload{}, err
		}
	}
	return redacted, nil
}

// marshalTranscriptContent builds and serializes the structured push body at the
// negotiated emit contract version, REDACTED at the level the push applies.
//
// The redaction runs through the shared fail-closed redactJSONDocumentWithInputCap helper.
// It invokes the same RedactJSON rules as `peasant redact` while retaining
// decode and encode failures instead of returning the original bytes. The two
// entrypoints therefore share rule behavior without copying the unsafe
// fail-open byte wrapper.
//
// It redacts every string value in the document, which is what makes it the same
// behaviour rather than a similar one. IDENTIFIERS SURVIVE because no rule
// matches their shapes, not because they are excluded - a session UUID, a project
// hash and a contract version have nothing a secret or PII rule recognises - and
// TestPushContent_RedactsContentWithoutBreakingIdentifiers pins that, since a
// rule added later that did match one of them would corrupt the key the village
// stores against.
//
// A nil redactor leaves the body unredacted. That is the caller's decision to
// make explicit rather than this function's to guess at; every production push
// path constructs one.
func marshalTranscriptContent(
	meta *ingest.UnifiedMetadata,
	entries []schema.SessionEntry,
	emit schema.PushContractVersion,
	fields config.PushFieldVisibility,
	origin sessionorigin.Origin,
	redactor redact.JSONRedactor,
) ([]byte, error) {
	content, err := BuildTranscriptContentValidated(meta, entries, emit, fields, origin)
	if err != nil {
		return nil, err
	}
	return marshalBuiltTranscriptContent(content, redactor)
}

// transcriptDocumentPolicy is the raw-document policy the publication output
// scan applies to a redacted transcript envelope. Production passes
// defaults.PushTranscriptDocumentCapBytes; the depth and the opaque native
// metadata pointers mirror schema's transcript raw policy.
func transcriptDocumentPolicy(limitBytes int) schema.RawJSONPathPolicy {
	return schema.RawJSONPathPolicy{
		MaxDocumentBytes:       limitBytes,
		MaxDocumentDepth:       64,
		OpaqueMetadataPointers: []string{"/sessionDetail/nativeMetadata/*/data"},
	}
}

func marshalBuiltTranscriptContent(content schema.TranscriptContent, redactor redact.JSONRedactor) ([]byte, error) {
	return marshalBuiltTranscriptContentWithPolicy(content, redactor, defaults.PushRedactionInputCapBytes, defaults.PushTranscriptDocumentCapBytes)
}

// marshalBuiltTranscriptContentWithPolicy is the shared transcript publication
// path with its two caller-owned limits injected: the redaction input
// materialization cap and the output raw-document cap. The production wrapper
// passes defaults.PushRedactionInputCapBytes and defaults.PushTranscriptDocumentCapBytes,
// so this seam changes no production boundary.
func marshalBuiltTranscriptContentWithPolicy(content schema.TranscriptContent, redactor redact.JSONRedactor, inputLimitBytes, outputLimitBytes int) (_ []byte, err error) {
	if content.SessionDetail != nil && len(content.SessionDetail.RetainedUnknown) > 0 {
		return nil, unreadPartsError(len(content.SessionDetail.RetainedUnknown))
	}
	b, err := json.Marshal(content)
	if err != nil {
		return nil, fmt.Errorf("marshal transcript content: %w", err)
	}
	if _, err := schema.DecodeTranscriptContentRaw(b); err != nil {
		return nil, err
	}
	if redactor == nil {
		return b, nil
	}
	defer observeRedactionDocument(redactor, &err, redactionTranscriptValidation)
	// Through the SAME fail-closed round trip as the other two seams. This one
	// called redact.RedactJSONDocBytes directly and returned its value, so a
	// re-marshal failure published the assembled document exactly as built, with
	// no error - the failure the shared helper exists to convert into a refusal,
	// on the seam that carries the published transcript. Two comments here
	// asserted there were two outward seams and that one implementation prevented
	// exactly this; there are three, and this was the one outside it.
	redacted, err := redactJSONDocumentWithInputCap(redactor, b, "transcript content", inputLimitBytes)
	if err != nil {
		return nil, err
	}
	// And READ BACK, so a redaction that returns a DIFFERENT SHAPE is a refusal
	// rather than a corrupt publish.
	//
	// The other two seams get this incidentally: the entries seam unmarshals into
	// []SessionEntry, and the assembled request is schema-validated after
	// redaction. This one had neither, so a redactor returning valid JSON that is
	// not a transcript produced a published body that is not a transcript, with no
	// error - found by driving the fail-closed test per seam instead of once.
	// Nothing leaks in that case, which is why it is a shape check and not a
	// second redaction; a body the village stores as a transcript should still be
	// one.
	if err := schema.ScanRawJSONDocument(redacted, transcriptDocumentPolicy(outputLimitBytes)); err != nil {
		return nil, err
	}
	var check schema.TranscriptContent
	// The cause is wrapped, never flattened: a caller that wants to tell a
	// malformed-JSON redaction from a reshaped-but-valid one reads the chain.
	decodeErr := json.Unmarshal(redacted, &check)
	if decodeErr != nil || check.Kind != content.Kind {
		cause := decodeErr
		if cause == nil {
			cause = fmt.Errorf("the document decoded cleanly but its kind is %q rather than %q", check.Kind, content.Kind)
		}
		return nil, fmt.Errorf(
			"redact the transcript content for publication: the redacted document is no longer a transcript envelope "+
				"(kind %q, cause: %w). This ran in internal/push.marshalTranscriptContent, between redaction and "+
				"upload, so nothing was published. It means a redaction rule reshaped the document rather than rewriting "+
				"values inside it, and peasant online would otherwise have stored that as this session's transcript. Report "+
				"this with the session id printed above; retrying will fail the same way until the rule is corrected",
			check.Kind, cause)
	}
	if (content.SessionDetail == nil) != (check.SessionDetail == nil) {
		return nil, transcriptShapeRedactionError("sessionDetail presence changed")
	}
	if content.SessionDetail != nil {
		if err := restoreObservedModels(content.SessionDetail.Turns, check.SessionDetail.Turns); err != nil {
			return nil, err
		}
	}
	final, err := json.Marshal(check)
	if err != nil {
		return nil, err
	}
	if _, err := schema.DecodeTranscriptContentRaw(final); err != nil {
		return nil, err
	}
	return final, nil
}

func restoreObservedModels(source, destination []schema.TurnDetail) error {
	if len(source) != len(destination) {
		return transcriptShapeRedactionError(fmt.Sprintf("turn count changed from %d to %d", len(source), len(destination)))
	}
	for index := range source {
		if source[index].Index != destination[index].Index || source[index].Role != destination[index].Role || source[index].Depth != destination[index].Depth {
			return transcriptShapeRedactionError(fmt.Sprintf("turn identity changed at position %d", index))
		}
		destination[index].ObservedModel = source[index].ObservedModel
	}
	return nil
}

func transcriptShapeRedactionError(reason string) error {
	return fmt.Errorf("transcript redaction changed evidence-bearing structure\n  what: %s\n  why: observedModel evidence can only be restored onto the exact validated turn sequence\n  where: push.marshalBuiltTranscriptContent\n  when: after local content validation and redaction, before serialization or upload\n  meaning: nothing was uploaded because the redacted payload could diverge from the capability-gated payload\n  fix: correct the custom redaction rule so it rewrites string values without removing, reordering, or truncating transcript structure, then retry", reason)
}

// metadataToSession projects on-disk metadata onto the SessionToDetail input
// while applying the same raw-identity consent gates as the authoritative part.
func metadataToSession(meta *ingest.UnifiedMetadata, fields config.PushFieldVisibility) *ingest.Session {
	resolved := fields.Resolve()
	sid, _ := ingest.NewSessionID(string(meta.SessionID))
	// The displayed project identity follows the SAME label-vs-hash decision
	// as the authoritative publish request (projectWireLabel in mapper.go):
	// a recognizable git remote with GitRemote and ProjectName both visible
	// sends the repository label; otherwise this falls back to the
	// privacy-safe salted-hash label. The raw project name/basename is never
	// sent on this path either — D10 applies uniformly across both published
	// documents, not only the authoritative one.
	project := privacySafeProjectLabel(string(meta.Project.Hash))
	label, sentLabel := projectWireLabel(meta, resolved)
	if sentLabel {
		project = label
	}
	session := &ingest.Session{
		ID:                   sid,
		Harness:              meta.ModelHarness,
		Model:                string(meta.Model),
		ThinkingLevel:        meta.ThinkingLevel,
		ThinkingLevelRaw:     meta.ThinkingLevelRaw,
		ThinkingLevelHistory: append([]schema.ThinkingLevelChange(nil), meta.ThinkingLevelHistory...),
		Project:              project,
		StartTime:            time.UnixMilli(meta.Timestamp.Start),
		EndTime:              time.UnixMilli(meta.Timestamp.End),
	}
	// The local path is withheld whenever the label went out instead (D10):
	// a label already identifies the project, so pairing it with the
	// filesystem path would leak directory structure for no benefit.
	if !sentLabel && resolved.ProjectPath {
		session.ProjectPath = meta.CWD
		if meta.CWD == "" {
			session.ProjectPath = meta.Project.FilePath
		}
	}
	session.Metadata.TokensIn = meta.Stats.TokensIn
	session.Metadata.TokensOut = meta.Stats.TokensOut
	session.Metadata.TotalTokens = meta.Stats.TokensIn + meta.Stats.TokensOut
	session.Metadata.TurnCount = meta.Stats.TurnCount
	session.ConversationTurnCount = meta.Stats.ConversationTurnCount
	session.Metadata.ToolCallCount = meta.Stats.ToolCallCount
	session.Metadata.Duration = time.Duration(meta.Stats.DurationMs) * time.Millisecond
	if resolved.GitBranch && meta.Git.Branch != nil {
		session.GitBranch = *meta.Git.Branch
	}
	if resolved.GitRemote && meta.Git.Remote != nil {
		session.GitRemote = *meta.Git.Remote
	}
	return session
}

// declaredOrigin converts a stored origin into the wire declaration.
//
// A push NEVER fails on account of origin, so a value the stored menu cannot
// produce — which the sessions.session_origin CHECK makes unreachable from any
// row this build wrote — is declared as unknown rather than refused. Under the
// contract that is the honest answer for a value this producer cannot vouch
// for: it returns the decision to the consumer's own rule instead of asserting
// something false, and the session is still published.
func declaredOrigin(origin sessionorigin.Origin) schema.SessionOrigin {
	if !origin.Valid() {
		return schema.SessionOriginUnknown
	}
	return schema.SessionOrigin(origin)
}
