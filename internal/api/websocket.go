package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/schema"
)

type subscribeMsg struct {
	conn    *Conn
	subs    []ChannelSubscription
	applied chan struct{}
}

type unsubscribeMsg struct {
	conn   *Conn
	topics []ChannelTopic
}

// Hub manages WebSocket connections, channel subscriptions, and broadcasts.
// A single hub goroutine owns the clients map; all mutations go through channels.
type Hub struct {
	provider      DataProvider
	clients       map[*Conn]bool
	registerCh    chan *Conn
	unregisterCh  chan *Conn
	subscribeCh   chan subscribeMsg
	unsubscribeCh chan unsubscribeMsg
	broadcastCh   chan broadcastMsg

	// kickstart answers a kickstart subscription with the live sessions. The
	// server attaches it before the hub runs; a hub with none sends no
	// kickstart snapshot.
	kickstartMu sync.RWMutex
	kickstart   kickstartSnapshotSource
	previews    *previewRegistry
	// kickstartWatched is whether a connection is subscribed to the kickstart
	// topic. Only the hub goroutine reads and writes it.
	kickstartWatched bool
}

// kickstartSnapshotSource yields one session event per live kickstart session.
// An empty sessionID names every live session; otherwise only that session.
type kickstartSnapshotSource interface {
	snapshotEvents(sessionID string) []schema.LocalKickstartEvent
}

// attachKickstart sets the source a kickstart subscription is answered from.
func (h *Hub) attachKickstart(source kickstartSnapshotSource) {
	h.kickstartMu.Lock()
	h.kickstart = source
	if sessions, ok := source.(*kickstartSessions); ok {
		h.previews = newPreviewRegistry(sessions)
		sessions.previews = h.previews
	}
	h.kickstartMu.Unlock()
}

// noteKickstartWatchers tells the setup sessions when the first page that shows
// one is connected, and when the last one is gone. The topic names no scope, so
// one open page keeps the sessions of both. Only the hub goroutine calls it.
func (h *Hub) noteKickstartWatchers() {
	watched := false
	for conn := range h.clients {
		if conn.IsSubscribed(TopicKickstart) {
			watched = true
			break
		}
	}
	if watched == h.kickstartWatched {
		return
	}
	h.kickstartWatched = watched
	if sessions, ok := h.kickstartSource().(*kickstartSessions); ok {
		sessions.setWatched(watched)
	}
}

func (h *Hub) kickstartSource() kickstartSnapshotSource {
	h.kickstartMu.RLock()
	defer h.kickstartMu.RUnlock()
	return h.kickstart
}

type broadcastMsg struct {
	topic   ChannelTopic
	message ServerMessage
}

// NewHub creates a Hub backed by the given data provider.
func NewHub(provider DataProvider) *Hub {
	return &Hub{
		provider:      provider,
		clients:       make(map[*Conn]bool),
		registerCh:    make(chan *Conn, 16),
		unregisterCh:  make(chan *Conn, 16),
		subscribeCh:   make(chan subscribeMsg, 16),
		unsubscribeCh: make(chan unsubscribeMsg, 16),
		broadcastCh:   make(chan broadcastMsg, 16),
	}
}

// Run starts the hub event loop. Blocks until ctx is cancelled.
// The hub goroutine is the sole owner of the clients map — no mutex needed.
func (h *Hub) Run(ctx context.Context) {
	ticker := time.NewTicker(defaults.ServerBroadcastTick)
	defer ticker.Stop()
	defer func() {
		// Drain any pending unregister messages after shutdown
		for {
			select {
			case <-h.unregisterCh:
			default:
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			for c := range h.clients {
				c.close()
				delete(h.clients, c)
			}
			return

		case conn := <-h.registerCh:
			h.clients[conn] = true

		case conn := <-h.unregisterCh:
			if _, ok := h.clients[conn]; ok {
				conn.close()
				delete(h.clients, conn)
			}
			h.noteKickstartWatchers()

		case msg := <-h.subscribeCh:
			validSubs := make([]ChannelSubscription, 0, len(msg.subs))
			for _, sub := range msg.subs {
				if ValidateSubscription(sub) {
					validSubs = append(validSubs, sub)
				} else {
					msg.conn.Send(topicError(sub, "invalid subscription", fmt.Errorf("topic %q is unknown or is missing its required identity fields", sub.Topic)))
				}
			}
			topics := make([]ChannelTopic, 0, len(validSubs))
			for _, sub := range validSubs {
				topics = append(topics, sub.Topic)
			}
			slog.Info("ws: subscribe", "topics", topics, "count", len(topics))
			msg.conn.Subscribe(topics)
			h.noteKickstartWatchers()
			if msg.applied != nil {
				close(msg.applied)
			}
			// Snapshot-on-subscribe: push current data for each subscription.
			// Off the hub loop: a cold snapshot build (the quality payload
			// reads the whole store) must never block the tick or every
			// OTHER client's snapshot behind one goroutine. Providers are
			// read-only and Conn.Send/IsSubscribed are concurrency-safe.
			go h.sendSnapshots(ctx, msg.conn, validSubs)

		case msg := <-h.unsubscribeCh:
			msg.conn.Unsubscribe(msg.topics)
			h.noteKickstartWatchers()

		case msg := <-h.broadcastCh:
			for c := range h.clients {
				if c.IsSubscribed(msg.topic) {
					c.Send(msg.message)
				}
			}

		case <-ticker.C:
			h.broadcastAll(ctx)
		}
	}
}

// broadcastAll pushes current data for lightweight channels to subscribed clients.
// Expensive channels (quality, annotations, session_detail) are event-driven only —
// they send a snapshot on subscribe and update via targeted broadcast on mutation.
func (h *Hub) broadcastAll(ctx context.Context) {
	start := time.Now()
	topics := []ChannelTopic{TopicDashboard, TopicSessions, TopicTrends}
	msgs := make(map[ChannelTopic]ServerMessage)
	errorsByTopic := make(map[ChannelTopic]ServerMessage)

	// Only build payloads someone is subscribed to. The sessions payload
	// alone costs over a second on a large store — paying that every tick
	// for zero subscribers starved the hub loop (and the SQLite reader)
	// while a viewer sat on an entirely different channel.
	wanted := make(map[ChannelTopic]bool, len(topics))
	for c := range h.clients {
		for _, topic := range topics {
			if !wanted[topic] && c.IsSubscribed(topic) {
				wanted[topic] = true
			}
		}
	}

	for _, topic := range topics {
		if !wanted[topic] {
			continue
		}
		switch topic {
		case TopicDashboard:
			if payload, err := h.provider.DashboardMetrics(ctx); err == nil {
				msgs[topic] = ServerMessage{Type: MsgDashboard, Data: payload}
			} else {
				errorsByTopic[topic] = topicError(ChannelSubscription{Topic: topic}, "failed to refresh dashboard data", err)
			}
		case TopicSessions:
			if summaries, err := h.sessionSummaries(ctx); err == nil {
				msgs[topic] = ServerMessage{Type: MsgSessions, Data: &SessionsPayload{Sessions: summaries}}
			} else {
				errorsByTopic[topic] = topicError(ChannelSubscription{Topic: topic}, "failed to refresh selected sessions", err)
			}
		case TopicTrends:
			if payload, err := h.provider.TrendsData(ctx); err == nil {
				msgs[topic] = ServerMessage{Type: MsgTrends, Data: payload}
			} else {
				errorsByTopic[topic] = topicError(ChannelSubscription{Topic: topic}, "failed to refresh trends data", err)
			}
		}
	}

	for c := range h.clients {
		for topic, msg := range msgs {
			if c.IsSubscribed(topic) {
				c.Send(msg)
			}
		}
		for topic, msg := range errorsByTopic {
			if c.IsSubscribed(topic) {
				c.Send(msg)
			}
		}
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		slog.Warn("ws: broadcastAll slow", "elapsed", elapsed, "clients", len(h.clients))
	}
}

// Broadcast sends a message to all connections subscribed to the topic.
//
// For TopicAnnotations: Conn.channels stores only ChannelTopic (not the full
// ChannelSubscription with Axis+ID), so broadcasts reach ALL annotation
// subscribers regardless of which session they subscribed to. The payload
// includes Axis and ID so clients MUST filter by payload.ID matching their
// subscribed session. This is acceptable for MVP traffic volumes.
// TODO(annotation/broadcast-filter): store full ChannelSubscription in Conn.channels for server-side filtering.
func (h *Hub) Broadcast(topic ChannelTopic, msg ServerMessage) {
	h.broadcastCh <- broadcastMsg{topic: topic, message: msg}
}

// broadcastContext is Broadcast that gives up when ctx is done, so a task that
// outlives the hub loop at shutdown never blocks on a channel nobody drains.
// It reports whether the hub accepted the message.
func (h *Hub) broadcastContext(ctx context.Context, topic ChannelTopic, msg ServerMessage) bool {
	select {
	case h.broadcastCh <- broadcastMsg{topic: topic, message: msg}:
		return true
	case <-ctx.Done():
		return false
	}
}

// RefreshQuality fetches current quality data and broadcasts to subscribers.
// Called after annotation mutations that affect quality metrics.
func (h *Hub) RefreshQuality(ctx context.Context) {
	sessions, err := h.provider.QualitySessions(ctx, QualityFilter{})
	if err != nil {
		slog.Warn("ws: RefreshQuality failed", "error", err)
		return
	}
	h.Broadcast(TopicQuality, ServerMessage{
		Type: MsgQuality,
		Data: &QualityPayload{Sessions: sessions},
	})
}

// HandleUpgrade upgrades an HTTP request to a WebSocket connection. It accepts
// only a handshake that came from this local server: a loopback Host and, when
// the handshake carries one, the server's own Origin. websocket.Accept then
// applies its default same-host Origin check as well.
func (h *Hub) HandleUpgrade(w http.ResponseWriter, r *http.Request) {
	if refusal, refused := refuseNonLocalRequest(r); refused {
		writeLocalRequestRefusal(w, r, refusal, "internal/api.Hub.HandleUpgrade", "No WebSocket connection was opened.")
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		slog.Warn("ws: upgrade failed", "error", err)
		return
	}

	conn := newConn(ws, h)
	h.registerCh <- conn
	slog.Info("ws: client connected", "remote", r.RemoteAddr)

	// Send connected message
	conn.Send(ServerMessage{
		Type:    MsgConnected,
		Version: defaults.Version.String(),
	})

	ctx := r.Context()
	go conn.WritePump(ctx)
	conn.ReadPump(ctx) // blocks until disconnect
	slog.Info("ws: client disconnected", "remote", r.RemoteAddr)
}

// sessionDetailOpeningFrame is the wire body for the WebSocket session_detail
// snapshot: session-level metadata, turns: [], diagnostics.partial, and
// childSessionCount, with earlierHistory, retainedUnknown, and childSessions
// omitted so opening any session stays a few KiB.
type sessionDetailOpeningFrame struct {
	schema.SessionDetailReadPayload
	ChildSessionCount *int `json:"childSessionCount,omitempty"`
}

// sessionDetailFrameFromHeader builds the metadata-only opening session_detail
// WebSocket frame from ReadSessionDetailHeader without hydrating content blobs.
// Turn content, earlier-history turns, retained-unknown records, and child
// session lists are omitted; the dashboard reads turns and earlier history via
// v=2 positioned endpoints, child sessions via /children, and lossless full
// evidence via GET /api/v1/sessions/{id}.
func sessionDetailFrameFromHeader(sub ChannelSubscription, header *schema.SessionDetailHeaderPayload, sessionNative []schema.NativeMetadataRecord) ServerMessage {
	if header == nil {
		return ServerMessage{Type: MsgSessionDetail}
	}
	h := header.SessionDetailHeader
	served := &sessionDetailOpeningFrame{
		SessionDetailReadPayload: schema.SessionDetailReadPayload{
			SessionDetailPayload: schema.SessionDetailPayload{
				SchemaVersion:         h.SchemaVersion,
				ID:                    h.ID,
				Harness:               h.Harness,
				StartTime:             h.StartTime,
				EndTime:               h.EndTime,
				DurationMins:          h.DurationMins,
				TotalTokens:           h.TotalTokens,
				TokensIn:              h.TokensIn,
				TokensOut:             h.TokensOut,
				TurnCount:             h.TurnCount,
				InputSubmissionCount:  h.InputSubmissionCount,
				ConversationTurnCount: h.ConversationTurnCount,
				ToolCallCount:         h.ToolCallCount,
				Turns:                 []schema.TurnDetail{},
				Source:                h.Source,
				Status:                h.Status,
				Project:               h.Project,
				Model:                 h.Model,
				ThinkingLevel:         h.ThinkingLevel,
				ThinkingLevelRaw:      h.ThinkingLevelRaw,
				ThinkingLevelHistory:  h.ThinkingLevelHistory,
				WorkingDirectory:      h.WorkingDirectory,
				GitBranch:             h.GitBranch,
				GitRemote:             h.GitRemote,
				ParentSessionID:       h.ParentSessionID,
				RootSessionID:         h.RootSessionID,
				Purpose:               h.Purpose,
				Relationships:         h.Relationships,
				Outcome:               h.Outcome,
				SessionOrigin:         h.SessionOrigin,
				Scorecard:             h.Scorecard,
				NativeMetadata:        sessionLevelNativeMetadata(sessionNative),
				Diagnostics:           h.Diagnostics,
			},
			Title:                  header.Title,
			Medians:                header.Medians,
			Revision:               header.Revision,
			RelationshipNavigation: header.RelationshipNavigation,
			Teammate:               header.Teammate,
		},
		ChildSessionCount: header.ChildSessionCount,
	}
	if err := header.Validate(); err != nil {
		slog.Error("session detail header projection is invalid; serving metadata with empty turns", "session_id", sub.ID, "err", err)
	}
	return ServerMessage{Type: MsgSessionDetail, Data: served}
}

// sessionDetailFrame builds the metadata-only opening session_detail WebSocket
// frame from a full SessionDetailReadPayload (used by non-store providers and
// unit tests). Turns are emptied, earlierHistory, retainedUnknown, and
// childSessions are omitted, session-level nativeMetadata is kept, and
// diagnostics.partial is set when retainedUnknown was present. The input read
// is never mutated.
func sessionDetailFrame(sub ChannelSubscription, detail *schema.SessionDetailReadPayload) ServerMessage {
	if detail == nil {
		return ServerMessage{Type: MsgSessionDetail}
	}
	var childCount *int
	if len(detail.ChildSessions) > 0 {
		count := len(detail.ChildSessions)
		childCount = &count
	}
	return sessionDetailFrameFromHeader(sub, metadataOnlyHeaderFromRead(detail, childCount), detail.NativeMetadata)
}

// warnIfOversizedSessionDetailFrame measures the encoded session_detail frame
// and logs one structured warning if it still exceeds defaults.WebSocketFrameCapBytes.
// Only top-level data member byte lengths and aggregate counts are logged;
// never values, text, ids, or paths.
func warnIfOversizedSessionDetailFrame(msg ServerMessage) {
	encoded, err := json.Marshal(msg)
	if err != nil || len(encoded) <= defaults.WebSocketFrameCapBytes {
		return
	}
	memberBytes := map[string]int{}
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(encoded, &envelope); err == nil {
		for k, v := range envelope.Data {
			memberBytes[k] = len(v)
		}
	}
	counts := map[string]int{}
	switch detail := msg.Data.(type) {
	case *sessionDetailOpeningFrame:
		if detail != nil {
			counts["turns"] = len(detail.Turns)
			counts["earlierHistory"] = len(detail.EarlierHistory)
			counts["childSessions"] = len(detail.ChildSessions)
			counts["relationships"] = len(detail.Relationships)
			counts["nativeMetadata"] = len(detail.NativeMetadata)
			counts["retainedUnknown"] = len(detail.RetainedUnknown)
			if detail.ChildSessionCount != nil {
				counts["childSessionCount"] = *detail.ChildSessionCount
			}
		}
	case *schema.SessionDetailReadPayload:
		if detail != nil {
			counts["turns"] = len(detail.Turns)
			counts["earlierHistory"] = len(detail.EarlierHistory)
			counts["childSessions"] = len(detail.ChildSessions)
			counts["relationships"] = len(detail.Relationships)
			counts["nativeMetadata"] = len(detail.NativeMetadata)
			counts["retainedUnknown"] = len(detail.RetainedUnknown)
		}
	}
	slog.Warn("ws: session_detail frame exceeds browser limit",
		"frame_bytes", len(encoded),
		"limit_bytes", defaults.WebSocketFrameCapBytes,
		"data_member_bytes", memberBytes,
		"counts", counts,
	)
}

// sessionLevelNativeMetadata keeps records that do not name a turn. An empty
// result is nil so the frame omits the field instead of sending an empty array
// the decoder would still have to explain.
func sessionLevelNativeMetadata(records []schema.NativeMetadataRecord) []schema.NativeMetadataRecord {
	if len(records) == 0 {
		return nil
	}
	kept := make([]schema.NativeMetadataRecord, 0, len(records))
	for _, record := range records {
		if record.Attachment != nil {
			continue
		}
		kept = append(kept, record)
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

// sendSnapshots pushes current data for each subscription.
// Each ChannelSubscription carries the topic and any topic-specific fields (ID, Axis).
func (h *Hub) sendSnapshots(ctx context.Context, conn *Conn, subs []ChannelSubscription) {
	start := time.Now()
	for _, sub := range subs {
		var msg ServerMessage
		var err error
		subStart := time.Now()

		switch sub.Topic {
		case TopicDashboard:
			var payload *DashboardPayload
			payload, err = h.provider.DashboardMetrics(ctx)
			if err == nil {
				msg = ServerMessage{Type: MsgDashboard, Data: payload}
			}
		case TopicSessions:
			var sessions []SessionSummary
			sessions, err = h.sessionSummaries(ctx)
			if err == nil {
				msg = ServerMessage{Type: MsgSessions, Data: &SessionsPayload{Sessions: sessions}}
			}
		case TopicTrends:
			var payload *TrendsPayload
			payload, err = h.provider.TrendsData(ctx)
			if err == nil {
				msg = ServerMessage{Type: MsgTrends, Data: payload}
			}
		case TopicQuality:
			var sessions []QualitySession
			sessions, err = h.provider.QualitySessions(ctx, QualityFilter{})
			if err == nil {
				msg = ServerMessage{Type: MsgQuality, Data: &QualityPayload{Sessions: sessions}}
			}
		case TopicSessionDetail:
			header, sessionNative, headerErr := SessionDetailHeaderForProvider(ctx, h.provider, sub.ID)
			if headerErr != nil {
				conn.Send(topicError(sub, "failed to load session detail", headerErr))
				continue
			}
			// The opening session_detail frame is metadata only: turns: [],
			// session-level native metadata, diagnostics.partial, and
			// childSessionCount, with earlierHistory, retainedUnknown, and
			// childSessions omitted. Turns and earlier history load via v=2
			// positioned endpoints, child sessions via /children, and lossless
			// full evidence via GET /api/v1/sessions/{id}.
			msg = sessionDetailFrameFromHeader(sub, header, sessionNative)
			warnIfOversizedSessionDetailFrame(msg)
		case TopicKickstart:
			// One session snapshot per live session id, never a map of sessions.
			if source := h.kickstartSource(); source != nil {
				for _, event := range source.snapshotEvents(sub.ID) {
					conn.Send(ServerMessage{Type: MsgKickstart, Data: &event})
				}
			}
			continue
		case TopicProjectFamiliarity:
			projectHash, hashErr := schema.NewProjectHash(sub.ID)
			if hashErr != nil {
				conn.Send(topicError(sub, "failed to load project familiarity because the subscription project identity is malformed; subscribe with the 64-character lowercase hexadecimal project hash", hashErr))
				continue
			}
			payload, famErr := h.provider.ProjectFamiliarity(ctx, projectHash)
			if famErr != nil {
				conn.Send(topicError(sub, "failed to load project familiarity", famErr))
				continue
			}
			msg = ServerMessage{Type: MsgProjectFamiliarity, Data: payload}

		case TopicAnnotations:
			switch sub.Axis {
			case AxisSession:
				anns, annErr := h.provider.AnnotationsForSession(ctx, sub.ID)
				if annErr != nil {
					conn.Send(topicError(sub, "failed to load annotations", annErr))
					continue
				}
				msg = ServerMessage{
					Type: MsgAnnotations,
					Data: &AnnotationsPayload{
						Axis:        sub.Axis,
						ID:          sub.ID,
						Annotations: anns,
					},
				}
			case AxisType:
				provider, ok := h.provider.(UserAnnotationProvider)
				if !ok {
					conn.Send(topicError(sub, "failed to load annotations", fmt.Errorf("provider %T lists annotations of one session only", h.provider)))
					continue
				}
				anns, annErr := provider.UserAnnotationsByType(ctx, sub.ID)
				if annErr != nil {
					conn.Send(topicError(sub, "failed to load annotations", annErr))
					continue
				}
				msg = ServerMessage{
					Type: MsgAnnotations,
					Data: &AnnotationsPayload{
						Axis:        sub.Axis,
						ID:          sub.ID,
						Annotations: anns,
					},
				}
			default:
				conn.Send(topicError(sub, "failed to load annotations", fmt.Errorf("unsupported annotation axis %q", sub.Axis)))
				continue
			}
		}

		if err != nil {
			slog.Warn("ws: snapshot failed", "topic", sub.Topic, "elapsed", time.Since(subStart), "error", err)
			conn.Send(topicError(sub, "failed to load "+string(sub.Topic), err))
			continue
		}
		slog.Debug("ws: snapshot sent", "topic", sub.Topic, "elapsed", time.Since(subStart))
		conn.Send(msg)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		slog.Warn("ws: sendSnapshots slow", "elapsed", elapsed, "subs", len(subs))
	}
}

func topicError(sub ChannelSubscription, operation string, err error) ServerMessage {
	// A browsing topic no longer depends on the saved selection, so a failure
	// here is never reported as a selection-repair problem. The error text names
	// the actionable cause.
	message := operation + ": " + err.Error() + "; the previous data for only this topic was cleared to avoid showing stale results; retry after resolving the reported cause"
	return ServerMessage{
		Type:    MsgError,
		Topic:   sub.Topic,
		ID:      sub.ID,
		Axis:    sub.Axis,
		Message: message,
	}
}

// sessionSummaries converts full sessions to summary form.
func (h *Hub) sessionSummaries(ctx context.Context) ([]SessionSummary, error) {
	return h.provider.SessionSummaries(ctx)
}
