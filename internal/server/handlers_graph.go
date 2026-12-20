package server

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

func (s *spaceServer) handlePreviewEntityGraph(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req domain.GraphPreviewReq
	if !decodeOrFail(w, r, &req, "entity_id") {
		return
	}
	snapshot, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{})
	if err != nil {
		writeInternalError(w)
		return
	}
	readable := readableFootprintSpaces(snapshot.Catalog, principal, req.EntityID)
	if len(readable) == 0 {
		writeEntityNotFound(w)
		return
	}
	states, err := s.readableSpaceStates(r.Context(), snapshot.Catalog, readable)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp, err := domain.PreviewEntityGraph(snapshot.Catalog, states, principal, req)
	if err != nil {
		if errors.Is(err, domain.ErrEntityNotFound) {
			writeEntityNotFound(w)
			return
		}
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func readableFootprintSpaces(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID string,
) []string {
	readable := make([]string, 0)
	for _, entry := range cat.EntityFootprints[entityID] {
		if !callerCanRead(cat, principal, entry.SpacePath) {
			continue
		}
		if !slices.Contains(readable, entry.SpacePath) {
			readable = append(readable, entry.SpacePath)
		}
	}
	slices.Sort(readable)
	return readable
}

func (s *spaceServer) readableSpaceStates(
	ctx context.Context,
	cat domain.CatalogState,
	spacePaths []string,
) (map[string]domain.SpaceState, error) {
	states := make(map[string]domain.SpaceState, len(spacePaths))
	for _, path := range spacePaths {
		ancestors, err := s.client.CollectAncestorOntologies(ctx, cat, path)
		if err != nil {
			return nil, err
		}
		resp, err := s.client.QuerySpace(ctx, space.QuerySpaceReq{
			SpacePath:          path,
			Kind:               space.QueryPreviewState,
			AncestorOntologies: ancestors,
		})
		if err != nil {
			return nil, err
		}
		if resp.State == nil {
			continue
		}
		states[path] = *resp.State
	}
	return states, nil
}

func writeEntityNotFound(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "ENTITY_NOT_FOUND", "entity not found in any readable space")
}
