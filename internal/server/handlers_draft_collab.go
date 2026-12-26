package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	ErrCodeStaleDraftRevision  = "STALE_DRAFT_REVISION"
	ErrCodeHistoryPruned       = "HISTORY_PRUNED"
	ErrCodeIdempotencyConflict = "IDEMPOTENCY_CONFLICT"
	ErrCodeInvalidDelta        = "INVALID_DELTA"
	ErrCodeInvalidPatchOp      = "INVALID_PATCH_OP"
	ErrCodePatchConflict       = "PATCH_CONFLICT"
)

// DraftCollabPutReq writes a full draft snapshot with optimistic locking.
type DraftCollabPutReq struct {
	ExpectedRev     *uint64 `json:"expected_rev,omitempty"`
	ContentMarkdown string  `json:"content_markdown"`
	Summary         string  `json:"summary"`
	OperationID     string  `json:"operation_id,omitempty"`
}

// DraftCollabResp returns the authoritative draft alongside non-blocking
// Poka-Yoke diagnostics, publishability, and primitive fingerprint outline.
type DraftCollabResp struct {
	collab.UserDraft
	Delta            *collab.DraftDelta             `json:"delta,omitempty"`
	Diagnostics      []collab.PokaYokeDiagnostic    `json:"diagnostics"`
	Publishable      bool                           `json:"publishable"`
	StateMachine     collab.StateMachineIR          `json:"state_machine"`
	SemanticDigest   string                         `json:"semantic_digest,omitempty"`
	Outline          []collab.PrimitiveOutlineEntry `json:"outline"`
	IdempotentReplay bool                           `json:"idempotent_replay,omitempty"`
}

// DraftDeltaSubmitReq submits a UTF-16 span delta for @codemirror/collab.
type DraftDeltaSubmitReq struct {
	ExpectedRev uint64              `json:"expected_rev"`
	Changes     []collab.SpanChange `json:"changes"`
	OperationID string              `json:"operation_id,omitempty"`
	Summary     string              `json:"summary,omitempty"`
}

// DraftDeltasResp lists committed deltas strictly after after_rev.
type DraftDeltasResp struct {
	DraftID    string              `json:"draft_id"`
	CurrentRev uint64              `json:"current_rev"`
	Deltas     []collab.DraftDelta `json:"deltas"`
}

// DraftSemanticPatchReq applies an atomic semantic patch batch to a draft.
type DraftSemanticPatchReq struct {
	BaseRev     uint64                  `json:"base_rev"` //nolint:tmgocheck // required optimistic-concurrency guard validated by decodeV2OrFail
	OperationID string                  `json:"operation_id,omitempty"`
	Operations  []collab.PatchOperation `json:"operations"`
	Summary     string                  `json:"summary,omitempty"`
}

// DraftStaleRevisionDetails reports the authoritative draft revision and any
// contiguous missing deltas needed for client rebasing.
type DraftStaleRevisionDetails struct {
	CurrentRev    uint64              `json:"current_rev"`
	MissingDeltas []collab.DraftDelta `json:"missing_deltas,omitempty"`
}

// DraftHistoryPrunedDetails returns the authoritative full draft snapshot when
// requested delta history has been pruned (HTTP 410 HISTORY_PRUNED).
type DraftHistoryPrunedDetails struct {
	DraftID         string                         `json:"draft_id"`
	DraftRev        uint64                         `json:"draft_rev"`
	ContentMarkdown string                         `json:"content_markdown"`
	Summary         string                         `json:"summary,omitempty"`
	UpdatedAt       time.Time                      `json:"updated_at"`
	Diagnostics     []collab.PokaYokeDiagnostic    `json:"diagnostics"`
	Publishable     bool                           `json:"publishable"`
	Outline         []collab.PrimitiveOutlineEntry `json:"outline"`
}

// WikiPublishDraftReq atomically publishes a specific draft revision against a
// specific official wiki document version (dual-CAS publish).
type WikiPublishDraftReq struct {
	DraftID                 string                   `json:"draft_id"`
	ExpectedDraftRev        uint64                   `json:"expected_draft_rev"`
	ExpectedDocumentVersion uint64                   `json:"expected_document_version"`
	Summary                 string                   `json:"summary,omitempty"`
	RetractLinks            []collab.RetractLinkSpec `json:"retract_links,omitempty"`
}

type draftCollabHandlers struct {
	authz  *draftAuthzHandlers
	collab collab.DraftCollabStore
	hub    *draftCollabHub
}

func newDraftCollabHandlers(authz *draftAuthzHandlers, store collab.Store) *draftCollabHandlers {
	var cs collab.DraftCollabStore
	if store != nil {
		cs, _ = store.(collab.DraftCollabStore)
	}
	return &draftCollabHandlers{
		authz:  authz,
		collab: cs,
		hub:    newDraftCollabHub(),
	}
}

func (h *draftCollabHandlers) wrapGetDrafts(fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.authz == nil || h.collab == nil {
			fallback(w, r)
			return
		}
		h.handleGetDrafts(w, r)
	}
}

func (h *draftCollabHandlers) wrapPutDraft(fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.authz == nil || h.collab == nil {
			fallback(w, r)
			return
		}
		h.handlePutDraft(w, r)
	}
}

func (h *draftCollabHandlers) wrapDeleteDraft(fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.authz == nil || h.collab == nil {
			fallback(w, r)
			return
		}
		h.handleDeleteDraft(w, r)
	}
}

func (h *draftCollabHandlers) wrapWebSocket(fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.authz == nil || h.collab == nil {
			fallback(w, r)
			return
		}
		query, ok := parseRequestQuery(w, r)
		if !ok {
			return
		}
		channel := strings.TrimSpace(query.Get("channel"))
		draftID := strings.TrimSpace(query.Get("draft_id"))
		if channel != "drafts" && draftID == "" {
			fallback(w, r)
			return
		}
		h.handleDraftWebSocket(w, r, draftID)
	}
}

func (h *draftCollabHandlers) handleGetDrafts(w http.ResponseWriter, r *http.Request) {
	authCtx, cat, ok := h.authzCatalog(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if draftID := strings.TrimSpace(chi.URLParam(r, "draftID")); draftID != "" {
		draft, ok := h.loadAuthorizedDraft(w, ctx, authCtx, cat, draftID, DraftActionRead)
		if !ok {
			return
		}
		WriteJSON(w, http.StatusOK, buildDraftCollabResp(draft))
		return
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	if entityID := strings.TrimSpace(query.Get("entity_id")); entityID != "" {
		draft, err := h.authz.store.GetUserDraft(ctx, authCtx.OwnerUserID, entityID)
		if errors.Is(err, collab.ErrNotFound) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return
		}
		if err != nil {
			writeInternalError(w)
			return
		}
		if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead); err != nil {
			writeDraftAuthzError(w, err, "draft not found")
			return
		}
		WriteJSON(w, http.StatusOK, buildDraftCollabResp(draft))
		return
	}
	rows, err := h.authz.store.ListUserDrafts(ctx, authCtx.OwnerUserID)
	if err != nil && !errors.Is(err, collab.ErrNotFound) {
		writeInternalError(w)
		return
	}
	filtered := make([]collab.UserDraft, 0, len(rows))
	for _, draft := range rows {
		if AuthorizeDraftAccess(authCtx, cat, draft, DraftActionRead) == nil {
			filtered = append(filtered, draft)
		}
	}
	WriteJSON(w, http.StatusOK, DraftsResp{Drafts: filtered})
}

func (h *draftCollabHandlers) handlePutDraft(w http.ResponseWriter, r *http.Request) {
	authCtx, cat, ok := h.authzCatalog(w, r)
	if !ok {
		return
	}
	var req DraftCollabPutReq
	if !decodeV2OrFail(w, r, &req, "content_markdown") {
		return
	}
	target, ok := h.authz.resolvePutDraftTarget(w, r, authCtx)
	if !ok {
		return
	}
	if err := AuthorizeDraftAccess(authCtx, cat, target, DraftActionWrite); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return
	}
	if req.ExpectedRev == nil {
		WriteErrorWithDetails(w, http.StatusConflict, ErrCodeStaleDraftRevision, "expected_rev is required for draft update", DraftStaleRevisionDetails{
			CurrentRev: target.DraftRev,
		})
		return
	}
	expectedRev := *req.ExpectedRev
	ctx := r.Context()
	result, err := h.collab.PutUserDraftCAS(ctx, collab.PutDraftCASRequest{
		OwnerUserID:     authCtx.OwnerUserID,
		EntityID:        target.EntityID,
		DraftID:         target.DraftID,
		ExpectedRev:     expectedRev,
		ContentMarkdown: req.ContentMarkdown,
		Summary:         req.Summary,
		OperationID:     strings.TrimSpace(req.OperationID),
		EditorPrincipal: authCtx.ActualPrincipal.IdentityID,
		DelegationID:    authCtx.DelegationID,
		Now:             authCtx.Now,
	})
	if err != nil {
		h.writeMutationError(w, ctx, target.DraftID, err)
		return
	}
	h.publishMutation(ctx, cat, authCtx.Now, result)
	WriteJSON(w, http.StatusOK, draftCollabRespFromResult(result))
}

func (h *draftCollabHandlers) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	authCtx, cat, ok := h.authzCatalog(w, r)
	if !ok {
		return
	}
	target, ok := h.authz.resolveExistingDraftForDelete(w, r, authCtx)
	if !ok {
		return
	}
	if err := AuthorizeDraftAccess(authCtx, cat, target, DraftActionDelete); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return
	}
	expectedRev, ok := parseDeleteExpectedRev(w, r, target.DraftRev)
	if !ok {
		return
	}
	ctx := r.Context()
	if err := h.collab.DeleteUserDraftCAS(ctx, target.OwnerUserID, target.DraftID, expectedRev); err != nil {
		h.writeMutationError(w, ctx, target.DraftID, err)
		return
	}
	h.hub.publish(ctx, h.authz.delegations, cat, authCtx.Now, DraftCollabFrame{
		Kind:                FrameDraftDeleted,
		Type:                "draft.deleted",
		DraftID:             target.DraftID,
		EntityID:            target.EntityID,
		OwnerUserID:         target.OwnerUserID,
		DraftRev:            target.DraftRev,
		EditorPrincipal:     authCtx.ActualPrincipal.IdentityID,
		LastEditorPrincipal: authCtx.ActualPrincipal.IdentityID,
		DelegationID:        authCtx.DelegationID,
		UpdatedAt:           authCtx.Now,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *draftCollabHandlers) handleSubmitDelta(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.authz == nil || h.collab == nil {
		writeInternalError(w)
		return
	}
	authCtx, cat, ok := h.authzCatalog(w, r)
	if !ok {
		return
	}
	draftID := strings.TrimSpace(chi.URLParam(r, "draftID"))
	ctx := r.Context()
	target, ok := h.loadAuthorizedDraft(w, ctx, authCtx, cat, draftID, DraftActionWrite)
	if !ok {
		return
	}
	var req DraftDeltaSubmitReq
	if !decodeV2OrFail(w, r, &req, "expected_rev", "changes") {
		return
	}
	result, err := h.collab.SubmitDraftDelta(ctx, collab.SubmitDeltaRequest{
		DraftID:         target.DraftID,
		ExpectedRev:     req.ExpectedRev,
		Changes:         req.Changes,
		OperationID:     strings.TrimSpace(req.OperationID),
		Summary:         req.Summary,
		EditorPrincipal: authCtx.ActualPrincipal.IdentityID,
		DelegationID:    authCtx.DelegationID,
		Now:             authCtx.Now,
	})
	if err != nil {
		h.writeMutationError(w, ctx, target.DraftID, err)
		return
	}
	h.publishMutation(ctx, cat, authCtx.Now, result)
	WriteJSON(w, http.StatusOK, draftCollabRespFromResult(result))
}

func (h *draftCollabHandlers) handleListDeltas(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.authz == nil || h.collab == nil {
		writeInternalError(w)
		return
	}
	authCtx, cat, ok := h.authzCatalog(w, r)
	if !ok {
		return
	}
	draftID := strings.TrimSpace(chi.URLParam(r, "draftID"))
	ctx := r.Context()
	target, ok := h.loadAuthorizedDraft(w, ctx, authCtx, cat, draftID, DraftActionRead)
	if !ok {
		return
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	afterRev, err := parseUintParam(strings.TrimSpace(query.Get("after_rev")))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid after_rev")
		return
	}
	deltas, latest, err := h.collab.ListDraftDeltas(ctx, target.DraftID, afterRev)
	if err != nil {
		if errors.Is(err, collab.ErrHistoryPruned) {
			WriteErrorWithDetails(w, http.StatusGone, ErrCodeHistoryPruned, "draft delta history pruned", buildHistoryPrunedDetails(latest))
			return
		}
		h.writeMutationError(w, ctx, target.DraftID, err)
		return
	}
	if deltas == nil {
		deltas = []collab.DraftDelta{}
	}
	WriteJSON(w, http.StatusOK, DraftDeltasResp{
		DraftID:    latest.DraftID,
		CurrentRev: latest.DraftRev,
		Deltas:     deltas,
	})
}

func (h *draftCollabHandlers) handleGetReceipt(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.authz == nil || h.collab == nil {
		writeInternalError(w)
		return
	}
	authCtx, cat, ok := h.authzCatalog(w, r)
	if !ok {
		return
	}
	draftID := strings.TrimSpace(chi.URLParam(r, "draftID"))
	rawOpID := chi.URLParam(r, "opID")
	decodedOpID, err := url.PathUnescape(rawOpID)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid operation_id encoding")
		return
	}
	opID := strings.TrimSpace(decodedOpID)
	ctx := r.Context()
	target, ok := h.loadAuthorizedDraft(w, ctx, authCtx, cat, draftID, DraftActionRead)
	if !ok {
		return
	}
	if opID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "operation_id is required")
		return
	}
	receipt, err := h.collab.GetDraftReceipt(ctx, target.DraftID, opID, authCtx.Now)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "receipt not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, receipt)
}

func (h *draftCollabHandlers) handleSemanticPatch(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.authz == nil || h.collab == nil {
		writeInternalError(w)
		return
	}
	authCtx, cat, ok := h.authzCatalog(w, r)
	if !ok {
		return
	}
	draftID := strings.TrimSpace(chi.URLParam(r, "draftID"))
	ctx := r.Context()
	target, ok := h.loadAuthorizedDraft(w, ctx, authCtx, cat, draftID, DraftActionWrite)
	if !ok {
		return
	}
	var req DraftSemanticPatchReq
	if !decodeV2OrFail(w, r, &req, "base_rev", "operations") {
		return
	}
	result, err := h.collab.ApplySemanticPatch(ctx, collab.SemanticPatchRequest{
		DraftID:         target.DraftID,
		BaseRev:         req.BaseRev,
		OperationID:     strings.TrimSpace(req.OperationID),
		Operations:      req.Operations,
		Summary:         req.Summary,
		EditorPrincipal: authCtx.ActualPrincipal.IdentityID,
		DelegationID:    authCtx.DelegationID,
		Now:             authCtx.Now,
	})
	if err != nil {
		h.writeMutationError(w, ctx, target.DraftID, err)
		return
	}
	h.publishMutation(ctx, cat, authCtx.Now, result)
	WriteJSON(w, http.StatusOK, draftCollabRespFromResult(result))
}

func (h *draftCollabHandlers) handleDraftWebSocket(w http.ResponseWriter, r *http.Request, draftID string) {
	scheme, host, ok := resolveSameOriginWebSocket(r, h.authz.origins)
	if !ok {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "cross-origin websocket rejected")
		return
	}
	authCtx, ok := h.authz.authorizeDraftWebSocket(w, r, draftID)
	if !ok {
		return
	}
	acceptReq := websocketAcceptRequest(r, scheme, host)
	conn, err := websocket.Accept(w, acceptReq, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	wsCtx := conn.CloseRead(r.Context())
	sub := h.hub.subscribe(authCtx, draftID)
	defer h.hub.unsubscribe(sub)
	h.deliverDraftCollabFrames(wsCtx, sub, func(ctx context.Context, payload []byte) error {
		return conn.Write(ctx, websocket.MessageText, payload)
	})
}

func (h *draftCollabHandlers) deliverDraftCollabFrames(
	ctx context.Context,
	sub *draftCollabSub,
	writeFrame func(ctx context.Context, payload []byte) error,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case frame, ok := <-sub.ch:
			if !ok {
				return
			}
			allow, closeSub := h.authorizeQueuedFrame(ctx, sub, frame)
			if closeSub {
				return
			}
			if !allow {
				continue
			}
			payload, marshalErr := json.Marshal(frame)
			if marshalErr != nil {
				return
			}
			if writeErr := writeFrame(ctx, payload); writeErr != nil {
				return
			}
		}
	}
}

func (h *draftCollabHandlers) authorizeQueuedFrame(
	ctx context.Context,
	sub *draftCollabSub,
	frame DraftCollabFrame,
) (allow, closeSub bool) {
	if sub.draftID != "" && sub.draftID != frame.DraftID {
		return false, false
	}
	now := h.authz.nowFn().UTC()
	authCtx := sub.authCtx
	authCtx.Now = now
	if authCtx.ActualPrincipal.Kind == protocol.PrincipalAgent {
		if authCtx.Delegation == nil || h.authz.delegations == nil {
			return false, true
		}
		latest, err := h.authz.delegations.GetDelegation(ctx, authCtx.OwnerUserID, authCtx.DelegationID)
		if err != nil || !latest.IsActive(now) {
			return false, true
		}
		authCtx.Delegation = &latest
	}
	cat, ok := h.authz.catalogSnapshot(ctx, authCtx)
	if !ok {
		return false, false
	}
	targetDraft := collab.UserDraft{
		DraftID:     frame.DraftID,
		OwnerUserID: frame.OwnerUserID,
		EntityID:    frame.EntityID,
	}
	if AuthorizeDraftAccess(authCtx, cat, targetDraft, DraftActionRead) != nil {
		return false, false
	}
	return true, false
}

func (h *draftCollabHandlers) authzCatalog(w http.ResponseWriter, r *http.Request) (AuthContext, domain.CatalogState, bool) {
	authCtx, ok := h.authz.authContext(w, r)
	if !ok || h.authz.rejectUnbondedAgent(w, authCtx) {
		return AuthContext{}, domain.CatalogState{}, false
	}
	cat, ok := h.authz.catalogSnapshot(r.Context(), authCtx)
	if !ok {
		writeInternalError(w)
		return AuthContext{}, domain.CatalogState{}, false
	}
	return authCtx, cat, true
}

func (h *draftCollabHandlers) loadAuthorizedDraft(
	w http.ResponseWriter,
	ctx context.Context,
	authCtx AuthContext,
	cat domain.CatalogState,
	draftID string,
	action DraftAction,
) (collab.UserDraft, bool) {
	if draftID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "draft_id is required")
		return collab.UserDraft{}, false
	}
	draft, err := h.collab.GetUserDraftByID(ctx, draftID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return collab.UserDraft{}, false
	}
	if err != nil {
		writeInternalError(w)
		return collab.UserDraft{}, false
	}
	if err := AuthorizeDraftAccess(authCtx, cat, draft, action); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return collab.UserDraft{}, false
	}
	return draft, true
}

func (h *draftCollabHandlers) publishMutation(
	ctx context.Context,
	cat domain.CatalogState,
	now time.Time,
	result collab.DraftMutationResult,
) {
	if result.IdempotentReplay {
		return
	}
	frame := DraftCollabFrame{
		Kind:                FrameDraftUpdated,
		Type:                "draft.updated",
		DraftID:             result.Draft.DraftID,
		EntityID:            result.Draft.EntityID,
		OwnerUserID:         result.Draft.OwnerUserID,
		DraftRev:            result.Draft.DraftRev,
		EditorPrincipal:     result.Draft.LastEditorPrincipal,
		LastEditorPrincipal: result.Draft.LastEditorPrincipal,
		DelegationID:        result.Draft.DelegationID,
		UpdatedAt:           result.Draft.UpdatedAt,
	}
	if result.Delta != nil {
		frame.Changes = result.Delta.Changes
		frame.OperationID = result.Delta.OperationID
		if result.Delta.EditorPrincipal != "" {
			frame.EditorPrincipal = result.Delta.EditorPrincipal
		}
	}
	h.hub.publish(ctx, h.authz.delegations, cat, now, frame)
}

func (h *draftCollabHandlers) writeMutationError(w http.ResponseWriter, ctx context.Context, draftID string, err error) {
	var staleErr *collab.StaleDraftRevisionError
	if errors.As(err, &staleErr) {
		WriteErrorWithDetails(w, http.StatusConflict, ErrCodeStaleDraftRevision, "stale draft revision", DraftStaleRevisionDetails{
			CurrentRev:    staleErr.CurrentRev,
			MissingDeltas: staleErr.MissingDeltas,
		})
		return
	}
	if errors.Is(err, collab.ErrHistoryPruned) {
		h.writeHistoryPrunedError(w, ctx, draftID)
		return
	}
	var patchErr *collab.PatchConflictError
	if errors.As(err, &patchErr) {
		code := patchErr.Code
		if code == "" {
			code = ErrCodePatchConflict
		}
		WriteErrorWithDetails(w, http.StatusConflict, code, patchErr.Message, DraftStaleRevisionDetails{
			CurrentRev: patchErr.CurrentRev,
		})
		return
	}
	switch {
	case errors.Is(err, collab.ErrNotFound):
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
	case errors.Is(err, collab.ErrIdempotencyConflict):
		WriteError(w, http.StatusConflict, ErrCodeIdempotencyConflict, "idempotency key reused with different payload")
	case errors.Is(err, collab.ErrInvalidDelta),
		errors.Is(err, collab.ErrInvalidUTF16Offset),
		errors.Is(err, collab.ErrSurrogateSplit):
		WriteError(w, http.StatusBadRequest, ErrCodeInvalidDelta, err.Error())
	case errors.Is(err, collab.ErrInvalidPatchOp):
		WriteError(w, http.StatusBadRequest, ErrCodeInvalidPatchOp, err.Error())
	default:
		writeInternalError(w)
	}
}

func (h *draftCollabHandlers) writeHistoryPrunedError(w http.ResponseWriter, ctx context.Context, draftID string) {
	if draftID != "" && h.collab != nil {
		if latest, err := h.collab.GetUserDraftByID(ctx, draftID); err == nil {
			WriteErrorWithDetails(w, http.StatusGone, ErrCodeHistoryPruned, "draft delta history pruned", buildHistoryPrunedDetails(latest))
			return
		}
	}
	WriteError(w, http.StatusGone, ErrCodeHistoryPruned, "draft delta history pruned")
}

func parseDeleteExpectedRev(w http.ResponseWriter, r *http.Request, currentRev uint64) (uint64, bool) {
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return 0, false
	}
	raw := strings.TrimSpace(query.Get("expected_rev"))
	if raw == "" {
		WriteErrorWithDetails(w, http.StatusConflict, ErrCodeStaleDraftRevision, "expected_rev is required for draft delete", DraftStaleRevisionDetails{
			CurrentRev: currentRev,
		})
		return 0, false
	}
	parsed, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid expected_rev")
		return 0, false
	}
	if parsed == 0 {
		WriteErrorWithDetails(w, http.StatusConflict, ErrCodeStaleDraftRevision, "stale draft revision", DraftStaleRevisionDetails{
			CurrentRev: currentRev,
		})
		return 0, false
	}
	return parsed, true
}

func buildDraftCollabResp(draft collab.UserDraft) DraftCollabResp {
	analysis := collab.AnalyzeWikiMarkdown(draft.ContentMarkdown, collab.PokaYokeOptions{})
	diags := analysis.Diagnostics
	if diags == nil {
		diags = []collab.PokaYokeDiagnostic{}
	}
	outline := collab.ExtractPrimitiveOutline(draft.ContentMarkdown)
	if outline == nil {
		outline = []collab.PrimitiveOutlineEntry{}
	}
	return DraftCollabResp{
		UserDraft:      draft,
		Diagnostics:    diags,
		Publishable:    analysis.Publishable,
		StateMachine:   analysis.StateMachine,
		SemanticDigest: analysis.SemanticDigest,
		Outline:        outline,
	}
}

func draftCollabRespFromResult(result collab.DraftMutationResult) DraftCollabResp {
	diags := result.Diagnostics
	if diags == nil {
		diags = []collab.PokaYokeDiagnostic{}
	}
	outline := result.Outline
	if outline == nil {
		outline = []collab.PrimitiveOutlineEntry{}
	}
	return DraftCollabResp{
		UserDraft:        result.Draft,
		Delta:            result.Delta,
		Diagnostics:      diags,
		Publishable:      result.Publishable,
		StateMachine:     result.StateMachine,
		SemanticDigest:   result.SemanticDigest,
		Outline:          outline,
		IdempotentReplay: result.IdempotentReplay,
	}
}

func buildHistoryPrunedDetails(draft collab.UserDraft) DraftHistoryPrunedDetails {
	analysis := collab.AnalyzeWikiMarkdown(draft.ContentMarkdown, collab.PokaYokeOptions{})
	diags := analysis.Diagnostics
	if diags == nil {
		diags = []collab.PokaYokeDiagnostic{}
	}
	outline := collab.ExtractPrimitiveOutline(draft.ContentMarkdown)
	if outline == nil {
		outline = []collab.PrimitiveOutlineEntry{}
	}
	return DraftHistoryPrunedDetails{
		DraftID:         draft.DraftID,
		DraftRev:        draft.DraftRev,
		ContentMarkdown: draft.ContentMarkdown,
		Summary:         draft.Summary,
		UpdatedAt:       draft.UpdatedAt,
		Diagnostics:     diags,
		Publishable:     analysis.Publishable,
		Outline:         outline,
	}
}
