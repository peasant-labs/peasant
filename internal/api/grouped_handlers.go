package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/schema"
)

// groupedViewValue is the only accepted value of the existing view parameter
// on the sessions and search routes. Omission keeps their flat responses
// exactly as they were.
const groupedViewValue = "grouped"

// groupedMembersRoute is the registered local helper member operation. It is
// the single member endpoint owner for every grouped local route variant.
const groupedMembersRoute = "/api/v1/session-groups/{groupId}/members"

// RegisterGroupedRouteVariant installs a route owner's predicate and row
// callback so the shared member operation can replay it. Registration is
// explicit: a variant with no source stays unserviceable and returns an
// actionable refusal rather than an empty page.
func (s *Server) RegisterGroupedRouteVariant(source GroupedVariantSource) error {
	if !source.Variant.IsValid() {
		return fmt.Errorf("api.Server.RegisterGroupedRouteVariant: route variant %q is outside the closed set; no grouped source was registered and its member scope cannot be replayed; register one of the published variants", source.Variant)
	}
	if source.Gather == nil {
		return fmt.Errorf("api.Server.RegisterGroupedRouteVariant: route variant %q registered no candidate callback; a member fetch could not replay the originating predicate; supply the route's Gather callback", source.Variant)
	}
	s.groupedMu.Lock()
	defer s.groupedMu.Unlock()
	if s.groupedVariants == nil {
		s.groupedVariants = make(map[GroupedRouteVariant]GroupedVariantSource)
	}
	s.groupedVariants[source.Variant] = source
	return nil
}

// groupedSource returns the registered source for a variant.
func (s *Server) groupedSource(variant GroupedRouteVariant) (GroupedVariantSource, bool) {
	s.groupedMu.RLock()
	defer s.groupedMu.RUnlock()
	source, ok := s.groupedVariants[variant]
	return source, ok
}

// registerProviderGroupedVariants installs the store provider's session-list
// and search predicates. It runs during Listen so a production server serves
// grouped views without any additional wiring.
func (s *Server) registerProviderGroupedVariants() {
	provider, ok := s.cfg.Provider.(groupedCandidateProvider)
	if !ok {
		return
	}
	s.groupedRevision = provider.GroupedScopeRevision()
	_ = s.RegisterGroupedRouteVariant(GroupedVariantSource{Variant: GroupedRouteSessions, Gather: provider.GroupedCandidates})
	_ = s.RegisterGroupedRouteVariant(GroupedVariantSource{Variant: GroupedRouteSearch, Gather: provider.GroupedCandidates})
}

// serveGroupedSessions answers GET /api/v1/sessions?view=grouped.
func (s *Server) serveGroupedSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	_, ok := s.groupedSource(GroupedRouteSessions)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable,
			"Grouped sessions could not be listed because no grouped session source is registered in api.Server.serveGroupedSessions, which ran while the grouped view was requested. No rows were returned, because an unregistered route cannot be replayed for member expansion. Omit view=grouped to use the flat list, or restart Peasant with its store provider configured, then retry.",
			"grouped_unavailable")
		return
	}
	filters := GroupedFilters{Variant: GroupedRouteSessions}
	// project is opt-in and scopes the WHOLE grouped response, not just the
	// visible page: the candidate set, the ordinary/helper counts and every
	// issued member scope replay one project. Omission keeps the legacy
	// cross-project list, and a malformed value is refused rather than widened.
	if raw := r.URL.Query().Get("project"); raw != "" {
		project, projectErr := schema.NewProjectHash(raw)
		if projectErr != nil {
			writeAPIError(w, http.StatusBadRequest,
				fmt.Sprintf("Grouped sessions could not be listed because query field \"project\" is not the opaque 64-character project hash in internal/api.serveGroupedSessions. No rows were returned, because a malformed project filter cannot be matched to a project and must not widen the grouped list to every project. Send the projectHash from the project route, or omit project for the cross-project list, then retry: %v", projectErr),
				"grouped_project_invalid")
			return
		}
		filters.ProjectHash = project
	}
	// The paging fields are checked before the gather, so a refused page or
	// page size costs no candidate read.
	page, pageOK := parseGroupedPageValue(r.URL.Query(), "page", 1)
	if !pageOK {
		writeAPIError(w, http.StatusBadRequest,
			"Grouped sessions could not be listed because query field \"page\" is not a positive integer in internal/api.serveGroupedSessions. No provider call was made and no rows were returned. Provide one page number of at least 1, or remove the field, then retry.",
			"grouped_page_invalid")
		return
	}
	perPage, sizeOK := parseGroupedPageSize(r.URL.Query(), "perPage", groupedMembersDefaultPageSize)
	if !sizeOK {
		writeAPIError(w, http.StatusBadRequest,
			"Grouped sessions could not be listed because query field \"perPage\" is outside the closed 25/50/100 page sizes in internal/api.serveGroupedSessions. No provider call was made and no rows were returned. Provide 25, 50, or 100, or remove the field for the default of 25, then retry.",
			"grouped_per_page_invalid")
		return
	}
	candidates, revision, err := s.groupedListCandidates(r.Context(), filters, page)
	if err != nil {
		writeDiscoveryError(w, "failed to fetch grouped sessions", err)
		return
	}
	payload, err := buildGroupedListPayload(filters, candidates, page, perPage, revision, s)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError,
			"Grouped sessions could not be assembled because the grouped projection failed in internal/api.serveGroupedSessions after the session rows were read. No grouped response was returned, because a partial list would misstate the counts. Retry the grouped list; if the failure repeats, inspect the Peasant server logs.",
			"grouped_projection_failure")
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

// serveGroupedSearch answers GET /api/v1/search?q=...&view=grouped.
func (s *Server) serveGroupedSearch(w http.ResponseWriter, r *http.Request, query string, limit int) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	_, ok := s.groupedSource(GroupedRouteSearch)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable,
			"Grouped search could not run because no grouped search source is registered in api.Server.serveGroupedSearch, which ran while the grouped view was requested. No results were returned, because an unregistered route cannot be replayed for member expansion. Omit view=grouped to use the flat search, or restart Peasant with its store provider configured, then retry.",
			"grouped_unavailable")
		return
	}
	filters := GroupedFilters{Variant: GroupedRouteSearch, SearchQuery: query, SearchLimit: limit}
	// The paging fields are checked before the gather, so a refused page or
	// page size costs no search read.
	page, pageOK := parseGroupedPageValue(r.URL.Query(), "page", 1)
	if !pageOK {
		writeAPIError(w, http.StatusBadRequest,
			"Grouped search results could not be listed because query field \"page\" is not a positive integer in internal/api.serveGroupedSearch. No provider call was made and no rows were returned. Provide one page number of at least 1, or remove the field, then retry.",
			"grouped_page_invalid")
		return
	}
	perPage, sizeOK := parseGroupedPageSize(r.URL.Query(), "perPage", groupedMembersDefaultPageSize)
	if !sizeOK {
		writeAPIError(w, http.StatusBadRequest,
			"Grouped search results could not be listed because query field \"perPage\" is outside the closed 25/50/100 page sizes in internal/api.serveGroupedSearch. No provider call was made and no rows were returned. Provide 25, 50, or 100, or remove the field for the default of 25, then retry.",
			"grouped_per_page_invalid")
		return
	}
	candidates, revision, err := s.groupedListCandidates(r.Context(), filters, page)
	if err != nil {
		writeDiscoveryError(w, "failed to fetch grouped search results", err)
		return
	}
	payload, err := buildGroupedListPayload(filters, candidates, page, perPage, revision, s)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError,
			"Grouped search results could not be assembled because the grouped projection failed in internal/api.serveGroupedSearch after the matching sessions were read. No grouped response was returned, because a partial list would misstate the counts. Retry the search; if the failure repeats, inspect the Peasant server logs.",
			"grouped_projection_failure")
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

// handleHelperGroupMembers answers the registered local member operation. It
// validates the opaque scope against the viewer and group, replays the exact
// originating predicate with current authorization, origin scope and
// readiness, then pages the group's saved helpers. It never widens the
// originating scope.
func (s *Server) handleHelperGroupMembers(w http.ResponseWriter, r *http.Request) {
	request, ok := s.exactRequestGuard(w, r, exactRequestSpec{
		operation: "helper group member",
		provider:  true,
		query:     map[string]bool{"scope": true, "page": false, "perPage": false},
	})
	if !ok {
		return
	}
	groupID := r.PathValue("groupId")
	if groupID == "" {
		writeAPIError(w, http.StatusBadRequest,
			"Helper group members could not be listed because the groupId path value is missing in internal/api.handleHelperGroupMembers. No members were returned, because the scope cannot be matched to a group. Open the group from a current grouped list so the route carries its groupId, then retry.",
			"grouped_group_missing")
		return
	}

	record, live := s.lookupMemberScope(request.query.Get("scope"))
	if !live {
		s.writeGroupedScopeExpired(w, groupID)
		return
	}
	if record.GroupID != groupID {
		s.writeGroupedScopeExpired(w, groupID)
		return
	}
	if record.BrowsingRevision != s.groupedRevision {
		s.writeGroupedScopeExpired(w, groupID)
		return
	}

	page, pageOK := parseGroupedPageValue(request.query, "page", 1)
	if !pageOK {
		writeAPIError(w, http.StatusBadRequest,
			"Helper group members could not be listed because query field \"page\" is not a positive integer in internal/api.handleHelperGroupMembers. No provider call was made and no members were returned. Provide one page number of at least 1, or remove the field, then retry.",
			"grouped_page_invalid")
		return
	}
	perPage, perPageOK := parseGroupedPageSize(request.query, "perPage", groupedMembersDefaultPageSize)
	if !perPageOK {
		writeAPIError(w, http.StatusBadRequest,
			"Helper group members could not be listed because query field \"perPage\" is outside the closed 25/50/100 page sizes in internal/api.handleHelperGroupMembers. No provider call was made and no members were returned. Provide 25, 50, or 100, or remove the field for the default of 25, then retry.",
			"grouped_per_page_invalid")
		return
	}

	source, registered := s.groupedSource(record.Filters.Variant)
	if !registered {
		s.writeGroupedScopeExpired(w, groupID)
		return
	}
	// The revision is read before the replay, so a write that lands during the
	// replay leaves this page under the older revision and the next read under
	// a newer one. The replay always gathers afresh: it is where the current
	// predicate is re-applied, so it never reads a cached candidate set.
	revision, err := s.groupedPageRevision(r.Context())
	if err != nil {
		writeDiscoveryError(w, "failed to read the member page revision", err)
		return
	}
	candidates, err := source.Gather(r.Context(), record.Filters)
	if err != nil {
		writeDiscoveryError(w, "failed to replay grouped member scope", err)
		return
	}
	payload, err := buildGroupedMembersPayload(groupID, record.Filters, candidates, page, perPage, revision, s)
	switch {
	case errors.Is(err, errGroupedGroupUnknown):
		s.writeGroupedScopeExpired(w, groupID)
		return
	case err != nil:
		writeAPIError(w, http.StatusInternalServerError,
			"Helper group members could not be assembled because the member projection failed in internal/api.handleHelperGroupMembers after the scope was validated. No member page was returned, because a partial page would misstate the total. Refresh the originating grouped list and retry; if the failure repeats, inspect the Peasant server logs.",
			"grouped_projection_failure")
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

// writeGroupedScopeExpired is the ONE refusal for a member scope that is
// missing, expired, restarted, group-mismatched, browsing-revision-changed or no
// longer matching the replayed predicate. It never broadens and never returns
// an empty success page, so the caller refreshes the originating list.
func (s *Server) writeGroupedScopeExpired(w http.ResponseWriter, groupID string) {
	writeAPIError(w, http.StatusConflict,
		fmt.Sprintf("Helper group %s could not be expanded because its member scope is missing, expired, or no longer matches the originating list in internal/api.handleHelperGroupMembers. No members were returned and the request was not broadened to the whole library: the scope is a short-lived lookup token, not an access grant, and Peasant restarted or its browsing revision changed. Refresh the originating grouped list and expand the group from the fresh response.", groupID),
		"group_scope_expired")
}

// parseGroupedPageValue reads one optional positive-integer paging value. An
// absent or empty value returns the default; a non-positive or malformed value
// is refused so paging is never guessed.
func parseGroupedPageValue(values url.Values, name string, defaultValue int) (int, bool) {
	raw, present := values[name]
	if !present || raw[0] == "" {
		return defaultValue, true
	}
	parsed, err := strconv.Atoi(raw[0])
	if err != nil || parsed < 1 {
		return 0, false
	}
	return parsed, true
}

// parseGroupedPageSize reads one optional page size and validates it through the
// schema-owned closed set. A missing value is the 25-row default; a malformed or
// non-member value is refused rather than cast.
func parseGroupedPageSize(values url.Values, name string, defaultValue schema.PageSize) (schema.PageSize, bool) {
	raw, present := values[name]
	if !present || raw[0] == "" {
		return defaultValue, true
	}
	parsed, err := strconv.Atoi(raw[0])
	if err != nil {
		return 0, false
	}
	size, err := schema.NewPageSize(parsed)
	if err != nil {
		return 0, false
	}
	return size, true
}

// groupedPageRevision reads the one store revision a grouped payload carries.
// A server without a store has no revision to compare, so it reports zero.
func (s *Server) groupedPageRevision(ctx context.Context) (string, error) {
	if s.cfg.Store == nil {
		return "0", nil
	}
	return s.cfg.Store.Revision(ctx)
}
