package server

import (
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

func (s *graphServer) handlePreviewEntityGraph(w http.ResponseWriter, r *http.Request) {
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
		WriteError(w, http.StatusNotFound, "ENTITY_NOT_FOUND", "entity not found in any readable space")
		return
	}
	states, ok := s.readableStates(w, r, readable)
	if !ok {
		return
	}
	resp, err := domain.PreviewEntityGraph(snap.Catalog, states, principal, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func readableFootprintSpaces(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID string,
) []string {
	seen := make(map[string]bool)
	for _, fp := range cat.EntityFootprints[entityID] {
		perm, err := domain.EffectivePermissions(cat, principal, fp.SpacePath)
		if err != nil || !perm.Has(domain.PermRead) {
			continue
		}
		seen[fp.SpacePath] = true
	}
	spaces := make([]string, 0, len(seen))
	for spacePath := range seen {
		spaces = append(spaces, spacePath)
	}
	slices.Sort(spaces)
	return spaces
}

func (s *graphServer) readableStates(
	w http.ResponseWriter,
	r *http.Request,
	spaces []string,
) (map[string]domain.SpaceState, bool) {
	states := make(map[string]domain.SpaceState, len(spaces))
	for _, spacePath := range spaces {
		resp, err := s.client.QuerySpace(r.Context(), space.QuerySpaceReq{
			SpacePath: spacePath, Kind: space.QueryRawState,
		})
		if err != nil {
			writeDomainError(w, err)
			return nil, false
		}
		if resp == nil || resp.State == nil {
			continue
		}
		states[spacePath] = *resp.State
	}
	return states, true
}
