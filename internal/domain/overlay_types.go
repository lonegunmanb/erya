package domain

import (
	"errors"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type OverlayStatus string

const (
	OverlayDraft         OverlayStatus = "DRAFT"
	OverlayPendingReview OverlayStatus = "PENDING_REVIEW"
	OverlayApplied       OverlayStatus = "APPLIED"
	OverlayDiscarded     OverlayStatus = "DISCARDED"
)

var (
	ErrInvalidOverlayID             = errors.New("invalid overlay ID")
	ErrOverlayEmpty                 = errors.New("overlay is empty")
	ErrOverlayTerminal              = errors.New("overlay is in a terminal state")
	ErrSpaceArchived                = errors.New("space is archived")
	ErrOverlayReviewRequired        = errors.New("overlay requires review")
	ErrStaleOverlayRevision         = errors.New("stale overlay revision")
	errOverlayPendingImplementation = errors.New("overlay behavior pending implementation")
)

type OverlayMeta struct {
	OverlayID           string                   `json:"overlay_id"`
	SpacePath           string                   `json:"space_path"`
	Title               string                   `json:"title"`
	DescriptionMarkdown string                   `json:"description_markdown"`
	DescriptionVersion  uint64                   `json:"description_version"`
	AuthorPrincipal     protocol.CallerPrincipal `json:"author_principal"`
	BaseRevID           uint64                   `json:"base_rev_id"`
	Status              OverlayStatus            `json:"status"`
	CurrentRev          uint64                   `json:"current_rev"`
	AppliedRevisionID   uint64                   `json:"applied_revision_id,omitempty"`
	CreatedAt           string                   `json:"created_at"`
	UpdatedAt           string                   `json:"updated_at"`
	UpdatedBy           string                   `json:"updated_by"`
}

type OverlayRetractLink struct {
	Kind    string `json:"kind"`
	ClaimID string `json:"claim_id,omitempty"`
	LinkID  string `json:"link_id,omitempty"`
	Reason  string `json:"reason"`
}

type OverlayWikiDoc struct {
	EntityID        string               `json:"entity_id"`
	BaseVersion     uint64               `json:"base_version"`
	ContentMarkdown string               `json:"content_markdown"`
	Summary         string               `json:"summary,omitempty"`
	RetractLinks    []OverlayRetractLink `json:"retract_links,omitempty"`
	Deleted         bool                 `json:"deleted,omitempty"`
}

type OverlayItemKind string

const (
	ItemEntityReg       OverlayItemKind = "ENTITY_REG"
	ItemWikiDoc         OverlayItemKind = "WIKI_DOC"
	ItemObservation     OverlayItemKind = "OBSERVATION"
	ItemClaim           OverlayItemKind = "CLAIM"
	ItemMention         OverlayItemKind = "MENTION"
	ItemMentionLink     OverlayItemKind = "MENTION_LINK"
	ItemTombstone       OverlayItemKind = "TOMBSTONE"
	ItemPeerLinkPropose OverlayItemKind = "PEER_LINK_PROPOSE"
	ItemPeerLinkRevoke  OverlayItemKind = "PEER_LINK_REVOKE"
	ItemTermDef         OverlayItemKind = "TERM_DEF"
	ItemRuleDef         OverlayItemKind = "RULE_DEF"
	ItemPrincipleCard   OverlayItemKind = "PRINCIPLE_CARD"
)

// OverlayItem carries the payload selected by Kind.
type OverlayItem struct {
	Kind            OverlayItemKind     `json:"kind"`
	EntityReg       *EntityMeta         `json:"entity_reg,omitempty"`
	WikiDoc         *OverlayWikiDoc     `json:"wiki_doc,omitempty"`
	Observation     *Observation        `json:"observation,omitempty"`
	Claim           *Claim              `json:"claim,omitempty"`
	Mention         *ScopedMention      `json:"mention,omitempty"`
	MentionLink     *MentionLink        `json:"mention_link,omitempty"`
	Tombstone       *Tombstone          `json:"tombstone,omitempty"`
	PeerLinkPropose *ProposePeerLinkReq `json:"peer_link_propose,omitempty"`
	PeerLinkRevoke  *RevokePeerLinkReq  `json:"peer_link_revoke,omitempty"`
	TermDef         *TermDef            `json:"term_def,omitempty"`
	RuleDef         *RuleDef            `json:"rule_def,omitempty"`
	PrincipleCard   *PrincipleCard      `json:"principle_card,omitempty"`
}

type OverlayRevision struct {
	Rev             uint64                   `json:"rev"`
	ParentRev       uint64                   `json:"parent_rev"`
	RestoredFromRev uint64                   `json:"restored_from_rev,omitempty"`
	AuthorPrincipal protocol.CallerPrincipal `json:"author_principal"`
	Summary         string                   `json:"summary"`
	ItemCount       int                      `json:"item_count"`
	CreatedAt       string                   `json:"created_at"`
}

type OverlayItemOpKind string

const (
	OverlayUpsert OverlayItemOpKind = "UPSERT"
	OverlayDelete OverlayItemOpKind = "DELETE"
)

type OverlayItemOp struct {
	Kind    OverlayItemOpKind `json:"op"`
	ItemKey string            `json:"item_key"`
	Item    *OverlayItem      `json:"item,omitempty"`
}

func ValidateOverlayID(string) error { return errOverlayPendingImplementation }

func (OverlayItem) ItemKey() string { return "" }

func CloneOverlayItem(OverlayItem) OverlayItem { return OverlayItem{} }
