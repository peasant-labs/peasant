package api

import (
	"context"
	"fmt"

	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/transcript"
	"github.com/peasant-labs/schema"
)

// StoredTargetLookup resolves owner-local session identifiers to stored
// targets. ResolveStoredTargets is the store-backed implementation; every
// implementation applies neither origin scope nor selection scope, because
// selection scopes discovery and lists only and never gates access to an
// already-stored session.
type StoredTargetLookup func(ctx context.Context, ids []string) ([]StoredTarget, error)

// resolveRelationshipNavigation maps the durable session relationships carried
// on a validated detail payload to the additive read-only navigation the local
// host renders before the first main turn, delegating to the single shared
// store.ResolveRelationshipNavigation implementation.
func resolveRelationshipNavigation(ctx context.Context, relationships []schema.SessionRelationship, lookup StoredTargetLookup) ([]schema.SessionRelationshipNavigation, error) {
	nav, err := store.ResolveRelationshipNavigation(relationships, func(ids []string) (map[string]bool, error) {
		targets, err := lookup(ctx, ids)
		if err != nil {
			return nil, err
		}
		found := make(map[string]bool, len(targets))
		for _, target := range targets {
			if target.Found {
				found[target.ID] = true
			}
		}
		return found, nil
	})
	if err != nil {
		return nil, fmt.Errorf("api.resolveRelationshipNavigation: %w", err)
	}
	return nav, nil
}

// DetailReadPayload returns the local read projection for one stored session:
// the validated durable detail, the stored title, the library-wide personal
// medians at the current store revision, and the recorded Claude Code teammate
// identity. The durable content is untouched; the title, medians, revision,
// navigation, and teammate are read-only metadata the host renders beside it.
// Selection never widens or narrows it.
func (p *StoreDataProvider) DetailReadPayload(ctx context.Context, id string) (*schema.SessionDetailReadPayload, error) {
	detail, err := p.DetailPayload(ctx, id)
	if err != nil {
		return nil, err
	}
	row, err := p.store.SessionByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("store adapter: detail read totals for session %s: %w", id, err)
	}
	withStoredTotals(detail, row)
	read, err := DecorateDetailReadPayload(ctx, detail, p.ResolveStoredTargets)
	if err != nil {
		return nil, err
	}
	// The read payload is the only place the transcript can get its stored title
	// and the personal-medians baseline now that no transcript surface subscribes
	// to the full quality topic. Read the revision once so the title, the medians
	// and the revision all describe the same store state.
	if row.Title != nil {
		read.Title = *row.Title
	}
	revision, err := p.store.Revision(ctx)
	if err != nil {
		return nil, fmt.Errorf("store adapter: detail read revision for session %s: %w; the local read was withheld because its medians could not be tied to a store revision", id, err)
	}
	read.Revision = revision
	medians, err := p.personalMediansAt(ctx, revision)
	if err != nil {
		return nil, fmt.Errorf("store adapter: detail read medians for session %s: %w; the local read was withheld because the transcript scorecard baseline could not be read", id, err)
	}
	read.Medians = readPayloadMedians(medians)
	teammates, err := p.store.ClaudeTeammates(ctx, []string{id})
	if err != nil {
		return nil, fmt.Errorf("store adapter: detail read teammate evidence for session %s: %w", id, err)
	}
	read.Teammate = teammateFor(teammates, id)
	// Only the local addition is checked here. The composite payload validator
	// belongs to the contract tests: re-walking every turn on a served read
	// would pay for a check the durable detail already passed.
	if err := read.Teammate.Validate(); err != nil {
		return nil, fmt.Errorf("store adapter: local detail read for session %s carries an invalid teammate identity: %w; the read was withheld rather than served with evidence the contract refuses", id, err)
	}
	return read, nil
}

// readPayloadMedians returns the personal-medians baseline the read payload
// carries, or nil when the library holds no metric sample. An empty baseline is
// absent rather than a fabricated zero, so the scorecard degrades instead of
// comparing every session against a baseline nobody recorded.
func readPayloadMedians(medians schema.PersonalMedians) *schema.PersonalMedians {
	if medians.RetryShare == nil && medians.SpecQualityScore == nil && medians.WithinSessionReverts == nil {
		return nil
	}
	return &medians
}

// withStoredTotals fills the token and duration totals a detail built from a
// managed generation leaves at zero, from the session's stored row: the totals
// home and the session lists show. A total the detail already carries (Pi's
// per-turn mirrors) stays. This is the local read only. The publication path
// builds its detail from the same snapshot without it, so a published
// transcript's bytes and content hash do not move.
func withStoredTotals(detail *schema.SessionDetailPayload, row *store.SessionRow) {
	if detail == nil || row == nil {
		return
	}
	if detail.TotalTokens == 0 {
		detail.TotalTokens = row.TokensTotal
	}
	if detail.TokensIn == 0 {
		detail.TokensIn = row.InputTokens
	}
	if detail.TokensOut == 0 {
		detail.TokensOut = row.OutputTokens
	}
	if detail.DurationMins == 0 {
		detail.DurationMins = row.DurationMinutes
	}
}

// DecorateDetailReadPayload augments one validated durable detail payload with
// authorized current-target navigation resolved against stored exact
// identifiers. It is the ONE navigation-decorating construction, so every local
// read projection (WebSocket session_detail and the HTTP detail route) and
// every provider that can resolve its own stored targets builds the same read
// payload from the same closed-set rules.
func DecorateDetailReadPayload(ctx context.Context, detail *schema.SessionDetailPayload, lookup StoredTargetLookup) (*schema.SessionDetailReadPayload, error) {
	nav, err := resolveRelationshipNavigation(ctx, detail.Relationships, lookup)
	if err != nil {
		return nil, err
	}
	return &schema.SessionDetailReadPayload{
		SessionDetailPayload:   *detail,
		RelationshipNavigation: nav,
	}, nil
}

// detailReadProvider is implemented by providers that can serve the flat local
// read projection with resolved navigation. Stores with managed-generation
// support implement it; other providers keep the durable-only conversion.
type detailReadProvider interface {
	DetailReadPayload(ctx context.Context, id string) (*schema.SessionDetailReadPayload, error)
}

// storedTargetResolver is implemented by a provider that can resolve stored
// session identifiers into link targets. A provider without it has no way to
// authorize a link, so its read stays durable-only.
type storedTargetResolver interface {
	ResolveStoredTargets(ctx context.Context, ids []string) ([]StoredTarget, error)
}

// SessionDetailReadForProvider loads one flat local detail read payload. A
// provider that can resolve navigation (the generation-backed store, and the
// progressive provider that fronts it) serves the durable read projection; any
// other provider keeps the preserved SessionByID conversion path, decorated
// with resolved navigation when it can name stored targets and left
// navigation-free when it cannot.
func SessionDetailReadForProvider(ctx context.Context, provider DataProvider, id string) (*schema.SessionDetailReadPayload, error) {
	if reader, ok := provider.(detailReadProvider); ok {
		return reader.DetailReadPayload(ctx, id)
	}
	session, err := provider.SessionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	detail, err := transcript.SessionToDetailValidated(session)
	if err != nil {
		return nil, err
	}
	resolver, ok := provider.(storedTargetResolver)
	if !ok {
		// No stored-target resolver: the read is durable-only, so a relationship
		// can never be advertised as a link this provider cannot authorize.
		return &schema.SessionDetailReadPayload{SessionDetailPayload: *detail}, nil
	}
	return DecorateDetailReadPayload(ctx, detail, resolver.ResolveStoredTargets)
}

// SessionDetailHeaderPayloadFromRead projects a local read payload onto the
// metadata-only frame body. Turn content, earlier-history turns, and native
// metadata stay on the durable payload: the section's native metadata is
// validated against the turns it annotates, so it does not belong on a
// projection that carries no turns. What remains is the session's metadata,
// the earlier-history section states, and the local navigation and teammate
// evidence the push payload never carries.
func SessionDetailHeaderPayloadFromRead(read *schema.SessionDetailReadPayload) *schema.SessionDetailHeaderPayload {
	if read == nil {
		return nil
	}
	detail := read.SessionDetailPayload
	header := schema.SessionDetailHeaderPayload{
		SessionDetailHeader: schema.SessionDetailHeader{
			SchemaVersion:         detail.SchemaVersion,
			ID:                    detail.ID,
			Harness:               detail.Harness,
			StartTime:             detail.StartTime,
			EndTime:               detail.EndTime,
			DurationMins:          detail.DurationMins,
			TotalTokens:           detail.TotalTokens,
			TokensIn:              detail.TokensIn,
			TokensOut:             detail.TokensOut,
			TurnCount:             detail.TurnCount,
			ConversationTurnCount: detail.ConversationTurnCount,
			InputSubmissionCount:  detail.InputSubmissionCount,
			ToolCallCount:         detail.ToolCallCount,
			Source:                detail.Source,
			Status:                detail.Status,
			Project:               detail.Project,
			Model:                 detail.Model,
			ThinkingLevel:         detail.ThinkingLevel,
			ThinkingLevelRaw:      detail.ThinkingLevelRaw,
			ThinkingLevelHistory:  detail.ThinkingLevelHistory,
			WorkingDirectory:      detail.WorkingDirectory,
			GitBranch:             detail.GitBranch,
			GitRemote:             detail.GitRemote,
			ChildSessions:         detail.ChildSessions,
			ParentSessionID:       detail.ParentSessionID,
			RootSessionID:         detail.RootSessionID,
			Purpose:               detail.Purpose,
			Relationships:         detail.Relationships,
			EarlierHistory:        earlierHistoryStates(detail.EarlierHistory),
			Outcome:               detail.Outcome,
			SessionOrigin:         detail.SessionOrigin,
			Scorecard:             detail.Scorecard,
			RetainedUnknown:       detail.RetainedUnknown,
			Diagnostics:           detail.Diagnostics,
		},
		RelationshipNavigation: read.RelationshipNavigation,
		Teammate:               read.Teammate,
	}
	return &header
}

// earlierHistoryStates keeps only the section states, which is all the header
// can vouch for without the turns they annotate.
func earlierHistoryStates(sections []schema.EarlierHistorySection) []schema.EarlierHistoryState {
	if sections == nil {
		return nil
	}
	states := make([]schema.EarlierHistoryState, len(sections))
	for i := range sections {
		states[i] = sections[i].State
	}
	return states
}
