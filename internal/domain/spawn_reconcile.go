package domain

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

var (
	// ErrInvalidSpawnRecord reports a malformed or incomplete immutable SpawnRecord.
	ErrInvalidSpawnRecord = errors.New("domain: invalid spawn record")
	// ErrSpawnBasisVerificationRequired signals that automatic process advancement
	// is paused because the instance's spawn basis requires human verification.
	ErrSpawnBasisVerificationRequired = errors.New("domain: process instance spawn basis requires verification")
)

// SpawnBasisStatus classifies the current epistemic validity of a spawned
// process instance's creation basis, strictly separated from both its
// immutable creation history (SpawnRecord) and its current business state.
type SpawnBasisStatus string

const (
	// SpawnBasisValid indicates the original triggering event and all copied
	// spawn role bindings remain SUPPORTED.
	SpawnBasisValid SpawnBasisStatus = "VALID"
	// SpawnBasisSupportedByOtherBasis indicates the original trigger basis was
	// retracted, refuted, contested, or corrected, but at least one independent
	// SUPPORTED basis still sustains the process instance.
	SpawnBasisSupportedByOtherBasis SpawnBasisStatus = "SUPPORTED_BY_OTHER_BASIS"
	// SpawnBasisNeedsVerification indicates the original trigger basis is no
	// longer SUPPORTED and no independent SUPPORTED basis exists; the instance
	// and its manual records are preserved, while basis-dependent auto-advance
	// is paused pending human verification.
	SpawnBasisNeedsVerification SpawnBasisStatus = "NEEDS_VERIFICATION"
)

// Valid reports whether s is a recognized SpawnBasisStatus value.
func (s SpawnBasisStatus) Valid() bool {
	switch s {
	case SpawnBasisValid, SpawnBasisSupportedByOtherBasis, SpawnBasisNeedsVerification:
		return true
	default:
		return false
	}
}

// PausesAutoAdvance reports whether automatic transitions depending on the
// spawn basis must pause until a human verifies the process instance.
func (s SpawnBasisStatus) PausesAutoAdvance() bool {
	return s == SpawnBasisNeedsVerification
}

// CheckSpawnAdvanceGate enforces the advance-pause gate for a process instance.
// Manual human actions (dependsOnSpawnBasis == false) are never blocked;
// basis-dependent auto-advances are blocked with ErrSpawnBasisVerificationRequired
// when status is SpawnBasisNeedsVerification.
func CheckSpawnAdvanceGate(status SpawnBasisStatus, dependsOnSpawnBasis bool) error {
	if !status.Valid() {
		return fmt.Errorf("%w: invalid spawn basis status %q", ErrInvalidInput, status)
	}
	if dependsOnSpawnBasis && status.PausesAutoAdvance() {
		return fmt.Errorf("%w: basis status is %s", ErrSpawnBasisVerificationRequired, status)
	}
	return nil
}

// SpawnRecord is the immutable creation-history audit record explaining why a
// process instance was originally spawned. Event withdrawals or corrections
// never mutate or delete SpawnRecord.
type SpawnRecord struct {
	InstanceID            string                `json:"instance_id"`
	OperationID           string                `json:"operation_id,omitempty"`
	RuleID                string                `json:"rule_id"`
	ProcessDefID          string                `json:"process_def_id"`
	ProcessDefVersion     uint64                `json:"process_def_version"`
	ManifestDigest        string                `json:"manifest_digest"`
	Origin                ProcessInstanceOrigin `json:"origin"`
	TriggerEventID        string                `json:"trigger_event_id"`
	TriggerEventKind      string                `json:"trigger_event_kind,omitempty"`
	NormalizedBusinessKey string                `json:"normalized_business_key,omitempty"`
	InitStateID           string                `json:"init_state_id,omitempty"`
	RoleBindings          []SpawnRoleBinding    `json:"role_bindings,omitempty"`
	SupportingRootObsIDs  []string              `json:"supporting_root_obs_ids,omitempty"`
	RecordedAt            time.Time             `json:"recorded_at,omitzero"`
	RecordedSeq           uint64                `json:"recorded_seq,omitempty"`
}

// NewSpawnRecordFromDecision constructs a validated, immutable SpawnRecord from
// an adjudicated SpawnDecision and explicit caller-supplied timestamps.
func NewSpawnRecordFromDecision(
	instanceID, operationID string,
	decision SpawnDecision,
	recordedAt time.Time,
	recordedSeq uint64,
) (SpawnRecord, error) {
	rec := SpawnRecord{
		InstanceID:            strings.TrimSpace(instanceID),
		OperationID:           strings.TrimSpace(operationID),
		RuleID:                strings.TrimSpace(decision.RuleID),
		ProcessDefID:          strings.TrimSpace(decision.ProcessDefID),
		ProcessDefVersion:     decision.ProcessDefVersion,
		ManifestDigest:        strings.TrimSpace(decision.ManifestDigest),
		Origin:                decision.Origin,
		TriggerEventID:        strings.TrimSpace(decision.TriggerEventID),
		TriggerEventKind:      strings.TrimSpace(decision.TriggerEventKind),
		NormalizedBusinessKey: strings.TrimSpace(decision.NormalizedBusinessKey),
		InitStateID:           strings.TrimSpace(decision.InitStateID),
		RoleBindings:          cloneSpawnRoleBindingsSlice(decision.RoleBindings),
		SupportingRootObsIDs:  sortedUniqueStrings(decision.SupportingRootObsIDs),
		RecordedAt:            recordedAt,
		RecordedSeq:           recordedSeq,
	}
	if err := rec.Validate(); err != nil {
		return SpawnRecord{}, err
	}
	return rec, nil
}

// Validate checks that required creation-history fields are present and well-formed.
func (r SpawnRecord) Validate() error {
	if strings.TrimSpace(r.InstanceID) == "" {
		return fmt.Errorf("%w: instance_id is required", ErrInvalidSpawnRecord)
	}
	if strings.TrimSpace(r.RuleID) == "" {
		return fmt.Errorf("%w: rule_id is required", ErrInvalidSpawnRecord)
	}
	if strings.TrimSpace(r.ProcessDefID) == "" {
		return fmt.Errorf("%w: process_def_id is required", ErrInvalidSpawnRecord)
	}
	if strings.TrimSpace(r.TriggerEventID) == "" {
		return fmt.Errorf("%w: trigger_event_id is required", ErrInvalidSpawnRecord)
	}
	if strings.TrimSpace(r.ManifestDigest) == "" {
		return fmt.Errorf("%w: manifest_digest is required", ErrInvalidSpawnRecord)
	}
	if r.Origin.DefinitionOriginSpace != "" || r.Origin.InstanceOwnerSpace != "" {
		if err := r.Origin.Validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSpawnRecord, err)
		}
	}
	for i, b := range r.RoleBindings {
		if strings.TrimSpace(b.RoleName) == "" || strings.TrimSpace(b.TargetID) == "" {
			return fmt.Errorf("%w: role_bindings[%d] requires role_name and target_id", ErrInvalidSpawnRecord, i)
		}
	}
	return nil
}

// Clone returns a deep copy of the immutable SpawnRecord.
func (r SpawnRecord) Clone() SpawnRecord {
	out := r
	out.RoleBindings = cloneSpawnRoleBindingsSlice(r.RoleBindings)
	out.SupportingRootObsIDs = slices.Clone(r.SupportingRootObsIDs)
	return out
}

// ManualProcessRecord represents an independent human-authored record attached
// to a process instance (such as a manager's quote, negotiation log, or note)
// that must never be deleted when the original spawn event changes.
type ManualProcessRecord struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Summary   string `json:"summary,omitempty"`
	AuthorID  string `json:"author_id,omitempty"`
	RootObsID string `json:"root_obs_id,omitempty"`
}

// IndependentBasisRef identifies another event or fact that may independently
// sustain a process instance after its original trigger event is invalidated.
type IndependentBasisRef struct {
	BasisID   string   `json:"basis_id"`
	EventID   string   `json:"event_id,omitempty"`
	Predicate string   `json:"predicate,omitempty"`
	Args      []string `json:"args,omitempty"`
}

// SpawnReconcileInput supplies the immutable SpawnRecord, current adjudicated
// facts, optional process evaluation context, manual records, and candidate
// independent bases for reconciliation after an event withdrawal or correction.
type SpawnReconcileInput struct {
	Record             SpawnRecord
	Facts              EvalSnapshot
	Manifest           SemanticManifest
	PartOf             PartOfView
	Coverage           InputCoverage
	Dimension          string
	InitialStates      map[string]string
	Events             []ProcessEvent
	Transitions        []ProcessTransitionSpec
	PerspectiveID      string
	StaticExclusions   []StaticExclusionProof
	ManualRecords      []ManualProcessRecord
	IndependentBases   []IndependentBasisRef
	EventFactPredicate string
	EventFactArgs      []string
}

// SpawnReconcileResult separates the three states after reconciling a trigger
// event withdrawal, refutation, contestation, or role correction:
//  1. SpawnRecord: immutable creation history,
//  2. BasisStatus & AutoAdvancePaused: current validity of the spawn basis,
//  3. InstancePreserved, PreservedManualRecords, CurrentStates: current business state.
type SpawnReconcileResult struct {
	SpawnRecord              SpawnRecord                `json:"spawn_record"`
	BasisStatus              SpawnBasisStatus           `json:"spawn_basis_status"`
	BasisValid               bool                       `json:"basis_valid"`
	InvalidationReasons      []string                   `json:"invalidation_reasons,omitempty"`
	TriggerEventStatus       EpistemicStatus            `json:"trigger_event_status,omitempty"`
	RoleBindingStatuses      map[string]EpistemicStatus `json:"role_binding_statuses,omitempty"`
	ChangedRoleTargets       map[string]string          `json:"changed_role_targets,omitempty"`
	IndependentSupportingIDs []string                   `json:"independent_supporting_ids,omitempty"`
	AutoAdvancePaused        bool                       `json:"auto_advance_paused"`
	PauseReason              string                     `json:"pause_reason,omitempty"`
	InstancePreserved        bool                       `json:"instance_preserved"`
	PreservedManualRecords   []ManualProcessRecord      `json:"preserved_manual_records,omitempty"`
	CurrentStates            map[string]string          `json:"current_states,omitempty"`
	RecomputedEval           *ProcessEvalResult         `json:"recomputed_eval,omitempty"`
}

// ReconcileSpawnOnEventChange evaluates how a withdrawal, refutation,
// contestation, or role correction on the triggering event affects a spawned
// process instance without ever deleting the instance or its manual records.
func ReconcileSpawnOnEventChange(input SpawnReconcileInput) (SpawnReconcileResult, error) {
	if err := input.Record.Validate(); err != nil {
		return SpawnReconcileResult{}, err
	}
	record := input.Record.Clone()
	originSpace := spawnRecordOriginSpace(record)
	triggerStatus, triggerRoots := evaluateTriggerEventStatus(record, input.Facts, input.EventFactPredicate, input.EventFactArgs, originSpace)
	reasons := make([]string, 0)
	if triggerStatus != StatusSupported {
		reasons = append(reasons, "TRIGGER_EVENT_"+string(triggerStatus))
	}
	roleStatuses, changedTargets, roleReasons := evaluateSpawnRoleBindings(record, input.Facts, triggerRoots, originSpace)
	reasons = append(reasons, roleReasons...)

	basisStatus := SpawnBasisValid
	basisValid := true
	autoAdvancePaused := false
	pauseReason := ""
	var independentIDs []string

	if len(reasons) > 0 {
		independentIDs = findIndependentSupportingBases(record, input.Facts, input.IndependentBases, triggerRoots, originSpace)
		if len(independentIDs) > 0 {
			basisStatus = SpawnBasisSupportedByOtherBasis
		} else {
			basisStatus = SpawnBasisNeedsVerification
			basisValid = false
			autoAdvancePaused = true
			pauseReason = strings.Join(reasons, "; ")
		}
	}

	currentStates, evalResult, err := recomputeReconciledStates(input, record, autoAdvancePaused)
	if err != nil {
		return SpawnReconcileResult{}, err
	}

	return SpawnReconcileResult{
		SpawnRecord:              record,
		BasisStatus:              basisStatus,
		BasisValid:               basisValid,
		InvalidationReasons:      reasons,
		TriggerEventStatus:       triggerStatus,
		RoleBindingStatuses:      roleStatuses,
		ChangedRoleTargets:       changedTargets,
		IndependentSupportingIDs: independentIDs,
		AutoAdvancePaused:        autoAdvancePaused,
		PauseReason:              pauseReason,
		InstancePreserved:        true,
		PreservedManualRecords:   slices.Clone(input.ManualRecords),
		CurrentStates:            currentStates,
		RecomputedEval:           evalResult,
	}, nil
}

func spawnRecordOriginSpace(record SpawnRecord) string {
	if s := strings.TrimSpace(record.Origin.InstanceOwnerSpace); s != "" {
		return s
	}
	return strings.TrimSpace(record.Origin.DefinitionOriginSpace)
}

func evaluateTriggerEventStatus(
	record SpawnRecord,
	facts EvalSnapshot,
	overridePred string,
	overrideArgs []string,
	originSpace string,
) (EpistemicStatus, map[string]bool) {
	triggerRoots := make(map[string]bool)
	for _, root := range record.SupportingRootObsIDs {
		addQualifiedRoot(triggerRoots, root, originSpace)
	}
	for _, binding := range record.RoleBindings {
		for _, root := range binding.SupportingRootObsIDs {
			addQualifiedRoot(triggerRoots, root, originSpace)
		}
	}

	if pred := strings.TrimSpace(overridePred); pred != "" {
		args := overrideArgs
		if len(args) == 0 {
			args = []string{record.TriggerEventID}
		}
		fact, ok := facts.Facts[CanonicalFactKey(pred, args)]
		if !ok {
			return StatusUnknown, triggerRoots
		}
		for _, root := range fact.SupportingRootObsIDs {
			addQualifiedRoot(triggerRoots, root, originSpace)
		}
		return fact.Status, triggerRoots
	}

	if record.TriggerEventKind != "" {
		key := CanonicalFactKey("instance_of", []string{record.TriggerEventID, record.TriggerEventKind})
		if fact, ok := facts.Facts[key]; ok {
			for _, root := range fact.SupportingRootObsIDs {
				addQualifiedRoot(triggerRoots, root, originSpace)
			}
			return fact.Status, triggerRoots
		}
		return StatusUnknown, triggerRoots
	}

	return evaluateUntypedTriggerEventStatus(record.TriggerEventID, facts, triggerRoots, originSpace), triggerRoots
}

func evaluateUntypedTriggerEventStatus(
	triggerEventID string,
	facts EvalSnapshot,
	triggerRoots map[string]bool,
	originSpace string,
) EpistemicStatus {
	var supportedCount int
	var unsafeStatus EpistemicStatus
	for _, fact := range facts.Facts {
		if fact.Predicate != "instance_of" || len(fact.Args) != 2 || fact.Args[0] != triggerEventID {
			continue
		}
		for _, root := range fact.SupportingRootObsIDs {
			addQualifiedRoot(triggerRoots, root, originSpace)
		}
		if fact.Status == StatusSupported {
			supportedCount++
			continue
		}
		if unsafeStatus == "" || fact.Status == StatusContested || fact.Status == StatusRefuted {
			unsafeStatus = fact.Status
		}
	}
	// When TriggerEventKind is absent, do not substitute a new type if any
	// type assertion on the trigger event was withdrawn, refuted, or contested.
	if unsafeStatus != "" {
		return unsafeStatus
	}
	if supportedCount > 0 {
		return StatusSupported
	}
	return StatusUnknown
}

func evaluateSpawnRoleBindings(
	record SpawnRecord,
	facts EvalSnapshot,
	triggerRoots map[string]bool,
	originSpace string,
) (map[string]EpistemicStatus, map[string]string, []string) {
	if len(record.RoleBindings) == 0 {
		return nil, nil, nil
	}
	statuses := make(map[string]EpistemicStatus, len(record.RoleBindings))
	changed := make(map[string]string)
	reasons := make([]string, 0)

	for _, binding := range record.RoleBindings {
		key := CanonicalFactKey("role", []string{record.TriggerEventID, binding.RoleName, binding.TargetID})
		status := StatusUnknown
		if fact, ok := facts.Facts[key]; ok {
			status = fact.Status
			for _, root := range fact.SupportingRootObsIDs {
				addQualifiedRoot(triggerRoots, root, originSpace)
			}
		}
		statuses[binding.RoleName] = status
		if status == StatusSupported {
			continue
		}
		replacement := findSupportedReplacementRoleTarget(facts, record.TriggerEventID, binding.RoleName, binding.TargetID)
		if replacement != "" {
			changed[binding.RoleName] = replacement
			reasons = append(reasons, fmt.Sprintf("ROLE_BINDING_CHANGED:%s:%s->%s", binding.RoleName, binding.TargetID, replacement))
			continue
		}
		reasons = append(reasons, fmt.Sprintf("ROLE_BINDING_%s:%s", status, binding.RoleName))
	}
	if len(changed) == 0 {
		changed = nil
	}
	return statuses, changed, reasons
}

func findSupportedReplacementRoleTarget(facts EvalSnapshot, eventID, roleName, originalTarget string) string {
	candidates := make([]string, 0)
	for _, fact := range facts.Facts {
		if fact.Predicate != "role" || len(fact.Args) != 3 {
			continue
		}
		if fact.Args[0] != eventID || fact.Args[1] != roleName || fact.Args[2] == originalTarget {
			continue
		}
		if fact.Status == StatusSupported {
			candidates = append(candidates, fact.Args[2])
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	slices.Sort(candidates)
	return candidates[0]
}

func findIndependentSupportingBases(
	record SpawnRecord,
	facts EvalSnapshot,
	explicit []IndependentBasisRef,
	triggerRoots map[string]bool,
	originSpace string,
) []string {
	found := make(map[string]bool)
	for _, ref := range explicit {
		if id, ok := verifyExplicitIndependentBasis(record, facts, ref, triggerRoots, originSpace); ok {
			found[id] = true
		}
	}
	for _, fact := range facts.Facts {
		if fact.Predicate != "part_of" || len(fact.Args) != 2 || fact.Args[1] != record.InstanceID {
			continue
		}
		otherEventID := fact.Args[0]
		if otherEventID == "" || otherEventID == record.TriggerEventID {
			continue
		}
		if fact.Status != StatusSupported || !hasIndependentRoot(fact.SupportingRootObsIDs, triggerRoots, originSpace) {
			continue
		}
		if !eventHasSupportedOccurrence(facts, otherEventID, triggerRoots, originSpace) {
			continue
		}
		found[otherEventID] = true
	}
	if len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for id := range found {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func verifyExplicitIndependentBasis(
	record SpawnRecord,
	facts EvalSnapshot,
	ref IndependentBasisRef,
	triggerRoots map[string]bool,
	originSpace string,
) (string, bool) {
	if ref.EventID != "" && ref.EventID == record.TriggerEventID {
		return "", false
	}
	basisID := strings.TrimSpace(ref.BasisID)
	if basisID == "" {
		basisID = strings.TrimSpace(ref.EventID)
	}
	if pred := strings.TrimSpace(ref.Predicate); pred != "" {
		return verifyExplicitPredicateBasis(record, facts, ref, pred, basisID, triggerRoots, originSpace)
	}
	if ref.EventID == "" {
		return "", false
	}
	if !eventAssociatedWithInstance(facts, ref.EventID, record.InstanceID, triggerRoots, originSpace) {
		return "", false
	}
	if !eventHasSupportedOccurrence(facts, ref.EventID, triggerRoots, originSpace) {
		return "", false
	}
	return basisID, true
}

func verifyExplicitPredicateBasis(
	record SpawnRecord,
	facts EvalSnapshot,
	ref IndependentBasisRef,
	pred, basisID string,
	triggerRoots map[string]bool,
	originSpace string,
) (string, bool) {
	fact, ok := facts.Facts[CanonicalFactKey(pred, ref.Args)]
	if !ok || fact.Status != StatusSupported || !hasIndependentRoot(fact.SupportingRootObsIDs, triggerRoots, originSpace) {
		return "", false
	}
	if pred == "part_of" {
		if len(fact.Args) != 2 || fact.Args[1] != record.InstanceID {
			return "", false
		}
		evID := fact.Args[0]
		if evID == "" || evID == record.TriggerEventID {
			return "", false
		}
		if !eventHasSupportedOccurrence(facts, evID, triggerRoots, originSpace) {
			return "", false
		}
		if basisID == "" {
			basisID = evID
		}
		return basisID, true
	}
	associated := slices.Contains(fact.Args, record.InstanceID)
	if !associated {
		if ref.EventID == "" || !eventAssociatedWithInstance(facts, ref.EventID, record.InstanceID, triggerRoots, originSpace) {
			return "", false
		}
		if !eventHasSupportedOccurrence(facts, ref.EventID, triggerRoots, originSpace) {
			return "", false
		}
	}
	if basisID == "" {
		basisID = fact.FactKey
	}
	return basisID, true
}

func eventAssociatedWithInstance(
	facts EvalSnapshot,
	eventID, instanceID string,
	triggerRoots map[string]bool,
	originSpace string,
) bool {
	partFact, ok := facts.Facts[CanonicalFactKey("part_of", []string{eventID, instanceID})]
	return ok && partFact.Status == StatusSupported && hasIndependentRoot(partFact.SupportingRootObsIDs, triggerRoots, originSpace)
}

func eventHasSupportedOccurrence(
	facts EvalSnapshot,
	eventID string,
	triggerRoots map[string]bool,
	originSpace string,
) bool {
	for _, fact := range facts.Facts {
		if fact.Predicate != "instance_of" || len(fact.Args) != 2 || fact.Args[0] != eventID {
			continue
		}
		if fact.Status == StatusSupported && hasIndependentRoot(fact.SupportingRootObsIDs, triggerRoots, originSpace) {
			return true
		}
	}
	return false
}

func hasIndependentRoot(roots []string, triggerRoots map[string]bool, defaultSpace string) bool {
	if len(roots) == 0 {
		return false
	}
	for _, root := range roots {
		qualified := qualifyObsRootID(root, defaultSpace)
		if qualified != "" && !triggerRoots[qualified] {
			return true
		}
	}
	return false
}

func addQualifiedRoot(dst map[string]bool, raw, defaultSpace string) {
	if qualified := qualifyObsRootID(raw, defaultSpace); qualified != "" {
		dst[qualified] = true
	}
}

func qualifyObsRootID(raw, defaultSpace string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.ContainsRune(trimmed, 0) {
		return trimmed
	}
	space := strings.TrimSpace(defaultSpace)
	if space != "" {
		return space + "\x00" + trimmed
	}
	return trimmed
}

func recomputeReconciledStates(
	input SpawnReconcileInput,
	record SpawnRecord,
	autoAdvancePaused bool,
) (map[string]string, *ProcessEvalResult, error) {
	states := make(map[string]string)
	if len(input.InitialStates) > 0 {
		maps.Copy(states, input.InitialStates)
	}
	dim := strings.TrimSpace(input.Dimension)
	if dim == "" {
		dim = "state"
	}
	if states[dim] == "" && record.InitStateID != "" {
		states[dim] = record.InitStateID
	}
	if len(input.Transitions) == 0 {
		return states, nil, nil
	}
	coverage := input.Coverage
	if !coverage.Complete && coverage.Reason == "" && coverage.Outcome == "" {
		coverage = CompleteInputCoverage()
	}
	evalRes, err := EvaluateProcess(ProcessEvalInput{
		Manifest: input.Manifest,
		Facts:    input.Facts,
		PartOf:   input.PartOf,
		Coverage: coverage,
		Instances: []ProcessInstance{{
			ID:     record.InstanceID,
			States: maps.Clone(states),
		}},
		Events:           input.Events,
		Transitions:      input.Transitions,
		PerspectiveID:    input.PerspectiveID,
		StaticExclusions: input.StaticExclusions,
	})
	if err != nil {
		return nil, nil, err
	}
	if !autoAdvancePaused {
		for _, proj := range evalRes.Projections {
			if proj.InstanceID == record.InstanceID && proj.NextStateID != "" {
				targetDim := proj.Dimension
				if targetDim == "" {
					targetDim = dim
				}
				states[targetDim] = proj.NextStateID
			}
		}
	}
	return states, &evalRes, nil
}

func cloneSpawnRoleBindingsSlice(in []SpawnRoleBinding) []SpawnRoleBinding {
	if len(in) == 0 {
		return nil
	}
	out := make([]SpawnRoleBinding, len(in))
	for i, rb := range in {
		rb.SupportingRootObsIDs = slices.Clone(rb.SupportingRootObsIDs)
		out[i] = rb
	}
	return out
}
