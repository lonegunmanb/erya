package collab

import (
	"context"
	"errors"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

// ErrOverlayStoreNotImplemented marks the SQLite overlay methods reserved for the next implementation worker.
var ErrOverlayStoreNotImplemented = errors.New("collab: overlay store implementation pending")

// ReviewCommentStore is the portable review-thread persistence contract.
type ReviewCommentStore interface {
	CreateReviewComment(ctx context.Context, comment ReviewComment) (ReviewComment, error)
	ListReviewComments(ctx context.Context, target CommentTarget) ([]ReviewComment, error)
	SetReviewCommentResolved(ctx context.Context, target CommentTarget, commentID string, resolved bool, by protocol.CallerPrincipal) (ReviewComment, error)
	CountUnresolvedReviewComments(ctx context.Context, target CommentTarget) (int, error)
}

// OverlayStore persists overlay metadata, working edits, immutable revisions,
// and the Apply saga without exposing database-specific details.
type OverlayStore interface {
	CreateOverlay(ctx context.Context, meta domain.OverlayMeta) (domain.OverlayMeta, error)
	GetOverlay(ctx context.Context, overlayID string) (domain.OverlayMeta, error)
	ListOverlays(ctx context.Context, spacePath string, statusFilter []domain.OverlayStatus) ([]domain.OverlayMeta, error)
	UpdateOverlayDescription(ctx context.Context, overlayID string, expectedDescVer uint64, markdown, editor string) (domain.OverlayMeta, error)
	StageWorkingOps(ctx context.Context, overlayID string, ops []domain.OverlayItemOp, editor string) error
	GetWorkingOps(ctx context.Context, overlayID string) ([]domain.OverlayItemOp, error)
	ClearWorkingOps(ctx context.Context, overlayID string) error
	CommitOverlayRevision(ctx context.Context, overlayID string, expectedRev uint64, ops []domain.OverlayItemOp, author protocol.CallerPrincipal, summary string, clearWorking bool) (domain.OverlayRevision, error)
	RollbackOverlayToRev(ctx context.Context, overlayID string, expectedRev, targetRev uint64, author protocol.CallerPrincipal, summary string) (domain.OverlayRevision, error)
	ListOverlayRevisions(ctx context.Context, overlayID string) ([]domain.OverlayRevision, error)
	LoadOverlayMaterializedItems(ctx context.Context, overlayID string, upToRev uint64, includeWorking bool) (map[string]domain.OverlayItem, error)
	DiffOverlayRevisions(ctx context.Context, overlayID string, fromRev, toRev uint64) (domain.OverlayItemDiff, error)
	TransitionOverlayStatus(ctx context.Context, overlayID string, expectedRev uint64, fromStatuses []domain.OverlayStatus, toStatus domain.OverlayStatus, appliedRevID uint64) (domain.OverlayMeta, error)
	UpsertOverlayApplySaga(ctx context.Context, saga OverlayApplySaga) error
	GetOverlayApplySaga(ctx context.Context, overlayID string) (OverlayApplySaga, error)
}

// OverlayApplySagaPhase identifies the durable Apply saga checkpoint.
type OverlayApplySagaPhase string

const (
	OverlaySagaStarted             OverlayApplySagaPhase = "STARTED"
	OverlaySagaEntitiesRegistered  OverlayApplySagaPhase = "ENTITIES_REGISTERED"
	OverlaySagaSpaceMutated        OverlayApplySagaPhase = "SPACE_MUTATED"
	OverlaySagaWikiAndLinksApplied OverlayApplySagaPhase = "WIKI_AND_LINKS_APPLIED"
	OverlaySagaCompleted           OverlayApplySagaPhase = "COMPLETED"
	OverlaySagaFailed              OverlayApplySagaPhase = "FAILED"
)

// OverlayApplySaga is the durable, idempotent Apply operation record.
type OverlayApplySaga struct {
	OverlayID           string                `json:"overlay_id"`
	OperationID         string                `json:"operation_id"`
	SpacePath           string                `json:"space_path"`
	OverlayRev          uint64                `json:"overlay_rev"`
	Phase               OverlayApplySagaPhase `json:"phase"`
	AppliedRevisionID   uint64                `json:"applied_revision_id,omitempty"`
	BaseRevBefore       uint64                `json:"base_rev_before"`
	SoftDrift           bool                  `json:"soft_drift"`
	RegisteredEntityIDs []string              `json:"registered_entity_ids,omitempty"`
	AppliedWikiEntities []string              `json:"applied_wiki_entities,omitempty"`
	LastError           string                `json:"last_error,omitempty"`
	CreatedAt           string                `json:"created_at"`
	UpdatedAt           string                `json:"updated_at"`
}
