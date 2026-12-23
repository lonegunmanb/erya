package domain

import (
	"errors"

	"github.com/lonegunmanb/erya/internal/protocol"
)

var errArchivePending = errors.New("pending implementation in next worker")

// ArchiveSpace is the compile-time signature for the Slice 044 mutation.
func ArchiveSpace(cat CatalogState, _ protocol.CallerPrincipal, _ ArchiveSpaceReq) (CatalogState, ArchiveMutationResult, error) {
	return cat, ArchiveMutationResult{}, errArchivePending
}

// ArchiveEntities is the compile-time signature for the Slice 044 mutation.
func ArchiveEntities(cat CatalogState, _ protocol.CallerPrincipal, _ ArchiveEntitiesReq) (CatalogState, ArchiveMutationResult, error) {
	return cat, ArchiveMutationResult{}, errArchivePending
}

// RestoreArchived is the compile-time signature for the Slice 044 mutation.
func RestoreArchived(cat CatalogState, _ protocol.CallerPrincipal, _ RestoreArchivedReq) (CatalogState, ArchiveMutationResult, error) {
	return cat, ArchiveMutationResult{}, errArchivePending
}

// QueryArchivedCatalogItems is the compile-time signature for the Slice 044 archive listing.
func QueryArchivedCatalogItems(_ CatalogState, _ protocol.CallerPrincipal, _ ArchiveKind) ([]ArchivedCatalogItem, error) {
	return nil, errArchivePending
}
