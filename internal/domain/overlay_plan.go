package domain

type OverlayApplyPlan struct {
	Mutation         WriteMutation
	Entities         []EntityMeta
	WikiDocs         []OverlayWikiDoc
	PeerLinkProposes []ProposePeerLinkReq
	PeerLinkRevokes  []RevokePeerLinkReq
	PrincipleCards   []PrincipleCard
}

func BuildOverlayApplyPlan(string, SpaceState, CatalogState, map[string]OverlayItem) (OverlayApplyPlan, error) {
	return OverlayApplyPlan{}, errOverlayPendingImplementation
}

func SynthesizeOverlaySpaceState(SpaceState, []OntologyLayer, map[string]OverlayItem) (SpaceState, error) {
	return SpaceState{}, errOverlayPendingImplementation
}
