package domain

import (
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// ErrReplaySpawnSideEffectForbidden signals that a historical replay attempted
// to trigger automatic process instance creation, violating the strict
// read-only zero-spawn-side-effect invariant.
var ErrReplaySpawnSideEffectForbidden = errors.New("domain: historical replay is strictly read-only and must not trigger spawn side effects")

type ReplayReport struct {
	MaskAfterSeq            uint64                      `json:"mask_after_seq"`
	BaselineFactCount       int                         `json:"baseline_fact_count"`
	CandidateFactCount      int                         `json:"candidate_fact_count"`
	NewlyDerivedFacts       []string                    `json:"newly_derived_facts,omitempty"`
	RuleFireCount           uint64                      `json:"rule_fire_count"`
	EffectiveAt             *time.Time                  `json:"effective_at,omitempty"`
	KnownAt                 *time.Time                  `json:"known_at,omitempty"`
	VerifiedSnapshotID      string                      `json:"verified_snapshot_id,omitempty"`
	SemanticManifestVersion uint64                      `json:"semantic_manifest_version,omitempty"`
	SemanticDigest          string                      `json:"semantic_digest,omitempty"`
	Coverage                *CoverageProof              `json:"coverage,omitempty"`
	SnapshotMetadata        *BitemporalSnapshotMetadata `json:"snapshot_metadata,omitempty"`
	SpawnRecord             *SpawnRecord                `json:"spawn_record,omitempty"`
	SpawnBasisStatus        SpawnBasisStatus            `json:"spawn_basis_status,omitempty"`
	SpawnSideEffectsCount   int                         `json:"spawn_side_effects_count"`
}

// SpawnSideEffectObserver is an optional read-only spy seam passed to
// ReplayProcessReadOnly to verify that zero automatic spawn side effects
// occur during historical replay.
type SpawnSideEffectObserver interface {
	SpawnAttemptCount() int
}

// ProcessReadOnlyReplayInput extends ProcessReplayInput with an optional
// immutable SpawnRecord, independent manual records, and independent basis
// references so bitemporal replay can reconstruct historical spawn
// explanations and basis validity strictly read-only.
type ProcessReadOnlyReplayInput struct {
	ProcessReplayInput
	SpawnRecord        *SpawnRecord
	ManualRecords      []ManualProcessRecord
	IndependentBases   []IndependentBasisRef
	EventFactPredicate string
	EventFactArgs      []string
	SideEffectObserver SpawnSideEffectObserver
}

// ProcessReadOnlyReplayResult pairs the deterministic ReplayProcess output
// with the immutable SpawnRecord explanation, cut-evaluated SpawnBasisStatus,
// preserved manual records, and an explicit read-only zero-side-effect proof.
type ProcessReadOnlyReplayResult struct {
	ProcessEvalResult
	ReadOnly               bool                  `json:"read_only"`
	SpawnSideEffectsCount  int                   `json:"spawn_side_effects_count"`
	SpawnRecord            *SpawnRecord          `json:"spawn_record,omitempty"`
	SpawnBasisStatus       SpawnBasisStatus      `json:"spawn_basis_status,omitempty"`
	SpawnReconciliation    *SpawnReconcileResult `json:"spawn_reconciliation,omitempty"`
	PreservedManualRecords []ManualProcessRecord `json:"preserved_manual_records"`
}

// AttachSpawnExplanation attaches a cloned immutable SpawnRecord and its
// evaluated SpawnBasisStatus to a ReplayReport while preserving the zero
// spawn-side-effect count.
func AttachSpawnExplanation(report *ReplayReport, record *SpawnRecord, status SpawnBasisStatus) {
	if report == nil {
		return
	}
	if record != nil {
		cloned := record.Clone()
		report.SpawnRecord = &cloned
	} else {
		report.SpawnRecord = nil
	}
	report.SpawnBasisStatus = status
	report.SpawnSideEffectsCount = 0
}

// ReplayProcessReadOnly executes a strictly read-only bitemporal process
// replay that reconstructs the historical SpawnRecord explanation, the
// SpawnBasisStatus at the requested (effective_at, known_at) cut, and the
// recomputed business transitions without ever executing automatic spawn side
// effects.
func ReplayProcessReadOnly(input ProcessReadOnlyReplayInput) (ProcessReadOnlyReplayResult, error) {
	beforeAttempts := 0
	if input.SideEffectObserver != nil {
		beforeAttempts = input.SideEffectObserver.SpawnAttemptCount()
	}
	cut := input.Cut
	if input.Snapshot != nil && cut.KnownAt.IsZero() {
		cut.KnownAt = input.Snapshot.KnownAt
	}
	replayIn := input.ProcessReplayInput
	var spawnRec *SpawnReconcileResult
	blockedEventID := ""
	blockedInstanceID := ""
	if input.SpawnRecord != nil {
		if err := input.SpawnRecord.Validate(); err != nil {
			return ProcessReadOnlyReplayResult{}, err
		}
		if spawnRecordVisibleAtCut(*input.SpawnRecord, cut, input.Snapshot) {
			rec, err := reconcileSpawnAtReplayCut(input, cut)
			if err != nil {
				return ProcessReadOnlyReplayResult{}, err
			}
			spawnRec = &rec
			if len(rec.InvalidationReasons) > 0 {
				blockedEventID = rec.SpawnRecord.TriggerEventID
				blockedInstanceID = rec.SpawnRecord.InstanceID
			}
		}
	}
	var evalRes ProcessEvalResult
	var err error
	if blockedEventID != "" && blockedInstanceID != "" {
		evalRes, err = replayProcessBlockingEventInstance(replayIn, blockedEventID, blockedInstanceID)
	} else {
		evalRes, err = ReplayProcess(replayIn)
	}
	if err != nil {
		return ProcessReadOnlyReplayResult{}, err
	}
	out := ProcessReadOnlyReplayResult{
		ProcessEvalResult:      evalRes,
		ReadOnly:               true,
		SpawnSideEffectsCount:  0,
		PreservedManualRecords: slices.Clone(input.ManualRecords),
	}
	if spawnRec != nil {
		cloned := spawnRec.SpawnRecord.Clone()
		out.SpawnRecord = &cloned
		out.SpawnBasisStatus = spawnRec.BasisStatus
		out.SpawnReconciliation = spawnRec
	}
	if input.SideEffectObserver != nil && input.SideEffectObserver.SpawnAttemptCount() != beforeAttempts {
		return ProcessReadOnlyReplayResult{}, ErrReplaySpawnSideEffectForbidden
	}
	return out, nil
}

func spawnRecordVisibleAtCut(record SpawnRecord, cut BitemporalCut, snapshot *VerifiedSnapshot) bool {
	if !record.RecordedAt.IsZero() && !cut.KnownAt.IsZero() && cut.KnownAt.Before(record.RecordedAt) {
		return false
	}
	if snapshot != nil && record.RecordedSeq > 0 {
		space := spawnRecordOriginSpace(record)
		if space != "" && !snapshotAllowsRecord(snapshot, space, record.RecordedSeq) {
			return false
		}
	}
	return true
}

// replayProcessBlockingEventInstance runs the ordered replay projection while
// preserving explicit PartOf ownership and suppressing only the invalidated
// (eventID, instanceID) pair before state advancement so the event is never
// reassigned to another instance via unowned fallback.
func replayProcessBlockingEventInstance(
	input ProcessReplayInput,
	blockedEventID, blockedInstanceID string,
) (ProcessEvalResult, error) {
	cut := input.Cut
	if err := validateBitemporalCut(cut); err != nil {
		return ProcessEvalResult{}, err
	}
	if err := validateReplaySnapshot(input, &cut); err != nil {
		return ProcessEvalResult{}, err
	}
	transitions, err := validateFrozenTransitions(input.Manifest, input.Transitions)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	input.Transitions = transitions
	directorySeqs := eventDirectorySequences(input.Ledger)
	events, err := dedupeReplayEvents(input.Events)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	if blockedTriggerOnlyAffectsBlockedInstance(input, blockedEventID, blockedInstanceID) {
		filtered := make([]ProcessEvent, 0, len(events))
		for _, ev := range events {
			if ev.ID == blockedEventID {
				continue
			}
			filtered = append(filtered, ev)
		}
		events = filtered
	}
	suppliedEventTimes, err := indexProcessEventTimes(input.EventTimes)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	ledger, err := filterLedgerBySnapshot(input.Ledger, input.Snapshot)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	events, err = filterReplayEventsBySnapshot(events, input.Snapshot, directorySeqs, input.Transitions, suppliedEventTimes)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	knowledgeFacts, err := resolveReplayFacts(input, ledger, cut)
	if err != nil {
		return ProcessEvalResult{}, err
	}
	ordered, err := resolveOrderedReplayEvents(events, input.EventTimes, knowledgeFacts, cut, input.EvalOptions.AsOfSeq, eventSequences(ledger))
	if err != nil {
		return ProcessEvalResult{}, err
	}
	return evaluateReplayEventsBlockingPair(input, ledger, ordered, cut, effectiveReplayCoverage(input), blockedEventID, blockedInstanceID)
}

func blockedTriggerOnlyAffectsBlockedInstance(input ProcessReplayInput, blockedEventID, blockedInstanceID string) bool {
	if len(input.Instances) == 0 {
		return true
	}
	if len(input.Instances) == 1 && input.Instances[0].ID == blockedInstanceID {
		return true
	}
	otherInstances := make(map[string]bool, len(input.Instances))
	for _, inst := range input.Instances {
		if inst.ID != blockedInstanceID {
			otherInstances[inst.ID] = true
		}
	}
	ownedByBlocked := false
	for _, edge := range input.PartOf.DirectEdges() {
		if input.PerspectiveID != "" && edge.PerspectiveID != "" && edge.PerspectiveID != input.PerspectiveID {
			continue
		}
		if edge.ChildID != blockedEventID {
			continue
		}
		if otherInstances[edge.ParentID] {
			return false
		}
		if edge.ParentID == blockedInstanceID {
			ownedByBlocked = true
		}
	}
	return ownedByBlocked
}

func evaluateReplayEventsBlockingPair(
	input ProcessReplayInput,
	ledger SpaceLedger,
	ordered []resolvedReplayEvent,
	cut BitemporalCut,
	coverage InputCoverage,
	blockedEventID, blockedInstanceID string,
) (ProcessEvalResult, error) {
	instances := cloneReplayInstances(input.Instances)
	result := ProcessEvalResult{GuardTruth: make(map[string]GuardTruth)}
	projections := make(map[string]TransitionProjection)
	held := make(map[string]bool)
	disputed := make(map[string]bool)
	for _, resolved := range ordered {
		steps, err := evaluateReplayEventSteps(input, ledger, resolved, cut, coverage, instances)
		if err != nil {
			return ProcessEvalResult{}, err
		}
		step := mergeReplayEventSteps(steps)
		mergeReplayStepDiagnostics(&result, step, held, disputed)
		for _, projection := range step.Projections {
			if projection.EventID == blockedEventID && projection.InstanceID == blockedInstanceID {
				continue
			}
			key := projection.DedupKey()
			if existing, ok := projections[key]; ok {
				existing.SupportingClaimIDs = mergeReplayStrings(existing.SupportingClaimIDs, projection.SupportingClaimIDs)
				projections[key] = existing
			} else {
				projections[key] = projection
			}
			updateReplayInstanceStates(instances, projection.InstanceID, projection.Dimension, projection.NextStateID)
		}
	}
	keys := make([]string, 0, len(projections))
	for key := range projections {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		result.Projections = append(result.Projections, projections[key])
	}
	result.HeldCandidates = sortedReplaySet(held)
	result.DisputedRootObsIDs = sortedReplaySet(disputed)
	return result, nil
}

func mergeReplayStepDiagnostics(
	result *ProcessEvalResult,
	step ProcessEvalResult,
	held, disputed map[string]bool,
) {
	for id, truth := range step.GuardTruth {
		result.GuardTruth[id] = truth
	}
	for _, id := range step.HeldCandidates {
		held[id] = true
	}
	for _, id := range step.DisputedRootObsIDs {
		disputed[id] = true
	}
	if step.Conflict {
		result.Conflict = true
	}
	if len(result.ConfirmedFacts) == 0 {
		result.ConfirmedFacts = step.ConfirmedFacts
	}
}

func reconcileSpawnAtReplayCut(input ProcessReadOnlyReplayInput, cut BitemporalCut) (SpawnReconcileResult, error) {
	ledger, err := filterLedgerBySnapshot(input.Ledger, input.Snapshot)
	if err != nil {
		return SpawnReconcileResult{}, err
	}
	basisCut := cut
	if !cut.EffectiveAt.IsZero() {
		basisCut = BitemporalCut{
			EffectiveTo: cut.EffectiveAt,
			KnownAt:     cut.KnownAt,
		}
	}
	filtered, err := FilterLedgerBitemporal(ledger, basisCut, input.LedgerRecords)
	if err != nil {
		return SpawnReconcileResult{}, err
	}
	facts, err := EvaluateSpace(input.Ontology, input.Baseline, filtered, input.EvalOptions)
	if err != nil {
		return SpawnReconcileResult{}, err
	}
	knowledgeFacts, err := resolveReplayFacts(input.ProcessReplayInput, ledger, cut)
	if err != nil {
		return SpawnReconcileResult{}, err
	}
	excludedEvents, err := excludedBasisEventsAtCut(input, knowledgeFacts, facts, cut)
	if err != nil {
		return SpawnReconcileResult{}, err
	}
	if len(excludedEvents) > 0 {
		facts = pruneExcludedEventsFromSnapshot(facts, excludedEvents)
	}
	return ReconcileSpawnOnEventChange(SpawnReconcileInput{
		Record:             *input.SpawnRecord,
		Facts:              facts,
		Manifest:           input.Manifest,
		ManualRecords:      input.ManualRecords,
		IndependentBases:   input.IndependentBases,
		EventFactPredicate: input.EventFactPredicate,
		EventFactArgs:      input.EventFactArgs,
	})
}

func excludedBasisEventsAtCut(
	input ProcessReadOnlyReplayInput,
	knowledgeFacts, facts EvalSnapshot,
	cut BitemporalCut,
) (map[string]bool, error) {
	supplied, err := indexProcessEventTimes(input.EventTimes)
	if err != nil {
		return nil, err
	}
	replayEvents := make(map[string]bool, len(input.Events))
	for _, ev := range input.Events {
		if ev.ID != "" {
			replayEvents[ev.ID] = true
		}
	}
	candidates := collectBasisCandidateEventIDs(input, facts, supplied)
	excluded := make(map[string]bool)
	for _, eventID := range slices.Sorted(maps.Keys(candidates)) {
		if input.SpawnRecord != nil && eventID == input.SpawnRecord.TriggerEventID {
			continue
		}
		et, hasSupplied := supplied[eventID]
		if hasSupplied && input.Snapshot != nil &&
			!et.KnownAt.IsZero() && !input.Snapshot.KnownAt.IsZero() && input.Snapshot.KnownAt.Before(et.KnownAt) {
			excluded[eventID] = true
			continue
		}
		hasEvidence, err := effectiveAtEvidencePresent(knowledgeFacts, eventID)
		if err != nil {
			return nil, err
		}
		if !hasSupplied && !hasEvidence && !replayEvents[eventID] {
			continue
		}
		_, included, err := resolveReplayEvent(ProcessEvent{ID: eventID}, supplied, knowledgeFacts, cut)
		if err != nil {
			return nil, err
		}
		if !included {
			excluded[eventID] = true
		}
	}
	return excluded, nil
}

func collectBasisCandidateEventIDs(
	input ProcessReadOnlyReplayInput,
	facts EvalSnapshot,
	supplied map[string]ProcessEventTime,
) map[string]bool {
	candidates := make(map[string]bool, len(supplied)+len(input.Events))
	for id := range supplied {
		candidates[id] = true
	}
	for _, ev := range input.Events {
		if ev.ID != "" {
			candidates[ev.ID] = true
		}
	}
	for _, ref := range input.IndependentBases {
		if ref.EventID != "" {
			candidates[ref.EventID] = true
		}
	}
	for _, fact := range facts.Facts {
		if (fact.Predicate == "part_of" || fact.Predicate == "instance_of") && len(fact.Args) == 2 && fact.Args[0] != "" {
			candidates[fact.Args[0]] = true
		}
	}
	return candidates
}

func pruneExcludedEventsFromSnapshot(facts EvalSnapshot, excluded map[string]bool) EvalSnapshot {
	pruned := facts
	pruned.Facts = make(map[string]GroundedFact, len(facts.Facts))
	for k, fact := range facts.Facts {
		drop := false
		for _, arg := range fact.Args {
			if excluded[arg] {
				drop = true
				break
			}
		}
		if !drop {
			pruned.Facts[k] = fact
		}
	}
	return pruned
}

// BitemporalSnapshotMetadata freezes the replay metadata used when a report is
// bound to a verified snapshot and an explicit effective/known time cut.
type BitemporalSnapshotMetadata struct {
	EffectiveAt        *time.Time        `json:"effective_at,omitempty"`
	KnownAt            *time.Time        `json:"known_at,omitempty"`
	VerifiedSnapshotID string            `json:"verified_snapshot_id,omitempty"`
	VersionVector      map[string]uint64 `json:"version_vector,omitempty"`
	TimeMapping        map[string]uint64 `json:"time_mapping,omitempty"`
	Coverage           *CoverageProof    `json:"coverage,omitempty"`
}

func cloneEffectiveOntology(onto EffectiveOntology) EffectiveOntology {
	out := EffectiveOntology{
		Terms:      make(map[string]TermDef, len(onto.Terms)),
		Rules:      make(map[string]RuleDef, len(onto.Rules)),
		Principles: make(map[string]PrincipleCard, len(onto.Principles)),
	}
	for name, term := range onto.Terms {
		out.Terms[name] = cloneTermDef(term)
	}
	for id, rule := range onto.Rules {
		out.Rules[id] = cloneRuleDef(rule)
	}
	for id, card := range onto.Principles {
		out.Principles[id] = clonePrincipleCard(card)
	}
	return out
}

func ReplayCandidateRule(
	onto EffectiveOntology,
	baseline []BaselineFact,
	ledger SpaceLedger,
	candidate RuleDef,
	maskAfterSeq uint64,
) (ReplayReport, EvalSnapshot, error) {
	existing := sortedExistingRules(onto.Rules, candidate.ID)
	headPred, headArity, err := ValidateMangleRuleClause(candidate.MangleClause, onto.Terms, existing)
	if err != nil {
		return ReplayReport{}, EvalSnapshot{}, err
	}
	candidate.HeadPredicate = headPred
	candidate.HeadArity = headArity
	if candidate.Lifecycle == "" {
		candidate.Lifecycle = LifecycleActive
	}
	if strings.TrimSpace(candidate.ID) == "" {
		candidate.ID = "candidate"
	}
	baseSnap, err := EvaluateSpace(onto, baseline, ledger, EvalOptions{AsOfSeq: maskAfterSeq})
	if err != nil {
		return ReplayReport{}, EvalSnapshot{}, err
	}
	candidateOnto := cloneEffectiveOntology(onto)
	candidateOnto.Rules[candidate.ID] = cloneRuleDef(candidate)
	candSnap, err := EvaluateSpace(candidateOnto, baseline, ledger, EvalOptions{AsOfSeq: maskAfterSeq})
	if err != nil {
		return ReplayReport{}, EvalSnapshot{}, err
	}
	newly := computeNewlyDerivedFacts(baseSnap, candSnap)
	report := ReplayReport{
		MaskAfterSeq:       maskAfterSeq,
		BaselineFactCount:  len(baseSnap.Facts),
		CandidateFactCount: len(candSnap.Facts),
		NewlyDerivedFacts:  newly,
		RuleFireCount:      candSnap.RuleHitCounts[candidate.ID],
	}
	return report, candSnap, nil
}

func computeNewlyDerivedFacts(base, candidate EvalSnapshot) []string {
	newly := make([]string, 0)
	for key, fact := range candidate.Facts {
		if fact.Status != StatusSupported && fact.Status != StatusContested {
			continue
		}
		if baseFact, ok := base.Facts[key]; ok {
			if baseFact.Status == StatusSupported || baseFact.Status == StatusContested {
				continue
			}
		}
		newly = append(newly, key)
	}
	slices.Sort(newly)
	if len(newly) == 0 {
		return nil
	}
	return newly
}
