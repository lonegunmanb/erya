package domain

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type SourceKind string

const (
	SourceDirectRecord      SourceKind = "DIRECT_RECORD"
	SourceFirsthandWitness  SourceKind = "FIRSTHAND_WITNESS"
	SourceHearsayRepost     SourceKind = "HEARSAY_REPOST"
	SourceKindDirectRecord  SourceKind = SourceDirectRecord
	SourceKindFirsthand     SourceKind = SourceFirsthandWitness
	SourceKindHearsayRepost SourceKind = SourceHearsayRepost
)

type Observation struct {
	ID          string                   `json:"id"`
	SpacePath   string                   `json:"space_path"`
	SourceID    string                   `json:"source_id"`
	SourceKind  SourceKind               `json:"source_kind"`
	CitesObsIDs []string                 `json:"cites_obs_ids,omitempty"`
	Excerpt     string                   `json:"excerpt"`
	Seq         uint64                   `json:"seq"`
	Author      protocol.CallerPrincipal `json:"author"`
}

type ScopedMention struct {
	ID            string `json:"id"`
	ObsID         string `json:"obs_id"`
	EntityKind    string `json:"entity_kind"`
	SurfaceText   string `json:"surface_text"`
	HoistedAnchor string `json:"hoisted_anchor,omitempty"`
	Seq           uint64 `json:"seq"`
}

type Polarity string

const (
	PolarityPositive Polarity = "POSITIVE"
	PolarityNegative Polarity = "NEGATIVE"
)

type Claim struct {
	ID            string                   `json:"id"`
	ObsID         string                   `json:"obs_id"`
	Predicate     string                   `json:"predicate"`
	ArgMentionIDs []string                 `json:"arg_mention_ids"`
	Polarity      Polarity                 `json:"polarity"`
	Seq           uint64                   `json:"seq"`
	Author        protocol.CallerPrincipal `json:"author"`
}

type MentionLinkKind string

const (
	MentionPossiblySame MentionLinkKind = "POSSIBLY_SAME"
	MentionSameAs       MentionLinkKind = "SAME_AS"
	MentionCannotLink   MentionLinkKind = "CANNOT_LINK"
)

type MentionLink struct {
	ID             string                   `json:"id"`
	ObsID          string                   `json:"obs_id"`
	LeftMentionID  string                   `json:"left_mention_id"`
	RightMentionID string                   `json:"right_mention_id"`
	Kind           MentionLinkKind          `json:"kind"`
	Seq            uint64                   `json:"seq"`
	Author         protocol.CallerPrincipal `json:"author"`
}

type TombstoneTargetKind string

const (
	TargetObservation    TombstoneTargetKind = "OBSERVATION"
	TargetClaim          TombstoneTargetKind = "CLAIM"
	TargetMentionLink    TombstoneTargetKind = "MENTION_LINK"
	TargetTombstone      TombstoneTargetKind = "TOMBSTONE"
	TombstoneObservation                     = TargetObservation
	TombstoneClaim                           = TargetClaim
	TombstoneMentionLink                     = TargetMentionLink
	TombstoneTombstone                       = TargetTombstone
)

type Tombstone struct {
	ID         string                   `json:"id"`
	TargetKind TombstoneTargetKind      `json:"target_kind"`
	TargetID   string                   `json:"target_id"`
	Reason     string                   `json:"reason"`
	Seq        uint64                   `json:"seq"`
	Author     protocol.CallerPrincipal `json:"author"`
}

// EvidenceOntology is a compact JSON-compatible projection of dynamic ontology
// terms sufficient for evidence validation. It also decodes merged
// EffectiveOntology JSON payloads owned by sibling slice 010.
type EvidenceOntology struct {
	Terms map[string]EvidenceTerm `json:"terms,omitempty"`
}

type EvidenceTerm struct {
	Name      string         `json:"name,omitempty"`
	Kind      string         `json:"kind,omitempty"`
	Roles     []EvidenceRole `json:"roles,omitempty"`
	Lifecycle string         `json:"lifecycle,omitempty"`
}

type EvidenceRole struct {
	Name       string `json:"name,omitempty"`
	EntityKind string `json:"entity_kind,omitempty"`
}

func decodeEvidenceOntology(onto any, sentinel error) (EvidenceOntology, error) {
	if onto == nil {
		return EvidenceOntology{}, nil
	}
	if eo, ok := onto.(EvidenceOntology); ok {
		return eo, nil
	}
	raw, err := json.Marshal(onto)
	if err != nil {
		return EvidenceOntology{}, fmt.Errorf("%w: encode ontology: %w", sentinel, err)
	}
	var decoded EvidenceOntology
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return EvidenceOntology{}, fmt.Errorf("%w: decode ontology: %w", sentinel, err)
	}
	return decoded, nil
}

func findOntologyTerm(onto EvidenceOntology, name string) (EvidenceTerm, bool) {
	if onto.Terms == nil {
		return EvidenceTerm{}, false
	}
	term, ok := onto.Terms[name]
	if !ok {
		return EvidenceTerm{}, false
	}
	if term.Name == "" {
		term.Name = name
	}
	return term, true
}

func isActiveEntityKindTerm(term EvidenceTerm) bool {
	if term.Lifecycle == "DEPRECATED" {
		return false
	}
	return term.Kind == "ENTITY_KIND" || term.Kind == "entity_kind"
}

func isActivePredicateTerm(term EvidenceTerm) bool {
	if term.Lifecycle == "DEPRECATED" {
		return false
	}
	return term.Kind == "PREDICATE" || term.Kind == "predicate"
}

func evidenceIsBlank(s string) bool {
	return strings.TrimSpace(s) == ""
}

func isValidScopedMentionID(id string) bool {
	idx := strings.IndexByte(id, ':')
	if idx <= 0 || idx >= len(id)-1 {
		return false
	}
	return !evidenceIsBlank(id[:idx]) && !evidenceIsBlank(id[idx+1:])
}

func evidenceValidSourceKind(kind SourceKind) bool {
	switch kind {
	case SourceDirectRecord, SourceFirsthandWitness, SourceHearsayRepost:
		return true
	default:
		return false
	}
}

func evidenceValidPolarity(polarity Polarity) bool {
	switch polarity {
	case PolarityPositive, PolarityNegative:
		return true
	default:
		return false
	}
}

func evidenceValidMentionLinkKind(kind MentionLinkKind) bool {
	switch kind {
	case MentionPossiblySame, MentionSameAs, MentionCannotLink:
		return true
	default:
		return false
	}
}

func evidenceValidTombstoneTargetKind(kind TombstoneTargetKind) bool {
	switch kind {
	case TargetObservation, TargetClaim, TargetMentionLink, TargetTombstone:
		return true
	default:
		return false
	}
}

func validateEvidenceAuthor(author protocol.CallerPrincipal, sentinel error) error {
	if err := author.Validate(); err != nil {
		return fmt.Errorf("%w: author: %w", sentinel, err)
	}
	return nil
}

func validateObservationPayload(obs Observation) error {
	if evidenceIsBlank(obs.ID) || evidenceIsBlank(obs.SpacePath) || evidenceIsBlank(obs.SourceID) || evidenceIsBlank(obs.Excerpt) {
		return fmt.Errorf("%w: missing required field", ErrInvalidObservation)
	}
	if _, err := NormalizeSpacePath(obs.SpacePath); err != nil {
		return fmt.Errorf("%w: invalid space path: %w", ErrInvalidObservation, err)
	}
	if !evidenceValidSourceKind(obs.SourceKind) {
		return fmt.Errorf("%w: unsupported source kind %q", ErrInvalidObservation, obs.SourceKind)
	}
	for _, cited := range obs.CitesObsIDs {
		if evidenceIsBlank(cited) {
			return fmt.Errorf("%w: blank cited observation ID", ErrInvalidObservation)
		}
	}
	return validateEvidenceAuthor(obs.Author, ErrInvalidObservation)
}

func validateMentionPayload(onto EvidenceOntology, mention ScopedMention) error {
	if !isValidScopedMentionID(mention.ID) || evidenceIsBlank(mention.ObsID) ||
		evidenceIsBlank(mention.EntityKind) || evidenceIsBlank(mention.SurfaceText) {
		return fmt.Errorf("%w: missing or malformed field", ErrInvalidMention)
	}
	term, ok := findOntologyTerm(onto, mention.EntityKind)
	if !ok || !isActiveEntityKindTerm(term) {
		return fmt.Errorf("%w: unknown entity kind %q", ErrInvalidMention, mention.EntityKind)
	}
	return nil
}

func validateClaimArg(mentionID, roleKind string, l SpaceLedger) error {
	if evidenceIsBlank(mentionID) {
		return fmt.Errorf("%w: blank argument", ErrInvalidClaim)
	}
	if roleKind == "" || roleKind == "string" {
		return nil
	}
	if !isValidScopedMentionID(mentionID) {
		return fmt.Errorf("%w: entity argument %q must be scoped", ErrInvalidClaim, mentionID)
	}
	if mention, ok := l.Mentions[mentionID]; ok && mention.EntityKind != roleKind {
		return fmt.Errorf("%w: argument %q has kind %q, want %q", ErrInvalidClaim, mentionID, mention.EntityKind, roleKind)
	}
	return nil
}

func validateClaimPayload(l SpaceLedger, onto EvidenceOntology, claim Claim) error {
	if evidenceIsBlank(claim.ID) || evidenceIsBlank(claim.ObsID) || evidenceIsBlank(claim.Predicate) || !evidenceValidPolarity(claim.Polarity) {
		return fmt.Errorf("%w: missing or malformed field", ErrInvalidClaim)
	}
	if err := validateEvidenceAuthor(claim.Author, ErrInvalidClaim); err != nil {
		return err
	}
	term, ok := findOntologyTerm(onto, claim.Predicate)
	if !ok || !isActivePredicateTerm(term) {
		return fmt.Errorf("%w: unknown predicate %q", ErrInvalidClaim, claim.Predicate)
	}
	if len(claim.ArgMentionIDs) != len(term.Roles) {
		return fmt.Errorf("%w: predicate %q arity %d, got %d", ErrInvalidClaim, claim.Predicate, len(term.Roles), len(claim.ArgMentionIDs))
	}
	for i, arg := range claim.ArgMentionIDs {
		if err := validateClaimArg(arg, term.Roles[i].EntityKind, l); err != nil {
			return err
		}
	}
	return nil
}

func validateMentionLinkPayload(link MentionLink) error {
	if evidenceIsBlank(link.ID) || evidenceIsBlank(link.ObsID) || !evidenceValidMentionLinkKind(link.Kind) ||
		!isValidScopedMentionID(link.LeftMentionID) || !isValidScopedMentionID(link.RightMentionID) {
		return fmt.Errorf("%w: missing or malformed field", ErrInvalidMentionLink)
	}
	return validateEvidenceAuthor(link.Author, ErrInvalidMentionLink)
}

func validateTombstonePayload(tombstone Tombstone) error {
	if evidenceIsBlank(tombstone.ID) || evidenceIsBlank(tombstone.TargetID) || evidenceIsBlank(tombstone.Reason) ||
		!evidenceValidTombstoneTargetKind(tombstone.TargetKind) {
		return fmt.Errorf("%w: missing or malformed field", ErrInvalidTombstone)
	}
	return validateEvidenceAuthor(tombstone.Author, ErrInvalidTombstone)
}
