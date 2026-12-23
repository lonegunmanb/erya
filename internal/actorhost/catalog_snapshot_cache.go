package actorhost

import (
	"sync"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	spacedomain "github.com/lonegunmanb/erya/internal/actor/space/domain"
	"github.com/lonegunmanb/erya/internal/domain"
)

// catalogSnapshotCache serves scoped catalog snapshots from a decoded
// snapshot so repeated queries do not re-decode and re-encode the full
// persisted actor envelope. Mutations through the actorhost invalidate it.
type catalogSnapshotCache struct {
	mu      sync.Mutex
	entries map[string]domain.CatalogState
}

func (c *catalogSnapshotCache) invalidate(actorID string) {
	c.mu.Lock()
	delete(c.entries, actorID)
	c.mu.Unlock()
}

// publish stores the immutable post-commit catalog snapshot so the first read
// after a write does not re-decode the full persisted actor envelope.
func (c *catalogSnapshotCache) publish(actorID string, state domain.CatalogState) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]domain.CatalogState{}
	}
	c.entries[actorID] = state
	c.mu.Unlock()
}

func (c *catalogSnapshotCache) reset() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

func (c *catalogSnapshotCache) load(actorID string, loader func() (*catalog.GetCatalogResp, error)) (domain.CatalogState, error) {
	c.mu.Lock()
	if state, ok := c.entries[actorID]; ok {
		c.mu.Unlock()
		return state, nil
	}
	c.mu.Unlock()
	resp, err := loader()
	if err != nil {
		return domain.CatalogState{}, err
	}
	state := resp.Catalog
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]domain.CatalogState{}
	}
	c.entries[actorID] = state
	c.mu.Unlock()
	return state, nil
}

func (c *catalogSnapshotCache) query(
	actorID string,
	loader func() (*catalog.GetCatalogResp, error),
	req catalog.GetCatalogReq,
) (*catalog.GetCatalogResp, error) {
	state, err := c.load(actorID, loader)
	if err != nil {
		return nil, err
	}
	resp := &catalog.GetCatalogResp{Generation: state.Generation}
	if req.GenerationOnly {
		return resp, nil
	}
	resp.Catalog = state
	if req.Scoped {
		if req.EvidenceClaimID != "" {
			resp.Catalog, resp.ScopedEntityIDs = domain.ScopedCatalogStateForEvidence(
				state, req.EntityIDs, req.EvidenceOriginSpace, req.EvidenceClaimID,
			)
		} else {
			resp.Catalog, resp.ScopedEntityIDs = domain.ScopedCatalogState(state, req.EntityIDs)
		}
	}
	if req.Caller != nil {
		allowed, denied, err := domain.AllowedSearchScope(state, *req.Caller)
		if err != nil {
			return nil, err
		}
		resp.AllowedPrefixes = allowed
		resp.DeniedVaultFences = denied
	}
	return resp, nil
}

// spaceSnapshotCache keeps a decoded SpaceDomain so scoped queries do not
// re-decode the full persisted space envelope on every call.
type spaceSnapshotCache struct {
	mu      sync.Mutex
	entries map[string]space.SpaceDomain
}

func (c *spaceSnapshotCache) invalidate(actorID string) {
	c.mu.Lock()
	delete(c.entries, actorID)
	c.mu.Unlock()
}

// publish stores the immutable post-commit space snapshot, including its
// prebuilt query index, so the first read after a write skips the full reload.
func (c *spaceSnapshotCache) publish(actorID string, dom space.SpaceDomain) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]space.SpaceDomain{}
	}
	if dom.QueryIndex == nil {
		if existing, ok := c.entries[actorID]; ok && existing.QueryIndex != nil {
			dom.QueryIndex = existing.QueryIndex
		}
	}
	c.entries[actorID] = dom
	c.mu.Unlock()
}

func (c *spaceSnapshotCache) reset() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

func (c *spaceSnapshotCache) query(
	actorID string,
	loader func() (*space.QuerySpaceResp, error),
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	c.mu.Lock()
	dom, ok := c.entries[actorID]
	c.mu.Unlock()
	if !ok {
		raw, err := loader()
		if err != nil {
			return nil, err
		}
		if raw == nil || raw.State == nil {
			return nil, nil
		}
		dom = space.SpaceDomain{State: *raw.State}
		dom.QueryIndex = domain.BuildQueryIndex(dom.State)
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[string]space.SpaceDomain{}
		}
		c.entries[actorID] = dom
		c.mu.Unlock()
	} else if dom.QueryIndex == nil {
		dom.QueryIndex = domain.BuildQueryIndex(dom.State)
		c.mu.Lock()
		c.entries[actorID] = dom
		c.mu.Unlock()
	}
	return (&spacedomain.Logic{}).QuerySpace(space.SpaceCtrl{}, dom, req)
}
