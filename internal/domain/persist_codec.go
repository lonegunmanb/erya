package domain

import "github.com/lonegunmanb/erya/internal/persistcodec"

type catalogStatePersist struct {
	Generation       uint64
	Spaces           map[string]SpaceNode
	AgentCeilings    map[string]AgentCeiling
	EntityFootprints map[string][]FootprintEntry
	EntityRegistry   map[string]EntityMeta
	PeerLinks        map[string]PeerLink
	EntityFactIndex  map[string][]FactLocator
}

// EncodePersist returns the compact binary persisted representation of the
// catalog state.
func (c CatalogState) EncodePersist() ([]byte, error) {
	return persistcodec.Marshal(catalogStatePersist{
		Generation:       c.Generation,
		Spaces:           c.Spaces,
		AgentCeilings:    c.AgentCeilings,
		EntityFootprints: c.EntityFootprints,
		EntityRegistry:   c.EntityRegistry,
		PeerLinks:        c.PeerLinks,
		EntityFactIndex:  c.EntityFactIndex,
	})
}

// DecodeCatalogStatePersist decodes a compact binary persisted catalog state.
func DecodeCatalogStatePersist(data []byte) (CatalogState, error) {
	var wire catalogStatePersist
	if err := persistcodec.Unmarshal(data, &wire); err != nil {
		return CatalogState{}, err
	}
	state := NormalizeCatalogFootprints(CatalogState{
		Generation:       wire.Generation,
		Spaces:           wire.Spaces,
		AgentCeilings:    wire.AgentCeilings,
		EntityFootprints: wire.EntityFootprints,
		EntityRegistry:   wire.EntityRegistry,
		PeerLinks:        wire.PeerLinks,
		EntityFactIndex:  wire.EntityFactIndex,
	})
	state = state.WithDerivedIndexes()
	return state, nil
}
