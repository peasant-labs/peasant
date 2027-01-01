package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/peasant-labs/peasant/internal/annotations"
	"github.com/peasant-labs/peasant/internal/collectiveobservations"
	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/githooks"
	"github.com/peasant-labs/peasant/internal/htmlpage"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/observationinventory"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/peasant/internal/syncjobs"
	schema "github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// Package-local response bodies.
const (
	responseHealthOK     = `{"status":"ok"}`
	responseShuttingDown = `{"status":"shutting_down"}`
)

// MockConfigResponse is the JSON response for GET /api/v1/config/mock.
// Canonical definition is in the github.com/peasant-labs/schema module; this
// alias maintains backward compatibility.
type MockConfigResponse = schema.MockConfigResponse

// ServerConfig holds the configuration for the web dashboard server.
type ServerConfig struct {
	Port         int
	Provider     DataProvider
	Hub          *Hub
	DevMode      bool
	DevProxyAddr string // e.g. "localhost:3000"
	WebAssets    fs.FS  // embedded SPA assets (nil in dev mode)
	MockConfig   *MockConfigResponse
	// Experimental unlocks shelved web surfaces (the code map section).
	// Set from `peasant web start --experimental`; default off.
	Experimental bool
	// Store is the SQLite analytics store, used to wire the annotation REST handlers.
	// Nil disables annotation endpoints (returns 503).
	Store *store.Store
	// SegmentReader reads stored entries for the transcript segment producer.
	// Nil falls back to Store; when neither is set the segment reads answer
	// 503. A reader that is also a full store (the mock transcript store a
	// mocked sessions section is served from) serves the v=2 positioned reads
	// too, so every transcript read of a session comes from one store. It is
	// an interface so a focused test can drive the cut, the short-page arm, and
	// the single-flight guard without a real database.
	SegmentReader SegmentReader
	// Config is the loaded application config. Used by the sync handler for
	// redaction settings and push configuration. Nil disables sync endpoints.
	Config *config.Config
	// ConfigPath is the configuration file Config was loaded from. The settings
	// routes read and write it, and a setting saved through them applies to
	// the sync handler at once. Empty disables the settings routes.
	ConfigPath string
	// RepositoryIdentityResolver resolves private discovery rows into logical
	// repository cohorts. Nil uses the production Git topology resolver.
	RepositoryIdentityResolver ingest.RepositoryIdentityResolver
	// OutputDir is the peasant-sync output directory the saved transcripts live
	// under. Empty falls back to the default data directory's peasant-sync path.
	// The server serves a transcript download from here, so a server started
	// with --data-dir resolves the same tree the harvest wrote.
	OutputDir string
	// ConfigHome, DataHome, and StateHome override the XDG roots the handlers
	// resolve their config, data, and state paths under: the overrides the
	// --config-dir/--data-dir/--state-dir flags carry. Empty falls back to the
	// process environment.
	ConfigHome string
	DataHome   string
	StateHome  string
	// HookBinding is bound into every git hook the server installs, so the
	// hook runs with the configuration, rules, and store the server runs with.
	HookBinding githooks.Binding
}

// Server is the HTTP server for the web dashboard.
type Server struct {
	cfg    ServerConfig
	server *http.Server
	hub    *Hub
	// lns are the loopback listeners Listen bound: IPv4 first, then IPv6
	// when the host has an IPv6 loopback.
	lns []net.Listener

	// groupedMu guards groupedVariants. Registration happens during Listen and,
	// for a route owner that registers later, before Serve; handlers read it.
	groupedMu       sync.RWMutex
	groupedVariants map[GroupedRouteVariant]GroupedVariantSource
	// groupedRevision is the browsing revision captured at startup. A member
	// scope issued under a different revision is refused rather than replayed.
	// It never changes with the saved kickstart selection.
	groupedRevision string
	// memberScopes is the bounded server-local TTL cache of opaque member scopes.
	memberScopes *memberScopeCache
	// groupedGathers holds the candidate sets of recent grouped list reads, so
	// the later pages of one read at one store revision do not gather again.
	groupedGathers *groupedGatherCache

	// segments computes and caches transcript segment directories for the
	// transcript read path. It is nil when the server has no stored-session
	// reader, and the three segment reads then answer 503.
	segments *segmentProducer

	// live is the configuration the handlers apply: Config plus every setting
	// saved through the settings routes since the server started.
	live *liveConfig

	// kickstart holds the live setup sessions, one per scope. Listen creates it.
	kickstart *kickstartSessions
	// kickstartTune lets a test replace members of the session environment
	// before the sessions are created. Production leaves it nil.
	kickstartTune func(*kickstartEnv)
	// syncTune lets a test replace members of the sync handler before its routes
	// are mounted. Production leaves it nil.
	syncTune func(*syncHandler)

	// syncJobs is the publishes and privacy checks that run now.
	syncJobs *syncjobs.Registry

	// bg tracks background tasks spawned by request handlers (WebSocket
	// broadcasts after a mutation). Shutdown drains it so no task can touch
	// the store after the owner closes it.
	bg sync.WaitGroup

	// shutdownOnce/shutdownDone coordinate Serve returning after an
	// asynchronous Shutdown (such as handleShutdown) finishes draining active
	// HTTP responses and background tasks.
	shutdownOnce sync.Once
	shutdownDone chan struct{}
}

// spawnBackground runs fn on its own goroutine, tracked in s.bg so Shutdown
// waits for it. ctx is the serve context: cancellation interrupts the task's
// store reads so shutdown stays prompt.
func (s *Server) spawnBackground(ctx context.Context, fn func(context.Context)) {
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		fn(ctx)
	}()
}

// Addr returns the IPv4 loopback address after Listen has bound.
// Returns nil if the server has not started listening.
func (s *Server) Addr() net.Addr {
	if len(s.lns) > 0 {
		return s.lns[0].Addr()
	}
	return nil
}

// NewServer creates a Server with the given configuration.
func NewServer(cfg ServerConfig) *Server {
	s := &Server{
		cfg:             cfg,
		hub:             cfg.Hub,
		groupedVariants: make(map[GroupedRouteVariant]GroupedVariantSource),
		memberScopes:    newMemberScopeCache(memberScopeTTL, memberScopeMaxEntries),
		groupedGathers:  newGroupedGatherCache(groupedGatherTTL, groupedGatherMaxEntries),
		live:            newLiveConfig(cfg.Config),
		shutdownDone:    make(chan struct{}),
		syncJobs:        syncjobs.NewRegistry(),
	}
	if provider, ok := cfg.Provider.(groupedCandidateProvider); ok {
		s.groupedRevision = provider.GroupedScopeRevision()
	}
	segmentReader := cfg.SegmentReader
	if segmentReader == nil && cfg.Store != nil {
		segmentReader = cfg.Store
	}
	if segmentReader != nil {
		s.segments = newSegmentProducer(segmentReader)
	}
	return s
}

// Listen binds the server to the configured port on the loopback interface
// and sets up routes. After Listen returns, Addr() returns the bound address.
// Call Serve to start accepting connections.
func (s *Server) Listen(ctx context.Context) error {
	fetchTimeout, err := collectiveobservations.RuntimeFetchTimeout()
	if err != nil {
		return err
	}
	// The settings catalog derives from the Config type and the `peasant
	// config` registry. A defect there is a build defect: fail the start
	// rather than the first settings request.
	catalog, err := buildSettingCatalog()
	if err != nil {
		return fmt.Errorf("settings catalog: %w", err)
	}
	mux := http.NewServeMux()

	// Grouped list views are opt-in over the existing flat list and search
	// routes. The provider's predicates are registered once here so the member
	// operation can replay whichever route produced a rendered group.
	s.registerProviderGroupedVariants()

	// API routes
	mux.HandleFunc("GET "+defaults.RouteHealth.String(), s.handleHealth)
	if s.cfg.Store != nil {
		mux.Handle("GET "+defaults.RouteAttachment.String(), s.handleAttachment())
	}
	mux.HandleFunc("POST "+defaults.RouteShutdown.String(), s.handleShutdown(ctx))
	mux.HandleFunc(defaults.RouteWS.String(), s.handleWebSocket)
	mux.HandleFunc("GET "+defaults.RouteConfigMock.String(), s.handleMockConfig)
	mux.HandleFunc("GET "+defaults.RouteConfigCapabilities.String(), s.handleUICapabilities)
	mux.HandleFunc("GET "+defaults.RouteSessions.String(), s.handleSessions)
	mux.HandleFunc("GET "+defaults.RouteSessionDetail.String(), s.handleSessionDetail)
	mux.HandleFunc("GET "+defaults.RouteSessionCommits.String(), s.handleSessionCommits)
	mux.HandleFunc("GET "+defaults.RouteSessionPullRequests.String(), s.handleSessionPullRequests)
	mux.HandleFunc("GET "+defaults.RouteSessionSummaries.String(), s.handleSessionSummariesByID)
	mux.HandleFunc("GET /api/v1/web/discovery", s.handleWebDiscovery)
	mux.HandleFunc("GET "+defaults.RouteSessionTranscript.String(), s.handleSessionTranscript)
	mux.HandleFunc("GET "+defaults.RouteSessionTranscriptSegments.String(), s.handleTranscriptSegments)
	mux.HandleFunc("GET "+defaults.RouteSessionTranscriptSegment.String(), s.handleTranscriptSegment)
	mux.HandleFunc("GET "+defaults.RouteSessionTranscriptWindow.String(), s.handleTranscriptWindow)
	mux.HandleFunc(schemaroute.LocalGetSessionTranscriptOutline.MuxPattern(), s.handleTranscriptOutline)
	mux.HandleFunc(schemaroute.LocalListSessionChildren.MuxPattern(), s.handleSessionChildren)
	mux.HandleFunc("GET /api/v1/annotations/review-sessions", s.handleReviewSessions)
	mux.HandleFunc("POST "+defaults.RouteLocalFeedback.String(), s.handleLocalFeedback)

	// Local owner and claim routes: the web claim control's read, claim, and
	// decline. The claim log stays store state; the prompt decision is shared
	// with the sign-in prompt's decision file.
	localOwner := &localOwnerHandler{store: s.cfg.Store, configHome: s.cfg.ConfigHome, stateHome: s.cfg.StateHome}
	localOwner.register(mux)

	// Map / Review routes plus the home-picker summary
	mux.HandleFunc("GET "+defaults.RouteProjectsSummary.String(), s.handleProjectSummaries)
	mux.HandleFunc("GET "+defaults.RouteProjectResolve.String(), s.handleProjectResolve)
	mux.HandleFunc("GET "+defaults.RouteMapGraph.String(), s.handleMapGraph)
	mux.HandleFunc("GET "+defaults.RouteMapNode.String(), s.handleMapNode)
	mux.HandleFunc("GET "+defaults.RouteMapTasks.String(), s.handleMapTasks)
	mux.HandleFunc("GET "+defaults.RouteReview.String(), s.handleReviewChanges)
	mux.HandleFunc("GET "+defaults.RouteReviewChange.String(), s.handleReviewChange)
	mux.HandleFunc("GET "+defaults.RouteReviewDiff.String(), s.handleReviewDiff)
	mux.HandleFunc("GET "+defaults.RouteSearch.String(), s.handleSearch)
	mux.HandleFunc("GET "+defaults.RouteQuality.String(), s.handleQualityPage)
	mux.HandleFunc("GET "+groupedMembersRoute, s.handleHelperGroupMembers)

	// Annotation REST routes
	ah := &annotationHandler{
		annotationStore: s.cfg.Store,
		hub:             s.hub,
		spawn:           func(fn func(context.Context)) { s.spawnBackground(ctx, fn) },
		configHome:      s.cfg.ConfigHome,
	}
	if s.cfg.Store != nil {
		ah.typeReader = annotations.NewTypeReader(s.cfg.Store)
	}
	mux.HandleFunc("GET "+defaults.RouteAnnotations.String(), ah.handleGetAnnotations)
	mux.HandleFunc("GET "+defaults.RouteAnnotationTypes.String(), ah.handleGetAnnotationTypes)
	mux.HandleFunc("POST "+defaults.RouteAnnotations.String(), ah.handleCreateAnnotation)
	mux.HandleFunc("POST "+defaults.RouteAnnotationsBatch.String(), ah.handleBatchCreateAnnotations)
	mux.HandleFunc(schemaroute.LocalDeleteAnnotation.MuxPattern(), ah.handleDeleteAnnotation)

	// Sync/push routes
	sh := &syncHandler{
		store:        s.cfg.Store,
		config:       s.live,
		groupedReads: s,
		configHome:   s.cfg.ConfigHome,
		configPath:   s.cfg.ConfigPath,
		dataHome:     s.cfg.DataHome,
		stateHome:    s.cfg.StateHome,
		jobs:         s.syncJobs,
		working: func() func() {
			s.bg.Add(1)
			return s.bg.Done
		},
	}
	(&syncJobsHandler{jobs: s.syncJobs}).register(mux)
	if s.cfg.Store != nil {
		reviews, err := sh.newPrivacyReview()
		if err != nil {
			return err
		}
		sh.reviews = reviews
		(&reviewHandler{service: reviews}).register(mux)
	}
	// The import reports its state to every saved setup session that is kept.
	kickstartFeed := newKickstartImportFeed()
	sh.kickstartFeed = kickstartFeed
	if s.syncTune != nil {
		s.syncTune(sh)
	}
	// The grouped sync chooser view registers the exact sync predicate on the
	// same member seam the sessions and search routes use, so expanding a sync
	// helper group replays the sync route rather than another route's set.
	if s.cfg.Store != nil {
		if err := s.RegisterGroupedRouteVariant(GroupedVariantSource{
			Variant: GroupedRouteSync,
			Gather:  sh.gatherGroupedSyncCandidates,
		}); err != nil {
			return fmt.Errorf("register grouped sync route variant: %w", err)
		}
	}
	mux.HandleFunc("GET "+defaults.RouteSyncSessions.String(), sh.handleSyncSessions)
	mux.HandleFunc("GET "+defaults.RouteSyncAuth.String(), sh.handleSyncAuth)
	mux.HandleFunc("GET "+defaults.RouteSyncRedactions.String(), sh.handleSyncRedactions)
	mux.HandleFunc("POST "+defaults.RouteSyncPush.String(), sh.handleSyncPush)
	mux.HandleFunc("POST "+defaults.RouteSyncLogin.String(), sh.handleSyncLogin)
	mux.HandleFunc("POST "+defaults.RouteSyncLogout.String(), sh.handleSyncLogout)
	mux.HandleFunc("POST "+defaults.RouteSyncIngest.String(), sh.handleSyncIngest)
	mux.HandleFunc("GET "+defaults.RouteSyncIngestStatus.String(), sh.handleSyncIngestStatus)
	mux.HandleFunc("POST "+defaults.RouteSyncIngestSession.String(), sh.handleSyncIngestSession)

	// Publishing reads: the publication state of sessions and the Village
	// collectives the user can publish to.
	ph := &publishingHandler{store: s.cfg.Store, configHome: s.cfg.ConfigHome}
	if selection, ok := s.cfg.Provider.(selectionScopeReader); ok {
		ph.selection = selection
	}
	mux.HandleFunc("GET "+defaults.RoutePublications.String(), ph.handlePublications)
	var homeStore homeReader
	if s.cfg.Store != nil {
		homeStore = s.cfg.Store
	}
	identityResolver := s.cfg.RepositoryIdentityResolver
	if identityResolver == nil {
		identityResolver = ingest.NewGitRepositoryIdentityResolver()
	}
	ph.resolver = identityResolver
	sh.home = &homeHandler{reader: homeStore, sync: sh, publishing: ph, resolver: identityResolver}
	mux.HandleFunc("GET "+defaults.RouteVillageCollectives.String(), ph.handleVillageCollectives)
	observations := &collectiveObservationHandler{service: collectiveobservations.New(collectiveobservations.Dependencies{Store: s.cfg.Store, ConfigHome: s.cfg.ConfigHome, LocallyHeldTranscriptIDs: observationinventory.Held(s.cfg.Store), FetchTimeout: fetchTimeout})}
	observations.register(mux)

	// Auto-publish rules: save or remove a rule, and install its hooks in one
	// recorded repository.
	aph := &autoPublishHandler{store: s.cfg.Store, config: s.live, settingsPath: s.cfg.ConfigPath, configHome: s.cfg.ConfigHome, binding: s.cfg.HookBinding}
	mux.HandleFunc("PUT "+defaults.RouteAutoPublishRule.String(), aph.handleSaveRule)
	mux.HandleFunc("DELETE "+defaults.RouteAutoPublishRule.String(), aph.handleDeleteRule)
	mux.HandleFunc("POST "+defaults.RouteAutoPublishInstall.String(), aph.handleInstall)

	// Settings routes: every configuration key and auto-publish rule, and one
	// key changed at a time.
	settingsRoutes := &settingsHandler{catalog: catalog, path: s.cfg.ConfigPath, live: s.live, git: &ingest.ExecGitResolver{}, rules: aph}
	mux.HandleFunc("GET "+defaults.RouteSettings.String(), settingsRoutes.handleGetSettings)
	mux.HandleFunc("PATCH "+defaults.RouteSettings.String(), settingsRoutes.handleUpdateSetting)

	// Kickstart routes: the local setup sessions and their live topic.
	sessionEnv := s.kickstartEnv(ctx)
	if s.kickstartTune != nil {
		s.kickstartTune(&sessionEnv)
	}
	s.kickstart = newKickstartSessions(sessionEnv)
	kickstartFeed.attach(s.kickstart)
	if s.hub != nil {
		s.hub.attachKickstart(s.kickstart)
	}
	registerKickstartRoutes(mux, &kickstartHandler{
		sessions:   s.kickstart,
		configPath: s.cfg.ConfigPath,
		commit:     &kickstartCommitter{sessions: s.kickstart, ingest: sh, live: s.live, catalog: catalog, feed: kickstartFeed},
	})

	// Static assets or dev proxy
	if s.cfg.DevMode && s.cfg.DevProxyAddr != "" {
		proxyURL, err := url.Parse("http://" + s.cfg.DevProxyAddr)
		if err != nil {
			return fmt.Errorf("invalid dev proxy address: %w", err)
		}
		proxy := httputil.NewSingleHostReverseProxy(proxyURL)
		mux.Handle("/", proxy)
	} else if s.cfg.WebAssets != nil {
		mux.Handle("/", &spaHandler{fs: http.FS(s.cfg.WebAssets)})
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(defaults.HeaderContentType, defaults.ContentHTML.String())
			w.Write(webDashboardNotBundledHTML)
		})
	}

	s.server = &http.Server{
		Handler: requestLogger(localRequestGuard(mux), mux),
	}

	lns, err := listenLoopback(s.cfg.Port)
	if err != nil {
		return err
	}
	s.lns = lns

	return nil
}

// Serve starts accepting connections and blocks until shutdown.
// Listen must be called first.
func (s *Server) Serve(ctx context.Context) error {
	if len(s.lns) == 0 {
		return fmt.Errorf("server not listening; call Listen first")
	}

	// Start hub in background
	if s.hub != nil {
		go s.hub.Run(ctx)
	}

	port := s.lns[0].Addr().(*net.TCPAddr).Port
	slog.Info("http: listening", "port", port)

	errCh := make(chan error, len(s.lns))
	for _, ln := range s.lns {
		go func() {
			errCh <- s.server.Serve(ln)
		}()
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), defaults.ServerShutdownGrace)
		defer cancel()
		return s.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			<-s.shutdownDone
			return nil
		}
		// One listener failed; stop the others so none keeps serving alone.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), defaults.ServerShutdownGrace)
		defer cancel()
		_ = s.Shutdown(shutdownCtx)
		return err
	}
}

// ListenAndServe binds and serves in one call. Blocks until shutdown.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if err := s.Listen(ctx); err != nil {
		return err
	}
	return s.Serve(ctx)
}

// Shutdown gracefully stops the server, then waits for every tracked
// background task so the caller can safely close the store afterwards.
func (s *Server) Shutdown(ctx context.Context) error {
	defer s.shutdownOnce.Do(func() { close(s.shutdownDone) })
	// A publish that has not sent everything stops now. One that waits for
	// Village's answer has the rest of ctx to save it.
	s.syncJobs.Close()
	var err error
	if s.server != nil {
		err = s.server.Shutdown(ctx)
		if errors.Is(err, context.DeadlineExceeded) {
			// A browser opens spare connections it sends nothing on, and a page
			// can be mid-request. Neither may keep a stopped server alive.
			err = s.server.Close()
		}
	}
	s.syncJobs.Abandon()
	if s.kickstart != nil {
		s.kickstart.shutdown()
	}
	s.bg.Wait()
	return err
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	fmt.Fprint(w, responseHealthOK)
}

func (s *Server) handleMockConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.cfg.MockConfig == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "mock config not available")
		return
	}

	data, err := json.Marshal(s.cfg.MockConfig)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to marshal config")
		return
	}
	w.Write(data)
}

// handleUICapabilities advertises the UI capability tokens enabled for this
// running server process so the bundled SPA can decide at runtime which
// optional surfaces to make discoverable. Always available — a default
// (non-experimental) server advertises no tokens (the uiCapabilities field is
// omitted). The advertised set is derived once from server config via the
// single flag->token policy point (uiCapabilitiesForConfig) and canonicalized
// (validated, deduped, sorted) by newUICapabilitiesResponse.
//
// The response carries Cache-Control: no-store because the capability set is
// per-process: a cached answer reused across a restart with different flags
// would advertise stale capabilities.
func (s *Server) handleUICapabilities(w http.ResponseWriter, _ *http.Request) {
	resp, err := newUICapabilitiesResponse(uiCapabilitiesForConfig(s.cfg))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to build UI capabilities advertisement: "+err.Error())
		return
	}

	data, err := json.Marshal(resp)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to marshal UI capabilities response")
		return
	}

	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	w.Header().Set(defaults.HeaderCacheControl, defaults.CacheControlNoStore)
	w.Write(data)
}

// handleSessionDetail serves the flat local single-session read: the validated
// durable detail fields at the JSON root plus authorized
// relationshipNavigation. It applies no discovery or selection scope, because
// a caller holding an identifier is not browsing and a stored session stays
// reachable through a direct deep link. A malformed identifier is the caller's
// mistake; a valid identifier that names no stored session is an honest 404.
func (s *Server) handleSessionDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	if s.cfg.Provider == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "data provider not available")
		return
	}

	sessionID := r.PathValue("id")
	if sessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "missing session ID")
		return
	}
	if _, err := ingest.NewSessionID(sessionID); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid session ID")
		return
	}

	detail, err := SessionDetailReadForProvider(r.Context(), s.cfg.Provider, sessionID)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			writeJSONError(w, http.StatusNotFound, "session not found")
			return
		}
		writeDiscoveryError(w, "failed to load session detail", err)
		return
	}

	data, err := json.Marshal(detail)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to marshal session detail")
		return
	}
	w.Write(data)
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.cfg.Provider == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "data provider not available")
		return
	}

	// view is opt-in. Omission preserves the exact legacy flat envelope; only
	// the published grouped value selects the grouped payload, and any other
	// value is refused rather than silently served as flat.
	view := r.URL.Query().Get("view")
	if view != "" && view != groupedViewValue {
		writeAPIError(w, http.StatusBadRequest,
			fmt.Sprintf("Sessions could not be listed because query field \"view\" is %q in internal/api.handleSessions. No sessions were returned, because an unpublished view value cannot be served safely. Omit view for the flat list or use view=%s, then retry.", view, groupedViewValue),
			"grouped_view_unknown")
		return
	}
	if view == groupedViewValue {
		s.serveGroupedSessions(w, r)
		return
	}

	summaries, err := s.cfg.Provider.SessionSummaries(r.Context())
	if err != nil {
		writeDiscoveryError(w, "failed to fetch sessions", err)
		return
	}

	// Wrap in the same envelope shape as the WebSocket ChannelSessions payload
	// so REST and WS consumers share a single response contract.
	type sessionsEnvelope struct {
		Sessions any `json:"sessions"`
	}
	data, err := json.Marshal(sessionsEnvelope{Sessions: summaries})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to marshal sessions")
		return
	}
	w.Write(data)
}

// handleSessionSummariesByID resolves links. It answers with summaries for
// exactly the identifiers named in ?ids=, applying neither origin scope nor
// selection scope, because a caller holding identifiers is not browsing.
// Hiding a session from a list is discovery scope and never access control.
//
// An identifier that names no stored session is omitted from the answer, so a
// partially stale link still resolves the sessions that do exist.
func (s *Server) handleSessionSummariesByID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	if s.cfg.Provider == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "data provider not available")
		return
	}

	raw := r.URL.Query().Get("ids")
	ids := make([]string, 0, strings.Count(raw, ",")+1)
	for _, id := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			ids = append(ids, trimmed)
		}
	}
	if len(ids) == 0 {
		writeAPIError(w, http.StatusBadRequest,
			"Session summaries could not be resolved because the request named no session identifiers in internal/api.handleSessionSummariesByID, which ran while a linked evidence set was being opened. Nothing was returned, because an empty link is a caller mistake rather than an empty machine. Send GET "+defaults.RouteSessionSummaries.String()+"?ids=<comma-separated session ids> with at least one identifier, then retry.",
			"session_summaries_ids_required")
		return
	}

	summaries, err := s.cfg.Provider.SessionSummariesByID(r.Context(), ids)
	if err != nil {
		writeDiscoveryError(w, "failed to resolve linked sessions", err)
		return
	}

	// The same envelope shape the discovery list and the WebSocket sessions
	// channel use, so every sessions consumer shares one response contract.
	type sessionsEnvelope struct {
		Sessions any `json:"sessions"`
	}
	data, err := json.Marshal(sessionsEnvelope{Sessions: summaries})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to marshal sessions")
		return
	}
	w.Write(data)
}

func (s *Server) handleSessionTranscript(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "missing session ID")
		return
	}

	if s.cfg.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store not available")
		return
	}

	sid, sidErr := ingest.NewSessionID(sessionID)
	if sidErr != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid session ID")
		return
	}

	hostSlug, parentID, err := s.cfg.Store.LookupSessionLocation(r.Context(), sid)
	if err != nil || hostSlug == "" {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}

	// Construct the session directory under the saved-transcript output tree.
	// The server resolves the tree the harvest actually wrote: OutputDir when
	// set (a server started with --data-dir), else the default data directory's
	// peasant-sync path. Reading from the default when the harvest wrote
	// elsewhere is the download data-dir defect this handler fixes.
	output := s.cfg.OutputDir
	if output == "" {
		output = filepath.Join(string(defaults.ResolveDataDirPathWith(s.cfg.DataHome)), "peasant-sync")
	}
	var sessionDir string
	if parentID != "" {
		sessionDir = filepath.Join(output, hostSlug, parentID, "subagents", sessionID)
	} else {
		sessionDir = filepath.Join(output, hostSlug, sessionID)
	}

	// Try JSONL first, then JSON
	var transcriptPath string
	for _, ext := range []string{string(ingest.SourceFormatJSONL), string(ingest.SourceFormatJSON)} {
		candidate := filepath.Join(sessionDir, sessionID+defaults.TranscriptPrefix+ext)
		if _, statErr := os.Stat(candidate); statErr == nil {
			transcriptPath = candidate
			break
		}
	}

	if transcriptPath == "" {
		// The database still holds the session; only the saved file is gone.
		// Name where it was looked for and the command that saves it again.
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("the saved transcript file for session %s is missing from %s; the session is still stored in the database; run peasant harvest --force --session %s to save it again", sessionID, sessionDir, sessionID))
		return
	}

	// Serve as download with original filename
	filename := filepath.Base(transcriptPath)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeFile(w, r, transcriptPath)
}

func (s *Server) handleReviewSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())

	if s.cfg.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store not available")
		return
	}

	// Query sessions that have agent (llm-judge) friction annotations,
	// with counts of agent and human episodes. The store owns the read so the
	// queue shares the session turn count definition instead of re-deriving it.
	type reviewRow struct {
		ID string `json:"id"`
		// TurnCount is the count the queue row shows: the conversation
		// turn count.
		TurnCount     int    `json:"turnCount"`
		Project       string `json:"project"`
		AgentEpisodes int    `json:"agentEpisodes"`
		HumanEpisodes int    `json:"humanEpisodes"`
		Status        string `json:"status"`
	}

	stored, err := s.cfg.Store.ListFrictionReviewSessions(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("query failed: %s", err))
		return
	}
	rows := make([]reviewRow, 0, len(stored))
	for _, row := range stored {
		project := row.Project
		if idx := strings.LastIndex(project, "/"); idx >= 0 {
			project = project[idx+1:]
		}
		status := "pending"
		if row.HumanEpisodes > 0 {
			status = "done"
		}
		rows = append(rows, reviewRow{
			ID:            row.SessionID,
			TurnCount:     row.TurnCount,
			Project:       project,
			AgentEpisodes: row.AgentEpisodes,
			HumanEpisodes: row.HumanEpisodes,
			Status:        status,
		})
	}

	data, _ := json.Marshal(map[string]any{"sessions": rows})
	w.Write(data)
}

func (s *Server) handleShutdown(_ context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Only allow shutdown from localhost. This reads the peer address the
		// kernel reports, not a header the client sets, so it stays a backstop
		// even though the loopback bind already keeps other hosts out.
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		isLocal := false
		for _, addr := range defaults.LocalhostAddrs {
			if host == addr {
				isLocal = true
				break
			}
		}
		if !isLocal {
			http.Error(w, "forbidden: shutdown only from localhost", http.StatusForbidden)
			return
		}

		w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
		fmt.Fprint(w, responseShuttingDown)
		time.Sleep(defaults.ServerFlushDelay)

		// Trigger shutdown asynchronously
		go func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), defaults.ServerShutdownTimeout)
			defer cancel()
			if err := s.Shutdown(shutdownCtx); err != nil {
				log.Printf("server shutdown error: %v", err)
			}
		}()
	}
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		http.Error(w, "websocket hub not initialized", http.StatusInternalServerError)
		return
	}
	s.hub.HandleUpgrade(w, r)
}

// spaHandler serves embedded SPA assets with fallback to index.html for client-side routing.
type spaHandler struct {
	fs http.FileSystem
}

type spaRoutePrefix = defaults.SPARoutePrefix

const (
	spaProjectsRoute                = defaults.SPARouteProjects
	spaMapRoute      spaRoutePrefix = "/map/"
	spaReviewRoute   spaRoutePrefix = "/review/"
)

var spaDynamicRoutePrefixes = [...]spaRoutePrefix{
	spaProjectsRoute,
	spaMapRoute,
	spaReviewRoute,
}

func (h *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	// Normalize: strip trailing slash for filesystem lookup (http.FS rejects
	// trailing slashes). Keep the original for http.FileServer delegation.
	cleanPath := strings.TrimRight(path, "/")
	if cleanPath == "" {
		cleanPath = "/"
	}

	// Try to open the requested path as a static asset.
	f, err := h.fs.Open(cleanPath)
	if err == nil {
		stat, statErr := f.Stat()
		f.Close()
		if statErr == nil && !stat.IsDir() {
			// Exact static file match — delegate to http.FileServer.
			http.FileServer(h.fs).ServeHTTP(w, r)
			return
		}
		if statErr == nil && stat.IsDir() {
			// It's a directory — check if it has its own index.html.
			indexPath := cleanPath + defaults.SPAFallbackFile
			if idx, idxErr := h.fs.Open(indexPath); idxErr == nil {
				idx.Close()
				// Serve the directory's index.html directly to avoid
				// http.FileServer's /index.html → ./ redirect.
				h.serveFile(w, r, indexPath)
				return
			}
		}
	}

	// No exact match. Apply fallback logic based on file extension:
	//
	// - .txt (RSC flight data): walk up to find nearest parent's index.txt.
	//   Next.js requests /projects/foo/index.txt for client-side navigation
	//   to a catch-all route, but only /projects/index.txt was statically
	//   generated. It also appends .txt directly to dotted dynamic segments,
	//   such as timestamp-based Strike session IDs. Serving the catch-all's
	//   .txt enables client-side navigation for both forms.
	//
	// - No extension or .html: SPA fallback to nearest index.html.
	//
	// - Everything else (.js, .css, .json, etc.): 404.
	ext := pathExt(cleanPath)
	if ext == ".txt" && isSPADynamicRoute(cleanPath) {
		fallback := h.nearestFile(strings.TrimSuffix(path, ".txt"), "/index.txt")
		h.serveStaticFile(w, r, fallback)
		return
	}
	if ext == ".txt" && strings.HasSuffix(cleanPath, "/index.txt") {
		fallback := h.nearestFile(path, "/index.txt")
		h.serveStaticFile(w, r, fallback)
		return
	}
	// Dynamic route segments are user/project/session identities, not assets.
	// A period in one of those identities must not turn the route into a file
	// request; static assets live outside these route prefixes.
	if isSPADynamicRoute(cleanPath) {
		fallback := h.nearestFile(path, defaults.SPAFallbackFile)
		h.serveFile(w, r, fallback)
		return
	}
	if ext != "" && ext != ".html" {
		http.NotFound(w, r)
		return
	}
	fallback := h.nearestFile(path, defaults.SPAFallbackFile)
	h.serveFile(w, r, fallback)
}

func isSPADynamicRoute(path string) bool {
	for _, prefix := range spaDynamicRoutePrefixes {
		if strings.HasPrefix(path, string(prefix)) {
			return true
		}
	}
	return false
}

// webDashboardNotBundledHTML is served in place of the local app when the
// embedded web/out holds no index.html, i.e. only the tracked
// `web/out/.gitkeep` placeholder (`go install …@tag`, `nix build`, or a bare
// `go build` after `make web-stub`), and when no assets are configured at all.
// The release binaries embed the real app and never reach it. It carries
// htmlpage.NotBundledPhrase, which the release workflows search for.
var webDashboardNotBundledHTML = htmlpage.MustRender(htmlpage.NotBundled)

// serveFile opens the given path from the embedded FS and writes it as HTML.
// Unlike http.FileServer, it does not issue a 301 redirect for /index.html.
func (h *spaHandler) serveFile(w http.ResponseWriter, _ *http.Request, filePath string) {
	f, err := h.fs.Open(filePath)
	if err != nil {
		// No index.html in the embedded FS — the dashboard isn't bundled (only
		// the `.gitkeep` placeholder was embedded). Serve a built-in notice with
		// 200 instead of a bare 404, so the SPA root is actionable. Real-asset
		// 404s are unaffected: the caller only routes no-extension/.html SPA
		// paths here (other extensions 404 before serveFile).
		w.Header().Set(defaults.HeaderContentType, defaults.ContentHTML.String())
		w.WriteHeader(http.StatusOK)
		w.Write(webDashboardNotBundledHTML)
		return
	}
	defer f.Close()

	w.Header().Set(defaults.HeaderContentType, defaults.ContentHTML.String())
	io.Copy(w, f)
}

// serveStaticFile opens the given path and serves it with auto-detected content type.
// Used for non-HTML fallbacks (e.g. RSC .txt flight data).
func (h *spaHandler) serveStaticFile(w http.ResponseWriter, _ *http.Request, filePath string) {
	f, err := h.fs.Open(filePath)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	defer f.Close()

	ct := "application/octet-stream"
	switch pathExt(filePath) {
	case ".txt":
		ct = "text/plain; charset=utf-8"
	case ".json":
		ct = defaults.ContentJSON.String()
	}
	w.Header().Set(defaults.HeaderContentType, ct)
	io.Copy(w, f)
}

// nearestFile walks up from path to find the nearest directory containing
// the given filename suffix. For example, with suffix="/index.html" and
// path="/projects/foo/bar", it checks /projects/foo/bar/index.html, then
// /projects/foo/index.html, /projects/index.html, and /index.html.
func (h *spaHandler) nearestFile(reqPath string, suffix string) string {
	p := strings.TrimRight(reqPath, "/")
	for p != "" {
		candidate := p + suffix
		if f, err := h.fs.Open(candidate); err == nil {
			f.Close()
			return candidate
		}
		slash := strings.LastIndex(p, "/")
		if slash < 0 {
			break
		}
		p = p[:slash]
	}
	return suffix
}

// pathExt returns the file extension of the last path segment (e.g. ".js",
// ".txt"). Returns "" for paths without an extension (directory-like routes).
func pathExt(p string) string {
	return path.Ext(p)
}

// diagnosticPathKey lets the pre-mux local guard use the same private route
// description as the request logger. It is set only for sensitive paths.
type diagnosticPathKey struct{}

// requestDiagnosticPath uses the actual mux to identify preview requests even
// before the guard runs. Unknown or unclean paths under the setup-session route
// are conservatively masked: a malformed preview may not match any mux route.
// Other registered, canonical routes retain their existing path diagnostics.
func requestDiagnosticPath(mux *http.ServeMux, r *http.Request) string {
	prefix := defaults.RouteKickstartSessions.String() + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) && !strings.HasPrefix(path.Clean(r.URL.Path), prefix) {
		return r.URL.Path
	}
	_, pattern := mux.Handler(r)
	if pattern == "GET "+defaults.RouteKickstartPreview.String() {
		return defaults.RouteKickstartPreview.String()
	}
	if pattern != "" && pattern != "/" && path.Clean(r.URL.EscapedPath()) == r.URL.EscapedPath() {
		return r.URL.Path
	}
	return defaults.RouteKickstartSessions.String() + "/{path omitted}"
}

// diagnosticPath returns the safe route description supplied before the guard,
// or the ordinary path for unrelated requests such as WebSocket handshakes.
func diagnosticPath(r *http.Request) string {
	if description, ok := r.Context().Value(diagnosticPathKey{}).(string); ok {
		return description
	}
	return r.URL.Path
}

// requestLogger wraps an http.Handler with slog-based request logging.
// Logs method, path, status, and duration for every request, and the error
// code of a refusal that names one.
func requestLogger(next http.Handler, mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if description := requestDiagnosticPath(mux, r); description != r.URL.Path {
			r = r.WithContext(context.WithValue(r.Context(), diagnosticPathKey{}, description))
		}
		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		attrs := []any{
			"method", r.Method,
			"path", diagnosticPath(r),
			"status", rw.status,
		}
		if rw.code != "" {
			attrs = append(attrs, "code", rw.code)
		}
		attrs = append(attrs, "dur", time.Since(start).Round(time.Millisecond))
		slog.Info("http", attrs...)
	})
}

// statusRecorder captures the HTTP status code written by the handler, and
// the error code of a refusal written through writeAPIError.
// It implements http.Hijacker so WebSocket upgrades work through the wrapper.
type statusRecorder struct {
	http.ResponseWriter
	status int
	code   string
}

var _ errorCodeRecorder = (*statusRecorder)(nil)

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) recordErrorCode(code string) {
	r.code = code
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := r.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, fmt.Errorf("underlying ResponseWriter does not implement http.Hijacker")
}
