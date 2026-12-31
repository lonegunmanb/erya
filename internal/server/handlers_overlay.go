package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
)

type overlayHandlers struct {
	service *OverlayService
}

func newOverlayHandlers(service *OverlayService) *overlayHandlers {
	return &overlayHandlers{service: service}
}

func registerOverlayRoutes(r chi.Router, h *overlayHandlers) {
	r.Group(func(r chi.Router) {
		r.Use(h.requireOverlayStore)
		r.Post("/overlays", h.handleCreateOverlay)
		r.Get("/overlays", h.handleListOverlays)
		r.Get("/overlays/{overlayID}", h.handleGetOverlay)
		r.Patch("/overlays/{overlayID}/description", h.handleUpdateDescription)
		r.Put("/overlays/{overlayID}/working", h.handlePutWorking)
		r.Delete("/overlays/{overlayID}/working", h.handleDeleteWorking)
		r.Post("/overlays/{overlayID}/checkpoint", h.handleCheckpoint)
		r.Post("/overlays/{overlayID}/items:batch", h.handleBatchImport)
		r.Get("/overlays/{overlayID}/items", h.handleListOverlayItems)
		r.Get("/overlays/{overlayID}/revisions", h.handleListRevisions)
		r.Get("/overlays/{overlayID}/diff", h.handleDiffRevisions)
		r.Post("/overlays/{overlayID}/rollback", h.handleRollback)
		r.Post("/overlays/{overlayID}/submit-review", h.handleSubmitReview)
		r.Post("/overlays/{overlayID}/apply", h.handleApplyOverlay)
		r.Post("/overlays/{overlayID}/discard", h.handleDiscard)
		r.Get("/overlays/{overlayID}/comments", h.handleListOverlayComments)
		r.Post("/overlays/{overlayID}/comments", h.handleAddOverlayComment)
		r.Post("/overlays/{overlayID}/comments/{commentID}/resolve", h.handleResolveOverlayComment)
		r.Post("/overlays/{overlayID}/eval", h.handleOverlayEval)
		r.Get("/overlays/{overlayID}/graph-diff", h.handleOverlayGraphDiff)
		r.Get("/overlays/{overlayID}/entities/{entityID}", h.handleOverlayEntityRead)
	})
}

func (h *overlayHandlers) requireOverlayStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.service == nil || h.service.requireStore() != nil {
			WriteError(w, http.StatusServiceUnavailable, ErrCodeOverlayStoreUnavailable, "overlay store unavailable")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type overlayCreateReq struct {
	IdempotencyKey      string `json:"idempotency_key"`
	SpacePath           string `json:"space_path"`
	Title               string `json:"title"`
	DescriptionMarkdown string `json:"description_markdown"`
}

type overlayDescriptionReq struct {
	ExpectedDescriptionVersion uint64 `json:"expected_description_version"`
	DescriptionMarkdown        string `json:"description_markdown"`
}

type overlayWorkingReq struct {
	Ops []domain.OverlayItemOp `json:"ops"`
}

type overlayCheckpointReq struct {
	ExpectedOverlayRev uint64 `json:"expected_overlay_rev"`
	Summary            string `json:"summary"`
}

type overlayBatchReq struct {
	Items              []domain.OverlayItem `json:"items"`
	StageOnly          bool                 `json:"stage_only"`
	ExpectedOverlayRev uint64               `json:"expected_overlay_rev"`
	Summary            string               `json:"summary"`
}

type overlayRollbackReq struct {
	TargetRev          uint64 `json:"target_rev"`
	ExpectedOverlayRev uint64 `json:"expected_overlay_rev"`
	Summary            string `json:"summary"`
}

type overlaySubmitReviewReq struct {
	ExpectedOverlayRev uint64 `json:"expected_overlay_rev"`
}

type overlayCommentAddReq struct {
	SpacePath       string                   `json:"space_path"`
	TargetKind      collab.CommentTargetKind `json:"target_kind"`
	ParentCommentID string                   `json:"parent_comment_id"`
	AnchorRef       string                   `json:"anchor_ref"`
	Body            string                   `json:"body"`
}

type overlayCommentResolveReq struct {
	SpacePath  string                   `json:"space_path"`
	TargetKind collab.CommentTargetKind `json:"target_kind"`
	Resolved   bool                     `json:"resolved"`
}

func writeOverlayFailure(w http.ResponseWriter, err *overlayError) {
	if err == nil {
		return
	}
	if err.Status == 0 || (err.Status >= http.StatusInternalServerError && (err.Code == "" || err.Code == "INTERNAL_ERROR")) {
		writeInternalError(w)
		return
	}
	if err.Details != nil {
		WriteErrorWithDetails(w, err.Status, err.Code, err.Message, err.Details)
		return
	}
	WriteError(w, err.Status, err.Code, err.Message)
}

func readOverlayJSON(w http.ResponseWriter, r *http.Request) ([]byte, map[string]json.RawMessage, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			WriteError(w, http.StatusRequestEntityTooLarge, ErrCodePayloadTooLarge, "request body exceeds 4 MiB; split the batch")
			return nil, nil, false
		}
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return nil, nil, false
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return body, map[string]json.RawMessage{}, true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return nil, nil, false
	}
	return body, fields, true
}

func requireOverlayFields(w http.ResponseWriter, fields map[string]json.RawMessage, required ...string) bool {
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "missing required field "+name)
			return false
		}
	}
	return true
}

func unmarshalOverlayBody(w http.ResponseWriter, body []byte, dst any) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	if err := json.Unmarshal(body, dst); err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return false
	}
	return true
}

func (h *overlayHandlers) handleCreateOverlay(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "space_path", "title") {
		return
	}
	var req overlayCreateReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	detail, created, oerr := h.service.CreateOverlay(r.Context(), authCtx, principal, overlayCreateRequest(req))
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	WriteJSON(w, status, detail)
}

func parseOverlayStatusFilter(raw []string) ([]domain.OverlayStatus, bool) {
	statuses := make([]domain.OverlayStatus, 0, len(raw))
	for _, value := range raw {
		for _, part := range strings.Split(value, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			status := domain.OverlayStatus(strings.ToUpper(trimmed))
			switch status {
			case domain.OverlayDraft, domain.OverlayPendingReview, domain.OverlayApplied, domain.OverlayDiscarded:
				statuses = append(statuses, status)
			default:
				return nil, false
			}
		}
	}
	return statuses, true
}

func (h *overlayHandlers) handleListOverlays(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query string")
		return
	}
	spaceFilter := query.Get("space_path")
	if strings.TrimSpace(spaceFilter) == "" {
		spaceFilter = query.Get("space")
	}
	statusFilter, valid := parseOverlayStatusFilter(query["status"])
	if !valid {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid overlay status filter")
		return
	}
	details, oerr := h.service.ListOverlays(r.Context(), authCtx, principal, spaceFilter, statusFilter)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	if details == nil {
		details = []OverlayDetail{}
	}
	WriteJSON(w, http.StatusOK, details)
}

func (h *overlayHandlers) handleGetOverlay(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	detail, oerr := h.service.GetOverlay(r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"))
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, detail)
}

func (h *overlayHandlers) handleUpdateDescription(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "expected_description_version", "description_markdown") {
		return
	}
	var req overlayDescriptionReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	detail, oerr := h.service.UpdateDescription(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"),
		req.ExpectedDescriptionVersion, req.DescriptionMarkdown,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, detail)
}

func (h *overlayHandlers) handlePutWorking(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "ops") {
		return
	}
	var req overlayWorkingReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	staged, oerr := h.service.StageWorking(r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"), req.Ops)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]int{"staged": staged})
}

func (h *overlayHandlers) handleDeleteWorking(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	if oerr := h.service.ClearWorking(r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID")); oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *overlayHandlers) handleCheckpoint(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "expected_overlay_rev") {
		return
	}
	var req overlayCheckpointReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	revision, oerr := h.service.Checkpoint(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"),
		req.ExpectedOverlayRev, req.Summary,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusCreated, revision)
}

func (h *overlayHandlers) handleBatchImport(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "items") {
		return
	}
	var req overlayBatchReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	if !req.StageOnly {
		if !requireOverlayFields(w, fields, "expected_overlay_rev") {
			return
		}
	}
	revision, staged, oerr := h.service.BatchImport(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"),
		req.Items, req.StageOnly, req.ExpectedOverlayRev, req.Summary,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	if req.StageOnly {
		WriteJSON(w, http.StatusOK, map[string]int{"staged": staged})
		return
	}
	WriteJSON(w, http.StatusCreated, revision)
}

func (h *overlayHandlers) handleListRevisions(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	revisions, oerr := h.service.ListRevisions(r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"))
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, revisions)
}

func (h *overlayHandlers) handleDiffRevisions(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query string")
		return
	}
	fromRev, err := strconv.ParseUint(query.Get("from_rev"), 10, 64)
	if err != nil || fromRev == 0 {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid from_rev")
		return
	}
	toRev, err := strconv.ParseUint(query.Get("to_rev"), 10, 64)
	if err != nil || toRev == 0 {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid to_rev")
		return
	}
	diff, oerr := h.service.DiffRevisions(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"), fromRev, toRev,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, diff)
}

func (h *overlayHandlers) handleRollback(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "target_rev", "expected_overlay_rev") {
		return
	}
	var req overlayRollbackReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	revision, oerr := h.service.Rollback(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"),
		req.ExpectedOverlayRev, req.TargetRev, req.Summary,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusCreated, revision)
}

func (h *overlayHandlers) handleSubmitReview(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, _, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	var req overlaySubmitReviewReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	detail, oerr := h.service.SubmitReview(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"), req.ExpectedOverlayRev,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, detail)
}

func (h *overlayHandlers) handleApplyOverlay(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "expected_overlay_rev") {
		return
	}
	var req overlayApplyReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	resp, oerr := h.service.ApplyOverlay(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"),
		req.ExpectedOverlayRev, req.OperationID, req.ApplySummary,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (h *overlayHandlers) handleDiscard(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	detail, oerr := h.service.Discard(r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"))
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, detail)
}

func (h *overlayHandlers) handleListOverlayComments(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	comments, oerr := h.service.ListComments(r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"))
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, CommentsResp{Comments: comments})
}

func (h *overlayHandlers) handleAddOverlayComment(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, fields, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	if !requireOverlayFields(w, fields, "body") {
		return
	}
	var req overlayCommentAddReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	if req.TargetKind != "" && req.TargetKind != collab.CommentTargetOverlay {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "overlay comment target_kind must be OVERLAY")
		return
	}
	comment, oerr := h.service.AddComment(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"),
		req.Body, req.ParentCommentID, req.AnchorRef,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusCreated, comment)
}

func (h *overlayHandlers) handleResolveOverlayComment(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	body, _, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	var req overlayCommentResolveReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	if req.TargetKind != "" && req.TargetKind != collab.CommentTargetOverlay {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "overlay comment target_kind must be OVERLAY")
		return
	}
	updated, oerr := h.service.ResolveComment(
		r.Context(), authCtx, principal, resolveRouteParam(r, "overlayID"),
		resolveRouteParam(r, "commentID"), req.Resolved,
	)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}
