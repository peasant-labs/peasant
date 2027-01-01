package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/peasant-labs/peasant/internal/config"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/privacyreview"
	"github.com/peasant-labs/peasant/internal/push"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/peasant-labs/redact"
	"github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// reviewBodyLimit bounds the answers of one request. A person marks passages by
// hand, so a megabyte is far more than they send.
const reviewBodyLimit = 1 << 20

// reviewHandler serves the review a person does before they publish a session.
// What it answers holds the exact texts, possible passwords included, so it is
// for this computer's own page and is never cached.
type reviewHandler struct {
	service *privacyreview.Service
}

func (h *reviewHandler) register(mux *http.ServeMux) {
	mux.HandleFunc(schemaroute.LocalStartPrivacyReview.MuxPattern(), h.handleStart)
	mux.HandleFunc(schemaroute.LocalGetPrivacyReview.MuxPattern(), h.handleGet)
	mux.HandleFunc(schemaroute.LocalSetPrivacyReviewChoices.MuxPattern(), h.handleChoices)
	mux.HandleFunc(schemaroute.LocalPreparePrivacyReview.MuxPattern(), h.handleResult)
	mux.HandleFunc(schemaroute.LocalSetPrivacyReviewAgent.MuxPattern(), h.handleAgent)
	mux.HandleFunc(schemaroute.LocalGetPrivacyReviewImage.MuxPattern(), h.handleImage)
	mux.HandleFunc(schemaroute.LocalGetPrivacyReviewFiles.MuxPattern(), h.handleFiles)
}

// newPrivacyReview builds the reviews of this server. They use the settings a
// publish uses, read again each time.
func (h *syncHandler) newPrivacyReview() (*privacyreview.Service, error) {
	options := privacyreview.Options{Rules: h.reviewRules, Subagents: privacyreview.SubagentsOf(h.store)}
	if h.configPath != "" {
		options.SaveAlways = func(ctx context.Context, text string) error {
			_, err := config.AddExactText(ctx, h.configPath, text, time.Now().Add(defaults.ConfigLockWait))
			return err
		}
	}
	return privacyreview.New(h.store, options)
}

func (h *syncHandler) reviewRules() (privacyreview.Rules, error) {
	cfg, err := h.publishConfig()
	if err != nil {
		return privacyreview.Rules{}, err
	}
	patterns, err := syncUserPatterns(cfg)
	if err != nil {
		return privacyreview.Rules{}, err
	}
	// A publish from the page names no level, and gets this one.
	level := config.ResolveRedactionPolicy("").Effective
	xdg := redact.XDGPaths{DataHome: string(h.dataDir()), ConfigHome: string(h.configDir()), StateHome: string(h.stateDir())}
	return privacyreview.Rules{Policy: store.CurrentRedactionPolicy(level, patterns, xdg), Fields: cfg.Push.Fields, Files: push.NewLoadedFilePolicy(cfg)}, nil
}

func (h *reviewHandler) handleStart(w http.ResponseWriter, r *http.Request) {
	review, err := h.service.Start(r.Context(), r.PathValue("sessionId"))
	h.answer(w, r, review, err)
}

func (h *reviewHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	review, err := h.service.Open(r.Context(), r.PathValue("sessionId"))
	h.answer(w, r, review, err)
}

func (h *reviewHandler) handleChoices(w http.ResponseWriter, r *http.Request) {
	var request schema.PrivacyReviewChoicesRequest
	if !decodeReviewBody(w, r, &request) {
		return
	}
	answers := make([]privacyreview.Answer, len(request.Answers))
	for i, given := range request.Answers {
		answer := privacyreview.Answer{SessionID: given.SessionID, ItemID: given.ItemID, Text: given.Text, Turn: given.TurnIndex, Always: given.Always, Done: given.Done, LeaveInAt: given.LeftIn}
		switch given.Group {
		case schema.PrivacyReviewGroupOwnImages:
			writeAPIError(w, http.StatusBadRequest, errOwnImages.Error(), "")
			return
		case schema.PrivacyReviewGroupImages:
			answer.All = store.ChoiceAllImages
		case schema.PrivacyReviewGroupInstructions:
			answer.All = store.ChoiceInstructions
		case schema.PrivacyReviewGroupMemory:
			answer.All = store.ChoiceMemory
		}
		if given.Choice != nil {
			decision := store.DecisionLeaveIn
			if *given.Choice == schema.PrivacyReviewChoiceRedact {
				decision = store.DecisionRedact
			}
			answer.Decision = &decision
		}
		answers[i] = answer
	}
	review, err := h.service.Decide(r.Context(), r.PathValue("sessionId"), answers)
	h.answer(w, r, review, err)
}

func (h *reviewHandler) handleResult(w http.ResponseWriter, r *http.Request) {
	result, err := h.service.Result(r.Context(), r.PathValue("sessionId"))
	if err != nil {
		refuseReview(w, r, err)
		return
	}
	writeReview(w, schema.PrivacyReviewResult{Approval: result.Approval})
}

func (h *reviewHandler) handleAgent(w http.ResponseWriter, r *http.Request) {
	var request schema.PrivacyReviewAgentRequest
	if !decodeReviewBody(w, r, &request) {
		return
	}
	state := store.AgentWaiting
	if request.State == schema.PrivacyReviewAgentNotWaiting {
		state = store.AgentStopped
	}
	if err := h.service.SetAgent(r.Context(), r.PathValue("sessionId"), state, ""); err != nil {
		refuseReview(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *reviewHandler) handleImage(w http.ResponseWriter, r *http.Request) {
	id, err := redactchoice.ParseImageID(r.PathValue("imageId"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error(), "")
		return
	}
	data, mediaType, err := h.service.ImageData(r.Context(), r.PathValue("sessionId"), id)
	if err != nil {
		refuseReview(w, r, err)
		return
	}
	header := w.Header()
	header.Set(defaults.HeaderContentType, mediaType)
	header.Set("Cache-Control", "no-store")
	// The bytes come from a tool, so a browser that opens them as a page must
	// not run anything in them.
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	_, _ = w.Write(data)
}

// errOwnImages refuses an answer about the images a person attached. No part of a
// publish carries them yet.
var errOwnImages = errors.New("images you attached are never published; nothing was changed")

func (h *reviewHandler) handleFiles(w http.ResponseWriter, r *http.Request) {
	files, err := h.service.FileTexts(r.Context(), r.PathValue("sessionId"))
	if err != nil {
		refuseReview(w, r, err)
		return
	}
	body := schema.PrivacyReviewFiles{Files: []schema.PrivacyReviewFile{}}
	for _, file := range files {
		body.Files = append(body.Files, schema.PrivacyReviewFile{Group: schema.PrivacyReviewGroup(file.Group), Name: file.Name, Text: file.Text, TurnIndex: file.Turn})
	}
	if err := body.Validate(); err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error(), "")
		return
	}
	writeReview(w, body)
}

func decodeReviewBody(w http.ResponseWriter, r *http.Request, into interface{ Validate() error }) bool {
	err := decodeStrict(http.MaxBytesReader(w, r.Body, reviewBodyLimit), into)
	if err == nil {
		err = into.Validate()
	}
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error(), "")
	}
	return err == nil
}

func writeReview(w http.ResponseWriter, body any) {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(body)
}

func (h *reviewHandler) answer(w http.ResponseWriter, r *http.Request, review privacyreview.Review, err error) {
	if err != nil {
		refuseReview(w, r, err)
		return
	}
	body := reviewWire(review)
	if err := body.Validate(); err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error(), "")
		return
	}
	writeReview(w, body)
}

// refuseReview answers with a code of the schema's closed set and the status it
// carries.
func refuseReview(w http.ResponseWriter, r *http.Request, err error) {
	if refusesAnswer(err) {
		writeAPIError(w, http.StatusBadRequest, err.Error(), "")
		return
	}
	code := reviewRefusalCode(err)
	if code == "" {
		refusal := scanRefusalFor(r.Context(), err)
		switch schema.SyncRedactionsErrorCode(refusal.code) {
		case schema.SyncRedactionsErrorSessionNotFound:
			code = schema.PrivacyReviewErrorNotFound
		case schema.SyncRedactionsErrorTooLargeToPublish:
			code = schema.PrivacyReviewErrorTooLarge
		case schema.SyncRedactionsErrorNoModelReply, schema.SyncRedactionsErrorNeedsReindex:
			code = schema.PrivacyReviewErrorNotPublishable
		default:
			writeAPIError(w, refusal.status, refusal.message, "")
			return
		}
		writeAPIError(w, code.HTTPStatus(), refusal.message, code.String())
		return
	}
	writeAPIError(w, code.HTTPStatus(), err.Error(), code.String())
}

// refusesAnswer reports whether an answer is one that a review never takes.
func refusesAnswer(err error) bool {
	return slices.ContainsFunc([]error{
		privacyreview.ErrPasswordAlways, privacyreview.ErrRedactionStays, privacyreview.ErrCannotPublish,
		privacyreview.ErrForgotten, privacyreview.ErrNotDone, privacyreview.ErrNoLetter, privacyreview.ErrNoPlaces,
	}, func(refusal error) bool { return errors.Is(err, refusal) })
}

func reviewRefusalCode(err error) schema.PrivacyReviewErrorCode {
	is := func(targets ...error) bool {
		return slices.ContainsFunc(targets, func(target error) bool { return errors.Is(err, target) })
	}
	switch {
	case is(store.ErrNoReview, privacyreview.ErrNoImage):
		return schema.PrivacyReviewErrorNotFound
	case is(push.ErrNotAsReviewed, store.ErrRedactionMissing):
		return schema.PrivacyReviewErrorLookAgain
	case is(privacyreview.ErrNoItem, privacyreview.ErrTextNotFound, privacyreview.ErrBlankText):
		return schema.PrivacyReviewErrorItemGone
	case is(store.ErrReviewNeedsManagedCopy):
		return schema.PrivacyReviewErrorNotPublishable
	}
	return ""
}

func reviewWire(review privacyreview.Review) schema.PrivacyReview {
	body := schema.PrivacyReview{
		SessionID: review.SessionID, OutOfDate: review.Changed(), StartedAt: review.StartedAt,
		Sessions: []schema.PrivacyReviewSession{}, Items: []schema.PrivacyReviewItem{},
		AgentState: agentStateWire[review.Agent], Agent: review.AgentName, AgentPrompt: privacyreview.AgentPrompt(review.SessionID),
	}
	for _, session := range review.Sessions {
		of := schema.PrivacyReviewSession{
			SessionID: session.ID, Title: session.Title, AllImages: choiceWire(session.AllImages),
			NewMessages: session.NewMessages, ImagesKeptLocal: session.AttachedImages,
		}
		for _, files := range session.Files {
			wire := &schema.PrivacyReviewLoadedFiles{Names: files.Names, Count: files.Count, Choice: choiceWire(files.Choice), Setting: choiceWire(files.Setting)}
			if files.Group == privacyreview.GroupMemory {
				of.Memory = wire
			} else {
				of.Instructions = wire
			}
		}
		body.Sessions = append(body.Sessions, of)
		for _, item := range session.Items {
			if item.Group != privacyreview.GroupInstructions && item.Group != privacyreview.GroupMemory {
				body.Items = append(body.Items, reviewItemWire(item))
			}
		}
	}
	// The steps go by group over all sessions, not session by session.
	slices.SortStableFunc(body.Items, func(a, b schema.PrivacyReviewItem) int {
		return slices.Index(schema.AllPrivacyReviewGroups, a.Group) - slices.Index(schema.AllPrivacyReviewGroups, b.Group)
	})
	return body
}

func reviewItemWire(item privacyreview.Item) schema.PrivacyReviewItem {
	wire := schema.PrivacyReviewItem{
		ID: item.ID, SessionID: item.SessionID, Group: schema.PrivacyReviewGroup(item.Group), Kind: item.Kind,
		Text: item.Text, Replacement: item.Replacement, Reason: item.Reason, Agent: item.Agent,
		Places: []schema.PrivacyReviewPlace{}, Choice: choiceWire(item.Decision), Always: item.Always, OtherSessions: item.OtherSessions,
	}
	if item.Image != nil {
		wire.Image = &schema.PrivacyReviewImage{ID: item.Image.ID.String(), MediaType: item.Image.MediaType, Bytes: item.Image.Bytes, Tool: item.Image.Tool}
	}
	// A text can stand more than once in a message, and each time is a place that
	// the person can choose. An entry without one, such as the data beside a
	// message, is still a place where it is.
	single := map[int]bool{}
	for _, spot := range item.Spots {
		if spot.Position == nil {
			continue
		}
		single[spot.EntryIndex] = true
		at := schema.PrivacyReviewPlace{
			ID: spot.ID, TurnIndex: spot.Position.Turn, ToolCallID: spot.Position.ToolCallID,
			Before: spot.Before, After: spot.After, Likely: spot.Likely, Redacted: spot.Redacted,
		}
		if spot.Text != item.Text {
			at.Text = spot.Text
		}
		wire.Places = append(wire.Places, at)
	}
	for _, place := range item.Places {
		if place.Position == nil || single[place.EntryIndex] {
			continue
		}
		at := schema.PrivacyReviewPlace{TurnIndex: place.Position.Turn, ToolCallID: place.Position.ToolCallID}
		if !slices.Contains(wire.Places, at) {
			wire.Places = append(wire.Places, at)
		}
	}
	slices.SortStableFunc(wire.Places, func(a, b schema.PrivacyReviewPlace) int { return a.TurnIndex - b.TurnIndex })
	return wire
}

func choiceWire(decision *store.Decision) *schema.PrivacyReviewChoice {
	if decision == nil {
		return nil
	}
	choice := schema.PrivacyReviewChoiceLeaveIn
	if *decision == store.DecisionRedact {
		choice = schema.PrivacyReviewChoiceRedact
	}
	return &choice
}

var agentStateWire = map[store.AgentState]schema.PrivacyReviewAgentState{
	store.AgentNotAsked: schema.PrivacyReviewAgentNotAsked,
	store.AgentWaiting:  schema.PrivacyReviewAgentWaiting,
	store.AgentReading:  schema.PrivacyReviewAgentReading,
	store.AgentDone:     schema.PrivacyReviewAgentDone,
	store.AgentStopped:  schema.PrivacyReviewAgentNotWaiting,
}

// approvedPush is a push whose every session was reviewed.
type approvedPush struct {
	// sessions are the sessions to publish: those of the request, each followed
	// by its subagent sessions.
	sessions []string
	outputs  map[string]string
}

// approve checks the approvals of a push. Nothing was sent when it fails.
func (h *syncHandler) approve(ctx context.Context, request schema.SyncPushRequest) (approvedPush, error) {
	approved := approvedPush{outputs: map[string]string{}}
	if h.reviews == nil {
		return approved, errors.New("the store is not available, so the review could not be read; nothing was sent")
	}
	approvals := map[string]string{}
	for _, review := range request.Reviews {
		approvals[review.SessionID] = review.Approval
	}
	for _, id := range request.SessionIDs {
		outputs, err := h.reviews.Approve(ctx, id, approvals[id])
		if err != nil {
			return approved, err
		}
		subagents, err := privacyreview.SubagentsOf(h.store)(ctx, id)
		if err != nil {
			return approved, err
		}
		for _, session := range append([]string{id}, subagents...) {
			if _, known := approved.outputs[session]; !known {
				approved.sessions = append(approved.sessions, session)
			}
			approved.outputs[session] = outputs[session]
		}
	}
	return approved, nil
}

// refuseApproval answers a push that was refused for its review.
func refuseApproval(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, push.ErrNotAsReviewed):
		refuseSyncJob(w, schema.SyncJobErrorLookAgain, err.Error())
	case errors.Is(err, privacyreview.ErrUndecided), errors.Is(err, store.ErrRedactionMissing):
		refuseSyncJob(w, schema.SyncJobErrorUndecided, err.Error())
	default:
		writeAPIError(w, http.StatusInternalServerError, err.Error(), "")
	}
}
