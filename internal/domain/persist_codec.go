package domain

import "github.com/lonegunmanb/erya/internal/persistcodec"

type spaceStatePersist struct {
	SpacePath     string
	Ontology      OntologyLayer
	CaseOverlays  map[string]OntologyLayer
	Ledger        SpaceLedger
	Inquiries     map[string]Inquiry
	Receipts      map[string]JudgmentReceipt
	Revisions     []Revision
	PendingQueue  []PendingRevision
	NextSeq       uint64
	NextRevID     uint64
	NextPendingID uint64
}

// EncodePersist returns the compact binary persisted representation of the
// space state. Derived adjacency is omitted and rebuilt lazily when needed.
func (s SpaceState) EncodePersist() ([]byte, error) {
	return persistcodec.Marshal(spaceStatePersist{
		SpacePath:     s.SpacePath,
		Ontology:      s.Ontology,
		CaseOverlays:  s.CaseOverlays,
		Ledger:        s.Ledger,
		Inquiries:     s.Inquiries,
		Receipts:      s.Receipts,
		Revisions:     s.Revisions,
		PendingQueue:  s.PendingQueue,
		NextSeq:       s.NextSeq,
		NextRevID:     s.NextRevID,
		NextPendingID: s.NextPendingID,
	})
}

// DecodeSpaceStatePersist decodes a compact binary persisted space state.
func DecodeSpaceStatePersist(data []byte) (SpaceState, error) {
	var wire spaceStatePersist
	if err := persistcodec.Unmarshal(data, &wire); err != nil {
		return SpaceState{}, err
	}
	return SpaceState{
		SpacePath:     wire.SpacePath,
		Ontology:      wire.Ontology,
		CaseOverlays:  wire.CaseOverlays,
		Ledger:        wire.Ledger,
		Inquiries:     wire.Inquiries,
		Receipts:      wire.Receipts,
		Revisions:     wire.Revisions,
		PendingQueue:  wire.PendingQueue,
		NextSeq:       wire.NextSeq,
		NextRevID:     wire.NextRevID,
		NextPendingID: wire.NextPendingID,
	}, nil
}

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
	return CatalogState{
		Generation:       wire.Generation,
		Spaces:           wire.Spaces,
		AgentCeilings:    wire.AgentCeilings,
		EntityFootprints: wire.EntityFootprints,
		EntityRegistry:   wire.EntityRegistry,
		PeerLinks:        wire.PeerLinks,
		EntityFactIndex:  wire.EntityFactIndex,
		peerIncident:     peerLinkIncidentIndex(wire.PeerLinks),
	}, nil
}
