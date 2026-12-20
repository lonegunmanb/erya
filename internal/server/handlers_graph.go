package server

import (
	"errors"
	"net/http"
	"slices"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type graphServer struct {
	client *ActorClient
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
	readable := readableFootprintSpaces(snap.Catalog, principal, req.EntityID)
	if len(readable) == 0 {
		writeEntityNotFound(w)
		return
	}
	spaces, ok := s.queryReadableSpaces(w, r, readable)
	if !ok {
		return
	}
	resp, err := domain.PreviewEntityGraph(snap.Catalog, spaces, principal, req)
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

func (s *graphServer) queryReadableSpaces(
	w http.ResponseWriter,
	r *http.Request,
	readable []string,
) (map[string]domain.SpaceState, bool) {
	spaces := make(map[string]domain.SpaceState, len(readable))
	for _, path := range readable {
		resp, err := s.client.QuerySpace(r.Context(), path, space.QuerySpaceReq{
			SpacePath: path,
			Kind:      space.QueryRawState,
		})
		if err != nil {
			writeInternalError(w)
			return nil, false
		}
		if resp.State != nil {
			spaces[path] = *resp.State
		}
	}
	return spaces, true
}
