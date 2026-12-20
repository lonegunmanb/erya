package domain

import "slices"

// SpaceState is the complete durable state of one space directory.
type SpaceState struct {
	SpacePath          string                     `json:"space_path"`
	Ontology           OntologyLayer              `json:"ontology"`
	CaseOverlays       map[string]OntologyLayer   `json:"case_overlays,omitempty"`
	Ledger             SpaceLedger                `json:"ledger"`
	InheritedBaseline  []BaselineFact             `json:"inherited_baseline,omitempty"`
	SymlinkProjections map[string][]BaselineFact  `json:"symlink_projections,omitempty"`
	Inquiries          map[string]Inquiry         `json:"inquiries,omitempty"`
	Receipts           map[string]JudgmentReceipt `json:"receipts,omitempty"`
	Revisions          []Revision                 `json:"revisions,omitempty"`
	PendingQueue       []PendingRevision          `json:"pending_queue,omitempty"`
	NextSeq            uint64                     `json:"next_seq"`
	NextRevID          uint64                     `json:"next_rev_id"`
	NextPendingID      uint64                     `json:"next_pending_id"`
	Adjacency          AdjacencyIndex             `json:"adjacency,omitempty"`
}

func NewSpaceState(spacePath string) (SpaceState, error) {
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return SpaceState{}, err
	}
	return SpaceState{
		SpacePath:          norm,
		Ontology:           NewOntologyLayer(),
		CaseOverlays:       make(map[string]OntologyLayer),
		Ledger:             NewSpaceLedger(),
		SymlinkProjections: make(map[string][]BaselineFact),
		Inquiries:          make(map[string]Inquiry),
		Receipts:           make(map[string]JudgmentReceipt),
		NextSeq:            1,
		NextRevID:          1,
		NextPendingID:      1,
	}, nil
}

// Clone deep-copies every mutable field and normalizes nil maps to non-nil maps.
func (s SpaceState) Clone() SpaceState {
	overlays := make(map[string]OntologyLayer, len(s.CaseOverlays))
	for caseID, layer := range s.CaseOverlays {
		overlays[caseID] = layer.Clone()
	}
	projections := make(map[string][]BaselineFact, len(s.SymlinkProjections))
	for path, facts := range s.SymlinkProjections {
		projections[path] = cloneBaselineFacts(facts)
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
		SpacePath:          s.SpacePath,
		Ontology:           s.Ontology.Clone(),
		CaseOverlays:       overlays,
		Ledger:             s.Ledger.Clone(),
		InheritedBaseline:  cloneBaselineFacts(s.InheritedBaseline),
		SymlinkProjections: projections,
		Inquiries:          cloneInquiries(s.Inquiries),
		Receipts:           cloneReceipts(s.Receipts),
		Revisions:          revisions,
		PendingQueue:       pending,
		NextSeq:            s.NextSeq,
		NextRevID:          s.NextRevID,
		NextPendingID:      s.NextPendingID,
		Adjacency:          s.Adjacency.Clone(),
	}
}

// EffectiveBaselineFacts merges inherited baseline facts with symlink projections in
// deterministic symlink-key lexicographic order.
func EffectiveBaselineFacts(s SpaceState) []BaselineFact {
	out := cloneBaselineFacts(s.InheritedBaseline)
	keys := make([]string, 0, len(s.SymlinkProjections))
	for key := range s.SymlinkProjections {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		out = append(out, cloneBaselineFacts(s.SymlinkProjections[key])...)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CompactSpaceStateForPreview builds a bounded preview state without ledger payloads.
func CompactSpaceStateForPreview(ancestors []OntologyLayer, state SpaceState) SpaceState {
	onto := ResolveEffectiveOntology(ancestors, state.Ontology, nil, "")
	mergeMissingTerms(&onto, footprintOntology(state))
	adj := state.Adjacency.Clone()
	if adjacencyIsEmpty(adj) || (hasEffectiveBaselineFacts(state) && !adj.BaselineCovered) {
		adj = RebuildSpaceAdjacency(onto, state)
	}
	augmentPreviewEntityKinds(&adj, state)
	adj.BaselineCovered = true
	overlays := make(map[string]OntologyLayer, len(state.CaseOverlays))
	for caseID, layer := range state.CaseOverlays {
		overlays[caseID] = layer.Clone()
	}
	projections := make(map[string][]BaselineFact, len(state.SymlinkProjections))
	for path, facts := range state.SymlinkProjections {
		projections[path] = cloneBaselineFacts(facts)
	}
	return SpaceState{
		SpacePath:          state.SpacePath,
		Ontology:           state.Ontology.Clone(),
		CaseOverlays:       overlays,
		Ledger:             NewSpaceLedger(),
		InheritedBaseline:  cloneBaselineFacts(state.InheritedBaseline),
		SymlinkProjections: projections,
		Adjacency:          adj,
	}
}

func augmentPreviewEntityKinds(adj *AdjacencyIndex, state SpaceState) {
	if adj.EntityKinds == nil {
		adj.EntityKinds = make(map[string]string)
	}
	for id, mention := range state.Ledger.Mentions {
		if mention.EntityKind == "" {
			continue
		}
		if adj.EntityKinds[id] == "" {
			adj.EntityKinds[id] = mention.EntityKind
		}
	}
	canon := ResolveCanonicalMentions(state.Ledger, 0)
	for raw, canonical := range canon.CanonicalByMention {
		if kind := adj.EntityKinds[raw]; kind != "" && adj.EntityKinds[canonical] == "" {
			adj.EntityKinds[canonical] = kind
		}
	}
}

func cloneBaselineFacts(in []BaselineFact) []BaselineFact {
	if len(in) == 0 {
		return nil
	}
	out := make([]BaselineFact, len(in))
	for i, fact := range in {
		fact.Args = slices.Clone(fact.Args)
		fact.RootObsIDs = slices.Clone(fact.RootObsIDs)
		fact.EntityRoleIndexes = slices.Clone(fact.EntityRoleIndexes)
		fact.EntityRoleKinds = slices.Clone(fact.EntityRoleKinds)
		out[i] = fact
	}
	return out
}
