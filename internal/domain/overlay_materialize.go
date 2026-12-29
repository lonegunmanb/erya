package domain

type OverlayRevisionDelta struct {
	OverlayRevision
	Ops []OverlayItemOp `json:"ops"`
}

func MaterializeOverlayItems([]OverlayRevisionDelta, []OverlayItemOp) (map[string]OverlayItem, error) {
	return nil, errOverlayPendingImplementation
}

func ComputeRollbackDelta(map[string]OverlayItem, map[string]OverlayItem) []OverlayItemOp {
	return nil
}
