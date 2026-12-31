package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type OverlayStatus string

const (
	OverlayDraft         OverlayStatus = "DRAFT"
	OverlayPendingReview OverlayStatus = "PENDING_REVIEW"
	OverlayApplied       OverlayStatus = "APPLIED"
	OverlayDiscarded     OverlayStatus = "DISCARDED"

	overlayIdempotencyKeyMax = 128
)

var (
	ErrInvalidOverlayID      = errors.New("invalid overlay ID")
	ErrOverlayEmpty          = errors.New("overlay is empty")
	ErrOverlayTerminal       = errors.New("overlay is in a terminal state")
	ErrSpaceArchived         = errors.New("space is archived")
	ErrOverlayReviewRequired = errors.New("overlay requires review")
	ErrStaleOverlayRevision  = errors.New("stale overlay revision")
)

type OverlayMeta struct {
	IdempotencyKey      string                   `json:"idempotency_key,omitempty"`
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

// ValidateOverlayIdempotencyKey checks the optional overlay creation key.
func ValidateOverlayIdempotencyKey(key string) error {
	if key == "" {
		return nil
	}
	if len(key) > overlayIdempotencyKeyMax {
		return fmt.Errorf("%w: overlay idempotency key exceeds %d characters", ErrInvalidInput, overlayIdempotencyKeyMax)
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == ':' || c == '_' || c == '-' {
			continue
		}
		return fmt.Errorf("%w: overlay idempotency key contains invalid character at byte %d", ErrInvalidInput, i)
	}
	return nil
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

const (
	overlayIDPrefix = "ov_"
	overlayIDHexLen = 12
)

func ValidateOverlayID(id string) error {
	if len(id) != len(overlayIDPrefix)+overlayIDHexLen || !strings.HasPrefix(id, overlayIDPrefix) {
		return ErrInvalidOverlayID
	}
	for i := len(overlayIDPrefix); i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return ErrInvalidOverlayID
		}
	}
	return nil
}

func (item OverlayItem) ItemKey() string {
	id := item.overlayItemID()
	if id == "" {
		if item.Kind == "" {
			return ""
		}
		return string(item.Kind)
	}
	return string(item.Kind) + ":" + id
}

func (item OverlayItem) overlayItemID() string {
	switch item.Kind {
	case ItemEntityReg:
		if item.EntityReg != nil {
			return item.EntityReg.EntityID
		}
	case ItemWikiDoc:
		if item.WikiDoc != nil {
			return item.WikiDoc.EntityID
		}
	case ItemObservation:
		if item.Observation != nil {
			return item.Observation.ID
		}
	case ItemClaim:
		if item.Claim != nil {
			return item.Claim.ID
		}
	case ItemMention:
		if item.Mention != nil {
			return item.Mention.ID
		}
	case ItemMentionLink:
		if item.MentionLink != nil {
			return item.MentionLink.ID
		}
	case ItemTombstone:
		if item.Tombstone != nil {
			return item.Tombstone.ID
		}
	case ItemPeerLinkPropose:
		if item.PeerLinkPropose != nil {
			return item.PeerLinkPropose.LinkID
		}
	case ItemPeerLinkRevoke:
		if item.PeerLinkRevoke != nil {
			return item.PeerLinkRevoke.LinkID
		}
	case ItemTermDef:
		if item.TermDef != nil {
			return item.TermDef.Name
		}
	case ItemRuleDef:
		if item.RuleDef != nil {
			return item.RuleDef.ID
		}
	case ItemPrincipleCard:
		if item.PrincipleCard != nil {
			return item.PrincipleCard.ID
		}
	}
	return ""
}

func CloneOverlayItem(item OverlayItem) OverlayItem {
	out := OverlayItem{Kind: item.Kind}
	if item.EntityReg != nil {
		cloned := *item.EntityReg
		out.EntityReg = &cloned
	}
	if item.WikiDoc != nil {
		cloned := *item.WikiDoc
		cloned.RetractLinks = slices.Clone(item.WikiDoc.RetractLinks)
		out.WikiDoc = &cloned
	}
	if item.Observation != nil {
		cloned := *item.Observation
		cloned.CitesObsIDs = slices.Clone(item.Observation.CitesObsIDs)
		cloned.Timestamps = slices.Clone(item.Observation.Timestamps)
		out.Observation = &cloned
	}
	if item.Claim != nil {
		cloned := *item.Claim
		cloned.ArgMentionIDs = slices.Clone(item.Claim.ArgMentionIDs)
		cloned.ScalarArgIndexes = slices.Clone(item.Claim.ScalarArgIndexes)
		out.Claim = &cloned
	}
	if item.Mention != nil {
		cloned := *item.Mention
		out.Mention = &cloned
	}
	if item.MentionLink != nil {
		cloned := *item.MentionLink
		out.MentionLink = &cloned
	}
	if item.Tombstone != nil {
		cloned := *item.Tombstone
		out.Tombstone = &cloned
	}
	if item.PeerLinkPropose != nil {
		cloned := *item.PeerLinkPropose
		out.PeerLinkPropose = &cloned
	}
	if item.PeerLinkRevoke != nil {
		cloned := *item.PeerLinkRevoke
		out.PeerLinkRevoke = &cloned
	}
	if item.TermDef != nil {
		cloned := cloneTermDef(*item.TermDef)
		out.TermDef = &cloned
	}
	if item.RuleDef != nil {
		cloned := cloneRuleDef(*item.RuleDef)
		out.RuleDef = &cloned
	}
	if item.PrincipleCard != nil {
		cloned := clonePrincipleCard(*item.PrincipleCard)
		out.PrincipleCard = &cloned
	}
	return out
}
