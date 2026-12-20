package domain

import (
	"strconv"
	"strings"
)

type EpistemicStatus string

const (
	StatusUnknown   EpistemicStatus = "UNKNOWN"
	StatusSupported EpistemicStatus = "SUPPORTED"
	StatusRefuted   EpistemicStatus = "REFUTED"
	StatusContested EpistemicStatus = "CONTESTED"
	StatusWithdrawn EpistemicStatus = "WITHDRAWN"
)

// BaselineFact carries read-only facts inherited from an ancestor space's PublicBaseline or pushed via symlink projection.
type BaselineFact struct {
	Predicate         string   `json:"predicate"`
	Args              []string `json:"args"`
	RootObsIDs        []string `json:"root_obs_ids"`
	OriginSpace       string   `json:"origin_space"`
	EntityRoleIndexes []int    `json:"entity_role_indexes,omitempty"`
	EntityRoleKinds   []string `json:"entity_role_kinds,omitempty"`
}

type GroundedFact struct {
	FactKey              string          `json:"fact_key"`
	Predicate            string          `json:"predicate"`
	Args                 []string        `json:"args"`
	Status               EpistemicStatus `json:"status"`
	SupportingRootObsIDs []string        `json:"supporting_root_obs_ids,omitempty"`
	RefutingRootObsIDs   []string        `json:"refuting_root_obs_ids,omitempty"`
	TriggeredRuleIDs     []string        `json:"triggered_rule_ids,omitempty"`
	ProofCount           int             `json:"proof_count"`
}

type InquiryStatus string

const (
	InquiryOpen                InquiryStatus = "OPEN"
	InquiryAnswered            InquiryStatus = "ANSWERED"
	InquirySuperseded          InquiryStatus = "SUPERSEDED_BY_EVIDENCE"
	InquiryReopenedNeedsReview InquiryStatus = "REOPENED_NEEDS_REVIEW"
)

type Inquiry struct {
	ID                  string        `json:"id"`
	Question            string        `json:"question"`
	TargetFactKey       string        `json:"target_fact_key,omitempty"`
	SupersedingFactKeys []string      `json:"superseding_fact_keys,omitempty"`
	Status              InquiryStatus `json:"status"`
	AnsweredByObsIDs    []string      `json:"answered_by_obs_ids,omitempty"`
	LeaseEpoch          uint64        `json:"lease_epoch"`
}

type JudgmentReceipt struct {
	ID               string   `json:"id"`
	Summary          string   `json:"summary"`
	DependedFactKeys []string `json:"depended_fact_keys"`
	DependedObsIDs   []string `json:"depended_obs_ids,omitempty"`
	NeedsReview      bool     `json:"needs_review"`
	ReviewReason     string   `json:"review_reason,omitempty"`
}

func CanonicalFactKey(predicate string, args []string) string {
	var b strings.Builder
	b.WriteString(predicate)
	b.WriteByte('(')
	for i, arg := range args {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Quote(arg))
	}
	b.WriteByte(')')
	return b.String()
}
