package server

import (
	"errors"
	"net/http"
	"slices"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type graphServer struct {
	client      *ActorClient
	coordinator *EvalCoordinator
}

func newGraphHandlers(client *ActorClient) *graphServer {
	return &graphServer{client: client}
}

func (s *graphServer) handlePreview(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req domain.GraphPreviewReq
	if !decodeOrFail(w, r, &req, "entity_id") {
		return
	}
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	viewer, ok := previewViewer(snap.Catalog, principal, req.EntityID)
	if !ok {
		writeEntityNotFound(w)
		return
	}
	cost := newEvalCostMetrics()
	reader := s.coordinator.newPreviewReader(r.Context(), snap.Catalog, principal, viewer, cost)
	resp, err := domain.PreviewEntityGraphV2(reader, snap.Catalog, principal, viewer, req)
	if err != nil {
		writePreviewError(w, err)
		return
	}
	s.hydrateObservationMedia(resp.Observations)
	WriteJSON(w, http.StatusOK, resp)
}

func (s *graphServer) hydrateObservationMedia(observations []domain.GraphObservationNode) {
	if len(observations) == 0 || s.client == nil || s.client.observations == nil {
		return
	}
	for i := range observations {
		s.client.observations.hydrateObservationMedia(&observations[i])
	}
}

func writePreviewError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrEntityNotFound):
		writeEntityNotFound(w)
	case errors.Is(err, domain.ErrPermissionDenied):
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
	case errors.Is(err, domain.ErrSpaceNotFound):
		WriteError(w, http.StatusNotFound, "SPACE_NOT_FOUND", "space not found")
	case errors.Is(err, domain.ErrInvalidInput), errors.Is(err, domain.ErrInvalidSpacePath):
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid preview request")
	default:
		writeInternalError(w)
	}
}

func previewViewer(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID string,
) (string, bool) {
	if meta, ok := cat.EntityRegistry[entityID]; ok {
		owner := meta.OwnerSpacePath
		if owner == "" {
			return "", false
		}
		if _, exists := cat.Spaces[owner]; !exists {
			return "", false
		}
		readable, err := domain.CanCallerReadObject(cat, principal, owner, owner, meta.Visibility)
		if err != nil || !readable {
			return "", false
		}
		return owner, true
	}
	readable := readableFootprintSpaces(cat, principal, entityID)
	if len(readable) == 0 {
		return "", false
	}
	return readable[0], true
}

func readableFootprintSpaces(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID string,
) []string {
	entries := cat.EntityFootprints[entityID]
	out := make([]string, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if seen[entry.SpacePath] {
			continue
		}
		perm, err := domain.EffectivePermissions(cat, principal, entry.SpacePath)
		if err != nil || !perm.Has(domain.PermRead) {
			continue
		}
		seen[entry.SpacePath] = true
		out = append(out, entry.SpacePath)
	}
	slices.Sort(out)
	return out
}

func writeEntityNotFound(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "ENTITY_NOT_FOUND", "entity not found")
}
