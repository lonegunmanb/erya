package domain

import (
	"slices"
	"strings"
)

// ScopedCatalogState returns authorization metadata plus indexed entity entries
// for the requested entity IDs only. PeerLinks incident to those entities are
// included while unrelated catalog state is omitted from the reply.
func ScopedCatalogState(c CatalogState, entityIDs []string) (CatalogState, []string) {
	seen := make(map[string]bool, len(entityIDs))
	included := make([]string, 0, len(entityIDs))
	for _, raw := range entityIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		included = append(included, id)
	}
	slices.Sort(included)

	scoped := CatalogState{
		Generation:       c.Generation,
		Spaces:           make(map[string]SpaceNode, len(c.Spaces)),
		AgentCeilings:    make(map[string]AgentCeiling, len(c.AgentCeilings)),
		EntityFootprints: make(map[string][]FootprintEntry, len(included)),
		EntityRegistry:   make(map[string]EntityMeta, len(included)),
		PeerLinks:        make(map[string]PeerLink),
		EntityFactIndex:  make(map[string][]FactLocator, len(included)),
	}
	for path, node := range c.Spaces {
		scoped.Spaces[path] = node
	}
	for id, ceiling := range c.AgentCeilings {
		scoped.AgentCeilings[id] = ceiling
	}
	for _, id := range included {
		if meta, ok := c.EntityRegistry[id]; ok {
			scoped.EntityRegistry[id] = meta
		}
		if entries, ok := c.EntityFootprints[id]; ok {
			scoped.EntityFootprints[id] = slices.Clone(entries)
		}
		if locators, ok := c.EntityFactIndex[id]; ok {
			scoped.EntityFactIndex[id] = slices.Clone(locators)
		}
	}
	indexed := ensureCatalogPeerIndex(c)
	for _, id := range included {
		for _, linkID := range indexed.peerIncident[id] {
			if link, ok := c.PeerLinks[linkID]; ok {
				scoped.PeerLinks[linkID] = link
			}
		}
	}
	scoped = scoped.WithDerivedIndexes()
	return scoped, included
}

// ScopedCatalogStateForEvidence returns the scoped catalog for entityIDs plus
// the authorization metadata and fact locators for entities referenced by the
// given evidence claim, so peer-link evidence verification stays bounded while
// supporting claims keyed by independent entities.
func ScopedCatalogStateForEvidence(
	c CatalogState,
	entityIDs []string,
	evidenceOrigin, evidenceClaimID string,
) (CatalogState, []string) {
	scoped, included := ScopedCatalogState(c, entityIDs)
	if evidenceOrigin == "" || evidenceClaimID == "" {
		return scoped, included
	}
	present := make(map[string]bool, len(included))
	for _, id := range included {
		present[id] = true
	}
	addEntity := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || present[id] {
			return
		}
		present[id] = true
		included = append(included, id)
		if meta, ok := c.EntityRegistry[id]; ok {
			scoped.EntityRegistry[id] = meta
		}
		if entries, ok := c.EntityFootprints[id]; ok {
			scoped.EntityFootprints[id] = slices.Clone(entries)
		}
		if locators, ok := c.EntityFactIndex[id]; ok {
			scoped.EntityFactIndex[id] = slices.Clone(locators)
		}
	}
	for _, id := range c.EvidenceEntityIDs(evidenceOrigin, evidenceClaimID) {
		addEntity(id)
	}
	for _, id := range slices.Clone(included) {
		for _, loc := range c.EntityFactIndex[id] {
			if loc.OriginSpacePath != evidenceOrigin || loc.ClaimID != evidenceClaimID {
				continue
			}
			for _, argID := range loc.EntityArgIDs {
				addEntity(argID)
			}
		}
	}
	slices.Sort(included)
	scoped = scoped.WithDerivedIndexes()
	return scoped, included
}
