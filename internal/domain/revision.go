package domain

import (
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

// WriteMutation is the atomic bundle of ontology and evidence changes submitted in one write.
type WriteMutation struct {
	CaseID       string          `json:"case_id,omitempty"`
	Observations []Observation   `json:"observations,omitempty"`
	Mentions     []ScopedMention `json:"mentions,omitempty"`
	Claims       []Claim         `json:"claims,omitempty"`
	MentionLinks []MentionLink   `json:"mention_links,omitempty"`
	Tombstones   []Tombstone     `json:"tombstones,omitempty"`
	Terms        []TermDef       `json:"terms,omitempty"`
	Rules        []RuleDef       `json:"rules,omitempty"`
}

func (m WriteMutation) IsEmpty() bool {
	return len(m.Observations) == 0 &&
		len(m.Mentions) == 0 &&
		len(m.Claims) == 0 &&
		len(m.MentionLinks) == 0 &&
		len(m.Tombstones) == 0 &&
		len(m.Terms) == 0 &&
		len(m.Rules) == 0
}

type PendingStatus string

const (
	PendingQueued   PendingStatus = "PENDING"
	PendingApproved PendingStatus = "APPROVED"
	PendingRejected PendingStatus = "REJECTED"
)

type ReviewAnnotation struct {
	Reviewer    protocol.CallerPrincipal `json:"reviewer"`
	Decision    PendingStatus            `json:"decision"`
	Comment     string                   `json:"comment"`
	ReviewedSeq uint64                   `json:"reviewed_seq"`
}

// PendingHoist records durable hoist provenance attached to a queued ancestor revision.
type PendingHoist struct {
	OpID              string `json:"op_id"`
	FromSpace         string `json:"from_space"`
	AncestorSpace     string `json:"ancestor_space,omitempty"`
	CanonicalEntityID string `json:"canonical_entity_id"`
	GlobalAnchorID    string `json:"global_anchor_id"`
}

type PendingRevision struct {
	ID          string                   `json:"id"`
	SpacePath   string                   `json:"space_path"`
	ViaSymlink  string                   `json:"via_symlink,omitempty"`
	ViaLinkID   string                   `json:"via_link_id,omitempty"`
	FromSpace   string                   `json:"from_space,omitempty"`
	Hoist       *PendingHoist            `json:"hoist,omitempty"`
	Author      protocol.CallerPrincipal `json:"author"`
	Summary     string                   `json:"summary"`
	Mutation    WriteMutation            `json:"mutation"`
	QueuedSeq   uint64                   `json:"queued_seq"`
	Status      PendingStatus            `json:"status"`
	Annotation  *ReviewAnnotation        `json:"annotation,omitempty"`
}

type Revision struct {
	RevID             uint64                   `json:"rev_id"`
	SpacePath         string                   `json:"space_path"`
	ViaSymlink        string                   `json:"via_symlink,omitempty"`
	Author            protocol.CallerPrincipal `json:"author"`
	IsBot             bool                     `json:"is_bot"`
	BatchID           string                   `json:"batch_id,omitempty"`
	Summary           string                   `json:"summary"`
	ApprovedBy        *ReviewAnnotation        `json:"approved_by,omitempty"`
	EffectiveOntology *EffectiveOntology       `json:"effective_ontology,omitempty"`
	CommittedAtSeq    uint64                   `json:"committed_at_seq"`
	AddedObsIDs       []string                 `json:"added_obs_ids,omitempty"`
	AddedClaimIDs     []string                 `json:"added_claim_ids,omitempty"`
	AddedLinkIDs      []string                 `json:"added_link_ids,omitempty"`
	AddedTombstoneIDs []string                 `json:"added_tombstone_ids,omitempty"`
}

type FactStatusDiff struct {
	FactKey      string          `json:"fact_key"`
	BeforeStatus EpistemicStatus `json:"before_status"`
	AfterStatus  EpistemicStatus `json:"after_status"`
	AddedRoots   []string        `json:"added_roots,omitempty"`
	RemovedRoots []string        `json:"removed_roots,omitempty"`
}

type RevisionDiff struct {
	FromRevID uint64           `json:"from_rev_id"`
	ToRevID   uint64           `json:"to_rev_id"`
	Changes   []FactStatusDiff `json:"changes,omitempty"`
}

func cloneReviewAnnotation(a *ReviewAnnotation) *ReviewAnnotation {
	if a == nil {
		return nil
	}
	copied := *a
	return &copied
}

func cloneWriteMutation(m WriteMutation) WriteMutation {
	out := WriteMutation{CaseID: m.CaseID}
	if len(m.Observations) > 0 {
		out.Observations = make([]Observation, len(m.Observations))
		for i, obs := range m.Observations {
			obs.CitesObsIDs = slices.Clone(obs.CitesObsIDs)
			out.Observations[i] = obs
		}
	}
	if len(m.Mentions) > 0 {
		out.Mentions = slices.Clone(m.Mentions)
	}
	if len(m.Claims) > 0 {
		out.Claims = make([]Claim, len(m.Claims))
		for i, claim := range m.Claims {
			claim.ArgMentionIDs = slices.Clone(claim.ArgMentionIDs)
			claim.ScalarArgIndexes = slices.Clone(claim.ScalarArgIndexes)
			out.Claims[i] = claim
		}
	}
	if len(m.MentionLinks) > 0 {
		out.MentionLinks = slices.Clone(m.MentionLinks)
	}
	if len(m.Tombstones) > 0 {
		out.Tombstones = slices.Clone(m.Tombstones)
	}
	if len(m.Terms) > 0 {
		out.Terms = make([]TermDef, len(m.Terms))
		for i, term := range m.Terms {
			term.Roles = slices.Clone(term.Roles)
			out.Terms[i] = term
		}
	}
	if len(m.Rules) > 0 {
		out.Rules = slices.Clone(m.Rules)
	}
	return out
}

func cloneRevision(rev Revision) Revision {
	out := rev
	out.ApprovedBy = cloneReviewAnnotation(rev.ApprovedBy)
	if rev.EffectiveOntology != nil {
		snapshot := cloneEffectiveOntology(*rev.EffectiveOntology)
		out.EffectiveOntology = &snapshot
	}
	out.AddedObsIDs = slices.Clone(rev.AddedObsIDs)
	out.AddedClaimIDs = slices.Clone(rev.AddedClaimIDs)
	out.AddedLinkIDs = slices.Clone(rev.AddedLinkIDs)
	out.AddedTombstoneIDs = slices.Clone(rev.AddedTombstoneIDs)
	return out
}

func clonePendingRevision(p PendingRevision) PendingRevision {
	out := p
	out.Mutation = cloneWriteMutation(p.Mutation)
	out.Annotation = cloneReviewAnnotation(p.Annotation)
	if p.Hoist != nil {
		hoist := *p.Hoist
		out.Hoist = &hoist
	}
	return out
}

// CloneApplyResult deep-copies an ApplyResult for durable operation replay.
func CloneApplyResult(r ApplyResult) ApplyResult {
	out := r
	if r.Revision != nil {
		rev := cloneRevision(*r.Revision)
		out.Revision = &rev
	}
	if r.Pending != nil {
		pending := clonePendingRevision(*r.Pending)
		out.Pending = &pending
	}
	out.FlaggedReceiptIDs = slices.Clone(r.FlaggedReceiptIDs)
	out.ReopenedInquiries = slices.Clone(r.ReopenedInquiries)
	out.SupersededInquiries = slices.Clone(r.SupersededInquiries)
	return out
}
