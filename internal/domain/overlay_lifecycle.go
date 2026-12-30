package domain

import (
	"fmt"

	"github.com/lonegunmanb/erya/internal/protocol"
)

func EvaluateOverlayApplyGate(cat CatalogState, meta OverlayMeta, principal protocol.CallerPrincipal, expectedRev uint64, itemCount int) error {
	if err := validateOverlayNotTerminal(meta); err != nil {
		return err
	}
	if expectedRev != meta.CurrentRev {
		return fmt.Errorf("%w: expected rev %d, current rev %d", ErrStaleOverlayRevision, expectedRev, meta.CurrentRev)
	}
	if itemCount <= 0 {
		return ErrOverlayEmpty
	}
	spacePath, err := NormalizeSpacePath(meta.SpacePath)
	if err != nil {
		return err
	}
	node, ok := cat.Spaces[spacePath]
	if !ok {
		return spaceNotFound(spacePath)
	}
	if node.Archived {
		return fmt.Errorf("%w: space %q", ErrSpaceArchived, spacePath)
	}
	decision, err := EvaluateV2WriteGate(cat, principal, spacePath)
	if err != nil {
		return err
	}
	switch decision.Outcome {
	case WriteGateReject:
		return writeGateRejectionError(decision)
	case WriteGatePending:
		return fmt.Errorf("%w: space %q", ErrOverlayReviewRequired, spacePath)
	case WriteGateDirect:
		return nil
	default:
		return writeGateRejectionError(decision)
	}
}

func validateOverlayNotTerminal(meta OverlayMeta) error {
	switch meta.Status {
	case OverlayDraft, OverlayPendingReview:
		return nil
	case OverlayApplied, OverlayDiscarded:
		return ErrOverlayTerminal
	default:
		return fmt.Errorf("%w: unknown overlay status %q", ErrInvalidInput, meta.Status)
	}
}

func validateOverlayEditable(meta OverlayMeta) error {
	return validateOverlayNotTerminal(meta)
}

func ValidateOverlayWriteOrCheckpoint(meta OverlayMeta) error {
	return validateOverlayEditable(meta)
}

func ValidateOverlayRollback(meta OverlayMeta, expectedRev, targetRev uint64) error {
	if err := validateOverlayEditable(meta); err != nil {
		return err
	}
	if expectedRev != meta.CurrentRev {
		return fmt.Errorf("%w: expected rev %d, current rev %d", ErrStaleOverlayRevision, expectedRev, meta.CurrentRev)
	}
	if targetRev == 0 || targetRev >= meta.CurrentRev {
		return fmt.Errorf("%w: rollback target rev %d must be between 1 and %d", ErrInvalidInput, targetRev, meta.CurrentRev)
	}
	return nil
}

func ValidateOverlaySubmitReview(meta OverlayMeta) error {
	switch meta.Status {
	case OverlayDraft:
		return nil
	case OverlayApplied, OverlayDiscarded:
		return ErrOverlayTerminal
	case OverlayPendingReview:
		return fmt.Errorf("%w: overlay is already pending review", ErrInvalidInput)
	default:
		return fmt.Errorf("%w: unknown overlay status %q", ErrInvalidInput, meta.Status)
	}
}

func ValidateOverlayDiscard(meta OverlayMeta) error {
	return validateOverlayEditable(meta)
}
