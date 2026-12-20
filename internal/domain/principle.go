package domain

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type PrincipleLifecycle string

const (
	PrincipleCandidate    PrincipleLifecycle = "CANDIDATE"
	PrincipleApproved     PrincipleLifecycle = "APPROVED"
	PrincipleOneShotGrant PrincipleLifecycle = "ONE_SHOT_GRANT"
	PrincipleRevoked      PrincipleLifecycle = "REVOKED"
)

func (p PrincipleLifecycle) valid() bool {
	switch p {
	case PrincipleCandidate, PrincipleApproved, PrincipleOneShotGrant, PrincipleRevoked:
		return true
	default:
		return false
	}
}

type SensitivityTier int

const (
	SensitivityAnonymousBool SensitivityTier = 1
	SensitivityRedactedMeta  SensitivityTier = 2
	SensitivityNamedIdentity SensitivityTier = 3
	SensitivityPrivateLife   SensitivityTier = 4
)

type AccessOption struct {
	OptionID          string          `json:"option_id"`
	Purpose           string          `json:"purpose"`
	Sensitivity       SensitivityTier `json:"sensitivity"`
	SufficientForGoal bool            `json:"sufficient_for_goal"`
	ContextTags       []string        `json:"context_tags,omitempty"`
}

type CounterexampleTrigger struct {
	ContextTag        string          `json:"context_tag"`
	ForbidAboveTier   SensitivityTier `json:"forbid_above_tier"`
	RequireEscalation bool            `json:"require_escalation"`
	Reason            string          `json:"reason"`
}

type PrincipleCard struct {
	ID                     string                  `json:"id"`
	Title                  string                  `json:"title"`
	AllowedPurposes        []string                `json:"allowed_purposes"`
	MaxTier                SensitivityTier         `json:"max_tier"`
	Lifecycle              PrincipleLifecycle      `json:"lifecycle"`
	BoundCaseID            string                  `json:"bound_case_id,omitempty"`
	ApprovedByUser         string                  `json:"approved_by_user,omitempty"`
	SourceDialogueExcerpt  string                  `json:"source_dialogue_excerpt,omitempty"`
	CounterexampleTriggers []CounterexampleTrigger `json:"counterexample_triggers,omitempty"`
}

type AccessRequest struct {
	Question    string         `json:"question"`
	Purpose     string         `json:"purpose"`
	ContextTags []string       `json:"context_tags,omitempty"`
	Options     []AccessOption `json:"options"`
}

type AccessDecision struct {
	Permitted          bool   `json:"permitted"`
	SelectedOptionID   string `json:"selected_option_id,omitempty"`
	RequiresEscalation bool   `json:"requires_escalation,omitempty"`
	MatchedPrincipleID string `json:"matched_principle_id,omitempty"`
	Reason             string `json:"reason"`
}

func UpsertPrincipleCard(layer OntologyLayer, actor protocol.CallerPrincipal, card PrincipleCard) (OntologyLayer, error) {
	if err := actor.Validate(); err != nil {
		return layer, err
	}
	if card.Lifecycle != PrincipleCandidate && !actor.IsHumanGovernanceAuthorized() {
		return layer, ErrGovernanceHumanOnly
	}
	if err := validatePrincipleCard(card); err != nil {
		return layer, err
	}
	if card.Lifecycle == PrincipleCandidate {
		if existing, ok := layer.Principles[card.ID]; ok && principleLifecycleProtected(existing.Lifecycle) {
			return layer, fmt.Errorf("%w: candidate cannot overwrite existing %s principle %q", ErrGovernanceHumanOnly, existing.Lifecycle, card.ID)
		}
	}
	next := layer.Clone()
	if next.Principles == nil {
		next.Principles = make(map[string]PrincipleCard)
	}
	next.Principles[card.ID] = clonePrincipleCard(card)
	return next, nil
}

func principleLifecycleProtected(lifecycle PrincipleLifecycle) bool {
	switch lifecycle {
	case PrincipleApproved, PrincipleOneShotGrant, PrincipleRevoked:
		return true
	default:
		return false
	}
}

func validatePrincipleCard(card PrincipleCard) error {
	if strings.TrimSpace(card.ID) == "" {
		return fmt.Errorf("%w: card id must not be empty", ErrInvalidPrincipleCard)
	}
	if !card.Lifecycle.valid() {
		return fmt.Errorf("%w: unknown lifecycle %q", ErrInvalidPrincipleCard, card.Lifecycle)
	}
	if card.BoundCaseID != "" && card.Lifecycle != PrincipleOneShotGrant && card.Lifecycle != PrincipleRevoked {
		return fmt.Errorf("%w: case-bound principle card must be ONE_SHOT_GRANT or REVOKED", ErrInvalidPrincipleCard)
	}
	if card.Lifecycle != PrincipleRevoked {
		if err := validateActivePrincipleFields(card); err != nil {
			return err
		}
	}
	if card.Lifecycle == PrincipleOneShotGrant && strings.TrimSpace(card.BoundCaseID) == "" {
		return fmt.Errorf("%w: one-shot grant requires bound_case_id", ErrInvalidPrincipleCard)
	}
	return nil
}

func validateActivePrincipleFields(card PrincipleCard) error {
	if card.MaxTier < SensitivityAnonymousBool || card.MaxTier > SensitivityPrivateLife {
		return fmt.Errorf("%w: max_tier %d out of range", ErrInvalidPrincipleCard, card.MaxTier)
	}
	if len(card.AllowedPurposes) == 0 {
		return fmt.Errorf("%w: allowed_purposes must not be empty", ErrInvalidPrincipleCard)
	}
	for _, purpose := range card.AllowedPurposes {
		if strings.TrimSpace(purpose) == "" {
			return fmt.Errorf("%w: allowed purpose must not be empty", ErrInvalidPrincipleCard)
		}
	}
	for _, trigger := range card.CounterexampleTriggers {
		if trigger.ForbidAboveTier < 0 || trigger.ForbidAboveTier > SensitivityPrivateLife {
			return fmt.Errorf("%w: trigger forbid_above_tier %d out of range", ErrInvalidPrincipleCard, trigger.ForbidAboveTier)
		}
	}
	return nil
}

func EvaluateAccessRequest(
	onto EffectiveOntology,
	activeCaseID string,
	req AccessRequest,
) (AccessDecision, error) {
	if strings.TrimSpace(req.Question) == "" || strings.TrimSpace(req.Purpose) == "" {
		return AccessDecision{}, ErrMissingInquiryPurpose
	}
	cards := eligiblePrincipleCards(onto.Principles, req.Purpose, activeCaseID)
	if len(cards) == 0 {
		return AccessDecision{
			Permitted:          false,
			RequiresEscalation: true,
			Reason:             "no active principle covers requested purpose",
		}, ErrNoPermittedAccessOpt
	}
	escalation, maxTier, matchedID, escalated := inspectPrincipleCards(cards, req.ContextTags)
	if escalated {
		return escalation, nil
	}
	option, ok := selectMinimumExposureOption(req.Options, req.Purpose, maxTier)
	if !ok {
		return AccessDecision{
			Permitted:          false,
			RequiresEscalation: true,
			Reason:             "no sufficient option within permitted sensitivity tier",
		}, ErrNoPermittedAccessOpt
	}
	return AccessDecision{
		Permitted:          true,
		SelectedOptionID:   option.OptionID,
		MatchedPrincipleID: matchedID,
		Reason:             "selected minimum-exposure option within permitted sensitivity tier",
	}, nil
}

func eligiblePrincipleCards(
	principles map[string]PrincipleCard,
	purpose string,
	activeCaseID string,
) []PrincipleCard {
	eligible := make([]PrincipleCard, 0, len(principles))
	for _, card := range principles {
		if !principleCardIsEffective(card, activeCaseID) {
			continue
		}
		if !slices.Contains(card.AllowedPurposes, purpose) {
			continue
		}
		eligible = append(eligible, card)
	}
	slices.SortFunc(eligible, func(left, right PrincipleCard) int {
		return cmp.Compare(left.ID, right.ID)
	})
	return eligible
}

func principleCardIsEffective(card PrincipleCard, activeCaseID string) bool {
	switch card.Lifecycle {
	case PrincipleApproved:
		return true
	case PrincipleOneShotGrant:
		return activeCaseID != "" && card.BoundCaseID == activeCaseID
	default:
		return false
	}
}

func inspectPrincipleCards(
	cards []PrincipleCard,
	contextTags []string,
) (AccessDecision, SensitivityTier, string, bool) {
	maxTier := SensitivityPrivateLife + 1
	matchedID := ""
	for _, card := range cards {
		if card.MaxTier < maxTier {
			maxTier = card.MaxTier
			matchedID = card.ID
		}
	}
	for _, card := range cards {
		decision, tightenedTier, tightenedID, escalated := evaluateCardsTriggers(card, contextTags, maxTier, matchedID)
		if escalated {
			return decision, tightenedTier, tightenedID, true
		}
		maxTier = tightenedTier
		matchedID = tightenedID
	}
	return AccessDecision{}, maxTier, matchedID, false
}

func evaluateCardsTriggers(
	card PrincipleCard,
	contextTags []string,
	maxTier SensitivityTier,
	matchedID string,
) (AccessDecision, SensitivityTier, string, bool) {
	for _, trigger := range card.CounterexampleTriggers {
		if !slices.Contains(contextTags, trigger.ContextTag) {
			continue
		}
		if trigger.RequireEscalation {
			return AccessDecision{
				Permitted:          false,
				RequiresEscalation: true,
				MatchedPrincipleID: card.ID,
				Reason:             trigger.Reason,
			}, maxTier, matchedID, true
		}
		if trigger.ForbidAboveTier > 0 && trigger.ForbidAboveTier < maxTier {
			maxTier = trigger.ForbidAboveTier
			matchedID = card.ID
		}
	}
	return AccessDecision{}, maxTier, matchedID, false
}

func selectMinimumExposureOption(
	options []AccessOption,
	purpose string,
	maxTier SensitivityTier,
) (AccessOption, bool) {
	candidates := make([]AccessOption, 0, len(options))
	for _, option := range options {
		if option.Sensitivity < SensitivityAnonymousBool || option.Sensitivity > SensitivityPrivateLife {
			continue
		}
		if option.Purpose != purpose || !option.SufficientForGoal || option.Sensitivity > maxTier {
			continue
		}
		candidates = append(candidates, option)
	}
	if len(candidates) == 0 {
		return AccessOption{}, false
	}
	slices.SortFunc(candidates, func(left, right AccessOption) int {
		if sensitivityOrder := cmp.Compare(left.Sensitivity, right.Sensitivity); sensitivityOrder != 0 {
			return sensitivityOrder
		}
		return cmp.Compare(left.OptionID, right.OptionID)
	})
	return candidates[0], true
}
