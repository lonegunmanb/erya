package domain

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/space"
	domaincore "github.com/lonegunmanb/erya/internal/domain"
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

func (l *Logic) DecideApplyMutation(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ApplyMutationReq,
) (space.SpaceDomain, space.MutOutcome, *space.ApplyMutationResp, error) {
	base, err := initializeSpace(dom, req.SpacePath)
	if err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	diffMax := req.WriteDiffMaxFacts
	if diffMax <= 0 {
		diffMax = defaultWriteDiffMaxFacts
	}
	evalOpts := domaincore.EvalOptions{MaxCreatedFacts: diffMax}
	prevSnap, prevErr := snapshotState(req.AncestorOntologies, base.State, req.Mutation.CaseID, evalOpts)
	if prevErr != nil && !errors.Is(prevErr, domaincore.ErrEvalFactLimitExceeded) {
		return dom, space.MutRejected, rejectedMutationResp(prevErr), nil
	}
	nextState, result, err := applyMutationWithGate(req, base.State, diffMax)
	if err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	committed := result.Outcome == domaincore.OutcomeCommitted
	needsReeval := false
	nextSnap := domaincore.EvalSnapshot{}
	if committed {
		nextSnap, err = snapshotState(req.AncestorOntologies, nextState, req.Mutation.CaseID, evalOpts)
		if err != nil && !errors.Is(err, domaincore.ErrEvalFactLimitExceeded) {
			return dom, space.MutRejected, rejectedMutationResp(err), nil
		}
		needsReeval = result.NeedsReeval || prevErr != nil || err != nil
	}
	events := mutationEvents(nextState.SpacePath, req, prevSnap, nextSnap, result, needsReeval)
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	nextDom.LastEvents = events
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

func applyMutationWithGate(req space.ApplyMutationReq, state domaincore.SpaceState, diffMax int) (domaincore.SpaceState, domaincore.ApplyResult, error) {
	return domaincore.ApplySpaceMutationV2(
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
		return dom, space.ReviewDenied, rejectedReviewResp(err), nil
	}
	caseID := pendingCaseID(base.State, req.PendingID)
	prevSnap, err := snapshotState(req.AncestorOntologies, base.State, caseID, domaincore.EvalOptions{})
	if err != nil {
		return dom, space.ReviewDenied, rejectedReviewResp(err), nil
	}
	nextState, result, err := domaincore.ReviewPendingRevision(
		req.Catalog, req.AncestorOntologies, base.State,
		req.Reviewer, req.PendingID, req.Approve, req.Comment,
	)
	if err != nil {
		return dom, space.ReviewDenied, rejectedReviewResp(err), nil
	}
	nextSnap, err := snapshotState(req.AncestorOntologies, nextState, caseID, domaincore.EvalOptions{})
	if err != nil {
		return dom, space.ReviewDenied, rejectedReviewResp(err), nil
	}
	events := domaincore.DiffCognitiveEvents(nextState.SpacePath, req.Reviewer, prevSnap, nextSnap, result)
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	nextDom.LastEvents = events
	outcome := reviewOutcome(result.Outcome)
	if outcome == space.ReviewDenied {
		return dom, outcome, &space.ReviewPendingResp{Accepted: false}, nil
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
		return dom, space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	prevSnap, err := snapshotState(req.AncestorOntologies, base.State, "", domaincore.EvalOptions{})
	if err != nil {
		return dom, space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	nextState, result, err := domaincore.RollbackAgentBatch(
		req.Catalog, req.AncestorOntologies, base.State, req.Admin, req.Req,
	)
	if err != nil {
		return dom, space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	if result.RollbackRevision == nil {
		return dom, space.RollbackNoOp, &space.RollbackBotResp{Accepted: true, Result: result}, nil
	}
	nextSnap, err := snapshotState(req.AncestorOntologies, nextState, "", domaincore.EvalOptions{})
	if err != nil {
		return dom, space.RollbackDenied, rejectedRollbackResp(err), nil
	}
	events := rollbackEvents(nextState.SpacePath, req, result, prevSnap, nextSnap)
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.QueryIndex = domaincore.BuildQueryIndex(nextState)
	nextDom.LastEvents = events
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
	if !activity.IsClaimActive(claimID) {
		return domaincore.SignedFactRecord{}, false
	}
	claim, ok := state.Ledger.Claims[claimID]
	if !ok {
		return domaincore.SignedFactRecord{}, false
	}
	roots := domaincore.ResolveIndependentRoots(state.Ledger, claim.ObsID, 0)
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
	if len(scalar) == 0 {
		out := make([]int, 0, argCount)
		for i := 0; i < argCount; i++ {
			out = append(out, i)
		}
		return out
	}
	skip := make(map[int]bool, len(scalar))
	for _, idx := range scalar {
		skip[idx] = true
	}
	out := make([]int, 0, argCount-len(scalar))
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
	default:
		return "INVALID_INPUT"
	}
}
