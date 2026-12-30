package server

import (
	"encoding/json"
	"time"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	ErrCodeStaleWikiVersion               = "STALE_WIKI_VERSION"
	ErrCodeInvalidWikiSyntax              = "INVALID_WIKI_SYNTAX"
	ErrCodePartialVisibilityEditForbidden = "PARTIAL_VISIBILITY_EDIT_FORBIDDEN"
	ErrCodePathConflict                   = "PATH_CONFLICT"
	ErrCodeGovernanceHumanOnly            = "GOVERNANCE_HUMAN_ONLY"
)

// WikiReadResp is the hydrated, redacted representation. Empty collections are
// encoded as arrays for headings and timestamps and objects for hydration maps.
type WikiReadResp struct {
	EntityID           string                     `json:"entity_id"`
	OwnerSpacePath     string                     `json:"owner_space_path"`
	Version            uint64                     `json:"version"`
	ContentMarkdown    string                     `json:"content_markdown"`
	Headings           []collab.Heading           `json:"headings"`
	HasRedactedContent bool                       `json:"has_redacted_content"`
	HasUserDraft       bool                       `json:"has_user_draft"`
	Entities           map[string]WikiEntity      `json:"entities"`
	Claims             map[string]WikiClaim       `json:"claims"`
	Links              map[string]WikiLink        `json:"links"`
	Observations       map[string]WikiObservation `json:"observations"`
}

type WikiEntity struct {
	Name              string            `json:"name"`
	Visibility        domain.Visibility `json:"visibility"`
	SpacePath         string            `json:"space_path"`
	CanonicalEntityID string            `json:"canonical_entity_id,omitempty"`
}

type WikiClaim struct {
	Predicate string                 `json:"predicate"`
	Polarity  domain.Polarity        `json:"polarity"`
	Status    domain.EpistemicStatus `json:"status"`
}

type WikiLink struct {
	Status    domain.PeerLinkStatus `json:"status"`
	Version   uint64                `json:"version"`
	Predicate string                `json:"predicate"`
}

type WikiObservation struct {
	Title         string                  `json:"title,omitempty"`
	MediaCategory string                  `json:"media_category,omitempty"`
	BlobID        string                  `json:"blob_id,omitempty"`
	ExternalURL   string                  `json:"external_url,omitempty"`
	Timestamps    []domain.MediaTimestamp `json:"timestamps"`
}

type WikiPutReq struct {
	BaseVersion     uint64                   `json:"base_version"` //nolint:tmgocheck // optimistic-concurrency guard; 0 creates v1 and existing docs reject mismatch with 409
	ContentMarkdown string                   `json:"content_markdown"`
	Summary         string                   `json:"summary"`
	RetractLinks    []collab.RetractLinkSpec `json:"retract_links,omitempty"`
}

// WikiPutResp carries Document for an immediate commit (200), or Proposal for
// a queued edit (202). Content and structured edits must be visible to the reader.
type WikiPutResp struct {
	Document *collab.WikiDocument `json:"document,omitempty"`
	Proposal *collab.WikiProposal `json:"proposal,omitempty"`
}

type WikiProposalsResp struct {
	Proposals []collab.WikiProposal `json:"proposals"`
}

type WikiReviewReq struct {
	Approve bool   `json:"approve"`
	Comment string `json:"comment"`
}

type WikiReviewResp struct {
	Proposal collab.WikiProposal  `json:"proposal"`
	Document *collab.WikiDocument `json:"document,omitempty"`
}

type WikiValidationDetails struct {
	Errors []collab.ValidationError `json:"errors"`
}

type DraftPutReq struct {
	ContentMarkdown string `json:"content_markdown"`
	Summary         string `json:"summary"`
}

// DraftsResp lists the caller's drafts for currently readable entities. A
// single draft read or write returns a collab.UserDraft.
type DraftsResp struct {
	Drafts []collab.UserDraft `json:"drafts"`
}

type CommentAddReq struct {
	SpacePath       string                   `json:"space_path"`
	TargetKind      collab.CommentTargetKind `json:"target_kind,omitempty"`
	ParentCommentID string                   `json:"parent_comment_id,omitempty"`
	AnchorRef       string                   `json:"anchor_ref,omitempty"`
	Body            string                   `json:"body"`
}

// CommentResolveReq allows reopening a thread by sending resolved=false. The
// target kind is optional and defaults to SPACE_PENDING for space review routes.
type CommentResolveReq struct {
	SpacePath  string                   `json:"space_path"`
	TargetKind collab.CommentTargetKind `json:"target_kind,omitempty"`
	Resolved   bool                     `json:"resolved"`
}

// CommentsResp lists a review thread. Creation and resolution return a single
// collab.ReviewComment.
type CommentsResp struct {
	Comments []collab.ReviewComment `json:"comments"`
}

type InboxKind string

const (
	InboxPeerLinkSource InboxKind = "PEER_LINK_SOURCE"
	InboxPeerLinkTarget InboxKind = "PEER_LINK_TARGET"
	InboxSpacePending   InboxKind = "SPACE_PENDING"
	InboxWikiProposal   InboxKind = "WIKI_PROPOSAL"
	InboxOverlay        InboxKind = "OVERLAY"
)

// InboxPeerEndpoint describes the visible side of a peer link review.
type InboxPeerEndpoint struct {
	EntityID  string `json:"entity_id,omitempty"`
	SpacePath string `json:"space_path,omitempty"`
	Name      string `json:"name,omitempty"`
	Opaque    bool   `json:"opaque,omitempty"`
}

// InboxItem is a review summary discriminated by Kind. Space and wiki reviews
// carry UnresolvedCommentCount even at zero. Wiki reviews carry the redacted
// structured edits and retractions.
type InboxItem struct {
	Kind                   InboxKind                     `json:"kind"`
	SpacePath              string                        `json:"space_path"`
	EntityID               string                        `json:"entity_id,omitempty"`
	TargetEntityIDs        []string                      `json:"target_entity_ids"`
	Summary                string                        `json:"summary,omitempty"`
	AuthorPrincipal        *protocol.CallerPrincipal     `json:"author_principal,omitempty"`
	PendingID              string                        `json:"pending_id,omitempty"`
	ProposalID             string                        `json:"proposal_id,omitempty"`
	UnresolvedCommentCount *int                          `json:"unresolved_comment_count,omitempty"`
	PendingLedgerAdds      []collab.PendingLedgerAddSpec `json:"pending_ledger_adds"`
	RetractLinks           []collab.RetractLinkSpec      `json:"retract_links"`
	LinkID                 string                        `json:"link_id,omitempty"`
	Version                uint64                        `json:"version,omitempty"`
	Source                 *InboxPeerEndpoint            `json:"source,omitempty"`
	Target                 *InboxPeerEndpoint            `json:"target,omitempty"`
	Predicate              string                        `json:"predicate,omitempty"`
	IsModificationReview   bool                          `json:"is_modification_review,omitempty"`
	OverlayID              string                        `json:"overlay_id,omitempty"`
	Title                  string                        `json:"title,omitempty"`
	CurrentRev             uint64                        `json:"current_rev,omitempty"`
	DescriptionExcerpt     string                        `json:"description_excerpt,omitempty"`
	ChangeSummary          string                        `json:"change_summary,omitempty"`
}

// MarshalJSON always emits the structured Wiki edit lists for WIKI_PROPOSAL
// items, including empty arrays when no edits remain after redaction.
func (item InboxItem) MarshalJSON() ([]byte, error) {
	type inboxItemAlias InboxItem
	if item.Kind == InboxOverlay {
		// Overlay cards have no peer/wiki edit arrays. Keep their wire shape
		// deterministic and free of irrelevant null collections.
		type overlayInboxItem struct {
			Kind                   InboxKind `json:"kind"`
			SpacePath              string    `json:"space_path"`
			OverlayID              string    `json:"overlay_id"`
			Title                  string    `json:"title"`
			CurrentRev             uint64    `json:"current_rev"`
			DescriptionExcerpt     string    `json:"description_excerpt"`
			ChangeSummary          string    `json:"change_summary"`
			UnresolvedCommentCount *int      `json:"unresolved_comment_count"`
		}
		return json.Marshal(overlayInboxItem{
			Kind: item.Kind, SpacePath: item.SpacePath, OverlayID: item.OverlayID,
			Title: item.Title, CurrentRev: item.CurrentRev,
			DescriptionExcerpt: item.DescriptionExcerpt, ChangeSummary: item.ChangeSummary,
			UnresolvedCommentCount: item.UnresolvedCommentCount,
		})
	}
	if item.Kind != InboxWikiProposal {
		return json.Marshal(inboxItemAlias(item))
	}
	type wikiInboxItem struct {
		Kind                   InboxKind                     `json:"kind"`
		SpacePath              string                        `json:"space_path"`
		EntityID               string                        `json:"entity_id,omitempty"`
		Summary                string                        `json:"summary,omitempty"`
		AuthorPrincipal        *protocol.CallerPrincipal     `json:"author_principal,omitempty"`
		ProposalID             string                        `json:"proposal_id,omitempty"`
		UnresolvedCommentCount *int                          `json:"unresolved_comment_count,omitempty"`
		PendingLedgerAdds      []collab.PendingLedgerAddSpec `json:"pending_ledger_adds"`
		RetractLinks           []collab.RetractLinkSpec      `json:"retract_links"`
	}
	adds := item.PendingLedgerAdds
	if adds == nil {
		adds = []collab.PendingLedgerAddSpec{}
	}
	retracts := item.RetractLinks
	if retracts == nil {
		retracts = []collab.RetractLinkSpec{}
	}
	return json.Marshal(wikiInboxItem{
		Kind:                   item.Kind,
		SpacePath:              item.SpacePath,
		EntityID:               item.EntityID,
		Summary:                item.Summary,
		AuthorPrincipal:        item.AuthorPrincipal,
		ProposalID:             item.ProposalID,
		UnresolvedCommentCount: item.UnresolvedCommentCount,
		PendingLedgerAdds:      adds,
		RetractLinks:           retracts,
	})
}

// InboxResp carries an empty Items array if there are no visible tasks.
type InboxResp struct {
	Items []InboxItem `json:"items"`
}

// SessionResp reports the browser session expiry. The token is sent in the cookie.
type SessionResp struct {
	ExpiresAt time.Time `json:"expires_at"`
}

type ArchiveSpaceHTTPReq domain.ArchiveSpaceReq

type ArchiveEntitiesHTTPReq domain.ArchiveEntitiesReq

// RestoreArchivedHTTPReq includes the optional ledger follow-up after the
// catalog actor restores the requested space or entity.
type RestoreArchivedHTTPReq struct {
	Kind               domain.ArchiveKind `json:"kind"`
	ID                 string             `json:"id"`
	ToSpacePath        string             `json:"to_space_path,omitempty"`
	WithParents        bool               `json:"with_parents,omitempty"`
	RestoreLocalClaims bool               `json:"restore_local_claims,omitempty"`
}

// ArchiveBinResp carries rows visible to the caller. An empty result is an array.
type ArchiveBinResp struct {
	Items []domain.ArchivedCatalogItem `json:"items"`
}
