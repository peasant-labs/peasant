package defaults

import "time"

// DefaultPort is the default port for the web dashboard server.
const DefaultPort = 8690

// Server timeouts and intervals.
const (
	ServerShutdownGrace   = 2 * time.Second
	ServerShutdownTimeout = 5 * time.Second
	ServerBroadcastTick   = 5 * time.Second
	ServerFlushDelay      = 100 * time.Millisecond
	ServerClientTimeout   = 2 * time.Second
	ServerWriteTimeout    = 10 * time.Second
	// ServerPortReleaseWait bounds how long starting a server waits for another
	// process to stop accepting connections on the requested port, so a server
	// that `peasant web stop` just asked to shut down can release it first.
	ServerPortReleaseWait = time.Second
	// ServerPortProbeInterval is the pause between two checks of the port.
	ServerPortProbeInterval = 100 * time.Millisecond
	// ServerPortProbeTimeout bounds one connection attempt to a loopback address.
	ServerPortProbeTimeout = 500 * time.Millisecond
)

// Server buffer sizes and limits.
const (
	ServerWriteChSize = 64
	ServerReadLimit   = 4096
)

// Route is a typed API route path.
type Route string

func (r Route) String() string { return string(r) }

// SPARoutePrefix is the path prefix of a client-side route of the web
// dashboard. The server answers every path under it with the dashboard page.
type SPARoutePrefix string

func (p SPARoutePrefix) String() string { return string(p) }

// SPARouteProjects prefixes the session viewer route:
// /projects/<project-hash>/<session-id>. The server routes it to the dashboard
// page, and `peasant open` builds the transcript address from it.
const SPARouteProjects SPARoutePrefix = "/projects/"

const (
	RouteHealth Route = "/api/v1/health"
	// RouteAttachment serves one content-addressed image. The path value is a
	// lowercase 64-hex digest. A malformed ref is 400. A digest with no row
	// or no file is 404.
	//
	// This path is not in the pinned Local API (schema v0.45.0). The handler is
	// mounted so a local reader can fetch a stored image, but the route is not
	// landable until a schema release adds GET /api/v1/attachments/{ref} and
	// this module re-pins that release.
	RouteAttachment         Route = "/api/v1/attachments/{ref}"
	RouteShutdown           Route = "/api/v1/shutdown"
	RouteWS                 Route = "/api/v1/ws"
	RouteConfigMock         Route = "/api/v1/config/mock"
	RouteConfigCapabilities Route = "/api/v1/config/capabilities"
	RouteSessions           Route = "/api/v1/sessions"
	// RouteSessionDetail is the flat additive single-session read: the durable
	// detail fields stay at the JSON root and authorized current-target
	// relationshipNavigation is added beside them. It is a read projection, not
	// a publication body, so it never carries navigation into published content.
	RouteSessionDetail Route = "/api/v1/sessions/{id}"
	// RouteSessionCommits reads the commits the recorded session's work
	// produced, from the stored session_commits projection. It is a local
	// display read: it carries no publication body and grants no access.
	RouteSessionCommits Route = "/api/v1/sessions/{id}/commits"
	// RouteSessionPullRequests reads the pull requests detected from the
	// session's stored tool calls. Detection runs on read, so an already-stored
	// session needs no backfill. It is display-only: it never widens who can
	// read a transcript and never posts to GitHub.
	RouteSessionPullRequests Route = "/api/v1/sessions/{id}/pull-requests"
	// RouteSessionSummaries resolves links: it returns summaries for an explicit
	// set of session identifiers named in ?ids=, applying neither origin scope
	// nor selection scope. A sibling RESOURCE rather than a path under
	// /api/v1/sessions, because /api/v1/sessions/{id} is already the single
	// session operation and a by-id collection nested there would be ambiguous
	// against it — the same reason annotation types sit beside annotations.
	RouteSessionSummaries  Route = "/api/v1/session-summaries"
	RouteAnnotations       Route = "/api/v1/annotations"
	RouteAnnotationsBatch  Route = "/api/v1/annotations/batch"
	RouteAnnotation        Route = "/api/v1/annotations/{id}"
	RouteAnnotationTypes   Route = "/api/v1/annotation-types"
	RouteSessionTranscript Route = "/api/v1/sessions/{id}/transcript"
	// RouteSessionTranscriptSegments is the transcript's only global index: one
	// bounded read of segment refs plus the cut's scalars, capped at
	// schema.MaxTranscriptDirectoryRefs rows and paged above it.
	RouteSessionTranscriptSegments Route = "/api/v1/sessions/{id}/transcript/segments"
	// RouteSessionTranscriptSegment reads one segment's whole turns, cut on a
	// complete entry boundary and at most one segment budget (or one oversized
	// turn alone).
	RouteSessionTranscriptSegment Route = "/api/v1/sessions/{id}/transcript/segments/{index}"
	// RouteSessionTranscriptWindow resolves an anchor turn to a contiguous
	// window extent and answers with a descriptor only; turn content stays in
	// the segment read.
	RouteSessionTranscriptWindow Route = "/api/v1/sessions/{id}/transcript/window"
	RouteLocalFeedback           Route = "/api/v1/local/feedback"
	RouteSyncSessions            Route = "/api/v1/sync/sessions"
	RouteSyncAuth                Route = "/api/v1/sync/auth"
	RouteSyncRedactions          Route = "/api/v1/sync/redactions"
	RouteSyncPush                Route = "/api/v1/sync/push"
	RouteSyncLogin               Route = "/api/v1/sync/login"
	RouteSyncLogout              Route = "/api/v1/sync/logout"
	// RoutePublications reads the publication state of named sessions for the
	// signed-in Village account, whatever the saved selection lists.
	RoutePublications Route = "/api/v1/publications"
	// RouteVillageCollectives lists the Village collectives the signed-in user
	// belongs to, read with this computer's stored credential.
	RouteVillageCollectives Route = "/api/v1/village/collectives"
	// RouteAutoPublishRule saves (PUT) or removes (DELETE) one auto-publish
	// rule of the settings page.
	RouteAutoPublishRule Route = "/api/v1/settings/auto-publish/{id}"
	// RouteAutoPublishInstall installs one rule's hooks in one recorded
	// repository the rule covers.
	RouteAutoPublishInstall Route = "/api/v1/settings/auto-publish/{id}/install"
	RouteSyncIngest         Route = "/api/v1/sync/ingest"
	RouteSyncIngestStatus   Route = "/api/v1/sync/ingest/status"
	// RouteSyncIngestSession re-indexes one recorded session (?session_id=)
	// and answers when it is done.
	RouteSyncIngestSession Route = "/api/v1/sync/ingest/session"

	// Map / Review surfaces. Path params use Go 1.22 ServeMux
	// {wildcard} syntax; commit/path/file/branch arrive as query params.
	RouteMapGraph        Route = "/api/v1/map/{projectHash}"
	RouteMapNode         Route = "/api/v1/map/{projectHash}/node"
	RouteMapTasks        Route = "/api/v1/map/{projectHash}/tasks"
	RouteProjectsSummary Route = "/api/v1/projects/summary"
	RouteProjectResolve  Route = "/api/v1/projects/resolve"
	RouteReview          Route = "/api/v1/review/{projectHash}"
	RouteReviewChange    Route = "/api/v1/review/{projectHash}/change"
	RouteReviewDiff      Route = "/api/v1/review/{projectHash}/diff"

	// RouteSearch is global full-text transcript search (Cmd-K). Query in ?q=,
	// optional ?limit=; no path param (search spans all projects).
	RouteSearch Route = "/api/v1/search"

	// RouteQuality reads one offset page of quality rows plus the library-wide
	// analytics summary at the page revision. Query: ?page= and ?maxItems=.
	// The full-library quality WebSocket topic is retired for this surface.
	RouteQuality Route = "/api/v1/quality"

	// RouteSettings reads every configuration key (GET) and changes one editable
	// key in config.yaml (PATCH).
	RouteSettings Route = "/api/v1/settings"

	// The kickstart routes are the local setup session. A session is one live
	// draft per scope; the page opens or joins it, answers it with PATCH, and
	// reads the forest and a row's preview from the routes under it. The commit
	// route saves the answers and starts the import.
	//
	// RouteKickstartStatus reads the first-run redirect hook.
	RouteKickstartStatus Route = "/api/v1/kickstart/status"
	// RouteKickstartSessions opens or joins the session for a scope (POST).
	RouteKickstartSessions Route = "/api/v1/kickstart/sessions"
	// RouteKickstartSession reads the reconnect snapshot (GET) and answers the
	// session (PATCH).
	RouteKickstartSession Route = "/api/v1/kickstart/sessions/{id}"
	// RouteKickstartTree reads the whole selection forest of a session.
	RouteKickstartTree Route = "/api/v1/kickstart/sessions/{id}/tree"
	// RouteKickstartPreview reads the bounded preview lines of one forest row.
	RouteKickstartPreview Route = "/api/v1/kickstart/sessions/{id}/tree/{nodeId}/preview"
	// RouteKickstartScan restarts the discovery scan of a session (POST).
	RouteKickstartScan Route = "/api/v1/kickstart/sessions/{id}/scan"
	// RouteKickstartCommit saves a session's answers and starts the import (POST).
	RouteKickstartCommit Route = "/api/v1/kickstart/sessions/{id}/commit"
)

// DevProxy is the default dev-mode proxy address for the Next.js dev server.
const DevProxy = "localhost:3000"

// Health check polling parameters for readiness probes.
const (
	HealthCheckAttempts = 50
	HealthCheckInterval = 100 * time.Millisecond
)
