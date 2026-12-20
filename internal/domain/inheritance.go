package domain

import (
	"fmt"
	"slices"
	"strings"
)

type EffectiveOntology struct {
	Terms      map[string]TermDef       `json:"terms,omitempty"`
	Rules      map[string]RuleDef       `json:"rules,omitempty"`
	Principles map[string]PrincipleCard `json:"principles,omitempty"`
}

func ResolveEffectiveOntology(
	ancestorLayers []OntologyLayer,
	localLayer OntologyLayer,
	caseOverlay *OntologyLayer,
	activeCaseID string,
) EffectiveOntology {
	effective := EffectiveOntology{
		Terms:      make(map[string]TermDef),
		Rules:      make(map[string]RuleDef),
		Principles: make(map[string]PrincipleCard),
	}
	for _, layer := range ancestorLayers {
		applyInheritedLayer(&effective, layer)
	}
	applyLocalLayer(&effective, localLayer)
	if caseOverlay != nil && activeCaseID != "" {
		applyCaseOverlay(&effective, *caseOverlay, activeCaseID)
	}
	pruneUnavailableRules(&effective)
	return effective
}

func pruneUnavailableRules(effective *EffectiveOntology) {
	for id, rule := range effective.Rules {
		if !rulePredicatesAvailable(rule, effective.Terms) {
			delete(effective.Rules, id)
		}
	}
}

func resolveValidationOntology(
	ancestorLayers []OntologyLayer,
	localLayer OntologyLayer,
	boundCaseID string,
) EffectiveOntology {
	if boundCaseID == "" {
		return ResolveEffectiveOntology(ancestorLayers, localLayer, nil, "")
	}
	overlay := collectCaseOverlay(localLayer, boundCaseID)
	return ResolveEffectiveOntology(ancestorLayers, localLayer, &overlay, boundCaseID)
}

func collectCaseOverlay(localLayer OntologyLayer, caseID string) OntologyLayer {
	overlay := NewOntologyLayer()
	collectCaseTerms(&overlay, localLayer, caseID)
	collectCaseRules(&overlay, localLayer, caseID)
	collectCasePrinciples(&overlay, localLayer, caseID)
	return overlay
}

func collectCaseTerms(overlay *OntologyLayer, layer OntologyLayer, caseID string) {
	for name, term := range layer.Terms {
		if term.BoundCaseID != caseID {
			continue
		}
		if term.Lifecycle != LifecycleDraftLocal && term.Lifecycle != LifecycleDeprecated {
			continue
		}
		overlay.Terms[name] = cloneTermDef(term)
	}
}

func collectCaseRules(overlay *OntologyLayer, layer OntologyLayer, caseID string) {
	for id, rule := range layer.Rules {
		if rule.BoundCaseID != caseID {
			continue
		}
		if rule.Lifecycle != LifecycleDraftLocal && rule.Lifecycle != LifecycleDeprecated {
			continue
		}
		overlay.Rules[id] = cloneRuleDef(rule)
	}
}

func collectCasePrinciples(overlay *OntologyLayer, layer OntologyLayer, caseID string) {
	for id, card := range layer.Principles {
		if card.BoundCaseID != caseID {
			continue
		}
		if card.Lifecycle != PrincipleOneShotGrant && card.Lifecycle != PrincipleRevoked {
			continue
		}
		overlay.Principles[id] = clonePrincipleCard(card)
	}
}

func resolveInheritableView(ancestorLayers []OntologyLayer, localLayer OntologyLayer) EffectiveOntology {
	layers := make([]OntologyLayer, 0, len(ancestorLayers)+1)
	layers = append(layers, ancestorLayers...)
	layers = append(layers, localLayer)
	return ResolveEffectiveOntology(layers, NewOntologyLayer(), nil, "")
}

func applyInheritedLayer(effective *EffectiveOntology, layer OntologyLayer) {
	for name, term := range layer.Terms {
		if term.BoundCaseID != "" {
			continue
		}
		switch term.Lifecycle {
		case LifecycleActive:
			effective.Terms[name] = cloneTermDef(term)
		case LifecycleDeprecated:
			delete(effective.Terms, name)
		}
	}
	for id, rule := range layer.Rules {
		if rule.BoundCaseID != "" {
			continue
		}
		switch rule.Lifecycle {
		case LifecycleActive:
			effective.Rules[id] = cloneRuleDef(rule)
		case LifecycleDeprecated:
			delete(effective.Rules, id)
		}
	}
	applyInheritedPrinciples(effective, layer)
}

func applyInheritedPrinciples(effective *EffectiveOntology, layer OntologyLayer) {
	for id, card := range layer.Principles {
		if card.BoundCaseID != "" {
			continue
		}
		switch card.Lifecycle {
		case PrincipleApproved:
			effective.Principles[id] = clonePrincipleCard(card)
		case PrincipleRevoked:
			delete(effective.Principles, id)
		}
	}
}

func applyLocalLayer(effective *EffectiveOntology, layer OntologyLayer) {
	for name, term := range layer.Terms {
		if term.BoundCaseID != "" {
			continue
		}
		switch term.Lifecycle {
		case LifecycleActive, LifecycleDraftLocal:
			effective.Terms[name] = cloneTermDef(term)
		case LifecycleDeprecated:
			delete(effective.Terms, name)
		}
	}
	for id, rule := range layer.Rules {
		if rule.BoundCaseID != "" {
			continue
		}
		switch rule.Lifecycle {
		case LifecycleActive, LifecycleDraftLocal:
			effective.Rules[id] = cloneRuleDef(rule)
		case LifecycleDeprecated:
			delete(effective.Rules, id)
		}
	}
	for id, card := range layer.Principles {
		if card.BoundCaseID != "" {
			continue
		}
		if card.Lifecycle == PrincipleRevoked {
			delete(effective.Principles, id)
			continue
		}
		if card.Lifecycle == PrincipleCandidate {
			if existing, ok := effective.Principles[id]; ok && principleLifecycleProtected(existing.Lifecycle) {
				continue
			}
		}
		effective.Principles[id] = clonePrincipleCard(card)
	}
}

func applyCaseOverlay(effective *EffectiveOntology, overlay OntologyLayer, activeCaseID string) {
	for name, term := range overlay.Terms {
		if term.BoundCaseID != activeCaseID {
			continue
		}
		switch term.Lifecycle {
		case LifecycleDraftLocal:
			effective.Terms[name] = cloneTermDef(term)
		case LifecycleDeprecated:
			delete(effective.Terms, name)
		}
	}
	for id, rule := range overlay.Rules {
		if rule.BoundCaseID != activeCaseID {
			continue
		}
		switch rule.Lifecycle {
		case LifecycleDraftLocal:
			effective.Rules[id] = cloneRuleDef(rule)
		case LifecycleDeprecated:
			delete(effective.Rules, id)
		}
	}
	for id, card := range overlay.Principles {
		if card.BoundCaseID != activeCaseID {
			continue
		}
		switch card.Lifecycle {
		case PrincipleOneShotGrant:
			effective.Principles[id] = clonePrincipleCard(card)
		case PrincipleRevoked:
			delete(effective.Principles, id)
		}
	}
}

func RegisterTerm(ancestorLayers []OntologyLayer, localLayer OntologyLayer, term TermDef) (OntologyLayer, error) {
	if term.BoundCaseID != "" && term.Lifecycle != LifecycleDraftLocal && term.Lifecycle != LifecycleDeprecated {
		return localLayer, fmt.Errorf("%w: case-bound term must be DRAFT_LOCAL or DEPRECATED", ErrInvalidTermIdentifier)
	}
	effective := resolveValidationOntology(ancestorLayers, localLayer, term.BoundCaseID)
	if err := validateTermDef(term, effective.Terms); err != nil {
		return localLayer, err
	}
	if err := validateStoredTermCompatibility(ancestorLayers, localLayer, term); err != nil {
		return localLayer, err
	}
	if term.BoundCaseID == "" && term.Lifecycle == LifecycleActive {
		inheritable := resolveInheritableView(ancestorLayers, localLayer)
		if err := validateTermDef(term, inheritable.Terms); err != nil {
			return localLayer, err
		}
	}
	stored := cloneTermDef(term)
	next := localLayer.Clone()
	if next.Terms == nil {
		next.Terms = make(map[string]TermDef)
	}
	next.Terms[stored.Name] = stored
	if err := validateTermWriteRules(ancestorLayers, next, stored); err != nil {
		return localLayer, err
	}
	return next, nil
}

func validateTermWriteRules(ancestorLayers []OntologyLayer, nextLocal OntologyLayer, term TermDef) error {
	effective := resolveValidationOntology(ancestorLayers, nextLocal, term.BoundCaseID)
	if err := validateEffectiveRules(effective); err != nil {
		return err
	}
	if term.BoundCaseID == "" && term.Lifecycle == LifecycleActive {
		inheritable := resolveInheritableView(ancestorLayers, nextLocal)
		if err := validateEffectiveRules(inheritable); err != nil {
			return err
		}
	}
	return nil
}

func validateStoredTermCompatibility(ancestorLayers []OntologyLayer, localLayer OntologyLayer, term TermDef) error {
	if previous, ok := localLayer.Terms[term.Name]; ok {
		if err := checkStoredTermCompatibility(previous, term, false); err != nil {
			return err
		}
	}
	for _, layer := range ancestorLayers {
		if previous, ok := layer.Terms[term.Name]; ok {
			if err := checkStoredTermCompatibility(previous, term, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkStoredTermCompatibility(previous, next TermDef, inherited bool) error {
	if !retainsStoredSignature(previous, next, inherited) || !isWellFormedStoredTerm(previous) {
		return nil
	}
	return checkTermCompatibility(previous, next)
}

func retainsStoredSignature(previous, next TermDef, inherited bool) bool {
	if inherited {
		return previous.BoundCaseID == "" &&
			(previous.Lifecycle == LifecycleActive || previous.Lifecycle == LifecycleDeprecated)
	}
	if next.BoundCaseID == "" {
		if previous.BoundCaseID != "" {
			return false
		}
	} else if previous.BoundCaseID != "" && previous.BoundCaseID != next.BoundCaseID {
		return false
	}
	return previous.Lifecycle == LifecycleDraftLocal ||
		previous.Lifecycle == LifecycleActive ||
		previous.Lifecycle == LifecycleDeprecated
}

func isWellFormedStoredTerm(term TermDef) bool {
	if !term.Kind.valid() {
		return false
	}
	if term.Kind == TermPredicate && len(term.Roles) == 0 {
		return false
	}
	if term.Kind == TermEntityKind && len(term.Roles) != 0 {
		return false
	}
	return true
}

func validateTermDef(term TermDef, existing map[string]TermDef) error {
	if !isValidOntologyIdentifier(term.Name) {
		return fmt.Errorf("%w: %q", ErrInvalidTermIdentifier, term.Name)
	}
	if !term.Kind.valid() {
		return fmt.Errorf("%w: unknown term kind %q", ErrInvalidTermIdentifier, term.Kind)
	}
	if !term.Lifecycle.valid() {
		return fmt.Errorf("%w: invalid lifecycle %q", ErrInvalidTermIdentifier, term.Lifecycle)
	}
	if err := validateTermRoles(term, existing); err != nil {
		return err
	}
	if previous, ok := existing[term.Name]; ok {
		if err := checkTermCompatibility(previous, term); err != nil {
			return err
		}
	}
	return nil
}

func validateTermRoles(term TermDef, existing map[string]TermDef) error {
	if term.Kind == TermEntityKind {
		if len(term.Roles) != 0 {
			return fmt.Errorf("%w: entity kind %q must not declare roles", ErrTermArityConflict, term.Name)
		}
		return nil
	}
	if len(term.Roles) == 0 {
		return fmt.Errorf("%w: predicate %q must declare at least one role", ErrTermArityConflict, term.Name)
	}
	for _, role := range term.Roles {
		if err := validateRoleEntityKind(role, existing); err != nil {
			return err
		}
	}
	return nil
}

func validateRoleEntityKind(role RoleDef, existing map[string]TermDef) error {
	if role.EntityKind == "" || role.EntityKind == "string" {
		return nil
	}
	referenced, ok := existing[role.EntityKind]
	if !ok || referenced.Kind != TermEntityKind ||
		(referenced.Lifecycle != LifecycleActive && referenced.Lifecycle != LifecycleDraftLocal) {
		return fmt.Errorf("%w: role %q references %q", ErrUnknownEntityKind, role.Name, role.EntityKind)
	}
	return nil
}

func checkTermCompatibility(previous, next TermDef) error {
	if previous.Kind != next.Kind {
		return fmt.Errorf("%w: term %q kind conflict", ErrTermArityConflict, next.Name)
	}
	if next.Kind != TermPredicate {
		return nil
	}
	if len(previous.Roles) != len(next.Roles) {
		return fmt.Errorf("%w: predicate %q arity %d conflicts with %d", ErrTermArityConflict, next.Name, len(next.Roles), len(previous.Roles))
	}
	for i := range next.Roles {
		if previous.Roles[i] != next.Roles[i] {
			return fmt.Errorf("%w: predicate %q role %d conflicts", ErrTermArityConflict, next.Name, i)
		}
	}
	return nil
}

func isValidOntologyIdentifier(name string) bool {
	if name == "" {
		return false
	}
	first := name[0]
	if first < 'a' || first > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		b := name[i]
		if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' {
			continue
		}
		return false
	}
	return true
}

func RegisterRule(ancestorLayers []OntologyLayer, localLayer OntologyLayer, rule RuleDef) (OntologyLayer, error) {
	if strings.TrimSpace(rule.ID) == "" {
		return localLayer, invalidMangleRule("rule id must not be empty")
	}
	if !rule.Lifecycle.valid() {
		return localLayer, fmt.Errorf("%w: invalid lifecycle %q", ErrInvalidMangleRule, rule.Lifecycle)
	}
	if rule.BoundCaseID != "" && rule.Lifecycle != LifecycleDraftLocal && rule.Lifecycle != LifecycleDeprecated {
		return localLayer, invalidMangleRule("case-bound rule must be DRAFT_LOCAL or DEPRECATED")
	}
	effective := resolveValidationOntology(ancestorLayers, localLayer, rule.BoundCaseID)
	existingRules := sortedExistingRules(effective.Rules, rule.ID)
	headPred, headArity, err := ValidateMangleRuleClause(rule.MangleClause, effective.Terms, existingRules)
	if err != nil {
		return localLayer, err
	}
	if rule.BoundCaseID == "" && rule.Lifecycle == LifecycleActive {
		inheritable := resolveInheritableView(ancestorLayers, localLayer)
		inheritedRules := sortedExistingRules(inheritable.Rules, rule.ID)
		if _, _, err := ValidateMangleRuleClause(rule.MangleClause, inheritable.Terms, inheritedRules); err != nil {
			return localLayer, err
		}
	}
	stored := rule
	stored.HeadPredicate = headPred
	stored.HeadArity = headArity
	next := localLayer.Clone()
	if next.Rules == nil {
		next.Rules = make(map[string]RuleDef)
	}
	next.Rules[stored.ID] = stored
	return next, nil
}

func sortedExistingRules(rules map[string]RuleDef, excludeID string) []RuleDef {
	ids := make([]string, 0, len(rules))
	for id, rule := range rules {
		if id == excludeID {
			continue
		}
		if rule.Lifecycle != LifecycleActive && rule.Lifecycle != LifecycleDraftLocal {
			continue
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	ordered := make([]RuleDef, 0, len(ids))
	for _, id := range ids {
		ordered = append(ordered, rules[id])
	}
	return ordered
}

func PromoteTermToSpace(
	targetAncestorLayers []OntologyLayer,
	srcLayer OntologyLayer,
	targetLayer OntologyLayer,
	termName string,
	targetSpacePath string,
) (OntologyLayer, error) {
	term, ok := srcLayer.Terms[termName]
	if !ok {
		return targetLayer, fmt.Errorf("%w: term %q not found in source layer", ErrInvalidTermIdentifier, termName)
	}
	if term.Lifecycle != LifecycleDraftLocal {
		return targetLayer, fmt.Errorf("%w: only DRAFT_LOCAL terms can be promoted", ErrInvalidTermIdentifier)
	}
	promoted := cloneTermDef(term)
	promoted.BoundCaseID = ""
	promoted.Lifecycle = LifecycleActive
	promoted.OriginSpace = targetSpacePath
	promoted.Version++
	return RegisterTerm(targetAncestorLayers, targetLayer, promoted)
}

func PromoteRuleToSpace(
	targetAncestorLayers []OntologyLayer,
	srcLayer OntologyLayer,
	targetLayer OntologyLayer,
	ruleID string,
	targetSpacePath string,
) (OntologyLayer, error) {
	rule, ok := srcLayer.Rules[ruleID]
	if !ok {
		return targetLayer, fmt.Errorf("%w: rule %q not found in source layer", ErrInvalidMangleRule, ruleID)
	}
	if rule.Lifecycle != LifecycleDraftLocal {
		return targetLayer, fmt.Errorf("%w: only DRAFT_LOCAL rules can be promoted", ErrInvalidMangleRule)
	}
	promoted := cloneRuleDef(rule)
	promoted.BoundCaseID = ""
	promoted.Lifecycle = LifecycleActive
	promoted.OriginSpace = targetSpacePath
	promoted.Version++
	return RegisterRule(targetAncestorLayers, targetLayer, promoted)
}
