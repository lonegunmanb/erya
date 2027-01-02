package domain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/space"
	domaincore "github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	defaultWriteDiffMaxFacts = 5000
	maxQueryScanRows         = 4096
)

type queryIndex struct {
	sortedClaimIDs   []string
	activeClaimIDs   []string
	canon            domaincore.MentionResolution
	entityClaims     map[string][]string
	activeClaimCount int
}

// Logic is the pure domain adapter backing SpaceActor.
type Logic struct{}

var _ space.SpaceDomainLogic = (*Logic)(nil)
var _ space.SpaceSpawnReservationLogic = (*Logic)(nil)

func (l *Logic) DecideApplyMutation(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ApplyMutationReq,
) (space.SpaceDomain, space.MutOutcome, *space.ApplyMutationResp, error) {
	base, err := initializeSpace(dom, req.SpacePath)
	if err != nil {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), nil
	}
	diffMax := req.WriteDiffMaxFacts
	if diffMax <= 0 {
		diffMax = defaultWriteDiffMaxFacts
	}
	evalOpts := domaincore.EvalOptions{MaxCreatedFacts: diffMax}
	prevSnap, cacheHit, evalCount, prevErr := resolvePrevSnap(req, base, diffMax, evalOpts)
	if prevErr != nil && !errors.Is(prevErr, domaincore.ErrEvalFactLimitExceeded) {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(prevErr), nil
	}
	nextState, result, applySnap, usedFootprintFallback, err := applyMutationWithGate(req, base.State, diffMax)
	if err != nil {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), nil
	}
	committed := result.Outcome == domaincore.OutcomeCommitted
	nextSnap, needsReeval, evalCount, postErr := resolveNextSnap(
		req, nextState, result, applySnap, usedFootprintFallback, prevErr, evalOpts, evalCount,
	)
	if postErr != nil && !errors.Is(postErr, domaincore.ErrEvalFactLimitExceeded) {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(postErr), nil
	}
	events := mutationEvents(nextState.SpacePath, req, prevSnap, nextSnap, result, needsReeval)
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	if len(req.AncestorOntologies) > 0 {
		nextDom.AncestorOntologies = space.CloneOntologyLayers(req.AncestorOntologies)
	}
	nextDom.RebuildSchemaIndexes()
	nextDom.LastEvents = events
	nextDom.EvalSnapCache = nil
	if committed && !needsReeval && prevErr == nil && postErr == nil {
		nextDom.EvalSnapCache = buildEvalSnapCache(req, nextState, diffMax, evalCount, cacheHit, nextSnap)
	}
	_ = ctrl
	outcome := applyOutcome(result.Outcome)
	if needsReeval {
		result.NeedsReeval = true
	}
	return nextDom, outcome, &space.ApplyMutationResp{
		Accepted:    result.Outcome != domaincore.OutcomeRejected,
		Result:      result,
		NeedsReeval: needsReeval,
		Events:      events,
	}, nil
}

// DecideAppendObservations validates the dedicated observation batch, honors
// the current write gate before any receipt replay, and atomically records an
// idempotency receipt for each accepted append.
func (l *Logic) DecideAppendObservations(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.AppendObservationsReq,
) (space.SpaceDomain, space.MutOutcome, *space.ApplyMutationResp, bool, error) {
	base, err := initializeSpace(dom, req.SpacePath)
	if err != nil {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
	}
	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	if idempotencyKey == "" {
		err := fmt.Errorf("%w: idempotency_key must not be blank", domaincore.ErrInvalidInput)
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
	}
	if len(req.Mutation.Observations) == 0 {
		err := fmt.Errorf("%w: observations must not be empty", domaincore.ErrInvalidInput)
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
	}

	observations, err := normalizeObservationAppendBatch(base.State.SpacePath, req.Mutation.Observations)
	if err != nil {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
	}

	decision, err := domaincore.EvaluateV2WriteGate(req.Catalog, req.Principal, base.State.SpacePath)
	if err != nil {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
	}
	if decision.Outcome == domaincore.WriteGateReject {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(observationWriteGateError(decision)), false, nil
	}

	for _, obs := range observations {
		if existing, ok := base.State.Ledger.Observations[obs.ID]; ok && !domaincore.ObservationPayloadEqual(existing, obs) {
			err := fmt.Errorf("append observation %q: %w", obs.ID, domaincore.ErrConflictingID)
			return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
		}
	}

	digest, err := observationBatchDigest(observations)
	if err != nil {
		return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
	}
	receiptKey := observationAppendReceiptKey(base.State.SpacePath, req.Principal, idempotencyKey)
	if receipt, ok := base.ObservationAppendReceipts[receiptKey]; ok {
		if receipt.BatchDigest != digest {
			err := fmt.Errorf("%w: idempotency_key %q was reused with a different observation batch", domaincore.ErrConflictingID, idempotencyKey)
			return clearEvalCache(dom), space.MutRejected, rejectedMutationResp(err), false, nil
		}
		return base, applyOutcome(receipt.Result.Outcome), &space.ApplyMutationResp{Accepted: true, Result: receipt.Result}, true, nil
	}

	applyReq := space.ApplyMutationReq{
		SpacePath:          base.State.SpacePath,
		Catalog:            req.Catalog,
		AncestorOntologies: req.AncestorOntologies,
		Principal:          req.Principal,
		WriteDiffMaxFacts:  req.WriteDiffMaxFacts,
		Summary:            req.Summary,
		Mutation:           domaincore.WriteMutation{Observations: observations},
	}
	nextDom, outcome, resp, err := l.DecideApplyMutation(ctrl, base, applyReq)
	if err != nil {
		return nextDom, outcome, resp, false, err
	}
	if resp != nil && resp.Accepted && (outcome == space.MutCommitted || outcome == space.MutQueuedForReview) {
		if nextDom.ObservationAppendReceipts == nil {
			nextDom.ObservationAppendReceipts = make(map[string]space.ObservationAppendReceipt)
		}
		nextDom.ObservationAppendReceipts[receiptKey] = space.ObservationAppendReceipt{
			IdempotencyKey: idempotencyKey,
			Principal:      req.Principal,
			BatchDigest:    digest,
			Result:         resp.Result,
		}
	}
	return nextDom, outcome, resp, false, nil
}

func normalizeObservationAppendBatch(spacePath string, input []domaincore.Observation) ([]domaincore.Observation, error) {
	observations := make([]domaincore.Observation, 0, len(input))
	seen := make(map[string]domaincore.Observation, len(input))
	for _, raw := range input {
		obs := raw
		if strings.TrimSpace(obs.SpacePath) == "" {
			obs.SpacePath = spacePath
		} else {
			norm, err := domaincore.NormalizeSpacePath(obs.SpacePath)
			if err != nil || norm != spacePath {
				return nil, fmt.Errorf("%w: observation space_path must match request space_path", domaincore.ErrInvalidInput)
			}
			obs.SpacePath = norm
		}
		obs.Seq = 0
		if err := domaincore.ValidateObservationPayload(obs); err != nil {
			return nil, err
		}
		if prior, ok := seen[obs.ID]; ok {
			if !domaincore.ObservationPayloadEqual(prior, obs) {
				return nil, fmt.Errorf("append observation %q: %w", obs.ID, domaincore.ErrConflictingID)
			}
			continue
		}
		seen[obs.ID] = obs
		observations = append(observations, obs)
	}
	return observations, nil
}

func observationBatchDigest(observations []domaincore.Observation) (string, error) {
	ordered := make([]domaincore.Observation, len(observations))
	for i, obs := range observations {
		obs.Seq = 0
		ordered[i] = obs
	}
	slices.SortFunc(ordered, func(a, b domaincore.Observation) int {
		return strings.Compare(a.ID, b.ID)
	})
	raw, err := json.Marshal(ordered)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func observationAppendReceiptKey(spacePath string, principal protocol.CallerPrincipal, idempotencyKey string) string {
	return strings.Join([]string{
		spacePath,
		string(principal.Kind),
		principal.IdentityID,
		principal.OnBehalfOfUser,
		principal.BatchID,
		idempotencyKey,
	}, "\x00")
}

func observationWriteGateError(decision domaincore.WriteGateDecision) error {
	reason := decision.Reason
	if reason == "" {
		reason = "write gate rejected mutation"
	}
	if decision.AgentMode == domaincore.AgentModeReadOnly {
		return fmt.Errorf("%w: %s", domaincore.ErrAgentModeReadOnly, reason)
	}
	return fmt.Errorf("%w: %s", domaincore.ErrPermissionDenied, reason)
}

func resolvePrevSnap(
	req space.ApplyMutationReq,
	base space.SpaceDomain,
	diffMax int,
	evalOpts domaincore.EvalOptions,
) (domaincore.EvalSnapshot, bool, int, error) {
	preKey := evalCacheKey(base.State, diffMax, req.Mutation.CaseID, req.AncestorOntologies)
	if evalCacheMatches(base.EvalSnapCache, preKey) {
		return *space.CloneEvalSnapshot(base.EvalSnapCache.Snapshot), true, 0, nil
	}
	snap, err := snapshotState(req.AncestorOntologies, base.State, req.Mutation.CaseID, evalOpts)
	return snap, false, 1, err
}

func resolveNextSnap(
	req space.ApplyMutationReq,
	nextState domaincore.SpaceState,
	result domaincore.ApplyResult,
	applySnap *domaincore.EvalSnapshot,
	usedFootprintFallback bool,
	prevErr error,
	evalOpts domaincore.EvalOptions,
	evalCount int,
) (domaincore.EvalSnapshot, bool, int, error) {
	if result.Outcome != domaincore.OutcomeCommitted {
		return domaincore.EvalSnapshot{}, false, evalCount, nil
	}
	if applySnap != nil && !usedFootprintFallback && !result.NeedsReeval && prevErr == nil {
		return *space.CloneEvalSnapshot(applySnap), false, evalCount + 1, nil
	}
	if applySnap != nil || result.NeedsReeval {
		evalCount++
	}
	nextSnap, err := snapshotState(req.AncestorOntologies, nextState, req.Mutation.CaseID, evalOpts)
	evalCount++
	needsReeval := result.NeedsReeval || prevErr != nil || err != nil
	return nextSnap, needsReeval, evalCount, err
}

func buildEvalSnapCache(
	req space.ApplyMutationReq,
	nextState domaincore.SpaceState,
	diffMax int,
	evalCount int,
	cacheHit bool,
	nextSnap domaincore.EvalSnapshot,
) *space.EvalSnapCache {
	return &space.EvalSnapCache{
		SpacePath:              nextState.SpacePath,
		NextSeq:                nextState.NextSeq,
		NextRevID:              nextState.NextRevID,
		MaxCreatedFacts:        diffMax,
		CaseID:                 req.Mutation.CaseID,
		AncestorOntologyDigest: space.AncestorOntologyDigest(req.AncestorOntologies),
		Snapshot:               space.CloneEvalSnapshot(&nextSnap),
		LastEvalCount:          evalCount,
		CacheHit:               cacheHit,
	}
}

func clearEvalCache(dom space.SpaceDomain) space.SpaceDomain {
	dom.EvalSnapCache = nil
	return dom
}

func evalCacheKey(
	state domaincore.SpaceState,
	maxFacts int,
	caseID string,
	ancestors []domaincore.OntologyLayer,
) space.EvalSnapCache {
	return space.EvalSnapCache{
		SpacePath:              state.SpacePath,
		NextSeq:                state.NextSeq,
		NextRevID:              state.NextRevID,
		MaxCreatedFacts:        maxFacts,
		CaseID:                 caseID,
		AncestorOntologyDigest: space.AncestorOntologyDigest(ancestors),
	}
}

func evalCacheMatches(cached *space.EvalSnapCache, key space.EvalSnapCache) bool {
	if cached == nil || cached.Snapshot == nil {
		return false
	}
	return cached.SpacePath == key.SpacePath &&
		cached.NextSeq == key.NextSeq &&
		cached.NextRevID == key.NextRevID &&
		cached.MaxCreatedFacts == key.MaxCreatedFacts &&
		cached.CaseID == key.CaseID &&
		cached.AncestorOntologyDigest == key.AncestorOntologyDigest
}

func applyMutationWithGate(
	req space.ApplyMutationReq,
	state domaincore.SpaceState,
	diffMax int,
) (domaincore.SpaceState, domaincore.ApplyResult, *domaincore.EvalSnapshot, bool, error) {
	return domaincore.ApplySpaceMutationV2WithSnapshot(
		req.Catalog, req.AncestorOntologies, state, req.Principal,
		"", req.Summary, req.Mutation, diffMax,
	)
}

func mutationEvents(
	spacePath string,
	req space.ApplyMutationReq,
	prevSnap, nextSnap domaincore.EvalSnapshot,
	result domaincore.ApplyResult,
	needsReeval bool,
) []domaincore.CognitiveEvent {
	if result.Outcome != domaincore.OutcomeCommitted || !needsReeval {
		return domaincore.DiffCognitiveEvents(spacePath, req.Principal, prevSnap, nextSnap, result)
	}
	events := make([]domaincore.CognitiveEvent, 0, 2)
	if result.Revision != nil {
		events = append(events, domaincore.CognitiveEvent{
			Type:      domaincore.EventRevisionCommitted,
			SpacePath: result.Revision.SpacePath,
			RevID:     result.Revision.RevID,
			Actor:     req.Principal,
			Summary:   result.Revision.Summary,
		})
	}
	if result.Revision != nil && result.Revision.SpacePath != "" {
		spacePath = result.Revision.SpacePath
	}
	var revID uint64
	if result.Revision != nil {
		revID = result.Revision.RevID
	}
	events = append(events, domaincore.CognitiveEvent{
		Type:          domaincore.EventFactCommittedReevalPending,
		SpacePath:     spacePath,
		RevID:         revID,
		Actor:         req.Principal,
		HasTombstones: len(req.Mutation.Tombstones) > 0,
		Summary:       "fact committed; reevaluation pending",
	})
	return events
}

func (l *Logic) DecideReviewPending(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ReviewPendingReq,
) (space.SpaceDomain, space.ReviewOutcome, *space.ReviewPendingResp, error) {
	base, err := initializeSpace(dom, req.SpacePath)
	if err != nil {
		return clearEvalCache(dom), space.ReviewDenied, rejectedReviewResp(err), nil
	}
	caseID := pendingCaseID(base.State, req.PendingID)
	prevSnap, err := snapshotState(req.AncestorOntologies, base.State, caseID, domaincore.EvalOptions{})
	if err != nil {
		return clearEvalCache(dom), space.ReviewDenied, rejectedReviewResp(err), nil
	}
	nextState, result, err := domaincore.ReviewPendingRevision(
		req.Catalog, req.AncestorOntologies, base.State,
		req.Reviewer, req.PendingID, req.Approve, req.Comment,
	)
	if err != nil {
		return clearEvalCache(dom), space.ReviewDenied, rejectedReviewResp(err), nil
	}
	nextSnap, err := snapshotState(req.AncestorOntologies, nextState, caseID, domaincore.EvalOptions{})
	if err != nil {
		return clearEvalCache(dom), space.ReviewDenied, rejectedReviewResp(err), nil
	}
	events := domaincore.DiffCognitiveEvents(nextState.SpacePath, req.Reviewer, prevSnap, nextSnap, result)
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	if len(req.AncestorOntologies) > 0 {
		nextDom.AncestorOntologies = space.CloneOntologyLayers(req.AncestorOntologies)
	}
	nextDom.RebuildSchemaIndexes()
	nextDom.LastEvents = events
	nextDom.EvalSnapCache = nil
	outcome := reviewOutcome(result.Outcome)
	if outcome == space.ReviewDenied {
		return clearEvalCache(dom), outcome, &space.ReviewPendingResp{Accepted: false}, nil
	}
	_ = ctrl
	return nextDom, outcome, &space.ReviewPendingResp{
		Accepted: true,
		Result:   result,
		Events:   events,
	}, nil
}

func (l *Logic) DecideRollbackBot(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.RollbackBotReq,
) (space.SpaceDomain, space.RollbackOutcome, *space.RollbackBotResp, error) {
	_ = ctrl
	base, err := initializeSpace(dom, req.SpacePath)
	if err != nil {
		return clearEvalCache(dom), space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	prevSnap, err := snapshotState(req.AncestorOntologies, base.State, "", domaincore.EvalOptions{})
	if err != nil {
		return clearEvalCache(dom), space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	nextState, result, err := domaincore.RollbackAgentBatch(
		req.Catalog, req.AncestorOntologies, base.State, req.Admin, req.Req,
	)
	if err != nil {
		return clearEvalCache(dom), space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	if result.RollbackRevision == nil {
		return clearEvalCache(dom), space.RollbackNoOp, &space.RollbackBotResp{Accepted: true, Result: result}, nil
	}
	nextSnap, err := snapshotState(req.AncestorOntologies, nextState, "", domaincore.EvalOptions{})
	if err != nil {
		return clearEvalCache(dom), space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	events := rollbackEvents(nextState.SpacePath, req, result, prevSnap, nextSnap)
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	if len(req.AncestorOntologies) > 0 {
		nextDom.AncestorOntologies = space.CloneOntologyLayers(req.AncestorOntologies)
	}
	nextDom.RebuildSchemaIndexes()
	nextDom.LastEvents = events
	nextDom.EvalSnapCache = nil
	return nextDom, space.RollbackDone, &space.RollbackBotResp{
		Accepted: true,
		Result:   result,
		Events:   events,
	}, nil
}

func (l *Logic) QuerySpace(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	_ = ctrl
	state := dom.State
	if state.SpacePath == "" {
		initial, err := domaincore.NewSpaceState(req.SpacePath)
		if err != nil {
			return nil, err
		}
		state = initial
	}
	switch req.Kind {
	case space.QueryRawState:
		clone := state.Clone()
		return &space.QuerySpaceResp{State: &clone}, nil
	case space.QueryOntology:
		return queryOntology(req, state), nil
	case space.QueryEpoch:
		return &space.QuerySpaceResp{
			Epoch:    domaincore.SpaceEpoch(state.NextSeq, state.NextRevID),
			RowsRead: 1,
		}, nil
	case space.QueryEvalSnapshot:
		onto := effectiveOntology(req.AncestorOntologies, state, req.CaseID)
		snap, err := domaincore.EvaluateSpace(
			onto, nil, state.Ledger, req.EvalOpts,
		)
		if err != nil {
			return nil, err
		}
		return &space.QuerySpaceResp{Snapshot: &snap}, nil
	case space.QueryRevisionDiff:
		diff, err := domaincore.DiffSpaceRevisions(
			req.AncestorOntologies, state, req.FromRevID, req.ToRevID,
		)
		if err != nil {
			return nil, err
		}
		return &space.QuerySpaceResp{Diff: &diff}, nil
	case space.QueryReplayRule:
		return queryReplayRule(req, state)
	case space.QueryEntitySlice:
		return queryEntitySlice(req, state, queryIndexFromDomain(dom.QueryIndex))
	case space.QueryRevisions:
		return queryRevisions(req, state)
	case space.QueryActiveClaims:
		return queryActiveClaims(req, state, queryIndexFromDomain(dom.QueryIndex))
	default:
		return nil, fmt.Errorf("space: unknown query kind %q", req.Kind)
	}
}

func queryIndexFromDomain(idx *domaincore.QueryIndex) *queryIndex {
	if idx == nil {
		return nil
	}
	return &queryIndex{
		sortedClaimIDs:   idx.SortedClaimIDs,
		activeClaimIDs:   idx.ActiveClaimIDs,
		canon:            domaincore.MentionResolution{CanonicalByMention: idx.CanonicalByMention},
		entityClaims:     idx.EntityClaims,
		activeClaimCount: idx.ActiveClaimCount,
	}
}

func queryIndexForSlice(state domaincore.SpaceState, allowed map[string]bool, cached *queryIndex) *queryIndex {
	if cached != nil {
		return cached
	}
	if allowed == nil {
		return queryIndexForState(state, nil)
	}
	if idx := queryIndexFromAdjacency(state); idx != nil {
		return idx
	}
	idx := &queryIndex{}
	if len(state.Ledger.MentionLinks) > 0 {
		idx.canon = domaincore.ResolveCanonicalMentions(state.Ledger, 0)
	}
	return idx
}

func queryIndexForState(state domaincore.SpaceState, cached *queryIndex) *queryIndex {
	if cached != nil {
		return cached
	}
	if idx := queryIndexFromAdjacency(state); idx != nil {
		return idx
	}
	return rebuildQueryIndex(state)
}

func queryIndexFromAdjacency(state domaincore.SpaceState) *queryIndex {
	adj := state.Adjacency
	if len(state.Ledger.Claims) > 0 {
		if adj.SortedClaimIDs == nil {
			return nil
		}
		if adj.ActiveClaimCount > 0 && len(adj.ActiveClaimIDs) != adj.ActiveClaimCount {
			return nil
		}
		if adj.ActiveClaimCount == 0 && len(adj.ActiveClaimIDs) > 0 {
			return nil
		}
	}
	return &queryIndex{
		sortedClaimIDs:   adj.SortedClaimIDs,
		activeClaimIDs:   adj.ActiveClaimIDs,
		canon:            domaincore.MentionResolution{CanonicalByMention: adj.CanonicalByMention},
		entityClaims:     adj.EntityClaims,
		activeClaimCount: adj.ActiveClaimCount,
	}
}

func rebuildQueryIndex(state domaincore.SpaceState) *queryIndex {
	sortedIDs := slices.Sorted(maps.Keys(state.Ledger.Claims))
	canon := domaincore.ResolveCanonicalMentions(state.Ledger, 0)
	activity := domaincore.NewLedgerActivityIndex(state.Ledger, 0)
	entityClaims := make(map[string][]string)
	activeIDs := make([]string, 0, len(sortedIDs))
	for _, claimID := range sortedIDs {
		claim := state.Ledger.Claims[claimID]
		if activity.IsClaimActive(claimID) {
			activeIDs = append(activeIDs, claimID)
		}
		seen := make(map[string]bool)
		for i, raw := range claim.ArgMentionIDs {
			if slices.Contains(claim.ScalarArgIndexes, i) {
				continue
			}
			entityID := canonicalMention(canon, raw)
			if entityID == "" || seen[entityID] {
				continue
			}
			seen[entityID] = true
			entityClaims[entityID] = append(entityClaims[entityID], claimID)
		}
	}
	return &queryIndex{
		sortedClaimIDs:   sortedIDs,
		activeClaimIDs:   activeIDs,
		canon:            canon,
		entityClaims:     entityClaims,
		activeClaimCount: len(activeIDs),
	}
}

func parseAllowedClaimIDs(ids []string) (map[string]bool, error) {
	if ids == nil {
		return nil, nil
	}
	allowed := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || strings.TrimSpace(id) != id {
			return nil, fmt.Errorf("%w: allowed claim id must be a non-blank untrimmed value", domaincore.ErrInvalidInput)
		}
		allowed[id] = true
	}
	return allowed, nil
}

func canonicalEntitySet(ids []string, canon domaincore.MentionResolution) (map[string]bool, error) {
	entitySet := make(map[string]bool, len(ids))
	for _, raw := range ids {
		if strings.TrimSpace(raw) == "" {
			return nil, fmt.Errorf("%w: entity id must not be blank", domaincore.ErrInvalidInput)
		}
		trimmed := strings.TrimSpace(raw)
		entitySet[canonicalMention(canon, trimmed)] = true
	}
	return entitySet, nil
}

func entityQueryCandidates(idx *queryIndex, allowed map[string]bool, entitySet map[string]bool) []string {
	if allowed != nil {
		return slices.Sorted(maps.Keys(allowed))
	}
	if len(entitySet) == 1 {
		for entityID := range entitySet {
			return idx.entityClaims[entityID]
		}
	}
	matched := make(map[string]bool)
	for entityID := range entitySet {
		for _, claimID := range idx.entityClaims[entityID] {
			matched[claimID] = true
		}
	}
	return slices.Sorted(maps.Keys(matched))
}

type entitySliceScan struct {
	req        space.QuerySpaceReq
	state      domaincore.SpaceState
	idx        *queryIndex
	activity   domaincore.LedgerActivityIndex
	entitySet  map[string]bool
	resp       *space.QuerySpaceResp
	candidates []string
	claimCount int
	rowsRead   int
	matched    int
	hasMore    bool
	nextOffset int
}

func entitySlicePageLen(s *entitySliceScan) int {
	return len(s.resp.Claims) + len(s.resp.TombstonedClaims)
}

func entitySliceScanClaims(s *entitySliceScan, start int) bool {
	for i := start; i < len(s.candidates); i++ {
		if s.rowsRead >= maxQueryScanRows {
			s.hasMore = true
			s.nextOffset = i
			return false
		}
		s.rowsRead++
		claimID := s.candidates[i]
		claim, ok := s.state.Ledger.Claims[claimID]
		if !ok || !claimTouchesEntities(claim, s.idx.canon, s.entitySet) {
			continue
		}
		active := s.activity.IsClaimActive(claimID)
		if !active && !s.req.IncludeTombstonedClaims {
			continue
		}
		if entitySlicePageLen(s) >= s.req.MaxRows {
			s.hasMore = true
			s.nextOffset = i
			return false
		}
		s.matched++
		if active {
			if s.req.IncludeGroundedFacts {
				if fact, ok := groundedFactForClaim(s.state, s.idx.canon, s.activity, claimID); ok {
					s.resp.GroundedFacts = append(s.resp.GroundedFacts, fact)
				}
			}
			s.resp.Claims = append(s.resp.Claims, cloneClaim(claim))
		} else {
			s.resp.TombstonedClaims = append(s.resp.TombstonedClaims, claimID)
		}
	}
	return true
}

func entitySliceFinish(s *entitySliceScan) *space.QuerySpaceResp {
	total := s.matched
	if s.hasMore {
		minimum := s.req.Offset + entitySlicePageLen(s) + 1
		if total < minimum {
			total = minimum
		}
	}
	s.resp.Total = total
	s.resp.HasMore = s.hasMore
	s.resp.RowsRead = s.rowsRead
	if s.hasMore {
		s.resp.NextOffset = s.nextOffset
	}
	return s.resp
}

func queryEntitySlice(req space.QuerySpaceReq, state domaincore.SpaceState, cached *queryIndex) (*space.QuerySpaceResp, error) {
	if req.Offset < 0 {
		return nil, fmt.Errorf("%w: offset must be non-negative", domaincore.ErrInvalidInput)
	}
	if req.MaxRows <= 0 {
		return nil, fmt.Errorf("%w: max_rows must be positive", domaincore.ErrInvalidInput)
	}
	if len(req.EntityIDs) == 0 {
		return nil, fmt.Errorf("%w: entity_ids are required", domaincore.ErrInvalidInput)
	}
	allowed, err := parseAllowedClaimIDs(req.AllowedClaimIDs)
	if err != nil {
		return nil, err
	}
	idx := queryIndexForSlice(state, allowed, cached)
	entitySet, err := canonicalEntitySet(req.EntityIDs, idx.canon)
	if err != nil {
		return nil, err
	}
	candidates := entityQueryCandidates(idx, allowed, entitySet)
	scan := &entitySliceScan{
		req:        req,
		state:      state,
		idx:        idx,
		activity:   domaincore.NewLedgerActivityIndex(state.Ledger, 0),
		entitySet:  entitySet,
		resp:       &space.QuerySpaceResp{},
		candidates: candidates,
		claimCount: len(candidates),
	}
	claimStart := min(req.Offset, scan.claimCount)
	entitySliceScanClaims(scan, claimStart)
	resp := entitySliceFinish(scan)
	if req.IncludeGroundedFacts {
		resp.Claims = nil
	}
	return resp, nil
}

func canonicalMention(canon domaincore.MentionResolution, raw string) string {
	if canon.CanonicalByMention != nil {
		if id, ok := canon.CanonicalByMention[raw]; ok && id != "" {
			return id
		}
	}
	return raw
}

func claimTouchesEntities(claim domaincore.Claim, canon domaincore.MentionResolution, entitySet map[string]bool) bool {
	for i, raw := range claim.ArgMentionIDs {
		if slices.Contains(claim.ScalarArgIndexes, i) {
			continue
		}
		if entitySet[canonicalMention(canon, raw)] {
			return true
		}
	}
	return false
}

func cloneClaim(claim domaincore.Claim) domaincore.Claim {
	claim.ArgMentionIDs = slices.Clone(claim.ArgMentionIDs)
	claim.ScalarArgIndexes = slices.Clone(claim.ScalarArgIndexes)
	return claim
}

func queryOntology(req space.QuerySpaceReq, state domaincore.SpaceState) *space.QuerySpaceResp {
	layer := state.Ontology.Clone()
	if req.CaseID != "" {
		if overlay, exists := state.CaseOverlays[req.CaseID]; exists {
			mergeQueryOntology(&layer, overlay)
		}
	}
	return &space.QuerySpaceResp{
		Epoch:    domaincore.SpaceEpoch(state.NextSeq, state.NextRevID),
		Ontology: &layer,
		RowsRead: 1,
	}
}

func mergeQueryOntology(dst *domaincore.OntologyLayer, src domaincore.OntologyLayer) {
	if dst.Terms == nil {
		dst.Terms = make(map[string]domaincore.TermDef)
	}
	if dst.Rules == nil {
		dst.Rules = make(map[string]domaincore.RuleDef)
	}
	if dst.Principles == nil {
		dst.Principles = make(map[string]domaincore.PrincipleCard)
	}
	for name, term := range src.Terms {
		dst.Terms[name] = term
	}
	for id, rule := range src.Rules {
		dst.Rules[id] = rule
	}
	for id, card := range src.Principles {
		dst.Principles[id] = card
	}
}

func groundedFactForClaim(
	state domaincore.SpaceState,
	canon domaincore.MentionResolution,
	activity domaincore.LedgerActivityIndex,
	claimID string,
) (domaincore.SignedFactRecord, bool) {
	return groundedFactForClaimAtSeq(state, canon, activity, claimID, 0)
}

func groundedFactForClaimAtSeq(
	state domaincore.SpaceState,
	canon domaincore.MentionResolution,
	activity domaincore.LedgerActivityIndex,
	claimID string,
	asOfSeq uint64,
) (domaincore.SignedFactRecord, bool) {
	if !activity.IsClaimActive(claimID) {
		return domaincore.SignedFactRecord{}, false
	}
	claim, ok := state.Ledger.Claims[claimID]
	if !ok {
		return domaincore.SignedFactRecord{}, false
	}
	roots := domaincore.ResolveIndependentRoots(state.Ledger, claim.ObsID, asOfSeq)
	if len(roots) == 0 {
		return domaincore.SignedFactRecord{}, false
	}
	args := slices.Clone(claim.ArgMentionIDs)
	scalar := make(map[int]bool, len(claim.ScalarArgIndexes))
	for _, idx := range claim.ScalarArgIndexes {
		scalar[idx] = true
	}
	for i := range args {
		if scalar[i] {
			continue
		}
		if resolved := canonicalMention(canon, args[i]); resolved != "" {
			args[i] = resolved
		}
	}
	origin := state.SpacePath
	namespaced := make([]string, 0, len(roots))
	for _, root := range roots {
		namespaced = append(namespaced, namespaceQueryRoot(origin, root))
	}
	return domaincore.SignedFactRecord{
		Predicate:        claim.Predicate,
		Args:             args,
		EntityArgIndexes: queryNonScalarIndexes(len(args), claim.ScalarArgIndexes),
		Polarity:         claim.Polarity,
		NamespacedRoots:  namespaced,
		OriginSpacePath:  origin,
		ClaimID:          claim.ID,
	}, true
}

func namespaceQueryRoot(origin, root string) string {
	if root == "" || origin == "" || strings.Contains(root, "#") {
		return root
	}
	return origin + "#" + root
}

func queryNonScalarIndexes(argCount int, scalar []int) []int {
	if argCount <= 0 {
		return nil
	}
	const maxQueryNonScalarCap = 64
	if len(scalar) == 0 {
		out := make([]int, 0, min(argCount, maxQueryNonScalarCap))
		for i := 0; i < argCount; i++ {
			out = append(out, i)
		}
		return out
	}
	skip := make(map[int]bool, len(scalar))
	for _, idx := range scalar {
		skip[idx] = true
	}
	capHint := min(max(argCount-len(scalar), 0), maxQueryNonScalarCap)
	out := make([]int, 0, capHint)
	for i := 0; i < argCount; i++ {
		if !skip[i] {
			out = append(out, i)
		}
	}
	return out
}

func queryRevisions(req space.QuerySpaceReq, state domaincore.SpaceState) (*space.QuerySpaceResp, error) {
	if req.Offset < 0 || req.Limit <= 0 {
		return nil, fmt.Errorf("%w: offset must be non-negative and limit must be positive", domaincore.ErrInvalidInput)
	}
	total := len(state.Revisions)
	start := min(req.Offset, total)
	count := min(req.Limit, total-start)
	end := start + count
	revs := make([]domaincore.Revision, 0, count)
	for _, rev := range state.Revisions[start:end] {
		revs = append(revs, cloneRevisionForQuery(rev))
	}
	resp := &space.QuerySpaceResp{
		Revisions: revs,
		Total:     total,
		HasMore:   end < total,
		RowsRead:  len(revs),
	}
	if resp.HasMore {
		resp.NextOffset = end
	}
	return resp, nil
}

func cloneRevisionForQuery(rev domaincore.Revision) domaincore.Revision {
	rev.AddedObsIDs = slices.Clone(rev.AddedObsIDs)
	rev.AddedClaimIDs = slices.Clone(rev.AddedClaimIDs)
	rev.AddedLinkIDs = slices.Clone(rev.AddedLinkIDs)
	rev.AddedTombstoneIDs = slices.Clone(rev.AddedTombstoneIDs)
	if rev.ApprovedBy != nil {
		approved := *rev.ApprovedBy
		rev.ApprovedBy = &approved
	}
	return rev
}

func queryActiveClaims(req space.QuerySpaceReq, state domaincore.SpaceState, cached *queryIndex) (*space.QuerySpaceResp, error) {
	if req.Offset < 0 || req.Limit <= 0 {
		return nil, fmt.Errorf("%w: offset must be non-negative and limit must be positive", domaincore.ErrInvalidInput)
	}
	idx := queryIndexForState(state, cached)
	active := idx.activeClaimIDs
	total := len(active)
	start := min(req.Offset, total)
	count := min(req.Limit, total-start)
	if count > maxQueryScanRows {
		count = maxQueryScanRows
	}
	end := start + count
	var claims []domaincore.Claim
	var grounded []domaincore.SignedFactRecord
	if req.IncludeGroundedFacts {
		activity := domaincore.NewLedgerActivityIndex(state.Ledger, 0)
		for _, claimID := range active[start:end] {
			if fact, ok := groundedFactForClaim(state, idx.canon, activity, claimID); ok {
				grounded = append(grounded, fact)
			}
		}
	} else {
		claims = make([]domaincore.Claim, 0, count)
		for _, claimID := range active[start:end] {
			claims = append(claims, cloneClaim(state.Ledger.Claims[claimID]))
		}
	}
	rowsRead := count
	resp := &space.QuerySpaceResp{
		Claims:        claims,
		GroundedFacts: grounded,
		Total:         total,
		HasMore:       end < total,
		RowsRead:      rowsRead,
	}
	if resp.HasMore {
		resp.NextOffset = end
		if rowsRead < maxQueryScanRows {
			resp.RowsRead = rowsRead + 1
		}
	}
	return resp, nil
}

func queryReplayRule(req space.QuerySpaceReq, state domaincore.SpaceState) (*space.QuerySpaceResp, error) {
	if req.CandidateRule == nil {
		return nil, fmt.Errorf("%w: candidate rule is required", domaincore.ErrInvalidMangleRule)
	}
	onto := effectiveOntology(req.AncestorOntologies, state, req.CaseID)
	report, _, err := domaincore.ReplayCandidateRule(
		onto, nil, state.Ledger,
		*req.CandidateRule, req.MaskAfterSeq,
	)
	if err != nil {
		return nil, err
	}
	return &space.QuerySpaceResp{ReplayReport: &report}, nil
}

func initializeSpace(dom space.SpaceDomain, spacePath string) (space.SpaceDomain, error) {
	if dom.State.SpacePath != "" {
		return dom, nil
	}
	initial, err := domaincore.NewSpaceState(spacePath)
	if err != nil {
		return dom, err
	}
	next := dom.Clone()
	next.State = initial
	return next, nil
}

func effectiveOntology(
	ancestors []domaincore.OntologyLayer,
	state domaincore.SpaceState,
	caseID string,
) domaincore.EffectiveOntology {
	if caseID == "" {
		return domaincore.ResolveEffectiveOntology(ancestors, state.Ontology, nil, "")
	}
	overlay, ok := state.CaseOverlays[caseID]
	if !ok {
		overlay = domaincore.NewOntologyLayer()
	}
	return domaincore.ResolveEffectiveOntology(ancestors, state.Ontology, &overlay, caseID)
}

func snapshotState(
	ancestors []domaincore.OntologyLayer,
	state domaincore.SpaceState,
	caseID string,
	opts domaincore.EvalOptions,
) (domaincore.EvalSnapshot, error) {
	space.RecordEvalSnapshot()
	onto := effectiveOntology(ancestors, state, caseID)
	return domaincore.EvaluateSpace(onto, nil, state.Ledger, opts)
}

func rollbackEvents(
	spacePath string,
	req space.RollbackBotReq,
	result domaincore.BotRollbackResult,
	prevSnap, nextSnap domaincore.EvalSnapshot,
) []domaincore.CognitiveEvent {
	applyRes := domaincore.ApplyResult{
		Outcome:           domaincore.OutcomeCommitted,
		Revision:          result.RollbackRevision,
		FlaggedReceiptIDs: result.FlaggedReceiptIDs,
		ReopenedInquiries: result.ReopenedInquiries,
	}
	events := domaincore.DiffCognitiveEvents(spacePath, req.Admin, prevSnap, nextSnap, applyRes)
	header := domaincore.CognitiveEvent{
		Type:      domaincore.EventBotBatchRolledBack,
		SpacePath: spacePath,
		RevID:     result.RollbackRevision.RevID,
		TargetID:  req.Req.BatchID,
		Actor:     req.Admin,
		Summary:   rollbackEventSummary(req, result),
	}
	return append([]domaincore.CognitiveEvent{header}, events...)
}

func rollbackEventSummary(req space.RollbackBotReq, result domaincore.BotRollbackResult) string {
	if trimmed := strings.TrimSpace(req.Req.Reason); trimmed != "" {
		return trimmed
	}
	if result.RollbackRevision != nil && strings.TrimSpace(result.RollbackRevision.Summary) != "" {
		return result.RollbackRevision.Summary
	}
	return "bot batch rollback"
}

func pendingCaseID(state domaincore.SpaceState, pendingID string) string {
	for _, item := range state.PendingQueue {
		if item.ID == pendingID {
			return item.Mutation.CaseID
		}
	}
	return ""
}

func applyOutcome(outcome domaincore.ApplyOutcome) space.MutOutcome {
	switch outcome {
	case domaincore.OutcomeCommitted:
		return space.MutCommitted
	case domaincore.OutcomeQueuedForReview:
		return space.MutQueuedForReview
	default:
		return space.MutRejected
	}
}

func reviewOutcome(outcome domaincore.ApplyOutcome) space.ReviewOutcome {
	switch outcome {
	case domaincore.OutcomeCommitted:
		return space.ReviewApproved
	case domaincore.OutcomeRejected:
		return space.ReviewRejected
	default:
		return space.ReviewDenied
	}
}

func rejectedMutationResp(err error) *space.ApplyMutationResp {
	return &space.ApplyMutationResp{Accepted: false, ErrorCode: mapDomainErrCode(err)}
}

func rejectedReviewResp(err error) *space.ReviewPendingResp {
	return &space.ReviewPendingResp{Accepted: false, ErrorCode: mapDomainErrCode(err)}
}

func rejectedRollbackResp(err error) *space.RollbackBotResp {
	return &space.RollbackBotResp{Accepted: false, ErrorCode: mapDomainErrCode(err)}
}

const (
	schemaDepInstanceOf  = "instance_of"
	schemaDepSubtypeOf   = "subtype_of"
	schemaDepProcessBind = "process_bind"
)

type schemaPostingKey struct {
	seq     uint64
	claimID string
}

type schemaDepsCursor struct {
	LastSeq     uint64 `json:"q"`
	LastClaimID string `json:"c"`
	AsOfPresent bool   `json:"p,omitempty"`
	AsOfSeq     uint64 `json:"s,omitempty"`
}

func encodeSchemaDepsCursor(lastSeq uint64, lastClaimID string, asOf *uint64) string {
	c := schemaDepsCursor{LastSeq: lastSeq, LastClaimID: lastClaimID}
	if asOf != nil {
		c.AsOfPresent = true
		c.AsOfSeq = *asOf
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return "sdep:" + base64.RawURLEncoding.EncodeToString(raw)
}

func decodeSchemaDepsCursor(cursor string, asOf *uint64) (schemaPostingKey, bool, error) {
	if cursor == "" {
		return schemaPostingKey{}, false, nil
	}
	encoded, ok := strings.CutPrefix(cursor, "sdep:")
	if !ok {
		return schemaPostingKey{}, false, fmt.Errorf("%w: malformed schema dependency cursor", domaincore.ErrInvalidInput)
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return schemaPostingKey{}, false, fmt.Errorf("%w: malformed schema dependency cursor", domaincore.ErrInvalidInput)
	}
	var c schemaDepsCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.LastClaimID == "" {
		return schemaPostingKey{}, false, fmt.Errorf("%w: malformed schema dependency cursor", domaincore.ErrInvalidInput)
	}
	reqPresent := asOf != nil
	var reqSeq uint64
	if reqPresent {
		reqSeq = *asOf
	}
	if c.AsOfPresent != reqPresent || (reqPresent && c.AsOfSeq != reqSeq) {
		return schemaPostingKey{}, false, fmt.Errorf("%w: cursor bound to a different as_of_seq cut", domaincore.ErrInvalidInput)
	}
	return schemaPostingKey{seq: c.LastSeq, claimID: c.LastClaimID}, true, nil
}

func isSchemaDependencyPredicate(predicate string) bool {
	switch predicate {
	case schemaDepInstanceOf, schemaDepSubtypeOf, schemaDepProcessBind:
		return true
	default:
		return false
	}
}

func normalizeBitemporalMetadata(
	effective *domaincore.EffectiveInterval,
	knownAt *time.Time,
) (space.BitemporalMetadata, error) {
	meta := space.BitemporalMetadata{}
	if effective != nil {
		normalized, err := domaincore.NormalizeEffectiveInterval(*effective)
		if err != nil {
			return space.BitemporalMetadata{}, err
		}
		meta.EffectiveInterval = &normalized
	}
	if knownAt != nil {
		if knownAt.IsZero() {
			return space.BitemporalMetadata{}, fmt.Errorf("%w: known_at must be non-zero", domaincore.ErrInvalidInput)
		}
		known := *knownAt
		meta.KnownAt = &known
	}
	return meta, nil
}

func applyBitemporalMetadata(
	existing map[string]space.BitemporalMetadata,
	id string,
	meta space.BitemporalMetadata,
) (map[string]space.BitemporalMetadata, error) {
	if meta.EffectiveInterval == nil && meta.KnownAt == nil {
		return existing, nil
	}
	if prev, ok := existing[id]; ok && !prev.Equal(meta) {
		return existing, fmt.Errorf("%w: conflicting bitemporal metadata for %q", domaincore.ErrConflictingID, id)
	}
	out := make(map[string]space.BitemporalMetadata, len(existing)+1)
	for key, value := range existing {
		out[key] = value.Clone()
	}
	out[id] = meta.Clone()
	return out, nil
}

func resolveIngestSpacePath(dom space.SpaceDomain, candidates ...string) (string, error) {
	owner := ""
	if dom.State.SpacePath != "" {
		normalized, err := domaincore.NormalizeSpacePath(dom.State.SpacePath)
		if err != nil {
			return "", err
		}
		owner = normalized
	}
	for _, raw := range candidates {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		normalized, err := domaincore.NormalizeSpacePath(trimmed)
		if err != nil {
			return "", err
		}
		if owner == "" {
			owner = normalized
			continue
		}
		if normalized != owner {
			return "", fmt.Errorf("%w: space path %q does not match owning space %q", domaincore.ErrInvalidInput, normalized, owner)
		}
	}
	if owner == "" {
		return "", fmt.Errorf("%w: space_path is required", domaincore.ErrInvalidInput)
	}
	return owner, nil
}

func nextActorSequence(state domaincore.SpaceState) uint64 {
	assigned := state.NextSeq
	if assigned == 0 {
		assigned = 1
	}
	bump := func(seq uint64) {
		if seq >= assigned {
			assigned = seq + 1
		}
	}
	for _, obs := range state.Ledger.Observations {
		bump(obs.Seq)
	}
	for _, claim := range state.Ledger.Claims {
		bump(claim.Seq)
	}
	for _, link := range state.Ledger.MentionLinks {
		bump(link.Seq)
	}
	for _, tombstone := range state.Ledger.Tombstones {
		bump(tombstone.Seq)
	}
	if assigned == 0 {
		assigned = 1
	}
	return assigned
}

func (l *Logic) IngestObservation(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.IngestObservationReq,
) (space.SpaceDomain, error) {
	_ = ctrl
	owner, err := resolveIngestSpacePath(dom, req.SpacePath, req.Observation.SpacePath)
	if err != nil {
		return clearEvalCache(dom), err
	}
	meta, err := normalizeBitemporalMetadata(req.EffectiveInterval, req.KnownAt)
	if err != nil {
		return clearEvalCache(dom), err
	}
	base, err := initializeSpace(dom, owner)
	if err != nil {
		return clearEvalCache(dom), err
	}
	obs := req.Observation
	obs.SpacePath = owner
	nextState := base.State
	nextState.SpacePath = owner
	if _, exists := nextState.Ledger.Observations[obs.ID]; !exists {
		obs.Seq = nextActorSequence(nextState)
		nextState.NextSeq = obs.Seq + 1
	}
	ledger, err := domaincore.AppendObservation(nextState.Ledger, obs)
	if err != nil {
		return clearEvalCache(dom), err
	}
	nextState.Ledger = ledger
	obsMeta, err := applyBitemporalMetadata(base.ObservationMetadata, obs.ID, meta)
	if err != nil {
		return clearEvalCache(dom), err
	}
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.ObservationMetadata = obsMeta
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	if len(req.AncestorOntologies) > 0 {
		nextDom.AncestorOntologies = space.CloneOntologyLayers(req.AncestorOntologies)
	}
	nextDom.RebuildSchemaIndexes()
	nextDom.EvalSnapCache = nil
	return nextDom, nil
}

func (l *Logic) IngestClaim(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.IngestClaimReq,
) (space.SpaceDomain, error) {
	_ = ctrl
	owner, err := resolveIngestSpacePath(dom, req.SpacePath)
	if err != nil {
		return clearEvalCache(dom), err
	}
	meta, err := normalizeBitemporalMetadata(req.EffectiveInterval, req.KnownAt)
	if err != nil {
		return clearEvalCache(dom), err
	}
	base, err := initializeSpace(dom, owner)
	if err != nil {
		return clearEvalCache(dom), err
	}
	claim := req.Claim
	nextState := base.State
	nextState.SpacePath = owner
	if _, exists := nextState.Ledger.Claims[claim.ID]; !exists {
		claim.Seq = nextActorSequence(nextState)
		nextState.NextSeq = claim.Seq + 1
	}
	ancestors := req.AncestorOntologies
	if len(ancestors) == 0 {
		ancestors = base.AncestorOntologies
	}
	onto := effectiveOntology(ancestors, nextState, "")
	ledger, err := domaincore.AppendClaim(nextState.Ledger, onto, claim)
	if err != nil {
		return clearEvalCache(dom), err
	}
	nextState.Ledger = ledger
	claimMeta, err := applyBitemporalMetadata(base.ClaimMetadata, claim.ID, meta)
	if err != nil {
		return clearEvalCache(dom), err
	}
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.ClaimMetadata = claimMeta
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	if len(req.AncestorOntologies) > 0 {
		nextDom.AncestorOntologies = space.CloneOntologyLayers(req.AncestorOntologies)
	}
	nextDom.RebuildSchemaIndexes()
	nextDom.EvalSnapCache = nil
	return nextDom, nil
}

func (l *Logic) DecideIngestObservation(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.IngestObservationReq,
) (space.SpaceDomain, error) {
	return l.IngestObservation(ctrl, dom, req)
}

func (l *Logic) DecideIngestClaim(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.IngestClaimReq,
) (space.SpaceDomain, error) {
	return l.IngestClaim(ctrl, dom, req)
}

func (l *Logic) QuerySchemaDependencies(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.QuerySchemaDepsReq,
) (*space.QuerySchemaDepsResp, error) {
	_ = ctrl
	if req.Limit <= 0 {
		return nil, fmt.Errorf("%w: limit must be positive", domaincore.ErrInvalidInput)
	}
	entityIDs, err := parseSchemaDepsEntityIDs(req.EntityIDs)
	if err != nil {
		return nil, err
	}
	cursorKey, hasCursor, err := decodeSchemaDepsCursor(req.Cursor, req.AsOfSeq)
	if err != nil {
		return nil, err
	}
	resp := &space.QuerySchemaDepsResp{}
	cut, emptyCut := schemaQueryCut(req.AsOfSeq, resp)
	if emptyCut {
		return resp, nil
	}
	dom.EnsureSchemaIndexes()
	state := dom.State
	view := newSchemaCutView(dom, cut)
	entitySet, keys := schemaViewKeys(view, entityIDs)
	limit := min(req.Limit, maxQueryScanRows)
	facts, rowsRead, truncated, nextCursor := collectSchemaDepsFacts(
		state, dom.SchemaSubjectIndex, view, entitySet, keys, cursorKey, hasCursor, req.AsOfSeq, limit,
	)
	resp.Facts = facts
	resp.RowsRead = rowsRead
	resp.Truncated = truncated
	resp.NextCursor = nextCursor
	return resp, nil
}

func schemaQueryCut(asOf *uint64, resp *space.QuerySchemaDepsResp) (uint64, bool) {
	if asOf == nil {
		return 0, false
	}
	cut := *asOf
	echo := cut
	resp.AsOfSeq = &echo
	return cut, cut == 0
}

func newSchemaCutView(dom space.SpaceDomain, cut uint64) *schemaCutView {
	return &schemaCutView{
		ledger:         dom.State.Ledger,
		mentionIndex:   dom.SchemaMentionLinkIndex,
		tombstoneIndex: dom.SchemaTombstoneIndex,
		cut:            cut,
	}
}

func collectSchemaDepsFacts(
	state domaincore.SpaceState,
	subjectIndex map[string][]string,
	view *schemaCutView,
	entitySet map[string]bool,
	keys []string,
	cursorKey schemaPostingKey,
	hasCursor bool,
	asOf *uint64,
	limit int,
) ([]domaincore.SignedFactRecord, int, bool, string) {
	buckets, positions := schemaQueryBuckets(state, subjectIndex, keys, cursorKey, hasCursor)
	var facts []domaincore.SignedFactRecord
	rowsRead := 0
	truncated := false
	lastKey := schemaPostingKey{}
	haveLast := false
	for {
		bestBucket, bestSeq, bestID, found := nextSchemaPosting(buckets, positions, state.Ledger.Claims)
		if !found {
			break
		}
		if asOf != nil && bestSeq > *asOf {
			break
		}
		if len(facts) >= limit || rowsRead >= maxQueryScanRows {
			if haveLast && schemaPostingWithinCut(view, bestSeq) {
				truncated = true
				return facts, rowsRead, truncated, encodeSchemaDepsCursor(lastKey.seq, lastKey.claimID, asOf)
			}
			break
		}
		positions[bestBucket]++
		rowsRead++
		lastKey = schemaPostingKey{seq: bestSeq, claimID: bestID}
		haveLast = true
		if fact, ok := schemaGroundFactForPosting(state, view, entitySet, bestID); ok {
			facts = append(facts, fact)
		}
	}
	return facts, rowsRead, truncated, ""
}

func schemaQueryBuckets(
	state domaincore.SpaceState,
	subjectIndex map[string][]string,
	keys []string,
	cursorKey schemaPostingKey,
	hasCursor bool,
) ([][]string, []int) {
	buckets := make([][]string, len(keys))
	positions := make([]int, len(keys))
	for i, key := range keys {
		buckets[i] = subjectIndex[key]
		if hasCursor && len(buckets[i]) > 0 {
			positions[i] = seekSchemaBucketAfter(buckets[i], state.Ledger.Claims, cursorKey)
		}
	}
	return buckets, positions
}

func nextSchemaPosting(
	buckets [][]string,
	positions []int,
	claims map[string]domaincore.Claim,
) (int, uint64, string, bool) {
	bestBucket := -1
	var bestSeq uint64
	var bestID string
	for bi := range buckets {
		if positions[bi] >= len(buckets[bi]) {
			continue
		}
		id := buckets[bi][positions[bi]]
		seq := claims[id].Seq
		if bestBucket == -1 || seq < bestSeq || (seq == bestSeq && id < bestID) {
			bestBucket, bestSeq, bestID = bi, seq, id
		}
	}
	return bestBucket, bestSeq, bestID, bestBucket != -1
}

func schemaGroundFactForPosting(
	state domaincore.SpaceState,
	view *schemaCutView,
	entitySet map[string]bool,
	claimID string,
) (domaincore.SignedFactRecord, bool) {
	claim, ok := state.Ledger.Claims[claimID]
	if !ok || !isSchemaDependencyPredicate(claim.Predicate) {
		return domaincore.SignedFactRecord{}, false
	}
	if !schemaClaimSubjectMatchesView(claim, view, entitySet) {
		return domaincore.SignedFactRecord{}, false
	}
	return groundedSchemaFact(state, view, claimID)
}

func parseSchemaDepsEntityIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: entity_ids are required", domaincore.ErrInvalidInput)
	}
	entityIDs := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, raw := range ids {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("%w: entity id must not be blank", domaincore.ErrInvalidInput)
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			entityIDs = append(entityIDs, trimmed)
		}
	}
	return entityIDs, nil
}

func seekSchemaBucketAfter(
	bucket []string,
	claims map[string]domaincore.Claim,
	key schemaPostingKey,
) int {
	lo, hi := 0, len(bucket)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		id := bucket[mid]
		seq := claims[id].Seq
		if seq < key.seq || (seq == key.seq && id <= key.claimID) {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func schemaViewKeys(view *schemaCutView, entityIDs []string) (map[string]bool, []string) {
	entitySet := make(map[string]bool, len(entityIDs)*2)
	keySet := make(map[string]bool, len(entityIDs)*2)
	keys := make([]string, 0, len(entityIDs))
	addKey := func(key string) {
		if key == "" || keySet[key] {
			return
		}
		keySet[key] = true
		keys = append(keys, key)
	}
	for _, id := range entityIDs {
		cluster := resolveSchemaCluster(view, id)
		entitySet[id] = true
		addKey(id)
		if cluster.canonical != "" {
			entitySet[cluster.canonical] = true
			addKey(cluster.canonical)
		}
		for _, member := range cluster.members {
			entitySet[member] = true
			addKey(member)
		}
	}
	return entitySet, keys
}

func schemaClaimSubjectMatchesView(
	claim domaincore.Claim,
	view *schemaCutView,
	entitySet map[string]bool,
) bool {
	if len(claim.ArgMentionIDs) == 0 || slices.Contains(claim.ScalarArgIndexes, 0) {
		return false
	}
	subject := strings.TrimSpace(claim.ArgMentionIDs[0])
	if subject == "" {
		return false
	}
	return entitySet[subject] || entitySet[schemaCanonical(view, subject)]
}

type schemaCluster struct {
	canonical string
	members   []string
}

type schemaCutView struct {
	ledger         domaincore.SpaceLedger
	mentionIndex   map[string][]string
	tombstoneIndex map[string][]string
	cut            uint64

	clusterMemo       map[string]schemaCluster
	linkActiveMemo    map[string]bool
	obsActiveMemo     map[string]bool
	claimActiveMemo   map[string]bool
	tombEffectiveMemo map[string]bool
	rootsMemo         map[string][]string
	rootsCached       map[string]bool
}

func schemaPostingWithinCut(v *schemaCutView, seq uint64) bool {
	return v.cut == 0 || seq <= v.cut
}

func resolveSchemaCluster(v *schemaCutView, raw string) schemaCluster {
	if raw == "" {
		return schemaCluster{canonical: raw}
	}
	if v.clusterMemo != nil {
		if cluster, ok := v.clusterMemo[raw]; ok {
			return cluster
		}
	}
	if len(v.mentionIndex[raw]) == 0 {
		return schemaCluster{canonical: raw}
	}
	visited := schemaSameAsComponent(v, raw)
	members := make([]string, 0, len(visited))
	for member := range visited {
		members = append(members, member)
	}
	slices.Sort(members)
	conflict := schemaComponentHasCannotLink(v, members, visited)
	cluster := schemaCluster{canonical: members[0], members: members}
	if conflict {
		cluster = schemaCluster{canonical: raw, members: []string{raw}}
	}
	if v.clusterMemo == nil {
		v.clusterMemo = make(map[string]schemaCluster)
	}
	v.clusterMemo[raw] = cluster
	if !conflict {
		for _, member := range members {
			v.clusterMemo[member] = cluster
		}
	}
	return cluster
}

func schemaSameAsComponent(v *schemaCutView, raw string) map[string]bool {
	visited := map[string]bool{raw: true}
	queue := []string{raw}
	for head := 0; head < len(queue); head++ {
		current := queue[head]
		for _, linkID := range v.mentionIndex[current] {
			other, ok := schemaSameAsNeighbor(v, linkID, current)
			if !ok || visited[other] {
				continue
			}
			visited[other] = true
			queue = append(queue, other)
		}
	}
	return visited
}

func schemaSameAsNeighbor(v *schemaCutView, linkID, current string) (string, bool) {
	link, ok := v.ledger.MentionLinks[linkID]
	if !ok || link.Kind != domaincore.MentionSameAs || !schemaMentionLinkActive(v, linkID) {
		return "", false
	}
	other := link.RightMentionID
	if link.LeftMentionID != current {
		other = link.LeftMentionID
	}
	return other, other != ""
}

func schemaComponentHasCannotLink(v *schemaCutView, members []string, visited map[string]bool) bool {
	for _, member := range members {
		for _, linkID := range v.mentionIndex[member] {
			link, ok := v.ledger.MentionLinks[linkID]
			if !ok || link.Kind != domaincore.MentionCannotLink || !schemaMentionLinkActive(v, linkID) {
				continue
			}
			if visited[link.LeftMentionID] && visited[link.RightMentionID] {
				return true
			}
		}
	}
	return false
}

func schemaCanonical(v *schemaCutView, raw string) string {
	return resolveSchemaCluster(v, raw).canonical
}

func schemaMentionLinkActive(v *schemaCutView, linkID string) bool {
	if v.linkActiveMemo != nil {
		if active, ok := v.linkActiveMemo[linkID]; ok {
			return active
		}
	}
	link, ok := v.ledger.MentionLinks[linkID]
	active := ok && schemaPostingWithinCut(v, link.Seq) && schemaObservationActive(v, link.ObsID) &&
		!schemaHasEffectiveTombstone(v, domaincore.TargetMentionLink, linkID)
	if v.linkActiveMemo == nil {
		v.linkActiveMemo = make(map[string]bool)
	}
	v.linkActiveMemo[linkID] = active
	return active
}

func schemaObservationActive(v *schemaCutView, obsID string) bool {
	if v.obsActiveMemo != nil {
		if active, ok := v.obsActiveMemo[obsID]; ok {
			return active
		}
	}
	obs, ok := v.ledger.Observations[obsID]
	active := ok && schemaPostingWithinCut(v, obs.Seq) &&
		!schemaHasEffectiveTombstone(v, domaincore.TargetObservation, obsID)
	if v.obsActiveMemo == nil {
		v.obsActiveMemo = make(map[string]bool)
	}
	v.obsActiveMemo[obsID] = active
	return active
}

func schemaClaimActive(v *schemaCutView, claimID string) bool {
	if v.claimActiveMemo != nil {
		if active, ok := v.claimActiveMemo[claimID]; ok {
			return active
		}
	}
	claim, ok := v.ledger.Claims[claimID]
	active := ok && schemaPostingWithinCut(v, claim.Seq) && schemaObservationActive(v, claim.ObsID) &&
		!schemaHasEffectiveTombstone(v, domaincore.TargetClaim, claimID)
	if v.claimActiveMemo == nil {
		v.claimActiveMemo = make(map[string]bool)
	}
	v.claimActiveMemo[claimID] = active
	return active
}

func schemaHasEffectiveTombstone(v *schemaCutView, kind domaincore.TombstoneTargetKind, targetID string) bool {
	ids := v.tombstoneIndex[space.SchemaTombstoneTargetKey(kind, targetID)]
	for _, id := range ids {
		if schemaTombstoneEffective(v, id) {
			return true
		}
	}
	return false
}

func schemaTombstoneEffective(v *schemaCutView, id string) bool {
	visiting := make(map[string]bool)
	return schemaEvalTombstoneEffective(v, id, visiting)
}

func schemaEvalTombstoneEffective(v *schemaCutView, id string, visiting map[string]bool) bool {
	if len(visiting) == 0 && v.tombEffectiveMemo != nil {
		if effective, ok := v.tombEffectiveMemo[id]; ok {
			return effective
		}
	}
	tombstone, ok := v.ledger.Tombstones[id]
	if !ok || !schemaPostingWithinCut(v, tombstone.Seq) || visiting[id] {
		return false
	}
	visiting[id] = true
	effective := true
	for _, retractorID := range v.tombstoneIndex[space.SchemaTombstoneTargetKey(domaincore.TargetTombstone, id)] {
		if schemaEvalTombstoneEffective(v, retractorID, visiting) {
			effective = false
			break
		}
	}
	delete(visiting, id)
	if len(visiting) == 0 {
		if v.tombEffectiveMemo == nil {
			v.tombEffectiveMemo = make(map[string]bool)
		}
		v.tombEffectiveMemo[id] = effective
	}
	return effective
}

func schemaIndependentRoots(v *schemaCutView, obsID string) []string {
	if v.rootsCached != nil && v.rootsCached[obsID] {
		return v.rootsMemo[obsID]
	}
	roots := schemaComputeIndependentRoots(v, obsID)
	if v.rootsMemo == nil {
		v.rootsMemo = make(map[string][]string)
		v.rootsCached = make(map[string]bool)
	}
	v.rootsMemo[obsID] = roots
	v.rootsCached[obsID] = true
	return roots
}

func schemaComputeIndependentRoots(v *schemaCutView, obsID string) []string {
	if !schemaObservationActive(v, obsID) {
		return nil
	}
	queue := []string{obsID}
	visited := make(map[string]bool)
	roots := make(map[string]bool)
	for head := 0; head < len(queue); head++ {
		current := queue[head]
		if visited[current] {
			continue
		}
		visited[current] = true
		obs, ok := v.ledger.Observations[current]
		if !ok || !schemaObservationActive(v, current) {
			continue
		}
		if len(obs.CitesObsIDs) == 0 {
			if obs.SourceKind == domaincore.SourceDirectRecord || obs.SourceKind == domaincore.SourceFirsthandWitness {
				roots[current] = true
			}
			continue
		}
		queue = append(queue, obs.CitesObsIDs...)
	}
	if len(roots) == 0 {
		return nil
	}
	out := make([]string, 0, len(roots))
	for id := range roots {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func groundedSchemaFact(
	state domaincore.SpaceState,
	view *schemaCutView,
	claimID string,
) (domaincore.SignedFactRecord, bool) {
	if !schemaClaimActive(view, claimID) {
		return domaincore.SignedFactRecord{}, false
	}
	claim, ok := state.Ledger.Claims[claimID]
	if !ok {
		return domaincore.SignedFactRecord{}, false
	}
	roots := schemaIndependentRoots(view, claim.ObsID)
	if len(roots) == 0 {
		return domaincore.SignedFactRecord{}, false
	}
	args := slices.Clone(claim.ArgMentionIDs)
	scalar := make(map[int]bool, len(claim.ScalarArgIndexes))
	for _, idx := range claim.ScalarArgIndexes {
		scalar[idx] = true
	}
	for i := range args {
		if scalar[i] {
			continue
		}
		if resolved := schemaCanonical(view, args[i]); resolved != "" {
			args[i] = resolved
		}
	}
	origin := state.SpacePath
	namespaced := make([]string, 0, len(roots))
	for _, root := range roots {
		namespaced = append(namespaced, namespaceQueryRoot(origin, root))
	}
	return domaincore.SignedFactRecord{
		Predicate:        claim.Predicate,
		Args:             args,
		EntityArgIndexes: queryNonScalarIndexes(len(args), claim.ScalarArgIndexes),
		Polarity:         claim.Polarity,
		NamespacedRoots:  namespaced,
		OriginSpacePath:  origin,
		ClaimID:          claim.ID,
	}, true
}

func (l *Logic) ReserveProcessSpawn(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ReserveProcessSpawnReq,
) (space.SpaceDomain, *space.ReserveProcessSpawnResp, error) {
	_ = ctrl
	return reserveProcessSpawnPure(dom, req)
}

func (l *Logic) MarkProcessSpawnActivated(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.MarkProcessSpawnActivatedReq,
) (space.SpaceDomain, *space.MarkProcessSpawnActivatedResp, error) {
	_ = ctrl
	return markProcessSpawnActivatedPure(dom, req)
}

func (l *Logic) ReleaseFailedSpawnReservation(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ReleaseFailedSpawnReservationReq,
) (space.SpaceDomain, *space.ReleaseFailedSpawnReservationResp, error) {
	_ = ctrl
	return releaseFailedSpawnReservationPure(dom, req)
}

func (l *Logic) MarkProcessSpawnTerminated(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.MarkProcessSpawnTerminatedReq,
) (space.SpaceDomain, *space.MarkProcessSpawnTerminatedResp, error) {
	_ = ctrl
	return markProcessSpawnTerminatedPure(dom, req)
}

func (l *Logic) ListActiveProcessSpawns(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ListProcessSpawnsReq,
) (*space.ListProcessSpawnsResp, error) {
	_ = ctrl
	return listProcessSpawnsByStatusPure(dom, req, space.SpawnStatusActive)
}

func (l *Logic) ListPendingProcessSpawns(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ListProcessSpawnsReq,
) (*space.ListProcessSpawnsResp, error) {
	_ = ctrl
	return listProcessSpawnsByStatusPure(dom, req, space.SpawnStatusPendingActivation)
}

func mapDomainErrCode(err error) string {
	switch {
	case errors.Is(err, domaincore.ErrGovernanceHumanOnly):
		return "GOVERNANCE_HUMAN_ONLY"
	case errors.Is(err, domaincore.ErrPermissionDenied):
		return "PERMISSION_DENIED"
	case errors.Is(err, domaincore.ErrEntityNotFound):
		return "ENTITY_NOT_FOUND"
	case errors.Is(err, domaincore.ErrStaleLinkVersion):
		return "STALE_LINK_VERSION"
	case errors.Is(err, domaincore.ErrPredicateConflict):
		return "PREDICATE_CONFLICT"
	case errors.Is(err, domaincore.ErrInvalidInput):
		return "INVALID_INPUT"
	case errors.Is(err, domaincore.ErrPeerLinkNotFound):
		return "NOT_FOUND"
	case errors.Is(err, domaincore.ErrSpaceNotFound):
		return "NOT_FOUND"
	case errors.Is(err, domaincore.ErrPendingNotFound):
		return "PENDING_NOT_FOUND"
	case errors.Is(err, domaincore.ErrRevisionNotFound):
		return "REVISION_NOT_FOUND"
	case errors.Is(err, domaincore.ErrInvalidSpacePath):
		return "INVALID_SPACE_PATH"
	case errors.Is(err, domaincore.ErrAgentModeReadOnly):
		return "AGENT_MODE_READ_ONLY"
	case errors.Is(err, domaincore.ErrReviewCommentEmpty):
		return "REVIEW_COMMENT_REQUIRED"
	case errors.Is(err, domaincore.ErrEmptyMutation):
		return "EMPTY_MUTATION"
	case errors.Is(err, domaincore.ErrConflictingID):
		return "CONFLICT"
	default:
		return "INVALID_INPUT"
	}
}
