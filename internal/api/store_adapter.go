package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/peasant-labs/peasant/internal/codemap"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/projectlabel"
	"github.com/peasant-labs/peasant/internal/sessionorigin"
	"github.com/peasant-labs/peasant/internal/sessionvisibility"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/schema"
)

// ErrSessionNotFound reports that a validated session identifier names no
// stored session. Callers map it to an honest not-found response rather than a
// server error; it never means the caller lacked permission.
var ErrSessionNotFound = errors.New("session not found")

// displayProjectName prefers the row's git remote (formatted "host:owner/repo"
// by projectlabel) over its already-coalesced canonical-cwd-or-hash value, so
// every session-level Project field the API exposes matches the same naming
// preference as the Map/Review project picker.
func displayProjectName(canonicalRemote *string, fallback string) string {
	remote := ""
	if canonicalRemote != nil {
		remote = *canonicalRemote
	}
	return projectlabel.Label(remote, fallback)
}

// projectRemotesReader is the store read that says which projects have a git
// remote. *store.Store is the production implementation.
type projectRemotesReader interface {
	ProjectRemotes(ctx context.Context) (map[string]string, error)
}

// projectNames holds the recorded git remotes by project hash. It names a
// project for a read whose rows carry only the recorded folder.
type projectNames map[string]string

func readProjectNames(ctx context.Context, db projectRemotesReader) (projectNames, error) {
	return db.ProjectRemotes(ctx)
}

// of gives a project the name every other list gives it; recorded is its
// folder, or its hash when no folder was recorded.
func (n projectNames) of(projectHash, recorded string) string {
	remote := n[projectHash]
	return displayProjectName(&remote, recorded)
}

// StoreDataProvider adapts a store.Store to the DataProvider interface.
// It maps store-native row types to the API payload types expected by
// the server and WebSocket hub.
type StoreDataProvider struct {
	store *store.Store
	// codemap serves the Map/Review surfaces; wired with the
	// production gitops repository factory and codegraph builder in
	// NewStoreDataProvider (see store_adapter_map.go).
	codemap    *codemap.Service
	visibility sessionvisibility.Policy
	// pathIdentityResolver resolves stored session worktrees into exact clone
	// identities before user-facing discovery matching.
	pathIdentityResolver ingest.PathIdentityResolver
	fs                   ingest.FileSystem
	managedRoot          string
	// qualityAnalysis caches the library summary and the personal medians at
	// one store revision; the quality page and the transcript read share it.
	qualityAnalysis qualityAnalysisCache
}

// NewStoreDataProvider creates a StoreDataProvider backed by the given store,
// reading available captured content from SQLite. Filesystem/root arguments are
// retained for compatibility and never gate stored content reads.
func NewStoreDataProvider(s *store.Store, visibility sessionvisibility.Policy, managedRoots ...string) *StoreDataProvider {
	return NewStoreDataProviderWithFSAndResolver(s, visibility, &ingest.OSFileSystem{}, ingest.NewPhysicalPathResolver(), managedRoots...)
}

// NewStoreDataProviderWithFS retains injectable filesystem arguments for caller
// compatibility. SessionByID reads available content only from SQLite.
func NewStoreDataProviderWithFS(s *store.Store, visibility sessionvisibility.Policy, fs ingest.FileSystem, managedRoots ...string) *StoreDataProvider {
	return NewStoreDataProviderWithFSAndResolver(s, visibility, fs, ingest.NewPhysicalPathResolver(), managedRoots...)
}

// NewStoreDataProviderWithFSAndResolver is NewStoreDataProvider with injectable
// filesystem and physical-path boundaries. Production constructors supply the
// real implementations; focused discovery tests can supply deterministic ones.
func NewStoreDataProviderWithFSAndResolver(
	s *store.Store,
	visibility sessionvisibility.Policy,
	fs ingest.FileSystem,
	resolver ingest.PathIdentityResolver,
	managedRoots ...string,
) *StoreDataProvider {
	if resolver == nil {
		resolver = ingest.NewPhysicalPathResolver()
	}
	managedRoot := ""
	if len(managedRoots) > 0 {
		managedRoot = managedRoots[0]
	}
	return &StoreDataProvider{
		store:                s,
		codemap:              newCodemapService(s, resolver),
		visibility:           visibility,
		pathIdentityResolver: resolver,
		fs:                   fs,
		managedRoot:          managedRoot,
	}
}

// Compile-time interface guard.
var _ DataProvider = (*StoreDataProvider)(nil)

// Sessions returns all sessions mapped from store rows to ingest.Session.
func (p *StoreDataProvider) Sessions(ctx context.Context) ([]ingest.Session, error) {
	rows, err := p.store.AllSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: sessions: %w", err)
	}

	sessions := make([]ingest.Session, 0, len(rows))
	for i := range rows {
		visible, err := p.discoverableSessionRow(&rows[i])
		if err != nil {
			return nil, fmt.Errorf("store adapter: sessions visibility: %w", err)
		}
		if visible {
			sessions = append(sessions, sessionRowToSession(&rows[i]))
		}
	}
	return sessions, nil
}

// SessionSummaries returns the lightweight session summaries a person may be
// OFFERED: the discovery list, scoped by index readiness and the declared
// session origin. The saved kickstart selection is NOT applied: it decides what
// Peasant ingests next, not which already-ingested rows the library shows.
func (p *StoreDataProvider) SessionSummaries(ctx context.Context) ([]SessionSummary, error) {
	rows, err := p.listedSessionRows(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: session summaries: %w", err)
	}
	return p.summariesFromRows(ctx, rows)
}

// listedSessionRows reads the stored sessions the discovery lists show. The
// sessions list and the project list's counts both read it, so a project's
// count is the number of its sessions in the list.
func (p *StoreDataProvider) listedSessionRows(ctx context.Context) ([]store.SessionRow, error) {
	rows, err := p.store.AllSessions(ctx)
	if err != nil {
		return nil, err
	}

	visibleRows := make([]store.SessionRow, 0, len(rows))
	for i := range rows {
		// A session that has neither completed an index pass nor activated a
		// managed generation has a metrics row (so a turn count exists) but no
		// entries yet, so opening it would show no turns. Withhold it from
		// every discovery list until it is viewable; a session with an active
		// managed generation (including incomplete_new) is viewable via its
		// settled prefix preview. This is a discovery gate, not access control:
		// SessionSummariesByID (the deep-link path) deliberately does not apply
		// it, so a held identifier still resolves. Counts derive from this same
		// visible set, so the list and its "N sessions" total cannot disagree.
		if !rows[i].Viewable() {
			continue
		}
		visible, err := p.discoverableSessionRow(&rows[i])
		if err != nil {
			return nil, fmt.Errorf("discovery scope: %w", err)
		}
		if visible {
			visibleRows = append(visibleRows, rows[i])
		}
	}
	return visibleRows, nil
}

// SessionSummariesByID returns summaries for exactly the named sessions, in the
// order they were named. It is the link-resolution path, deliberately OUTSIDE
// the discovery machinery: it applies NEITHER origin scope nor any selection,
// because the caller is not browsing — it already holds the identifiers.
// Discovery scope decides what a person is OFFERED; it has never decided what
// they may OPEN.
//
// An identifier that names no stored session is OMITTED rather than reported as
// an error, so one stale link inside an evidence set cannot fail the resolution
// of the sessions that do exist. An empty request returns an empty result.
//
// It shares summariesFromRows with the list path, so the two cannot drift in
// WHAT a summary contains; they differ only in WHICH rows they return.
func (p *StoreDataProvider) SessionSummariesByID(ctx context.Context, ids []string) ([]SessionSummary, error) {
	if len(ids) == 0 {
		return []SessionSummary{}, nil
	}
	// Resolve through one parameterized exact-ID query, bounded to the named
	// identifiers. Link resolution must never scan or materialize the whole
	// stored library to test at most a couple of targets; the shared
	// summariesFromRows below keeps this path's projection identical to the
	// list path. The preview lookup is likewise scoped to the requested IDs.
	rows, err := p.store.SessionsByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("store adapter: session summaries by id: %w", err)
	}
	requested := ResolveByID(rows, ids, func(row store.SessionRow) string { return row.SessionID })
	return p.summariesFromRows(ctx, requested)
}

// summariesFromRows is the ONE row-to-summary construction site. Both the
// discovery list and the by-id link resolution build their payload here, so a
// field added to one is present in the other by construction.
func (p *StoreDataProvider) summariesFromRows(ctx context.Context, rows []store.SessionRow) ([]SessionSummary, error) {
	// Collect session IDs for a single bulk preview query.
	sessionIDs := make([]string, len(rows))
	for i := range rows {
		sessionIDs[i] = rows[i].SessionID
	}

	// FirstUserMessageBulk reads the requested IDs in bounded IN(...) batches.
	// Sessions with no indexed user entry are omitted from the map (empty preview).
	previews, err := p.store.FirstUserMessageBulk(ctx, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("store adapter: session summaries preview: %w", err)
	}

	// The recorded teammate identity is evidence for the same page: the read
	// answers only for these identifiers, and a missing key means the session
	// carries no recorded spawn edge. Both arms of this one construction site
	// therefore carry it, exactly as they carry the preview.
	teammates, err := p.store.ClaudeTeammates(ctx, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("store adapter: session summaries teammate evidence: %w", err)
	}

	claimBySession := make(map[string]*string, len(rows))
	for i := range rows {
		claimBySession[rows[i].SessionID] = rows[i].OwnerClaimID
	}
	owners, err := p.store.ArtifactOwners(ctx, claimBySession)
	if err != nil {
		return nil, fmt.Errorf("store adapter: session summaries owner evidence: %w", err)
	}

	summaries := make([]SessionSummary, len(rows))
	for i := range rows {
		row := &rows[i]
		projectHash, hashErr := schema.NewProjectHash(row.ProjectHash)
		if hashErr != nil {
			return nil, fmt.Errorf("store adapter: session summary %q has invalid stored project hash %q while mapping the sessions wire payload: %w; run `peasant ingest verify` and repair the store before retrying", row.SessionID, row.ProjectHash, hashErr)
		}
		s := SessionSummary{
			ID:                    row.SessionID,
			Harness:               defaults.Harness(row.ModelHarness),
			StartTime:             time.UnixMilli(row.StartMs).UTC(),
			DurationMins:          row.DurationMinutes,
			TotalTokens:           row.TokensTotal,
			TurnCount:             row.TurnCount,
			ConversationTurnCount: conversationTurnCountWire(row.ConversationTurnCount),
			ToolCallCount:         row.ToolCalls,
			Project:               displayProjectName(row.CanonicalRemote, row.ProjectName),
			ProjectHash:           projectHash,
			Preview:               previews[row.SessionID],
			// The producer's declaration travels with the summary, so a consumer
			// reads a decision instead of re-deriving one from turn shapes.
			SessionOrigin: schema.SessionOrigin(row.SessionOrigin),
		}
		if row.Outcome != nil {
			s.Outcome = *row.Outcome
		}
		s.ParentSessionID = row.ParentID
		s.Teammate = teammateFor(teammates, row.SessionID)
		s.Owner = ownerFor(owners, row.SessionID)
		s.AdapterVersion = adapterVersionFor(row.AdapterVersion)
		summaries[i] = s
	}
	return summaries, nil
}

// adapterVersionFor carries a stored producer stamp to the wire, copying the
// value so a summary never aliases the row's storage. A non-positive stamp is
// omitted: the column CHECK already forbids it, and the wire refuses it.
func adapterVersionFor(stored *int) *int {
	if stored == nil || *stored <= 0 {
		return nil
	}
	v := *stored
	return &v
}

// ownerFor returns the projected identity for one artifact, or the unknown
// identity when the bulk read named none for it.
func ownerFor(owners map[string]*schema.LocalArtifactIdentity, id string) *schema.LocalArtifactIdentity {
	if owner, ok := owners[id]; ok && owner != nil {
		return owner
	}
	return &schema.LocalArtifactIdentity{Kind: schema.LocalArtifactIdentityKindUnknown}
}

// teammateFor returns the recorded teammate identity for one session, or nil
// when the evidence read named none. The pointer names a value copied out of
// the read's map, so callers cannot alias the map's storage.
func teammateFor(teammates map[string]schema.SessionTeammate, sessionID string) *schema.SessionTeammate {
	teammate, ok := teammates[sessionID]
	if !ok {
		return nil
	}
	return &teammate
}

// sessionCandidate projects a stored row onto the visibility package's input.
func (p *StoreDataProvider) sessionCandidate(row *store.SessionRow) sessionvisibility.Candidate {
	remote := ""
	if row.CanonicalRemote != nil {
		remote = *row.CanonicalRemote
	}
	branch := ""
	if row.GitBranch != nil {
		branch = *row.GitBranch
	}
	parent := ""
	if row.ParentID != nil {
		parent = *row.ParentID
	}
	return sessionvisibility.Candidate{
		SessionID:       ingest.SessionID(row.SessionID),
		Harness:         defaults.Harness(row.ModelHarness),
		GitRemote:       remote,
		ProjectName:     row.ProjectName,
		ClonePath:       p.resolveSessionClonePath(row),
		GitBranch:       branch,
		Origin:          sessionorigin.Origin(row.SessionOrigin),
		ParentSessionID: ingest.SessionID(parent),
	}
}

// SelectionScopeByID reports, for each named session stored on this computer,
// whether the saved selection admits it for INGEST and PUSH metadata. It reads
// the complete identity cohort, including nonpushable clone evidence, but
// evaluates only the named rows. An identifier that names no stored session is absent
// from the map. The publication read uses it to describe the saved ingest/push
// selector; it is never a reason to withhold the session, and no browsing
// surface may use it to narrow a list.
func (p *StoreDataProvider) SelectionScopeByID(ctx context.Context, ids []string, resolver ingest.RepositoryIdentityResolver) (map[string]bool, error) {
	if len(ids) == 0 {
		return map[string]bool{}, nil
	}
	cohort, err := p.store.HomeIdentityCohort(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: selection scope by id: %w", err)
	}
	rows := make([]store.SessionRow, len(cohort))
	for i := range cohort {
		rows[i] = cohort[i].Identity
	}
	return storedSelectionMembership(ctx, rows, ids, p.visibility.Selection(), resolver)
}

// discoverableSessionRow applies the origin discovery scope. It backs the
// surfaces a person picks from: the REST sessions list, the WebSocket sessions
// channel, and therefore the /share chooser. The saved kickstart selection is
// not consulted anywhere on that path.
func (p *StoreDataProvider) discoverableSessionRow(row *store.SessionRow) (bool, error) {
	return p.visibility.VisibleForDiscovery(p.sessionCandidate(row))
}

func (p *StoreDataProvider) resolveSessionClonePath(row *store.SessionRow) ingest.ClonePath {
	raw := row.GitWorktree
	// SessionRow.ProjectName is the canonical cwd when one exists and otherwise
	// the project hash. A hash is display fallback, not path evidence.
	if raw == "" && row.ProjectName != row.ProjectHash {
		raw = row.ProjectName
	}
	if raw == "" || p.pathIdentityResolver == nil {
		return ""
	}
	resolved, err := p.pathIdentityResolver.Resolve(raw)
	if err != nil {
		// Stored paths can disappear. Keep discovery available, but do not cast
		// unavailable text into exact identity or fall back from a recorded
		// worktree to a possibly different project path.
		return ""
	}
	return resolved
}

// SessionByID returns a single session by ID, or an error if not found.
// Populates Turns from session_entries for the trajectory view.
// Uses one content snapshot, including git_remote, pushed_at and project_path.
//
// This is the read behind every MOUNTED previewer: the WebSocket session_detail
// channel and the kickstart preview pane. It therefore reads the content the
// database actually holds, with no full-capture, publication-readiness,
// recovery or native-source gate. A session whose capture is still bounded is
// previewed from its stored projection instead of being refused; export and
// publication keep the strict reader, so a preview never certifies content.
// The payload shape is unchanged: completeness is not reported on the wire.
func (p *StoreDataProvider) SessionByID(ctx context.Context, id string) (*ingest.Session, error) {
	// The raw identifier is validated once, here at the boundary it arrives
	// through, instead of being cast further down where nothing can vouch for
	// it. This is the WebSocket's subscription id and the kickstart pane's
	// highlighted row, both of which reach us as untyped text.
	sessionID, err := ingest.NewSessionID(id)
	if err != nil {
		return nil, fmt.Errorf("store adapter: session by id: %w", err)
	}
	snapshot, err := p.store.ReadSessionAvailable(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("store adapter: session by id: %w", err)
	}
	if snapshot == nil {
		return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	detailRow := snapshot.Detail
	s := sessionRowToSession(&detailRow.SessionRow)

	// Populate detail-specific fields from the extended row.
	s.Project = detailRow.ProjectName
	s.Model = detailRow.ModelID
	if detailRow.GitBranch != nil {
		s.GitBranch = *detailRow.GitBranch
	}
	if detailRow.GitRemote != nil {
		s.GitRemote = *detailRow.GitRemote
	}
	s.ProjectPath = detailRow.ProjectPath
	s.PushedAt = detailRow.PushedAt

	if snapshot.Metrics != nil {
		full := snapshot.Metrics.QualityMetrics
		s.Metadata.Quality = &full
	}
	imageFacts, factErr := p.store.ImageFacts(ctx, sessionID)
	if factErr != nil {
		return nil, fmt.Errorf("store adapter: session %q image rows could not be joined before session-detail emission: %w", id, factErr)
	}
	projection, validationErr := transcript.EntriesToProjectionValidated(snapshot.Entries, transcript.ProjectionOptions{Harness: s.Harness, BoundedPreview: !store.PublishableWithOmissions(snapshot.Capture), ImageFacts: imageFacts})
	if validationErr != nil {
		return nil, fmt.Errorf("store adapter: session %q observed model evidence is invalid before session-detail emission: %w", id, validationErr)
	}
	s.Turns = projection.Turns
	s.NativeMetadata = projection.NativeMetadata
	s.RetainedUnknown = projection.RetainedUnknown
	s.Diagnostics = projection.Diagnostics

	return &s, nil
}

// ChildSessionsForParent returns child (subagent) session references for a parent session.
func (p *StoreDataProvider) ChildSessionsForParent(ctx context.Context, parentID string) ([]ChildSessionRef, error) {
	rows, err := p.store.ChildSessionsForParent(ctx, parentID)
	if err != nil {
		return nil, fmt.Errorf("store adapter: child sessions: %w", err)
	}
	refs := make([]ChildSessionRef, len(rows))
	for i, r := range rows {
		remote := r.CanonicalRemote
		refs[i] = ChildSessionRef{
			ID:        r.SessionID,
			StartTime: time.UnixMilli(r.StartMs).UTC(),
			Project:   projectlabel.Label(remote, r.ProjectName),
		}
	}
	return refs, nil
}

// DashboardMetrics returns dashboard aggregates from the store.
func (p *StoreDataProvider) DashboardMetrics(ctx context.Context) (*DashboardPayload, error) {
	rows, err := p.store.AllSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: dashboard sessions: %w", err)
	}
	harnessBreakdown := make(map[ingest.Harness]int)
	var totalTokens, totalTurns int
	var totalDuration float64
	for i := range rows {
		row := &rows[i]
		totalTokens += row.TokensTotal
		totalTurns += row.ConversationTurnCount
		totalDuration += row.DurationMinutes
		harnessBreakdown[defaults.Harness(row.ModelHarness)]++
	}
	avgDuration, avgTurns := 0.0, 0.0
	if len(rows) > 0 {
		avgDuration = totalDuration / float64(len(rows))
		avgTurns = float64(totalTurns) / float64(len(rows))
	}

	return &DashboardPayload{
		TotalSessions:      len(rows),
		TotalTokens:        totalTokens,
		AvgDurationMins:    avgDuration,
		HarnessBreakdown:   harnessBreakdown,
		AvgTurnsPerSession: avgTurns,
		AcceptanceRate:     0.0, // v1: requires outcome inference from v2
	}, nil
}

// TrendsData returns daily summary data mapped to the trends payload.
func (p *StoreDataProvider) TrendsData(ctx context.Context) (*TrendsPayload, error) {
	rows, err := p.store.AllSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: trends sessions: %w", err)
	}
	type dayAggregate struct{ tokens, sessions int }
	byDay := make(map[string]dayAggregate)
	var totalTokens, totalSessions int
	for i := range rows {
		date := time.UnixMilli(rows[i].StartMs).UTC().Format("2006-01-02")
		agg := byDay[date]
		agg.tokens += rows[i].TokensTotal
		agg.sessions++
		byDay[date] = agg
		totalTokens += rows[i].TokensTotal
		totalSessions++
	}
	dates := make([]string, 0, len(byDay))
	for date := range byDay {
		dates = append(dates, date)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dates)))
	days := make([]DayStats, 0, len(dates))
	for _, date := range dates {
		agg := byDay[date]
		days = append(days, DayStats{Date: date, Tokens: agg.tokens, Sessions: agg.sessions})
	}

	return &TrendsPayload{
		Days:          days,
		TotalTokens:   totalTokens,
		TotalSessions: totalSessions,
	}, nil
}

// QualitySessions returns sessions mapped to quality analysis payloads,
// optionally filtered by project and date range.
func (p *StoreDataProvider) QualitySessions(ctx context.Context, f QualityFilter) ([]QualitySession, error) {
	// Map QualityFilter to store.SessionFilter.
	sf := store.SessionFilter{}

	if f.DateRange != nil {
		startMs := f.DateRange.Start.UnixMilli()
		sf.StartFrom = &startMs
		endMs := f.DateRange.End.UnixMilli()
		sf.StartBefore = &endMs
	}

	// Note: QualityFilter.Projects maps to project names, but SessionFilter
	// operates on project hashes. For v1 we pass through without project
	// filtering when project names are provided (store-level project name
	// filtering would require a schema extension or post-filter).
	// An empty Projects slice means "all projects" which maps to nil ProjectHash.

	rows, err := p.store.FilteredSessions(ctx, sf)
	if err != nil {
		return nil, fmt.Errorf("store adapter: quality sessions: %w", err)
	}

	filtered := rows

	// Post-filter by project name if specified.
	if len(f.Projects) > 0 {
		projectSet := make(map[string]bool, len(f.Projects))
		for _, proj := range f.Projects {
			projectSet[proj] = true
		}
		projectFiltered := make([]store.SessionRow, 0, len(filtered))
		for i := range filtered {
			if projectSet[filtered[i].ProjectName] {
				projectFiltered = append(projectFiltered, filtered[i])
			}
		}
		filtered = projectFiltered
	}

	// One bulk annotation query for the whole snapshot. Querying per session
	// meant one serial SQLite round-trip per recorded session — minutes on a
	// live store with thousands of sessions, re-paid on every annotation
	// mutation via RefreshQuality. Non-fatal if it fails (same semantics as
	// the old per-session lookups: sessions ship without annotations).
	annsBySession, annErr := p.store.GetSessionAnnotationsBulk(ctx)

	result := make([]QualitySession, len(filtered))
	for i := range filtered {
		result[i] = sessionRowToQuality(&filtered[i])
		if annErr == nil {
			if anns := annsBySession[filtered[i].SessionID]; len(anns) > 0 {
				result[i].EffectiveAnnotations = annotationRowsToSummaries(anns)
			}
		}
	}
	return result, nil
}

// AnnotationsForSession returns every non-superseded annotation belonging to a
// session, mapped from store rows to schema summaries. Association targets are
// resolved through the durable local ledger so REST and WebSocket consumers see
// the same complete annotation surface.
func (p *StoreDataProvider) AnnotationsForSession(ctx context.Context, sessionID string) ([]schema.AnnotationSummary, error) {
	rows, err := sessionAnnotationRows(ctx, p.store, sessionID)
	if err != nil {
		return nil, fmt.Errorf("store adapter: %w", err)
	}
	return annotationRowsToSummaries(rows), nil
}

// UserAnnotationsByType returns the user's own annotations of one type across
// every session. It refuses a type Peasant derives: that list holds a label for
// most turns in the store, and no page shows it.
func (p *StoreDataProvider) UserAnnotationsByType(ctx context.Context, typeID string) ([]schema.AnnotationSummary, error) {
	annotationType, err := p.store.GetAnnotationTypeByTypeID(ctx, typeID)
	if err != nil {
		return nil, fmt.Errorf("store adapter: annotations of type %q: %w", typeID, err)
	}
	if annotationType == nil || annotationType.Origin != schema.OriginUser {
		return nil, fmt.Errorf("store adapter: annotations of type %q: only a type you write yourself is listed across sessions; subscribe to one session for its derived labels", typeID)
	}
	rows, err := p.store.GetUserAnnotationsByType(ctx, typeID)
	if err != nil {
		return nil, fmt.Errorf("store adapter: annotations of type %q: %w", typeID, err)
	}
	return annotationRowsToSummaries(rows), nil
}

// ProjectFamiliarity computes familiarity data for a project from the store.
func (p *StoreDataProvider) ProjectFamiliarity(ctx context.Context, projectHash schema.ProjectHash) (*FamiliarityPayload, error) {
	now := time.Now().UTC()

	allSessions, err := p.store.AllSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: project familiarity sessions for %q: %w", projectHash, err)
	}
	allowedSessions := make(map[string]store.SessionRow)
	for i := range allSessions {
		row := &allSessions[i]
		if row.ProjectHash != projectHash.String() {
			continue
		}
		allowedSessions[row.SessionID] = *row
	}

	rawSessionFiles, err := p.store.GetSessionFilesForProject(ctx, projectHash.String())
	if err != nil {
		return nil, fmt.Errorf("store adapter: project familiarity session files for %q: %w", projectHash, err)
	}
	visibleSessionFiles := make([]store.SessionFileRow, 0, len(rawSessionFiles))
	for _, row := range rawSessionFiles {
		if _, visible := allowedSessions[row.SessionID]; visible {
			visibleSessionFiles = append(visibleSessionFiles, row)
		}
	}

	files := aggregateVisibleFamiliarity(visibleSessionFiles, allowedSessions, now)
	trails := buildTrailsFromSessionFiles(visibleSessionFiles)
	suggestions := buildReviewSuggestions(files)
	if trails == nil {
		trails = make([]WalkthroughTrail, 0)
	}
	if suggestions == nil {
		suggestions = make([]ReviewSuggestion, 0)
	}

	payload := &FamiliarityPayload{
		ProjectHash:     projectHash,
		FamiliarityPct:  computeFamiliarityPct(files),
		UnexploredCount: computeUnexploredCount(files),
		FreshnessDays:   computeFreshnessDays(files, now),
		Files:           files,
		Trails:          trails,
		Suggestions:     suggestions,
	}

	return payload, nil
}

type visibleFileAggregate struct {
	sessions      map[string]struct{}
	totalTurns    int
	humanTurns    int
	lastEngagedMs int64
	interaction   schema.InteractionType
}

func aggregateVisibleFamiliarity(rows []store.SessionFileRow, sessions map[string]store.SessionRow, now time.Time) []FileFamiliarity {
	byPath := make(map[string]*visibleFileAggregate)
	for _, row := range rows {
		session, ok := sessions[row.SessionID]
		if !ok {
			continue
		}
		aggregate, exists := byPath[row.FilePath]
		if !exists {
			aggregate = &visibleFileAggregate{sessions: make(map[string]struct{}), interaction: schema.InteractionMentioned}
			byPath[row.FilePath] = aggregate
		}
		aggregate.sessions[row.SessionID] = struct{}{}
		aggregate.totalTurns += row.TurnCount
		aggregate.humanTurns += row.HumanTurns
		if session.EndMs > aggregate.lastEngagedMs {
			aggregate.lastEngagedMs = session.EndMs
		}
		candidate := schema.InteractionType(row.Interaction)
		if interactionStrength(candidate) > interactionStrength(aggregate.interaction) {
			aggregate.interaction = candidate
		}
	}

	files := make([]FileFamiliarity, 0, len(byPath))
	for path, aggregate := range byPath {
		lastEngagedValue := time.UnixMilli(aggregate.lastEngagedMs).UTC().Format(time.RFC3339)
		lastEngaged := &lastEngagedValue
		files = append(files, FileFamiliarity{
			Path:          path,
			Depth:         computeFamiliarityDepth(len(aggregate.sessions), aggregate.totalTurns, aggregate.humanTurns, aggregate.interaction),
			SessionCount:  len(aggregate.sessions),
			TotalTurns:    aggregate.totalTurns,
			HumanTurns:    aggregate.humanTurns,
			LastEngagedAt: lastEngaged,
			DaysSince:     daysSince(lastEngaged, now),
			DecayLevel:    computeDecayLevel(lastEngaged, now),
			IsSourceFile:  isSourceFile(path),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		if *files[i].LastEngagedAt != *files[j].LastEngagedAt {
			return *files[i].LastEngagedAt > *files[j].LastEngagedAt
		}
		return files[i].Path < files[j].Path
	})
	return files
}

func interactionStrength(interaction schema.InteractionType) int {
	switch interaction {
	case schema.InteractionQuestioned:
		return 4
	case schema.InteractionDiscussed:
		return 3
	case schema.InteractionRead:
		return 2
	case schema.InteractionMentioned:
		return 1
	default:
		return 0
	}
}

// buildTrailsFromSessionFiles groups session_files by session to build trails.
func buildTrailsFromSessionFiles(rows []store.SessionFileRow) []WalkthroughTrail {
	if len(rows) == 0 {
		return nil
	}

	// Group by session_id.
	type sessionGroup struct {
		files []store.SessionFileRow
	}
	groups := make(map[string]*sessionGroup)
	var sessionOrder []string

	for _, r := range rows {
		g, ok := groups[r.SessionID]
		if !ok {
			g = &sessionGroup{}
			groups[r.SessionID] = g
			sessionOrder = append(sessionOrder, r.SessionID)
		}
		g.files = append(g.files, r)
	}

	var trails []WalkthroughTrail
	for _, sid := range sessionOrder {
		g := groups[sid]
		steps := make([]WalkthroughStep, 0, len(g.files))
		uniqueFiles := make(map[string]bool)
		totalRefs := 0

		for _, f := range g.files {
			steps = append(steps, WalkthroughStep{
				File:    f.FilePath,
				Excerpt: f.Interaction,
			})
			uniqueFiles[f.FilePath] = true
			totalRefs += f.TurnCount
			if totalRefs == 0 {
				totalRefs = 1 // avoid div by zero
			}
		}

		coherent := float64(len(uniqueFiles))/float64(totalRefs) > 0.5

		trails = append(trails, WalkthroughTrail{
			SessionID:  sid,
			TurnCount:  totalRefs,
			Steps:      steps,
			IsCoherent: coherent,
		})

		// Cap trails at 10 most recent sessions.
		if len(trails) >= 10 {
			break
		}
	}
	return trails
}

// sessionRowToSession maps a store.SessionRow to an ingest.Session.
func sessionRowToSession(row *store.SessionRow) ingest.Session {
	s := ingest.Session{
		ID:        schema.SessionID(row.SessionID),
		Project:   displayProjectName(row.CanonicalRemote, row.ProjectName),
		Harness:   defaults.Harness(row.ModelHarness),
		StartTime: time.UnixMilli(row.StartMs),
		EndTime:   time.UnixMilli(row.EndMs),
		Turns:     nil, // populated separately by SessionByID via ListEntries
		Metadata: ingest.SessionMetadata{
			TokensIn:      row.InputTokens,
			TokensOut:     row.OutputTokens,
			TotalTokens:   row.TokensTotal,
			Duration:      time.Duration(row.DurationMinutes * float64(time.Minute)),
			TurnCount:     row.TurnCount,
			ToolCallCount: row.ToolCalls,
		},
		ConversationTurnCount: conversationTurnCountWire(row.ConversationTurnCount),
	}
	s.GitBranch = ""
	if row.GitBranch != nil {
		s.GitBranch = *row.GitBranch
	}
	if row.CanonicalRemote != nil {
		s.GitRemote = *row.CanonicalRemote
	}
	if q := rowToQualityMetrics(row); q != nil {
		s.Metadata.Quality = q
	}
	// The stored session thinking-level seed feeds the local session_detail
	// payload and export; empty stays empty (unknown, never off). The stored
	// history rides the same path, nil when no change was observed.
	s.ThinkingLevel = row.ThinkingLevel
	s.ThinkingLevelRaw = row.ThinkingLevelRaw
	s.ThinkingLevelHistory = row.ThinkingLevelHistory
	return s
}

// conversationTurnCountWire carries a stored conversation turn count to the
// optional wire field. A stored row always holds the count, so the field is
// always present on a row read from the store.
func conversationTurnCountWire(count int) *int64 {
	wire := int64(count)
	return &wire
}

// hasQuality reports whether a session row carries any computed quality
// signal. The conversation turn count is deliberately not one: it is producer
// state carried on every indexed session, so treating it as a quality signal
// would report "quality computed" for a session whose metrics never ran. When
// quality does exist, rowToQualityMetrics still carries the count alongside it.
func hasQuality(row *store.SessionRow) bool {
	return row.TokensTotal != 0 || row.FilesTouched != 0 ||
		row.LinesChanged != 0 || row.RetryLoops != 0 ||
		row.SignalDensity != 0 || row.SpecQualityScore != 0 ||
		row.Outcome != nil || row.Title != nil
}

// rowToQualityMetrics converts quality columns from a SessionRow to a schema.QualityMetrics.
// Returns nil when no computed quality signal is present (i.e. not yet computed).
func rowToQualityMetrics(row *store.SessionRow) *schema.QualityMetrics {
	if !hasQuality(row) {
		return nil
	}
	q := &schema.QualityMetrics{
		TurnCount:            &row.TurnCount,
		TotalTokens:          &row.TokensTotal,
		InputTokens:          &row.InputTokens,
		OutputTokens:         &row.OutputTokens,
		ToolCalls:            &row.ToolCalls,
		DurationMinutes:      &row.DurationMinutes,
		FilesTouched:         &row.FilesTouched,
		LinesChanged:         &row.LinesChanged,
		RetryLoops:           &row.RetryLoops,
		RetryTokensWasted:    &row.RetryTokensWasted,
		WithinSessionReverts: &row.WithinSessionReverts,
		SignalDensity:        &row.SignalDensity,
		SpecQualityScore:     &row.SpecQualityScore,
		ExplorationRatio:     &row.ExplorationRatio,
		ScopeBreadth:         &row.ScopeBreadth,
		DiscoveryTurns:       &row.DiscoveryTurns,
	}
	if row.Outcome != nil {
		o := schema.SessionOutcome(*row.Outcome)
		q.Outcome = &o
	}
	if row.Title != nil {
		q.TitleGenerated = row.Title
	}
	return q
}

// sessionRowToQuality maps a store.SessionRow to a QualitySession.
func sessionRowToQuality(row *store.SessionRow) QualitySession {
	qs := QualitySession{
		ID:                    row.SessionID,
		Date:                  time.UnixMilli(row.StartMs).UTC().Format("2006-01-02"),
		Project:               displayProjectName(row.CanonicalRemote, row.ProjectName),
		TotalTokens:           row.TokensTotal,
		InputTokens:           row.InputTokens,
		OutputTokens:          row.OutputTokens,
		TurnCount:             row.TurnCount,
		ConversationTurnCount: conversationTurnCountWire(row.ConversationTurnCount),
		ToolCalls:             row.ToolCalls,
		DurationMinutes:       row.DurationMinutes,
		FilesTouched:          row.FilesTouched,
		LinesChanged:          row.LinesChanged,
		RetryLoops:            row.RetryLoops,
		RetryTokensWasted:     row.RetryTokensWasted,
		WithinSessionReverts:  row.WithinSessionReverts,
		SignalDensity:         row.SignalDensity,
		SpecQualityScore:      row.SpecQualityScore,
		ExplorationRatio:      row.ExplorationRatio,
		ScopeBreadth:          row.ScopeBreadth,
		DiscoveryTurns:        row.DiscoveryTurns,
	}
	if row.Title != nil {
		qs.Title = *row.Title
	}
	if row.Outcome != nil {
		qs.Outcome = *row.Outcome
	}
	if row.Scope != nil {
		qs.Scope = *row.Scope
	}
	return qs
}

// annotationRowsToSummaries maps store.AnnotationRow slices to schema.AnnotationSummary.
func annotationRowsToSummaries(rows []store.AnnotationRow) []schema.AnnotationSummary {
	if len(rows) == 0 {
		return nil
	}
	out := make([]schema.AnnotationSummary, len(rows))
	for i, r := range rows {
		out[i] = schema.AnnotationSummary{
			ID:                  r.ID,
			TargetKind:          r.TargetKind,
			TargetSessionID:     r.TargetSessionID,
			TargetEntryIndex:    r.TargetEntryIndex,
			TargetEntryEndIndex: r.TargetEntryEndIndex,
			TargetAnnotID:       r.TargetAnnotID,
			TargetProjectHash:   r.TargetProjectHash,
			TargetAssociationID: r.TargetAssociationID,
			IsPrimary:           r.IsPrimary,
			AnnotatorKind:       r.AnnotatorKind,
			AnnotatorName:       r.AnnotatorName,
			TypeID:              r.TypeID,
			TypeName:            r.TypeName,
			Value:               r.Value,
			Confidence:          r.Confidence,
			Reason:              r.Reason,
			Provenance:          r.Provenance,
			ContentHash:         r.ContentHash,
			CreatedAt:           r.CreatedAt,
			SupersededBy:        r.SupersededBy,
		}
	}
	return out
}

// annotationLocalRows maps store annotation rows to the REST envelope: the
// shared summary plus the owner (from the annotation's claim pointer) and the
// author. The author comes from the row's annotator evidence, never from blank
// custody: a human annotator is this data directory's local owner when one
// exists, else unknown; an agent, rule, or any other annotator kind is unknown;
// no Village identity is invented from the annotator name. Both projections
// are always emitted on this route because the server now projects them.
func annotationLocalRows(ctx context.Context, s *store.Store, rows []store.AnnotationRow) ([]schema.LocalAnnotationRow, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	claimByAnnotation := make(map[string]*string, len(rows))
	for i := range rows {
		claimByAnnotation[rows[i].ID] = rows[i].OwnerClaimID
	}
	owners, err := s.ArtifactOwners(ctx, claimByAnnotation)
	if err != nil {
		return nil, fmt.Errorf("store adapter: annotation owner evidence: %w", err)
	}
	local, err := s.LocalOwner(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: annotation author evidence: %w", err)
	}
	summaries := annotationRowsToSummaries(rows)
	out := make([]schema.LocalAnnotationRow, len(rows))
	for i := range rows {
		author := &schema.LocalArtifactIdentity{Kind: schema.LocalArtifactIdentityKindUnknown}
		if rows[i].AnnotatorKind == schema.AnnotatorHuman && local != nil && local.ID != "" {
			id := local.ID
			author = &schema.LocalArtifactIdentity{Kind: schema.LocalArtifactIdentityKindLocal, LocalOwnerID: &id}
		}
		out[i] = schema.LocalAnnotationRow{
			AnnotationSummary: summaries[i],
			Owner:             ownerFor(owners, rows[i].ID),
			Author:            author,
		}
	}
	return out, nil
}

// EntriesToTurns folds flat session_entries into the rendered Turn model. It
// forwards to the canonical implementation in internal/transcript so the local
// dashboard, export, and push share one conversion path. Retained as an api-level
// name for existing callers (tui, export, tests).
func EntriesToTurns(entries []schema.SessionEntry) []ingest.Turn {
	return transcript.EntriesToTurns(entries)
}

// SessionToDetail builds a SessionDetailPayload from a full Session. It forwards
// to internal/transcript (single conversion path).
func SessionToDetail(s *ingest.Session) *SessionDetailPayload {
	return transcript.SessionToDetail(s)
}
