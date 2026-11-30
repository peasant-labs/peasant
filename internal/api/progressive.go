package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/peasant-labs/peasant/internal/codemap"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/schema"
)

// ProgressiveProvider is a DataProvider that routes requests to either a mock
// or real provider based on granular configuration.
type ProgressiveProvider struct {
	cfg       *config.Config
	component defaults.MockComponent
	mock      DataProvider
	real      DataProvider
}

// NewProgressiveProvider creates a provider that granularly switches between
// mock and real data.
func NewProgressiveProvider(cfg *config.Config, component defaults.MockComponent, mock, real DataProvider) *ProgressiveProvider {
	return &ProgressiveProvider{
		cfg:       cfg,
		component: component,
		mock:      mock,
		real:      real,
	}
}

func (p *ProgressiveProvider) isMocked(section defaults.MockSection) bool {
	if p.cfg == nil || !p.cfg.Sources.Mock.Enabled {
		return false
	}
	if p.mock == nil {
		return false
	}

	var sections []defaults.MockSection
	switch p.component {
	case defaults.MockComponents.Web:
		sections = p.cfg.Sources.Mock.Web
	case defaults.MockComponents.TUI:
		sections = p.cfg.Sources.Mock.TUI
	case defaults.MockComponents.API:
		sections = p.cfg.Sources.Mock.API
	default:
		return false
	}

	// If no sections listed, everything is mocked for this component.
	if len(sections) == 0 {
		return true
	}
	return slices.Contains(sections, section)
}

// Mocked reports whether the section reads from the mock provider.
func (p *ProgressiveProvider) Mocked(section defaults.MockSection) bool {
	return p.isMocked(section)
}

func (p *ProgressiveProvider) getProvider(section defaults.MockSection) (DataProvider, error) {
	if p.isMocked(section) {
		if p.mock == nil {
			return nil, fmt.Errorf("mock provider not initialized for section %q", section)
		}
		return p.mock, nil
	}
	if p.real == nil {
		return nil, fmt.Errorf("real provider not initialized for section %q", section)
	}
	return p.real, nil
}

func (p *ProgressiveProvider) Sessions(ctx context.Context) ([]ingest.Session, error) {
	prov, err := p.getProvider(defaults.MockSections.Sessions)
	if err != nil {
		return nil, err
	}
	return prov.Sessions(ctx)
}

func (p *ProgressiveProvider) SessionSummaries(ctx context.Context) ([]SessionSummary, error) {
	prov, err := p.getProvider(defaults.MockSections.Sessions)
	if err != nil {
		return nil, err
	}
	return prov.SessionSummaries(ctx)
}

func (p *ProgressiveProvider) SessionSummariesByID(ctx context.Context, ids []string) ([]SessionSummary, error) {
	prov, err := p.getProvider(defaults.MockSections.Sessions)
	if err != nil {
		return nil, err
	}
	return prov.SessionSummariesByID(ctx, ids)
}

func (p *ProgressiveProvider) SessionByID(ctx context.Context, id string) (*ingest.Session, error) {
	prov, err := p.getProvider(defaults.MockSections.Sessions)
	if err != nil {
		return nil, err
	}
	return prov.SessionByID(ctx, id)
}

func (p *ProgressiveProvider) DashboardMetrics(ctx context.Context) (*DashboardPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Dashboard)
	if err != nil {
		return nil, err
	}
	return prov.DashboardMetrics(ctx)
}

func (p *ProgressiveProvider) TrendsData(ctx context.Context) (*TrendsPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Trends)
	if err != nil {
		return nil, err
	}
	return prov.TrendsData(ctx)
}

func (p *ProgressiveProvider) QualitySessions(ctx context.Context, f QualityFilter) ([]QualitySession, error) {
	prov, err := p.getProvider(defaults.MockSections.QualitySessions)
	if err != nil {
		return nil, err
	}
	return prov.QualitySessions(ctx, f)
}

// QualityPage routes the paginated quality read to the provider that backs the
// quality section, so a mocked quality section serves its own page and a real
// one serves the store page.
func (p *ProgressiveProvider) QualityPage(ctx context.Context, page int, perPage schema.PageSize) (*schema.QualityPage, error) {
	prov, err := p.getProvider(defaults.MockSections.QualitySessions)
	if err != nil {
		return nil, err
	}
	quality, ok := prov.(QualityPageProvider)
	if !ok {
		return nil, fmt.Errorf("progressive provider: quality page: provider %T has no paginated quality read; the full-library topic is retired for this surface; disable the mocked quality section or restart Peasant with its store provider configured, then retry", prov)
	}
	return quality.QualityPage(ctx, page, perPage)
}

func (p *ProgressiveProvider) AnnotationsForSession(ctx context.Context, sessionID string) ([]schema.AnnotationSummary, error) {
	prov, err := p.getProvider(defaults.MockSections.Annotations)
	if err != nil {
		return nil, err
	}
	return prov.AnnotationsForSession(ctx, sessionID)
}

func (p *ProgressiveProvider) ProjectFamiliarity(ctx context.Context, projectHash schema.ProjectHash) (*schema.FamiliarityPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Familiarity)
	if err != nil {
		return nil, err
	}
	return prov.ProjectFamiliarity(ctx, projectHash)
}

func (p *ProgressiveProvider) ChildSessionsForParent(ctx context.Context, parentID string) ([]schema.ChildSessionRef, error) {
	prov, err := p.getProvider(defaults.MockSections.Sessions)
	if err != nil {
		return nil, err
	}
	return prov.ChildSessionsForParent(ctx, parentID)
}

// DetailReadPayload forwards the flat local detail read to the provider that
// backs the sessions section, so the production progressive provider serves
// the durable snapshot boundary and resolved navigation rather than falling
// back to the bounded SessionByID conversion.
func (p *ProgressiveProvider) DetailReadPayload(ctx context.Context, id string) (*schema.SessionDetailReadPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Sessions)
	if err != nil {
		return nil, err
	}
	return SessionDetailReadForProvider(ctx, prov, id)
}

// DetailHeaderPayload forwards the metadata-only opening header read to the
// provider backing the sessions section, keeping WebSocket session_detail
// snapshots off the full blob-hydrating read path.
func (p *ProgressiveProvider) DetailHeaderPayload(ctx context.Context, id string) (*schema.SessionDetailHeaderPayload, []schema.NativeMetadataRecord, error) {
	prov, err := p.getProvider(defaults.MockSections.Sessions)
	if err != nil {
		return nil, nil, err
	}
	return SessionDetailHeaderForProvider(ctx, prov, id)
}

func (p *ProgressiveProvider) ProjectSummaries(ctx context.Context) (*codemap.ProjectSummariesResult, error) {
	prov, err := p.getProvider(defaults.MockSections.Map)
	if err != nil {
		return nil, err
	}
	return prov.ProjectSummaries(ctx)
}

func (p *ProgressiveProvider) ResolveProject(ctx context.Context, project string) (*schema.ProjectResolutionPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Map)
	if err != nil {
		return nil, err
	}
	return prov.ResolveProject(ctx, project)
}

func (p *ProgressiveProvider) MapGraph(ctx context.Context, projectHash schema.ProjectHash, commit string) (*schema.MapGraphPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Map)
	if err != nil {
		return nil, err
	}
	return prov.MapGraph(ctx, projectHash, commit)
}

func (p *ProgressiveProvider) MapNodeDetail(ctx context.Context, projectHash schema.ProjectHash, path string) (*schema.MapNodeDetailPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Map)
	if err != nil {
		return nil, err
	}
	return prov.MapNodeDetail(ctx, projectHash, path)
}

func (p *ProgressiveProvider) ProjectTasks(ctx context.Context, projectHash schema.ProjectHash, file string) (*schema.ProjectTasksPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Map)
	if err != nil {
		return nil, err
	}
	return prov.ProjectTasks(ctx, projectHash, file)
}

func (p *ProgressiveProvider) ReviewChanges(ctx context.Context, projectHash schema.ProjectHash) (*schema.ReviewListPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Review)
	if err != nil {
		return nil, err
	}
	return prov.ReviewChanges(ctx, projectHash)
}

func (p *ProgressiveProvider) ChangeDetail(ctx context.Context, projectHash schema.ProjectHash, branch string) (*schema.ChangeDetailPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Review)
	if err != nil {
		return nil, err
	}
	return prov.ChangeDetail(ctx, projectHash, branch)
}

func (p *ProgressiveProvider) ChangeDiff(ctx context.Context, projectHash schema.ProjectHash, branch, file string) (*schema.ChangeDiffPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Review)
	if err != nil {
		return nil, err
	}
	return prov.ChangeDiff(ctx, projectHash, branch, file)
}

func (p *ProgressiveProvider) Search(ctx context.Context, query string, limit int) (*schema.SearchPayload, error) {
	prov, err := p.getProvider(defaults.MockSections.Search)
	if err != nil {
		return nil, err
	}
	return prov.Search(ctx, query, limit)
}

// MockSegmentReader returns the mock store's stored-entry reader when the
// sessions section is mocked and the mock serves stored entries, so the
// transcript segment reads open the same sessions the list and detail reads
// serve. It returns nil otherwise, and the server reads the analytics store.
// The server cuts and folds either reader's entries with one segment producer.
func (p *ProgressiveProvider) MockSegmentReader() SegmentReader {
	if !p.isMocked(defaults.MockSections.Sessions) {
		return nil
	}
	reader, ok := p.mock.(SegmentReader)
	if !ok {
		return nil
	}
	return reader
}

// GroupedCandidates forwards the opt-in grouped list/search predicate to the
// provider that backs the matching section, so a production progressive server
// serves grouped views from the real store rather than a mock fold.
func (p *ProgressiveProvider) GroupedCandidates(ctx context.Context, filters GroupedFilters) ([]GroupedCandidate, error) {
	section := defaults.MockSections.Sessions
	switch filters.Variant {
	case GroupedRouteSessions:
		section = defaults.MockSections.Sessions
	case GroupedRouteSearch:
		section = defaults.MockSections.Search
	default:
		return nil, fmt.Errorf("api.ProgressiveProvider.GroupedCandidates: route variant %q has no local predicate in this build: %w; the grouped list cannot be served from it; request view=grouped from a registered route", filters.Variant, errGroupedScopeNotMatched)
	}
	prov, err := p.getProvider(section)
	if err != nil {
		return nil, err
	}
	grouped, ok := prov.(groupedCandidateProvider)
	if !ok {
		return nil, fmt.Errorf("api.ProgressiveProvider.GroupedCandidates: provider %T cannot serve grouped route %q; no grouped rows were returned because that provider has no route predicate to replay; disable the mocked section or use the flat route, then retry", prov, filters.Variant)
	}
	return grouped.GroupedCandidates(ctx, filters)
}

// GroupedScopeRevision reports the real provider's browsing revision. Mock
// sections carry no stored rows, so only the store-backed provider issues one.
func (p *ProgressiveProvider) GroupedScopeRevision() string {
	if grouped, ok := p.real.(groupedCandidateProvider); ok {
		return grouped.GroupedScopeRevision()
	}
	return ""
}

// SelectionScopeByID answers from the real store whatever the mock settings
// say: the publication metadata read it serves describes this computer's saved
// ingest/push selector, which the mock does not have. It never narrows a list.
func (p *ProgressiveProvider) SelectionScopeByID(ctx context.Context, ids []string, resolver ingest.RepositoryIdentityResolver) (map[string]bool, error) {
	scoped, ok := p.real.(selectionScopeReader)
	if !ok {
		return nil, fmt.Errorf("progressive provider: selection scope by id: no stored-session provider is wired, so the saved selection cannot be applied to the named sessions; start Peasant with its normal store and retry")
	}
	return scoped.SelectionScopeByID(ctx, ids, resolver)
}

// Ensure implementation of DataProvider interface.
var _ DataProvider = (*ProgressiveProvider)(nil)
var _ QualityPageProvider = (*ProgressiveProvider)(nil)
var _ mockSegmentSource = (*ProgressiveProvider)(nil)

// The publication read reaches the stored sessions through the provider the
// server is started with, which is a ProgressiveProvider in production.
var _ selectionScopeReader = (*ProgressiveProvider)(nil)
