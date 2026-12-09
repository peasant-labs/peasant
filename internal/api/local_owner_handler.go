package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/claimprompt"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	schema "github.com/peasant-labs/schema"
	schemaroute "github.com/peasant-labs/schema/route"
)

// maxLocalOwnerClaimBytes bounds a POST /api/v1/local-owner/claim body. The
// request is one boolean, so anything near this bound is already wrong.
const maxLocalOwnerClaimBytes = 1 << 12

// localOwnerHandler serves the local owner and claim routes the web claim
// controls call: GET /api/v1/local-owner, POST /api/v1/local-owner/claim, and
// POST /api/v1/local-owner/decline. Every answer is the contract's
// schema.LocalOwnerStatus shape, so the web and the CLI (`peasant user show`)
// never disagree about the owner, the claim log, the prompt state, or the
// ownership counts.
//
// The claim log stays account-scoped store state and the prompt decision stays
// in the shared claim-prompt state file the sign-in prompt writes: a decline or
// claim recorded here suppresses the CLI sign-in prompt for the same local
// owner plus account scope, and the other way round. Pulled transcripts and
// pulled annotations stay foreign: no route here writes an owner into them, and
// the ownership counts never read pulled rows.
type localOwnerHandler struct {
	// store is the analytics store. Nil disables the routes (503), the same
	// rule the annotation and sync routes apply.
	store *store.Store
	// configHome overrides the XDG config root the Village credential is read
	// from. Empty falls back to the process environment.
	configHome string
	// stateHome overrides the XDG state root the prompt-decision file lives
	// under. Empty falls back to the process environment.
	stateHome string
	// now returns the wall clock in Unix milliseconds. Production leaves it
	// nil; tests pin it so decidedAt and claim times are deterministic.
	now func() int64
}

// register mounts the three local owner routes on the server's mux.
func (h *localOwnerHandler) register(mux *http.ServeMux) {
	mux.HandleFunc(schemaroute.LocalGetLocalOwnerStatus.MuxPattern(), h.handleGetLocalOwnerStatus)
	mux.HandleFunc(schemaroute.LocalClaimLocalOwner.MuxPattern(), h.handleClaimLocalOwner)
	mux.HandleFunc(schemaroute.LocalDeclineLocalOwnerPrompt.MuxPattern(), h.handleDeclineLocalOwnerPrompt)
}

// nowMs returns the handler's wall clock in Unix milliseconds.
func (h *localOwnerHandler) nowMs() int64 {
	if h.now != nil {
		return h.now()
	}
	return time.Now().UnixMilli()
}

// promptStatePath resolves the claim-prompt decision file the sign-in prompt
// and `peasant user claim` write.
func (h *localOwnerHandler) promptStatePath() string {
	return claimprompt.DefaultPath(defaults.ResolveStateDirPathWith(h.stateHome).String())
}

// signedInScope reports the selected account scope for the prompt and the
// ownership counts. ok is false when this computer is signed out or holds an
// unparsable credential, which the prompt reports as not_applicable.
func (h *localOwnerHandler) signedInScope() (scope schema.CollectiveObservationScope, ok bool) {
	creds, err := auth.LoadCredentialsFrom(h.configHome)
	if err != nil || creds == nil || !creds.IsValid() {
		return schema.CollectiveObservationScope{}, false
	}
	base, err := auth.NormalizeVillageURL(creds.VillageURL)
	if err != nil {
		return schema.CollectiveObservationScope{}, false
	}
	return schema.CollectiveObservationScope{VillageURL: base, UserID: schema.VillageUUID(creds.UserID)}, true
}

// claimDecision reads the decision recorded for this local owner plus account
// scope, if any. found is false when the prompt was never settled here or on
// the CLI for this scope.
func claimDecision(state claimprompt.State, ownerID string, scope schema.CollectiveObservationScope) (claimprompt.Decision, bool) {
	decision, ok := state.Decisions[claimprompt.ScopeKey(ownerID, scope.VillageURL, string(scope.UserID))]
	return decision, ok
}

// buildLocalOwnerStatus assembles the contract's status read: the owner, the
// newest claim page, the claim total, the prompt state, and the ownership
// counts. It creates the local owner on first use, so a fresh directory is
// never answerless.
func (h *localOwnerHandler) buildLocalOwnerStatus(ctx context.Context, before string) (schema.LocalOwnerStatus, error) {
	nowMs := h.nowMs()
	owner, err := h.store.EnsureLocalOwner(ctx, nowMs)
	if err != nil {
		return schema.LocalOwnerStatus{}, err
	}
	page, err := h.store.OwnerClaims(ctx, before)
	if err != nil {
		return schema.LocalOwnerStatus{}, err
	}
	total, err := h.store.OwnerClaimCount(ctx)
	if err != nil {
		return schema.LocalOwnerStatus{}, err
	}
	scope, signedIn := h.signedInScope()
	claims := make([]schema.LocalClaimEntry, 0, len(page.Claims))
	for _, claim := range page.Claims {
		claims = append(claims, schema.LocalClaimEntry{
			ID:           claim.ID,
			LocalOwnerID: claim.LocalOwnerID,
			VillageURL:   claim.VillageURL,
			UserID:       schema.VillageUUID(claim.UserID),
			Username:     claim.UsernameSnapshot,
			Source:       schema.LocalClaimSource(claim.Source),
			ClaimedAt:    time.UnixMilli(claim.ClaimedAt).UTC(),
		})
	}
	status := schema.LocalOwnerStatus{
		Owner: schema.LocalOwner{
			ID:        owner.ID,
			CreatedAt: time.UnixMilli(owner.CreatedAt).UTC(),
		},
		Claims:      claims,
		TotalClaims: total,
		Prompt:      h.buildPrompt(owner.ID, scope, signedIn),
	}
	var account *store.OwnershipAccount
	if signedIn {
		account = &store.OwnershipAccount{VillageURL: scope.VillageURL, UserID: string(scope.UserID)}
	}
	counts, err := h.store.OwnershipCounts(ctx, account)
	if err != nil {
		return schema.LocalOwnerStatus{}, err
	}
	status.Ownership = schema.LocalOwnerOwnership{
		Sessions: schema.LocalOwnerOwnershipCounts{
			Total:     counts.TotalSessions,
			Unclaimed: counts.UnclaimedSessions,
			Mine:      counts.MineSessions,
			Others:    counts.OthersSessions,
		},
		Annotations: schema.LocalOwnerOwnershipCounts{
			Total:     counts.TotalAnnotations,
			Unclaimed: counts.UnclaimedAnnotations,
			Mine:      counts.MineAnnotations,
			Others:    counts.OthersAnnotations,
		},
	}
	if page.NextBefore != "" {
		status.NextBefore = &page.NextBefore
	}
	if err := status.Validate(); err != nil {
		return schema.LocalOwnerStatus{}, fmt.Errorf("local owner status does not satisfy its contract: %w", err)
	}
	return status, nil
}

// buildPrompt computes the server-computed prompt state for the selected
// account from the shared decision file. Signed out, the prompt is
// not_applicable and names no account. A settled decision reports declined or
// completed with its decidedAt; a claim decision recorded by any surface
// completes it, so a later sign-in does not prompt again.
func (h *localOwnerHandler) buildPrompt(ownerID string, scope schema.CollectiveObservationScope, signedIn bool) schema.LocalOwnerClaimPrompt {
	if !signedIn {
		return schema.LocalOwnerClaimPrompt{State: schema.LocalOwnerPromptStateNotApplicable}
	}
	prompt := schema.LocalOwnerClaimPrompt{State: schema.LocalOwnerPromptStateDue, Account: &scope}
	state, err := claimprompt.Load(h.promptStatePath())
	if err != nil {
		// An unreadable decision file must not invent a decision. The prompt
		// stays due, the same answer the CLI reaches when its read fails, and
		// the claim and decline routes surface the read error on write.
		return prompt
	}
	decision, found := claimDecision(state, ownerID, scope)
	if !found {
		return prompt
	}
	decidedAt := time.UnixMilli(decision.DecidedAt).UTC()
	if decision.Choice == claimprompt.NotNow {
		return schema.LocalOwnerClaimPrompt{State: schema.LocalOwnerPromptStateDeclined, Account: &scope, DecidedAt: &decidedAt}
	}
	return schema.LocalOwnerClaimPrompt{State: schema.LocalOwnerPromptStateCompleted, Account: &scope, DecidedAt: &decidedAt}
}

// handleGetLocalOwnerStatus answers GET /api/v1/local-owner?before=<cursor>.
// An empty cursor is a 400 (the contract declares the parameter minLength 1),
// an unknown or foreign cursor is a 400, per the route contract.
func (h *localOwnerHandler) handleGetLocalOwnerStatus(w http.ResponseWriter, r *http.Request) {
	if !h.begin(w) {
		return
	}
	before := ""
	if r.URL.Query().Has("before") {
		before = r.URL.Query().Get("before")
		if before == "" {
			writeAPIError(w, http.StatusBadRequest, "read the local owner status: the before cursor is empty; pass a nextBefore value from a previous page or drop the parameter", "local_owner_before_empty")
			return
		}
	}
	status, err := h.buildLocalOwnerStatus(r.Context(), before)
	if err != nil {
		writeLocalOwnerError(w, "read the local owner status", err)
		return
	}
	writeLocalOwnerJSON(w, status)
}

// handleClaimLocalOwner answers POST /api/v1/local-owner/claim with
// {"all":false|true}. It appends one claim entry, points the local rows at it,
// records the prompt completed for this local owner plus account scope, and
// answers with the recomputed status and what the claim did. Signed out is a
// 401: there is no account to claim for.
func (h *localOwnerHandler) handleClaimLocalOwner(w http.ResponseWriter, r *http.Request) {
	if !h.begin(w) {
		return
	}
	var request schema.LocalOwnerClaimRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLocalOwnerClaimBytes))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "read the claim request: "+err.Error()+". The body is one {\"all\":boolean} object.", "local_owner_claim_unreadable")
		return
	}
	if err := json.Unmarshal(body, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, "parse the claim request: "+err.Error()+". The body is one {\"all\":boolean} object.", "local_owner_claim_unparsable")
		return
	}
	snapshot, err := auth.CaptureCredentials(r.Context(), h.configHome)
	if errors.Is(err, auth.ErrSignedOut) {
		writeAPIError(w, http.StatusUnauthorized, "claim local artifacts: this computer is signed out of peasant online; sign in first, then claim; nothing was claimed", "local_owner_signed_out")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "claim local artifacts: read the saved credential: "+err.Error()+"; nothing was claimed", "local_owner_claim_failed")
		return
	}
	creds := snapshot.Credentials()
	base, err := auth.NormalizeVillageURL(creds.VillageURL)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "claim local artifacts: normalize the saved Village URL: "+err.Error()+"; nothing was claimed", "local_owner_claim_failed")
		return
	}
	nowMs := h.nowMs()
	result, err := h.store.ClaimArtifacts(r.Context(), snapshot, request.All, store.ClaimSourceManual, nowMs)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "claim local artifacts: "+err.Error()+"; no claim entry or owner pointer was installed", "local_owner_claim_failed")
		return
	}
	// A successful explicit claim completes the prompt for this local owner
	// plus account scope and replaces an earlier decline, with the same state
	// write `peasant user claim` performs (Round 3, Decision 3).
	if err := h.recordDecision(r.Context(), base, creds.UserID, claimpromptChoice(request.All), nowMs); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "claim local artifacts: record the completed prompt: "+err.Error()+"; the claim entries and pointers stand; retry the claim or run `peasant user claim` to rewrite the decision", "local_owner_claim_decision_failed")
		return
	}
	status, err := h.buildLocalOwnerStatus(r.Context(), "")
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "claim local artifacts: read the local owner status after the claim: "+err.Error()+"; the claim itself stands", "local_owner_claim_failed")
		return
	}
	answer := schema.LocalOwnerClaimResult{
		Status:         status,
		Claimed:        result.Claimed,
		AlreadyClaimed: result.AlreadyClaimed,
		ClaimID:        result.ClaimID,
	}
	if err := answer.Validate(); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "claim result does not satisfy its contract: "+err.Error(), "local_owner_claim_failed")
		return
	}
	writeLocalOwnerJSON(w, answer)
}

// handleDeclineLocalOwnerPrompt answers POST /api/v1/local-owner/decline. It
// records "not now" for this local owner plus account scope, writes no claim
// entry, and answers with the recomputed status. Signed out is a 401: the
// prompt names no account without one. A corrupt credential file is a 500, the
// same discrimination the claim route applies.
func (h *localOwnerHandler) handleDeclineLocalOwnerPrompt(w http.ResponseWriter, r *http.Request) {
	if !h.begin(w) {
		return
	}
	snapshot, err := auth.CaptureCredentials(r.Context(), h.configHome)
	if errors.Is(err, auth.ErrSignedOut) {
		writeAPIError(w, http.StatusUnauthorized, "decline the local ownership prompt: this computer is signed out of peasant online; there is no account scope to decline for", "local_owner_signed_out")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "decline the local ownership prompt: read the saved credential: "+err.Error()+"; the decision was not recorded", "local_owner_decline_failed")
		return
	}
	creds := snapshot.Credentials()
	base, err := auth.NormalizeVillageURL(creds.VillageURL)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "decline the local ownership prompt: normalize the saved Village URL: "+err.Error()+"; the decision was not recorded", "local_owner_decline_failed")
		return
	}
	if err := h.recordDecision(r.Context(), base, creds.UserID, claimprompt.NotNow, h.nowMs()); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "decline the local ownership prompt: "+err.Error()+"; the decision was not recorded; fix state-directory access and retry", "local_owner_decline_failed")
		return
	}
	status, err := h.buildLocalOwnerStatus(r.Context(), "")
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "decline the local ownership prompt: read the local owner status after the decline: "+err.Error()+"; the decision itself stands", "local_owner_decline_failed")
		return
	}
	writeLocalOwnerJSON(w, status)
}

// recordDecision writes one prompt decision into the shared claim-prompt state
// file for this local owner plus account scope. It runs on the request's
// context, so an abandoned request stops paying for the decision write.
func (h *localOwnerHandler) recordDecision(ctx context.Context, villageURL, userID string, choice claimprompt.Choice, nowMs int64) error {
	owner, err := h.store.LocalOwner(ctx)
	if err != nil {
		return err
	}
	if owner == nil {
		return errors.New("this store has no local owner; reopen the store to create one, then retry")
	}
	state, err := claimprompt.Load(h.promptStatePath())
	if err != nil {
		return err
	}
	state.Record(owner.ID, villageURL, userID, choice, nowMs)
	return claimprompt.Save(h.promptStatePath(), state)
}

// begin writes the JSON content type and refuses the routes when the server
// has no store. It reports whether the handler may continue.
func (h *localOwnerHandler) begin(w http.ResponseWriter) bool {
	w.Header().Set(defaults.HeaderContentType, defaults.ContentJSON.String())
	if h.store == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "the local owner routes need the analytics store, which this server did not start with", "local_owner_unavailable")
		return false
	}
	return true
}

// claimpromptChoice maps a claim request's scope to the decision the claim
// records: only-unclaimed by default, or the explicit reassignment.
func claimpromptChoice(all bool) claimprompt.Choice {
	if all {
		return claimprompt.All
	}
	return claimprompt.Unclaimed
}

// writeLocalOwnerJSON writes one validated contract answer.
func writeLocalOwnerJSON(w http.ResponseWriter, body any) {
	_ = json.NewEncoder(w).Encode(body)
}

// writeLocalOwnerError maps a read failure to the status the route declares:
// a refused before cursor is a 400 and every other failure is a 500.
func writeLocalOwnerError(w http.ResponseWriter, operation string, err error) {
	if errors.Is(err, store.ErrUnknownBeforeCursor) {
		writeAPIError(w, http.StatusBadRequest, operation+": "+err.Error(), "local_owner_before_unknown")
		return
	}
	writeAPIError(w, http.StatusInternalServerError, operation+": "+err.Error(), "local_owner_read_failed")
}
