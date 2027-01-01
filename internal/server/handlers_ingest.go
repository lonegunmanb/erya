package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/ingest"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	// ErrCodeNibUnavailable reports that no ingest dispatcher is configured.
	ErrCodeNibUnavailable = "NIB_UNAVAILABLE"
	// ErrCodeForbiddenExternalURL reports an external URL rejected before dispatch.
	ErrCodeForbiddenExternalURL = "FORBIDDEN_EXTERNAL_URL"

	ingestMaxSources        = 20
	ingestTaskIDRandomBytes = 8
	ingestTaskIDHashBytes   = 16
)

type ingestHandlers struct {
	client     *ActorClient
	dispatcher ingest.IngestDispatcher
	blobs      blob.BlobStore
}

func newIngestHandlers(
	client *ActorClient,
	dispatcher ingest.IngestDispatcher,
	blobs blob.BlobStore,
) *ingestHandlers {
	return &ingestHandlers{client: client, dispatcher: dispatcher, blobs: blobs}
}

func registerIngestRoutes(r chi.Router, h *ingestHandlers) {
	r.Post("/overlays/ingest", h.handleSubmitIngest)
	r.Get("/overlays/ingest/{taskID}", h.handleIngestStatus)
	r.Post("/overlays/ingest/{taskID}/cancel", h.handleCancelIngest)
}

type ingestSourceReq struct {
	SourceID    string `json:"source_id"`
	BlobID      string `json:"blob_id"`
	Filename    string `json:"filename"`
	ExternalURL string `json:"external_url"`
}

// ingestSubmitReq intentionally has no client task_id field. The server derives
// the worker evidence namespace from the normalized space and final key so
// distinct ingest jobs cannot alias compiler observation IDs.
type ingestSubmitReq struct {
	SpacePath      string            `json:"space_path"`
	BatchTitle     string            `json:"batch_title"`
	Mode           ingest.IngestMode `json:"mode"`
	Sources        []ingestSourceReq `json:"sources"`
	IdempotencyKey string            `json:"idempotency_key"`
}

type ingestSubmitResp struct {
	TaskID         string `json:"task_id"`
	SpacePath      string `json:"space_path"`
	IdempotencyKey string `json:"idempotency_key"`
	Status         string `json:"status"`
}

// ingestCaller resolves the caller and rejects every delegated credential
// form, including bearer auth combined with X-Erya-Delegation-Token.
func ingestCaller(w http.ResponseWriter, r *http.Request) (protocol.CallerPrincipal, bool) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return protocol.CallerPrincipal{}, false
	}
	if authCtx.Delegation != nil || authCtx.DelegationTokenPresent {
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "delegation credentials are not permitted for ingest routes")
		return protocol.CallerPrincipal{}, false
	}
	return principal, true
}

func (h *ingestHandlers) requireDispatcher(w http.ResponseWriter) bool {
	if h == nil || h.dispatcher == nil {
		WriteError(w, http.StatusServiceUnavailable, ErrCodeNibUnavailable, "nib ingest dispatcher is unavailable")
		return false
	}
	return true
}

func (h *ingestHandlers) catalogSnapshot(
	ctx context.Context,
	principal protocol.CallerPrincipal,
) (domain.CatalogState, bool) {
	if h.client == nil {
		return domain.CatalogState{}, false
	}
	snap, err := h.client.GetCatalogSnapshotPreservingArchived(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		return domain.CatalogState{}, false
	}
	return snap.Catalog, true
}

func (h *ingestHandlers) handleSubmitIngest(w http.ResponseWriter, r *http.Request) {
	principal, ok := ingestCaller(w, r)
	if !ok {
		return
	}
	if !h.requireDispatcher(w) {
		return
	}
	body, _, ok := readOverlayJSON(w, r)
	if !ok {
		return
	}
	var req ingestSubmitReq
	if !unmarshalOverlayBody(w, body, &req) {
		return
	}
	spec, ok := h.prepareSubmitSpec(w, r, principal, req)
	if !ok {
		return
	}
	handle, submitErr := h.dispatcher.SubmitIngest(r.Context(), spec)
	if submitErr != nil {
		writeIngestDispatcherError(w, submitErr)
		return
	}
	resultTaskID := strings.TrimSpace(handle.TaskID)
	if resultTaskID == "" {
		resultTaskID = spec.TaskID
	}
	WriteJSON(w, http.StatusAccepted, ingestSubmitResp{
		TaskID:         resultTaskID,
		SpacePath:      spec.SpacePath,
		IdempotencyKey: spec.IdempotencyKey,
		Status:         "QUEUED",
	})
}

func (h *ingestHandlers) prepareSubmitSpec(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
	req ingestSubmitReq,
) (ingest.IngestTaskSpec, bool) {
	spacePath, err := domain.NormalizeSpacePath(strings.TrimSpace(req.SpacePath))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid space_path")
		return ingest.IngestTaskSpec{}, false
	}
	cat, ok := h.catalogSnapshot(r.Context(), principal)
	if !ok {
		writeInternalError(w)
		return ingest.IngestTaskSpec{}, false
	}
	node, exists := cat.Spaces[spacePath]
	if !exists {
		WriteError(w, http.StatusNotFound, ErrCodeSpaceNotFound, "space not found")
		return ingest.IngestTaskSpec{}, false
	}
	if node.Archived {
		WriteError(w, http.StatusConflict, ErrCodeSpaceArchived, "space is archived")
		return ingest.IngestTaskSpec{}, false
	}
	ownerUserID, ok := resolveIngestOwner(principal)
	if !ok {
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "agent ingest requires an attributed owner user")
		return ingest.IngestTaskSpec{}, false
	}
	if !authorizeIngestWrite(w, cat, principal, spacePath) {
		return ingest.IngestTaskSpec{}, false
	}
	sources, ok := h.validateIngestSources(w, r, cat, principal, spacePath, req.Sources)
	if !ok {
		return ingest.IngestTaskSpec{}, false
	}
	explicitKey := req.IdempotencyKey
	taskID := ""
	if explicitKey == "" {
		generated, genErr := newIngestTaskID()
		if genErr != nil {
			writeInternalError(w)
			return ingest.IngestTaskSpec{}, false
		}
		taskID = generated
	} else {
		taskID = ingestTaskIDFor(spacePath, explicitKey)
	}
	spec, normErr := ingest.IngestTaskSpec{
		TaskID:          taskID,
		SpacePath:       spacePath,
		BatchTitle:      strings.TrimSpace(req.BatchTitle),
		Mode:            req.Mode,
		Sources:         sources,
		AuthorPrincipal: principal,
		OwnerUserID:     ownerUserID,
		IdempotencyKey:  explicitKey,
	}.Normalize()
	if normErr != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid ingest request")
		return ingest.IngestTaskSpec{}, false
	}
	if keyErr := domain.ValidateOverlayIdempotencyKey(spec.IdempotencyKey); keyErr != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid idempotency_key")
		return ingest.IngestTaskSpec{}, false
	}
	if !authorizeIngestWorker(w, cat, ownerUserID, spacePath) {
		return ingest.IngestTaskSpec{}, false
	}
	return spec, true
}

func authorizeIngestWrite(
	w http.ResponseWriter,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
) bool {
	perm, permErr := domain.EffectivePermissions(cat, principal, spacePath)
	if permErr != nil || !perm.Has(domain.PermWrite) {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
		return false
	}
	if principal.Kind == protocol.PrincipalAgent {
		mode, modeErr := domain.EffectiveAgentMode(cat, spacePath)
		if modeErr != nil || mode == domain.AgentModeReadOnly {
			WriteError(w, http.StatusForbidden, ErrCodeAgentModeReadOnly, "agent writes are forbidden in read-only spaces")
			return false
		}
	}
	return true
}

func resolveIngestOwner(principal protocol.CallerPrincipal) (string, bool) {
	switch principal.Kind {
	case protocol.PrincipalUser:
		identity := strings.TrimSpace(principal.IdentityID)
		if identity == "" {
			return "", false
		}
		return identity, true
	case protocol.PrincipalAgent:
		owner := strings.TrimSpace(principal.OnBehalfOfUser)
		if owner == "" {
			return "", false
		}
		return owner, true
	default:
		return "", false
	}
}

// authorizeIngestWorker preflights the fixed agent:erya-ingest worker with the
// resolved owner so the REST API never accepts work that the mandatory worker
// is forbidden to perform under the current space policy.
func authorizeIngestWorker(
	w http.ResponseWriter,
	cat domain.CatalogState,
	ownerUserID, spacePath string,
) bool {
	worker := protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     ingest.IngestAgentID,
		OnBehalfOfUser: ownerUserID,
	}
	mode, modeErr := domain.EffectiveAgentMode(cat, spacePath)
	if modeErr != nil || mode == domain.AgentModeReadOnly {
		WriteError(w, http.StatusForbidden, ErrCodeAgentModeReadOnly, "agent writes are forbidden in read-only spaces")
		return false
	}
	perm, permErr := domain.EffectivePermissions(cat, worker, spacePath)
	if permErr != nil || !perm.Has(domain.PermRead) || !perm.Has(domain.PermWrite) {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
		return false
	}
	return true
}

func (h *ingestHandlers) validateIngestSources(
	w http.ResponseWriter,
	r *http.Request,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
	inputs []ingestSourceReq,
) ([]ingest.IngestSource, bool) {
	if len(inputs) == 0 || len(inputs) > ingestMaxSources {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "sources must contain between 1 and 20 items")
		return nil, false
	}
	sources := make([]ingest.IngestSource, 0, len(inputs))
	for i, input := range inputs {
		sourceID := strings.TrimSpace(input.SourceID)
		if sourceID == "" {
			sourceID = fmt.Sprintf("source-%d", i+1)
		}
		blobID := strings.TrimSpace(input.BlobID)
		filename := strings.TrimSpace(input.Filename)
		rawURL := input.ExternalURL
		hasBlob := blobID != "" || filename != ""
		hasURL := rawURL != ""
		if hasBlob == hasURL {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "each source must set exactly one of blob_id+filename or external_url")
			return nil, false
		}
		if hasBlob {
			if blobID == "" || filename == "" {
				WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "blob sources require both blob_id and filename")
				return nil, false
			}
			if !h.validateIngestBlob(w, r, cat, principal, spacePath, blobID) {
				return nil, false
			}
			sources = append(sources, ingest.IngestSource{
				SourceID: sourceID,
				BlobID:   blobID,
				Filename: filename,
			})
			continue
		}
		if _, _, err := ingest.ValidateExternalURL(r.Context(), rawURL, nil); err != nil {
			WriteError(w, http.StatusBadRequest, ErrCodeForbiddenExternalURL, "external URL is not allowed")
			return nil, false
		}
		sources = append(sources, ingest.IngestSource{
			SourceID:    sourceID,
			ExternalURL: rawURL,
		})
	}
	return sources, true
}

func (h *ingestHandlers) validateIngestBlob(
	w http.ResponseWriter,
	r *http.Request,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath, blobID string,
) bool {
	if h.blobs == nil {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "attachment not found")
		return false
	}
	meta, err := h.blobs.Stat(r.Context(), blobID)
	if err != nil {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "attachment not found")
		return false
	}
	readable, err := domain.CanCallerReadObject(cat, principal, meta.SpacePath, meta.SpacePath, meta.Visibility)
	if err != nil || !readable {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "attachment not found")
		return false
	}
	if meta.SpacePath != spacePath {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "attachment belongs to a different space")
		return false
	}
	return true
}

func (h *ingestHandlers) handleIngestStatus(w http.ResponseWriter, r *http.Request) {
	principal, ok := ingestCaller(w, r)
	if !ok {
		return
	}
	if !h.requireDispatcher(w) {
		return
	}
	taskID := strings.TrimSpace(resolveRouteParam(r, "taskID"))
	if taskID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "task_id is required")
		return
	}
	status, err := h.dispatcher.GetIngestStatus(r.Context(), taskID)
	if err != nil {
		writeIngestDispatcherError(w, err)
		return
	}
	if !h.canReadIngestTask(r.Context(), principal, status.SpacePath) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "ingest task not found")
		return
	}
	WriteJSON(w, http.StatusOK, status)
}

func (h *ingestHandlers) handleCancelIngest(w http.ResponseWriter, r *http.Request) {
	principal, ok := ingestCaller(w, r)
	if !ok {
		return
	}
	if !h.requireDispatcher(w) {
		return
	}
	taskID := strings.TrimSpace(resolveRouteParam(r, "taskID"))
	if taskID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "task_id is required")
		return
	}
	status, err := h.dispatcher.GetIngestStatus(r.Context(), taskID)
	if err != nil {
		writeIngestDispatcherError(w, err)
		return
	}
	cat, ok := h.catalogSnapshot(r.Context(), principal)
	if !ok {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "ingest task not found")
		return
	}
	perm, permErr := domain.EffectivePermissions(cat, principal, status.SpacePath)
	if permErr != nil || !perm.Has(domain.PermRead) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "ingest task not found")
		return
	}
	if !sameIngestPrincipal(status.AuthorPrincipal, principal) && !perm.Has(domain.PermGovern) {
		WriteError(w, http.StatusForbidden, ErrCodeForbidden, "only the initiator or a space governor may cancel an ingest task")
		return
	}
	if cancelErr := h.dispatcher.CancelIngest(r.Context(), taskID); cancelErr != nil {
		writeIngestDispatcherError(w, cancelErr)
		return
	}
	if updated, statusErr := h.dispatcher.GetIngestStatus(r.Context(), taskID); statusErr == nil {
		WriteJSON(w, http.StatusOK, updated)
		return
	}
	WriteJSON(w, http.StatusOK, status)
}

func (h *ingestHandlers) canReadIngestTask(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	spacePath string,
) bool {
	cat, ok := h.catalogSnapshot(ctx, principal)
	if !ok {
		return false
	}
	perm, err := domain.EffectivePermissions(cat, principal, spacePath)
	return err == nil && perm.Has(domain.PermRead)
}

func sameIngestPrincipal(a, b protocol.CallerPrincipal) bool {
	return a.Kind == b.Kind && a.IdentityID == b.IdentityID && a.OnBehalfOfUser == b.OnBehalfOfUser
}

func newIngestTaskID() (string, error) {
	buf := make([]byte, ingestTaskIDRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "ingest_" + hex.EncodeToString(buf), nil
}

// ingestTaskIDFor derives a stable worker evidence namespace from the
// normalized space and validated explicit idempotency key so identical retries
// reconcile while distinct jobs never share compiler observation IDs.
func ingestTaskIDFor(spacePath, idempotencyKey string) string {
	sum := sha256.Sum256([]byte(spacePath + "\x00" + idempotencyKey))
	return "ingest_" + hex.EncodeToString(sum[:ingestTaskIDHashBytes])
}

func writeIngestDispatcherError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ingest.ErrIngestTaskNotFound):
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "ingest task not found")
	case errors.Is(err, ingest.ErrIngestIdempotencyConflict), errors.Is(err, domain.ErrConflictingID):
		WriteError(w, http.StatusConflict, "CONFLICT", "ingest idempotency key conflict")
	case errors.Is(err, domain.ErrInvalidInput):
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid ingest request")
	default:
		writeInternalError(w)
	}
}
