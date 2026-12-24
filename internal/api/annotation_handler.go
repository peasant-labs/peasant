package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/schema"
)

// annotationHandler handles HTTP requests for the annotation REST API.
// annotationStore is used for reading/writing annotations and types.
// typeReader is used for type lookup and value validation.
// hub is optional: when non-nil, annotation creates broadcast updates
// to WebSocket subscribers on the annotations channel.
type annotationHandler struct {
	annotationStore *store.Store
	typeReader      schema.AnnotationTypeReader
	hub             *Hub
	// spawn runs a broadcast task on a Server-tracked goroutine so shutdown
	// drains it before the store closes. The server wires it in Listen.
	spawn func(fn func(context.Context))
	// configHome overrides the XDG config root the saved Village credential is
	// read from. An empty value disables automatic annotation claiming.
	configHome string
}

// async runs fn through the server-tracked spawner. A handler constructed
// without one (not a path the server produces) degrades to running inline,
// which is always safe: the store is still open for the request's duration.
func (h *annotationHandler) async(fn func(context.Context)) {
	if h.spawn != nil {
		h.spawn(fn)
		return
	}
	fn(context.Background())
}

// createAnnotationRequest is the JSON body for POST /api/v1/annotations.
// Canonical definition is in the github.com/peasant-labs/schema module; this
// alias prevents drift.
type createAnnotationRequest = schema.CreateAnnotationRequest

// createAnnotationResponse is the JSON body returned on 201.
// Canonical definition is in the github.com/peasant-labs/schema module; this
// alias prevents drift.
type createAnnotationResponse = schema.CreateAnnotationResponse

// batchCreateAnnotationsRequest is the JSON body for POST /api/v1/annotations/batch.
type batchCreateAnnotationsRequest = schema.BatchCreateAnnotationsRequest

// batchCreateAnnotationsResponse is the JSON body returned on 201 for batch endpoint.
type batchCreateAnnotationsResponse = schema.BatchCreateAnnotationsResponse

// batchCreateAnnotationsErrorResponse is the JSON body returned on 400 for batch endpoint.
type batchCreateAnnotationsErrorResponse = schema.BatchCreateAnnotationsErrorResponse

// handleGetAnnotations handles GET /api/v1/annotations?session_id=X.
// Returns all non-superseded annotations for the given session as
// []schema.LocalAnnotationRow (the shared summary plus owner and author
// projections, always emitted here), or 400 if session_id is missing, 503 if
// the store is unavailable, and 500 on other errors. The WebSocket
// annotations channel keeps the schema summary shape unchanged.
func (h *annotationHandler) handleGetAnnotations(w http.ResponseWriter, r *http.Request) {
	if h.annotationStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "annotation store not available")
		return
	}

	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "missing required query param: session_id")
		return
	}

	rows, err := sessionAnnotationRows(r.Context(), h.annotationStore, sessionID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to fetch annotations")
		return
	}

	summaries, err := annotationLocalRows(r.Context(), h.annotationStore, rows)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to fetch annotations")
		return
	}

	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	if err := json.NewEncoder(w).Encode(summaries); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to marshal annotations")
	}
}

// sessionAnnotationRows returns every non-superseded annotation of one session:
// on the session, on its entries (per-turn labels), and on its commits.
func sessionAnnotationRows(ctx context.Context, s *store.Store, sessionID string) ([]store.AnnotationRow, error) {
	rows, err := s.GetAnnotationsForSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("annotations for session: %w", err)
	}
	entryRows, err := s.GetEntryAnnotationsForSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("entry annotations for session: %w", err)
	}
	associationRows, err := s.GetAssociationAnnotationsForSession(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("association annotations for session: %w", err)
	}
	return append(append(rows, entryRows...), associationRows...), nil
}

// handleGetAnnotationTypes handles GET /api/v1/annotation-types.
// Accepts optional query params: status, origin.
// Returns []schema.AnnotationTypeSummary with family and class resolved via JOIN.
func (h *annotationHandler) handleGetAnnotationTypes(w http.ResponseWriter, r *http.Request) {
	if h.annotationStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "annotation store not available")
		return
	}

	statusFilter := r.URL.Query().Get("status")
	originFilter := r.URL.Query().Get("origin")

	rows, err := h.annotationStore.ListAnnotationTypesWithFamily(r.Context(), statusFilter, originFilter)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to fetch annotation types")
		return
	}

	summaries := make([]schema.AnnotationTypeSummary, 0, len(rows))
	for _, row := range rows {
		var permissibleValues []string
		if row.ValueConstraint != "" && row.ValueDomainKind == schema.DomainEnumerated {
			if err := json.Unmarshal([]byte(row.ValueConstraint), &permissibleValues); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to parse annotation type value constraint")
				return
			}
		}
		vd := schema.ValueDomain{
			Kind:              row.ValueDomainKind,
			Datatype:          row.Datatype,
			PermissibleValues: permissibleValues,
		}
		// For described domains keep the constraint spec; for enumerated it is not needed.
		if row.ValueDomainKind == schema.DomainDescribed {
			vd.ConstraintSpec = row.ValueConstraint
		}

		var prioOverride *int
		if row.PriorityOverride != nil {
			v := int(*row.PriorityOverride)
			prioOverride = &v
		}

		summaries = append(summaries, schema.AnnotationTypeSummary{
			TypeID:             row.TypeID,
			Version:            row.Version,
			DisplayName:        row.DisplayName,
			Description:        row.Description,
			Family:             row.Family,
			Class:              row.Class,
			ValueDomain:        vd,
			LowerIsBetter:      row.LowerIsBetter,
			Status:             row.Status,
			Origin:             row.Origin,
			PriorityOverride:   prioOverride,
			AllowedTargetKinds: row.AllowedTargetKinds,
		})
	}

	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	if err := json.NewEncoder(w).Encode(summaries); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to marshal annotation types")
	}
}

// handleCreateAnnotation handles POST /api/v1/annotations.
// Decodes the request body, validates the annotation value, resolves the
// annotator (by name, defaulting to "api"), and calls CreateAnnotation.
// Returns 201 with {"id": <new annotation DB id>} on success.
func (h *annotationHandler) handleCreateAnnotation(w http.ResponseWriter, r *http.Request) {
	if h.annotationStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "annotation store not available")
		return
	}

	var req createAnnotationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.SessionID == "" {
		writeJSONError(w, http.StatusBadRequest, "missing required field: sessionId")
		return
	}
	if req.TypeID == "" {
		writeJSONError(w, http.StatusBadRequest, "missing required field: typeId")
		return
	}
	if req.Value == "" {
		writeJSONError(w, http.StatusBadRequest, "missing required field: value")
		return
	}

	ctx := r.Context()

	// Validate value against the annotation type.
	if err := h.typeReader.ValidateValue(ctx, req.TypeID, req.Value); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid annotation value: "+err.Error())
		return
	}

	// Resolve annotation type UUID.
	annotationTypeID, err := h.annotationStore.GetAnnotationTypeID(ctx, req.TypeID)
	if err != nil || annotationTypeID == "" {
		writeJSONError(w, http.StatusBadRequest, "annotation type not found")
		return
	}

	// Resolve annotator by name. Default to "api" annotator if not specified.
	annotatorName := req.AnnotatorName
	if annotatorName == "" {
		annotatorName = "api"
	}
	annotatorID, err := h.annotationStore.GetAnnotatorIDByName(ctx, annotatorName)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to resolve annotator")
		return
	}
	if annotatorID == "" {
		writeJSONError(w, http.StatusBadRequest, "annotator not found: "+annotatorName)
		return
	}

	sid := req.SessionID
	params := store.CreateAnnotationParams{
		SessionID:        &sid,
		AnnotatorID:      annotatorID,
		AnnotationTypeID: annotationTypeID,
		Value:            req.Value,
		IsPrimary:        req.IsPrimary,
		Confidence:       req.Confidence,
		Reason:           req.Reason,
	}

	newID, err := h.annotationStore.CreateAnnotation(ctx, params)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create annotation")
		return
	}
	h.claimNewAnnotation(ctx, newID)

	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(createAnnotationResponse{ID: newID}); err != nil {
		// Response header already sent; log but cannot change status.
		_ = err
	}

	// Broadcast annotation update to WebSocket subscribers on a tracked
	// goroutine: shutdown drains it before the store can be closed.
	if h.hub != nil {
		sessionID := req.SessionID
		h.async(func(ctx context.Context) {
			rows, err := h.annotationStore.GetAnnotationsForSession(ctx, sessionID)
			if err != nil {
				return
			}
			h.hub.Broadcast(TopicAnnotations, ServerMessage{
				Type: MsgAnnotations,
				Data: &AnnotationsPayload{
					Axis:        AxisSession,
					ID:          sessionID,
					Annotations: annotationRowsToSummaries(rows),
				},
			})
		})
	}
}

// handleBatchCreateAnnotations handles POST /api/v1/annotations/batch.
// All annotations are committed as an all-or-nothing SQLite transaction via
// store.BatchCreateAnnotations. On validation failure, returns 400 with the
// zero-based index of the first failing annotation and no DB writes are committed.
// On success, returns 201 with all created annotation UUIDs in request order.
func (h *annotationHandler) handleBatchCreateAnnotations(w http.ResponseWriter, r *http.Request) {
	if h.annotationStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "annotation store not available")
		return
	}

	var req batchCreateAnnotationsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if len(req.Annotations) == 0 {
		writeJSONError(w, http.StatusBadRequest, "annotations array must not be empty")
		return
	}

	ctx := r.Context()

	// Validate + resolve all annotations before any DB writes.
	params := make([]store.CreateAnnotationParams, len(req.Annotations))
	for i, ann := range req.Annotations {
		if ann.TypeID == "" {
			errResp, _ := json.Marshal(batchCreateAnnotationsErrorResponse{
				Error:        fmt.Sprintf("annotation[%d]: missing required field: typeId", i),
				FailingIndex: i,
			})
			w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
			w.WriteHeader(http.StatusBadRequest)
			w.Write(errResp) //nolint:errcheck
			return
		}
		if ann.Value == "" {
			errResp, _ := json.Marshal(batchCreateAnnotationsErrorResponse{
				Error:        fmt.Sprintf("annotation[%d]: missing required field: value", i),
				FailingIndex: i,
			})
			w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
			w.WriteHeader(http.StatusBadRequest)
			w.Write(errResp) //nolint:errcheck
			return
		}
		// Session ID required unless it's a pure meta-annotation.
		if ann.SessionID == "" && ann.TargetAnnotationID == nil {
			errResp, _ := json.Marshal(batchCreateAnnotationsErrorResponse{
				Error:        fmt.Sprintf("annotation[%d]: sessionId required when targetAnnotationId is absent", i),
				FailingIndex: i,
			})
			w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
			w.WriteHeader(http.StatusBadRequest)
			w.Write(errResp) //nolint:errcheck
			return
		}

		// Validate value against the annotation type.
		if err := h.typeReader.ValidateValue(ctx, ann.TypeID, ann.Value); err != nil {
			errResp, _ := json.Marshal(batchCreateAnnotationsErrorResponse{
				Error:        fmt.Sprintf("annotation[%d]: invalid value for %s: %s", i, ann.TypeID, err.Error()),
				FailingIndex: i,
			})
			w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
			w.WriteHeader(http.StatusBadRequest)
			w.Write(errResp) //nolint:errcheck
			return
		}

		// Resolve annotation type UUID.
		annotationTypeID, err := h.annotationStore.GetAnnotationTypeID(ctx, ann.TypeID)
		if err != nil || annotationTypeID == "" {
			errResp, _ := json.Marshal(batchCreateAnnotationsErrorResponse{
				Error:        fmt.Sprintf("annotation[%d]: annotation type not found: %s", i, ann.TypeID),
				FailingIndex: i,
			})
			w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
			w.WriteHeader(http.StatusBadRequest)
			w.Write(errResp) //nolint:errcheck
			return
		}

		// Resolve annotator by name; default to "api".
		annotatorName := ann.AnnotatorName
		if annotatorName == "" {
			annotatorName = "api"
		}
		annotatorID, err := h.annotationStore.GetAnnotatorIDByName(ctx, annotatorName)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to resolve annotator")
			return
		}
		if annotatorID == "" {
			errResp, _ := json.Marshal(batchCreateAnnotationsErrorResponse{
				Error:        fmt.Sprintf("annotation[%d]: annotator not found: %s", i, annotatorName),
				FailingIndex: i,
			})
			w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
			w.WriteHeader(http.StatusBadRequest)
			w.Write(errResp) //nolint:errcheck
			return
		}

		// Build store params — target arm selection.
		p := store.CreateAnnotationParams{
			AnnotatorID:      annotatorID,
			AnnotationTypeID: annotationTypeID,
			Value:            ann.Value,
			IsPrimary:        ann.IsPrimary,
			Confidence:       ann.Confidence,
			Reason:           ann.Reason,
		}
		switch {
		case ann.TargetAnnotationID != nil:
			p.AnnotationID = ann.TargetAnnotationID
		case ann.TargetEntryIndex != nil:
			endIdx := 0
			if ann.TargetEntryEndIndex != nil {
				endIdx = *ann.TargetEntryEndIndex
			}
			p.EntryTarget = &store.EntryTarget{
				SessionID:  ann.SessionID,
				EntryIndex: *ann.TargetEntryIndex,
				EndIndex:   endIdx,
			}
		default:
			sid := ann.SessionID
			p.SessionID = &sid
		}
		params[i] = p
	}

	// All validation passed — commit the batch atomically.
	ids, err := h.annotationStore.BatchCreateAnnotations(ctx, params)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create annotations")
		return
	}

	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(batchCreateAnnotationsResponse{IDs: ids}); err != nil {
		_ = err
	}

	// Broadcast updates for any session-level targets.
	if h.hub != nil {
		// Collect unique session IDs affected by this batch.
		seen := make(map[string]bool)
		for _, ann := range req.Annotations {
			if ann.SessionID != "" && !seen[ann.SessionID] {
				seen[ann.SessionID] = true
				sessionID := ann.SessionID
				h.async(func(ctx context.Context) {
					rows, err := h.annotationStore.GetAnnotationsForSession(ctx, sessionID)
					if err != nil {
						return
					}
					h.hub.Broadcast(TopicAnnotations, ServerMessage{
						Type: MsgAnnotations,
						Data: &AnnotationsPayload{
							Axis:        AxisSession,
							ID:          sessionID,
							Annotations: annotationRowsToSummaries(rows),
						},
					})
				})
			}
		}
		// Annotations affect quality metrics (e.g. effectiveAnnotations) —
		// trigger an async quality refresh for subscribers, tracked like the
		// broadcasts above so shutdown drains it too.
		h.async(h.hub.RefreshQuality)
	}
}

// handleDeleteAnnotation handles DELETE /api/v1/annotations/{id}. It removes one
// annotation of a type the user writes, with every annotation that targets it.
// Labels the server derives answer 409: a re-index would only write them again.
func (h *annotationHandler) handleDeleteAnnotation(w http.ResponseWriter, r *http.Request) {
	if h.annotationStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "annotation store not available")
		return
	}
	id := r.PathValue("id")
	sessionID, err := h.annotationStore.DeleteUserAnnotation(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrAnnotationNotFound):
		writeJSONError(w, http.StatusNotFound, "no annotation has this id; it may already be deleted")
		return
	case errors.Is(err, store.ErrAnnotationNotUserType):
		writeJSONError(w, http.StatusConflict, "peasant derived this label, so it cannot be deleted; nothing was changed")
		return
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, "failed to delete the annotation; nothing was changed")
		return
	}
	w.WriteHeader(http.StatusNoContent)

	if h.hub == nil {
		return
	}
	if sessionID != "" {
		h.async(func(ctx context.Context) {
			rows, err := sessionAnnotationRows(ctx, h.annotationStore, sessionID)
			if err != nil {
				return
			}
			h.hub.Broadcast(TopicAnnotations, ServerMessage{
				Type: MsgAnnotations,
				Data: &AnnotationsPayload{Axis: AxisSession, ID: sessionID, Annotations: annotationRowsToSummaries(rows)},
			})
		})
	}
	h.async(h.hub.RefreshQuality)
}

// claimNewAnnotation points a just-created web annotation at the signed-in
// account's latest claim entry. It is best-effort: a signed-out server keeps
// creating annotations, and a claim failure never fails the request.
func (h *annotationHandler) claimNewAnnotation(ctx context.Context, annotationID string) {
	if h.annotationStore == nil || h.configHome == "" || annotationID == "" {
		return
	}
	snapshot, err := auth.CaptureCredentials(ctx, h.configHome)
	if err != nil {
		return
	}
	_, _ = h.annotationStore.ClaimAnnotationIDs(ctx, snapshot, []string{annotationID}, store.ClaimSourceAutomatic, time.Now().UnixMilli())
}
