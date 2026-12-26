package push

import (
	"encoding/json"
	"fmt"
	"strings"

	regexp "github.com/wasilibs/go-re2"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/projectlabel"
	"github.com/peasant-labs/peasant/internal/title"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// publishMirrorIdentity is the metadata part's identity object with the
// session-graph mirror members the receiver validates whenever the transcript
// envelope carries graph evidence. The legacy schema.SessionIdentity cannot
// carry rootSessionId, purpose or relationships, so the document is assembled
// and read back through this shape: a re-marshal through the legacy identity
// would silently drop the mirrors between redaction and upload.
//
// parentUuid keeps its legacy wire name until promoteAuthoritativePublishFields
// renames it on the authoritative request, exactly as it does today.
type publishMirrorIdentity struct {
	SessionID       schema.SessionID             `json:"sessionId"`
	ParentSessionID *schema.SessionID            `json:"parentUuid,omitempty"`
	RootSessionID   *schema.SessionID            `json:"rootSessionId,omitempty"`
	Purpose         schema.SessionPurpose        `json:"purpose,omitempty"`
	Relationships   []schema.SessionRelationship `json:"relationships,omitempty"`
	SchemaVersion   int                          `json:"schemaVersion"`
}

// publishMirrorDocument is the assembled metadata part: every PublishRequest
// field plus the mirror-carrying identity above. It is used both to marshal the
// document and to read it back after whole-document redaction, so the mirrors
// pass through the same redaction boundary as every other assembled field.
type publishMirrorDocument struct {
	schema.PublishRequest
	Identity publishMirrorIdentity `json:"identity"`
}

// MapOptions bundles all parameters for MapMetadata.
// Replaces positional parameters for clarity and extensibility.
type MapOptions struct {
	Meta    *ingest.UnifiedMetadata
	Metrics *schema.QualityMetrics
	Entries []schema.SessionEntry
	// Associations is the current durable observed-commit context loaded from
	// the store. The enclosing session identity supplies the session arm, so
	// every published item carries only ID plus observedCommitHash.
	Associations []schema.PublishedAssociation
	License      schema.License
	// Fields is the resolved, plain-bool field visibility (config.PushFieldVisibility.Resolve()).
	// The tri-state absent-defaults-to-true resolution happens once at the
	// caller, so this function never has to reason about nil.
	Fields config.PushFields
	// CustomPatterns is the configured redaction pattern list. It is applied to
	// each commit repository before the email-userinfo mask so a configured
	// pattern spanning the git@ boundary still matches.
	CustomPatterns []config.CustomPattern
	// Redactor redacts the ASSEMBLED document before it is returned.
	//
	// It is here rather than at the call site because this function is where the
	// metadata part is assembled from four independent sources, and redacting the
	// finished document is the only form that covers a source nobody thought
	// about. Before this boundary, per-source redaction covered only Meta and
	// Entries, so a user-derived quality.titleGenerated could be assembled onto
	// the wire beside a separately redacted entries[].contentPreview. Any field
	// added to PublishRequest tomorrow is covered by default instead of by whoever
	// remembers.
	//
	// A nil redactor returns the document as assembled - the same explicit-choice
	// convention marshalTranscriptContent and RedactEntries use.
	//
	// BECAUSE THIS REDACTS THE ASSEMBLED DOCUMENT, a field's SOURCE cannot
	// determine whether it is covered. GetQualityMetrics loads persisted quality
	// metrics; MapMetadata sanitizes quality.titleGenerated with the canonical
	// title pipeline before the runtime document redactor covers it with every
	// other assembled field. Coverage follows WHERE a field is assembled rather
	// than which store query supplied it.
	//
	// The one way to defeat that is to route a value onto the wire by some path
	// other than this function. That is a real possibility rather than a
	// rhetorical one - the transcript part is exactly such a path, and it has its
	// own whole-document redaction for the same reason.
	Redactor      redact.JSONRedactor
	TitlePipeline title.Pipeline
}

// MapMetadata converts a local UnifiedMetadata into the village schema.PublishRequest JSON,
// REDACTED as a whole document at the level the push applies.
//
// All json.Marshal errors are propagated — none are discarded.
// Field visibility is respected: fields with their corresponding Fields flag set to false
// are omitted (zero-valued) in the PublishRequest — they never reach the network.
//
// The redaction is deliberately over the ASSEMBLED document rather than over each
// source, and it is what makes the metadata part symmetric with the transcript
// part, which has always been redacted whole. See MapOptions.Redactor for why the
// per-source form kept leaving new fields uncovered.
//
// It does NOT make RedactEntries redundant. That runs where the entries are READ,
// so every consumer of them - including one added later that does not redact its
// own output - receives redacted entries. This runs where one particular document
// is assembled. The two cover different populations: remove either and a real
// path goes unredacted.
func MapMetadata(opts MapOptions) ([]byte, error) {
	return mapMetadataWithPolicy(opts, defaults.PushMetadataDocumentCapBytes)
}

// mapMetadataWithPolicy is MapMetadata with its caller-owned raw-document limit
// injected at all three metadata scans: the assembled input, the redaction
// input materialization, and the restored output. The production wrapper passes
// defaults.PushMetadataDocumentCapBytes, and depth stays 64, so this seam
// changes no production boundary.
func mapMetadataWithPolicy(opts MapOptions, limitBytes int) (_ []byte, err error) {
	meta := opts.Meta
	req := schema.PublishRequest{
		Identity: schema.SessionIdentity{
			SessionID:     schema.SessionID(meta.SessionID),
			SchemaVersion: meta.SchemaVersion,
		},
		Model: schema.ModelInfo{
			Harness:        schema.Harness(meta.ModelHarness),
			Model:          schema.ModelID(meta.Model),
			HarnessVersion: meta.Version,
			HostSlug:       conditionalHostSlug(opts.Fields.HostSlug, schema.HostSlug(meta.HostSlug)),
		},
		Timestamp: schema.TimestampInfo{
			Start:    meta.Timestamp.Start,
			End:      meta.Timestamp.End,
			Ingested: meta.Timestamp.Ingested,
		},
		Source: schema.SourceInfo{
			FilePath: meta.Source.FilePath,
			Format:   schema.SourceFormat(meta.Source.Format),
		},
		Git: schema.GitContext{
			Branch:       conditionalStringPtr(opts.Fields.GitBranch, meta.Git.Branch),
			Remote:       conditionalStringPtr(opts.Fields.GitRemote, meta.Git.Remote),
			Worktree:     meta.Git.Worktree,
			Tracking:     meta.Git.Tracking,
			Commits:      publishCommits(meta.Git.Commits, opts.Fields.GitRemote),
			Associations: append([]schema.PublishedAssociation(nil), opts.Associations...),
		},
		Project: projectContextWire(meta, opts.Fields),
		Stats: schema.SessionStats{
			TurnCount: meta.Stats.TurnCount,
			// Presence is preserved exactly: the stored row stamps the count on
			// every local session, and an absent count stays absent.
			ConversationTurnCount: meta.Stats.ConversationTurnCount,
			ToolCallCount:         meta.Stats.ToolCallCount,
			SubagentCount:         meta.Stats.SubagentCount,
			DurationMs:            meta.Stats.DurationMs,
			TokensIn:              meta.Stats.TokensIn,
			TokensOut:             meta.Stats.TokensOut,
			// Presence is preserved exactly: an absent capture stays absent
			// (nil) and a measured zero stays a present zero. The receiver
			// compares this mirror against the durable detail's value, so
			// backfilling either direction would turn a valid publish into a
			// mirror refusal.
			InputSubmissionCount: meta.Stats.InputSubmissionCount,
		},
		Diagnostics: schema.DiagnosticsInfo{
			Warnings: make([]schema.DiagnosticEntry, len(meta.Diagnostics.Warnings)),
			Partial:  meta.Diagnostics.Partial,
		},
	}

	for i, w := range meta.Diagnostics.Warnings {
		req.Diagnostics.Warnings[i] = schema.DiagnosticEntry{
			ErrorType:   w.ErrorType,
			Location:    w.Location,
			Message:     w.Message,
			Remediation: w.Remediation,
		}
	}

	// ParentUUID — only set when the session has a parent
	if meta.ParentUUID != nil {
		parentID := schema.SessionID(*meta.ParentUUID)
		req.Identity.ParentSessionID = &parentID
	}

	// Subagents
	if len(meta.Subagents) > 0 {
		req.Subagents = make([]schema.SubagentRef, len(meta.Subagents))
		for i, s := range meta.Subagents {
			req.Subagents[i] = schema.SubagentRef{
				SessionID:  schema.SessionID(s.SessionID),
				ParentUUID: schema.SessionID(s.ParentUUID),
			}
		}
	}

	// v2/v3 metrics — included when the caller provides pre-mapped QualityMetrics.
	if opts.Metrics != nil {
		quality := *opts.Metrics
		if quality.TitleGenerated != nil {
			pipeline := opts.TitlePipeline
			if pipeline == nil {
				var err error
				pipeline, err = title.Default()
				if err != nil {
					return nil, fmt.Errorf("initialize canonical title sanitation while mapping publish metadata: %w; no request was created; retry after repairing the Redact installation", err)
				}
			}
			projectPath := meta.Project.FilePath
			if meta.Git.Worktree != nil && *meta.Git.Worktree != "" {
				projectPath = *meta.Git.Worktree
			}
			result, err := pipeline.Sanitize(*quality.TitleGenerated, redact.TitleContext{
				Harness: schema.Harness(meta.ModelHarness), ProjectPath: projectPath,
			})
			if err != nil {
				return nil, fmt.Errorf("sanitize generated title while mapping publish metadata: %w; no request was created and the unchecked title was not used; recompute metrics and retry", err)
			}
			quality.TitleGenerated = nil
			if result.Text != "" {
				quality.TitleGenerated = &result.Text
			}
		}
		req.Quality = &quality
	}

	// Content-layer entries: include when the caller provides mapped entries.
	readable, _, err := ingest.LeaveOutUnreadParts(opts.Entries)
	if err != nil {
		return nil, err
	}
	opts.Entries = publishImages(nil, readable)
	if len(opts.Entries) > 0 {
		for _, entry := range opts.Entries {
			if ingest.IsPiCarrier(entry) {
				continue
			}
			if _, pi, err := ingest.DecodePiExtra(entry.Extra); err != nil {
				return nil, err
			} else if pi {
				entry.Extra = nil
				entry.EntryID = nil
				entry.ParentEntryID = nil
			}
			if entry.Harness == schema.HarnessAntigravityCLI {
				cleaned, err := ingest.StripAntigravityCLIPrivateExtra(entry)
				if err != nil {
					return nil, err
				}
				entry.Extra = cleaned
			}
			req.Entries = append(req.Entries, entry)
		}
	}

	// License: the contributor's per-transcript content license (sessions.license_id,
	// V37). Always sent when set — NOT field-visibility-gated (it is a deliberate legal
	// declaration, not an identity leak). Empty ⇒ omitempty drops it ⇒ village stores NULL.
	req.License = opts.License

	// The identity object carries the session-graph mirrors the receiver
	// validates against the durable detail. They are assembled from the same
	// capture metadata the rest of the document is built from and travel through
	// the whole-document redaction below like every other assembled field.
	document := publishMirrorDocument{
		PublishRequest: req,
		Identity: publishMirrorIdentity{
			SessionID:       req.Identity.SessionID,
			ParentSessionID: req.Identity.ParentSessionID,
			RootSessionID:   meta.RootSessionID,
			Purpose:         meta.Purpose,
			Relationships:   append([]schema.SessionRelationship(nil), meta.Relationships...),
			SchemaVersion:   req.Identity.SchemaVersion,
		},
	}
	if opts.Redactor != nil {
		for index := range document.Git.Commits {
			repository, patternErr := applyCommitRepositoryCustomPatterns(document.Git.Commits[index].Repository, opts.CustomPatterns)
			if patternErr != nil {
				return nil, patternErr
			}
			document.Git.Commits[index].Repository = maskRepositoryEmailUserinfo(repository)
		}
	}
	result, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("marshal publish request: %w", err)
	}
	if err := schema.ScanRawJSONDocument(result, schema.RawJSONPathPolicy{MaxDocumentBytes: limitBytes, MaxDocumentDepth: 64}); err != nil {
		return nil, err
	}
	if opts.Redactor == nil {
		return result, nil
	}
	defer observeRedactionDocument(opts.Redactor, &err, redactionMetadataValidation)
	// Each entry's Extra is redacted as the JSON document it is; the text
	// pass below would read its escapes as text. Its text-pass result is
	// replaced by the document redaction before the request is read back.
	documents, err := redactEntryExtras(opts.Redactor, document.Entries, nil)
	if err != nil {
		return nil, err
	}
	redacted, err := redactJSONDocumentWithInputCap(opts.Redactor, result, "publish request", limitBytes)
	if err != nil {
		return nil, err
	}
	var redactedDocument publishMirrorDocument
	if err := json.Unmarshal(redacted, &redactedDocument); err != nil {
		return nil, fmt.Errorf("restore schema-owned evidence after publish-request redaction: decode failed: %w; no request was created; fix the redaction rule and retry", err)
	}
	if len(redactedDocument.Entries) != len(document.Entries) {
		return nil, fmt.Errorf("restore schema-owned evidence after publish-request redaction: entry count changed from %d to %d; no request was created because model evidence cannot be matched safely; fix the redaction rule and retry", len(document.Entries), len(redactedDocument.Entries))
	}
	for index := range document.Entries {
		if extra, ok := documents[index]; ok {
			redactedDocument.Entries[index].Extra = extra
			continue
		}
		modelID, present, evidenceErr := observedModelFromExtra(document.Entries[index].Extra)
		if evidenceErr != nil {
			return nil, evidenceErr
		}
		if present {
			restored, restoreErr := restoreObservedModelExtra(redactedDocument.Entries[index].Extra, modelID)
			if restoreErr != nil {
				return nil, restoreErr
			}
			redactedDocument.Entries[index].Extra = restored
		}
	}
	if err := restoreCommitRepositories(&redactedDocument, len(document.Git.Commits)); err != nil {
		return nil, err
	}
	final, err := json.Marshal(redactedDocument)
	if err != nil {
		return nil, err
	}
	if err := schema.ScanRawJSONDocument(final, schema.RawJSONPathPolicy{MaxDocumentBytes: limitBytes, MaxDocumentDepth: 64}); err != nil {
		return nil, err
	}
	return final, nil
}

// projectContextWire builds the wire-safe Project field: the hash is always
// sent (see the field-level comment below); the name and file path come from
// projectWire, which is where the label/path exclusivity (D10) lives.
func projectContextWire(meta *ingest.UnifiedMetadata, fields config.PushFields) schema.ProjectContext {
	name, filePath := projectWire(meta, fields)
	return schema.ProjectContext{
		// project.hash is ALWAYS sent. It is a per-installation salted
		// HMAC-SHA256 (salt.go) — non-correlatable across users — so the
		// village can group a single user's sessions by project without
		// being able to recover the underlying remote. Unlike the raw
		// identity fields (gitRemote/branch/projectPath/projectName/hostSlug,
		// which stay field-visibility-gated), the hash leaks no plaintext.
		Hash:     schema.ProjectHash(meta.Project.Hash),
		FilePath: filePath,
		Name:     name,
	}
}

// projectWire computes the wire-safe project name and file path for a publish
// request.
//
// peasant sends the repository label (host:owner/repo, derived from the
// recorded git remote) by default so the village can display a recognizable
// project identity without any raw filesystem path leaving the machine. A
// label is sent only when the remote is recognizable (projectlabel.FromRemote
// succeeds) AND both the project-name and git-remote fields are visible —
// gating on GitRemote too because a label that names the exact host and
// repository IS the git identity in a different shape, so withholding the raw
// remote while still sending its label would defeat the withholding.
//
// The project path is sent ONLY when no label was sent: a label already
// identifies the project by name, so pairing it with the local filesystem
// path would leak directory structure for no benefit (D10). Without a usable
// remote (no label), the path is the only project-identity signal available,
// so it is sent whenever the project-path field is visible.
func projectWire(meta *ingest.UnifiedMetadata, fields config.PushFields) (name, filePath string) {
	if label, ok := projectWireLabel(meta, fields); ok {
		return label, ""
	}
	if fields.ProjectPath {
		return "", meta.Project.FilePath
	}
	return "", ""
}

// projectWireLabel reports the repository label a publish would send for
// meta under fields, and whether one is sendable at all.
//
// This is the ONE place that decides whether a label goes out, so every
// wire representation of the session's project identity — the authoritative
// PublishRequest (via projectWire above) and the structured transcript
// content (via metadataToSession in content.go) — makes the identical
// label-vs-path-vs-hash decision. Two separate implementations of this gate
// drifting apart is exactly the failure mode this function exists to close:
// one document could show a repository label while the other showed a raw
// project name for the same push.
func projectWireLabel(meta *ingest.UnifiedMetadata, fields config.PushFields) (label string, ok bool) {
	var remote string
	if meta.Git.Remote != nil {
		remote = *meta.Git.Remote
	}
	label, ok = projectlabel.FromRemote(remote)
	if !ok || !fields.ProjectName || !fields.GitRemote {
		return "", false
	}
	return label, true
}

// applyCommitRepositoryCustomPatterns applies configured redaction patterns to a
// commit repository before the email-userinfo mask runs. Configured patterns
// take priority over the built-in email heuristic: a pattern spanning "git@"
// must still match the repository text, while the masked document redaction
// then applies credentials, paths, and secrets to whatever remains.
func applyCommitRepositoryCustomPatterns(repository string, patterns []config.CustomPattern) (string, error) {
	if repository == "" || len(patterns) == 0 {
		return repository, nil
	}
	userPatterns, err := config.CustomPatternsToUserPatterns(patterns)
	if err != nil {
		return "", fmt.Errorf("apply configured redaction patterns to commit repository: %w; no request was created", err)
	}
	for _, pattern := range userPatterns {
		compiled, compileErr := regexp.Compile(pattern.Pattern)
		if compileErr != nil {
			return "", fmt.Errorf("compile configured redaction pattern %q while mapping commit repository: %w; no request was created", pattern.ID, compileErr)
		}
		repository = compiled.ReplaceAllString(repository, pattern.Replacement)
	}
	return repository, nil
}

// maskRepositoryEmailUserinfo inserts a NUL between the standard git userinfo
// "git@" and the host while whole-document redaction runs. The Standard email
// rule otherwise treats the "git@" inside git@host:path and ssh://git@host/path
// as an email address and rewrites it to <EMAIL>, even though no credential is
// present and git remote rules are Maximum-only (Maximum is refused). Masking
// only the false-positive boundary leaves every real redaction rule running:
// embedded credentials, paths, secrets, and user-configured patterns still
// rewrite the rest of the value, and a custom pattern matching the host still
// matches because the host text is intact.
func maskRepositoryEmailUserinfo(repository string) string {
	if !strings.HasPrefix(repository, "git@") && !strings.Contains(repository, "://git@") {
		return repository
	}
	return strings.Replace(repository, "git@", "git@\x00", 1)
}

// restoreCommitRepositories removes the redaction mask and fails closed when
// redaction changed the commit count, since commit evidence could no longer be
// matched safely. The assembled value already carries the gitRemote
// field-visibility gate, so a hidden remote stays empty.
func restoreCommitRepositories(redacted *publishMirrorDocument, assembledCount int) error {
	if len(redacted.Git.Commits) != assembledCount {
		return fmt.Errorf("restore canonical commit repositories after publish-request redaction: commit count changed from %d to %d; no request was created because commit evidence cannot be matched safely; fix the redaction rule and retry", assembledCount, len(redacted.Git.Commits))
	}
	for index := range redacted.Git.Commits {
		redacted.Git.Commits[index].Repository = strings.ReplaceAll(redacted.Git.Commits[index].Repository, "\x00", "")
	}
	return nil
}

// publishCommits copies the recorded commits onto the publish wire. A commit's
// Repository is a canonical repository remote, so it is withheld when the
// gitRemote field is hidden; the rest of the commit evidence stays. The slice
// is copied so the mapped request never aliases the caller's metadata.
func publishCommits(commits []schema.CommitInfo, includeRepository bool) []schema.CommitInfo {
	if len(commits) == 0 {
		return nil
	}
	published := make([]schema.CommitInfo, len(commits))
	copy(published, commits)
	if !includeRepository {
		for i := range published {
			published[i].Repository = ""
		}
	}
	return published
}

// conditionalStringPtr returns nil if include is false or val is nil.
func conditionalStringPtr(include bool, val *string) *string {
	if !include || val == nil {
		return nil
	}
	return val
}

// conditionalString returns empty string if include is false.
func conditionalString(include bool, val string) string {
	if !include {
		return ""
	}
	return val
}

// conditionalHostSlug returns empty HostSlug if include is false.
func conditionalHostSlug(include bool, val schema.HostSlug) schema.HostSlug {
	if !include {
		return ""
	}
	return val
}

func privacySafeProjectLabel(hash string) string {
	if hash == "" {
		return ""
	}
	const labelHashLength = 12
	if len(hash) > labelHashLength {
		hash = hash[:labelHashLength]
	}
	return "project-" + hash
}
