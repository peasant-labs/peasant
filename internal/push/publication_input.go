package push

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/loadedfiles"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/title"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/schema"
)

// LoadPublicationInput is the default input for review and upload.
// The store composes capture evidence with current-generation facts in one
// snapshot; this layer hydrates that same generation before releasing its lock.
// A legacy input returns a nil detail. A managed error never falls back to a
// different source. No blob reads are needed after this function returns.
//
// It leaves out the instruction and memory files the harness loaded, unless the
// person chose to include them in this session. LoadPublicationInputWithFiles
// also takes the settings and the choices of a run.
func LoadPublicationInput(ctx context.Context, reader ingest.PublicationInputReader, rawID string) (input ingest.PublicationInputBundle, detail *schema.SessionDetailPayload, err error) {
	return LoadPublicationInputSelected(ctx, reader, rawID, ingest.SessionReadSelection{})
}

// LoadPublicationInputSelected is the explicit-selection form of
// LoadPublicationInput. A LastGood selection bypasses only the latest-attempt
// refusal and reads the last-good authority through the unchanged active read,
// so an explicit publication can still send the last-good full transcript while
// a newer incomplete attempt is kept beside it. The selector carries only the
// last-good intent: the store resolves the generation internally, so no
// caller-supplied identifier can select a full read, and every other
// publication check still applies.
func LoadPublicationInputSelected(ctx context.Context, reader ingest.PublicationInputReader, rawID string, selection ingest.SessionReadSelection) (input ingest.PublicationInputBundle, detail *schema.SessionDetailPayload, err error) {
	return LoadPublicationInputWithFiles(ctx, reader, rawID, selection, LoadedFilePolicy{})
}

// LoadPublicationInputWithFiles is the read every review and upload of a session
// as it is now goes through. The policy and the choices saved for the session
// decide about the instruction and memory files the harness loaded. The files are
// in input.LoadedFiles, whether they stay or not.
func LoadPublicationInputWithFiles(ctx context.Context, reader ingest.PublicationInputReader, rawID string, selection ingest.SessionReadSelection, files LoadedFilePolicy) (input ingest.PublicationInputBundle, detail *schema.SessionDetailPayload, err error) {
	id, err := ingest.NewSessionID(rawID)
	if err != nil {
		return input, nil, fmt.Errorf("load committed publication input: %w", err)
	}
	var leaver *fileLeaver
	err = reader.WithCommittedPublicationInputSelected(ctx, id, selection, func(captured ingest.PublicationInputBundle) error {
		input = captured
		leaver = newFileLeaver(files, captured)
		if captured.Readiness != ingest.PublicationReady || captured.Generation == nil {
			return nil
		}
		var hydrateErr error
		detail, hydrateErr = transcript.SnapshotToDetailValidated(ctx, *captured.Generation, reader, leaver.leaveOut)
		return hydrateErr
	})
	if err != nil {
		return ingest.PublicationInputBundle{}, nil, fmt.Errorf("load publication input from peasant.db before publication: %w; nothing uploaded; run peasant ingest and retry", err)
	}
	// The fully hydrated detail is the owned result. Do not expose a snapshot
	// whose protected blob lifetime ended when the callback returned.
	input.Generation = nil
	if input.Readiness != ingest.PublicationReady {
		return input, detail, nil
	}
	if err := leaveOutUnreadParts(&input, detail); err != nil {
		return ingest.PublicationInputBundle{}, nil, fmt.Errorf("load publication input from peasant.db before publication: %w; nothing uploaded; run peasant ingest and retry", err)
	}
	leaver.finish(&input)
	return input, detail, nil
}

// fileLeaver leaves the loaded files out of both parts of one publication.
type fileLeaver struct {
	keep  loadedfiles.Keep
	marks map[int]entryMark
	found loadedfiles.Found
	// said are the strings of every part, with the files and without them.
	said []redactchoice.Said
}

func newFileLeaver(files LoadedFilePolicy, captured ingest.PublicationInputBundle) *fileLeaver {
	return &fileLeaver{keep: files.Keep(SavedFileChoices(captured.Choices)), marks: generationMarks(captured.Generation)}
}

func (l *fileLeaver) leaveOut(entries []schema.SessionEntry) []schema.SessionEntry {
	left, found := loadedfiles.LeaveOut(entries, l.keep)
	l.found.Merge(found)
	l.said = append(l.said, redactchoice.SaidIn(left, entries)...)
	return left
}

func (l *fileLeaver) finish(input *ingest.PublicationInputBundle) {
	left := leaveOutOfEntries(input.Entries, l.marks, l.leaveOut)
	input.LoadedFiles, input.Choices = l.found, input.Choices.WithoutFiles(l.said)
	if input.Quality != nil && input.Quality.TitleGenerated != nil {
		quality, title := *input.Quality, TitleWithoutFiles(input.Choices, *input, left)
		quality.TitleGenerated = &title
		input.Quality = &quality
	}
	input.Entries = left
}

// TitleWithoutFiles returns the title of a session without the loaded files. A
// title is made from the first message that can give one, and Codex sends its
// AGENTS.md as the first message. Such a title is made again from the words of
// the person. input has the entries with the files, and left are the same
// entries without them.
func TitleWithoutFiles(set redactchoice.Set, input ingest.PublicationInputBundle, left []schema.SessionEntry) string {
	stored := *input.Quality.TitleGenerated
	pipeline, err := title.Default()
	if stored == "" {
		return stored
	}
	if err != nil {
		return redactchoice.TextPlaceholder
	}
	about := store.TitleContextOf(input)
	take := set.Taker()
	made := func(text string) string {
		again, err := pipeline.Generate(take(text), about)
		if err != nil {
			return ""
		}
		return again.Text
	}
	fromFile := false
	var words []string
	for i, entry := range input.Entries {
		if entry.ContentPreview == nil || entry.Role != schema.RoleUser || entry.Depth != 0 {
			continue
		}
		switch text := *entry.ContentPreview; {
		case text == *left[i].ContentPreview:
			words = append(words, text)
		default:
			beside := outsideFiles(text, *left[i].ContentPreview)
			words = append(words, beside)
			fromFile = fromFile || startsLike(stored, text) || made(text) == stored
		}
	}
	if !fromFile {
		return stored
	}
	for _, text := range words {
		if again := made(text); again != "" {
			return again
		}
	}
	return redactchoice.TextPlaceholder
}

// titleStart is how much of a title is compared with the message it can be from.
// What follows can read differently, because a title is cleaned.
const titleStart = 20

// outsideFiles returns what the person wrote before and after the files of a
// message, given the same message without them.
func outsideFiles(message, left string) string {
	start, end := 0, 0
	for start < len(message) && start < len(left) && message[start] == left[start] {
		start++
	}
	for end < len(message)-start && end < len(left)-start && message[len(message)-1-end] == left[len(left)-1-end] {
		end++
	}
	return strings.TrimSpace(strings.ToValidUTF8(message[:start]+"\n"+message[len(message)-end:], ""))
}

func startsLike(title, text string) bool {
	title, text = strings.Join(strings.Fields(title), " "), strings.Join(strings.Fields(text), " ")
	return title != "" && strings.HasPrefix(text, title[:min(len(title), titleStart)])
}

// entryMark is what the generation records of an entry and the metadata part does
// not: who wrote it, and its reference.
type entryMark struct {
	author *schema.ContentProvenance
	ref    schema.SourceEntryRef
}

func generationMarks(generation *indexformat.ReadSnapshot) map[int]entryMark {
	if generation == nil {
		return nil
	}
	marks := map[int]entryMark{}
	partitions := [][]schema.SessionEntry{generation.Main.Entries}
	for _, earlier := range generation.Earlier {
		partitions = append(partitions, earlier.Content.Entries)
	}
	for _, entries := range partitions {
		for _, entry := range entries {
			marks[entry.EntryIndex] = entryMark{author: entry.Provenance, ref: entry.SourceEntryRef}
		}
	}
	return marks
}

// leaveOutOfEntries applies the rule for loaded files to the entries of the
// metadata part. They lack the marks of the generation, and the rule must see
// what it saw for the transcript part, or the two parts could disagree.
func leaveOutOfEntries(entries []schema.SessionEntry, marks map[int]entryMark, leaveOut transcript.EntryRewrite) []schema.SessionEntry {
	marked := leaveOut(withMarks(entries, marks))
	for i := range marked {
		marked[i].Provenance, marked[i].SourceEntryRef = entries[i].Provenance, entries[i].SourceEntryRef
	}
	return marked
}

func withMarks(entries []schema.SessionEntry, marks map[int]entryMark) []schema.SessionEntry {
	marked := slices.Clone(entries)
	for i := range marked {
		if mark := marks[marked[i].EntryIndex]; marked[i].Provenance == nil && marked[i].SourceEntryRef == "" {
			marked[i].Provenance, marked[i].SourceEntryRef = mark.author, mark.ref
		}
	}
	return marked
}

// ReviewedInputReader reads the copy of a session a person reviewed.
type ReviewedInputReader interface {
	indexformat.ContentResolver
	WithReviewedPublicationInput(ctx context.Context, id ingest.SessionID, withChoices bool, fn func(store.SessionReview, ingest.PublicationInputBundle) error) error
}

// ReviewedCopy is the copy of a session under review, read in full.
type ReviewedCopy struct {
	Review store.SessionReview
	Input  ingest.PublicationInputBundle
	Detail *schema.SessionDetailPayload
	// Recorded are the entries of Input before the loaded files were left out. A
	// stored finding names a place in them.
	Recorded []schema.SessionEntry
	// LoadedFiles are the texts of the files the agent loaded, whether they stay
	// or not. They are for the page of this computer.
	LoadedFiles []loadedfiles.Content
	// Positions says where an entry is in the transcript, by its index. An
	// entry the transcript does not show has none.
	Positions map[int]TranscriptPosition
}

// TranscriptPosition is a place in a transcript as it is shown.
type TranscriptPosition struct {
	// Turn is the position in the list of turns.
	Turn int
	// ToolCallID names the tool call of the turn, or is empty.
	ToolCallID string
	Role       schema.Role
	// Number counts the turns of the role up to this one, from 1.
	Number int
}

// LoadReviewedCopy is LoadPublicationInput for the copy under review. Messages
// that came later are not in it. withChoices applies what the person chose, as
// a publish does.
//
// It decides about loaded files as LoadPublicationInput does.
// LoadReviewedCopyWithFiles also takes the settings.
func LoadReviewedCopy(ctx context.Context, reader ReviewedInputReader, rawID string, withChoices bool) (*ReviewedCopy, error) {
	return LoadReviewedCopyWithFiles(ctx, reader, rawID, withChoices, LoadedFilePolicy{})
}

// LoadReviewedCopyWithFiles is LoadPublicationInputWithFiles for the copy under
// review.
func LoadReviewedCopyWithFiles(ctx context.Context, reader ReviewedInputReader, rawID string, withChoices bool, files LoadedFilePolicy) (*ReviewedCopy, error) {
	id, err := ingest.NewSessionID(rawID)
	if err != nil {
		return nil, fmt.Errorf("load the reviewed copy of a session: %w", err)
	}
	copied := &ReviewedCopy{}
	var leaver *fileLeaver
	err = reader.WithReviewedPublicationInput(ctx, id, withChoices, func(review store.SessionReview, input ingest.PublicationInputBundle) (err error) {
		copied.Review, copied.Input = review, input
		leaver = newFileLeaver(files, input)
		if copied.Detail, err = transcript.SnapshotToDetailValidated(ctx, *input.Generation, reader, leaver.leaveOut); err != nil {
			return err
		}
		copied.Positions = transcriptPositions(input.Generation.Main.Entries, copied.Detail.Turns)
		return nil
	})
	if err != nil {
		return nil, err
	}
	copied.Input.Generation = nil
	if err := leaveOutUnreadParts(&copied.Input, copied.Detail); err != nil {
		return nil, err
	}
	copied.Recorded = copied.Input.Entries
	copied.LoadedFiles = loadedfiles.Contents(withMarks(copied.Recorded, leaver.marks))
	leaver.finish(&copied.Input)
	return copied, nil
}

func transcriptPositions(entries []schema.SessionEntry, turns []schema.TurnDetail) map[int]TranscriptPosition {
	byRef := map[schema.SourceEntryRef]TranscriptPosition{}
	numbers := map[schema.Role]int{}
	for i, turn := range turns {
		if turn.Depth == 0 {
			numbers[turn.Role]++
		}
		at := TranscriptPosition{Turn: i, Role: turn.Role, Number: max(numbers[turn.Role], 1)}
		if turn.SourceEntryRef != "" {
			byRef[turn.SourceEntryRef] = at
		}
		for _, call := range turn.ToolCalls {
			at.ToolCallID = call.ID
			for _, ref := range []schema.SourceEntryRef{call.CallEntryRef, call.ResultEntryRef} {
				if ref != "" {
					byRef[ref] = at
				}
			}
		}
	}
	positions := map[int]TranscriptPosition{}
	for _, entry := range entries {
		if at, ok := byRef[entry.SourceEntryRef]; ok && entry.SourceEntryRef != "" {
			positions[entry.EntryIndex] = at
		}
	}
	return positions
}

// leaveOutUnreadParts removes the parts peasant could not read from everything
// a publication is built from, and records how many there were. The review and
// the upload both read through here, so neither can hold a part the other does
// not. The stored evidence is still validated first: a damaged capture is
// refused rather than published with an uncertain count.
func leaveOutUnreadParts(input *ingest.PublicationInputBundle, detail *schema.SessionDetailPayload) error {
	readable, leftOut, err := ingest.LeaveOutUnreadParts(input.Entries)
	if err != nil {
		return err
	}
	if detail != nil {
		leftOut = len(detail.RetainedUnknown)
		detail.RetainedUnknown = nil
	} else if _, err := ingest.ProjectRetainedUnknown(input.Entries, input.Metadata.ModelHarness); err != nil {
		return err
	}
	input.Entries, input.UnreadParts = readable, leftOut
	input.Metadata.Diagnostics.Warnings = warningsWithoutUnread(input.Metadata.Diagnostics.Warnings)
	return nil
}

// warningsWithoutUnread drops the capture warnings about unread parts. Such a
// warning quotes the part's own type name, so it goes with the part.
func warningsWithoutUnread(warnings []schema.DiagnosticEntry) []schema.DiagnosticEntry {
	kept := make([]schema.DiagnosticEntry, 0, len(warnings))
	for _, warning := range warnings {
		if warning.ErrorType != string(ingest.ContentCaptureUnknownDataRetained) {
			kept = append(kept, warning)
		}
	}
	return kept
}

// NotReadyReason names why a session's stored capture cannot be published yet.
type NotReadyReason string

const (
	// NotReadyNeedsIngest is a capture that is not a verified full capture, or
	// that lacks the model evidence a publication requires: ingest it again.
	NotReadyNeedsIngest NotReadyReason = "needs_ingest"
	// NotReadyLatestAttemptKept is a session that keeps a newer incomplete
	// attempt beside its last-good generation. It is published only with an
	// explicit --last-good.
	NotReadyLatestAttemptKept NotReadyReason = "latest_attempt_kept"
	// NotReadyNoModelReply is a session that has not reached a model: it
	// holds no assistant reply yet, only setup or local commands, so its
	// source names no model. A publication requires one, so the session stays
	// unpublishable until a model reply exists: a later turn in a live session
	// can add one, but re-indexing alone cannot.
	NotReadyNoModelReply NotReadyReason = "no_model_reply"
	// NotReadyTooLargeToPublish is a session whose entries or transcript
	// content document is larger than the publication redaction input cap. It
	// is committed locally but cannot be redacted for publication, and no
	// re-index makes it smaller, so the session stays unpublishable.
	NotReadyTooLargeToPublish NotReadyReason = "too_large_to_publish"
)

// TooLargeToPublish is the refusal of a publication document over its
// redaction input cap, raised before the document is decoded: a not-ready
// refusal whose cause is a TooLargeToPublishError.
func TooLargeToPublish(what string, documentBytes, capBytes int) error {
	return &NotReadyError{Reason: NotReadyTooLargeToPublish, err: &TooLargeToPublishError{What: what, DocumentBytes: documentBytes, CapBytes: capBytes}}
}

// TooLargeToPublishError is the cause inside a NotReadyTooLargeToPublish
// refusal: the document that was refused, its size, and the cap it is over. A
// caller that words the refusal for a reader takes the sizes from here instead
// of parsing the message.
type TooLargeToPublishError struct {
	// What names the refused document, such as "transcript entries".
	What string
	// DocumentBytes is the size of the refused document.
	DocumentBytes int
	// CapBytes is the publication redaction input cap it is over.
	CapBytes int
}

func (e *TooLargeToPublishError) Error() string {
	size, limit := e.Sizes()
	return fmt.Sprintf(
		"the %s document is too large to publish (%s > %s cap): the document is %d bytes and publication redaction materializes at most %d; "+
			"nothing uploaded and nothing local changed; re-indexing cannot shrink it, so leave the session out of the push",
		e.What, size, limit, e.DocumentBytes, e.CapBytes)
}

// Sizes renders the document's size and the cap in MiB. It is the one
// rendering of this refusal's sizes: the push plan prints them through Error,
// and the publish popup's line (internal/api) names them too. Each is rounded
// to one decimal, without a trailing ".0": 64 MiB, 80.1 MiB. A size over the
// cap that would then read as no more than the cap reads one tenth above it
// instead, so an over-cap document never reads as equal to its limit, even
// for a cap that is not a whole tenth of a MiB.
//
// The unit is fixed at MiB, unlike defaults.HumanByteSize, which picks one:
// the round-up compares the two sizes as printed, so both must be in the same
// unit, and the cap is MiB-sized wherever push enforces it.
func (e *TooLargeToPublishError) Sizes() (size, limit string) {
	limitTenths := tenthsOfMiB(e.CapBytes)
	sizeTenths := tenthsOfMiB(e.DocumentBytes)
	if e.DocumentBytes > e.CapBytes && sizeTenths <= limitTenths {
		sizeTenths = limitTenths + 1
	}
	return mebibytes(sizeTenths), mebibytes(limitTenths)
}

// tenthsOfMiB is a byte count in tenths of a MiB, rounded to the nearest.
func tenthsOfMiB(n int) float64 {
	return math.Round(float64(n) * 10 / (1 << 20))
}

// mebibytes renders a count of tenths of a MiB with at most one decimal.
func mebibytes(tenths float64) string {
	return strconv.FormatFloat(tenths/10, 'f', -1, 64) + " MiB"
}

// NotReadyError is the refusal ValidatePublicationInput returns. It carries
// the reason as a value, so a caller that reports a refusal per session reads
// the decision instead of matching the message. The message and the wrapped
// category are unchanged.
type NotReadyError struct {
	Reason NotReadyReason
	err    error
}

func (e *NotReadyError) Error() string { return e.err.Error() }

func (e *NotReadyError) Unwrap() error { return e.err }

// NotReadyReasonOf returns the reason of a NotReadyError anywhere in err's
// chain, and false when err is not one.
func NotReadyReasonOf(err error) (NotReadyReason, bool) {
	var notReady *NotReadyError
	if errors.As(err, &notReady) {
		return notReady.Reason, true
	}
	return "", false
}

// ValidatePublicationInput checks the publication policy shared by upload,
// wizard preview and Share scan. The store checks database capture integrity.
func ValidatePublicationInput(input ingest.PublicationInputBundle) error {
	// The latest-attempt refusal is reported with its own actionable reason
	// before the generic not-ready text: the caller must know that the session
	// is readable and publishable as last-good, and exactly how to proceed.
	if input.LatestAttemptPending {
		return &NotReadyError{Reason: NotReadyLatestAttemptKept, err: fmt.Errorf("load publication input from peasant.db: %w; latest capture is an incomplete preview; re-index the complete source, or publish the last-good explicitly with --last-good; nothing uploaded", ErrMetadataMissing)}
	}
	if input.Readiness != ingest.PublicationReady {
		return &NotReadyError{Reason: NotReadyNeedsIngest, err: fmt.Errorf("load publication input from peasant.db: %w; metadata and indexed entries are not a verified capture; nothing uploaded; "+
			"incomplete captures require positional omission placeholders or validated retained unknown payloads with complete source coordinates, and carry partial diagnostics; "+
			"run peasant ingest with the stored source available and retry", ErrMetadataMissing)}
	}
	if input.Metadata.Model == "" && !hasModelReply(input.Entries) {
		return &NotReadyError{Reason: NotReadyNoModelReply, err: fmt.Errorf("load publication input from peasant.db: %w; the session holds no assistant reply, only setup or local commands, so its source names no model; a later reply in the session can add one, but re-indexing alone cannot; nothing uploaded; leave the session out of the push until it has one", ErrNoModel)}
	}
	if input.Metadata.Model == "" {
		return &NotReadyError{Reason: NotReadyNeedsIngest, err: fmt.Errorf("load publication input from peasant.db: %w; nothing uploaded; run peasant ingest with source model evidence and retry", ErrNoModel)}
	}
	return nil
}

// hasModelReply reports whether any entry is an assistant reply, the only
// entry a model writes.
func hasModelReply(entries []schema.SessionEntry) bool {
	for _, entry := range entries {
		if entry.Role == schema.RoleAssistant {
			return true
		}
	}
	return false
}

// LoadPublicationMetadata prepares list candidates for one lightweight store
// read. Invalid IDs remain unavailable; they cannot broaden the requested set.
func LoadPublicationMetadata(ctx context.Context, reader ingest.PublicationMetadataReader, rows []ingest.PushSessionRow) (map[string]ingest.PublicationMetadata, error) {
	ids := make([]ingest.SessionID, 0, len(rows))
	for _, row := range rows {
		id, err := ingest.NewSessionID(row.SessionID)
		if err == nil {
			ids = append(ids, id)
		}
	}
	projections, err := reader.LoadPublicationMetadata(ctx, ids)
	if err != nil {
		return nil, err
	}
	result := make(map[string]ingest.PublicationMetadata, len(projections))
	for id, projection := range projections {
		result[id.String()] = projection
	}
	return result, nil
}

// PublicationMetadataReady adds the consumer's mandatory model check to the
// store's capture-integrity verdict, just as ValidatePublicationInput does.
func PublicationMetadataReady(value ingest.PublicationMetadata) bool {
	return value.Error == nil && value.Readiness == ingest.PublicationReady && value.Metadata.Model != ""
}
