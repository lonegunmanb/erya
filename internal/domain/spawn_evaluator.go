package domain

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// SpawnOutcome classifies the deterministic result of evaluating an event
// against a declarative [[spawn:...]] rule.
type SpawnOutcome string

const (
	// SpawnOutcomeSpawn indicates all five-state, scope, deduplication, role,
	// and guard gates passed and a new process instance may be reserved.
	SpawnOutcomeSpawn SpawnOutcome = "SPAWN"
	// SpawnOutcomeReuseActive indicates exactly one active instance matched the
	// business key in the owner space and passed transition re-verification.
	SpawnOutcomeReuseActive SpawnOutcome = "REUSE_ACTIVE"
	// SpawnOutcomeAmbiguousActiveInstances indicates multiple active instances
	// matched the business key and require explicit human disambiguation.
	SpawnOutcomeAmbiguousActiveInstances SpawnOutcome = "AMBIGUOUS_ACTIVE_INSTANCES"
	// SpawnOutcomeDeferredIncompleteScope indicates the active-instance lookup
	// or epistemic evaluation scope was truncated, redacted, key-mismatched, or
	// missing required transition verification context.
	SpawnOutcomeDeferredIncompleteScope SpawnOutcome = "DEFERRED_INCOMPLETE_SCOPE"
	// SpawnOutcomeBlockedEpistemic indicates the triggering event or a required
	// role fact is not safely SUPPORTED (REFUTED, CONTESTED, WITHDRAWN, UNKNOWN).
	SpawnOutcomeBlockedEpistemic SpawnOutcome = "BLOCKED_EPISTEMIC"
	// SpawnOutcomeBlockedRoleDisambiguation indicates a required or #key role is
	// missing or has undisambiguated multi-value bindings on the event.
	SpawnOutcomeBlockedRoleDisambiguation SpawnOutcome = "BLOCKED_ROLE_DISAMBIGUATION"
	// SpawnOutcomeBlockedGuard indicates the spawn creation guard did not
	// evaluate to TRUE.
	SpawnOutcomeBlockedGuard SpawnOutcome = "BLOCKED_GUARD"
	// SpawnOutcomeNoMatch indicates the event kind does not match the rule.
	SpawnOutcomeNoMatch SpawnOutcome = "NO_MATCH"
)

// ErrInvalidSpawnEvalInput reports a structurally invalid spawn evaluation request.
var ErrInvalidSpawnEvalInput = errors.New("domain: invalid spawn evaluation input")

// ActiveProcessCandidate describes an existing active process instance found
// during business-key deduplication in the owner space.
type ActiveProcessCandidate struct {
	InstanceID    string            `json:"instance_id"`
	ProcessDefID  string            `json:"process_def_id,omitempty"`
	OwnerSpace    string            `json:"owner_space,omitempty"`
	NormalizedKey string            `json:"normalized_key,omitempty"`
	States        map[string]string `json:"states,omitempty"`
}

// ActiveInstanceLookup carries the result and completeness proof of looking up
// active process instances matching a business key in the owner space.
type ActiveInstanceLookup struct {
	Complete            bool                     `json:"complete"`
	Truncated           bool                     `json:"truncated,omitempty"`
	Redacted            bool                     `json:"redacted,omitempty"`
	Reason              string                   `json:"reason,omitempty"`
	QueriedOwnerSpace   string                   `json:"queried_owner_space,omitempty"`
	QueriedProcessDefID string                   `json:"queried_process_def_id,omitempty"`
	QueriedBusinessKey  string                   `json:"queried_business_key,omitempty"`
	QueriedSpawnKey     string                   `json:"queried_spawn_key,omitempty"`
	Matches             []ActiveProcessCandidate `json:"matches,omitempty"`
}

// IsComplete reports whether the lookup covered the full owner-space scope
// without budget truncation or permission redaction.
func (l ActiveInstanceLookup) IsComplete() bool {
	return l.Complete && !l.Truncated && !l.Redacted
}

// IncompleteReason returns a deterministic diagnostic reason when the lookup
// is not complete.
func (l ActiveInstanceLookup) IncompleteReason() string {
	if reason := strings.TrimSpace(l.Reason); reason != "" {
		return reason
	}
	switch {
	case l.Truncated && l.Redacted:
		return "LOOKUP_TRUNCATED_AND_REDACTED"
	case l.Truncated:
		return "LOOKUP_TRUNCATED"
	case l.Redacted:
		return "LOOKUP_REDACTED"
	default:
		return "LOOKUP_INCOMPLETE"
	}
}

// SpawnRoleBinding captures a single adjudicated SUPPORTED role binding copied
// from the triggering event onto the spawned process instance.
type SpawnRoleBinding struct {
	RoleName             string   `json:"role_name"`
	TargetID             string   `json:"target_id"`
	SupportingRootObsIDs []string `json:"supporting_root_obs_ids,omitempty"`
	SourceEventID        string   `json:"source_event_id"`
}

// SpawnDecision is the deterministic, side-effect-free output emitted when a
// triggering event passes every spawn gate and may reserve a new instance.
type SpawnDecision struct {
	RuleID                string                `json:"rule_id"`
	ProcessDefID          string                `json:"process_def_id"`
	ProcessDefVersion     uint64                `json:"process_def_version"`
	ManifestDigest        string                `json:"manifest_digest"`
	Origin                ProcessInstanceOrigin `json:"origin"`
	TriggerEventID        string                `json:"trigger_event_id"`
	TriggerEventKind      string                `json:"trigger_event_kind"`
	NormalizedBusinessKey string                `json:"normalized_business_key"`
	NormalizedSpawnKey    string                `json:"normalized_spawn_key"`
	InitStateID           string                `json:"init_state_id"`
	RoleBindings          []SpawnRoleBinding    `json:"role_bindings,omitempty"`
	SupportingRootObsIDs  []string              `json:"supporting_root_obs_ids,omitempty"`
}

// SpawnEvalInput supplies all pure domain inputs required to evaluate whether a
// delivered event may spawn a new process instance.
type SpawnEvalInput struct {
	Rule                   SpawnRuleSpec
	Manifest               SemanticManifest
	Event                  ProcessEvent
	EventFactPredicate     string
	EventFactArgs          []string
	Facts                  EvalSnapshot
	Coverage               InputCoverage
	Lookup                 ActiveInstanceLookup
	DefaultInitStateID     string
	AllowCrossSpaceTrigger bool
	// Transition context required to verify a uniquely matched active instance
	// during Step 2 reuse.
	PartOf           PartOfView
	Transitions      []ProcessTransitionSpec
	PerspectiveID    string
	StaticExclusions []StaticExclusionProof
}

// SpawnEvalResult is the deterministic outcome of EvaluateSpawn.
type SpawnEvalResult struct {
	Outcome               SpawnOutcome               `json:"outcome"`
	EventStatus           EpistemicStatus            `json:"event_status,omitempty"`
	RoleStatuses          map[string]EpistemicStatus `json:"role_statuses,omitempty"`
	GuardTruth            GuardTruth                 `json:"guard_truth,omitempty"`
	NormalizedBusinessKey string                     `json:"normalized_business_key,omitempty"`
	NormalizedSpawnKey    string                     `json:"normalized_spawn_key,omitempty"`
	Decision              *SpawnDecision             `json:"decision,omitempty"`
	ReusedInstanceID      string                     `json:"reused_instance_id,omitempty"`
	ReuseEval             *ProcessEvalResult         `json:"reuse_eval,omitempty"`
	CandidateInstanceIDs  []string                   `json:"candidate_instance_ids,omitempty"`
	MissingRoles          []string                   `json:"missing_roles,omitempty"`
	AmbiguousRoles        []string                   `json:"ambiguous_roles,omitempty"`
	DisputedRootObsIDs    []string                   `json:"disputed_root_obs_ids,omitempty"`
	DeferredReason        string                     `json:"deferred_reason,omitempty"`
}

// PostSpawnTransitionInput supplies the inputs for Step 4: evaluating the first
// transition strictly AFTER instance creation and activation without fabricating
// any missing prerequisite evidence.
type PostSpawnTransitionInput struct {
	Decision          SpawnDecision
	SpawnedInstanceID string
	Dimension         string
	Manifest          SemanticManifest
	Facts             EvalSnapshot
	PartOf            PartOfView
	Coverage          InputCoverage
	Transitions       []ProcessTransitionSpec
	PerspectiveID     string
	StaticExclusions  []StaticExclusionProof
}

// PostSpawnTransitionResult captures the outcome of Step 4 first-transition
// evaluation on the newly activated process instance.
type PostSpawnTransitionResult struct {
	InstanceID     string            `json:"instance_id"`
	Dimension      string            `json:"dimension"`
	InitialStateID string            `json:"initial_state_id"`
	FinalStateID   string            `json:"final_state_id"`
	Advanced       bool              `json:"advanced"`
	ProcessResult  ProcessEvalResult `json:"process_result"`
}

// ComputeNormalizedBusinessKey deterministically encodes the #key role bindings
// using sorted role names and strconv.Quote escaping so delimiter characters or
// #key declaration order cannot cause collisions or drift.
func ComputeNormalizedBusinessKey(keyRoles []string, bindings map[string]string) (string, error) {
	if len(keyRoles) == 0 {
		return "", fmt.Errorf("%w: #key roles cannot be empty", ErrSpawnMissingKey)
	}
	sortedRoles := make([]string, 0, len(keyRoles))
	seen := make(map[string]bool, len(keyRoles))
	for _, role := range keyRoles {
		trimmed := strings.TrimSpace(role)
		if trimmed == "" || trimmed != role || strings.ContainsAny(role, ", \t\r\n") {
			return "", fmt.Errorf("%w: invalid #key role %q", ErrSpawnEmptyKeySegment, role)
		}
		if seen[role] {
			continue
		}
		seen[role] = true
		sortedRoles = append(sortedRoles, role)
	}
	slices.Sort(sortedRoles)
	parts := make([]string, 0, len(sortedRoles))
	for _, role := range sortedRoles {
		val, ok := bindings[role]
		if !ok || strings.TrimSpace(val) == "" {
			return "", fmt.Errorf("%w: missing value for #key role %q", ErrInvalidSpawnEvalInput, role)
		}
		parts = append(parts, strconv.Quote(role)+"="+strconv.Quote(val))
	}
	return strings.Join(parts, "&"), nil
}

// ComputeNormalizedSpawnKey deterministically combines the normalized owner
// space, process definition ID, and normalized business key.
func ComputeNormalizedSpawnKey(ownerSpace, processDefID string, keyRoles []string, bindings map[string]string) (string, error) {
	normSpace, err := NormalizeSpacePath(ownerSpace)
	if err != nil {
		return "", fmt.Errorf("owner_space: %w", err)
	}
	if strings.TrimSpace(processDefID) == "" {
		return "", fmt.Errorf("%w: process_def_id is required", ErrInvalidSpawnEvalInput)
	}
	bizKey, err := ComputeNormalizedBusinessKey(keyRoles, bindings)
	if err != nil {
		return "", err
	}
	return "spawn:" + strconv.Quote(normSpace) + "|" + strconv.Quote(processDefID) + "|" + bizKey, nil
}

// EvaluateSpawn enforces the strict 5-state eligibility gate, complete-scope
// check, active-instance deduplication/disambiguation, and spawn guard check.
// It never performs side effects and never fabricates missing evidence.
func EvaluateSpawn(input SpawnEvalInput) (SpawnEvalResult, error) {
	origin, initState, err := validateSpawnEvalInput(input)
	if err != nil {
		return SpawnEvalResult{}, err
	}
	if input.Event.Kind != input.Rule.EventTypeID {
		return SpawnEvalResult{Outcome: SpawnOutcomeNoMatch}, nil
	}
	coverage := input.Coverage.Effective()
	if !coverage.Complete {
		return SpawnEvalResult{
			Outcome:        SpawnOutcomeDeferredIncompleteScope,
			DeferredReason: coverage.Reason,
		}, nil
	}

	// Step 1: Five-state adjudication of triggering event and #key roles for lookup.
	eventStatus, eventRoots, eventDisputed := adjudicateTriggerEvent(input)
	if eventStatus != StatusSupported {
		return SpawnEvalResult{
			Outcome:            SpawnOutcomeBlockedEpistemic,
			EventStatus:        eventStatus,
			DisputedRootObsIDs: eventDisputed,
		}, nil
	}
	keyEval := adjudicateSpawnRoles(input, true)
	if keyEval.blockedOutcome != "" {
		return SpawnEvalResult{
			Outcome:            keyEval.blockedOutcome,
			EventStatus:        eventStatus,
			RoleStatuses:       keyEval.statuses,
			MissingRoles:       keyEval.missingRoles,
			AmbiguousRoles:     keyEval.ambiguousRoles,
			DisputedRootObsIDs: keyEval.disputedRoots,
		}, nil
	}
	bizKey, err := ComputeNormalizedBusinessKey(input.Rule.KeyRoles, keyEval.keyValues)
	if err != nil {
		return SpawnEvalResult{}, err
	}
	spawnKey, err := ComputeNormalizedSpawnKey(origin.InstanceOwnerSpace, input.Manifest.ProcessDefID, input.Rule.KeyRoles, keyEval.keyValues)
	if err != nil {
		return SpawnEvalResult{}, err
	}

	// Step 2: Active-instance lookup and disambiguation in owner space.
	step2Res, proceed, err := evaluateActiveLookupStep(input, origin, eventStatus, keyEval, bizKey, spawnKey)
	if err != nil || !proceed {
		return step2Res, err
	}

	// Step 3: Creation-only role disambiguation, creation guard, and SpawnDecision.
	return finalizeSpawnDecisionStep(input, origin, initState, coverage, eventStatus, eventRoots, bizKey, spawnKey)
}

func finalizeSpawnDecisionStep(
	input SpawnEvalInput,
	origin ProcessInstanceOrigin,
	initState string,
	coverage InputCoverage,
	eventStatus EpistemicStatus,
	eventRoots []string,
	bizKey, spawnKey string,
) (SpawnEvalResult, error) {
	roleEval := adjudicateSpawnRoles(input, false)
	if roleEval.blockedOutcome != "" {
		return SpawnEvalResult{
			Outcome:            roleEval.blockedOutcome,
			EventStatus:        eventStatus,
			RoleStatuses:       roleEval.statuses,
			MissingRoles:       roleEval.missingRoles,
			AmbiguousRoles:     roleEval.ambiguousRoles,
			DisputedRootObsIDs: roleEval.disputedRoots,
		}, nil
	}
	guardTruth, guardDisputed, err := evaluateSpawnCreationGuard(input, coverage)
	if err != nil {
		return SpawnEvalResult{}, err
	}
	if guardTruth != GuardTruthTrue {
		return SpawnEvalResult{
			Outcome:               SpawnOutcomeBlockedGuard,
			EventStatus:           eventStatus,
			RoleStatuses:          roleEval.statuses,
			GuardTruth:            guardTruth,
			NormalizedBusinessKey: bizKey,
			NormalizedSpawnKey:    spawnKey,
			DisputedRootObsIDs:    guardDisputed,
		}, nil
	}

	allRoots := sortedUniqueStrings(append(slices.Clone(eventRoots), roleEval.supportingRoots...))
	decision := &SpawnDecision{
		RuleID:                input.Rule.RuleID,
		ProcessDefID:          input.Manifest.ProcessDefID,
		ProcessDefVersion:     input.Manifest.Version,
		ManifestDigest:        input.Manifest.SemanticDigest,
		Origin:                origin,
		TriggerEventID:        input.Event.ID,
		TriggerEventKind:      input.Event.Kind,
		NormalizedBusinessKey: bizKey,
		NormalizedSpawnKey:    spawnKey,
		InitStateID:           initState,
		RoleBindings:          roleEval.bindings,
		SupportingRootObsIDs:  allRoots,
	}
	return SpawnEvalResult{
		Outcome:               SpawnOutcomeSpawn,
		EventStatus:           eventStatus,
		RoleStatuses:          roleEval.statuses,
		GuardTruth:            guardTruth,
		NormalizedBusinessKey: bizKey,
		NormalizedSpawnKey:    spawnKey,
		Decision:              decision,
	}, nil
}

// EvaluatePostSpawnFirstTransition executes Step 4 separately after a spawned
// instance has been created and activated. It enforces exact frozen manifest
// identity, frozen transition semantics, and complete post-activation coverage,
// projecting only the newly activated instance's role bindings and triggering
// event part_of ownership without fabricating missing prerequisite evidence.
func EvaluatePostSpawnFirstTransition(input PostSpawnTransitionInput) (PostSpawnTransitionResult, error) {
	if err := validatePostSpawnInput(input); err != nil {
		return PostSpawnTransitionResult{}, err
	}
	if err := validateTransitionsAgainstManifest(input.Manifest, input.Transitions); err != nil {
		return PostSpawnTransitionResult{}, err
	}
	dimension := strings.TrimSpace(input.Dimension)
	if dimension == "" {
		inferred, err := inferFirstTransitionDimension(input.Transitions, input.Decision.InitStateID, input.Decision.TriggerEventKind)
		if err != nil {
			return PostSpawnTransitionResult{}, err
		}
		dimension = inferred
	}
	if !input.Coverage.Effective().Complete {
		return PostSpawnTransitionResult{
			InstanceID:     input.SpawnedInstanceID,
			Dimension:      dimension,
			InitialStateID: input.Decision.InitStateID,
			FinalStateID:   input.Decision.InitStateID,
			Advanced:       false,
		}, nil
	}

	snapshotWithRoles := cloneSnapshotWithSpawnedRoles(input.Facts, input.SpawnedInstanceID, input.Decision.RoleBindings)
	partOf, err := mergeSpawnedPartOf(input.PartOf, input.Decision.TriggerEventID, input.SpawnedInstanceID, input.PerspectiveID)
	if err != nil {
		return PostSpawnTransitionResult{}, err
	}
	evalResult, err := EvaluateProcess(ProcessEvalInput{
		Manifest: input.Manifest,
		Facts:    snapshotWithRoles,
		PartOf:   partOf,
		Coverage: input.Coverage,
		Instances: []ProcessInstance{{
			ID:     input.SpawnedInstanceID,
			States: map[string]string{dimension: input.Decision.InitStateID},
		}},
		Events: []ProcessEvent{{
			ID:   input.Decision.TriggerEventID,
			Kind: input.Decision.TriggerEventKind,
		}},
		Transitions:      input.Transitions,
		PerspectiveID:    input.PerspectiveID,
		StaticExclusions: input.StaticExclusions,
	})
	if err != nil {
		return PostSpawnTransitionResult{}, err
	}

	finalState := input.Decision.InitStateID
	for _, proj := range evalResult.Projections {
		if proj.InstanceID == input.SpawnedInstanceID && proj.Dimension == dimension && proj.NextStateID != "" {
			finalState = proj.NextStateID
		}
	}
	return PostSpawnTransitionResult{
		InstanceID:     input.SpawnedInstanceID,
		Dimension:      dimension,
		InitialStateID: input.Decision.InitStateID,
		FinalStateID:   finalState,
		Advanced:       finalState != input.Decision.InitStateID,
		ProcessResult:  evalResult,
	}, nil
}

func validatePostSpawnInput(input PostSpawnTransitionInput) error {
	if strings.TrimSpace(input.SpawnedInstanceID) == "" {
		return fmt.Errorf("%w: spawned_instance_id is required", ErrInvalidSpawnEvalInput)
	}
	if strings.TrimSpace(input.Decision.InitStateID) == "" {
		return fmt.Errorf("%w: decision init_state_id is required", ErrInvalidSpawnEvalInput)
	}
	if strings.TrimSpace(input.Decision.TriggerEventID) == "" || strings.TrimSpace(input.Decision.TriggerEventKind) == "" {
		return fmt.Errorf("%w: decision trigger event is required", ErrInvalidSpawnEvalInput)
	}
	if input.Decision.ProcessDefID != "" && input.Manifest.ProcessDefID != input.Decision.ProcessDefID {
		return fmt.Errorf("%w: manifest process_def_id %q does not match decision %q", ErrInvalidSpawnEvalInput, input.Manifest.ProcessDefID, input.Decision.ProcessDefID)
	}
	if input.Decision.ProcessDefVersion != 0 && input.Manifest.Version != input.Decision.ProcessDefVersion {
		return fmt.Errorf("%w: manifest version %d does not match frozen decision version %d", ErrInvalidSpawnEvalInput, input.Manifest.Version, input.Decision.ProcessDefVersion)
	}
	if input.Decision.ManifestDigest != "" && input.Manifest.SemanticDigest != input.Decision.ManifestDigest {
		return fmt.Errorf("%w: manifest digest %q does not match frozen decision digest %q", ErrInvalidSpawnEvalInput, input.Manifest.SemanticDigest, input.Decision.ManifestDigest)
	}
	return nil
}

func validateSpawnEvalInput(input SpawnEvalInput) (ProcessInstanceOrigin, string, error) {
	if strings.TrimSpace(input.Manifest.ProcessDefID) == "" ||
		input.Manifest.Version == 0 ||
		strings.TrimSpace(input.Manifest.SemanticDigest) == "" {
		return ProcessInstanceOrigin{}, "", fmt.Errorf("%w: frozen semantic manifest with process_def_id, version, and semantic_digest is required", ErrInvalidSpawnEvalInput)
	}
	if strings.TrimSpace(input.Rule.RuleID) == "" || strings.TrimSpace(input.Rule.EventTypeID) == "" {
		return ProcessInstanceOrigin{}, "", fmt.Errorf("%w: spawn rule requires rule_id and event_type_id", ErrInvalidSpawnSpec)
	}
	if ruleDefID := strings.TrimSpace(input.Rule.ProcessDefID); ruleDefID != "" && ruleDefID != input.Manifest.ProcessDefID {
		return ProcessInstanceOrigin{}, "", fmt.Errorf("%w: spawn rule %q process_def_id %q does not match manifest %q", ErrInvalidSpawnEvalInput, input.Rule.RuleID, ruleDefID, input.Manifest.ProcessDefID)
	}
	if len(input.Rule.KeyRoles) == 0 {
		return ProcessInstanceOrigin{}, "", fmt.Errorf("%w: spawn rule %q has no #key roles", ErrSpawnMissingKey, input.Rule.RuleID)
	}
	if strings.TrimSpace(input.Event.ID) == "" || strings.TrimSpace(input.Event.Kind) == "" {
		return ProcessInstanceOrigin{}, "", fmt.Errorf("%w: triggering event requires id and kind", ErrInvalidSpawnEvalInput)
	}
	origin := input.Rule.Origin()
	if err := origin.ValidateTriggerScope(input.AllowCrossSpaceTrigger); err != nil {
		return ProcessInstanceOrigin{}, "", err
	}
	defNorm, _ := NormalizeSpacePath(origin.DefinitionOriginSpace)
	ownerNorm, _ := NormalizeSpacePath(origin.InstanceOwnerSpace)
	origin = ProcessInstanceOrigin{
		DefinitionOriginSpace: defNorm,
		InstanceOwnerSpace:    ownerNorm,
	}
	initState := strings.TrimSpace(input.Rule.InitStateID)
	if initState == "" {
		initState = strings.TrimSpace(input.DefaultInitStateID)
	}
	if initState == "" {
		return ProcessInstanceOrigin{}, "", fmt.Errorf("%w: spawn rule %q has no resolved initial state", ErrSpawnInvalidInitState, input.Rule.RuleID)
	}
	return origin, initState, nil
}

func adjudicateTriggerEvent(input SpawnEvalInput) (EpistemicStatus, []string, []string) {
	if pred := strings.TrimSpace(input.EventFactPredicate); pred != "" {
		fact, found := lookupExplicitTriggerFact(input, pred)
		if !found {
			return StatusUnknown, nil, nil
		}
		return classifyGroundedEventFact(input.Facts, fact)
	}

	occurrenceFacts := lookupOccurrenceTriggerFacts(input)
	typeFact, hasType := findSnapshotFact(input.Facts, "instance_of", []string{input.Event.ID, input.Rule.EventTypeID})
	if len(occurrenceFacts) > 0 {
		var supportRoots []string
		for _, fact := range occurrenceFacts {
			status, roots, disputed := classifyGroundedEventFact(input.Facts, fact)
			if status != StatusSupported {
				return status, nil, disputed
			}
			supportRoots = append(supportRoots, roots...)
		}
		if hasType {
			status, roots, disputed := classifyGroundedEventFact(input.Facts, typeFact)
			if status != StatusSupported {
				return status, nil, disputed
			}
			supportRoots = append(supportRoots, roots...)
		}
		return StatusSupported, sortedUniqueStrings(supportRoots), nil
	}
	if hasType {
		return classifyGroundedEventFact(input.Facts, typeFact)
	}
	return StatusUnknown, nil, nil
}

func classifyGroundedEventFact(snapshot EvalSnapshot, fact GroundedFact) (EpistemicStatus, []string, []string) {
	if factIsAdjudicatedSafe(snapshot, fact) {
		return StatusSupported, sortedUniqueStrings(fact.SupportingRootObsIDs), nil
	}
	switch fact.Status {
	case StatusSupported, StatusContested:
		return StatusContested, nil, factDisputeRoots(snapshot, fact)
	case StatusRefuted:
		return StatusRefuted, nil, sortedUniqueStrings(fact.RefutingRootObsIDs)
	case StatusWithdrawn:
		return StatusWithdrawn, nil, nil
	default:
		return StatusUnknown, nil, nil
	}
}

func lookupExplicitTriggerFact(input SpawnEvalInput, pred string) (GroundedFact, bool) {
	args := input.EventFactArgs
	if len(args) == 0 {
		args = []string{input.Event.ID}
	}
	if fact, ok := findSnapshotFact(input.Facts, pred, args); ok {
		return fact, true
	}
	if len(input.EventFactArgs) == 0 {
		if fact, ok := findSnapshotFact(input.Facts, pred, []string{input.Event.ID, "true"}); ok {
			return fact, true
		}
	}
	return GroundedFact{}, false
}

func lookupOccurrenceTriggerFacts(input SpawnEvalInput) []GroundedFact {
	candidates := []struct {
		predicate string
		args      []string
	}{
		{predicate: "event_occurred", args: []string{input.Event.ID}},
		{predicate: "event_occurred", args: []string{input.Event.ID, "true"}},
		{predicate: "completed", args: []string{input.Event.ID}},
		{predicate: "completed", args: []string{input.Event.ID, "true"}},
	}
	var found []GroundedFact
	for _, c := range candidates {
		if fact, ok := findSnapshotFact(input.Facts, c.predicate, c.args); ok {
			found = append(found, fact)
		}
	}
	return found
}

func findSnapshotFact(snapshot EvalSnapshot, predicate string, args []string) (GroundedFact, bool) {
	key := CanonicalFactKey(predicate, args)
	if fact, ok := snapshot.Facts[key]; ok {
		return fact, true
	}
	for _, fact := range orderedSnapshotFacts(snapshot) {
		if fact.Predicate == predicate && slices.Equal(fact.Args, args) {
			return fact, true
		}
	}
	return GroundedFact{}, false
}

type roleEvidenceBucket struct {
	safeTargets    map[string][]string
	contestedRoots []string
	hasContested   bool
	hasRefuted     bool
	hasWithdrawn   bool
}

type spawnRoleEval struct {
	statuses        map[string]EpistemicStatus
	keyValues       map[string]string
	bindings        []SpawnRoleBinding
	supportingRoots []string
	missingRoles    []string
	ambiguousRoles  []string
	disputedRoots   []string
	blockedOutcome  SpawnOutcome
}

func collectEventRoleEvidence(snapshot EvalSnapshot, eventID string) map[string]*roleEvidenceBucket {
	buckets := make(map[string]*roleEvidenceBucket)
	for _, fact := range orderedSnapshotFacts(snapshot) {
		if fact.Predicate != RolePredicate || len(fact.Args) != RoleArity || fact.Args[0] != eventID {
			continue
		}
		roleName, targetID := fact.Args[1], fact.Args[2]
		if strings.TrimSpace(roleName) == "" || strings.TrimSpace(targetID) == "" {
			continue
		}
		b := buckets[roleName]
		if b == nil {
			b = &roleEvidenceBucket{safeTargets: make(map[string][]string)}
			buckets[roleName] = b
		}
		if factIsAdjudicatedSafe(snapshot, fact) {
			b.safeTargets[targetID] = sortedUniqueStrings(append(b.safeTargets[targetID], fact.SupportingRootObsIDs...))
			continue
		}
		switch fact.Status {
		case StatusSupported, StatusContested:
			b.hasContested = true
			b.contestedRoots = append(b.contestedRoots, factDisputeRoots(snapshot, fact)...)
		case StatusRefuted:
			b.hasRefuted = true
		case StatusWithdrawn:
			b.hasWithdrawn = true
		}
	}
	return buckets
}

func adjudicateSpawnRoles(input SpawnEvalInput, keyRolesOnly bool) spawnRoleEval {
	buckets := collectEventRoleEvidence(input.Facts, input.Event.ID)
	keyRoleSet := indexStringSet(input.Rule.KeyRoles)
	procRoleSpecs := indexRoleSpecs(input.Manifest.RoleSpecs)

	eval := spawnRoleEval{
		statuses:  make(map[string]EpistemicStatus),
		keyValues: make(map[string]string, len(input.Rule.KeyRoles)),
	}
	var roleNames []string
	if keyRolesOnly {
		roleNames = sortedSetKeys(keyRoleSet)
	} else {
		roleNames = collectRelevantSpawnRoles(input.Rule.KeyRoles, input.Manifest.RoleSpecs)
	}
	hasEpistemicBlock := false
	hasDisambigBlock := false

	for _, roleName := range roleNames {
		isKey := keyRoleSet[roleName]
		spec := procRoleSpecs[roleName]
		minCard := spec.EffectiveMinCardinality()
		if isKey && minCard < 1 {
			minCard = 1
		}
		maxCard := spec.MaxCardinality
		if isKey {
			maxCard = 1
		}
		b := buckets[roleName]
		epistemicBlock, disambigBlock := evaluateSingleSpawnRole(roleName, input.Event.ID, isKey, minCard, maxCard, b, &eval)
		hasEpistemicBlock = hasEpistemicBlock || epistemicBlock
		hasDisambigBlock = hasDisambigBlock || disambigBlock
	}

	eval.missingRoles = sortedUniqueStrings(eval.missingRoles)
	eval.ambiguousRoles = sortedUniqueStrings(eval.ambiguousRoles)
	eval.disputedRoots = sortedUniqueStrings(eval.disputedRoots)
	eval.supportingRoots = sortedUniqueStrings(eval.supportingRoots)
	slices.SortFunc(eval.bindings, func(a, b SpawnRoleBinding) int {
		if c := strings.Compare(a.RoleName, b.RoleName); c != 0 {
			return c
		}
		return strings.Compare(a.TargetID, b.TargetID)
	})
	switch {
	case hasEpistemicBlock:
		eval.blockedOutcome = SpawnOutcomeBlockedEpistemic
	case hasDisambigBlock:
		eval.blockedOutcome = SpawnOutcomeBlockedRoleDisambiguation
	}
	return eval
}

func evaluateSingleSpawnRole(
	roleName, eventID string,
	isKey bool,
	minCard, maxCard int,
	b *roleEvidenceBucket,
	eval *spawnRoleEval,
) (bool, bool) {
	required := isKey || minCard > 0
	if b == nil {
		eval.statuses[roleName] = StatusUnknown
		if required {
			eval.missingRoles = append(eval.missingRoles, roleName)
			return false, true
		}
		return false, false
	}
	if b.hasContested {
		eval.statuses[roleName] = StatusContested
		eval.disputedRoots = append(eval.disputedRoots, b.contestedRoots...)
		return required, false
	}
	targets := sortedMapKeys(b.safeTargets)
	if len(targets) == 0 {
		switch {
		case b.hasRefuted:
			eval.statuses[roleName] = StatusRefuted
			return required, false
		case b.hasWithdrawn:
			eval.statuses[roleName] = StatusWithdrawn
			return required, false
		default:
			eval.statuses[roleName] = StatusUnknown
			if required {
				eval.missingRoles = append(eval.missingRoles, roleName)
				return false, true
			}
			return false, false
		}
	}
	eval.statuses[roleName] = StatusSupported
	if maxCard > 0 && len(targets) > maxCard {
		eval.ambiguousRoles = append(eval.ambiguousRoles, roleName)
		return false, true
	}
	if len(targets) < minCard {
		eval.missingRoles = append(eval.missingRoles, roleName)
		return false, true
	}
	if isKey {
		eval.keyValues[roleName] = targets[0]
	}
	for _, targetID := range targets {
		roots := b.safeTargets[targetID]
		eval.bindings = append(eval.bindings, SpawnRoleBinding{
			RoleName:             roleName,
			TargetID:             targetID,
			SupportingRootObsIDs: slices.Clone(roots),
			SourceEventID:        eventID,
		})
		eval.supportingRoots = append(eval.supportingRoots, roots...)
	}
	return false, false
}

func collectRelevantSpawnRoles(keyRoles []string, roleSpecs []RoleSpec) []string {
	set := make(map[string]bool, len(keyRoles)+len(roleSpecs))
	for _, r := range keyRoles {
		if r != "" {
			set[r] = true
		}
	}
	for _, spec := range roleSpecs {
		if spec.Name != "" {
			set[spec.Name] = true
		}
	}
	return sortedSetKeys(set)
}

func evaluateActiveLookupStep(
	input SpawnEvalInput,
	origin ProcessInstanceOrigin,
	eventStatus EpistemicStatus,
	roleEval spawnRoleEval,
	bizKey, spawnKey string,
) (SpawnEvalResult, bool, error) {
	if !input.Lookup.IsComplete() {
		return deferredLookupResult(eventStatus, roleEval.statuses, bizKey, spawnKey, input.Lookup.IncompleteReason()), false, nil
	}
	if !lookupMatchesQueriedTuple(input.Lookup, origin.InstanceOwnerSpace, input.Manifest.ProcessDefID, bizKey, spawnKey) {
		return deferredLookupResult(eventStatus, roleEval.statuses, bizKey, spawnKey, "LOOKUP_KEY_MISMATCH"), false, nil
	}
	matches, keyMismatch := filterMatchingActiveCandidates(input.Lookup.Matches, origin.InstanceOwnerSpace, input.Manifest.ProcessDefID, bizKey, spawnKey)
	if keyMismatch {
		return deferredLookupResult(eventStatus, roleEval.statuses, bizKey, spawnKey, "LOOKUP_CANDIDATE_KEY_MISMATCH"), false, nil
	}
	if len(matches) > 1 {
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, m.InstanceID)
		}
		return SpawnEvalResult{
			Outcome:               SpawnOutcomeAmbiguousActiveInstances,
			EventStatus:           eventStatus,
			RoleStatuses:          roleEval.statuses,
			NormalizedBusinessKey: bizKey,
			NormalizedSpawnKey:    spawnKey,
			CandidateInstanceIDs:  ids,
		}, false, nil
	}
	if len(matches) == 1 {
		return verifyUniqueActiveReuse(input, matches[0], eventStatus, roleEval.statuses, bizKey, spawnKey)
	}
	return SpawnEvalResult{}, true, nil
}

func verifyUniqueActiveReuse(
	input SpawnEvalInput,
	match ActiveProcessCandidate,
	eventStatus EpistemicStatus,
	roleStatuses map[string]EpistemicStatus,
	bizKey, spawnKey string,
) (SpawnEvalResult, bool, error) {
	frozen, err := extractFrozenManifestTransitions(input.Manifest)
	if err != nil {
		return SpawnEvalResult{}, false, err
	}
	if input.Transitions == nil || (len(input.Transitions) == 0 && len(frozen) > 0) {
		res := deferredLookupResult(eventStatus, roleStatuses, bizKey, spawnKey, "REUSE_TRANSITION_CONTEXT_REQUIRED")
		res.CandidateInstanceIDs = []string{match.InstanceID}
		return res, false, nil
	}
	if err := validateTransitionsAgainstManifest(input.Manifest, input.Transitions); err != nil {
		return SpawnEvalResult{}, false, err
	}
	reuseEval, err := EvaluateProcess(ProcessEvalInput{
		Manifest: input.Manifest,
		Facts:    input.Facts,
		PartOf:   input.PartOf,
		Coverage: input.Coverage,
		Instances: []ProcessInstance{{
			ID:     match.InstanceID,
			States: maps.Clone(match.States),
		}},
		Events:           []ProcessEvent{input.Event},
		Transitions:      input.Transitions,
		PerspectiveID:    input.PerspectiveID,
		StaticExclusions: input.StaticExclusions,
	})
	if err != nil {
		return SpawnEvalResult{}, false, err
	}
	return SpawnEvalResult{
		Outcome:               SpawnOutcomeReuseActive,
		EventStatus:           eventStatus,
		RoleStatuses:          roleStatuses,
		NormalizedBusinessKey: bizKey,
		NormalizedSpawnKey:    spawnKey,
		ReusedInstanceID:      match.InstanceID,
		ReuseEval:             &reuseEval,
	}, false, nil
}

func deferredLookupResult(
	eventStatus EpistemicStatus,
	roleStatuses map[string]EpistemicStatus,
	bizKey, spawnKey, reason string,
) SpawnEvalResult {
	return SpawnEvalResult{
		Outcome:               SpawnOutcomeDeferredIncompleteScope,
		EventStatus:           eventStatus,
		RoleStatuses:          roleStatuses,
		NormalizedBusinessKey: bizKey,
		NormalizedSpawnKey:    spawnKey,
		DeferredReason:        reason,
	}
}

func lookupMatchesQueriedTuple(lookup ActiveInstanceLookup, ownerSpace, processDefID, bizKey, spawnKey string) bool {
	if raw := strings.TrimSpace(lookup.QueriedOwnerSpace); raw != "" {
		norm, err := NormalizeSpacePath(raw)
		if err != nil || norm != ownerSpace {
			return false
		}
	}
	if raw := strings.TrimSpace(lookup.QueriedProcessDefID); raw != "" && raw != processDefID {
		return false
	}
	if raw := strings.TrimSpace(lookup.QueriedBusinessKey); raw != "" && raw != bizKey {
		return false
	}
	if raw := strings.TrimSpace(lookup.QueriedSpawnKey); raw != "" && raw != spawnKey {
		return false
	}
	return true
}

func filterMatchingActiveCandidates(
	candidates []ActiveProcessCandidate,
	ownerSpace, processDefID, bizKey, spawnKey string,
) ([]ActiveProcessCandidate, bool) {
	seen := make(map[string]bool, len(candidates))
	out := make([]ActiveProcessCandidate, 0, len(candidates))
	for _, c := range candidates {
		id := strings.TrimSpace(c.InstanceID)
		if id == "" || seen[id] {
			continue
		}
		if c.OwnerSpace != "" {
			norm, err := NormalizeSpacePath(c.OwnerSpace)
			if err != nil || norm != ownerSpace {
				continue
			}
		}
		if c.ProcessDefID != "" && c.ProcessDefID != processDefID {
			continue
		}
		if key := strings.TrimSpace(c.NormalizedKey); key != "" && key != spawnKey && key != bizKey {
			return nil, true
		}
		seen[id] = true
		c.InstanceID = id
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b ActiveProcessCandidate) int {
		return strings.Compare(a.InstanceID, b.InstanceID)
	})
	return out, false
}

func evaluateSpawnCreationGuard(input SpawnEvalInput, coverage InputCoverage) (GuardTruth, []string, error) {
	guardRef := strings.TrimSpace(input.Rule.GuardPredicate)
	if guardRef == "" {
		return GuardTruthTrue, nil, nil
	}
	guardID, err := resolveSpawnGuardDefinitionID(input.Manifest, guardRef)
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	safeFacts := appendAdjudicatedRawRoleFacts(AdjudicatedSafeFacts(input.Facts, coverage), input.Facts, coverage, false)
	possibleFacts := appendAdjudicatedRawRoleFacts(possibleAdjudicatedFacts(input.Facts), input.Facts, coverage, true)
	ctx := &processEvalContext{
		manifest:        input.Manifest,
		snapshot:        input.Facts,
		coverage:        coverage,
		safeFacts:       safeFacts,
		possibleFacts:   possibleFacts,
		guardPrograms:   make(map[string]processGuardProgram),
		guardTruthCache: make(map[string]GuardTruth),
		disputedRoots:   make(map[string]bool),
	}
	truth, roots, err := externalGuardTruth(ctx, guardID, input.Event.ID)
	if err != nil {
		return GuardTruthUnknown, nil, err
	}
	if truth == GuardTruthContested && len(roots) == 0 {
		roots = contestedRawRoleRoots(input.Facts)
	}
	return truth, roots, nil
}

func resolveSpawnGuardDefinitionID(manifest SemanticManifest, ref string) (string, error) {
	if def, ok := manifest.ResolveExecutableDefinition(ref); ok && def.Rule != nil {
		return def.DefinitionID, nil
	}
	seen := make(map[string]bool)
	var matches []string
	for _, def := range manifest.ExecutableDefinitions {
		if def.Rule == nil {
			continue
		}
		pred := strings.TrimSpace(def.Predicate)
		head := guardHeadPredicate(*def.Rule)
		if pred != ref && head != ref {
			continue
		}
		if def.Rule.HeadArity > 1 {
			continue
		}
		if !seen[def.DefinitionID] {
			seen[def.DefinitionID] = true
			matches = append(matches, def.DefinitionID)
		}
	}
	slices.Sort(matches)
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("%w: guard %q is not pinned in the semantic manifest", ErrInvalidInput, ref)
	default:
		return "", fmt.Errorf("%w: guard predicate %q is ambiguous across manifest definitions %v", ErrSpawnInvalidGuard, ref, matches)
	}
}

func appendAdjudicatedRawRoleFacts(base []BaselineFact, snapshot EvalSnapshot, coverage InputCoverage, includePossible bool) []BaselineFact {
	if !includePossible && !coverage.Complete {
		return base
	}
	seen := make(map[string]bool, len(base))
	for _, f := range base {
		seen[CanonicalFactKey(f.Predicate, f.Args)] = true
	}
	out := slices.Clone(base)
	for _, fact := range orderedSnapshotFacts(snapshot) {
		if fact.Predicate != RolePredicate || len(fact.Args) != RoleArity {
			continue
		}
		var roots []string
		if includePossible {
			if len(fact.SupportingRootObsIDs) == 0 {
				continue
			}
			roots = sortedUniqueStrings(append(slices.Clone(fact.SupportingRootObsIDs), snapshot.UnsafeRootsByFactKey[fact.FactKey]...))
		} else {
			if !factIsAdjudicatedSafe(snapshot, fact) {
				continue
			}
			roots = sortedUniqueStrings(fact.SupportingRootObsIDs)
		}
		key := CanonicalFactKey(RolePredicate, fact.Args)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, BaselineFact{
			Predicate:  RolePredicate,
			Args:       slices.Clone(fact.Args),
			RootObsIDs: roots,
		})
	}
	return out
}

func contestedRawRoleRoots(snapshot EvalSnapshot) []string {
	var roots []string
	for _, fact := range orderedSnapshotFacts(snapshot) {
		if fact.Predicate != RolePredicate || len(fact.Args) != RoleArity {
			continue
		}
		if factIsAdjudicatedSafe(snapshot, fact) {
			continue
		}
		if fact.Status == StatusContested || len(fact.RefutingRootObsIDs) > 0 ||
			(fact.Status == StatusSupported && snapshot.SafeFactKeys != nil && !snapshot.SafeFactKeys[fact.FactKey]) {
			roots = append(roots, factDisputeRoots(snapshot, fact)...)
		}
	}
	return sortedUniqueStrings(roots)
}

type frozenManifestTransition struct {
	id          string
	dimension   string
	fromState   string
	toState     string
	eventKind   string
	guardRef    string
	matchClause string
}

func extractFrozenManifestTransitions(manifest SemanticManifest) ([]frozenManifestTransition, error) {
	var out []frozenManifestTransition
	for _, def := range manifest.ExecutableDefinitions {
		if def.Kind != "transition" && def.Predicate != "transition" {
			continue
		}
		clause := strings.TrimSpace(def.Clause)
		if clause == "" {
			continue
		}
		tr, err := parseFrozenTransitionClause(clause)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid frozen transition %q: %w", ErrInvalidSpawnEvalInput, def.DefinitionID, err)
		}
		out = append(out, tr)
	}
	return out, nil
}

func parseFrozenTransitionClause(clause string) (frozenManifestTransition, error) {
	trimmed := strings.TrimSpace(clause)
	trimmed = strings.TrimSuffix(trimmed, ".")
	open := strings.IndexByte(trimmed, '(')
	if open <= 0 || !strings.HasSuffix(trimmed, ")") {
		return frozenManifestTransition{}, fmt.Errorf("transition clause must be a predicate call")
	}
	pred := strings.TrimSpace(trimmed[:open])
	if pred != "transition" {
		return frozenManifestTransition{}, fmt.Errorf("expected transition predicate, got %q", pred)
	}
	rawArgs, err := splitComparisonArgs(trimmed[open+1 : len(trimmed)-1])
	if err != nil {
		return frozenManifestTransition{}, err
	}
	args := make([]string, len(rawArgs))
	for i, raw := range rawArgs {
		val := strings.TrimSpace(raw)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			unquoted, err := strconv.Unquote(val)
			if err != nil {
				return frozenManifestTransition{}, err
			}
			val = unquoted
		}
		args[i] = strings.TrimSpace(val)
	}
	switch len(args) {
	case 6:
		return frozenManifestTransition{
			id:          args[0],
			fromState:   args[1],
			toState:     args[2],
			eventKind:   args[3],
			guardRef:    args[4],
			matchClause: normalizeFrozenMatchClause(args[5]),
		}, nil
	case 7:
		return frozenManifestTransition{
			id:          args[0],
			dimension:   args[1],
			fromState:   args[2],
			toState:     args[3],
			eventKind:   args[4],
			guardRef:    args[5],
			matchClause: normalizeFrozenMatchClause(args[6]),
		}, nil
	default:
		return frozenManifestTransition{}, fmt.Errorf("unsupported transition arity %d", len(args))
	}
}

func normalizeFrozenMatchClause(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "#match:") {
		trimmed = "#match:" + trimmed
	}
	roles, err := parseMatchRoles(trimmed)
	if err != nil {
		return trimmed
	}
	return "#match:" + strings.Join(roles, ",")
}

func validateTransitionsAgainstManifest(manifest SemanticManifest, supplied []ProcessTransitionSpec) error {
	frozen, err := extractFrozenManifestTransitions(manifest)
	if err != nil {
		return err
	}
	if len(frozen) == 0 {
		return nil
	}
	for _, spec := range supplied {
		matched := false
		for _, f := range frozen {
			if transitionMatchesFrozen(manifest, spec, f) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%w: transition %q (%s->%s on %s) does not match frozen manifest semantics", ErrInvalidSpawnEvalInput, spec.ID, spec.FromState, spec.ToState, spec.EventKind)
		}
	}
	return nil
}

func transitionMatchesFrozen(manifest SemanticManifest, spec ProcessTransitionSpec, f frozenManifestTransition) bool {
	if spec.FromState != f.fromState || spec.ToState != f.toState || spec.EventKind != f.eventKind {
		return false
	}
	if f.dimension != "" && spec.Dimension != "" && spec.Dimension != f.dimension {
		return false
	}
	if normalizeFrozenMatchClause(spec.MatchClause) != f.matchClause {
		return false
	}
	return guardRefMatchesFrozen(manifest, strings.TrimSpace(spec.GuardRuleID), strings.TrimSpace(f.guardRef))
}

func guardRefMatchesFrozen(manifest SemanticManifest, suppliedGuard, frozenGuard string) bool {
	if suppliedGuard == frozenGuard {
		return true
	}
	if suppliedGuard == "" || frozenGuard == "" {
		return false
	}
	supID, supErr := resolveSpawnGuardDefinitionID(manifest, suppliedGuard)
	frozID, frozErr := resolveSpawnGuardDefinitionID(manifest, frozenGuard)
	return supErr == nil && frozErr == nil && supID == frozID
}

func cloneSnapshotWithSpawnedRoles(snapshot EvalSnapshot, instanceID string, bindings []SpawnRoleBinding) EvalSnapshot {
	cloned := EvalSnapshot{
		AsOfSeq:              snapshot.AsOfSeq,
		Mentions:             snapshot.Mentions,
		Facts:                make(map[string]GroundedFact, len(snapshot.Facts)+len(bindings)),
		OrderedFacts:         make([]GroundedFact, 0, len(snapshot.OrderedFacts)+len(bindings)),
		RuleHitCounts:        maps.Clone(snapshot.RuleHitCounts),
		UnsafeRootsByFactKey: make(map[string][]string, len(snapshot.UnsafeRootsByFactKey)),
	}
	for k, v := range snapshot.Facts {
		cloned.Facts[k] = v
	}
	cloned.OrderedFacts = append(cloned.OrderedFacts, orderedSnapshotFacts(snapshot)...)
	if snapshot.SafeFactKeys != nil {
		cloned.SafeFactKeys = maps.Clone(snapshot.SafeFactKeys)
	}
	for k, v := range snapshot.UnsafeRootsByFactKey {
		cloned.UnsafeRootsByFactKey[k] = slices.Clone(v)
	}
	for _, b := range bindings {
		args := []string{instanceID, b.RoleName, b.TargetID}
		key := CanonicalFactKey(RolePredicate, args)
		if _, exists := cloned.Facts[key]; exists {
			continue
		}
		fact := GroundedFact{
			FactKey:              key,
			Predicate:            RolePredicate,
			Args:                 args,
			Status:               StatusSupported,
			SupportingRootObsIDs: slices.Clone(b.SupportingRootObsIDs),
			ProofCount:           1,
		}
		cloned.Facts[key] = fact
		cloned.OrderedFacts = append(cloned.OrderedFacts, fact)
		if cloned.SafeFactKeys != nil {
			cloned.SafeFactKeys[key] = true
		}
	}
	return cloned
}

func mergeSpawnedPartOf(existing PartOfView, eventID, instanceID, perspectiveID string) (PartOfView, error) {
	edges := make([]PartOfEdge, 0, len(existing.edges)+1)
	seen := false
	for _, edge := range existing.edges {
		if edge.ChildID == eventID && edge.ParentID == instanceID && edge.PerspectiveID == perspectiveID {
			seen = true
		}
		edges = append(edges, edge)
	}
	if !seen {
		edges = append(edges, PartOfEdge{
			ID:            "spawn:" + eventID + "->" + instanceID,
			PerspectiveID: perspectiveID,
			ChildID:       eventID,
			ParentID:      instanceID,
			Basis:         "spawned_by_event",
		})
	}
	return BuildPartOfView(edges)
}

func inferFirstTransitionDimension(transitions []ProcessTransitionSpec, initStateID, triggerEventKind string) (string, error) {
	applicable := make(map[string]bool)
	for _, tr := range transitions {
		dim := strings.TrimSpace(tr.Dimension)
		if dim != "" && tr.FromState == initStateID && tr.EventKind == triggerEventKind {
			applicable[dim] = true
		}
	}
	if len(applicable) == 1 {
		return sortedSetKeys(applicable)[0], nil
	}
	if len(applicable) > 1 {
		return "", fmt.Errorf("%w: ambiguous initial dimension %v for state %q and event %q; specify Dimension explicitly", ErrInvalidSpawnEvalInput, sortedSetKeys(applicable), initStateID, triggerEventKind)
	}

	byState := make(map[string]bool)
	for _, tr := range transitions {
		dim := strings.TrimSpace(tr.Dimension)
		if dim != "" && tr.FromState == initStateID {
			byState[dim] = true
		}
	}
	if len(byState) == 1 {
		return sortedSetKeys(byState)[0], nil
	}
	if len(byState) > 1 {
		return "", fmt.Errorf("%w: ambiguous dimension %v for initial state %q; specify Dimension explicitly", ErrInvalidSpawnEvalInput, sortedSetKeys(byState), initStateID)
	}

	all := make(map[string]bool)
	for _, tr := range transitions {
		if dim := strings.TrimSpace(tr.Dimension); dim != "" {
			all[dim] = true
		}
	}
	if len(all) == 1 {
		return sortedSetKeys(all)[0], nil
	}
	if len(all) > 1 {
		return "", fmt.Errorf("%w: ambiguous dimensions %v; specify Dimension explicitly", ErrInvalidSpawnEvalInput, sortedSetKeys(all))
	}
	return "default", nil
}
