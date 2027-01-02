package domain

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type SourceKind string

const (
	SourceDirectRecord     SourceKind = "DIRECT_RECORD"
	SourceFirsthandWitness SourceKind = "FIRSTHAND_WITNESS"
	SourceHearsayRepost    SourceKind = "HEARSAY_REPOST"
)

type Observation struct {
	ID            string                   `json:"id"`
	SpacePath     string                   `json:"space_path"`
	SourceID      string                   `json:"source_id"`
	SourceKind    SourceKind               `json:"source_kind"`
	CitesObsIDs   []string                 `json:"cites_obs_ids,omitempty"`
	Excerpt       string                   `json:"excerpt"`
	Seq           uint64                   `json:"seq"`
	Author        protocol.CallerPrincipal `json:"author"`
	Title         string                   `json:"title,omitempty"`
	BlobID        string                   `json:"blob_id,omitempty"`
	ExternalURL   string                   `json:"external_url,omitempty"`
	MediaCategory string                   `json:"media_category,omitempty"`
	Timestamps    []MediaTimestamp         `json:"timestamps,omitempty"`
}

type ScopedMention struct {
	ID          string `json:"id"`
	ObsID       string `json:"obs_id"`
	EntityKind  string `json:"entity_kind"`
	SurfaceText string `json:"surface_text"`
	Seq         uint64 `json:"seq"`
	SurfaceOnly bool   `json:"surface_only,omitempty"`
}

type Polarity string

const (
	PolarityPositive Polarity = "POSITIVE"
	PolarityNegative Polarity = "NEGATIVE"
)

type Claim struct {
	ID               string                   `json:"id"`
	ObsID            string                   `json:"obs_id"`
	Predicate        string                   `json:"predicate"`
	ArgMentionIDs    []string                 `json:"arg_mention_ids"`
	ScalarArgIndexes []int                    `json:"scalar_arg_indexes,omitempty"`
	Polarity         Polarity                 `json:"polarity"`
	Seq              uint64                   `json:"seq"`
	Author           protocol.CallerPrincipal `json:"author"`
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
	TargetObservation TombstoneTargetKind = "OBSERVATION"
	TargetClaim       TombstoneTargetKind = "CLAIM"
	TargetMentionLink TombstoneTargetKind = "MENTION_LINK"
	TargetTombstone   TombstoneTargetKind = "TOMBSTONE"
)

type Tombstone struct {
	ID             string                   `json:"id"`
	TargetKind     TombstoneTargetKind      `json:"target_kind"`
	TargetID       string                   `json:"target_id"`
	Reason         string                   `json:"reason"`
	Seq            uint64                   `json:"seq"`
	Author         protocol.CallerPrincipal `json:"author"`
	ArchiveBatchID string                   `json:"archive_batch_id,omitempty"`
}

func findOntologyTerm(onto EffectiveOntology, name string) (TermDef, bool) {
	if onto.Terms == nil {
		return TermDef{}, false
	}
	term, ok := onto.Terms[name]
	if !ok {
		return TermDef{}, false
	}
	if term.Name == "" {
		term.Name = name
	}
	return term, true
}

func isActiveEntityKindTerm(term TermDef) bool {
	if term.Lifecycle == LifecycleDeprecated {
		return false
	}
	return term.Kind == TermEntityKind
}

func isActivePredicateTerm(term TermDef) bool {
	if term.Lifecycle == LifecycleDeprecated {
		return false
	}
	return term.Kind == TermPredicate
}

func isScalarRoleKind(kind string) bool {
	return kind == "" || kind == "string"
}

func claimArgIsScalar(claim Claim, index int) bool {
	return slices.Contains(claim.ScalarArgIndexes, index)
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
	if obs.ExternalURL != "" {
		if err := validateObservationExternalURL(obs.ExternalURL); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidObservation, err)
		}
	}
	if obs.MediaCategory != "" && !validMediaCategory(obs.MediaCategory) {
		return fmt.Errorf("%w: unsupported media category %q", ErrInvalidObservation, obs.MediaCategory)
	}
	return validateEvidenceAuthor(obs.Author, ErrInvalidObservation)
}

// ValidateObservationPayload exposes the observation invariants for boundary
// handlers and actor entrypoints so invalid entries cannot be queued or saved.
func ValidateObservationPayload(obs Observation) error {
	return validateObservationPayload(obs)
}

func validateObservationExternalURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid external_url: %w", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("external_url scheme %q is not allowed", parsed.Scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("external_url host is required")
	}
	return nil
}

func validMediaCategory(category string) bool {
	switch category {
	case MediaDocument, MediaAudio, MediaVideo, MediaImage, MediaLink:
		return true
	default:
		return false
	}
}

func validateMentionPayload(onto EffectiveOntology, mention ScopedMention) error {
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

func validateMentionClaims(l SpaceLedger, onto EffectiveOntology, mention ScopedMention) error {
	ids := make([]string, 0, len(l.Claims))
	for id := range l.Claims {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		claim := l.Claims[id]
		term, ok := findOntologyTerm(onto, claim.Predicate)
		if !ok || !isActivePredicateTerm(term) || len(term.Roles) != len(claim.ArgMentionIDs) {
			continue
		}
		if err := validateMentionAgainstClaim(term, claim, mention); err != nil {
			return err
		}
	}
	return nil
}

func validateMentionAgainstClaim(term TermDef, claim Claim, mention ScopedMention) error {
	for i, arg := range claim.ArgMentionIDs {
		if arg != mention.ID || claimArgIsScalar(claim, i) {
			continue
		}
		roleKind := term.Roles[i].EntityKind
		if isScalarRoleKind(roleKind) || roleKind == mention.EntityKind {
			continue
		}
		return fmt.Errorf("%w: mention %q kind %q conflicts with claim %q role %q expecting %q: %w",
			ErrInvalidMention, mention.ID, mention.EntityKind, claim.ID, term.Roles[i].Name, roleKind, ErrInvalidClaim)
	}
	return nil
}

func validateClaimArg(l SpaceLedger, mentionID string, role RoleDef) error {
	if evidenceIsBlank(mentionID) {
		return fmt.Errorf("%w: blank argument", ErrInvalidClaim)
	}
	if isScalarRoleKind(role.EntityKind) {
		return nil
	}
	if !isValidScopedMentionID(mentionID) {
		return fmt.Errorf("%w: entity argument %q must be scoped", ErrInvalidClaim, mentionID)
	}
	if mention, ok := l.Mentions[mentionID]; ok && mention.EntityKind != role.EntityKind {
		return fmt.Errorf("%w: argument %q has kind %q, want %q", ErrInvalidClaim, mentionID, mention.EntityKind, role.EntityKind)
	}
	return nil
}

func validateClaimPayload(l SpaceLedger, onto EffectiveOntology, claim Claim) ([]int, error) {
	if evidenceIsBlank(claim.ID) || evidenceIsBlank(claim.ObsID) || evidenceIsBlank(claim.Predicate) || !evidenceValidPolarity(claim.Polarity) {
		return nil, fmt.Errorf("%w: missing or malformed field", ErrInvalidClaim)
	}
	if err := validateEvidenceAuthor(claim.Author, ErrInvalidClaim); err != nil {
		return nil, err
	}
	term, ok := findOntologyTerm(onto, claim.Predicate)
	if !ok || !isActivePredicateTerm(term) {
		return nil, fmt.Errorf("%w: unknown predicate %q", ErrInvalidClaim, claim.Predicate)
	}
	if len(claim.ArgMentionIDs) != len(term.Roles) {
		return nil, fmt.Errorf("%w: predicate %q arity %d, got %d", ErrInvalidClaim, claim.Predicate, len(term.Roles), len(claim.ArgMentionIDs))
	}
	var scalarIndexes []int
	for i, arg := range claim.ArgMentionIDs {
		role := term.Roles[i]
		if err := validateClaimArg(l, arg, role); err != nil {
			return nil, err
		}
		if isScalarRoleKind(role.EntityKind) && isValidScopedMentionID(arg) {
			scalarIndexes = append(scalarIndexes, i)
		}
	}
	return scalarIndexes, nil
}

func validateMentionLinkPayload(link MentionLink) error {
	if evidenceIsBlank(link.ID) || evidenceIsBlank(link.ObsID) || !evidenceValidMentionLinkKind(link.Kind) ||
		!isValidScopedMentionID(link.LeftMentionID) || !isValidScopedMentionID(link.RightMentionID) {
		return fmt.Errorf("%w: missing or malformed field", ErrInvalidMentionLink)
	}
	return validateEvidenceAuthor(link.Author, ErrInvalidMentionLink)
}

func validateTombstoneFields(tombstone Tombstone) error {
	if evidenceIsBlank(tombstone.ID) || evidenceIsBlank(tombstone.TargetID) || evidenceIsBlank(tombstone.Reason) ||
		!evidenceValidTombstoneTargetKind(tombstone.TargetKind) {
		return fmt.Errorf("%w: missing or malformed field", ErrInvalidTombstone)
	}
	return validateEvidenceAuthor(tombstone.Author, ErrInvalidTombstone)
}

// validateTombstonePayload validates a manual withdrawal. The archive
// tombstone namespace is reserved and must never be written through the
// ordinary manual path.
func validateTombstonePayload(tombstone Tombstone) error {
	if err := validateTombstoneFields(tombstone); err != nil {
		return err
	}
	if tombstone.ArchiveBatchID != "" || strings.HasPrefix(strings.TrimSpace(tombstone.ID), ArchiveTombstonePrefix) {
		return fmt.Errorf("%w: archive tombstone namespace is reserved", ErrInvalidTombstone)
	}
	return nil
}

// validateArchiveTombstonePayload validates provenance for archive-generated
// tombstones so prefix alone can never mark a pre-existing manual withdrawal
// as restorable archive evidence.
func validateArchiveTombstonePayload(tombstone Tombstone) error {
	if err := validateTombstoneFields(tombstone); err != nil {
		return err
	}
	if !IsArchiveTombstone(tombstone) {
		return fmt.Errorf("%w: invalid archive tombstone provenance", ErrInvalidTombstone)
	}
	return nil
}
