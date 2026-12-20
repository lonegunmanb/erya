package server

import (
	"context"
	"fmt"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const unlinkFenceTimeout = 5 * time.Second

// fenceHostUnlink synchronously installs the unlink tombstone and epoch advance
// on the host actor so an in-flight write-through cannot commit after unlink.
func (s *catalogServer) fenceHostUnlink(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	link domain.SymlinkDef,
) error {
	epoch := link.Epoch + 1
	if snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal}); err == nil {
		if updated, ok := snap.Catalog.Symlinks[link.LinkID]; ok && updated.Epoch > 0 {
			epoch = updated.Epoch
		}
	}
	fenceCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlinkFenceTimeout)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err := s.client.ReceiveSpaceProjection(fenceCtx, link.HostSpacePath, space.ReceiveProjReq{
			SpacePath: link.HostSpacePath,
			LinkID:    link.LinkID,
			Epoch:     epoch,
			Unlinked:  true,
		})
		if err == nil && (resp.Accepted || resp.StaleEpoch) {
			return nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("host unlink fence rejected projection for %s", link.LinkID)
		}
	}
	return lastErr
}
