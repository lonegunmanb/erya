// Package collab defines the persistence and Markdown contracts for collaboration.
package collab

import (
	"context"
	"errors"
	"time"

	"github.com/lonegunmanb/erya/internal/protocol"
)

var (
	ErrStaleWikiVersion           = errors.New("collab: stale wiki version")
	ErrInvalidWikiSyntax          = errors.New("collab: invalid wiki syntax")
	ErrProposalNotPending         = errors.New("collab: proposal is not pending or approval lease is no longer current")
	ErrNotFound                   = errors.New("collab: record not found")
	ErrStaleDraftRevision         = errors.New("collab: stale draft revision")
	ErrHistoryPruned              = errors.New("collab: draft delta history pruned")
	ErrIdempotencyConflict        = errors.New("collab: idempotency key reused with different payload")
	ErrInvalidDelta               = errors.New("collab: invalid utf-16 delta")
	ErrInvalidUTF16Offset         = errors.New("collab: invalid utf-16 offset")
	ErrSurrogateSplit             = errors.New("collab: utf-16 offset splits surrogate pair")
	ErrInvalidPatchOp             = errors.New("collab: invalid semantic patch operation")
	ErrTargetNotFound             = errors.New("collab: patch target not found")
	ErrTargetTouched              = errors.New("collab: patch target touched by concurrent revision")
	ErrFingerprintMismatch        = errors.New("collab: primitive fingerprint mismatch")
	ErrScopeChanged               = errors.New("collab: primitive AST scope changed or invalid")
	ErrAmbiguousPrimitiveTarget   = errors.New("collab: ambiguous primitive target")
	ErrAmbiguousHunkMatch         = errors.New("collab: ambiguous replace_hunk match")
	ErrProtectedPrimitiveBoundary = errors.New("collab: replace_hunk crosses protected primitive boundary")
	ErrOverlappingPatchOps        = errors.New("collab: overlapping patch operations in batch")
)

type WikiDocument struct {
	EntityID        string                   `json:"entity_id"`
	Version         uint64                   `json:"version"`
	ContentMarkdown string                   `json:"content_markdown"`
	AuthorPrincipal protocol.CallerPrincipal `json:"author_principal"`
	Summary         string                   `json:"summary"`
	CreatedAt       time.Time                `json:"created_at"`
}

type ProposalStatus string

const (
	ProposalPending   ProposalStatus = "PENDING"
	ProposalApproving ProposalStatus = "APPROVING"
	ProposalApproved  ProposalStatus = "APPROVED"
	ProposalRejected  ProposalStatus = "REJECTED"
)

type WikiProposal struct {
	ProposalID        string                    `json:"proposal_id"`
	EntityID          string                    `json:"entity_id"`
	LinkedPendingID   string                    `json:"linked_pending_id,omitempty"`
	BaseVersion       uint64                    `json:"base_version"`
	ProposedMarkdown  string                    `json:"proposed_markdown"`
	RetractLinks      []RetractLinkSpec         `json:"retract_links"`
	PendingLedgerAdds []PendingLedgerAddSpec    `json:"pending_ledger_adds"`
	Summary           string                    `json:"summary"`
	AuthorPrincipal   protocol.CallerPrincipal  `json:"author_principal"`
	Status            ProposalStatus            `json:"status"`
	ReviewComment     string                    `json:"review_comment,omitempty"`
	ReviewedBy        *protocol.CallerPrincipal `json:"reviewed_by,omitempty"`
	CreatedAt         time.Time                 `json:"created_at"`
}

type UserDraft struct {
	DraftID             string    `json:"draft_id,omitempty"`
	DraftRev            uint64    `json:"draft_rev"`
	OwnerUserID         string    `json:"owner_user_id"`
	EntityID            string    `json:"entity_id"`
	ContentMarkdown     string    `json:"content_markdown"`
	Summary             string    `json:"summary"`
	LastEditorPrincipal string    `json:"last_editor_principal,omitempty"`
	DelegationID        string    `json:"delegation_id,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type CommentTargetKind string

const (
	CommentTargetSpacePending CommentTargetKind = "SPACE_PENDING"
	CommentTargetWikiProposal CommentTargetKind = "WIKI_PROPOSAL"
	CommentTargetOverlay      CommentTargetKind = "OVERLAY"
)

// CommentTarget keys a space pending thread by space and ID, or a wiki thread by
// its stable proposal ID. Wiki thread authorization uses the entity's current owner space.
type CommentTarget struct {
	Kind      CommentTargetKind
	ID        string
	SpacePath string
}

type ReviewComment struct {
	CommentID       string                    `json:"comment_id"`
	SpacePath       string                    `json:"space_path"`
	TargetKind      CommentTargetKind         `json:"target_kind"`
	TargetID        string                    `json:"target_id"`
	ParentCommentID string                    `json:"parent_comment_id,omitempty"`
	AnchorRef       string                    `json:"anchor_ref,omitempty"`
	Body            string                    `json:"body"`
	AuthorPrincipal protocol.CallerPrincipal  `json:"author_principal"`
	Resolved        bool                      `json:"resolved"`
	ResolvedBy      *protocol.CallerPrincipal `json:"resolved_by,omitempty"`
	CreatedAt       time.Time                 `json:"created_at"`
}

type Heading struct {
	Level int    `json:"level"`
	ID    string `json:"id"`
	Text  string `json:"text"`
}

// ValidationError locates a diagnostic using one-based lines and columns.
type ValidationError struct {
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type RetractLinkKind string

const (
	RetractClaim    RetractLinkKind = "claim"
	RetractPeerLink RetractLinkKind = "peer_link"
)

// RetractLinkSpec identifies an explicit removal from the base version. ClaimID
// identifies a claim removal and LinkID identifies a peer link removal. The
// server resolves the supporting claim for a peer link against the base version.
type RetractLinkSpec struct {
	Kind    RetractLinkKind `json:"kind"`
	ClaimID string          `json:"claim_id,omitempty"`
	LinkID  string          `json:"link_id,omitempty"`
	Reason  string          `json:"reason"`
}

type PrimitiveKind string

const (
	PrimitiveEntity      PrimitiveKind = "entity"
	PrimitiveRelation    PrimitiveKind = "rel"
	PrimitiveClaim       PrimitiveKind = "claim"
	PrimitiveObservation PrimitiveKind = "obs"
)

type RelationDirection string

const (
	DirectionOutgoing RelationDirection = "->"
	DirectionIncoming RelationDirection = "<-"
)

type PrimitiveArgKind string

const (
	PrimitiveArgEntity PrimitiveArgKind = "ENTITY"
	PrimitiveArgSelf   PrimitiveArgKind = "SELF"
	PrimitiveArgScalar PrimitiveArgKind = "SCALAR"
)

type PrimitiveArg struct {
	Kind  PrimitiveArgKind `json:"kind"`
	Value string           `json:"value"`
}

// PendingLedgerAddSpec describes a proposed assertion before the ledger assigns
// binding IDs. Wire consumers receive only the fields permitted by redaction.
type PendingLedgerAddSpec struct {
	Kind          PrimitiveKind     `json:"kind"`
	Predicate     string            `json:"predicate,omitempty"`
	Direction     RelationDirection `json:"direction,omitempty"`
	EntityID      string            `json:"entity_id,omitempty"`
	Args          []PrimitiveArg    `json:"args,omitempty"`
	Negative      bool              `json:"negative,omitempty"`
	ObservationID string            `json:"observation_id,omitempty"`
	Phrase        string            `json:"phrase,omitempty"`
}

// ParsedPrimitive describes one of the four Markdown extensions. Start and End
// are byte offsets into the source (End exclusive). Text is the unescaped alias,
// phrase, or label. Args preserves explicit self and scalar tokens for preflight.
type ParsedPrimitive struct {
	Kind          PrimitiveKind
	Start         int
	End           int
	Line          int
	Col           int
	EntityID      string
	Predicate     string
	Direction     RelationDirection
	Args          []PrimitiveArg
	Negative      bool
	ClaimID       string
	LinkID        string
	ObservationID string
	Text          string
}

// RedactionPolicy supplies caller-specific visibility for one render. A visible
// link can support an opaque relation handle only while it is ACTIVE.
// Unknown IDs must return false.
type RedactionPolicy interface {
	CanReadEntity(entityID string) bool
	CanReadObservation(observationID string) bool
	CanSeeActiveLink(linkID string) bool
}

// RedactionContext binds self to the current entity and carries the visibility
// view. A nil policy treats all references as unreadable.
type RedactionContext struct {
	EntityID string
	Policy   RedactionPolicy
}

// ProposalApprovalLease fences each approval attempt. The token is internal to
// the store and is never part of a wire response.
type ProposalApprovalLease struct {
	ProposalID string
	Token      string
}

// WikiSagaOperation records immutable ownership of deterministic actor rows
// written for one proposal approval or direct wiki publish. Replay may reuse an
// existing row only when the marker proves the same operation wrote it.
type WikiSagaOperation struct {
	OperationID    string
	ProposalID     string
	EntityID       string
	BaseVersion    uint64
	TargetVersion  uint64
	OwnerSpacePath string
	RevisionID     uint64
	ObservationIDs []string
	ClaimIDs       []string
	TombstoneIDs   []string
	LinkIDs        []string
}

// WikiProposalFilter restricts listing by stable entity IDs. A nil EntityIDs
// means any entity, an explicitly empty slice means none. An empty status means
// any status and a positive limit caps the response.
type WikiProposalFilter struct {
	EntityIDs []string
	Status    ProposalStatus
	Limit     int
}

// WikiProposalCandidate is a lightweight review candidate. Expired APPROVING
// rows are included so the inbox can reclaim them after a restart.
type WikiProposalCandidate struct {
	ProposalID string
	EntityID   string
	Status     ProposalStatus
	CreatedAt  time.Time
}

// Store persists stable collaboration records. Callers authorize operations and
// redact data at the boundary. Missing records return ErrNotFound.
type Store interface {
	// Version zero reads the latest document.
	GetWikiDocument(ctx context.Context, entityID string, version uint64) (WikiDocument, error)
	// PutWikiDocument appends baseVersion+1 if baseVersion is still current.
	// Base version zero creates the first version. Conflicts return ErrStaleWikiVersion.
	PutWikiDocument(ctx context.Context, baseVersion uint64, document WikiDocument) (WikiDocument, error)

	CreateWikiProposal(ctx context.Context, proposal WikiProposal) (WikiProposal, error)
	GetWikiProposal(ctx context.Context, proposalID string) (WikiProposal, error)
	ListWikiProposals(ctx context.Context, filter WikiProposalFilter) ([]WikiProposal, error)
	// ListWikiProposalCandidates returns lightweight PENDING candidates plus
	// APPROVING rows whose lease has expired, scoped to entityIDs when non-nil
	// and bounded by a positive limit. An explicitly empty slice returns none.
	ListWikiProposalCandidates(ctx context.Context, entityIDs []string, limit int) ([]WikiProposalCandidate, error)
	// AcquireProposalApproval atomically changes PENDING to APPROVING. Another
	// attempt returns ErrProposalNotPending while the lease is held.
	AcquireProposalApproval(ctx context.Context, proposalID string) (WikiProposal, ProposalApprovalLease, error)
	// ReleaseProposalApproval returns the current lease to PENDING after failure.
	ReleaseProposalApproval(ctx context.Context, lease ProposalApprovalLease) error
	// ReclaimStaleProposalApproval clears an expired APPROVING lease back to
	// PENDING. Active leases and non-APPROVING proposals are never changed.
	ReclaimStaleProposalApproval(ctx context.Context, proposalID string) (bool, error)
	// CommitProposalApproval checks the lease and proposal base version, appends
	// the new document, and marks the proposal APPROVED in one transaction.
	// The caller releases the lease if this operation fails.
	CommitProposalApproval(ctx context.Context, lease ProposalApprovalLease, document WikiDocument, reviewer protocol.CallerPrincipal, comment string) (WikiDocument, WikiProposal, error)
	// RejectWikiProposal atomically changes PENDING to REJECTED.
	RejectWikiProposal(ctx context.Context, proposalID string, reviewer protocol.CallerPrincipal, comment string) (WikiProposal, error)

	// PutWikiSagaOperation persists or updates the immutable Saga ownership marker.
	PutWikiSagaOperation(ctx context.Context, operation WikiSagaOperation) error
	// GetWikiSagaOperation returns ErrNotFound when no marker exists.
	GetWikiSagaOperation(ctx context.Context, operationID string) (WikiSagaOperation, error)

	GetUserDraft(ctx context.Context, ownerUserID, entityID string) (UserDraft, error)
	ListUserDrafts(ctx context.Context, ownerUserID string) ([]UserDraft, error)
	PutUserDraft(ctx context.Context, draft UserDraft) (UserDraft, error)
	DeleteUserDraft(ctx context.Context, ownerUserID, entityID string) error

	// CreateReviewComment accepts a parent only within the same target thread.
	CreateReviewComment(ctx context.Context, comment ReviewComment) (ReviewComment, error)
	ListReviewComments(ctx context.Context, target CommentTarget) ([]ReviewComment, error)
	// SetReviewCommentResolved scopes the update to target and clears ResolvedBy when reopened.
	SetReviewCommentResolved(ctx context.Context, target CommentTarget, commentID string, resolved bool, by protocol.CallerPrincipal) (ReviewComment, error)
	CountUnresolvedReviewComments(ctx context.Context, target CommentTarget) (int, error)

	Close() error
}
