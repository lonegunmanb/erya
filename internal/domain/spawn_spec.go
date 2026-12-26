package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
)

var (
	// ErrInvalidSpawnSpec reports a malformed spawn rule declaration.
	ErrInvalidSpawnSpec = errors.New("domain: invalid spawn rule spec")
	// ErrSpawnDuplicateRuleID reports duplicate rule_id values within one process definition.
	ErrSpawnDuplicateRuleID = errors.New("domain: duplicate spawn rule id")
	// ErrSpawnMissingKey reports a spawn rule with no deduplication #key roles.
	ErrSpawnMissingKey = errors.New("domain: spawn rule requires non-empty #key roles")
	// ErrSpawnEmptyKeySegment reports an empty role segment inside #key.
	ErrSpawnEmptyKeySegment = errors.New("domain: spawn #key contains empty role segment")
	// ErrSpawnUndeclaredRole reports a #key role not declared on the process definition.
	ErrSpawnUndeclaredRole = errors.New("domain: spawn role is not declared in process definition")
	// ErrSpawnUnmappedRole reports a role that cannot be mapped from the triggering event type.
	ErrSpawnUnmappedRole = errors.New("domain: spawn role cannot be mapped from event type")
	// ErrSpawnMissingRequiredRole reports a required process role missing from the triggering event type.
	ErrSpawnMissingRequiredRole = errors.New("domain: required process role cannot be mapped from event type")
	// ErrSpawnInvalidInitState reports a #init state that is not a valid enterable initial state.
	ErrSpawnInvalidInitState = errors.New("domain: spawn #init state is not a valid enterable initial state")
	// ErrSpawnCircularDependency reports a spawn guard referencing part_of(E, P) or a pending process instance P.
	ErrSpawnCircularDependency = errors.New("domain: spawn guard has circular dependency on part_of or pending process instance")
	// ErrSpawnInvalidGuard reports an unparseable or unresolved spawn guard predicate.
	ErrSpawnInvalidGuard = errors.New("domain: spawn guard rule is invalid or unresolved")
	// ErrSpawnCrossSpaceDenied reports a cross-space spawn trigger disallowed by v1 same-space policy.
	ErrSpawnCrossSpaceDenied = errors.New("domain: cross-space spawn trigger is not permitted in v1")
)

const (
	SpawnIssueInvalidSpec         = "SPAWN_INVALID_SPEC"
	SpawnIssueDuplicateRuleID     = "SPAWN_DUPLICATE_RULE_ID"
	SpawnIssueMissingKey          = "SPAWN_MISSING_KEY"
	SpawnIssueEmptyKeySegment     = "SPAWN_EMPTY_KEY_SEGMENT"
	SpawnIssueDuplicateKeyRole    = "SPAWN_DUPLICATE_KEY_ROLE"
	SpawnIssueUndeclaredRole      = "SPAWN_UNDECLARED_ROLE"
	SpawnIssueUnmappedRole        = "SPAWN_UNMAPPED_ROLE"
	SpawnIssueRoleTypeMismatch    = "SPAWN_ROLE_TYPE_MISMATCH"
	SpawnIssueMissingRequiredRole = "SPAWN_MISSING_REQUIRED_ROLE"
	SpawnIssueInvalidInitState    = "SPAWN_INVALID_INIT_STATE"
	SpawnIssueCircularDependency  = "SPAWN_CIRCULAR_DEPENDENCY"
	SpawnIssueInvalidGuard        = "SPAWN_INVALID_GUARD"
	SpawnIssueCrossSpaceDenied    = "SPAWN_CROSS_SPACE_DENIED"
)

// ProcessInstanceOrigin explicitly separates the space where a process definition
// (and its spawn rule) originates from the space that owns a spawned instance.
// In v1, triggers default to same-space only: parent directory templates do not
// recursively auto-trigger child spaces and ordinary imports do not grant spawn rights.
type ProcessInstanceOrigin struct {
	DefinitionOriginSpace string `json:"definition_origin_space"`
	InstanceOwnerSpace    string `json:"instance_owner_space"`
}

// NewSameSpaceOrigin creates a validated same-space ProcessInstanceOrigin.
func NewSameSpaceOrigin(spacePath string) (ProcessInstanceOrigin, error) {
	norm, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return ProcessInstanceOrigin{}, err
	}
	return ProcessInstanceOrigin{
		DefinitionOriginSpace: norm,
		InstanceOwnerSpace:    norm,
	}, nil
}

// Validate checks that both space paths are valid pure space paths (no @case overlay).
func (o ProcessInstanceOrigin) Validate() error {
	if _, err := NormalizeSpacePath(o.DefinitionOriginSpace); err != nil {
		return fmt.Errorf("definition_origin_space: %w", err)
	}
	if _, err := NormalizeSpacePath(o.InstanceOwnerSpace); err != nil {
		return fmt.Errorf("instance_owner_space: %w", err)
	}
	return nil
}

// IsSameSpace reports whether both spaces normalize to the exact same space path.
func (o ProcessInstanceOrigin) IsSameSpace() bool {
	defNorm, err := NormalizeSpacePath(o.DefinitionOriginSpace)
	if err != nil {
		return false
	}
	ownerNorm, err := NormalizeSpacePath(o.InstanceOwnerSpace)
	if err != nil {
		return false
	}
	return defNorm == ownerNorm
}

// ValidateTriggerScope enforces path validity and the v1 same-space trigger policy.
func (o ProcessInstanceOrigin) ValidateTriggerScope(allowCrossSpace bool) error {
	if err := o.Validate(); err != nil {
		return err
	}
	if !allowCrossSpace && !o.IsSameSpace() {
		return fmt.Errorf(
			"%w: definition space %q cannot trigger instance creation in %q without explicit cross-space policy",
			ErrSpawnCrossSpaceDenied,
			o.DefinitionOriginSpace,
			o.InstanceOwnerSpace,
		)
	}
	return nil
}

// SpawnRuleSpec is the domain value object for a declarative [[spawn:...]] rule.
type SpawnRuleSpec struct {
	RuleID                string   `json:"rule_id"`
	ProcessDefID          string   `json:"process_def_id,omitempty"`
	EventTypeID           string   `json:"event_type_id"`
	KeyRoles              []string `json:"key_roles"`
	GuardPredicate        string   `json:"guard_predicate,omitempty"`
	InitStateID           string   `json:"init_state_id,omitempty"`
	Label                 string   `json:"label,omitempty"`
	DefinitionOriginSpace string   `json:"definition_origin_space"`
	InstanceOwnerSpace    string   `json:"instance_owner_space"`
}

// Origin returns the rule's separated definition/instance ownership pair.
func (s SpawnRuleSpec) Origin() ProcessInstanceOrigin {
	return ProcessInstanceOrigin{
		DefinitionOriginSpace: s.DefinitionOriginSpace,
		InstanceOwnerSpace:    s.InstanceOwnerSpace,
	}
}

// Clone returns a deep copy of the spawn rule specification.
func (s SpawnRuleSpec) Clone() SpawnRuleSpec {
	out := s
	out.KeyRoles = slices.Clone(s.KeyRoles)
	return out
}

// SpawnGuardRule supplies static signature and/or Mangle clause metadata for
// a spawn rule's #guard:<pred> reference so circular dependencies can be rejected.
type SpawnGuardRule struct {
	Predicate    string              `json:"predicate"`
	Signature    *PredicateSignature `json:"signature,omitempty"`
	MangleClause string              `json:"mangle_clause,omitempty"`
}

// SpawnValidationContext supplies the process definition's declared roles, states,
// event-type role schemas, guard definitions, and space scope for static validation.
type SpawnValidationContext struct {
	ProcessDefID           string                    `json:"process_def_id,omitempty"`
	DefinitionSpace        string                    `json:"definition_space,omitempty"`
	AllowCrossSpaceTrigger bool                      `json:"allow_cross_space_trigger,omitempty"`
	ProcessRoles           []RoleSpec                `json:"process_roles,omitempty"`
	EventTypeRoles         map[string][]RoleSpec     `json:"event_type_roles,omitempty"`
	DeclaredStates         []string                  `json:"declared_states,omitempty"`
	InitialStates          []string                  `json:"initial_states,omitempty"`
	GuardRules             map[string]SpawnGuardRule `json:"guard_rules,omitempty"`
	TypeHierarchy          TypeHierarchy             `json:"type_hierarchy,omitempty"`
}

// SpawnValidationIssue is a structured static validation finding for one spawn rule.
type SpawnValidationIssue struct {
	Code      string `json:"code"`
	RuleIndex int    `json:"rule_index"`
	RuleID    string `json:"rule_id,omitempty"`
	Field     string `json:"field,omitempty"`
	Message   string `json:"message"`
	Err       error  `json:"-"`
}

// SpawnValidationError aggregates all static validation issues for a set of spawn rules.
type SpawnValidationError struct {
	Issues []SpawnValidationIssue
}

func (e SpawnValidationError) Error() string {
	parts := make([]string, 0, len(e.Issues))
	for _, issue := range e.Issues {
		parts = append(parts, fmt.Sprintf("[%s] %s", issue.Code, issue.Message))
	}
	return strings.Join(parts, "; ")
}

func (e SpawnValidationError) Unwrap() []error {
	errs := make([]error, 0, len(e.Issues))
	for _, issue := range e.Issues {
		if issue.Err != nil {
			errs = append(errs, issue.Err)
		}
	}
	return errs
}

// ValidateSpawnRule validates a single SpawnRuleSpec against ctx and returns
// a SpawnValidationError when any static check fails.
func ValidateSpawnRule(rule SpawnRuleSpec, ctx SpawnValidationContext) error {
	return ValidateSpawnRules([]SpawnRuleSpec{rule}, ctx)
}

// ValidateSpawnRules validates all spawn rules belonging to one process definition.
func ValidateSpawnRules(rules []SpawnRuleSpec, ctx SpawnValidationContext) error {
	issues := CollectSpawnValidationIssues(rules, ctx)
	if len(issues) == 0 {
		return nil
	}
	return SpawnValidationError{Issues: issues}
}

// CollectSpawnValidationIssues runs every static spawn validation check and returns
// all findings in deterministic order.
func CollectSpawnValidationIssues(rules []SpawnRuleSpec, ctx SpawnValidationContext) []SpawnValidationIssue {
	var issues []SpawnValidationIssue
	processRoles := indexRoleSpecs(ctx.ProcessRoles)
	declaredStates := indexStringSet(ctx.DeclaredStates)
	initialStates := indexStringSet(ctx.InitialStates)
	seenRuleIDs := make(map[string]int, len(rules))

	for idx, rule := range rules {
		if rule.RuleID != "" {
			if firstIdx, dup := seenRuleIDs[rule.RuleID]; dup {
				issues = append(issues, SpawnValidationIssue{
					Code:      SpawnIssueDuplicateRuleID,
					RuleIndex: idx,
					RuleID:    rule.RuleID,
					Field:     "rule_id",
					Message:   fmt.Sprintf("duplicate spawn rule_id %q (first declared at index %d)", rule.RuleID, firstIdx),
					Err:       ErrSpawnDuplicateRuleID,
				})
			} else {
				seenRuleIDs[rule.RuleID] = idx
			}
		}
		issues = append(issues, validateSingleSpawnRule(idx, rule, ctx, processRoles, declaredStates, initialStates)...)
	}
	return issues
}

func validateSingleSpawnRule(
	idx int,
	rule SpawnRuleSpec,
	ctx SpawnValidationContext,
	processRoles map[string]RoleSpec,
	declaredStates map[string]bool,
	initialStates map[string]bool,
) []SpawnValidationIssue {
	var issues []SpawnValidationIssue
	issues = append(issues, validateSpawnBasicFields(idx, rule)...)
	issues = append(issues, validateSpawnOriginScope(idx, rule, ctx)...)
	issues = append(issues, validateSpawnRolesAndMapping(idx, rule, ctx, processRoles)...)
	issues = append(issues, validateSpawnInitState(idx, rule, declaredStates, initialStates)...)
	issues = append(issues, validateSpawnGuard(idx, rule, ctx)...)
	return issues
}

func validateSpawnBasicFields(idx int, rule SpawnRuleSpec) []SpawnValidationIssue {
	var issues []SpawnValidationIssue
	if strings.TrimSpace(rule.RuleID) == "" || strings.TrimSpace(rule.RuleID) != rule.RuleID || strings.ContainsAny(rule.RuleID, " \t\r\n") {
		issues = append(issues, SpawnValidationIssue{
			Code:      SpawnIssueInvalidSpec,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "rule_id",
			Message:   "spawn rule_id is required and must not contain whitespace",
			Err:       ErrInvalidSpawnSpec,
		})
	}
	if strings.TrimSpace(rule.EventTypeID) == "" || ValidateEntityID(rule.EventTypeID) != nil {
		issues = append(issues, SpawnValidationIssue{
			Code:      SpawnIssueInvalidSpec,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "event_type_id",
			Message:   fmt.Sprintf("spawn event_type_id %q must be a valid entity/type identifier", rule.EventTypeID),
			Err:       ErrInvalidSpawnSpec,
		})
	}
	issues = append(issues, validateSpawnKeySegments(idx, rule)...)
	return issues
}

func validateSpawnKeySegments(idx int, rule SpawnRuleSpec) []SpawnValidationIssue {
	if len(rule.KeyRoles) == 0 {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueMissingKey,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "key_roles",
			Message:   fmt.Sprintf("spawn rule %q must declare at least one #key role", rule.RuleID),
			Err:       ErrSpawnMissingKey,
		}}
	}
	var issues []SpawnValidationIssue
	seen := make(map[string]bool, len(rule.KeyRoles))
	for _, role := range rule.KeyRoles {
		if strings.TrimSpace(role) == "" || strings.TrimSpace(role) != role || strings.ContainsAny(role, ", \t\r\n") {
			issues = append(issues, SpawnValidationIssue{
				Code:      SpawnIssueEmptyKeySegment,
				RuleIndex: idx,
				RuleID:    rule.RuleID,
				Field:     "key_roles",
				Message:   fmt.Sprintf("spawn rule %q has empty or malformed #key segment %q", rule.RuleID, role),
				Err:       ErrSpawnEmptyKeySegment,
			})
			continue
		}
		if seen[role] {
			issues = append(issues, SpawnValidationIssue{
				Code:      SpawnIssueDuplicateKeyRole,
				RuleIndex: idx,
				RuleID:    rule.RuleID,
				Field:     "key_roles",
				Message:   fmt.Sprintf("spawn rule %q repeats #key role %q", rule.RuleID, role),
				Err:       ErrInvalidSpawnSpec,
			})
			continue
		}
		seen[role] = true
	}
	return issues
}

func validateSpawnOriginScope(idx int, rule SpawnRuleSpec, ctx SpawnValidationContext) []SpawnValidationIssue {
	defSpace := rule.DefinitionOriginSpace
	if defSpace == "" {
		defSpace = ctx.DefinitionSpace
	}
	ownerSpace := rule.InstanceOwnerSpace
	if ownerSpace == "" {
		ownerSpace = defSpace
	}
	origin := ProcessInstanceOrigin{
		DefinitionOriginSpace: defSpace,
		InstanceOwnerSpace:    ownerSpace,
	}
	if err := origin.Validate(); err != nil {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueInvalidSpec,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "origin",
			Message:   err.Error(),
			Err:       err,
		}}
	}
	if ctx.DefinitionSpace != "" && rule.DefinitionOriginSpace != "" {
		ctxNorm, ctxErr := NormalizeSpacePath(ctx.DefinitionSpace)
		defNorm, defErr := NormalizeSpacePath(rule.DefinitionOriginSpace)
		if ctxErr == nil && defErr == nil && ctxNorm != defNorm {
			return []SpawnValidationIssue{{
				Code:      SpawnIssueCrossSpaceDenied,
				RuleIndex: idx,
				RuleID:    rule.RuleID,
				Field:     "definition_origin_space",
				Message:   fmt.Sprintf("spawn rule %q definition_origin_space %q does not match definition space %q", rule.RuleID, defNorm, ctxNorm),
				Err:       ErrSpawnCrossSpaceDenied,
			}}
		}
	}
	if err := origin.ValidateTriggerScope(ctx.AllowCrossSpaceTrigger); err != nil {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueCrossSpaceDenied,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "instance_owner_space",
			Message:   err.Error(),
			Err:       ErrSpawnCrossSpaceDenied,
		}}
	}
	return nil
}

func validateSpawnRolesAndMapping(
	idx int,
	rule SpawnRuleSpec,
	ctx SpawnValidationContext,
	processRoles map[string]RoleSpec,
) []SpawnValidationIssue {
	var issues []SpawnValidationIssue
	eventRoles := indexRoleSpecs(ctx.EventTypeRoles[rule.EventTypeID])

	for _, keyRole := range rule.KeyRoles {
		if strings.TrimSpace(keyRole) == "" || strings.ContainsAny(keyRole, ", \t\r\n") {
			continue
		}
		procSpec, declared := processRoles[keyRole]
		if !declared {
			issues = append(issues, SpawnValidationIssue{
				Code:      SpawnIssueUndeclaredRole,
				RuleIndex: idx,
				RuleID:    rule.RuleID,
				Field:     "key_roles",
				Message:   fmt.Sprintf("spawn rule %q #key role %q is not declared in process definition", rule.RuleID, keyRole),
				Err:       ErrSpawnUndeclaredRole,
			})
			continue
		}
		eventSpec, mappable := eventRoles[keyRole]
		if !mappable {
			issues = append(issues, SpawnValidationIssue{
				Code:      SpawnIssueUnmappedRole,
				RuleIndex: idx,
				RuleID:    rule.RuleID,
				Field:     "key_roles",
				Message:   fmt.Sprintf("spawn rule %q #key role %q cannot be mapped from event type %q", rule.RuleID, keyRole, rule.EventTypeID),
				Err:       ErrSpawnUnmappedRole,
			})
			continue
		}
		issues = append(issues, checkRoleMappingCompatibility(idx, rule, keyRole, "key_roles", eventSpec, procSpec, ctx.TypeHierarchy, ErrSpawnUnmappedRole)...)
	}

	issues = append(issues, validateSpawnRequiredRoles(idx, rule, ctx, eventRoles)...)
	return issues
}

func validateSpawnRequiredRoles(
	idx int,
	rule SpawnRuleSpec,
	ctx SpawnValidationContext,
	eventRoles map[string]RoleSpec,
) []SpawnValidationIssue {
	var issues []SpawnValidationIssue
	for _, procSpec := range ctx.ProcessRoles {
		if procSpec.EffectiveMinCardinality() <= 0 {
			continue
		}
		eventSpec, mappable := eventRoles[procSpec.Name]
		if !mappable {
			issues = append(issues, SpawnValidationIssue{
				Code:      SpawnIssueMissingRequiredRole,
				RuleIndex: idx,
				RuleID:    rule.RuleID,
				Field:     "process_roles",
				Message:   fmt.Sprintf("spawn rule %q cannot populate required process role %q from event type %q", rule.RuleID, procSpec.Name, rule.EventTypeID),
				Err:       ErrSpawnMissingRequiredRole,
			})
			continue
		}
		issues = append(issues, checkRoleMappingCompatibility(idx, rule, procSpec.Name, "process_roles", eventSpec, procSpec, ctx.TypeHierarchy, ErrSpawnMissingRequiredRole)...)
	}
	return issues
}

func checkRoleMappingCompatibility(
	idx int,
	rule SpawnRuleSpec,
	roleName string,
	field string,
	eventSpec RoleSpec,
	procSpec RoleSpec,
	hierarchy TypeHierarchy,
	cardErr error,
) []SpawnValidationIssue {
	var issues []SpawnValidationIssue
	if !roleCardinalityCompatible(eventSpec, procSpec) {
		code := SpawnIssueUnmappedRole
		if errors.Is(cardErr, ErrSpawnMissingRequiredRole) {
			code = SpawnIssueMissingRequiredRole
		}
		issues = append(issues, SpawnValidationIssue{
			Code:      code,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     field,
			Message:   fmt.Sprintf("spawn rule %q role %q event max_cardinality %d is below process min_cardinality %d", rule.RuleID, roleName, eventSpec.MaxCardinality, procSpec.EffectiveMinCardinality()),
			Err:       cardErr,
		})
	}
	if !roleTargetTypesCompatible(eventSpec, procSpec, hierarchy) {
		issues = append(issues, SpawnValidationIssue{
			Code:      SpawnIssueRoleTypeMismatch,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     field,
			Message:   fmt.Sprintf("spawn rule %q role %q type from %q is incompatible with process role type", rule.RuleID, roleName, rule.EventTypeID),
			Err:       cardErr,
		})
	}
	return issues
}

func roleCardinalityCompatible(eventSpec, procSpec RoleSpec) bool {
	procMin := procSpec.EffectiveMinCardinality()
	if procMin > 0 && eventSpec.MaxCardinality > 0 && eventSpec.MaxCardinality < procMin {
		return false
	}
	return true
}

func roleTargetTypesCompatible(eventSpec, procSpec RoleSpec, hierarchy TypeHierarchy) bool {
	eventTypes := eventSpec.AllowedTargetTypes()
	procTypes := procSpec.AllowedTargetTypes()
	if len(procTypes) == 0 {
		return true
	}
	if len(eventTypes) == 0 {
		return false
	}
	for _, et := range eventTypes {
		if !typeCoveredByTargets(et, procTypes, hierarchy) {
			return false
		}
	}
	return true
}

func typeCoveredByTargets(sourceType string, targetTypes []string, hierarchy TypeHierarchy) bool {
	for _, pt := range targetTypes {
		if sourceType == pt {
			return true
		}
		if len(hierarchy) > 0 && hierarchy.IsSubtypeOf(sourceType, pt) {
			return true
		}
	}
	return false
}

func validateSpawnInitState(
	idx int,
	rule SpawnRuleSpec,
	declaredStates map[string]bool,
	initialStates map[string]bool,
) []SpawnValidationIssue {
	if rule.InitStateID == "" {
		for stateID := range initialStates {
			if declaredStates[stateID] {
				return nil
			}
		}
		return []SpawnValidationIssue{{
			Code:      SpawnIssueInvalidInitState,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "init_state_id",
			Message:   fmt.Sprintf("spawn rule %q has no enterable *initial state in process definition", rule.RuleID),
			Err:       ErrSpawnInvalidInitState,
		}}
	}
	if strings.TrimSpace(rule.InitStateID) != rule.InitStateID || strings.ContainsAny(rule.InitStateID, " \t\r\n") {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueInvalidInitState,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "init_state_id",
			Message:   fmt.Sprintf("spawn rule %q #init state %q is malformed", rule.RuleID, rule.InitStateID),
			Err:       ErrSpawnInvalidInitState,
		}}
	}
	if !declaredStates[rule.InitStateID] {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueInvalidInitState,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "init_state_id",
			Message:   fmt.Sprintf("spawn rule %q #init state %q is not declared in process definition", rule.RuleID, rule.InitStateID),
			Err:       ErrSpawnInvalidInitState,
		}}
	}
	if !initialStates[rule.InitStateID] {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueInvalidInitState,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "init_state_id",
			Message:   fmt.Sprintf("spawn rule %q #init state %q is not an enterable *initial state", rule.RuleID, rule.InitStateID),
			Err:       ErrSpawnInvalidInitState,
		}}
	}
	return nil
}

func validateSpawnGuard(idx int, rule SpawnRuleSpec, ctx SpawnValidationContext) []SpawnValidationIssue {
	if rule.GuardPredicate == "" {
		return nil
	}
	if isForbiddenSpawnPredicate(rule.GuardPredicate) {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueCircularDependency,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "guard_predicate",
			Message:   fmt.Sprintf("spawn rule %q guard %q directly references process-instance predicate", rule.RuleID, rule.GuardPredicate),
			Err:       ErrSpawnCircularDependency,
		}}
	}
	guardDef, ok := ctx.GuardRules[rule.GuardPredicate]
	if !ok {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueInvalidGuard,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "guard_predicate",
			Message:   fmt.Sprintf("spawn rule %q guard predicate %q is not declared in guard catalog", rule.RuleID, rule.GuardPredicate),
			Err:       ErrSpawnInvalidGuard,
		}}
	}
	if !spawnGuardHasVerifiableMetadata(guardDef) {
		return []SpawnValidationIssue{{
			Code:      SpawnIssueInvalidGuard,
			RuleIndex: idx,
			RuleID:    rule.RuleID,
			Field:     "guard_predicate",
			Message:   fmt.Sprintf("spawn rule %q guard predicate %q lacks signature or mangle clause metadata", rule.RuleID, rule.GuardPredicate),
			Err:       ErrSpawnInvalidGuard,
		}}
	}
	return checkSpawnGuardCircularity(idx, rule.RuleID, rule.GuardPredicate, guardDef, ctx.GuardRules, make(map[string]bool))
}

func spawnGuardHasVerifiableMetadata(guardDef SpawnGuardRule) bool {
	if strings.TrimSpace(guardDef.MangleClause) != "" {
		return true
	}
	if guardDef.Signature == nil {
		return false
	}
	return len(guardDef.Signature.ArgTypes) > 0 || len(guardDef.Signature.Roles) > 0
}

func checkSpawnGuardCircularity(
	idx int,
	ruleID string,
	predName string,
	guardDef SpawnGuardRule,
	catalog map[string]SpawnGuardRule,
	visited map[string]bool,
) []SpawnValidationIssue {
	if visited[predName] {
		return nil
	}
	visited[predName] = true
	var issues []SpawnValidationIssue
	if guardDef.Signature != nil {
		if reason, circular := signatureDependsOnPendingProcess(*guardDef.Signature); circular {
			issues = append(issues, SpawnValidationIssue{
				Code:      SpawnIssueCircularDependency,
				RuleIndex: idx,
				RuleID:    ruleID,
				Field:     "guard_predicate",
				Message:   fmt.Sprintf("spawn rule %q guard %q signature %s", ruleID, predName, reason),
				Err:       ErrSpawnCircularDependency,
			})
		}
	}
	if strings.TrimSpace(guardDef.MangleClause) == "" {
		return issues
	}
	unit, err := parse.Unit(strings.NewReader(guardDef.MangleClause))
	if err != nil {
		issues = append(issues, SpawnValidationIssue{
			Code:      SpawnIssueInvalidGuard,
			RuleIndex: idx,
			RuleID:    ruleID,
			Field:     "guard_predicate",
			Message:   fmt.Sprintf("spawn rule %q guard %q clause failed to parse: %v", ruleID, predName, err),
			Err:       ErrSpawnInvalidGuard,
		})
		return issues
	}
	referenced := collectManglePremisePredicates(unit)
	for _, ref := range referenced {
		if isForbiddenSpawnPredicate(ref) {
			issues = append(issues, SpawnValidationIssue{
				Code:      SpawnIssueCircularDependency,
				RuleIndex: idx,
				RuleID:    ruleID,
				Field:     "guard_predicate",
				Message:   fmt.Sprintf("spawn rule %q guard %q depends on forbidden predicate %q (circular dependency on pending process instance)", ruleID, predName, ref),
				Err:       ErrSpawnCircularDependency,
			})
			continue
		}
		if helper, exists := catalog[ref]; exists {
			issues = append(issues, checkSpawnGuardCircularity(idx, ruleID, ref, helper, catalog, visited)...)
		}
	}
	return issues
}

func signatureDependsOnPendingProcess(sig PredicateSignature) (string, bool) {
	for i, argType := range sig.ArgTypes {
		if isPendingProcessTypeToken(argType) {
			return fmt.Sprintf("arg_types[%d] (%q) references pending process instance", i, argType), true
		}
	}
	for i, role := range sig.Roles {
		if isPendingProcessTypeToken(role.EntityKind) || isPendingProcessRoleName(role.Name) {
			return fmt.Sprintf("roles[%d] (%s:%s) references pending process instance", i, role.Name, role.EntityKind), true
		}
	}
	return "", false
}

func isPendingProcessTypeToken(raw string) bool {
	norm := strings.ToLower(strings.TrimSpace(raw))
	norm = strings.TrimPrefix(norm, "type:")
	norm = strings.TrimPrefix(norm, "kind:")
	switch norm {
	case string(ObjectKindProcessInstance), "process", "pending_process", "pending_instance":
		return true
	default:
		return false
	}
}

func isPendingProcessRoleName(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ObjectKindProcessInstance), "pending_process", "pending_instance", "target_process", "spawned_process", "process":
		return true
	default:
		return false
	}
}

func isForbiddenSpawnPredicate(pred string) bool {
	switch strings.ToLower(strings.TrimSpace(pred)) {
	case "part_of", "process_state", "in_state", "current_state", "process_instance", "transition_projection":
		return true
	default:
		return false
	}
}

func collectManglePremisePredicates(unit parse.SourceUnit) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(sym string) {
		if sym == "" || seen[sym] {
			return
		}
		seen[sym] = true
		out = append(out, sym)
	}
	for _, clause := range unit.Clauses {
		for _, premise := range clause.Premises {
			collectTermPredicates(premise, add)
		}
	}
	return out
}

func collectTermPredicates(term ast.Term, add func(string)) {
	switch t := term.(type) {
	case ast.Atom:
		add(t.Predicate.Symbol)
	case ast.NegAtom:
		add(t.Atom.Predicate.Symbol)
	case ast.TemporalAtom:
		add(t.Atom.Predicate.Symbol)
	case ast.TemporalLiteral:
		collectTermPredicates(t.Literal, add)
	}
}

func indexRoleSpecs(specs []RoleSpec) map[string]RoleSpec {
	out := make(map[string]RoleSpec, len(specs))
	for _, spec := range specs {
		if spec.Name != "" {
			out[spec.Name] = spec
		}
	}
	return out
}

func indexStringSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		if v != "" {
			out[v] = true
		}
	}
	return out
}
