package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// syncSessionEntry is one pushable session row together with the sync status
// the grouped sync read renders for it.
type syncSessionEntry struct {
	row      ingest.PushSessionRow
	status   schema.SyncStatus
	identity store.ParentIdentityRow
	// hold says why a held row waits; it is empty on every other row.
	hold schema.SyncHoldReason
}

// loadSyncEntries applies the sync predicate and status policy the grouped sync
// read offers: every pushable session (one with metrics) is listed, and a
// session whose publication metadata is not a verified capture is held. The
// grouped read and its member replay both read through this ONE function, so a
// member page cannot offer a session the list withholds. lacking names the
// sessions whose published version lacks messages.
func loadSyncEntries(ctx context.Context, db syncSessionReader, lacking func([]string) map[string]int) ([]syncSessionEntry, error) {
	sessions, err := db.AllPushableSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("api.loadSyncEntries: query pushable sessions for the local sync list: %w; no sync rows were returned; retry, and if the failure repeats inspect the Peasant store", err)
	}
	identities, err := db.SyncParentIdentities(ctx, sessions)
	if err != nil {
		return nil, fmt.Errorf("api.loadSyncEntries: read durable parent identities for the local sync list: %w; no sync rows returned; retry after verifying the store", err)
	}
	identityByID := make(map[string]store.ParentIdentityRow, len(identities))
	for _, identity := range identities {
		identityByID[identity.SessionID] = identity
	}

	heldMap := make(map[string]bool)
	held, heldErr := db.SessionsWithoutMetrics(ctx)
	if heldErr == nil {
		for _, session := range held {
			heldMap[session.SessionID] = true
		}
	}

	ids := make([]string, len(sessions))
	for i, session := range sessions {
		ids[i] = session.SessionID
	}
	lacks := lacking(ids)
	metadata, metadataErr := push.LoadPublicationMetadata(ctx, db, sessions)
	entries := make([]syncSessionEntry, 0, len(sessions))
	for _, session := range sessions {
		input := metadata[session.SessionID]
		metadataReady := metadataErr == nil && push.PublicationMetadataReady(input) && input.Readiness == ingest.PublicationReady
		status, hold := computeSyncStatus(session, heldMap[session.SessionID], metadataReady, lacks[session.SessionID] > 0)
		entries = append(entries, syncSessionEntry{row: session, status: status, hold: hold, identity: identityByID[session.SessionID]})
	}
	return entries, nil
}

// syncGroupedReader is the store surface the grouped sync view needs beyond the
// flat predicate: the durable grouping evidence (purpose and immediate owner)
// and the redaction-safe preview each SessionSummary carries. *store.Store is
// the production implementation.
type syncGroupedReader interface {
	syncSessionReader
	projectRemotesReader
	GroupingEvidenceForSessions(ctx context.Context, sessionIDs []string) (map[string]store.GroupingEvidenceRow, error)
	FirstUserMessageBulk(ctx context.Context, sessionIDs []string) (map[string]string, error)
	SessionTitlesBulk(ctx context.Context, sessionIDs []string) (map[string]string, error)
	// ClaudeTeammates reads the recorded Claude Code teammate identity for the
	// same page. A missing key means the session carries no recorded spawn edge.
	ClaudeTeammates(ctx context.Context, sessionIDs []string) (map[string]schema.SessionTeammate, error)
	// ArtifactOwners resolves each named artifact's projected identity from
	// its claim pointer, in bulk.
	ArtifactOwners(ctx context.Context, claimIDByArtifact map[string]*string) (map[string]*schema.LocalArtifactIdentity, error)
}

// gatherGroupedSyncCandidates builds the registered GroupedRouteSync predicate.
// The candidate set is the pushable set, projected into the shared grouped row
// shape with its Sync mirror. Helper grouping then applies the SAME partition
// the sessions route applies: helper_review candidates become members of their
// owner group, every other session stays an ordinary transcript row. A helper
// that is not pushable never enters the flat set, so it contributes no row and
// no count.
func (h *syncHandler) gatherGroupedSyncCandidates(ctx context.Context, filters GroupedFilters) ([]GroupedCandidate, error) {
	if filters.Variant != GroupedRouteSync {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: route variant %q is not the sync chooser route; the grouped sync list cannot replay another route's predicate; request view=grouped from /api/v1/sync/sessions", filters.Variant)
	}
	reader, ok := any(h.store).(syncGroupedReader)
	if !ok || h.store == nil {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: the local store is unavailable while the grouped sync chooser list was requested; no sessions were returned because push eligibility and grouping evidence cannot be read; start Peasant with its normal store and retry")
	}

	entries, err := loadSyncEntries(ctx, reader, func(ids []string) map[string]int { return h.lackingMessages(ctx, reader, ids) })
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return []GroupedCandidate{}, nil
	}

	// The chooser lists every pushable session. The saved kickstart selection
	// is not a browsing predicate: it decides what Peasant ingests next and
	// what an installed hook may publish, not which ingested sessions the
	// chooser may show. Origin scope is deliberately NOT
	// applied here: the sync route's predicate is the pushable set, and helper
	// sessions are agent-driven by definition.

	ids := make([]string, len(entries))
	for i := range entries {
		ids[i] = entries[i].row.SessionID
	}
	evidence, err := reader.GroupingEvidenceForSessions(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: read durable grouping evidence for the sync chooser: %w; no grouped rows were returned; retry, and if the failure repeats inspect the Peasant store", err)
	}
	previews, err := reader.FirstUserMessageBulk(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: read session previews for the sync chooser: %w; no grouped rows were returned; retry, and if the failure repeats inspect the Peasant store", err)
	}
	titles, err := reader.SessionTitlesBulk(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: read stored session titles for the sync chooser: %w; no grouped rows were returned; retry, and if the failure repeats inspect the Peasant store", err)
	}
	teammates, err := reader.ClaudeTeammates(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: read recorded teammate evidence for the sync chooser: %w; no grouped rows were returned; retry, and if the failure repeats inspect the Peasant store", err)
	}
	claimBySession := make(map[string]*string, len(entries))
	for _, entry := range entries {
		claimBySession[entry.row.SessionID] = entry.row.OwnerClaimID
	}
	owners, err := reader.ArtifactOwners(ctx, claimBySession)
	if err != nil {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: read artifact owner evidence for the sync chooser: %w; no grouped rows were returned; retry, and if the failure repeats inspect the Peasant store", err)
	}
	names, err := readProjectNames(ctx, reader)
	if err != nil {
		return nil, fmt.Errorf("api.syncHandler.gatherGroupedSyncCandidates: read project names for the sync chooser: %w; no grouped rows were returned; retry, and if the failure repeats inspect the Peasant store", err)
	}

	candidates := make([]GroupedCandidate, 0, len(entries))
	for _, entry := range entries {
		row := entry.row
		ev := evidence[row.SessionID]
		summary, syncSummary, buildErr := buildSyncGroupedRow(entry, names.of(row.ProjectHash, row.ProjectName), ev, previews[row.SessionID], teammateFor(teammates, row.SessionID), ownerFor(owners, row.SessionID))
		if buildErr != nil {
			return nil, buildErr
		}
		candidate := GroupedCandidate{
			Summary:    summary,
			Title:      titles[row.SessionID],
			StartMs:    row.StartMs,
			StableID:   row.SessionID,
			HostSlug:   row.HostSlug,
			Harness:    row.ModelHarness,
			Purpose:    ev.Purpose,
			OwnerState: ev.OwnerState,
			Sync:       &syncSummary,
		}
		if ev.OwnerTargetLocalID != nil {
			candidate.OwnerTargetLocalID = *ev.OwnerTargetLocalID
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

// buildSyncGroupedRow derives the matching SessionSummary/LocalSyncSummary pair
// for one pushable row from the SAME database read, so the schema's mirror check
// (identity, harness, project, tokens, turn count, optional input count and the
// teammate identity) can only hold or fail closed here rather than downstream.
// The teammate is one read's answer, so both summaries carry the same pointer
// and cannot disagree about it.
//
// project is the name a list shows. It stays in these two summaries: a publish
// names its sessions by id and builds the record from the stored metadata.
func buildSyncGroupedRow(entry syncSessionEntry, project string, ev store.GroupingEvidenceRow, preview string, teammate *schema.SessionTeammate, owner *schema.LocalArtifactIdentity) (schema.SessionSummary, schema.LocalSyncSummary, error) {
	row := entry.row
	parentID, unresolved := syncParentMarkers(entry.identity)
	projectHash, hashErr := schema.NewProjectHash(row.ProjectHash)
	if hashErr != nil {
		return schema.SessionSummary{}, schema.LocalSyncSummary{}, fmt.Errorf("api.buildSyncGroupedRow: session %q has an invalid stored project hash %q while building the sync chooser row: %w; run `peasant ingest verify` and repair the store, then retry", row.SessionID, row.ProjectHash, hashErr)
	}
	harness := schema.Harness(row.ModelHarness)
	start := time.UnixMilli(row.StartMs)
	summary := schema.SessionSummary{
		ID:                    row.SessionID,
		Harness:               harness,
		StartTime:             start.UTC(),
		DurationMins:          float64(row.DurationMs) / 60000,
		TotalTokens:           row.TokensTotal,
		TurnCount:             row.TurnCount,
		ConversationTurnCount: conversationTurnCountWire(row.ConversationTurnCount),
		InputSubmissionCount:  ev.InputSubmissionCount,
		ToolCallCount:         row.ToolCalls,
		// The sync arm validates Project against Sync.ProjectName, so both carry
		// the same name.
		Project:          project,
		ProjectHash:      projectHash,
		Preview:          preview,
		SessionOrigin:    schema.SessionOrigin(row.SessionOrigin),
		Purpose:          ev.Purpose,
		ParentSessionID:  parentID,
		ParentUnresolved: unresolved,
		Teammate:         teammate,
		Owner:            owner,
		AdapterVersion:   adapterVersionFor(row.AdapterVersion),
	}
	syncSummary := schema.LocalSyncSummary{
		ID:                    row.SessionID,
		Harness:               harness,
		ProjectName:           project,
		ProjectHash:           projectHash,
		HostSlug:              row.HostSlug,
		StartTime:             start.UTC().Format(time.RFC3339),
		DurationMs:            row.DurationMs,
		TotalTokens:           row.TokensTotal,
		TurnCount:             row.TurnCount,
		ConversationTurnCount: conversationTurnCountWire(row.ConversationTurnCount),
		Model:                 row.ModelID,
		InputSubmissionCount:  ev.InputSubmissionCount,
		SyncStatus:            entry.status,
		HoldReason:            entry.hold,
		PreviouslyPushed:      row.PushedAt != nil,
		ParentSessionID:       parentID,
		ParentUnresolved:      unresolved,
		Teammate:              teammate,
		Owner:                 owner,
		AdapterVersion:        adapterVersionFor(row.AdapterVersion),
	}
	return summary, syncSummary, nil
}

func syncParentMarkers(identity store.ParentIdentityRow) (*string, *bool) {
	if identity.ParentUnresolved {
		return nil, &identity.ParentUnresolved
	}
	if identity.ParentIdentity != "" {
		return &identity.ParentIdentity, nil
	}
	return nil, nil
}

// groupedListReader is the server seam the grouped sync read uses. It returns a
// page's candidate set together with the store revision the page carries,
// which Server.groupedListCandidates decides, and mints the member scope of
// each rendered helper group.
type groupedListReader interface {
	groupedScopeIssuer
	groupedListCandidates(ctx context.Context, filters GroupedFilters, page int) ([]GroupedCandidate, string, error)
}

// serveGroupedSyncSessions answers GET /api/v1/sync/sessions?view=grouped. It
// assembles the same opt-in grouped payload the sessions route serves, over the
// exact sync predicate, and attaches each rendered group's opaque member scope
// so the registered member operation can replay the sync route rather than the
// sessions route. The page and its size come from query, which the route
// already parsed and validated against the schema contract; this function
// never reads the raw URL again, so the contract's paging rules are the only
// ones applied.
func (h *syncHandler) serveGroupedSyncSessions(w http.ResponseWriter, r *http.Request, query schema.LocalSyncSessionsQuery) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	if h.groupedReads == nil {
		writeAPIError(w, http.StatusServiceUnavailable,
			"Grouped sync sessions could not be listed because no grouped list reader is wired in api.syncHandler.serveGroupedSyncSessions, which ran while view=grouped was requested. No rows were returned, because a group without a replayable scope cannot be expanded safely. Omit view=grouped for the Home read, or restart Peasant with its normal server wiring, then retry.",
			"grouped_unavailable")
		return
	}
	page := query.EffectivePage()
	perPage, err := query.EffectivePageSize()
	if err != nil {
		// The route parsed and validated query against the contract, which
		// refuses a page size outside the closed set, so this is a server
		// defect, not a request the caller can correct.
		writeDiscoveryError(w, "api.syncHandler.serveGroupedSyncSessions: the validated grouped sync query carried no usable page size", err)
		return
	}
	filters := GroupedFilters{Variant: GroupedRouteSync}
	candidates, revision, err := h.groupedReads.groupedListCandidates(r.Context(), filters, page)
	if errors.Is(err, errGroupedSourceUnregistered) {
		writeAPIError(w, http.StatusServiceUnavailable,
			"Grouped sync sessions could not be listed because no grouped sync source is registered in api.syncHandler.serveGroupedSyncSessions, which ran while view=grouped was requested. No rows were returned, because an unregistered route cannot be replayed for member expansion. Omit view=grouped for the Home read, or restart Peasant with its store configured, then retry.",
			"grouped_unavailable")
		return
	}
	if err != nil {
		writeDiscoveryError(w, "failed to fetch grouped sync sessions", err)
		return
	}
	payload, err := buildGroupedListPayload(filters, candidates, page, perPage, revision, h.groupedReads)
	if err != nil {
		logProviderFailure("grouped sync sessions: a request failed", err)
		writeAPIError(w, http.StatusInternalServerError,
			"Grouped sync sessions could not be assembled because the grouped projection failed in internal/api.serveGroupedSyncSessions after the sync rows were read. No grouped response was returned, because a partial list would misstate the counts. Refresh the share chooser; if the failure repeats, inspect the Peasant server logs.",
			"grouped_projection_failure")
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}
