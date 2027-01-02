package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const errCodeObservationNotFound = "OBSERVATION_NOT_FOUND"

type spaceObservationsRequest struct {
	SpacePath      string               `json:"space_path"`
	Observations   []domain.Observation `json:"observations"`
	IdempotencyKey string               `json:"idempotency_key"`
}

func decodeSpaceObservationsRequest(w http.ResponseWriter, r *http.Request) (spaceObservationsRequest, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return spaceObservationsRequest{}, false
	}
	if len(body) > maxRequestBodyBytes {
		WriteError(w, http.StatusRequestEntityTooLarge, ErrCodePayloadTooLarge, "request body too large")
		return spaceObservationsRequest{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return spaceObservationsRequest{}, false
	}
	for key := range fields {
		switch key {
		case "space_path", "observations", "idempotency_key":
		default:
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "unknown field "+key)
			return spaceObservationsRequest{}, false
		}
	}
	for _, key := range []string{"space_path", "observations", "idempotency_key"} {
		raw, ok := fields[key]
		if !ok {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "missing required field "+key)
			return spaceObservationsRequest{}, false
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "field "+key+" must not be null")
			return spaceObservationsRequest{}, false
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var req spaceObservationsRequest
	if err := decoder.Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return spaceObservationsRequest{}, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid request body")
		return spaceObservationsRequest{}, false
	}
	return req, true
}

func (s *spaceServer) handleAppendObservations(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	authCtx, _ := AuthContextFromContext(r.Context())
	if authCtx.Delegation != nil {
		principal = authCtx.EffectiveActorPrincipal()
	}
	req, ok := decodeSpaceObservationsRequest(w, r)
	if !ok {
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "idempotency_key must not be blank")
		return
	}
	if len(req.Observations) == 0 {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "observations must not be empty")
		return
	}
	if err := validateDelegationObservationAppend(r, authCtx.Delegation, norm); err != nil {
		writeDelegationForbidden(w)
		return
	}
	observations, invalidReason := normalizeObservationAppendInput(
		norm, principal, authCtx.Delegation != nil, req.Observations,
	)
	if invalidReason != "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", invalidReason)
		return
	}
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	ontos, err := s.collectOntologies(r.Context(), snap.Catalog, principal, norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp, err := s.client.AppendObservations(r.Context(), norm, space.AppendObservationsReq{
		SpacePath:          norm,
		Catalog:            snap.Catalog,
		AncestorOntologies: ontos,
		Principal:          principal,
		Summary:            "observations:" + strings.TrimSpace(req.IdempotencyKey),
		Mutation:           domain.WriteMutation{Observations: observations},
		IdempotencyKey:     strings.TrimSpace(req.IdempotencyKey),
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	status := http.StatusOK
	if resp.Result.Outcome == domain.OutcomeQueuedForReview {
		status = http.StatusAccepted
	}
	WriteJSON(w, status, resp)
}

func validateDelegationObservationAppend(
	r *http.Request,
	cred *collab.DelegationCredential,
	spacePath string,
) error {
	if cred == nil {
		return nil
	}
	if cred.DraftID != "" {
		return errDelegationSpaceScope
	}
	if err := enforceDelegationSpaceScope(r, spacePath, string(collab.DelegationScopeObservationWrite)); err != nil {
		return err
	}
	if !cred.CoversWriteSpace(spacePath) {
		return errDelegationSpaceScope
	}
	return nil
}

func normalizeObservationAppendInput(
	norm string,
	principal protocol.CallerPrincipal,
	delegated bool,
	input []domain.Observation,
) ([]domain.Observation, string) {
	observations := make([]domain.Observation, len(input))
	for i, obs := range input {
		if strings.TrimSpace(obs.SpacePath) == "" {
			obs.SpacePath = norm
		} else {
			obsNorm, normErr := domain.NormalizeSpacePath(obs.SpacePath)
			if normErr != nil || obsNorm != norm {
				return nil, "observation space_path must match request space_path"
			}
			obs.SpacePath = norm
		}
		if delegated {
			explicitAuthor := strings.TrimSpace(string(obs.Author.Kind)) != "" || strings.TrimSpace(obs.Author.IdentityID) != ""
			if explicitAuthor && !sameCallerPrincipal(obs.Author, principal) {
				return nil, "observation author must match the authenticated caller"
			}
			obs.Author = principal
		} else if strings.TrimSpace(string(obs.Author.Kind)) == "" || strings.TrimSpace(obs.Author.IdentityID) == "" {
			obs.Author = principal
		}
		if err := domain.ValidateObservationPayload(obs); err != nil {
			return nil, "invalid observation payload"
		}
		observations[i] = obs
	}
	return observations, ""
}

func (s *spaceServer) handleGetObservation(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	authCtx, _ := AuthContextFromContext(r.Context())
	if authCtx.Delegation != nil {
		principal = authCtx.EffectiveActorPrincipal()
	}
	obsID, err := url.PathUnescape(chi.URLParam(r, "obsID"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid observation id")
		return
	}
	obsID = strings.TrimSpace(obsID)
	if obsID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "observation id is required")
		return
	}
	rawSpace := strings.TrimSpace(r.URL.Query().Get("space_path"))
	if rawSpace == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "space_path is required")
		return
	}
	norm, err := domain.NormalizeSpacePath(rawSpace)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return
	}
	if authCtx.Delegation != nil {
		if err := enforceDelegationObservationReadScope(r, authCtx.Delegation, norm); err != nil {
			writeDelegationForbidden(w)
			return
		}
	}
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	if _, exists := snap.Catalog.Spaces[norm]; !exists {
		WriteError(w, http.StatusNotFound, ErrCodeSpaceNotFound, "space not found")
		return
	}
	allowed, denied, err := domain.AllowedSearchScope(snap.Catalog, principal)
	if err != nil || !domain.MatchSearchScope(norm, allowed, denied) {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "read permission required")
		return
	}
	resp, err := s.client.GetObservation(r.Context(), norm, obsID)
	if err != nil {
		writeInternalError(w)
		return
	}
	if resp == nil || !resp.Found || resp.Observation == nil {
		WriteError(w, http.StatusNotFound, errCodeObservationNotFound, "observation not found")
		return
	}
	obs := *resp.Observation
	if strings.TrimSpace(obs.SpacePath) != "" {
		obsNorm, normErr := domain.NormalizeSpacePath(obs.SpacePath)
		if normErr != nil || obsNorm != norm {
			WriteError(w, http.StatusNotFound, errCodeObservationNotFound, "observation not found")
			return
		}
	}
	WriteJSON(w, http.StatusOK, obs)
}

func enforceDelegationObservationReadScope(
	r *http.Request,
	cred *collab.DelegationCredential,
	spacePath string,
) error {
	if cred == nil {
		return errDelegationSpaceScope
	}
	if cred.DraftID != "" {
		return errDelegationSpaceScope
	}
	prefixes := make([]string, 0)
	if cred.HasScope(collab.DelegationScopeDraftRead) {
		prefixes = append(prefixes, cred.EffectiveReadSpacePrefixes()...)
	}
	if cred.HasScope(collab.DelegationScopeObservationWrite) {
		prefixes = append(prefixes, cred.EffectiveWriteSpacePrefixes()...)
	}
	if len(prefixes) == 0 {
		return errDelegationSpaceScope
	}
	if !spacePathCoveredByAnyDelegationPrefix(normalizeDelegationFilterPrefixes(prefixes), spacePath) {
		return errDelegationSpaceScope
	}
	return nil
}

func sameCallerPrincipal(a, b protocol.CallerPrincipal) bool {
	return a.Kind == b.Kind && a.IdentityID == b.IdentityID &&
		a.OnBehalfOfUser == b.OnBehalfOfUser && a.BatchID == b.BatchID
}
