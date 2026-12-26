package domain

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"codeberg.org/TauCeti/mangle-go/ast"
)

// GuardTruth is the five-state adjudication projection used by process guards.
type GuardTruth string

const (
	GuardTruthTrue      GuardTruth = "TRUE"
	GuardTruthFalse     GuardTruth = "FALSE"
	GuardTruthUnknown   GuardTruth = "UNKNOWN"
	GuardTruthContested GuardTruth = "CONTESTED"

	GuardTrue      = GuardTruthTrue
	GuardFalse     = GuardTruthFalse
	GuardUnknown   = GuardTruthUnknown
	GuardContested = GuardTruthContested
)

func (t GuardTruth) Valid() bool {
	switch t {
	case GuardTruthTrue, GuardTruthFalse, GuardTruthUnknown, GuardTruthContested:
		return true
	default:
		return false
	}
}

func (t GuardTruth) Effective() GuardTruth {
	if t == "" {
		return GuardTruthUnknown
	}
	return t
}

func (t GuardTruth) Known() bool {
	return t == GuardTruthTrue || t == GuardTruthFalse
}

// Coverage outcome tokens required by slice 056 for incomplete inputs.
const (
	CoverageOutcomePendingObservation   = "PENDING_OBSERVATION"
	CoverageOutcomeInsufficientCoverage = "INSUFFICIENT_COVERAGE"
)

// InputCoverage describes whether an input set was complete for adjudication.
// Outcome carries the caller-facing outcome token (PENDING_OBSERVATION or
// INSUFFICIENT_COVERAGE), while Reason retains the detailed diagnostic cause.
type InputCoverage struct {
	Complete bool   `json:"complete"`
	Outcome  string `json:"outcome,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func CompleteInputCoverage() InputCoverage {
	return InputCoverage{Complete: true}
}

func IncompleteInputCoverage(reason string) InputCoverage {
	return InputCoverage{Complete: false, Outcome: CoverageOutcomeInsufficientCoverage, Reason: reason}
}

func (c InputCoverage) Effective() InputCoverage {
	if c.Complete {
		out := c
		out.Outcome = ""
		return out
	}
	if strings.TrimSpace(c.Reason) == "" {
		c.Reason = "INCOMPLETE"
	}
	if strings.TrimSpace(c.Outcome) == "" {
		c.Outcome = CoverageOutcomeInsufficientCoverage
	}
	return c
}

// TransitionProjection is an adjudicated process transition projection.
// The stable dedup tuple is (InstanceID, ProcessDefVersion, Dimension, RuleID,
// EventID, PrevStateID).
type TransitionProjection struct {
	InstanceID         string        `json:"instance_id"`
	ProcessDefID       string        `json:"process_def_id,omitempty"`
	ProcessDefVersion  uint64        `json:"process_def_version"`
	Dimension          string        `json:"dimension,omitempty"`
	RuleID             string        `json:"rule_id"`
	EventID            string        `json:"event_id"`
	PrevStateID        string        `json:"prev_state_id,omitempty"`
	NextStateID        string        `json:"next_state_id,omitempty"`
	GuardTruth         GuardTruth    `json:"guard_truth,omitempty"`
	InputCoverage      InputCoverage `json:"input_coverage"`
	SupportingClaimIDs []string      `json:"supporting_claim_ids,omitempty"`
}

func (p TransitionProjection) DedupKey() string {
	return TransitionProjectionDedupKey(
		p.InstanceID,
		p.ProcessDefVersion,
		p.Dimension,
		p.RuleID,
		p.EventID,
		p.PrevStateID,
	)
}

func TransitionProjectionDedupKey(
	instanceID string,
	processDefVersion uint64,
	dimension, ruleID, eventID, prevStateID string,
) string {
	parts := []string{
		strconv.Quote(instanceID),
		strconv.FormatUint(processDefVersion, 10),
		strconv.Quote(dimension),
		strconv.Quote(ruleID),
		strconv.Quote(eventID),
		strconv.Quote(prevStateID),
	}
	return strings.Join(parts, "|")
}

func (p TransitionProjection) Validate() error {
	if strings.TrimSpace(p.InstanceID) == "" {
		return fmt.Errorf("%w: transition projection instance_id is required", ErrInvalidInput)
	}
	if p.ProcessDefVersion == 0 {
		return fmt.Errorf("%w: transition projection process_def_version must be positive", ErrInvalidInput)
	}
	if strings.TrimSpace(p.RuleID) == "" {
		return fmt.Errorf("%w: transition projection rule_id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(p.EventID) == "" {
		return fmt.Errorf("%w: transition projection event_id is required", ErrInvalidInput)
	}
	if p.GuardTruth != "" && !p.GuardTruth.Valid() {
		return fmt.Errorf("%w: guard truth must be TRUE, FALSE, UNKNOWN, or CONTESTED", ErrInvalidInput)
	}
	return nil
}

// ProcessInstance is one deterministic process instance with its per-dimension
// state vector.
type ProcessInstance struct {
	ID     string            `json:"id"`
	States map[string]string `json:"states,omitempty"`
}

// ProcessEvent is one delivered process event kind addressed by a stable id.
type ProcessEvent struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// ProcessTransitionSpec declares one deterministic transition rule.
type ProcessTransitionSpec struct {
	ID          string `json:"id"`
	Dimension   string `json:"dimension"`
	FromState   string `json:"from_state"`
	ToState     string `json:"to_state"`
	EventKind   string `json:"event_kind"`
	MatchClause string `json:"match_clause,omitempty"`
	Comparison  string `json:"comparison,omitempty"`
	GuardRuleID string `json:"guard_rule_id,omitempty"`
}

// StaticExclusionProof is a manifest-bound proof that two competing branches
// of one process definition version cannot both be active for one dimension
// and event.
type StaticExclusionProof struct {
	ProcessDefID      string `json:"process_def_id,omitempty"`
	ProcessDefVersion uint64 `json:"process_def_version"`
	Dimension         string `json:"dimension"`
	EventID           string `json:"event_id"`
	BranchA           string `json:"branch_a"`
	BranchB           string `json:"branch_b"`
	Basis             string `json:"basis,omitempty"`
}

// ProcessEvalInput carries the adjudicated facts, composition view, coverage
// decision, instances, delivered events, and frozen transitions for evaluation.
type ProcessEvalInput struct {
	Manifest         SemanticManifest
	Facts            EvalSnapshot
	PartOf           PartOfView
	Coverage         InputCoverage
	Instances        []ProcessInstance
	Events           []ProcessEvent
	Transitions      []ProcessTransitionSpec
	PerspectiveID    string
	StaticExclusions []StaticExclusionProof
}

// ProcessEvalResult is the deterministic adjudication outcome.
type ProcessEvalResult struct {
	Projections        []TransitionProjection
	GuardTruth         map[string]GuardTruth
	HeldCandidates     []string
	ConfirmedFacts     []BaselineFact
	DisputedRootObsIDs []string
	Conflict           bool
}

type compiledTransition struct {
	spec  ProcessTransitionSpec
	roles []string
}

type roleMatchClass int

const (
	roleMatchMatched roleMatchClass = iota
	roleMatchMismatch
	roleMatchInconclusive
	roleMatchContested
)

type roleIndex struct {
	safe           map[string]map[string]map[string]bool
	contested      map[string]map[string]map[string]bool
	contestedRoots map[string]map[string][]string
}

type processGuardProgram struct {
	onto               EffectiveOntology
	head               string
	negatedPredicates  map[string]bool
	positivePredicates map[string]bool
	negativePredicates map[string]bool
}

type processEvalContext struct {
	manifest        SemanticManifest
	snapshot        EvalSnapshot
	coverage        InputCoverage
	partOf          PartOfView
	safeFacts       []BaselineFact
	possibleFacts   []BaselineFact
	roleIndex       roleIndex
	guardPrograms   map[string]processGuardProgram
	guardTruthCache map[string]GuardTruth
	disputedRoots   map[string]bool
	perspectiveID   string
	exclusions      []StaticExclusionProof
}

// EvaluateProcess evaluates deterministic transitions against adjudicated safe
// facts with explicit role alignment, part_of ownership, four-valued guards,
// and 16-combination competition disambiguation.
func EvaluateProcess(input ProcessEvalInput) (ProcessEvalResult, error) {
	if strings.TrimSpace(input.Manifest.SemanticDigest) == "" {
		return ProcessEvalResult{}, fmt.Errorf("%w: process evaluation requires a frozen semantic manifest", ErrInvalidInput)
	}
	if input.Manifest.Version == 0 {
		return ProcessEvalResult{}, fmt.Errorf("%w: process definition version must be positive", ErrInvalidInput)
	}
	coverage := input.Coverage.Effective()
	safeFacts := AdjudicatedSafeFacts(input.Facts, coverage)
	ctx := &processEvalContext{
		manifest:        input.Manifest,
		snapshot:        input.Facts,
		coverage:        coverage,
		partOf:          input.PartOf,
		safeFacts:       safeFacts,
		possibleFacts:   possibleAdjudicatedFacts(input.Facts),
		roleIndex:       buildRoleIndex(input.Facts),
		guardPrograms:   make(map[string]processGuardProgram),
		guardTruthCache: make(map[string]GuardTruth),
		disputedRoots:   make(map[string]bool),
		perspectiveID:   strings.TrimSpace(input.PerspectiveID),
		exclusions:      slices.Clone(input.StaticExclusions),
	}
	states, instanceOrder, instanceSet, err := prepareProcessInstances(input.Instances)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	transitions, err := compileProcessTransitions(input.Transitions)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	result := ProcessEvalResult{
		GuardTruth:     make(map[string]GuardTruth, len(transitions)),
		ConfirmedFacts: safeFacts,
	}
	projections := make(map[string]TransitionProjection)
	held := make(map[string]bool)
	addHeld := func(id string) {
		if id != "" {
			held[id] = true
		}
	}
	for _, event := range orderedProcessEvents(input.Events) {
		if err := processEvent(ctx, event, transitions, states, instanceOrder, instanceSet, projections, addHeld, &result); err != nil {
			return ProcessEvalResult{}, err
		}
	}
	result.Projections = sortedProjections(projections)
	result.HeldCandidates = sortedSetKeys(held)
	result.DisputedRootObsIDs = sortedSetKeys(ctx.disputedRoots)
	return result, nil
}

func prepareProcessInstances(instances []ProcessInstance) (map[string]map[string]string, []string, map[string]bool, error) {
	states := make(map[string]map[string]string, len(instances))
	order := make([]string, 0, len(instances))
	set := make(map[string]bool, len(instances))
	for _, instance := range instances {
		if strings.TrimSpace(instance.ID) == "" {
			return nil, nil, nil, fmt.Errorf("%w: process instance id is required", ErrInvalidInput)
		}
		if set[instance.ID] {
			return nil, nil, nil, fmt.Errorf("%w: duplicate process instance %q", ErrInvalidInput, instance.ID)
		}
		set[instance.ID] = true
		order = append(order, instance.ID)
		copied := make(map[string]string, len(instance.States))
		for dimension, state := range instance.States {
			copied[dimension] = state
		}
		states[instance.ID] = copied
	}
	slices.Sort(order)
	return states, order, set, nil
}

func compileProcessTransitions(specs []ProcessTransitionSpec) ([]compiledTransition, error) {
	transitions := make([]compiledTransition, 0, len(specs))
	ruleIDs := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if strings.TrimSpace(spec.ID) == "" {
			return nil, fmt.Errorf("%w: transition rule id is required", ErrInvalidInput)
		}
		if ruleIDs[spec.ID] {
			return nil, fmt.Errorf("%w: duplicate transition rule %q", ErrInvalidInput, spec.ID)
		}
		ruleIDs[spec.ID] = true
		roles, err := parseMatchRoles(spec.MatchClause)
		if err != nil {
			return nil, err
		}
		transitions = append(transitions, compiledTransition{spec: spec, roles: roles})
	}
	sort.Slice(transitions, func(i, j int) bool {
		return transitions[i].spec.ID < transitions[j].spec.ID
	})
	return transitions, nil
}

func orderedProcessEvents(events []ProcessEvent) []ProcessEvent {
	seen := make(map[string]bool, len(events))
	ordered := make([]ProcessEvent, 0, len(events))
	for _, event := range events {
		if event.ID != "" {
			if seen[event.ID] {
				continue
			}
			seen[event.ID] = true
		}
		ordered = append(ordered, event)
	}
	return ordered
}

func sortedProjections(projections map[string]TransitionProjection) []TransitionProjection {
	keys := make([]string, 0, len(projections))
	for key := range projections {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	ordered := make([]TransitionProjection, 0, len(keys))
	for _, key := range keys {
		ordered = append(ordered, projections[key])
	}
	return ordered
}

func processEvent(
	ctx *processEvalContext,
	event ProcessEvent,
	transitions []compiledTransition,
	states map[string]map[string]string,
	instanceOrder []string,
	instanceSet map[string]bool,
	projections map[string]TransitionProjection,
	addHeld func(string),
	result *ProcessEvalResult,
) error {
	pool, owned := ctx.ownershipCandidates(event.ID, instanceOrder, instanceSet)
	if owned {
		if len(pool) == 0 {
			return nil
		}
		if len(pool) > 1 {
			for _, instanceID := range pool {
				addHeld(instanceID)
			}
			return nil
		}
		return resolveInstanceEvent(ctx, event, pool[0], transitions, states, projections, addHeld, result)
	}
	for _, instanceID := range selectCandidateInstances(ctx, event, transitions, states, instanceOrder, addHeld) {
		if err := resolveInstanceEvent(ctx, event, instanceID, transitions, states, projections, addHeld, result); err != nil {
			return err
		}
	}
	return nil
}

func transitionApplicable(ctx *processEvalContext, event ProcessEvent, tr compiledTransition, instanceID string, states map[string]map[string]string) bool {
	spec := tr.spec
	if spec.EventKind != "" && spec.EventKind != event.Kind {
		return false
	}
	return states[instanceID][spec.Dimension] == spec.FromState
}

func selectCandidateInstances(
	ctx *processEvalContext,
	event ProcessEvent,
	transitions []compiledTransition,
	states map[string]map[string]string,
	pool []string,
	addHeld func(string),
) []string {
	var candidates []string
	for _, instanceID := range pool {
		for _, tr := range transitions {
			if transitionApplicable(ctx, event, tr, instanceID, states) {
				candidates = append(candidates, instanceID)
				break
			}
		}
	}
	if len(candidates) > 1 {
		for _, instanceID := range candidates {
			addHeld(instanceID)
		}
		return nil
	}
	return candidates
}

func resolveInstanceEvent(
	ctx *processEvalContext,
	event ProcessEvent,
	instanceID string,
	transitions []compiledTransition,
	states map[string]map[string]string,
	projections map[string]TransitionProjection,
	addHeld func(string),
	result *ProcessEvalResult,
) error {
	type groupKey struct {
		dimension string
		from      string
	}
	groups := make(map[groupKey][]compiledTransition)
	var groupOrder []groupKey
	for _, tr := range transitions {
		if !transitionApplicable(ctx, event, tr, instanceID, states) {
			continue
		}
		key := groupKey{dimension: tr.spec.Dimension, from: tr.spec.FromState}
		if _, ok := groups[key]; !ok {
			groupOrder = append(groupOrder, key)
		}
		groups[key] = append(groups[key], tr)
	}
	sort.Slice(groupOrder, func(i, j int) bool {
		if groupOrder[i].dimension != groupOrder[j].dimension {
			return groupOrder[i].dimension < groupOrder[j].dimension
		}
		return groupOrder[i].from < groupOrder[j].from
	})
	for _, key := range groupOrder {
		if err := resolveCompetition(ctx, event, instanceID, key.dimension, groups[key], states, projections, addHeld, result); err != nil {
			return err
		}
	}
	return nil
}

func resolveCompetition(
	ctx *processEvalContext,
	event ProcessEvent,
	instanceID, dimension string,
	group []compiledTransition,
	states map[string]map[string]string,
	projections map[string]TransitionProjection,
	addHeld func(string),
	result *ProcessEvalResult,
) error {
	truths := make([]GuardTruth, len(group))
	trueIndex := -1
	trueCount := 0
	for i, tr := range group {
		truth, err := guardTruth(ctx, event.ID, instanceID, tr)
		if err != nil {
			return err
		}
		truths[i] = truth
		result.GuardTruth[tr.spec.ID] = truth
		if truth == GuardTruthTrue {
			trueCount++
			trueIndex = i
		}
	}
	if trueCount == 0 {
		return nil
	}
	if trueCount > 1 {
		result.Conflict = true
		return nil
	}
	for i, truth := range truths {
		if i == trueIndex || truth == GuardTruthFalse {
			continue
		}
		if ctx.staticExclusionDischarges(event.ID, dimension, group[trueIndex].spec.ID, group[i].spec.ID) {
			continue
		}
		for _, tr := range group {
			addHeld(tr.spec.ID)
		}
		return nil
	}
	winner := group[trueIndex].spec
	projection := TransitionProjection{
		InstanceID:        instanceID,
		ProcessDefID:      ctx.manifest.ProcessDefID,
		ProcessDefVersion: ctx.manifest.Version,
		Dimension:         dimension,
		RuleID:            winner.ID,
		EventID:           event.ID,
		PrevStateID:       states[instanceID][dimension],
		NextStateID:       winner.ToState,
		GuardTruth:        GuardTruthTrue,
		InputCoverage:     ctx.coverage,
	}
	if err := projection.Validate(); err != nil {
		return err
	}
	key := projection.DedupKey()
	if _, exists := projections[key]; !exists {
		projections[key] = projection
	}
	states[instanceID][dimension] = winner.ToState
	return nil
}

func guardTruth(ctx *processEvalContext, eventID, instanceID string, tr compiledTransition) (GuardTruth, error) {
	spec := tr.spec
	cacheKey := spec.ID + "\x00" + eventID + "\x00" + instanceID
	if truth, ok := ctx.guardTruthCache[cacheKey]; ok {
		return truth, nil
	}
	truths := make([]GuardTruth, 0, 3)
	roleClass, roots := ctx.roleIndex.classify(eventID, instanceID, tr.roles)
	addDisputed(ctx, roots)
	switch roleClass {
	case roleMatchMatched:
		truths = append(truths, GuardTruthTrue)
	case roleMatchMismatch:
		truths = append(truths, GuardTruthFalse)
	case roleMatchInconclusive:
		truths = append(truths, GuardTruthUnknown)
	case roleMatchContested:
		truths = append(truths, GuardTruthContested)
	}
	if strings.TrimSpace(spec.Comparison) != "" {
		truth, roots, err := evaluateComparisonGuard(ctx.snapshot, ctx.coverage, spec.Comparison, eventID)
		if err != nil {
			return GuardTruthUnknown, err
		}
		addDisputed(ctx, roots)
		truths = append(truths, truth)
	}
	if strings.TrimSpace(spec.GuardRuleID) != "" {
		truth, roots, err := externalGuardTruth(ctx, spec.GuardRuleID, eventID)
		if err != nil {
			return GuardTruthUnknown, err
		}
		addDisputed(ctx, roots)
		truths = append(truths, truth)
	}
	truth := combineGuardTruths(truths)
	ctx.guardTruthCache[cacheKey] = truth
	return truth, nil
}

func combineGuardTruths(truths []GuardTruth) GuardTruth {
	hasUnknown := false
	hasContested := false
	for _, truth := range truths {
		switch truth.Effective() {
		case GuardTruthFalse:
			return GuardTruthFalse
		case GuardTruthUnknown:
			hasUnknown = true
		case GuardTruthContested:
			hasContested = true
		}
	}
	if hasUnknown {
		return GuardTruthUnknown
	}
	if hasContested {
		return GuardTruthContested
	}
	return GuardTruthTrue
}

func externalGuardTruth(ctx *processEvalContext, guardID, eventID string) (GuardTruth, []string, error) {
	program, err := guardProgram(ctx, guardID)
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	if !ctx.coverage.Complete {
		return GuardTruthUnknown, nil, nil
	}
	safeSnap, err := EvaluateSpace(program.onto, filterBaselineToOntology(ctx.safeFacts, program.onto), NewSpaceLedger(), EvalOptions{})
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	possibleSnap, err := EvaluateSpace(program.onto, filterBaselineToOntology(ctx.possibleFacts, program.onto), NewSpaceLedger(), EvalOptions{})
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	safeFact := QueryFactStatus(safeSnap, program.head, eventID)
	possibleFact := QueryFactStatus(possibleSnap, program.head, eventID)
	safeHit := safeFact.Status == StatusSupported && len(safeFact.RefutingRootObsIDs) == 0
	possibleHit := (possibleFact.Status == StatusSupported || possibleFact.Status == StatusContested) &&
		len(possibleFact.SupportingRootObsIDs) > 0
	if safeHit {
		if possibleHit {
			return GuardTruthTrue, nil, nil
		}
		roots := contestedRootsForNegatedPredicates(ctx.snapshot, program.negatedPredicates)
		if len(roots) == 0 {
			roots = allFactRoots(possibleFact)
		}
		if len(roots) == 0 {
			roots = guardDisputedRoots(ctx, program)
		}
		return GuardTruthContested, roots, nil
	}
	if possibleHit {
		possibleRoots := allFactRoots(possibleFact)
		disputed := intersectRoots(possibleRoots, snapshotDisputedRoots(ctx.snapshot))
		if len(disputed) > 0 {
			return GuardTruthContested, disputed, nil
		}
		return GuardTruthContested, possibleRoots, nil
	}
	upperHit, err := externalGuardUpperBound(ctx, program, eventID)
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	if upperHit {
		roots := guardDisputedRoots(ctx, program)
		if len(roots) == 0 {
			roots = contestedRootsForNegatedPredicates(ctx.snapshot, program.negatedPredicates)
		}
		return GuardTruthContested, roots, nil
	}
	return GuardTruthFalse, nil, nil
}

func guardProgram(ctx *processEvalContext, guardID string) (processGuardProgram, error) {
	if program, ok := ctx.guardPrograms[guardID]; ok {
		return program, nil
	}
	definition, ok := ctx.manifest.ResolveExecutableDefinition(guardID)
	if !ok || definition.Rule == nil {
		return processGuardProgram{}, fmt.Errorf("%w: guard %q is not pinned in the semantic manifest", ErrInvalidInput, guardID)
	}
	rule := *definition.Rule
	onto, negated, err := buildGuardOntology(ctx.manifest, rule)
	if err != nil {
		return processGuardProgram{}, err
	}
	unit, err := parseSourceUnit(rule.MangleClause)
	if err != nil {
		return processGuardProgram{}, err
	}
	if len(unit.Clauses) == 0 {
		return processGuardProgram{}, fmt.Errorf("%w: guard %q has no clause", ErrInvalidMangleRule, guardID)
	}
	headAtom := unit.Clauses[0].Head
	head := strings.TrimSpace(rule.HeadPredicate)
	if head == "" {
		head = headAtom.Predicate.Symbol
	}
	pinnedHeadKey := predicateArityKey(headAtom.Predicate.Symbol, headAtom.Predicate.Arity)
	positive, negative, err := guardRulePolarities(collectGuardRules(ctx.manifest, rule), pinnedHeadKey)
	if err != nil {
		return processGuardProgram{}, err
	}
	program := processGuardProgram{
		onto:               onto,
		head:               head,
		negatedPredicates:  negated,
		positivePredicates: positive,
		negativePredicates: negative,
	}
	ctx.guardPrograms[guardID] = program
	return program, nil
}

func buildGuardOntology(manifest SemanticManifest, pinned RuleDef) (EffectiveOntology, map[string]bool, error) {
	onto := EffectiveOntology{
		Terms:      make(map[string]TermDef),
		Rules:      make(map[string]RuleDef),
		Principles: make(map[string]PrincipleCard),
	}
	negated := make(map[string]bool)
	for _, rule := range collectGuardRules(manifest, pinned) {
		if rule.ID != "" {
			onto.Rules[rule.ID] = rule
		}
		unit, err := parseSourceUnit(rule.MangleClause)
		if err != nil {
			return EffectiveOntology{}, nil, err
		}
		if len(unit.Clauses) == 0 {
			return EffectiveOntology{}, nil, fmt.Errorf("%w: guard %q has no clause", ErrInvalidMangleRule, rule.ID)
		}
		clause := unit.Clauses[0]
		ensureGuardTerm(onto.Terms, clause.Head)
		for _, atom := range guardClausePremiseAtoms(clause) {
			ensureGuardTerm(onto.Terms, atom)
		}
		for _, premise := range clause.Premises {
			neg, ok := premise.(ast.NegAtom)
			if !ok {
				continue
			}
			negated[predicateArityKey(neg.Atom.Predicate.Symbol, neg.Atom.Predicate.Arity)] = true
		}
	}
	return onto, negated, nil
}

type guardPremisePolarity struct {
	key     string
	negated bool
}

type guardRulePolarity struct {
	premises []guardPremisePolarity
}

func guardRulePolarities(rules []RuleDef, pinnedHeadKey string) (map[string]bool, map[string]bool, error) {
	byHead, err := guardRulePolaritiesByHead(rules)
	if err != nil {
		return nil, nil, err
	}
	positive, negative := propagateGuardRulePolarities(byHead, pinnedHeadKey)
	return positive, negative, nil
}

func guardRulePolaritiesByHead(rules []RuleDef) (map[string][]guardRulePolarity, error) {
	byHead := make(map[string][]guardRulePolarity, len(rules))
	for _, rule := range rules {
		unit, err := parseSourceUnit(rule.MangleClause)
		if err != nil {
			return nil, err
		}
		if len(unit.Clauses) == 0 {
			return nil, fmt.Errorf("%w: guard %q has no clause", ErrInvalidMangleRule, rule.ID)
		}
		clause := unit.Clauses[0]
		headKey := predicateArityKey(clause.Head.Predicate.Symbol, clause.Head.Predicate.Arity)
		byHead[headKey] = append(byHead[headKey], guardRulePolarity{premises: guardClausePolarityPremises(clause)})
	}
	return byHead, nil
}

func guardClausePolarityPremises(clause ast.Clause) []guardPremisePolarity {
	premises := make([]guardPremisePolarity, 0, len(clause.Premises))
	for _, premise := range clause.Premises {
		switch typed := premise.(type) {
		case ast.Atom:
			if typed.Predicate.Symbol != "" {
				premises = append(premises, guardPremisePolarity{key: predicateArityKey(typed.Predicate.Symbol, typed.Predicate.Arity)})
			}
		case ast.NegAtom:
			if typed.Atom.Predicate.Symbol != "" {
				premises = append(premises, guardPremisePolarity{
					key:     predicateArityKey(typed.Atom.Predicate.Symbol, typed.Atom.Predicate.Arity),
					negated: true,
				})
			}
		}
	}
	return premises
}

func propagateGuardRulePolarities(byHead map[string][]guardRulePolarity, pinnedHeadKey string) (map[string]bool, map[string]bool) {
	positive := make(map[string]bool)
	negative := make(map[string]bool)
	type polarityState struct {
		key      string
		positive bool
	}
	queue := []polarityState{{key: pinnedHeadKey, positive: true}}
	visited := make(map[polarityState]bool)
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.key == "" || visited[current] {
			continue
		}
		visited[current] = true
		if current.positive {
			positive[current.key] = true
		} else {
			negative[current.key] = true
		}
		for _, rule := range byHead[current.key] {
			for _, premise := range rule.premises {
				effective := current.positive
				if premise.negated {
					effective = !effective
				}
				queue = append(queue, polarityState{key: premise.key, positive: effective})
			}
		}
	}
	return positive, negative
}

func externalGuardUpperBound(ctx *processEvalContext, program processGuardProgram, eventID string) (bool, error) {
	safeKeys := make(map[string]bool, len(ctx.safeFacts))
	for _, fact := range ctx.safeFacts {
		safeKeys[CanonicalFactKey(fact.Predicate, fact.Args)] = true
	}
	fixed := make([]BaselineFact, 0, len(ctx.possibleFacts))
	mixed := make([]BaselineFact, 0)
	for _, fact := range ctx.possibleFacts {
		if safeKeys[CanonicalFactKey(fact.Predicate, fact.Args)] {
			continue
		}
		predKey := predicateArityKey(fact.Predicate, len(fact.Args))
		positive := program.positivePredicates[predKey]
		negative := program.negativePredicates[predKey]
		switch {
		case positive && negative:
			mixed = append(mixed, fact)
		case positive:
			fixed = append(fixed, fact)
		}
	}
	const maxMixedWorlds = 6
	if len(mixed) > maxMixedWorlds {
		return true, nil
	}
	for mask := 0; mask < 1<<len(mixed); mask++ {
		baseline := make([]BaselineFact, 0, len(ctx.safeFacts)+len(fixed)+len(mixed))
		baseline = append(baseline, ctx.safeFacts...)
		baseline = append(baseline, fixed...)
		for i, fact := range mixed {
			if mask&(1<<i) != 0 {
				baseline = append(baseline, fact)
			}
		}
		snap, err := EvaluateSpace(program.onto, filterBaselineToOntology(baseline, program.onto), NewSpaceLedger(), EvalOptions{})
		if err != nil {
			return false, err
		}
		fact := QueryFactStatus(snap, program.head, eventID)
		if fact.Status == StatusSupported && len(fact.RefutingRootObsIDs) == 0 && len(fact.SupportingRootObsIDs) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func guardDisputedRoots(ctx *processEvalContext, program processGuardProgram) []string {
	var roots []string
	for _, fact := range orderedSnapshotFacts(ctx.snapshot) {
		predicate, args := confirmedProjection(fact.Predicate, fact.Args)
		predKey := predicateArityKey(predicate, len(args))
		if !program.positivePredicates[predKey] && !program.negativePredicates[predKey] {
			continue
		}
		if factIsAdjudicatedSafe(ctx.snapshot, fact) {
			continue
		}
		contested := fact.Status == StatusContested || len(fact.RefutingRootObsIDs) > 0 ||
			(fact.Status == StatusSupported && ctx.snapshot.SafeFactKeys != nil && !ctx.snapshot.SafeFactKeys[fact.FactKey])
		if !contested {
			continue
		}
		roots = append(roots, factDisputeRoots(ctx.snapshot, fact)...)
	}
	return sortedUniqueStrings(roots)
}

func collectGuardRules(manifest SemanticManifest, pinned RuleDef) []RuleDef {
	rules := []RuleDef{pinned}
	seen := map[string]bool{pinned.ID: true}
	pinnedHead := guardHeadPredicate(pinned)
	active := activeManifestRules(manifest)
	pending := guardPremisePredicates(pinned)
	for len(pending) > 0 {
		next := make(map[string]bool)
		for predicate := range pending {
			if predicate == "" || predicate == pinnedHead || strings.HasPrefix(predicate, "confirmed_") {
				continue
			}
			for _, rule := range active {
				head := guardHeadPredicate(rule)
				if head != predicate || strings.HasPrefix(head, "confirmed_") {
					continue
				}
				key := rule.ID
				if key == "" {
					key = head + "\x00" + rule.MangleClause
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				rules = append(rules, rule)
				for helperPremise := range guardPremisePredicates(rule) {
					next[helperPremise] = true
				}
			}
		}
		pending = next
	}
	return rules
}

func activeManifestRules(manifest SemanticManifest) []RuleDef {
	seen := make(map[string]bool)
	rules := make([]RuleDef, 0, len(manifest.ExecutableDefinitions))
	for _, definition := range manifest.ExecutableDefinitions {
		if definition.Rule == nil {
			continue
		}
		rule := *definition.Rule
		if rule.Lifecycle != "" && rule.Lifecycle != LifecycleActive && rule.Lifecycle != LifecycleDraftLocal {
			continue
		}
		key := rule.ID
		if key == "" {
			key = definition.DefinitionID
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		rules = append(rules, rule)
	}
	return rules
}

func guardHeadPredicate(rule RuleDef) string {
	if head := strings.TrimSpace(rule.HeadPredicate); head != "" {
		return head
	}
	unit, err := parseSourceUnit(rule.MangleClause)
	if err != nil || len(unit.Clauses) == 0 {
		return ""
	}
	return unit.Clauses[0].Head.Predicate.Symbol
}

func guardPremisePredicates(rule RuleDef) map[string]bool {
	unit, err := parseSourceUnit(rule.MangleClause)
	if err != nil || len(unit.Clauses) == 0 {
		return nil
	}
	predicates := make(map[string]bool)
	for _, atom := range guardClausePremiseAtoms(unit.Clauses[0]) {
		if atom.Predicate.Symbol != "" {
			predicates[atom.Predicate.Symbol] = true
		}
	}
	return predicates
}

func guardClausePremiseAtoms(clause ast.Clause) []ast.Atom {
	atoms := make([]ast.Atom, 0, len(clause.Premises))
	for _, premise := range clause.Premises {
		switch typed := premise.(type) {
		case ast.Atom:
			if typed.Predicate.Symbol != "" {
				atoms = append(atoms, typed)
			}
		case ast.NegAtom:
			if typed.Atom.Predicate.Symbol != "" {
				atoms = append(atoms, typed.Atom)
			}
		}
	}
	return atoms
}

func ensureGuardTerm(terms map[string]TermDef, atom ast.Atom) {
	name := atom.Predicate.Symbol
	if name == "" {
		return
	}
	if _, exists := terms[name]; exists {
		return
	}
	arity := len(atom.Args)
	if arity == 0 && atom.Predicate.Arity > 0 {
		arity = atom.Predicate.Arity
	}
	const maxGuardTermPrealloc = 64
	roles := make([]RoleDef, 0, min(arity, maxGuardTermPrealloc))
	for i := range arity {
		roles = append(roles, RoleDef{Name: fmt.Sprintf("arg%d", i), EntityKind: "string"})
	}
	terms[name] = TermDef{
		Name:      name,
		Kind:      TermPredicate,
		Roles:     roles,
		Lifecycle: LifecycleActive,
		Version:   1,
	}
}

type comparisonSpec struct {
	predicate string
	subject   string
	expected  []string
	op        string
	rhs       string
	isOpForm  bool
}

type comparisonEntry struct {
	value []string
	state GuardTruth
	roots []string
}

func evaluateComparisonGuard(snapshot EvalSnapshot, coverage InputCoverage, expression, eventID string) (GuardTruth, []string, error) {
	spec, err := parseComparisonSpec(expression, eventID)
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	truth, roots, err := evaluateComparisonSpec(snapshot, spec)
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	if truth == GuardTruthContested {
		return truth, roots, nil
	}
	if !coverage.Complete {
		return GuardTruthUnknown, nil, nil
	}
	return truth, nil, nil
}

func parseComparisonSpec(expression, eventID string) (comparisonSpec, error) {
	trimmed := strings.TrimSpace(expression)
	if op, idx := findTopLevelComparisonOp(trimmed); idx >= 0 {
		left := strings.TrimSpace(trimmed[:idx])
		right := strings.TrimSpace(trimmed[idx+len(op):])
		if left == "" || right == "" {
			return comparisonSpec{}, fmt.Errorf("%w: comparison guard %q is incomplete", ErrInvalidInput, expression)
		}
		predicate, args, err := parseComparisonCall(left, eventID)
		if err != nil {
			return comparisonSpec{}, err
		}
		if len(args) != 1 || args[0] != eventID {
			return comparisonSpec{}, fmt.Errorf("%w: comparison guard %q interval must compare a unary field of E", ErrInvalidInput, expression)
		}
		rhs, err := parseComparisonLiteral(right, expression)
		if err != nil {
			return comparisonSpec{}, err
		}
		if op == "=" {
			op = "=="
		}
		return comparisonSpec{predicate: predicate, subject: eventID, op: op, rhs: rhs, isOpForm: true}, nil
	}
	predicate, args, err := parseComparisonCall(trimmed, eventID)
	if err != nil {
		return comparisonSpec{}, err
	}
	if len(args) == 0 || args[0] != eventID {
		return comparisonSpec{}, fmt.Errorf("%w: comparison guard %q must start with E", ErrInvalidInput, expression)
	}
	return comparisonSpec{predicate: predicate, subject: eventID, expected: args[1:]}, nil
}

func parseComparisonLiteral(raw, expression string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("%w: comparison guard %q has an empty right-hand side", ErrInvalidInput, expression)
	}
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		unquoted, err := strconv.Unquote(value)
		if err != nil {
			return "", fmt.Errorf("%w: comparison guard %q has an invalid literal: %w", ErrInvalidInput, expression, err)
		}
		return unquoted, nil
	}
	return value, nil
}

func findTopLevelComparisonOp(expression string) (string, int) {
	depth := 0
	inQuote := false
	escaped := false
	for i := 0; i < len(expression); i++ {
		c := expression[i]
		if inQuote {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inQuote = false
			}
			continue
		}
		switch c {
		case '"':
			inQuote = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth != 0 {
				continue
			}
			if i+1 < len(expression) {
				two := expression[i : i+2]
				switch two {
				case ">=", "<=", "==", "!=":
					return two, i
				}
			}
			switch c {
			case '>', '<':
				return string(c), i
			case '=':
				return "=", i
			}
		}
	}
	return "", -1
}

func evaluateComparisonSpec(snapshot EvalSnapshot, spec comparisonSpec) (GuardTruth, []string, error) {
	var entries []comparisonEntry
	unaryExists := false
	for _, fact := range orderedSnapshotFacts(snapshot) {
		if fact.Predicate != spec.predicate || len(fact.Args) < 1 || fact.Args[0] != spec.subject {
			continue
		}
		state, roots, ok := adjudicatedFactState(snapshot, fact)
		if !ok {
			continue
		}
		value := slices.Clone(fact.Args[1:])
		if len(value) == 0 {
			unaryExists = true
		}
		entries = append(entries, comparisonEntry{value: value, state: state, roots: roots})
	}
	if !spec.isOpForm && len(spec.expected) == 0 && !unaryExists {
		spec.expected = []string{"true"}
	}
	if spec.isOpForm {
		return evaluateIntervalEntries(entries, spec.op, spec.rhs)
	}
	return evaluateCallEntries(entries, spec.expected)
}

func evaluateCallEntries(entries []comparisonEntry, expected []string) (GuardTruth, []string, error) {
	var contestedRoots, supportedRoots []string
	hasContested := false
	hasMatch, hasNonMatch, refutedMatch := false, false, false
	for _, entry := range entries {
		switch entry.state {
		case GuardTruthContested:
			hasContested = true
			contestedRoots = append(contestedRoots, entry.roots...)
		case GuardTruthTrue:
			supportedRoots = append(supportedRoots, entry.roots...)
			if slices.Equal(entry.value, expected) {
				hasMatch = true
			} else {
				hasNonMatch = true
			}
		case GuardTruthFalse:
			if slices.Equal(entry.value, expected) {
				refutedMatch = true
			}
		}
	}
	if hasContested {
		return GuardTruthContested, sortedUniqueStrings(contestedRoots), nil
	}
	if hasMatch && hasNonMatch {
		return GuardTruthContested, sortedUniqueStrings(supportedRoots), nil
	}
	if hasMatch {
		return GuardTruthTrue, nil, nil
	}
	if hasNonMatch || refutedMatch {
		return GuardTruthFalse, nil, nil
	}
	return GuardTruthUnknown, nil, nil
}

func evaluateIntervalEntries(entries []comparisonEntry, op, rhs string) (GuardTruth, []string, error) {
	var contestedRoots, supportedRoots []string
	hasContested := false
	hasMatch, hasNonMatch := false, false
	for _, entry := range entries {
		if len(entry.value) != 1 {
			continue
		}
		switch entry.state {
		case GuardTruthContested:
			hasContested = true
			contestedRoots = append(contestedRoots, entry.roots...)
		case GuardTruthTrue:
			supportedRoots = append(supportedRoots, entry.roots...)
			match, err := comparisonMatches(op, entry.value[0], rhs)
			if err != nil {
				return GuardTruthUnknown, nil, err
			}
			if match {
				hasMatch = true
			} else {
				hasNonMatch = true
			}
		}
	}
	if hasContested {
		return GuardTruthContested, sortedUniqueStrings(contestedRoots), nil
	}
	if hasMatch && hasNonMatch {
		return GuardTruthContested, sortedUniqueStrings(supportedRoots), nil
	}
	if hasMatch {
		return GuardTruthTrue, nil, nil
	}
	if hasNonMatch {
		return GuardTruthFalse, nil, nil
	}
	return GuardTruthUnknown, nil, nil
}

func comparisonMatches(op, value, rhs string) (bool, error) {
	value = strings.TrimSpace(value)
	rhs = strings.TrimSpace(rhs)
	switch op {
	case ">=", "<=", ">", "<":
		left, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return false, fmt.Errorf("%w: interval comparison requires numeric value %q", ErrInvalidInput, value)
		}
		right, err := strconv.ParseFloat(rhs, 64)
		if err != nil {
			return false, fmt.Errorf("%w: interval comparison requires numeric bound %q", ErrInvalidInput, rhs)
		}
		switch op {
		case ">=":
			return left >= right, nil
		case "<=":
			return left <= right, nil
		case ">":
			return left > right, nil
		default:
			return left < right, nil
		}
	case "==", "=":
		if left, err := strconv.ParseFloat(value, 64); err == nil {
			if right, err := strconv.ParseFloat(rhs, 64); err == nil {
				return left == right, nil
			}
		}
		return value == rhs, nil
	case "!=":
		equal, err := comparisonMatches("==", value, rhs)
		return !equal, err
	default:
		return false, fmt.Errorf("%w: unsupported comparison operator %q", ErrInvalidInput, op)
	}
}

func adjudicatedFactState(snapshot EvalSnapshot, fact GroundedFact) (GuardTruth, []string, bool) {
	if factIsAdjudicatedSafe(snapshot, fact) {
		return GuardTruthTrue, slices.Clone(fact.SupportingRootObsIDs), true
	}
	switch fact.Status {
	case StatusContested:
		return GuardTruthContested, factDisputeRoots(snapshot, fact), true
	case StatusSupported:
		if len(fact.RefutingRootObsIDs) > 0 || (snapshot.SafeFactKeys != nil && !snapshot.SafeFactKeys[fact.FactKey]) {
			return GuardTruthContested, factDisputeRoots(snapshot, fact), true
		}
		return GuardTruthUnknown, nil, false
	case StatusRefuted:
		return GuardTruthFalse, slices.Clone(fact.RefutingRootObsIDs), true
	}
	return GuardTruthUnknown, nil, false
}

func parseComparisonCall(expression, eventID string) (string, []string, error) {
	trimmed := strings.TrimSpace(expression)
	open := strings.IndexByte(trimmed, '(')
	if open <= 0 || !strings.HasSuffix(trimmed, ")") {
		return "", nil, fmt.Errorf("%w: comparison guard %q must be a predicate call", ErrInvalidInput, expression)
	}
	predicate := strings.TrimSpace(trimmed[:open])
	if predicate == "" {
		return "", nil, fmt.Errorf("%w: comparison guard %q is missing a predicate", ErrInvalidInput, expression)
	}
	inner := trimmed[open+1 : len(trimmed)-1]
	rawArgs, err := splitComparisonArgs(inner)
	if err != nil {
		return "", nil, err
	}
	args := make([]string, len(rawArgs))
	for i, raw := range rawArgs {
		arg := strings.TrimSpace(raw)
		switch {
		case arg == "":
			return "", nil, fmt.Errorf("%w: comparison guard %q contains an empty argument", ErrInvalidInput, expression)
		case arg == "E":
			args[i] = eventID
		case len(arg) >= 2 && arg[0] == '"' && arg[len(arg)-1] == '"':
			unquoted, err := strconv.Unquote(arg)
			if err != nil {
				return "", nil, fmt.Errorf("%w: comparison guard %q has an invalid literal: %w", ErrInvalidInput, expression, err)
			}
			args[i] = unquoted
		default:
			args[i] = arg
		}
	}
	return predicate, args, nil
}

func splitComparisonArgs(inner string) ([]string, error) {
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return nil, nil
	}
	var parts []string
	var current strings.Builder
	inQuote := false
	escaped := false
	for _, r := range inner {
		switch {
		case escaped:
			current.WriteRune(r)
			escaped = false
		case r == '\\' && inQuote:
			current.WriteRune(r)
			escaped = true
		case r == '"':
			inQuote = !inQuote
			current.WriteRune(r)
		case r == ',' && !inQuote:
			parts = append(parts, current.String())
			current.Reset()
		default:
			current.WriteRune(r)
		}
	}
	if inQuote {
		return nil, fmt.Errorf("%w: comparison guard has an unterminated string literal", ErrInvalidInput)
	}
	parts = append(parts, current.String())
	return parts, nil
}

func parseMatchRoles(matchClause string) ([]string, error) {
	trimmed := strings.TrimSpace(matchClause)
	if trimmed == "" {
		return nil, nil
	}
	const prefix = "#match:"
	if !strings.HasPrefix(trimmed, prefix) {
		return nil, fmt.Errorf("%w: match clause %q must start with %q", ErrInvalidInput, matchClause, prefix)
	}
	body := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
	if body == "" {
		return nil, fmt.Errorf("%w: match clause %q requires at least one role", ErrInvalidInput, matchClause)
	}
	parts := strings.Split(body, ",")
	roles := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		role := strings.TrimSpace(part)
		if role == "" {
			return nil, fmt.Errorf("%w: match clause %q contains an empty role", ErrInvalidInput, matchClause)
		}
		if seen[role] {
			return nil, fmt.Errorf("%w: match clause %q repeats role %q", ErrInvalidInput, matchClause, role)
		}
		seen[role] = true
		roles = append(roles, role)
	}
	return roles, nil
}

func buildRoleIndex(snapshot EvalSnapshot) roleIndex {
	index := roleIndex{
		safe:           make(map[string]map[string]map[string]bool),
		contested:      make(map[string]map[string]map[string]bool),
		contestedRoots: make(map[string]map[string][]string),
	}
	for _, fact := range orderedSnapshotFacts(snapshot) {
		if fact.Predicate != RolePredicate || len(fact.Args) != RoleArity {
			continue
		}
		subject, role, object := fact.Args[0], fact.Args[1], fact.Args[2]
		if subject == "" || role == "" || object == "" {
			continue
		}
		if factIsAdjudicatedSafe(snapshot, fact) {
			addRoleObject(index.safe, subject, role, object)
			continue
		}
		contested := fact.Status == StatusContested || len(fact.RefutingRootObsIDs) > 0 ||
			(fact.Status == StatusSupported && snapshot.SafeFactKeys != nil && !snapshot.SafeFactKeys[fact.FactKey])
		if !contested {
			continue
		}
		addRoleObject(index.contested, subject, role, object)
		if index.contestedRoots[subject] == nil {
			index.contestedRoots[subject] = make(map[string][]string)
		}
		index.contestedRoots[subject][role] = append(index.contestedRoots[subject][role], factDisputeRoots(snapshot, fact)...)
	}
	return index
}

func addRoleObject(target map[string]map[string]map[string]bool, subject, role, object string) {
	byRole := target[subject]
	if byRole == nil {
		byRole = make(map[string]map[string]bool)
		target[subject] = byRole
	}
	objects := byRole[role]
	if objects == nil {
		objects = make(map[string]bool)
		byRole[role] = objects
	}
	objects[object] = true
}

func (index roleIndex) classify(eventID, instanceID string, roles []string) (roleMatchClass, []string) {
	if len(roles) == 0 {
		return roleMatchMatched, nil
	}
	contested := false
	inconclusive := false
	var roots []string
	for _, role := range roles {
		eventSafe := index.safe[eventID][role]
		instanceSafe := index.safe[instanceID][role]
		if len(eventSafe) > 0 && len(instanceSafe) > 0 && !sameStringSet(eventSafe, instanceSafe) {
			return roleMatchMismatch, nil
		}
		eventContested := index.contested[eventID][role]
		instanceContested := index.contested[instanceID][role]
		if len(eventContested) > 0 || len(instanceContested) > 0 {
			contested = true
			roots = append(roots, index.contestedRoots[eventID][role]...)
			roots = append(roots, index.contestedRoots[instanceID][role]...)
			continue
		}
		if len(eventSafe) == 0 || len(instanceSafe) == 0 {
			inconclusive = true
		}
	}
	if contested {
		return roleMatchContested, sortedUniqueStrings(roots)
	}
	if inconclusive {
		return roleMatchInconclusive, nil
	}
	return roleMatchMatched, nil
}

func sameStringSet(left, right map[string]bool) bool {
	if len(left) != len(right) {
		return false
	}
	for key := range left {
		if !right[key] {
			return false
		}
	}
	return true
}

func (ctx processEvalContext) ownershipCandidates(eventID string, instanceOrder []string, instanceSet map[string]bool) ([]string, bool) {
	if strings.TrimSpace(eventID) == "" {
		return nil, false
	}
	memberships := ctx.partOf.Memberships(eventID)
	hasExplicit := false
	for _, membership := range memberships {
		if len(membership.DirectParents) > 0 || len(membership.Ancestors) > 0 {
			hasExplicit = true
			break
		}
	}
	if !hasExplicit {
		return nil, false
	}
	owners := make(map[string]bool)
	for _, membership := range memberships {
		if ctx.perspectiveID != "" && membership.PerspectiveID != ctx.perspectiveID {
			continue
		}
		for _, parent := range membership.DirectParents {
			if parent != "" {
				owners[parent] = true
			}
		}
		for _, ancestor := range membership.Ancestors {
			if ancestor != "" {
				owners[ancestor] = true
			}
		}
	}
	loaded := make([]string, 0, len(owners))
	for _, instanceID := range instanceOrder {
		if owners[instanceID] && instanceSet[instanceID] {
			loaded = append(loaded, instanceID)
		}
	}
	return loaded, true
}

func (ctx processEvalContext) staticExclusionDischarges(eventID, dimension, winnerID, competitorID string) bool {
	if winnerID == "" || competitorID == "" || winnerID == competitorID {
		return false
	}
	for _, proof := range ctx.exclusions {
		if proof.ProcessDefID != ctx.manifest.ProcessDefID || proof.ProcessDefVersion != ctx.manifest.Version {
			continue
		}
		if proof.Dimension != dimension || proof.EventID != eventID {
			continue
		}
		if proof.BranchA == "" || proof.BranchB == "" || proof.BranchA == proof.BranchB {
			continue
		}
		if (proof.BranchA == winnerID && proof.BranchB == competitorID) ||
			(proof.BranchA == competitorID && proof.BranchB == winnerID) {
			return true
		}
	}
	return false
}

func addDisputed(ctx *processEvalContext, roots []string) {
	for _, root := range roots {
		if root != "" {
			ctx.disputedRoots[root] = true
		}
	}
}

func allFactRoots(fact GroundedFact) []string {
	roots := make([]string, 0, len(fact.SupportingRootObsIDs)+len(fact.RefutingRootObsIDs))
	roots = append(roots, fact.SupportingRootObsIDs...)
	roots = append(roots, fact.RefutingRootObsIDs...)
	return roots
}

func factDisputeRoots(snapshot EvalSnapshot, fact GroundedFact) []string {
	roots := make([]string, 0, len(fact.SupportingRootObsIDs)+len(fact.RefutingRootObsIDs)+len(snapshot.UnsafeRootsByFactKey[fact.FactKey]))
	roots = append(roots, fact.SupportingRootObsIDs...)
	roots = append(roots, fact.RefutingRootObsIDs...)
	roots = append(roots, snapshot.UnsafeRootsByFactKey[fact.FactKey]...)
	return sortedUniqueStrings(roots)
}

func possibleAdjudicatedFacts(snapshot EvalSnapshot) []BaselineFact {
	facts := make([]BaselineFact, 0, len(snapshot.OrderedFacts))
	seen := make(map[string]int)
	for _, fact := range snapshot.OrderedFacts {
		if len(fact.SupportingRootObsIDs) == 0 {
			continue
		}
		projected := projectConfirmedFact(fact)
		roots := append(slices.Clone(fact.SupportingRootObsIDs), snapshot.UnsafeRootsByFactKey[fact.FactKey]...)
		projected.RootObsIDs = sortedUniqueStrings(roots)
		key := CanonicalFactKey(projected.Predicate, projected.Args)
		if idx, ok := seen[key]; ok {
			existing := &facts[idx]
			existing.RootObsIDs = sortedUniqueStrings(append(existing.RootObsIDs, projected.RootObsIDs...))
			continue
		}
		seen[key] = len(facts)
		facts = append(facts, projected)
	}
	slices.SortFunc(facts, func(a, b BaselineFact) int {
		if c := strings.Compare(a.Predicate, b.Predicate); c != 0 {
			return c
		}
		return strings.Compare(CanonicalFactKey(a.Predicate, a.Args), CanonicalFactKey(b.Predicate, b.Args))
	})
	return facts
}

func snapshotDisputedRoots(snapshot EvalSnapshot) map[string]bool {
	roots := make(map[string]bool)
	for _, fact := range snapshot.OrderedFacts {
		if fact.Status == StatusContested || len(fact.RefutingRootObsIDs) > 0 {
			for _, root := range allFactRoots(fact) {
				roots[root] = true
			}
		}
		for _, root := range snapshot.UnsafeRootsByFactKey[fact.FactKey] {
			roots[root] = true
		}
	}
	return roots
}

func contestedRootsForNegatedPredicates(snapshot EvalSnapshot, negated map[string]bool) []string {
	if len(negated) == 0 {
		return nil
	}
	var roots []string
	for _, fact := range snapshot.OrderedFacts {
		predicate, args := confirmedProjection(fact.Predicate, fact.Args)
		if !negated[predicateArityKey(predicate, len(args))] {
			continue
		}
		contested := fact.Status == StatusContested || len(fact.RefutingRootObsIDs) > 0 ||
			(fact.Status == StatusSupported && snapshot.SafeFactKeys != nil && !snapshot.SafeFactKeys[fact.FactKey])
		if !contested {
			continue
		}
		roots = append(roots, factDisputeRoots(snapshot, fact)...)
	}
	return sortedUniqueStrings(roots)
}

func filterBaselineToOntology(facts []BaselineFact, onto EffectiveOntology) []BaselineFact {
	filtered := make([]BaselineFact, 0, len(facts))
	for _, fact := range facts {
		term, ok := onto.Terms[fact.Predicate]
		if !ok || len(term.Roles) != len(fact.Args) {
			continue
		}
		filtered = append(filtered, fact)
	}
	return filtered
}

func orderedSnapshotFacts(snapshot EvalSnapshot) []GroundedFact {
	if len(snapshot.OrderedFacts) > 0 {
		return snapshot.OrderedFacts
	}
	if len(snapshot.Facts) == 0 {
		return nil
	}
	keys := make([]string, 0, len(snapshot.Facts))
	for key := range snapshot.Facts {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	facts := make([]GroundedFact, 0, len(keys))
	for _, key := range keys {
		facts = append(facts, snapshot.Facts[key])
	}
	return facts
}

func predicateArityKey(predicate string, arity int) string {
	return predicate + "/" + strconv.Itoa(arity)
}

func intersectRoots(roots []string, set map[string]bool) []string {
	if len(roots) == 0 || len(set) == 0 {
		return nil
	}
	intersection := make([]string, 0, len(roots))
	for _, root := range roots {
		if set[root] {
			intersection = append(intersection, root)
		}
	}
	return sortedUniqueStrings(intersection)
}

func sortedUniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	slices.Sort(result)
	return result
}
