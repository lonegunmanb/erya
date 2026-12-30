package domain

import (
	"encoding/binary"
	"hash/fnv"
)

// SpaceState is the complete durable state of one space directory.
type SpaceState struct {
	SpacePath string        `json:"space_path"`
	Ontology  OntologyLayer `json:"ontology"`
	// Deprecated: use Stage 8 Overlay API instead
	CaseOverlays  map[string]OntologyLayer   `json:"case_overlays,omitempty"`
	Ledger        SpaceLedger                `json:"ledger"`
	Inquiries     map[string]Inquiry         `json:"inquiries,omitempty"`
	Receipts      map[string]JudgmentReceipt `json:"receipts,omitempty"`
	Revisions     []Revision                 `json:"revisions,omitempty"`
	PendingQueue  []PendingRevision          `json:"pending_queue,omitempty"`
	NextSeq       uint64                     `json:"next_seq"`
	NextRevID     uint64                     `json:"next_rev_id"`
	NextPendingID uint64                     `json:"next_pending_id"`
	Adjacency     AdjacencyIndex             `json:"adjacency,omitempty"`
}

func NewSpaceState(spacePath string) (SpaceState, error) {
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return SpaceState{}, err
	}
	return SpaceState{
		SpacePath:     norm,
		Ontology:      NewOntologyLayer(),
		CaseOverlays:  make(map[string]OntologyLayer),
		Ledger:        NewSpaceLedger(),
		Inquiries:     make(map[string]Inquiry),
		Receipts:      make(map[string]JudgmentReceipt),
		NextSeq:       1,
		NextRevID:     1,
		NextPendingID: 1,
	}, nil
}

// Clone deep-copies every mutable field and normalizes nil maps to non-nil maps.
func (s SpaceState) Clone() SpaceState {
	overlays := make(map[string]OntologyLayer, len(s.CaseOverlays))
	for caseID, layer := range s.CaseOverlays {
		overlays[caseID] = layer.Clone()
	}
	revisions := make([]Revision, len(s.Revisions))
	for i, rev := range s.Revisions {
		revisions[i] = cloneRevision(rev)
	}
	pending := make([]PendingRevision, len(s.PendingQueue))
	for i, item := range s.PendingQueue {
		pending[i] = clonePendingRevision(item)
	}
	return SpaceState{
		SpacePath:     s.SpacePath,
		Ontology:      s.Ontology.Clone(),
		CaseOverlays:  overlays,
		Ledger:        s.Ledger.Clone(),
		Inquiries:     cloneInquiries(s.Inquiries),
		Receipts:      cloneReceipts(s.Receipts),
		Revisions:     revisions,
		PendingQueue:  pending,
		NextSeq:       s.NextSeq,
		NextRevID:     s.NextRevID,
		NextPendingID: s.NextPendingID,
		Adjacency:     s.Adjacency.Clone(),
	}
}

// SpaceEpoch returns the stable FNV-1a epoch fingerprint for space counters.
func SpaceEpoch(nextSeq, nextRevID uint64) uint64 {
	hash := fnv.New64a()
	var counters [16]byte
	binary.BigEndian.PutUint64(counters[:8], nextSeq)
	binary.BigEndian.PutUint64(counters[8:], nextRevID)
	_, _ = hash.Write(counters[:])
	epoch := hash.Sum64()
	if epoch == 0 {
		epoch = 1
	}
	return epoch
}
