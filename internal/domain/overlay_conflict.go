package domain

type OverlayConflictKind string

const (
	ConflictWikiVersion   OverlayConflictKind = "CONFLICT_WIKI_VERSION"
	ConflictEntityExists  OverlayConflictKind = "CONFLICT_ENTITY_EXISTS"
	ConflictLedgerID      OverlayConflictKind = "CONFLICT_LEDGER_ID"
	ConflictTargetMissing OverlayConflictKind = "CONFLICT_TARGET_MISSING"
	ConflictPeerLink      OverlayConflictKind = "CONFLICT_PEER_LINK"
	ConflictOntology      OverlayConflictKind = "CONFLICT_ONTOLOGY"
)

type OverlayConflict struct {
	Kind    OverlayConflictKind `json:"kind"`
	ItemKey string              `json:"item_key"`
	Detail  string              `json:"detail,omitempty"`
}

type OverlayDriftReport struct {
	SoftDrift bool              `json:"soft_drift"`
	Conflicts []OverlayConflict `json:"conflicts"`
}

type OverlayItemDiff struct {
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
	Summary  string   `json:"summary"`
}

func DetectOverlayConflicts(uint64, SpaceState, CatalogState, map[string]uint64, map[string]OverlayItem) OverlayDriftReport {
	return OverlayDriftReport{}
}

func DiffOverlayItemMaps(map[string]OverlayItem, map[string]OverlayItem) OverlayItemDiff {
	return OverlayItemDiff{}
}
