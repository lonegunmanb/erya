package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/space"
	domaincore "github.com/lonegunmanb/erya/internal/domain"
)

// SpawnBusinessIndexKey encodes the active business-key uniqueness tuple
// (stable_space_id, process_def_id, normalized_business_key) losslessly using
// strconv.Quote so arbitrary delimiters or UTF-8 characters can never collide.
func SpawnBusinessIndexKey(stableSpaceID, processDefID, normalizedBusinessKey string) string {
	return "sbiz:" + strconv.Quote(stableSpaceID) + "|" + strconv.Quote(processDefID) + "|" + strconv.Quote(normalizedBusinessKey)
}

// SpawnReceiptIndexKey encodes the event-trigger idempotency tuple
// (process_def_id, spawn_rule_id, trigger_event_id) losslessly using
// strconv.Quote so arbitrary delimiters or UTF-8 characters can never collide.
func SpawnReceiptIndexKey(processDefID, spawnRuleID, triggerEventID string) string {
	return "srcpt:" + strconv.Quote(processDefID) + "|" + strconv.Quote(spawnRuleID) + "|" + strconv.Quote(triggerEventID)
}

// ComputeSpawnOperationID deterministically derives an operation_id from the
// full spawn reservation tuple without relying on wall-clock time or randomness.
func ComputeSpawnOperationID(
	stableSpaceID, processDefID, spawnRuleID, triggerEventID, normalizedBusinessKey string,
) string {
	payload := "erya.spawn.op.v1|" +
		strconv.Quote(stableSpaceID) + "|" +
		strconv.Quote(processDefID) + "|" +
		strconv.Quote(spawnRuleID) + "|" +
		strconv.Quote(triggerEventID) + "|" +
		strconv.Quote(normalizedBusinessKey)
	sum := sha256.Sum256([]byte(payload))
	return "spawnop:" + hex.EncodeToString(sum[:16])
}

// ComputeReservedInstanceID deterministically derives a canonical 128-bit
// obj:<base32> process_instance object ID from the deterministic operation_id.
func ComputeReservedInstanceID(operationID string) string {
	sum := sha256.Sum256([]byte("erya.spawn.inst.v1|" + strconv.Quote(operationID)))
	var entropy [16]byte
	copy(entropy[:], sum[:16])
	return domaincore.FormatObjectIDFromEntropy(entropy)
}

func validateRequiredSpawnField(name, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: %s is required", domaincore.ErrInvalidInput, name)
	}
	return trimmed, nil
}

func resolveSpawnStableSpaceID(dom space.SpaceDomain, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = strings.TrimSpace(dom.State.SpacePath)
	}
	if trimmed == "" {
		return "", fmt.Errorf("%w: stable_space_id is required", domaincore.ErrInvalidInput)
	}
	if strings.HasPrefix(trimmed, "/") {
		norm, err := domaincore.NormalizeSpacePath(trimmed)
		if err != nil {
			return "", err
		}
		trimmed = norm
	}
	if dom.State.SpacePath != "" && dom.State.SpacePath != trimmed {
		return "", fmt.Errorf("%w: stable_space_id %q does not match owning space %q", domaincore.ErrInvalidInput, trimmed, dom.State.SpacePath)
	}
	return trimmed, nil
}

func normalizeOptionalSpawnSpaceID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.HasPrefix(trimmed, "/") {
		return domaincore.NormalizeSpacePath(trimmed)
	}
	return trimmed, nil
}

func normalizeRootObsIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("%w: supporting_root_obs_ids must not contain blank entries", domaincore.ErrInvalidInput)
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	slices.Sort(out)
	return out, nil
}

func cloneSpawnRoleBindings(in []domaincore.SpawnRoleBinding) ([]domaincore.SpawnRoleBinding, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]domaincore.SpawnRoleBinding, len(in))
	for i, b := range in {
		if strings.TrimSpace(b.RoleName) == "" || strings.TrimSpace(b.TargetID) == "" {
			return nil, fmt.Errorf("%w: role_bindings[%d] requires role_name and target_id", domaincore.ErrInvalidInput, i)
		}
		roots, err := normalizeRootObsIDs(b.SupportingRootObsIDs)
		if err != nil {
			return nil, err
		}
		b.RoleName = strings.TrimSpace(b.RoleName)
		b.TargetID = strings.TrimSpace(b.TargetID)
		b.SourceEventID = strings.TrimSpace(b.SourceEventID)
		b.SupportingRootObsIDs = roots
		out[i] = b
	}
	return out, nil
}

func nextSpawnSequence(dom space.SpaceDomain) uint64 {
	assigned := nextActorSequence(dom.State)
	bump := func(seq uint64) {
		if seq >= assigned {
			assigned = seq + 1
		}
	}
	for _, res := range dom.SpawnReservations {
		bump(res.ReservedSeq)
		bump(res.ActivatedSeq)
		bump(res.TerminatedSeq)
		bump(res.ReleasedSeq)
	}
	for _, rcpt := range dom.SpawnReceipts {
		bump(rcpt.RecordedSeq)
	}
	return assigned
}

type validatedReserveSpawn struct {
	stableSpaceID string
	processDefID  string
	spawnRuleID   string
	triggerEvtID  string
	businessKey   string
	manifestDig   string
	initStateID   string
	instanceID    string
	rootObsIDs    []string
	roleBindings  []domaincore.SpawnRoleBinding
}

func validateReserveSpawnReq(dom space.SpaceDomain, req space.ReserveProcessSpawnReq) (validatedReserveSpawn, error) {
	spaceID, err := resolveSpawnStableSpaceID(dom, req.StableSpaceID)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	processDefID, err := validateRequiredSpawnField("process_def_id", req.ProcessDefID)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	spawnRuleID, err := validateRequiredSpawnField("spawn_rule_id", req.SpawnRuleID)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	triggerEvtID, err := validateRequiredSpawnField("trigger_event_id", req.TriggerEventID)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	businessKey, err := validateRequiredSpawnField("normalized_business_key", req.NormalizedBusinessKey)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	manifestDig, err := validateRequiredSpawnField("manifest_digest", req.ManifestDigest)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	roots, err := normalizeRootObsIDs(req.SupportingRootObsIDs)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	bindings, err := cloneSpawnRoleBindings(req.RoleBindings)
	if err != nil {
		return validatedReserveSpawn{}, err
	}
	return validatedReserveSpawn{
		stableSpaceID: spaceID,
		processDefID:  processDefID,
		spawnRuleID:   spawnRuleID,
		triggerEvtID:  triggerEvtID,
		businessKey:   businessKey,
		manifestDig:   manifestDig,
		initStateID:   strings.TrimSpace(req.InitStateID),
		instanceID:    strings.TrimSpace(req.ReservedInstanceID),
		rootObsIDs:    roots,
		roleBindings:  bindings,
	}, nil
}

func reserveProcessSpawnPure(
	dom space.SpaceDomain,
	req space.ReserveProcessSpawnReq,
) (space.SpaceDomain, *space.ReserveProcessSpawnResp, error) {
	v, err := validateReserveSpawnReq(dom, req)
	if err != nil {
		return dom, nil, err
	}
	receiptKey := SpawnReceiptIndexKey(v.processDefID, v.spawnRuleID, v.triggerEvtID)
	if receipt, exists := dom.SpawnReceipts[receiptKey]; exists {
		return handleSpawnReceiptHit(dom, receipt, v.stableSpaceID)
	}
	bizKey := SpawnBusinessIndexKey(v.stableSpaceID, v.processDefID, v.businessKey)
	if existingOpID, occupied := dom.ActiveSpawnByBusinessKey[bizKey]; occupied {
		return handleSpawnBusinessKeyHit(dom, existingOpID, receiptKey, v)
	}
	return createFreshSpawnReservation(dom, req.ProcessDefVersion, bizKey, receiptKey, v)
}

func handleSpawnReceiptHit(
	dom space.SpaceDomain,
	receipt space.SpawnTriggerReceipt,
	stableSpaceID string,
) (space.SpaceDomain, *space.ReserveProcessSpawnResp, error) {
	if receipt.StableSpaceID != stableSpaceID {
		return dom, nil, fmt.Errorf(
			"%w: trigger receipt for event %q belongs to space %q, not %q",
			domaincore.ErrInvalidInput, receipt.TriggerEventID, receipt.StableSpaceID, stableSpaceID,
		)
	}
	existing, ok := dom.SpawnReservations[receipt.OperationID]
	if !ok {
		return dom, nil, fmt.Errorf("%w: receipt references missing operation %q", space.ErrSpawnReservationNotFound, receipt.OperationID)
	}
	snap := existing.Clone()
	return dom, &space.ReserveProcessSpawnResp{
		Outcome:            space.SpawnReserveReceiptHit,
		Created:            false,
		Reused:             true,
		OperationID:        snap.OperationID,
		ReservedInstanceID: snap.ReservedInstanceID,
		Status:             snap.Status,
		Reservation:        snap,
	}, nil
}

func handleSpawnBusinessKeyHit(
	dom space.SpaceDomain,
	existingOpID string,
	receiptKey string,
	v validatedReserveSpawn,
) (space.SpaceDomain, *space.ReserveProcessSpawnResp, error) {
	existing, ok := dom.SpawnReservations[existingOpID]
	if !ok {
		return dom, nil, fmt.Errorf("%w: active business key references missing operation %q", space.ErrSpawnReservationNotFound, existingOpID)
	}
	if existing.Status != space.SpawnStatusPendingActivation && existing.Status != space.SpawnStatusActive {
		return dom, nil, fmt.Errorf(
			"%w: active business key points to non-active reservation %q in status %q",
			space.ErrInvalidSpawnTransition, existingOpID, existing.Status,
		)
	}
	nextDom := dom.Clone()
	if nextDom.SpawnReceipts == nil {
		nextDom.SpawnReceipts = make(map[string]space.SpawnTriggerReceipt)
	}
	seq := nextSpawnSequence(nextDom)
	nextDom.State.NextSeq = seq + 1
	nextDom.SpawnReceipts[receiptKey] = space.SpawnTriggerReceipt{
		StableSpaceID:         v.stableSpaceID,
		ProcessDefID:          v.processDefID,
		SpawnRuleID:           v.spawnRuleID,
		TriggerEventID:        v.triggerEvtID,
		NormalizedBusinessKey: v.businessKey,
		OperationID:           existing.OperationID,
		ReservedInstanceID:    existing.ReservedInstanceID,
		ReusedExisting:        true,
		RecordedSeq:           seq,
	}
	snap := existing.Clone()
	return nextDom, &space.ReserveProcessSpawnResp{
		Outcome:            space.SpawnReserveReusedActive,
		Created:            false,
		Reused:             true,
		OperationID:        snap.OperationID,
		ReservedInstanceID: snap.ReservedInstanceID,
		Status:             snap.Status,
		Reservation:        snap,
	}, nil
}

func deriveUniqueSpawnIDs(dom space.SpaceDomain, v validatedReserveSpawn) (string, string, error) {
	opID := ComputeSpawnOperationID(v.stableSpaceID, v.processDefID, v.spawnRuleID, v.triggerEvtID, v.businessKey)
	if existing, exists := dom.SpawnReservations[opID]; exists {
		return "", "", fmt.Errorf(
			"%w: operation_id %q already recorded in status %q",
			space.ErrInvalidSpawnTransition, opID, existing.Status,
		)
	}
	instanceID := ComputeReservedInstanceID(opID)
	if v.instanceID != "" && v.instanceID != instanceID {
		return "", "", fmt.Errorf(
			"%w: reserved_instance_id %q does not match derived canonical id %q",
			domaincore.ErrInvalidInput, v.instanceID, instanceID,
		)
	}
	for _, existingOp := range slices.Sorted(maps.Keys(dom.SpawnReservations)) {
		existingRes := dom.SpawnReservations[existingOp]
		if existingOp != opID && existingRes.ReservedInstanceID == instanceID {
			return "", "", fmt.Errorf(
				"%w: reserved_instance_id %q is already bound to operation %q",
				domaincore.ErrInvalidInput, instanceID, existingOp,
			)
		}
	}
	return opID, instanceID, nil
}

func createFreshSpawnReservation(
	dom space.SpaceDomain,
	processDefVersion uint64,
	bizKey string,
	receiptKey string,
	v validatedReserveSpawn,
) (space.SpaceDomain, *space.ReserveProcessSpawnResp, error) {
	opID, instanceID, err := deriveUniqueSpawnIDs(dom, v)
	if err != nil {
		return dom, nil, err
	}
	nextDom := dom.Clone()
	if nextDom.State.SpacePath == "" && strings.HasPrefix(v.stableSpaceID, "/") {
		initial, err := domaincore.NewSpaceState(v.stableSpaceID)
		if err != nil {
			return dom, nil, err
		}
		nextDom.State = initial
	}
	if nextDom.SpawnReservations == nil {
		nextDom.SpawnReservations = make(map[string]space.SpawnReservation)
	}
	if nextDom.ActiveSpawnByBusinessKey == nil {
		nextDom.ActiveSpawnByBusinessKey = make(map[string]string)
	}
	if nextDom.SpawnReceipts == nil {
		nextDom.SpawnReceipts = make(map[string]space.SpawnTriggerReceipt)
	}
	seq := nextSpawnSequence(nextDom)
	nextDom.State.NextSeq = seq + 1
	res := space.SpawnReservation{
		OperationID:           opID,
		ReservedInstanceID:    instanceID,
		StableSpaceID:         v.stableSpaceID,
		ProcessDefID:          v.processDefID,
		ProcessDefVersion:     processDefVersion,
		SpawnRuleID:           v.spawnRuleID,
		TriggerEventID:        v.triggerEvtID,
		NormalizedBusinessKey: v.businessKey,
		ManifestDigest:        v.manifestDig,
		InitStateID:           v.initStateID,
		SupportingRootObsIDs:  v.rootObsIDs,
		RoleBindings:          v.roleBindings,
		Status:                space.SpawnStatusPendingActivation,
		ReservedSeq:           seq,
	}
	nextDom.SpawnReservations[opID] = res
	nextDom.ActiveSpawnByBusinessKey[bizKey] = opID
	nextDom.SpawnReceipts[receiptKey] = space.SpawnTriggerReceipt{
		StableSpaceID:         v.stableSpaceID,
		ProcessDefID:          v.processDefID,
		SpawnRuleID:           v.spawnRuleID,
		TriggerEventID:        v.triggerEvtID,
		NormalizedBusinessKey: v.businessKey,
		OperationID:           opID,
		ReservedInstanceID:    instanceID,
		ReusedExisting:        false,
		RecordedSeq:           seq,
	}
	snap := res.Clone()
	return nextDom, &space.ReserveProcessSpawnResp{
		Outcome:            space.SpawnReserveReserved,
		Created:            true,
		Reused:             false,
		OperationID:        snap.OperationID,
		ReservedInstanceID: snap.ReservedInstanceID,
		Status:             snap.Status,
		Reservation:        snap,
	}, nil
}

func verifyReservationIdentity(res space.SpawnReservation, spaceID, instanceID string) error {
	if spaceID != "" && res.StableSpaceID != spaceID {
		return fmt.Errorf(
			"%w: reservation %q belongs to space %q, not %q",
			domaincore.ErrInvalidInput, res.OperationID, res.StableSpaceID, spaceID,
		)
	}
	if instanceID != "" && res.ReservedInstanceID != instanceID {
		return fmt.Errorf(
			"%w: reservation %q has instance_id %q, not %q",
			domaincore.ErrInvalidInput, res.OperationID, res.ReservedInstanceID, instanceID,
		)
	}
	return nil
}

func markProcessSpawnActivatedPure(
	dom space.SpaceDomain,
	req space.MarkProcessSpawnActivatedReq,
) (space.SpaceDomain, *space.MarkProcessSpawnActivatedResp, error) {
	opID, err := validateRequiredSpawnField("operation_id", req.OperationID)
	if err != nil {
		return dom, nil, err
	}
	spaceID, err := normalizeOptionalSpawnSpaceID(req.StableSpaceID)
	if err != nil {
		return dom, nil, err
	}
	res, ok := dom.SpawnReservations[opID]
	if !ok {
		return dom, nil, fmt.Errorf("%w: operation_id %q", space.ErrSpawnReservationNotFound, opID)
	}
	if err := verifyReservationIdentity(res, spaceID, strings.TrimSpace(req.ReservedInstanceID)); err != nil {
		return dom, nil, err
	}
	switch res.Status {
	case space.SpawnStatusActive:
		snap := res.Clone()
		return dom, &space.MarkProcessSpawnActivatedResp{
			Activated:          true,
			AlreadyActive:      true,
			OperationID:        snap.OperationID,
			ReservedInstanceID: snap.ReservedInstanceID,
			Status:             snap.Status,
			Reservation:        snap,
		}, nil
	case space.SpawnStatusPendingActivation:
		bizKey := SpawnBusinessIndexKey(res.StableSpaceID, res.ProcessDefID, res.NormalizedBusinessKey)
		if ownerOp := dom.ActiveSpawnByBusinessKey[bizKey]; ownerOp != opID {
			return dom, nil, fmt.Errorf(
				"%w: reservation %q no longer owns business key (owner=%q)",
				space.ErrInvalidSpawnTransition, opID, ownerOp,
			)
		}
		nextDom := dom.Clone()
		seq := nextSpawnSequence(nextDom)
		nextDom.State.NextSeq = seq + 1
		updated := nextDom.SpawnReservations[opID]
		updated.Status = space.SpawnStatusActive
		updated.ActivatedSeq = seq
		nextDom.SpawnReservations[opID] = updated
		snap := updated.Clone()
		return nextDom, &space.MarkProcessSpawnActivatedResp{
			Activated:          true,
			AlreadyActive:      false,
			OperationID:        snap.OperationID,
			ReservedInstanceID: snap.ReservedInstanceID,
			Status:             snap.Status,
			Reservation:        snap,
		}, nil
	default:
		return dom, nil, fmt.Errorf(
			"%w: cannot activate reservation %q from status %q",
			space.ErrInvalidSpawnTransition, opID, res.Status,
		)
	}
}

func releaseFailedSpawnReservationPure(
	dom space.SpaceDomain,
	req space.ReleaseFailedSpawnReservationReq,
) (space.SpaceDomain, *space.ReleaseFailedSpawnReservationResp, error) {
	opID, err := validateRequiredSpawnField("operation_id", req.OperationID)
	if err != nil {
		return dom, nil, err
	}
	spaceID, err := normalizeOptionalSpawnSpaceID(req.StableSpaceID)
	if err != nil {
		return dom, nil, err
	}
	res, ok := dom.SpawnReservations[opID]
	if !ok {
		return dom, nil, fmt.Errorf("%w: operation_id %q", space.ErrSpawnReservationNotFound, opID)
	}
	if err := verifyReservationIdentity(res, spaceID, strings.TrimSpace(req.ReservedInstanceID)); err != nil {
		return dom, nil, err
	}
	switch res.Status {
	case space.SpawnStatusReleased:
		snap := res.Clone()
		return dom, &space.ReleaseFailedSpawnReservationResp{
			Released:           true,
			AlreadyReleased:    true,
			OperationID:        snap.OperationID,
			ReservedInstanceID: snap.ReservedInstanceID,
			Status:             snap.Status,
			Reservation:        snap,
		}, nil
	case space.SpawnStatusPendingActivation:
		nextDom := dom.Clone()
		seq := nextSpawnSequence(nextDom)
		nextDom.State.NextSeq = seq + 1
		updated := nextDom.SpawnReservations[opID]
		updated.Status = space.SpawnStatusReleased
		updated.ReleasedSeq = seq
		updated.ReleaseReason = strings.TrimSpace(req.Reason)
		nextDom.SpawnReservations[opID] = updated

		bizKey := SpawnBusinessIndexKey(updated.StableSpaceID, updated.ProcessDefID, updated.NormalizedBusinessKey)
		if nextDom.ActiveSpawnByBusinessKey[bizKey] == opID {
			delete(nextDom.ActiveSpawnByBusinessKey, bizKey)
		}
		// Retain the original trigger's receipt (!ReusedExisting) as a terminal
		// RELEASED tombstone so redelivery of the failed trigger cannot reopen
		// opID and expose a replacement to delayed activation/release. Bystander
		// receipts that only reused this pending attempt are cleared so they can
		// reserve cleanly on the freed business key.
		for rcptKey, rcpt := range nextDom.SpawnReceipts {
			if rcpt.OperationID == opID && rcpt.ReusedExisting {
				delete(nextDom.SpawnReceipts, rcptKey)
			}
		}
		snap := updated.Clone()
		return nextDom, &space.ReleaseFailedSpawnReservationResp{
			Released:           true,
			AlreadyReleased:    false,
			OperationID:        snap.OperationID,
			ReservedInstanceID: snap.ReservedInstanceID,
			Status:             snap.Status,
			Reservation:        snap,
		}, nil
	default:
		return dom, nil, fmt.Errorf(
			"%w: cannot release reservation %q from status %q",
			space.ErrInvalidSpawnTransition, opID, res.Status,
		)
	}
}

func lookupReservationForTermination(
	dom space.SpaceDomain,
	opID, instanceID string,
) (space.SpawnReservation, bool) {
	if opID != "" {
		res, ok := dom.SpawnReservations[opID]
		return res, ok
	}
	var matched space.SpawnReservation
	found := false
	for _, res := range dom.SpawnReservations {
		if res.ReservedInstanceID != instanceID {
			continue
		}
		if !found || res.ReservedSeq > matched.ReservedSeq {
			matched = res
			found = true
		}
	}
	return matched, found
}

func markProcessSpawnTerminatedPure(
	dom space.SpaceDomain,
	req space.MarkProcessSpawnTerminatedReq,
) (space.SpaceDomain, *space.MarkProcessSpawnTerminatedResp, error) {
	opID := strings.TrimSpace(req.OperationID)
	instanceID := strings.TrimSpace(req.ReservedInstanceID)
	if opID == "" && instanceID == "" {
		return dom, nil, fmt.Errorf("%w: operation_id or reserved_instance_id is required", domaincore.ErrInvalidInput)
	}
	spaceID, err := normalizeOptionalSpawnSpaceID(req.StableSpaceID)
	if err != nil {
		return dom, nil, err
	}
	res, ok := lookupReservationForTermination(dom, opID, instanceID)
	if !ok {
		return dom, nil, fmt.Errorf("%w: operation_id=%q instance_id=%q", space.ErrSpawnReservationNotFound, opID, instanceID)
	}
	if err := verifyReservationIdentity(res, spaceID, instanceID); err != nil {
		return dom, nil, err
	}
	switch res.Status {
	case space.SpawnStatusTerminated:
		snap := res.Clone()
		return dom, &space.MarkProcessSpawnTerminatedResp{
			Terminated:         true,
			AlreadyTerminated:  true,
			OperationID:        snap.OperationID,
			ReservedInstanceID: snap.ReservedInstanceID,
			Status:             snap.Status,
			Reservation:        snap,
		}, nil
	case space.SpawnStatusActive:
		nextDom := dom.Clone()
		seq := nextSpawnSequence(nextDom)
		nextDom.State.NextSeq = seq + 1
		updated := nextDom.SpawnReservations[res.OperationID]
		updated.Status = space.SpawnStatusTerminated
		updated.TerminatedSeq = seq
		updated.TerminalStateID = strings.TrimSpace(req.TerminalStateID)
		nextDom.SpawnReservations[res.OperationID] = updated

		bizKey := SpawnBusinessIndexKey(updated.StableSpaceID, updated.ProcessDefID, updated.NormalizedBusinessKey)
		if nextDom.ActiveSpawnByBusinessKey[bizKey] == updated.OperationID {
			delete(nextDom.ActiveSpawnByBusinessKey, bizKey)
		}
		// Trigger receipts are intentionally preserved on termination so retries of
		// old events never spawn a duplicate P2 instance.
		snap := updated.Clone()
		return nextDom, &space.MarkProcessSpawnTerminatedResp{
			Terminated:         true,
			AlreadyTerminated:  false,
			OperationID:        snap.OperationID,
			ReservedInstanceID: snap.ReservedInstanceID,
			Status:             snap.Status,
			Reservation:        snap,
		}, nil
	default:
		return dom, nil, fmt.Errorf(
			"%w: cannot terminate reservation %q from status %q",
			space.ErrInvalidSpawnTransition, res.OperationID, res.Status,
		)
	}
}

func listProcessSpawnsByStatusPure(
	dom space.SpaceDomain,
	req space.ListProcessSpawnsReq,
	targetStatus space.SpawnReservationStatus,
) (*space.ListProcessSpawnsResp, error) {
	spaceFilter, err := normalizeOptionalSpawnSpaceID(req.StableSpaceID)
	if err != nil {
		return nil, err
	}
	defFilter := strings.TrimSpace(req.ProcessDefID)
	keyFilter := strings.TrimSpace(req.NormalizedBusinessKey)

	out := make([]space.SpawnReservation, 0)
	for _, res := range dom.SpawnReservations {
		if res.Status != targetStatus {
			continue
		}
		if spaceFilter != "" && res.StableSpaceID != spaceFilter {
			continue
		}
		if defFilter != "" && res.ProcessDefID != defFilter {
			continue
		}
		if keyFilter != "" && res.NormalizedBusinessKey != keyFilter {
			continue
		}
		out = append(out, res.Clone())
	}
	slices.SortFunc(out, func(a, b space.SpawnReservation) int {
		if a.ReservedSeq < b.ReservedSeq {
			return -1
		}
		if a.ReservedSeq > b.ReservedSeq {
			return 1
		}
		return strings.Compare(a.OperationID, b.OperationID)
	})
	return &space.ListProcessSpawnsResp{Spawns: out}, nil
}
