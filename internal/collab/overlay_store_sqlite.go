package collab

import (
	"context"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// These compile-time stubs establish the SQLite SPI seam for the implementation
// worker. Contract tests keep the required behaviors visible while these return
// ErrOverlayStoreNotImplemented.
var _ OverlayStore = (*sqliteStore)(nil)
var _ ReviewCommentStore = (*sqliteStore)(nil)

func (*sqliteStore) CreateOverlay(context.Context, domain.OverlayMeta) (domain.OverlayMeta, error) {
	return domain.OverlayMeta{}, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) GetOverlay(context.Context, string) (domain.OverlayMeta, error) {
	return domain.OverlayMeta{}, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) ListOverlays(context.Context, string, []domain.OverlayStatus) ([]domain.OverlayMeta, error) {
	return nil, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) UpdateOverlayDescription(context.Context, string, uint64, string, string) (domain.OverlayMeta, error) {
	return domain.OverlayMeta{}, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) StageWorkingOps(context.Context, string, []domain.OverlayItemOp, string) error {
	return ErrOverlayStoreNotImplemented
}
func (*sqliteStore) GetWorkingOps(context.Context, string) ([]domain.OverlayItemOp, error) {
	return nil, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) ClearWorkingOps(context.Context, string) error {
	return ErrOverlayStoreNotImplemented
}
func (*sqliteStore) CommitOverlayRevision(context.Context, string, uint64, []domain.OverlayItemOp, protocol.CallerPrincipal, string, bool) (domain.OverlayRevision, error) {
	return domain.OverlayRevision{}, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) RollbackOverlayToRev(context.Context, string, uint64, uint64, protocol.CallerPrincipal, string) (domain.OverlayRevision, error) {
	return domain.OverlayRevision{}, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) ListOverlayRevisions(context.Context, string) ([]domain.OverlayRevision, error) {
	return nil, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) LoadOverlayMaterializedItems(context.Context, string, uint64, bool) (map[string]domain.OverlayItem, error) {
	return nil, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) DiffOverlayRevisions(context.Context, string, uint64, uint64) (domain.OverlayItemDiff, error) {
	return domain.OverlayItemDiff{}, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) TransitionOverlayStatus(context.Context, string, uint64, []domain.OverlayStatus, domain.OverlayStatus, uint64) (domain.OverlayMeta, error) {
	return domain.OverlayMeta{}, ErrOverlayStoreNotImplemented
}
func (*sqliteStore) UpsertOverlayApplySaga(context.Context, OverlayApplySaga) error {
	return ErrOverlayStoreNotImplemented
}
func (*sqliteStore) GetOverlayApplySaga(context.Context, string) (OverlayApplySaga, error) {
	return OverlayApplySaga{}, ErrOverlayStoreNotImplemented
}
