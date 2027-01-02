package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	regexp "github.com/wasilibs/go-re2"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/clicommand"
	"github.com/peasant-labs/peasant/internal/collectiveobservations"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/discovery"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/metrics"
	"github.com/peasant-labs/peasant/internal/onboarding"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/selectionfilter"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/syncjobs"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
)

// syncHandler serves the web sync/push API endpoints.
type syncHandler struct {
	store *store.Store
	// config is the configuration the server applies, including every setting
	// saved through the settings routes since it started.
	config *liveConfig
	// configHome, dataHome, and stateHome override the XDG roots this handler
	// resolves config, data, and state paths under. Empty keeps the process
	// environment as the default, so only tests inject explicit roots and the
	// CLI keeps its environment-derived defaults. Mirrors ServerConfig.
	configPath string
	configHome string
	dataHome   string
	stateHome  string
	// groupedReads gathers the grouped sync candidate set through the server's
	// registered sync source and mints the opaque member scope a rendered sync
	// helper group carries. The server owns the gather and scope caches; the
	// sync route only consumes the seam, so its members replay the sync
	// predicate.
	groupedReads groupedListReader
	home         *homeHandler
	// jobs lists what this handler publishes and checks. Nil follows nothing:
	// a publish then ends with its request.
	jobs *syncjobs.Registry
	// working keeps the server from closing the store under a publish whose
	// page has gone. It returns what ends the work. Nil keeps nothing.
	working func() (done func())
	// detectReview allows the scan's detector dependency to be supplied without
	// changing the offered redaction policy. Nil uses the configured engine.
	detectReview func(string) []redact.Match
	// redactReview is the redactor the review scan's two redaction passes run
	// through, supplied the same way. Nil uses the configured engine.
	redactReview redact.JSONRedactor

	// sessionIngestTimeout bounds one session re-index. Zero uses
	// defaultSessionIngestTimeout; only tests set it.
	sessionIngestTimeout time.Duration
	// reviewInputCapBytes, when set, is the redaction input cap the review
	// scan holds the session's entries to. Zero redacts them as publication
	// does, under publication's own cap; only tests set it, to reach the
	// too-large refusal without a session of that size.
	reviewInputCapBytes int

	// added finds the published sessions that lack messages this build reads.
	added push.AddedMessages

	// signIn is how the last login started here ended.
	signIn signInFailure
	// login runs one browser login. Nil runs auth.LoginWith. A test replaces it,
	// because the real one opens a browser.
	login func(context.Context, auth.LoginOptions) (*auth.Credentials, error)

	// Ingest state (protected by mu).
	mu             sync.Mutex
	ingestStatus   string // "idle", "running", "done", "error"
	ingestProgress *ingest.ProgressState
	ingestResult   *ingest.PipelineResult
	// ingestWritten is what the finished run wrote, counting a session that was
	// still being written when the run read it.
	ingestWritten ingest.WrittenCounts
	// ingestNote is what the finished run says beside its counts: how many
	// sessions couldn't be imported, and how many the saved selection withheld
	// because its rules disagree. It is empty when none were.
	ingestNote  string
	ingestError error
	// sessionIngest is set while a one-session re-index runs, so it and the
	// whole-machine ingest never run at once in this process.
	sessionIngest bool

	// kickstartFeed carries the import's state to the finish panels of saved
	// setup sessions. Nil publishes nothing.
	kickstartFeed *kickstartImportFeed
	// ingestRun runs one whole-machine import. Nil runs the pipeline. A test
	// replaces it to hold a run or to observe what it starts with.
	ingestRun func(*ingest.ProgressState)
}

// configDir resolves the config directory this handler reads and writes under,
// preferring the injected XDG_CONFIG_HOME override over the environment.
func (h *syncHandler) configDir() defaults.ConfigDirPath {
	return defaults.ResolveConfigDirPathWith(h.configHome)
}

// dataDir resolves the data directory this handler reads and writes under,
// preferring the injected XDG_DATA_HOME override over the environment.
func (h *syncHandler) dataDir() defaults.DataDirPath {
	return defaults.ResolveDataDirPathWith(h.dataHome)
}

// stateDir resolves the state directory this handler reads under, preferring the
// injected XDG_STATE_HOME override over the environment.
func (h *syncHandler) stateDir() defaults.StateDirPath {
	return defaults.ResolveStateDirPathWith(h.stateHome)
}

// dbPath resolves the analytics database path under dataDir.
func (h *syncHandler) dbPath() defaults.DBFilePath {
	return defaults.ResolveDBFilePathWith(h.dataHome)
}

// currentConfig returns the configuration the server applies now, or nil
// when it runs without one. Each call returns one whole snapshot; a decision
// that reads several settings reads them from one call.
func (h *syncHandler) currentConfig() *config.Config {
	return h.config.load()
}

// credentials loads the stored village credentials from configDir.
func (h *syncHandler) credentials() (*auth.Credentials, error) {
	return auth.LoadCredentialsFrom(h.configHome)
}

// lackingMessages returns the sessions whose published version lacks messages
// this build reads, for the account that is signed in.
func (h *syncHandler) lackingMessages(ctx context.Context, reader any, sessionIDs []string) map[string]int {
	stored, ok := reader.(push.AddedMessagesReader)
	cfg := h.currentConfig()
	if !ok || cfg == nil {
		return nil
	}
	account, err := h.credentials()
	if err != nil {
		return nil
	}
	output, err := ingest.NewResolvedPath(cfg.Output.BasePath)
	if err != nil {
		return nil
	}
	return h.added.CountWithSubagents(ctx, stored, account, output.String(), sessionIDs)
}

func syncUserPatterns(cfg *config.Config) ([]redact.UserPattern, error) {
	if cfg == nil {
		return nil, nil
	}
	patterns, err := config.CustomPatternsToUserPatterns(cfg.Redaction.CustomPatterns)
	if err != nil {
		return nil, fmt.Errorf("prepare configured custom redaction patterns: %w; no transcript was scanned or published; fix redaction.custom_patterns in config.yaml and retry", err)
	}
	return patterns, nil
}

// --------------------------------------------------------------------------
// GET /api/v1/sync/sessions — pushable sessions with sync status
// --------------------------------------------------------------------------

// syncQueryInvalidCode is the one code the sync sessions route answers a
// refused query with, whichever read the query asked for and whichever rule it
// broke: an unknown view, a page size outside the closed set, a page below one,
// a repeated field, a field the chosen view does not take, or, on a Home or
// project-options read, a field the route does not publish. A grouped read
// ignores a field the contract does not name. The message names the rule. The
// code is a free string in the contract, so a caller that needs to tell the
// rules apart reads the message; typed reasons would be a contract change. The
// value is the code the Home reader already answered with before the route had
// one code, so a caller of a Home read sees no change.
const syncQueryInvalidCode = "sync_page_query_invalid"

func (h *syncHandler) handleSyncSessions(w http.ResponseWriter, r *http.Request) {
	// The query is parsed and validated against the contract here to choose
	// the view. An omitted view is a Home read and serves the same bounded
	// offset page as view=home; view=project-options serves the project
	// picker; both go to homeHandler, which parses the query again. view=grouped
	// serves the grouped payload from this parse. Any query the contract
	// refuses answers 400 with syncQueryInvalidCode, the code homeHandler's own
	// parse answers with, so the route names a refused query one way.
	query, queryErr := schema.ParseLocalSyncSessionsQuery(r.URL.Query())
	if queryErr != nil {
		writeAPIError(w, http.StatusBadRequest, queryErr.Error(), syncQueryInvalidCode)
		return
	}
	view := query.View
	if query.Home() || view == "project-options" {
		home := h.home
		if home == nil {
			var reader homeReader
			if h.store != nil {
				reader = h.store
			}
			home = &homeHandler{reader: reader, sync: h, publishing: &publishingHandler{store: h.store, configHome: h.configHome}, resolver: ingest.NewGitRepositoryIdentityResolver()}
		}
		home.handleSessions(w, r)
		return
	}
	if query.Grouped() {
		h.serveGroupedSyncSessions(w, r, query)
		return
	}
	// The contract's view menu is home, grouped and project-options, and the
	// parse above refuses any other view, so no query reaches this point. A
	// view the contract adds before this route serves it is refused here
	// rather than answered with another view's shape.
	writeAPIError(w, http.StatusBadRequest,
		fmt.Sprintf("Sync sessions could not be listed because view %q has no reader in api.syncHandler.handleSyncSessions. No rows were returned, because answering with another view's shape would misstate the response. Omit view for Home, or request view=grouped or view=project-options, then retry.", query.View),
		syncQueryInvalidCode)
}

type syncSessionReader interface {
	ingest.PublicationMetadataReader
	AllPushableSessions(context.Context) ([]ingest.PushSessionRow, error)
	SyncParentIdentities(context.Context, []ingest.PushSessionRow) ([]store.ParentIdentityRow, error)
	SessionsWithoutMetrics(context.Context) ([]ingest.HeldSession, error)
}

var _ syncSessionReader = (*store.Store)(nil)

// computeSyncStatus determines the sync status for a session row, and why a held
// row waits. A session whose metrics are not computed yet is held for its
// metrics; one without a coherent database capture is held for its publication
// metadata. Both wait for normal ingest. An update is also due when the
// published version lacks messages this build reads: reading a session again
// doesn't make it a newer one.
func computeSyncStatus(s ingest.PushSessionRow, metricsMissing, metadataReady, lacksMessages bool) (schema.SyncStatus, schema.SyncHoldReason) {
	if metricsMissing {
		return schema.SyncStatusHeld, schema.SyncHoldReasonMetricsMissing
	}
	if !metadataReady {
		return schema.SyncStatusHeld, schema.SyncHoldReasonMetadataMissing
	}
	if s.PushedAt == nil {
		return schema.SyncStatusNew, ""
	}
	if s.IngestedMs > *s.PushedAt || lacksMessages {
		return schema.SyncStatusUpdated, ""
	}
	return schema.SyncStatusSynced, ""
}

// --------------------------------------------------------------------------
// GET /api/v1/sync/auth — check village credentials
// --------------------------------------------------------------------------

func (h *syncHandler) handleSyncAuth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	creds, err := h.credentials()
	if err != nil || creds == nil || !creds.IsValid() {
		_ = json.NewEncoder(w).Encode(schema.SyncAuthResponse{LoginFailure: h.signIn.read()})
		return
	}

	_ = json.NewEncoder(w).Encode(schema.SyncAuthResponse{
		Authenticated:     true,
		Username:          creds.Username,
		VillageURL:        creds.VillageURL,
		VillageConfigured: creds.VillageURL != "",
	})
}

// --------------------------------------------------------------------------
// POST /api/v1/sync/logout — end this computer's Village sign-in
// --------------------------------------------------------------------------

// handleSyncLogout removes the stored Village credential. It changes local
// state only: the key stays valid on Village until it is revoked there, which
// `peasant village logout` does. Logging out a computer that holds no
// credential is not an error.
func (h *syncHandler) handleSyncLogout(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	// A credential file that cannot be parsed still signs this computer in as
	// far as the user can tell, so it is removed like a valid one.
	creds, loadErr := h.credentials()
	held := creds != nil || loadErr != nil
	if err := auth.ClearCredentialsFrom(h.configHome); err != nil {
		writeAPIError(w, http.StatusInternalServerError,
			"Village logout could not remove the stored credential in internal/api.handleSyncLogout: "+err.Error()+". This computer is still logged in. Fix the permissions of the Peasant config directory, then log out again.",
			"sync_logout_failed")
		return
	}
	status := schema.SyncLogoutAlreadyLoggedOut
	if held {
		status = schema.SyncLogoutLoggedOut
	}
	_ = json.NewEncoder(w).Encode(schema.SyncLogoutResponse{Status: status})
}

// --------------------------------------------------------------------------
// GET /api/v1/sync/redactions?session_id=X&level=standard
// --------------------------------------------------------------------------

// maxItemsPerRuleGroup is the maximum number of items returned per rule group
// in the grouped redaction response.
const maxItemsPerRuleGroup = 50

func (h *syncHandler) handleSyncRedactions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "missing session_id parameter")
		return
	}
	if _, err := ingest.NewSessionID(sessionID); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid session_id parameter: "+err.Error())
		return
	}

	// An omitted level is passed through UNFILLED. This door names no level of its
	// own, and neither does its sibling on the push path: what a missing setting
	// means is one question with one answer, and internal/config is where it is
	// answered. The two doors each used to answer it themselves, which is how the
	// same configuration could mean different protection depending on which one a
	// request arrived at.
	requestedLevel := redact.RedactionLevel(r.URL.Query().Get("level"))
	if requestedLevel != "" && !requestedLevel.IsValid() {
		writeJSONError(w, http.StatusBadRequest, invalidSyncRedactionsLevelMessage(requestedLevel))
		return
	}
	// The level arrives from the query string, so it is a REQUEST rather than a
	// stored setting: it is held to the offered set, not merely to the set this
	// version can apply. A preview built at a level no run of Peasant will ever
	// use would show the caller findings that describe nothing.
	if !config.RedactionLevelOffered(requestedLevel) {
		writeJSONError(w, http.StatusBadRequest, unofferedSyncRedactionsLevelMessage(requestedLevel))
		return
	}
	redactLevel := config.ResolveRedactionPolicy(requestedLevel).Effective
	cfg, err := h.publishConfig()
	if err != nil {
		refuseScan(w, failedScan(err.Error()))
		return
	}
	userPatterns, err := syncUserPatterns(cfg)
	if err != nil {
		refuseScan(w, failedScan(err.Error()))
		return
	}

	if h.store == nil {
		// A server with no store answers before any scan, with no code.
		writeJSONError(w, http.StatusServiceUnavailable, "store not available")
		return
	}

	// Create redactor at the requested level.
	xdg := redact.XDGPaths{
		DataHome:   string(h.dataDir()),
		ConfigHome: string(h.configDir()),
		StateHome:  string(h.stateDir()),
	}
	redactor, err := redact.NewRedactor(redactLevel, userPatterns, xdg)
	if err != nil {
		refuseScan(w, failedScan("create redactor: "+err.Error()))
		return
	}
	var redactPasses redact.JSONRedactor = redactor
	if h.redactReview != nil {
		redactPasses = h.redactReview
	}
	// The scan runs in passes on the request's context. When the client
	// leaves (the popup gave up, or the page closed) or the scan is stopped
	// from the list of jobs, the pass in progress runs to its end and no later
	// pass starts.
	job := h.jobs.StartCheck(sessionID)
	defer job.End()
	ctx, release := job.Bind(r.Context())
	defer release()
	document, err := h.readReviewDocument(ctx, sessionID, cfg.Push.Fields, redactPasses, job)
	if err != nil {
		refuseScan(w, scanRefusalFor(ctx, err))
		return
	}
	content := document.text

	// Detect matches.
	detect := redactor.Detect
	if h.detectReview != nil {
		detect = h.detectReview
	}
	// Detection is the last long pass: it starts only for a client still
	// waiting, and a client that left during it is logged as gone rather
	// than answered.
	if ctx.Err() != nil {
		refuseScan(w, canceledScan)
		return
	}
	matches := detect(content)
	if ctx.Err() != nil {
		refuseScan(w, canceledScan)
		return
	}

	// Build replacement lookup.
	replacements := buildReplacementLookup()

	// Build line index for line numbers + context extraction.
	lineStarts := buildLineIndex(content)
	lines := strings.Split(content, "\n")

	// Deduplicate matches by (rule, matched text) to avoid showing
	// hundreds of identical "/Users/alice" path matches.
	type dedupKey struct {
		rule string
		text string
	}
	seen := make(map[dedupKey]bool)
	var deduped []redact.Match
	// The item of a deduplicated match names the first turn that shows it. The
	// scanned text starts with the publish metadata, which repeats the turns'
	// text, so the first occurrence overall is usually not in a turn; a later
	// occurrence of the same text under the same rule is.
	type turnLocation struct {
		entryIndex int
		toolCallID string
	}
	firstTurn := make(map[dedupKey]turnLocation)

	for _, m := range matches {
		key := dedupKey{rule: m.Rule, text: m.MatchedText}
		if !seen[key] {
			seen[key] = true
			deduped = append(deduped, m)
		}
		if _, located := firstTurn[key]; !located {
			if entryIndex, toolCallID, inTurn := document.locate(m.Offset); inTurn {
				firstTurn[key] = turnLocation{entryIndex: entryIndex, toolCallID: toolCallID}
			}
		}
	}

	// Group by category → rule.
	// catOrder and ruleOrder track insertion order for stable output.
	type ruleKey struct {
		category redact.CategoryString
		rule     string
	}
	catCounts := make(map[redact.CategoryString]int)
	catOrder := make([]redact.CategoryString, 0)
	ruleItems := make(map[ruleKey][]schema.SyncRedactionItem)
	ruleCounts := make(map[ruleKey]int)
	ruleOrder := make(map[redact.CategoryString][]string) // category → ordered rule IDs

	for _, m := range deduped {
		if err := m.Category.Validate(); err != nil {
			refuseScan(w, failedScan(err.Error()))
			return
		}
		cat := m.Category.String()
		if catCounts[cat] == 0 {
			catOrder = append(catOrder, cat)
		}
		catCounts[cat]++

		rk := ruleKey{category: cat, rule: m.Rule}
		if ruleCounts[rk] == 0 {
			ruleOrder[cat] = append(ruleOrder[cat], m.Rule)
		}
		ruleCounts[rk]++

		// Only collect up to maxItemsPerRuleGroup items per rule.
		if len(ruleItems[rk]) < maxItemsPerRuleGroup {
			lineNum := offsetToLine(lineStarts, m.Offset)
			replacement, ok := replacements[m.Rule]
			if !ok {
				replacement = "<REDACTED>"
			}
			item := schema.SyncRedactionItem{
				Category:            string(cat),
				RuleID:              m.Rule,
				RuleDisplayName:     ruleDisplayName(m.Rule),
				OriginalText:        m.MatchedText,
				RedactedReplacement: replacement,
				Description:         ruleDescription(m.Rule),
				LineNumber:          lineNum,
				ContextBefore:       extractContext(lines, lineNum-1, -2),
				ContextAfter:        extractContext(lines, lineNum-1, 2),
			}
			if location, inTurn := firstTurn[dedupKey{rule: m.Rule, text: m.MatchedText}]; inTurn {
				entryIndex := location.entryIndex
				item.EntryIndex = &entryIndex
				item.ToolCallID = location.toolCallID
			}
			ruleItems[rk] = append(ruleItems[rk], item)
		}
	}

	// Sort categories by count descending.
	sortedCats := make([]redact.CategoryString, len(catOrder))
	copy(sortedCats, catOrder)
	for i := 0; i < len(sortedCats); i++ {
		for j := i + 1; j < len(sortedCats); j++ {
			if catCounts[sortedCats[j]] > catCounts[sortedCats[i]] {
				sortedCats[i], sortedCats[j] = sortedCats[j], sortedCats[i]
			}
		}
	}

	// Build the grouped response.
	categories := make([]schema.SyncRedactionCategoryGroup, 0, len(sortedCats))
	for _, cat := range sortedCats {
		// Sort rules within category by count descending.
		ruleIDs := make([]string, len(ruleOrder[cat]))
		copy(ruleIDs, ruleOrder[cat])
		for i := 0; i < len(ruleIDs); i++ {
			for j := i + 1; j < len(ruleIDs); j++ {
				rk_i := ruleKey{category: cat, rule: ruleIDs[i]}
				rk_j := ruleKey{category: cat, rule: ruleIDs[j]}
				if ruleCounts[rk_j] > ruleCounts[rk_i] {
					ruleIDs[i], ruleIDs[j] = ruleIDs[j], ruleIDs[i]
				}
			}
		}

		rules := make([]schema.SyncRedactionRuleGroup, 0, len(ruleIDs))
		for _, ruleID := range ruleIDs {
			rk := ruleKey{category: cat, rule: ruleID}
			items := ruleItems[rk]
			if items == nil {
				items = []schema.SyncRedactionItem{}
			}
			rules = append(rules, schema.SyncRedactionRuleGroup{
				RuleID:      ruleID,
				DisplayName: ruleDisplayName(ruleID),
				Count:       ruleCounts[rk],
				Items:       items,
			})
		}

		categories = append(categories, schema.SyncRedactionCategoryGroup{
			Category:   string(cat),
			TotalCount: catCounts[cat],
			Rules:      rules,
		})
	}

	resp := schema.SyncRedactionsResponse{
		Total:      len(matches), // total raw matches (before dedup)
		Categories: categories,
	}
	// The preview is what the consent step shows, so a preview that breaks
	// its own contract is refused rather than shown.
	if err := resp.Validate(); err != nil {
		refuseScan(w, failedScan("redaction preview: "+err.Error()))
		return
	}

	data, _ := json.Marshal(resp)
	w.Write(data)
}

// extractContext returns up to |count| lines before (negative) or after (positive) lineIdx.
// lineIdx is 0-based. Always returns a non-nil slice (empty, not null in JSON).
func extractContext(lines []string, lineIdx int, count int) []string {
	result := make([]string, 0)
	if count < 0 {
		start := lineIdx + count
		if start < 0 {
			start = 0
		}
		for i := start; i < lineIdx && i < len(lines); i++ {
			result = append(result, truncateLine(lines[i]))
		}
	} else {
		end := lineIdx + 1 + count
		if end > len(lines) {
			end = len(lines)
		}
		for i := lineIdx + 1; i < end; i++ {
			result = append(result, truncateLine(lines[i]))
		}
	}
	return result
}

// truncateLine truncates a line to 200 characters max for context display.
func truncateLine(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

// readTranscriptContent assembles scan input from the same capture as publication.
func (h *syncHandler) readTranscriptContent(ctx context.Context, sessionIDStr string) (string, error) {
	return h.readReviewContent(ctx, sessionIDStr, nil)
}

func (h *syncHandler) readReviewContent(ctx context.Context, sessionIDStr string, redactor redact.JSONRedactor) (string, error) {
	cfg, err := h.publishConfig()
	if err != nil {
		return "", err
	}
	document, err := h.readReviewDocument(ctx, sessionIDStr, cfg.Push.Fields, redactor, nil)
	return document.text, err
}

// reviewDocument is the text the consent scan runs over, with where each turn
// of the transcript lies in it.
type reviewDocument struct {
	text string
	// transcriptStart is where the transcript's review text starts in text,
	// after the metadata line.
	transcriptStart int
	spans           push.ReviewSpans
}

// locate names the turn, and the tool call when there is one, that holds the
// byte at offset in the document's text.
func (d reviewDocument) locate(offset int) (entryIndex int, toolCallID string, ok bool) {
	if offset < d.transcriptStart {
		return 0, "", false
	}
	return d.spans.Locate(offset - d.transcriptStart)
}

// readReviewDocument builds the text the consent scan runs over. It runs in
// passes: the load reads the store on ctx, and the two long passes each
// redact a whole document of the session in one engine call that cannot stop
// part way, the entries and then the transcript content. ctx is checked
// before each long pass and as the entries pass returns, so a scan whose
// client left stops after the pass it is in instead of running every
// remaining pass for nobody; the handler checks it again around detection.
//
// TestReviewScanStopsWithItsClient proves, through the handler, that a client
// leaving during each long pass stops the scan after it. Two checks here have
// a neighbour that stops the same client first, so no test tells them apart:
// a client already gone is stopped by the load or by the check before the
// entries pass, and the check as the entries pass returns only spares the
// builds that run before the check ahead of the document pass.
//
// job is told how much there is to cover before the first long pass, so who
// follows the scan sees a measured one from its start, and then how much the
// finished passes covered. The transcript is therefore built first, and a
// refusal to build it still waits for the entries pass, which answers before it.
func (h *syncHandler) readReviewDocument(ctx context.Context, sessionIDStr string, fields config.PushFieldVisibility, redactor redact.JSONRedactor, job *syncjobs.Job) (reviewDocument, error) {
	input, detail, err := push.LoadPublicationInput(ctx, h.store, sessionIDStr)
	if err != nil {
		return reviewDocument{}, err
	}
	if err := push.ValidatePublicationInput(input); err != nil {
		return reviewDocument{}, err
	}
	// The review scan must see the exact bytes the publish will carry, so it
	// builds the same envelope through the shared durable-first builder and
	// derives the same capability requirements the upload gate will enforce.
	// Building it can mark the metadata partial, so the entries keep the metadata
	// as it was stored for their own check.
	storedMetadata := input.Metadata
	content, contentErr := push.BuildPublishTranscriptContent(detail, &input.Metadata, input.Entries, defaults.PublishSchemaVersion, fields, input.SessionOrigin, input.UnreadParts)
	var entriesBytes, contentBytes int64
	if contentErr == nil {
		entriesBytes, contentBytes = jsonSize(job, input.Entries), jsonSize(job, content)
	}
	// The entries, the transcript, and the detection that runs over it.
	total := entriesBytes + 2*contentBytes
	job.Cover(0, total)
	if err := ctx.Err(); err != nil {
		return reviewDocument{}, err
	}
	// Validate the same recursive redaction used by publication before reporting
	// a successful scan. A metadata key collision must remain a failed scan.
	redacted, err := h.redactReviewEntries(redactor, input.Entries)
	if err != nil {
		return reviewDocument{}, err
	}
	if err := ctx.Err(); err != nil {
		return reviewDocument{}, err
	}
	if _, err := push.BuildTranscriptContentValidated(&storedMetadata, redacted, defaults.PublishSchemaVersion, fields, input.SessionOrigin); err != nil {
		return reviewDocument{}, err
	}
	if contentErr != nil {
		return reviewDocument{}, contentErr
	}
	metadata, err := push.MapMetadata(push.MapOptions{Meta: &input.Metadata, Metrics: input.Quality, Entries: input.Entries, Associations: input.Associations, Fields: fields.Resolve()})
	if err != nil {
		return reviewDocument{}, err
	}
	if _, err := push.ScanPublication(content); err != nil {
		return reviewDocument{}, err
	}
	if err := ctx.Err(); err != nil {
		return reviewDocument{}, err
	}
	job.Cover(entriesBytes, total)
	data, err := push.PublicationReviewText(content, redactor)
	if err != nil {
		return reviewDocument{}, err
	}
	job.Cover(entriesBytes+contentBytes, total)
	spans, err := push.PublicationReviewSpans(content)
	if err != nil {
		return reviewDocument{}, err
	}
	return reviewDocument{text: string(metadata) + "\n" + data, transcriptStart: len(metadata) + 1, spans: spans}, nil
}

// jsonSize is how many bytes a pass over value reads. It is 0 when nobody
// follows the scan.
func jsonSize(job *syncjobs.Job, value any) int64 {
	if job == nil {
		return 0
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return int64(len(encoded))
}

// redactReviewEntries redacts the session's entries as publication does, under
// the cap publication holds them to. A test that sets reviewInputCapBytes
// holds them to that smaller cap instead, to reach the too-large refusal
// without a document of that size.
func (h *syncHandler) redactReviewEntries(redactor redact.JSONRedactor, entries []schema.SessionEntry) ([]schema.SessionEntry, error) {
	if h.reviewInputCapBytes > 0 {
		return push.RedactEntriesWithInputCap(redactor, entries, h.reviewInputCapBytes)
	}
	return push.RedactEntries(redactor, entries)
}

// buildReplacementLookup builds a map from rule ID to replacement string.
func buildReplacementLookup() map[string]string {
	m := make(map[string]string, len(redact.Rules))
	for _, rule := range redact.Rules {
		m[rule.ID] = displayReplacement(rule.Replacement)
	}
	return m
}

// displayReplacement strips regex back-references ($1, ${2}, etc.) from a
// replacement string. These are expanded by ReplaceAllString during actual
// redaction but are meaningless when displayed in the UI.
func displayReplacement(replacement string) string {
	return backrefPattern.ReplaceAllString(replacement, "")
}

var backrefPattern = regexp.MustCompile(`\$\{?\d+\}?`)

// buildLineIndex returns byte offsets of each line start.
func buildLineIndex(content string) []int {
	starts := []int{0}
	for i, b := range content {
		if b == '\n' && i+1 < len(content) {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// offsetToLine converts a byte offset to a 1-based line number.
func offsetToLine(lineStarts []int, offset int) int {
	lo, hi := 0, len(lineStarts)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		if lineStarts[mid] <= offset {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return lo // 1-based: lo is the count of starts <= offset
}

// ruleDisplayName maps a rule ID to a short human-readable label.
// Used as the heading in the accordion rule group.
func ruleDisplayName(ruleID string) string {
	names := map[string]string{
		// Secrets
		"anthropic_key":              "Anthropic API Key",
		"openai_key":                 "OpenAI API Key",
		"github_pat":                 "GitHub Personal Access Token",
		"aws_access_key":             "AWS Access Key ID",
		"aws_secret_key":             "AWS Secret Key",
		"stripe_key":                 "Stripe API Key",
		"twilio_key":                 "Twilio API Key",
		"sendgrid_key":               "SendGrid API Key",
		"slack_token":                "Slack Token",
		"jwt_token":                  "JWT Token",
		"private_key_block":          "Private Key Block",
		"generic_api_key":            "Generic API Key",
		"bearer_token":               "Bearer Token",
		"basic_auth":                 "Basic Auth Credentials",
		"artifactory_api_token":      "Artifactory API Token",
		"artifactory_password":       "Artifactory Password",
		"azure_storage_key":          "Azure Storage Key",
		"discord_bot_token":          "Discord Bot Token",
		"gitlab_pat":                 "GitLab Personal Access Token",
		"gitlab_runner_registration": "GitLab Runner Token",
		"gitlab_cicd":                "GitLab CI/CD Token",
		"gitlab_incoming_mail":       "GitLab Mail Token",
		"gitlab_trigger":             "GitLab Trigger Token",
		"gitlab_agent":               "GitLab Agent Token",
		"gitlab_oauth_secret":        "GitLab OAuth Secret",
		"mailchimp_api_key":          "Mailchimp API Key",
		"npm_auth_token":             "npm Auth Token",
		"pypi_api_token":             "PyPI API Token",
		"pypi_test_token":            "PyPI Test Token",
		"square_oauth_secret":        "Square OAuth Secret",
		"telegram_bot_token":         "Telegram Bot Token",
		// PII
		"email":       "Email Address",
		"phone_us":    "Phone Number",
		"ssn":         "Social Security Number",
		"credit_card": "Credit Card Number",
		"ip_address":  "IP Address",
		// Paths
		"unix_home_path":      "Unix Home Path",
		"windows_home_path":   "Windows Home Path",
		"claude_project_slug": "Claude Project Slug",
		"peasant_host_slug":   "Peasant Host Slug",
	}
	if name, ok := names[ruleID]; ok {
		return name
	}
	// Fallback: title-case the rule ID.
	parts := strings.Split(ruleID, "_")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

// ruleDescription maps a rule ID to a human-readable description.
func ruleDescription(ruleID string) string {
	descriptions := map[string]string{
		// Secrets
		"anthropic_key":              "Anthropic API key detected",
		"openai_key":                 "OpenAI API key detected",
		"github_pat":                 "GitHub personal access token detected",
		"aws_access_key":             "AWS access key ID detected",
		"aws_secret_key":             "AWS secret key detected",
		"stripe_key":                 "Stripe API key detected",
		"twilio_key":                 "Twilio API key detected",
		"sendgrid_key":               "SendGrid API key detected",
		"slack_token":                "Slack token detected",
		"jwt_token":                  "JWT token detected",
		"private_key_block":          "Private key block detected",
		"generic_api_key":            "Generic API key detected",
		"bearer_token":               "Bearer token detected",
		"basic_auth":                 "Basic auth credentials detected",
		"artifactory_api_token":      "Artifactory API token detected",
		"artifactory_password":       "Artifactory password detected",
		"azure_storage_key":          "Azure storage key detected",
		"discord_bot_token":          "Discord bot token detected",
		"gitlab_pat":                 "GitLab personal access token detected",
		"gitlab_runner_registration": "GitLab runner registration token detected",
		"gitlab_cicd":                "GitLab CI/CD token detected",
		"gitlab_incoming_mail":       "GitLab incoming mail token detected",
		"gitlab_trigger":             "GitLab trigger token detected",
		"gitlab_agent":               "GitLab agent token detected",
		"gitlab_oauth_secret":        "GitLab OAuth application secret detected",
		"mailchimp_api_key":          "Mailchimp API key detected",
		"npm_auth_token":             "npm auth token detected",
		"pypi_api_token":             "PyPI API token detected",
		"pypi_test_token":            "PyPI test token detected",
		"square_oauth_secret":        "Square OAuth secret detected",
		"telegram_bot_token":         "Telegram bot token detected",
		// PII
		"email":       "Email address detected",
		"phone_us":    "Phone number detected",
		"ssn":         "Social security number detected",
		"credit_card": "Credit card number detected",
		"ip_address":  "IP address detected",
		// Paths
		"unix_home_path":      "Unix home directory path detected",
		"windows_home_path":   "Windows home directory path detected",
		"claude_project_slug": "Claude project path slug with username detected",
		"peasant_host_slug":   "Peasant host slug with username detected",
	}
	if desc, ok := descriptions[ruleID]; ok {
		return desc
	}
	// Fallback: humanize the rule ID.
	return strings.ReplaceAll(ruleID, "_", " ") + " detected"
}

// --------------------------------------------------------------------------
// POST /api/v1/sync/push — publish sessions and change who can read them
// --------------------------------------------------------------------------

func (h *syncHandler) handleSyncPush(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	if h.currentConfig() == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "store or config not available", "")
		return
	}

	// The request is typed and closed: an unknown field, such as a visibility or
	// a license a stale client still sends, is refused before anything runs.
	req, changes, err := decodeSyncPushRequest(r.Body)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error(), syncPushInvalidRequestCode)
		return
	}

	// Resolve and validate the requested level before credential access. Invalid
	// request data should produce the same 400 response whether or not this
	// workstation is authenticated.
	// Unfilled when absent, exactly as on the preview door above: no surface here
	// names a redaction level, so there is no second answer to keep in step.
	requestedLevel := redact.RedactionLevel(req.RedactionLevel)
	if requestedLevel != "" && !requestedLevel.IsValid() {
		writeJSONError(
			w,
			http.StatusBadRequest,
			invalidSyncPushLevelMessage(requestedLevel),
		)
		return
	}
	// The level arrives from the request body, so like the preview query it is a
	// REQUEST and is held to the offered set.
	//
	// It also resolves through the SAME shared policy the CLI push uses. Each of
	// the two push surfaces used to carry its own protection floor, and they were
	// set to different levels, so the same session published under the same
	// configuration was protected differently depending on which one sent it.
	// There is now one resolution and no floor argument for a surface to get
	// wrong. An unset level reaches it unfilled and resolves to the one default.
	if !config.RedactionLevelOffered(requestedLevel) {
		writeJSONError(w, http.StatusBadRequest, unofferedSyncPushLevelMessage(requestedLevel))
		return
	}
	level := config.ResolveRedactionPolicy(requestedLevel).Effective
	cfg, err := h.publishConfig()
	if err != nil {
		_ = json.NewEncoder(w).Encode(refusedPush(req, err))
		return
	}
	userPatterns, err := syncUserPatterns(cfg)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if h.store == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "store or config not available", "")
		return
	}

	// Load credentials.
	creds, err := h.credentials()
	if err != nil || creds == nil || !creds.IsValid() {
		writeAPIError(w, http.StatusUnauthorized, "not authenticated — run 'peasant village login' first", "")
		return
	}
	if creds.VillageURL == "" {
		writeAPIError(w, http.StatusBadRequest, "village URL not configured — run 'peasant village login' to set your village endpoint", "")
		return
	}

	// Create redactor.
	xdg := redact.XDGPaths{
		DataHome:   string(h.dataDir()),
		ConfigHome: string(h.configDir()),
		StateHome:  string(h.stateDir()),
	}
	redactor, err := redact.NewRedactor(level, userPatterns, xdg)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "create redactor: "+err.Error())
		return
	}

	client := village.NewVillageClient(creds.VillageURL, creds.APIKey, nil)

	// Resolve ~ in output base path (same as CLI cmd_push.go).
	resolvedOutput, resolveErr := ingest.NewResolvedPath(cfg.Output.BasePath)
	if resolveErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "resolve output path: "+resolveErr.Error())
		return
	}
	pushCfg := *cfg
	pushCfg.Output.BasePath = string(resolvedOutput)

	// The work belongs to this server from here: it goes on when the page that
	// asked for it goes, and the list of jobs shows it until it ends.
	jobs, err := h.jobs.StartPush(req.SessionIDs, req.Collectives)
	if errors.Is(err, syncjobs.ErrPushRunning) {
		refuseSyncJob(w, schema.SyncJobErrorPushRunning, err.Error()+"; nothing was sent for any session of this push; wait until it ends, or stop it, and publish again")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, err.Error()+"; nothing was sent", "")
		return
	}
	defer jobs.End()
	if h.working != nil {
		defer h.working()()
	}
	ctx, release := h.jobs.Detach(r.Context())
	defer release()

	// A publish from the local web is for collectives: a first publication
	// opens private with no license, and the collective steps decide who can
	// read it. An update keeps the audience and license it has.
	observations := collectiveobservations.New(collectiveobservations.Dependencies{Store: h.store, ConfigHome: h.configHome, NewIdentityReader: func(auth.Credentials) collectiveobservations.IdentityReader { return client }})
	pipeline, err := push.NewSharePipeline(h.store, client, creds, &pushCfg, redactor, req.SessionIDs, push.WithObservations(observations, time.Now), push.WithJobs(jobs))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "create push pipeline: "+err.Error())
		return
	}
	published, err := push.SharePublish{Pipeline: pipeline, Store: h.store, Village: client, Creds: creds}.Run(ctx, req.SessionIDs, changes)
	if err != nil {
		message := "push failed: " + err.Error()
		if errors.Is(err, push.ErrVillageUnanswered) {
			message = village.ForPeople(err)
		}
		writeJSONError(w, http.StatusInternalServerError, message)
		return
	}

	// Also push annotations (best-effort), but only the ones that belong to a
	// session this request published and nobody stopped. The user chose those
	// sessions; an annotation on any other session, or on no session at all, is
	// outside what they chose to share.
	if !published.Unanswered() {
		// They are redacted with the engine the transcripts of this request used.
		redaction := push.AnnotationRedaction{Redactor: redactor, Sent: push.NewSentAnnotations(h.stateDir(), creds), ConfigFile: h.configPath, LostUnseen: true}
		annotations, err := push.PushAnnotationsSelected(ctx, client, h.store, redaction, published.Annotations(), false, push.DefaultConcurrency)
		reportUnpublishedAnnotations(&published, annotations, err)
	}

	_ = json.NewEncoder(w).Encode(published.Response)
}

// reportUnpublishedAnnotations puts annotations that were not published in the
// answer and in the log. Only the log has the annotation and the cause.
func reportUnpublishedAnnotations(published *push.SharePublishResult, annotations *push.AnnotationPushSummary, err error) {
	if err == nil && len(annotations.Lost) > 0 {
		// The contract has no field to say this on a session that was published.
		slog.Warn("publish: annotations were not published because their message is gone", "annotations", annotations.Lost)
	}
	if err == nil {
		if len(annotations.FailedSessions) > 0 {
			err = fmt.Errorf("village refused %d annotation(s)", annotations.Errors)
			slog.Warn("publish: annotations were not published", "error", err)
			published.AnnotationsFailed(annotations.FailedSessions, err)
		}
		return
	}
	attributes := []any{"error", err}
	if stopped, ok := errors.AsType[*push.AnnotationsNotPublished](err); ok {
		attributes = append(attributes, "annotation_id", stopped.AnnotationID)
	}
	slog.Warn("publish: annotations were not published", attributes...)
	if failed, ok := errors.AsType[*push.AnnotationPushError](err); ok {
		published.AnnotationsFailed(failed.Sessions, err)
	}
}

// syncPushInvalidRequestCode marks a push request the typed contract refuses.
const syncPushInvalidRequestCode = "sync_push_invalid_request"

// syncPushRequestLimit bounds the push request body. A request names sessions
// and collectives by identifier, so a megabyte holds thousands of each.
const syncPushRequestLimit = 1 << 20

// nullCollectiveList says why the body is refused when it sends collectives,
// or one of its lists, as null. The contract declares them non-nullable, and
// the typed decode would read null as an omitted list, so it is checked on the
// raw body. It returns "" when the body sends no null list or is not an object.
func nullCollectiveList(raw []byte) string {
	var request struct {
		Collectives json.RawMessage `json:"collectives"`
	}
	if json.Unmarshal(raw, &request) != nil || request.Collectives == nil {
		return ""
	}
	if isJSONNull(request.Collectives) {
		return "collectives is null; omit it to keep each transcript's audience"
	}
	var lists struct {
		Add    json.RawMessage `json:"add"`
		Remove json.RawMessage `json:"remove"`
	}
	if json.Unmarshal(request.Collectives, &lists) != nil {
		return ""
	}
	if isJSONNull(lists.Add) {
		return "collectives.add is null; omit a list you do not change"
	}
	if isJSONNull(lists.Remove) {
		return "collectives.remove is null; omit a list you do not change"
	}
	return ""
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// decodeSyncPushRequest reads the typed push request strictly: one JSON object
// with only the declared fields, a valid session list, and collectives named by
// their Village identifier, each in one list. It runs before any read or send.
func decodeSyncPushRequest(body io.Reader) (schema.SyncPushRequest, push.CollectiveChanges, error) {
	var req schema.SyncPushRequest
	refuse := func(why string) (schema.SyncPushRequest, push.CollectiveChanges, error) {
		return schema.SyncPushRequest{}, push.CollectiveChanges{}, fmt.Errorf("what: the push request is not one this server accepts\nwhy: %s\nwhere: the JSON body of POST /api/v1/sync/push\nmeans: nothing was scanned, published, shared, or taken back\nfix: send {\"sessionIds\": [...], \"redactionLevel\"?: ..., \"collectives\"?: {\"add\"?: [...], \"remove\"?: [...]}} with no other field, then retry", why)
	}
	raw, err := io.ReadAll(io.LimitReader(body, syncPushRequestLimit+1))
	if err != nil {
		return refuse(fmt.Sprintf("the body could not be read: %v", err))
	}
	if len(raw) > syncPushRequestLimit {
		return refuse(fmt.Sprintf("the body is larger than %d bytes", syncPushRequestLimit))
	}
	if why := nullCollectiveList(raw); why != "" {
		return refuse(why)
	}
	if err := decodeStrict(bytes.NewReader(raw), &req); err != nil {
		why := fmt.Sprintf("the body could not be read as the typed request: %v", err)
		if strings.Contains(err.Error(), "unknown field") {
			why += "; the request names only sessions, a redaction level, and collectives, and carries no visibility or license, because publishing from the local web is for collectives"
		}
		return refuse(why)
	}
	if err := req.Validate(); err != nil {
		return refuse(err.Error())
	}
	var changes push.CollectiveChanges
	if req.Collectives != nil {
		for _, list := range []struct {
			name string
			ids  []schema.VillageUUID
		}{{"collectives.add", req.Collectives.Add}, {"collectives.remove", req.Collectives.Remove}} {
			for _, id := range list.ids {
				if !village.IsCollectiveID(id) {
					return refuse(fmt.Sprintf("%s names %q, which is not a village collective identifier; name each collective by its lowercase village UUID", list.name, id))
				}
			}
		}
		changes = push.CollectiveChanges{Add: req.Collectives.Add, Remove: req.Collectives.Remove}
	}
	return req, changes, nil
}

func invalidSyncRedactionsLevelMessage(level redact.RedactionLevel) string {
	return strings.Join([]string{
		fmt.Sprintf("what: redaction level %q is invalid", level),
		"why: " + config.OfferedRedactionLevelsSentence(),
		`where: query field "level" on GET /api/v1/sync/redactions`,
		"when: validating the request before transcript lookup, redactor construction, or scanning",
		"means: no scan was started and no transcript content was classified",
		"fix: set level to " + config.RedactionLevelChoicePhrase() + " and retry",
	}, "\n")
}

// unofferedSyncRedactionsLevelMessage answers a level that IS a known level but is
// not one a caller may ask for. It is a client error, not a server error: the
// request named something the product does not offer.
//
// The "why" line is chosen from the level's disposition rather than written once,
// because the two reasons are different facts and a single blended sentence would
// be false for one of them. A level this version cannot apply and a level it
// simply no longer offers are not the same refusal.
func unofferedSyncRedactionsLevelMessage(level redact.RedactionLevel) string {
	return strings.Join([]string{
		fmt.Sprintf("what: redaction level %q is not a level this version offers", level),
		unofferedLevelReason(level, "a preview at that level would not describe any run Peasant can perform"),
		`where: query field "level" on GET /api/v1/sync/redactions`,
		"when: validating the request before transcript lookup, redactor construction, or scanning",
		"means: no scan was started and no transcript content was classified",
		"fix: set level to " + config.RedactionLevelChoicePhrase() + " and retry",
	}, "\n")
}

// unofferedLevelReason is the "why:" line for a level a caller may not ask for.
//
// The reason itself comes from config.RedactionRefusalReason - the same call the
// CLI's typed refusals make - so the two request surfaces and the command line
// cannot answer the same question differently. This wrapper adds only the "why:"
// prefix the local API's message shape uses.
//
// It used to restate the reason here instead. Nothing compared the two, each was
// pinned by its own fixtures, and a maintainer improving one would have shipped a
// green suite in which the CLI and POST /api/v1/sync/push gave different accounts
// of why the same level was refused.
func unofferedLevelReason(level redact.RedactionLevel, consequence string) string {
	return "why: " + config.RedactionRefusalReason(level, consequence)
}

func invalidSyncPushLevelMessage(level redact.RedactionLevel) string {
	return strings.Join([]string{
		fmt.Sprintf("what: redaction level %q is invalid", level),
		"why: " + config.OfferedRedactionLevelsSentence(),
		`where: JSON field "redactionLevel" on POST /api/v1/sync/push`,
		"when: validating the request before credential access, redactor construction, or push setup",
		"means: no scan or push was started and no content left the machine",
		"fix: set redactionLevel to " + config.RedactionLevelChoicePhrase() + " and retry",
	}, "\n")
}

// unofferedSyncPushLevelMessage refuses a push naming a level a caller may not
// ask for, rather than publishing under a level other than the one requested.
func unofferedSyncPushLevelMessage(level redact.RedactionLevel) string {
	return strings.Join([]string{
		fmt.Sprintf("what: redaction level %q is not a level this version offers", level),
		unofferedLevelReason(level, "publishing at it would not apply the protection the request named"),
		`where: JSON field "redactionLevel" on POST /api/v1/sync/push`,
		"when: validating the request before credential access, redactor construction, or push setup",
		"means: no scan or push was started and no content left the machine",
		"fix: set redactionLevel to " + config.RedactionLevelChoicePhrase() + " and retry",
	}, "\n")
}

// --------------------------------------------------------------------------
// POST /api/v1/sync/login — start village OAuth login flow
// --------------------------------------------------------------------------

func (h *syncHandler) handleSyncLogin(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	// If already fully authenticated (valid creds + village URL), nothing to do.
	creds, err := h.credentials()
	if err == nil && creds != nil && creds.IsValid() && creds.VillageURL != "" {
		_ = json.NewEncoder(w).Encode(schema.SyncLoginResponse{Status: schema.SyncLoginAlreadyAuthenticated})
		return
	}

	// Resolve village URL using the same precedence as the CLI:
	// env var → config file → production default.
	villageURL := defaults.DefaultVillageURL.String()
	if cfg := h.currentConfig(); cfg != nil && cfg.Village.URL != "" {
		villageURL = cfg.Village.URL
	}

	// Clear any stale credentials so auth.Login doesn't short-circuit with
	// "already logged in" when creds exist but are invalid/expired.
	_ = auth.ClearCredentialsFrom(h.configHome)

	// The login opens the browser and waits for the callback in the background.
	// pending says that the sign-in started, so the answer waits until it has:
	// one that could not start is reported here, not to a page that polls until
	// its own wait ends.
	started, failed := make(chan struct{}), make(chan error, 1)
	login, run := h.signIn.begin(), h.login
	if run == nil {
		run = auth.LoginWith
	}
	go func() {
		// The login carries its own wait, and its error log goes to this
		// server's state directory.
		ready := false
		if _, loginErr := run(context.Background(), auth.LoginOptions{
			VillageURL: villageURL, ConfigHome: h.configHome, StateHome: h.stateHome,
			OnReady: func() { ready = true; close(started) },
		}); loginErr != nil {
			slog.Error("village login failed", "err", loginErr)
			if !ready {
				failed <- loginErr
				return
			}
			h.signIn.end(login, loginErr)
		}
	}()
	select {
	case <-started:
	case loginErr := <-failed:
		writeSignInRefusal(w, loginErr)
		return
	}

	_ = json.NewEncoder(w).Encode(schema.SyncLoginResponse{Status: schema.SyncLoginPending})
}

// writeSignInRefusal answers a sign-in that could not start: the cause in plain
// words and where the details are. The page says that the sign-in did not
// finish, so the text does not repeat it.
func writeSignInRefusal(w http.ResponseWriter, err error) {
	failure, ok := auth.AsLoginError(err)
	if !ok {
		writeAPIError(w, http.StatusInternalServerError, err.Error(), "")
		return
	}
	message := failure.Cause() + "."
	if failure.LogPath != "" {
		message += " details are in " + failure.LogPath
	}
	if failure.Failure == auth.LoginFailureUnreachable {
		writeAPIError(w, http.StatusBadGateway, message, villageUnreachableCode)
		return
	}
	writeAPIError(w, http.StatusInternalServerError, message, "")
}

// --------------------------------------------------------------------------
// POST /api/v1/sync/ingest — run ingest pipeline
// --------------------------------------------------------------------------

func (h *syncHandler) handleSyncIngest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	start, launch, err := h.reserveIngest(false, nil)
	switch {
	case errors.Is(err, errIngestNoConfig):
		writeJSONError(w, http.StatusServiceUnavailable, "config not available")
		return
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	case start.AlreadyRunning:
		writeJSONError(w, http.StatusConflict, "ingest already running")
		return
	}
	// Every saved setup session whose finish panel is still open watches this run
	// too: the run reports its start and its end under each session's id.
	h.kickstartFeed.run(launch, nil)

	json.NewEncoder(w).Encode(map[string]string{"status": "running"})
}

// errIngestNoConfig is the refusal to import without a configuration.
var errIngestNoConfig = errors.New("config not available")

// ingestStart is what claiming the import found: AlreadyRunning is true when an
// import was already running and nothing was claimed.
type ingestStart struct {
	AlreadyRunning bool
}

// reserveIngest claims the whole-machine import POST /api/v1/sync/ingest runs.
// The claim is made (a request that arrives now finds an import running) and the
// returned launch starts the run, which reports its final state to observe when
// observe is not nil: idle with the counts of sessions written, or failed with
// the reason. launch is nil unless the import was claimed. A caller that must
// publish something before the import can speak, such as the end of a saved
// setup session, launches after it has.
//
// preflight refuses to claim, with the reason, when the import could not start
// (see ingestPreflight): an invalid saved selection, a redaction level this
// version cannot apply, or a store that is behind and needs the upgrade a
// server never runs. preflight false keeps the route's
// long-standing behavior: such a configuration is reported by the run, in the
// status route, not by the request that started it.
//
// groups is the list the import was started from, by project, so the status route
// can say how far each one is; nil when it was not started from a list.
func (h *syncHandler) reserveIngest(preflight bool, groups *ingest.ReadGroups) (ingestStart, func(observe func(schema.LocalKickstartIngest)), error) {
	cfg := h.currentConfig()
	if cfg == nil {
		return ingestStart{}, nil, errIngestNoConfig
	}
	if preflight {
		if err := h.ingestPreflight(cfg); err != nil {
			return ingestStart{}, nil, err
		}
	}

	h.mu.Lock()
	if h.ingestStatus == "running" || h.sessionIngest {
		h.mu.Unlock()
		return ingestStart{AlreadyRunning: true}, nil, nil
	}

	progState := ingest.NewProgressState()
	if groups != nil {
		progState.GroupReads(*groups)
	}
	h.ingestStatus = "running"
	h.ingestProgress = progState
	h.ingestResult = nil
	h.ingestWritten = ingest.WrittenCounts{}
	h.ingestNote = ""
	h.ingestError = nil
	h.mu.Unlock()

	launch := func(observe func(schema.LocalKickstartIngest)) {
		run := h.ingestRun
		if run == nil {
			run = h.runIngestPipeline
		}
		go func() {
			run(progState)
			if observe != nil {
				observe(h.ingestWire())
			}
		}()
	}
	return ingestStart{}, launch, nil
}

// ingestWire is the finished import as the kickstart topic reports it: idle with
// the counts of sessions written and, when the saved selection withheld
// sessions, the note that says so, or failed with the reason.
func (h *syncHandler) ingestWire() schema.LocalKickstartIngest {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ingestStatus == "error" || h.ingestError != nil {
		message := "the import ended without a reason"
		if h.ingestError != nil {
			message = h.ingestError.Error()
		}
		return schema.LocalKickstartIngest{State: schema.LocalKickstartIngestFailed, Error: message}
	}
	return schema.LocalKickstartIngest{State: schema.LocalKickstartIngestIdle, Note: h.ingestNote, New: h.ingestWritten.New, Updated: h.ingestWritten.Updated}
}

// ingestPreflight is the one place that decides whether an import can start. It
// runs the checks the run itself makes before it reads a source or opens the
// store, so a caller that asks first is told what the run would be told, and
// nothing is claimed for an import that would refuse at once.
func (h *syncHandler) ingestPreflight(cfg *config.Config) error {
	if err := checkIngestable(cfg); err != nil {
		return err
	}
	return h.refuseBehindStore()
}

// refuseBehindStore refuses an import while the store is behind the schema
// this build needs, or still owes a recount an earlier upgrade did not
// finish. A server never upgrades the store: there is no terminal watching
// it. The check only reads, so a refused import changes no byte, and the
// refusal is the one store.Open gives a behind store: it names the terminal
// command that runs the upgrade. This is defensive: the server refuses a
// behind store at start, so the refusal means the store fell behind under a
// running server.
func (h *syncHandler) refuseBehindStore() error {
	return store.RefuseBehind(string(h.dbPath()))
}

// checkIngestable refuses a configuration the import cannot apply, before any
// source is read: an invalid saved selection, or a redaction level this version
// cannot apply.
func checkIngestable(cfg *config.Config) error {
	if err := config.ValidateSelection(cfg.Selection); err != nil {
		return fmt.Errorf("the import was not started because the saved selection is invalid, found in internal/api.checkIngestable before any source was read: %w; no source was read or imported and nothing was changed; choose the sessions to import again in setup (or run `peasant kickstart`), then import again", err)
	}
	// Refuse an import under a level this version cannot apply, rather than
	// storing transcripts the user believes were anonymised at import time. No
	// supported level redacts while ingest writes: that is the deferred redaction
	// model, and redaction happens on the way out.
	if !config.RedactionLevelSupported(cfg.Redaction.Level) {
		return &config.UnsupportedRedactionLevelError{
			Level:     cfg.Redaction.Level,
			Source:    "the loaded configuration",
			Operation: "the web ingest",
			Step:      "before any transcript was read or written",
			Impact:    "Nothing was imported and nothing already imported was changed.",
		}
	}
	return nil
}

// --------------------------------------------------------------------------
// POST /api/v1/sync/ingest/session?session_id=X — re-index one session
// --------------------------------------------------------------------------

// defaultSessionIngestTimeout bounds one session re-index. One session takes
// seconds; a run that has not finished by then is stopped and reported.
const defaultSessionIngestTimeout = 2 * time.Minute

// handleSyncIngestSession re-reads one recorded session into the local index
// and answers when it is done. The publish popup runs it when the scan refused
// the session's stored index, then scans again. It reads and writes the local
// index only, and it relaxes no reader: the scan that follows runs every check
// it ran before. It answers within its timeout, so the caller never waits on a
// run that outlived the server.
func (h *syncHandler) handleSyncIngestSession(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("session_id")
	id, err := ingest.NewSessionID(raw)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "re-indexing a session needs a valid session_id; nothing was changed", "session_id_invalid")
		return
	}
	if h.store == nil || h.currentConfig() == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "the local index is not available, so this session cannot be re-indexed; restart peasant and retry", "store_unavailable")
		return
	}
	row, err := h.store.SessionByID(r.Context(), id.String())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, fmt.Sprintf("reading this session from the local index: %v; nothing was changed; retry", err), "session_read_failed")
		return
	}
	if row == nil {
		writeAPIError(w, http.StatusNotFound, "this session is not recorded on this computer, so there is nothing to re-index; run peasant ingest, then retry", "session_not_recorded")
		return
	}
	harness := ingest.Harness(row.ModelHarness)
	if _, ok := ingest.DefaultAdapterRegistry[harness]; !ok {
		writeAPIError(w, http.StatusUnprocessableEntity, fmt.Sprintf("this session was recorded by %q, which this version cannot read again; nothing was changed; update peasant and retry", row.ModelHarness), "session_harness_unknown")
		return
	}

	h.mu.Lock()
	if h.ingestStatus == "running" || h.sessionIngest {
		h.mu.Unlock()
		writeAPIError(w, http.StatusConflict, "another index update is running on this computer; retry when it finishes", "ingest_running")
		return
	}
	h.sessionIngest = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.sessionIngest = false
		h.mu.Unlock()
	}()

	timeout := h.sessionIngestTimeout
	if timeout <= 0 {
		timeout = defaultSessionIngestTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	built, err := h.newIngestPipeline(ingest.NewProgressState(), &ingestSessionScope{id: id, harness: harness})
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error(), "session_ingest_failed")
		return
	}
	defer built.release()
	started := time.Now()
	result, err := built.pipeline.Run(ctx)
	if errors.Is(err, ingest.ErrHarvestRunning) {
		writeAPIError(w, http.StatusConflict, "another harvest is running on this data dir (for example `peasant harvest` in a terminal); the previous index was kept; retry when it finishes", "ingest_running")
		return
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		writeAPIError(w, http.StatusGatewayTimeout, fmt.Sprintf("re-indexing this session took longer than %s and was stopped; the previous index was kept; retry, or run peasant harvest --session %s", timeout, id), "session_ingest_timeout")
		return
	}
	if err != nil {
		// A scope miss already states why the id could not be used and the
		// command that fixes it; the popup shows both instead of a quoted Go
		// error.
		var scopeErr *ingest.SessionScopeError
		if errors.As(err, &scopeErr) {
			writeAPIError(w, http.StatusUnprocessableEntity, fmt.Sprintf("re-indexing this session: %s; %s", scopeErr.Reason(), scopeErr.FixLine()), "session_ingest_refused")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, fmt.Sprintf("re-indexing this session: %v; the previous index was kept", err), "session_ingest_failed")
		return
	}
	if failure := sessionIngestFailure(result, id); failure != "" {
		writeAPIError(w, http.StatusUnprocessableEntity, failure, "session_ingest_refused")
		return
	}
	// The run reports what it could not read as diagnostics and carries on:
	// a recording it cannot capture again leaves the stored copy to be
	// re-indexed instead. The notes say so; the scan that follows decides.
	// Only this session's diagnostics are notes: the run also reports on the
	// stored sessions it was scoped away from.
	// A recording line the run could not parse is named on its own, so the
	// popup can say the copy being published stops before it.
	notes := make([]string, 0, len(result.Diagnostics))
	unreadable := make([]sessionIngestUnreadable, 0)
	for _, diagnostic := range result.Diagnostics {
		if strings.Contains(diagnostic.Location, id.String()) || strings.Contains(diagnostic.Message, id.String()) {
			notes = append(notes, diagnostic.Message)
			if line, ok := ingest.MalformedJSONLRecordLine(diagnostic.Message); ok {
				unreadable = append(unreadable, sessionIngestUnreadable{Line: line, Reason: diagnostic.Message})
			}
		}
	}
	// A recording that is recorded but no longer readable keeps its stored copy.
	// `open` says so on one stderr line; the popup shows the same line as a note,
	// so the user knows why the copy it is about to publish did not change.
	if result.ScopeReport != nil {
		if member, ok := result.ScopeReport.SelectedMember(id); ok {
			if line := member.UnreadableOpenLine(); line != "" {
				notes = append(notes, line)
			}
		}
	}
	// The run can finish while leaving the stored copy in place: the recording
	// may be gone, or the new capture may have been refused and the previous
	// index preserved. The popup would otherwise repeat the same re-index
	// action against the same evidence. Say that the run did not replace the
	// copy and name the step that can still change it.
	if evidenceErr := h.storedEvidenceStillRefused(r.Context(), id); storedEvidenceRefusal(evidenceErr) {
		notes = append(notes, storedEvidenceStillRefusedNote(evidenceErr))
	}
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	_ = json.NewEncoder(w).Encode(sessionIngestResponse{Status: "done", Duration: time.Since(started).Round(time.Millisecond).String(), Notes: notes, Unreadable: unreadable})
}

// sessionIngestResponse is a finished one-session re-index.
type sessionIngestResponse struct {
	Status   string   `json:"status"`
	Duration string   `json:"duration"`
	Notes    []string `json:"notes"`
	// Unreadable names the recording lines the run could not read; the copy
	// being published stops before the first of them.
	Unreadable []sessionIngestUnreadable `json:"unreadable"`
}

// sessionIngestUnreadable is one recording line a re-index could not read.
type sessionIngestUnreadable struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

// sessionIngestFailure is why a scoped run did not re-index the session, or
// empty when it did. A session the run never reached is a failure too: its
// recording is no longer where the source reads.
// storedEvidenceStillRefused applies the publication reader's strict evidence
// check to the stored copy after a one-session re-index. It reports the exact
// reason the share scan would still refuse the session, so the response can
// name a step that changes the outcome instead of inviting the same re-index.
func (h *syncHandler) storedEvidenceStillRefused(ctx context.Context, id ingest.SessionID) error {
	entries, err := h.store.ListEntries(ctx, id)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, err := ingest.RetainedUnknownOf(entry); err != nil {
			return err
		}
	}
	return nil
}

func storedEvidenceRefusal(err error) bool {
	if err == nil {
		return false
	}
	var integrity *ingest.EvidenceIntegrityError
	var legacy *ingest.LegacyPositionUnavailableError
	return errors.As(err, &integrity) || errors.As(err, &legacy)
}

func storedEvidenceStillRefusedNote(evidenceErr error) string {
	return fmt.Sprintf("the stored copy still fails the publication evidence check after re-indexing: %v; the re-index did not replace it, so re-indexing it again will not change it. Restore or repair the original recording and re-index, or re-capture this session.", evidenceErr)
}

func sessionIngestFailure(result *ingest.PipelineResult, id ingest.SessionID) string {
	// A recorded session whose source is gone is not a failure: the run kept the
	// stored copy, and the response carries the same warning `open` prints.
	if result.ScopeReport != nil {
		if member, ok := result.ScopeReport.SelectedMember(id); ok && member.Outcome == ingest.LocateStoredUnreadable {
			return ""
		}
	}
	reached := false
	for _, session := range result.Sessions {
		if session.SessionID != id {
			continue
		}
		reached = true
		if failure := session.Failure(); failure != nil {
			return fmt.Sprintf("re-indexing this session: %v", failure)
		}
	}
	for _, entry := range result.IndexLog {
		if entry.SessionID == id && entry.ErrorMessage != nil && *entry.ErrorMessage != "" {
			return fmt.Sprintf("indexing this session: %s", *entry.ErrorMessage)
		}
	}
	if !reached {
		return "this session's recording was not found where its source is read, so it cannot be re-indexed; the previous index was kept"
	}
	return ""
}

// runIngestPipeline constructs and runs the full ingest pipeline, mirroring
// the pattern from buildFTUEIngestRunner in cmd/peasant/cmd_kickstart.go.
func (h *syncHandler) runIngestPipeline(progState *ingest.ProgressState) {
	built, err := h.newIngestPipeline(progState, nil)
	if err != nil {
		h.setIngestError(err)
		return
	}
	defer built.release()

	result, err := built.pipeline.Run(context.Background())
	appendSelectionConflictDiagnostics(result, built.conflicts, h.selectionConfigPath())
	if errors.Is(err, ingest.ErrHarvestRunning) {
		h.setIngestError(fmt.Errorf("another harvest is running on this data dir (for example `peasant harvest` in a terminal); retry when it finishes"))
		return
	}
	if err != nil {
		h.setIngestError(fmt.Errorf("pipeline failed: %w", err))
		return
	}
	h.finishIngest(result, built)
}

// finishIngest records what a run that came to its end did. A few sessions that
// couldn't be imported are said beside the counts. A run that could not write
// any more failed: what it stored stays, and trying again brings in the rest.
func (h *syncHandler) finishIngest(result *ingest.PipelineResult, built *builtIngest) {
	if result.DiskFull() {
		h.setIngestError(errors.New(ingest.DiskFullReason))
		return
	}
	written := result.Written(func(id ingest.SessionID) bool { return built.storedBefore[id.String()] })
	notes := make([]string, 0, 2)
	if failed := result.Summary.Errors; failed > 0 {
		notes = append(notes, fmt.Sprintf("%d %s couldn't be imported.", failed, defaults.SessionWord(failed)))
	}
	if withheld := built.conflicts.Summary(h.selectionConfigPath()); withheld != "" {
		notes = append(notes, withheld)
	}
	h.mu.Lock()
	h.ingestStatus = "done"
	h.ingestResult = result
	h.ingestWritten = written
	h.ingestNote = strings.Join(notes, " ")
	h.mu.Unlock()
}

// ingestSessionScope narrows an ingest run to one recorded session.
type ingestSessionScope struct {
	id      ingest.SessionID
	harness ingest.Harness
}

// selectionConfigPath is the configuration file a withheld-conflict notice names.
func (h *syncHandler) selectionConfigPath() string {
	return h.configPath
}

// builtIngest is an import ready to run, with what it needs around the run.
type builtIngest struct {
	pipeline *ingest.Pipeline
	// release closes the store the pipeline writes through.
	release func()
	// conflicts names sessions the saved selection withheld because its rules
	// disagree. It is nil unless the selection filter was installed.
	conflicts *selectionfilter.ConflictRecorder
	// storedBefore holds the ids of the sessions the store held, with their
	// transcript, before the run.
	// Only a whole-machine import reads the store for it; a session scope leaves
	// it nil.
	storedBefore map[string]bool
}

// newIngestPipeline builds the ingest pipeline the web routes run. A nil scope
// runs every configured source and, when the saved selection is selected,
// applies that selection. A session scope reads that session's harness source
// only and processes that session only, re-reading its recording even when the
// index looks current, and does not apply the saved selection.
func (h *syncHandler) newIngestPipeline(progState *ingest.ProgressState, scope *ingestSessionScope) (*builtIngest, error) {
	cfg := h.currentConfig()
	if cfg == nil {
		return nil, errIngestNoConfig
	}
	if err := checkIngestable(cfg); err != nil {
		return nil, err
	}
	fs := &ingest.OSFileSystem{}
	git := &ingest.ExecGitResolver{}

	// Build source configs from the loaded config.
	sources := buildWebSourceConfigs(cfg)
	if scope != nil {
		source, ok := sources[scope.harness]
		if !ok {
			return nil, fmt.Errorf("the %s source is not enabled in config.yaml, so this session's recording cannot be read again; nothing was changed; enable sources.%s and retry", scope.harness, scope.harness)
		}
		sources = map[defaults.Harness]ingest.SourceConfig{scope.harness: source}
	}

	outputPath := cfg.Output.BasePath
	if outputPath == "" {
		outputPath = string(h.dataDir())
	}
	resolvedOutput, err := ingest.NewResolvedPath(outputPath)
	if err != nil {
		return nil, fmt.Errorf("resolve output path: %w", err)
	}

	staleness := cfg.StalenessWindow()

	pipelineCfg := ingest.PipelineConfig{
		Sources:            sources,
		OutputDir:          resolvedOutput,
		StalenessThreshold: staleness,
		Write:              cfg.Write,
		// Always on: the pipeline stores the run's profile with its audit row.
		IndexProfiler: &ingest.IndexProfiler{},
		Progress:      progState,
	}
	if scope != nil {
		// The same scope as `peasant harvest --session <id> --force`: related
		// sessions are included by default, the harness narrows the source, and
		// the force re-reads a recording whose index looks current. The command
		// prefix always carries this handler's data directory, so a message's
		// suggested commands read the store this run wrote.
		sessionScope, err := ingest.NewSessionScope([]ingest.SessionID{scope.id}, ingest.RelatedInclude)
		if err != nil {
			return nil, fmt.Errorf("build the one-session scope for the web ingest: %w; nothing was changed", err)
		}
		pipelineCfg.Scope = &sessionScope
		pipelineCfg.Command = "harvest"
		pipelineCfg.CommandPrefix = clicommand.Prefix(clicommand.Binding{DataDir: string(h.dataDir())})
		pipelineCfg.Harness = &scope.harness
		pipelineCfg.Force = true
	}

	// Open DB and wire analytics stages.
	dataDir := string(h.dataDir())
	if err := os.MkdirAll(dataDir, defaults.PrivateDirPerm); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	// The same store a CLI harvest writes through, so this run indexes at the
	// managed revision and can re-index what a harvest stored.
	storeOptions, err := store.ManagedGenerationOptions(string(resolvedOutput))
	if err != nil {
		return nil, err
	}
	// A server never upgrades the store: there is no terminal watching it.
	// The run asks again at the point it would open the store: a run that was
	// not asked first (the import route, a one-session re-index) is refused
	// here, and so is a store that fell behind since the caller asked, or
	// under a running server. The refusal names the terminal command that
	// runs the upgrade, and the store is not opened.
	if err := h.refuseBehindStore(); err != nil {
		return nil, err
	}
	db, err := store.Open(string(h.dbPath()), append(storeOptions, store.WithWriteConfig(cfg.Write))...)
	if err != nil {
		return nil, fmt.Errorf("open analytics store: %w", err)
	}

	// A full import reads what the store holds before it writes anything: the
	// finish panel counts a session as new or updated by whether its row was
	// there, and the selection filter judges a stored session by the branch the
	// setup tree lists it under.
	var storedBefore map[string]bool
	var selectionConflicts *selectionfilter.ConflictRecorder
	if scope == nil {
		stored, readErr := db.AllIngestedSessions(context.Background())
		if readErr != nil {
			_ = db.Close()
			return nil, fmt.Errorf("read the sessions the local store already holds: %w; the import did not start and nothing was changed; fix the store error above and retry", readErr)
		}
		if storedBefore, readErr = db.ReadableSessionIDs(context.Background()); readErr != nil {
			_ = db.Close()
			return nil, fmt.Errorf("read which stored sessions have a transcript: %w; the import did not start and nothing was changed; fix the store error above and retry", readErr)
		}
		// The saved selection applies to a full import. An explicit session
		// re-index keeps the allowlist scope of `peasant harvest --session`
		// and does not.
		if cfg.Selection.Mode == config.SelectionModeSelected {
			refreshed, err := onboarding.RefreshKnownProjects(context.Background(), cfg, h.configPath, git, true)
			if err != nil {
				slog.Warn("what identifies the known projects was not saved", "error", err)
			}
			filter, recorder := selectionfilter.New(refreshed, git, ingest.NewPhysicalPathResolver(), selectionfilter.WithRecordings(fs),
				selectionfilter.WithKnownSessions(discovery.NewStoreKnownSessions(stored), staleness))
			pipelineCfg.PrepareSessionFilter = filter.Prepare
			pipelineCfg.SessionFilter = filter.Match
			pipelineCfg.SessionExclusionFilter = filter.Excludes
			selectionConflicts = recorder
		}
	}

	pipelineCfg.Validator = db
	// Automatic ownership follows the signed-in account, from the same store
	// this run writes. A signed-out server keeps working and claims nothing.
	pipelineOptions := append(db.PipelineOptions(),
		ingest.WithRunLock(filepath.Join(string(h.dataDir()), ingest.RunLockFileName)),
		ingest.WithRunLockNoWait(),
		ingest.WithIndexers(ingest.NewIndexerRegistry(fs, ingest.IndexerRegistryOptions{})),
		ingest.WithAnalyzer(metrics.NewEngineWithModels(db, db)),
		ingest.WithClassifier(metrics.AutomaticAnnotations(db, db)),
		ingest.WithLogger(db),
		ingest.WithIndexLogger(db),
		// Commit detection is part of ingest, not an opt-in harvest flag: the
		// web ingest must store the same session_commits a CLI harvest does, or
		// the transcript it publishes can never match the pull requests its own
		// commits are in.
		ingest.WithGitDiffAnalyzer(ingest.NewExecGitDiffAnalyzer()),
	)
	if snapshot, claimErr := auth.CaptureCredentials(context.Background(), h.configHome); claimErr == nil {
		pipelineOptions = append(pipelineOptions, ingest.WithSessionClaimer(db.AutomaticSessionClaimer(snapshot)))
	} else if !errors.Is(claimErr, auth.ErrSignedOut) {
		slog.Warn("web ingest: local ownership claim is off for this run", "error", claimErr)
	}
	pipeline, err := ingest.NewPipeline(fs, git, ingest.DefaultAdapterRegistry, pipelineCfg, pipelineOptions...)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("create pipeline: %w", err)
	}
	return &builtIngest{pipeline: pipeline, release: func() { _ = db.Close() }, conflicts: selectionConflicts, storedBefore: storedBefore}, nil
}

// setIngestError records a pipeline error under the mutex. A full disk is said
// in plain words; the log keeps which write met it.
func (h *syncHandler) setIngestError(err error) {
	if err = ingest.ExplainDiskFull(&ingest.OSFileSystem{}, string(h.dataDir()), err); ingest.DiskFull(err) {
		slog.Error("web ingest: the disk is full", "error", err)
		err = errors.New(ingest.DiskFullReason)
	}
	h.mu.Lock()
	h.ingestStatus = "error"
	h.ingestError = err
	h.mu.Unlock()
}

// buildWebSourceConfigs builds source configs from the application config,
// mirroring cmd/peasant/cmd_harvest.go:buildSourceConfigs.
func buildWebSourceConfigs(cfg *config.Config) map[defaults.Harness]ingest.SourceConfig {
	sources := map[defaults.Harness]ingest.SourceConfig{}

	for harness := range ingest.DefaultAdapterRegistry {
		configured, ok := cfg.Sources.Provider(harness)
		if !ok || !configured.Enabled {
			continue
		}
		var paths []ingest.ResolvedPath
		for _, p := range configured.Paths {
			rp, err := ingest.NewResolvedPath(p)
			if err == nil {
				paths = append(paths, rp)
			}
		}
		sources[harness] = ingest.SourceConfig{Paths: paths, Enabled: true}
	}

	return sources
}

// ingestProject is how many of one project's sessions a running or finished
// import has read. The rows are there only for an import that was started from a
// session list, once it has found what to read, and they add up to the reading
// stage's counts. The page can't work them out: it knows which sessions were
// chosen, not which of them the run reads or has read.
type ingestProject struct {
	// Label is the project's name as the list shows it.
	Label string `json:"label"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

// --------------------------------------------------------------------------
// GET /api/v1/sync/ingest/status — poll ingest pipeline state
// --------------------------------------------------------------------------

func (h *syncHandler) handleSyncIngestStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	h.mu.Lock()
	status := h.ingestStatus
	prog := h.ingestProgress
	result := h.ingestResult
	written := h.ingestWritten
	ingestErr := h.ingestError
	h.mu.Unlock()

	if status == "" {
		status = "idle"
	}

	resp := map[string]any{"status": status}

	if prog != nil {
		snap, groups := prog.SnapshotReads()
		// An import that failed says why and lists no project: a project it had
		// read would look finished.
		if len(groups) > 0 && ingestErr == nil {
			projects := make([]ingestProject, len(groups))
			for i, group := range groups {
				projects[i] = ingestProject{Label: group.Label, Done: group.Done, Total: group.Total}
			}
			resp["projects"] = projects
		}
		progress := make(map[string]any, len(snap))
		for stage, sp := range snap {
			progress[stage.String()] = map[string]any{
				"total": sp.Total,
				"done":  sp.Done,
				"ended": sp.Ended,
			}
		}
		resp["progress"] = progress
	}

	if result != nil {
		resp["result"] = map[string]any{
			"new":     written.New,
			"updated": written.Updated,
			// Local API contract unchanged: excluded sessions stay in "unchanged".
			"unchanged": written.Unchanged + result.Summary.ExcludedBySelection,
			"errors":    result.Summary.Errors,
			"indexed":   result.Summary.Indexed,
			"computed":  result.Summary.Computed,
			"duration":  result.Duration.String(),
		}
	}

	if ingestErr != nil {
		resp["error"] = ingestErr.Error()
	}

	data, _ := json.Marshal(resp)
	w.Write(data)
}
