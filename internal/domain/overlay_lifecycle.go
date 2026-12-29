package domain

import "github.com/lonegunmanb/erya/internal/protocol"

func EvaluateOverlayApplyGate(CatalogState, OverlayMeta, protocol.CallerPrincipal, uint64, int) error {
	return errOverlayPendingImplementation
}

func ValidateOverlayWriteOrCheckpoint(OverlayMeta) error { return errOverlayPendingImplementation }

func ValidateOverlayRollback(OverlayMeta, uint64, uint64) error {
	return errOverlayPendingImplementation
}

func ValidateOverlaySubmitReview(OverlayMeta) error { return errOverlayPendingImplementation }

func ValidateOverlayDiscard(OverlayMeta) error { return errOverlayPendingImplementation }
