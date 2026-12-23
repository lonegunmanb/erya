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
	if writeThroughFenceRejected(base, req) {
		return dom, space.MutRejected, rejectedMutationResp(domaincore.ErrStaleSymlinkEpoch), nil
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
	nextDom.LastEvents = events
	outcome := applyOutcome(result.Outcome)
	if committed {
		if stageProjection(
			req.Catalog, req.AncestorOntologies, req.NotifyViaSpace, req.NotifyLinkID,
			ctrl, &nextDom, nextState,
		) {
			outcome = space.MutCommittedWithProj
		}
	}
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
	origin := domaincore.PendingOrigin{
		FromSpace:        req.FromSpace,
		NotifyViaSpace:   req.NotifyViaSpace,
		NotifyLinkID:     req.NotifyLinkID,
		HoistOpID:        req.HoistOpID,
		HoistOldHostPath: req.HoistOldHostPath,
		HoistNewHostPath: req.HoistNewHostPath,
		HoistOldEntityID: req.HoistOldEntityID,
		HoistNewAnchorID: req.HoistNewAnchorID,
	}
	if req.UseV2WriteGate {
		return domaincore.ApplySpaceMutationV2WithOrigin(
			req.Catalog, req.AncestorOntologies, state, req.Principal,
			req.ViaSymlink, req.Summary, req.Mutation, diffMax, origin,
		)
	}
	return domaincore.ApplySpaceMutationWithOrigin(
		req.Catalog, req.AncestorOntologies, state, req.Principal,
		req.ViaSymlink, req.Summary, req.Mutation, origin,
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
	nextDom.LastEvents = events
	outcome := reviewOutcome(result.Outcome)
	if outcome == space.ReviewDenied {
		return dom, outcome, &space.ReviewPendingResp{Accepted: false}, nil
	}
	if outcome == space.ReviewApproved {
		pending, ok := findPendingRevision(base.State.PendingQueue, req.PendingID)
		if ok && pending.NotifyViaSpace == req.NotifyViaSpace && pending.NotifyLinkID == req.NotifyLinkID &&
			stageProjection(
				req.Catalog, req.AncestorOntologies, req.NotifyViaSpace, req.NotifyLinkID,
				ctrl, &nextDom, nextState,
			) {
			outcome = space.ReviewApprovedWithProj
		}
	}
	return nextDom, outcome, &space.ReviewPendingResp{
		Accepted: true,
		Result:   result,
		Events:   events,
	}, nil
}

func findPendingRevision(queue []domaincore.PendingRevision, pendingID string) (domaincore.PendingRevision, bool) {
	for _, pending := range queue {
		if pending.ID == pendingID {
			return pending, true
		}
	}
	return domaincore.PendingRevision{}, false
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
	nextDom.LastEvents = events
	return nextDom, space.RollbackDone, &space.RollbackBotResp{
		Accepted: true,
		Result:   result,
		Events:   events,
	}, nil
}

func (l *Logic) DecideReceiveProjection(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.ReceiveProjReq,
) (space.SpaceDomain, space.ReceiveProjOutcome, *space.ReceiveProjResp, error) {
	_ = ctrl
	if req.LinkID == "" {
		return dom, space.ProjStale, &space.ReceiveProjResp{Accepted: false}, nil
	}
	base, err := initializeSpace(dom, req.SpacePath)
	if err != nil {
		return dom, space.ProjStale, nil, err
	}
	lastEpoch := base.LinkEpochs[req.LinkID]
	if req.Epoch > 0 && req.Epoch < lastEpoch {
		return dom, space.ProjStale, &space.ReceiveProjResp{Accepted: false, StaleEpoch: true}, nil
	}
	if !req.Unlinked {
		if _, tombstoned := base.UnlinkedLinks[req.LinkID]; tombstoned {
			return dom, space.ProjStale, &space.ReceiveProjResp{Accepted: false, StaleEpoch: true}, nil
		}
	}
	nextState := base.State
	if req.Unlinked {
		nextState = nextState.Clone()
		delete(nextState.SymlinkProjections, req.LinkID)
		nextState.Adjacency = domaincore.AdjacencyIndex{}
	} else {
		nextState = domaincore.ApplySymlinkProjection(nextState, req.LinkID, req.Facts)
	}
	reconciled, flagged, err := reconcileProjection(req.AncestorOntologies, nextState)
	if err != nil {
		return dom, space.ProjStale, nil, err
	}
	nextDom := base.Clone()
	nextDom.State = reconciled
	if req.Unlinked {
		if nextDom.UnlinkedLinks == nil {
			nextDom.UnlinkedLinks = make(map[string]uint64)
		}
		if req.Epoch > nextDom.UnlinkedLinks[req.LinkID] {
			nextDom.UnlinkedLinks[req.LinkID] = req.Epoch
		}
	}
	if req.Epoch > lastEpoch {
		if nextDom.LinkEpochs == nil {
			nextDom.LinkEpochs = make(map[string]uint64)
		}
		nextDom.LinkEpochs[req.LinkID] = req.Epoch
	}
	return nextDom, space.ProjApplied, &space.ReceiveProjResp{
		Accepted:          true,
		FlaggedReceiptIDs: flagged,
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
	case space.QueryEvalSnapshot:
		onto := effectiveOntology(req.AncestorOntologies, state, req.CaseID)
		snap, err := domaincore.EvaluateSpace(
			onto, domaincore.EffectiveBaselineFacts(state), state.Ledger, req.EvalOpts,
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
		return queryEntitySlice(req, state)
	case space.QueryRevisions:
		return queryRevisions(req, state)
	case space.QueryActiveClaims:
		return queryActiveClaims(req, state)
	default:
		return nil, fmt.Errorf("space: unknown query kind %q", req.Kind)
	}
}

func queryIndexForState(state domaincore.SpaceState) *queryIndex {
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
	onto       domaincore.EffectiveOntology
	resp       *space.QuerySpaceResp
	candidates []string
	claimCount int
	rowsRead   int
	matched    int
	hasMore    bool
	nextOffset int
}

func entitySlicePageLen(s *entitySliceScan) int {
	return len(s.resp.Claims) + len(s.resp.TombstonedClaims) + len(s.resp.SpaceFacts)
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
			s.resp.Claims = append(s.resp.Claims, cloneClaim(claim))
		} else {
			s.resp.TombstonedClaims = append(s.resp.TombstonedClaims, claimID)
		}
	}
	return true
}

func entitySliceVisitFactAt(s *entitySliceScan, fact domaincore.BaselineFact, pos int) bool {
	if s.rowsRead >= maxQueryScanRows {
		s.hasMore = true
		s.nextOffset = pos
		return false
	}
	s.rowsRead++
	if !baselineFactTouchesEntities(fact, s.onto, s.idx.canon, s.entitySet) {
		return true
	}
	if entitySlicePageLen(s) >= s.req.MaxRows {
		s.hasMore = true
		s.nextOffset = pos
		return false
	}
	s.matched++
	s.resp.SpaceFacts = append(s.resp.SpaceFacts, cloneBaselineFact(fact))
	return true
}

func entitySliceScanFacts(s *entitySliceScan, skip int) bool {
	if !s.req.IncludeSpaceFacts {
		return true
	}
	ordinal := skip
	if skip < len(s.state.InheritedBaseline) {
		for _, fact := range s.state.InheritedBaseline[skip:] {
			if !entitySliceVisitFactAt(s, fact, s.claimCount+ordinal) {
				return false
			}
			ordinal++
		}
		skip = 0
	} else {
		skip -= len(s.state.InheritedBaseline)
	}
	for _, key := range slices.Sorted(maps.Keys(s.state.SymlinkProjections)) {
		facts := s.state.SymlinkProjections[key]
		if skip >= len(facts) {
			skip -= len(facts)
			ordinal += len(facts)
			continue
		}
		for _, fact := range facts[skip:] {
			if !entitySliceVisitFactAt(s, fact, s.claimCount+ordinal) {
				return false
			}
			ordinal++
		}
		skip = 0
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

func queryEntitySlice(req space.QuerySpaceReq, state domaincore.SpaceState) (*space.QuerySpaceResp, error) {
	if req.Offset < 0 {
		return nil, fmt.Errorf("%w: offset must be non-negative", domaincore.ErrInvalidInput)
	}
	if req.MaxRows <= 0 {
		return nil, fmt.Errorf("%w: max_rows must be positive", domaincore.ErrInvalidInput)
	}
	if len(req.EntityIDs) == 0 {
		return nil, fmt.Errorf("%w: entity_ids are required", domaincore.ErrInvalidInput)
	}
	idx := queryIndexForState(state)
	entitySet, err := canonicalEntitySet(req.EntityIDs, idx.canon)
	if err != nil {
		return nil, err
	}
	allowed, err := parseAllowedClaimIDs(req.AllowedClaimIDs)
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
		onto:       queryBaselineOntology(req.AncestorOntologies, state, req.CaseID),
		resp:       &space.QuerySpaceResp{},
		candidates: candidates,
		claimCount: len(candidates),
	}
	claimStart := min(req.Offset, scan.claimCount)
	factStart := 0
	if req.Offset > scan.claimCount {
		factStart = req.Offset - scan.claimCount
	}
	if entitySliceScanClaims(scan, claimStart) {
		entitySliceScanFacts(scan, factStart)
	}
	return entitySliceFinish(scan), nil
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

func baselineFactTouchesEntities(
	fact domaincore.BaselineFact,
	onto domaincore.EffectiveOntology,
	canon domaincore.MentionResolution,
	entitySet map[string]bool,
) bool {
	for _, idx := range domaincore.BaselineFactEntityRoleIndexes(fact, onto) {
		if idx < 0 || idx >= len(fact.Args) {
			continue
		}
		if entitySet[canonicalMention(canon, fact.Args[idx])] {
			return true
		}
	}
	return false
}

func queryBaselineOntology(
	ancestors []domaincore.OntologyLayer,
	state domaincore.SpaceState,
	caseID string,
) domaincore.EffectiveOntology {
	onto := effectiveOntology(ancestors, state, caseID)
	for i := len(state.Revisions) - 1; i >= 0; i-- {
		revOnto := state.Revisions[i].EffectiveOntology
		if revOnto == nil {
			continue
		}
		for name, term := range revOnto.Terms {
			if _, ok := onto.Terms[name]; !ok {
				onto.Terms[name] = term
			}
		}
		break
	}
	return onto
}

func cloneClaim(claim domaincore.Claim) domaincore.Claim {
	claim.ArgMentionIDs = slices.Clone(claim.ArgMentionIDs)
	claim.ScalarArgIndexes = slices.Clone(claim.ScalarArgIndexes)
	return claim
}

func cloneBaselineFact(fact domaincore.BaselineFact) domaincore.BaselineFact {
	fact.Args = slices.Clone(fact.Args)
	fact.RootObsIDs = slices.Clone(fact.RootObsIDs)
	fact.EntityRoleIndexes = slices.Clone(fact.EntityRoleIndexes)
	fact.EntityRoleKinds = slices.Clone(fact.EntityRoleKinds)
	return fact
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

func queryActiveClaims(req space.QuerySpaceReq, state domaincore.SpaceState) (*space.QuerySpaceResp, error) {
	if req.Offset < 0 || req.Limit <= 0 {
		return nil, fmt.Errorf("%w: offset must be non-negative and limit must be positive", domaincore.ErrInvalidInput)
	}
	idx := queryIndexForState(state)
	active := idx.activeClaimIDs
	total := len(active)
	start := min(req.Offset, total)
	count := min(req.Limit, total-start)
	if count > maxQueryScanRows {
		count = maxQueryScanRows
	}
	end := start + count
	claims := make([]domaincore.Claim, 0, count)
	for _, claimID := range active[start:end] {
		claims = append(claims, cloneClaim(state.Ledger.Claims[claimID]))
	}
	rowsRead := count
	resp := &space.QuerySpaceResp{
		Claims:   claims,
		Total:    total,
		HasMore:  end < total,
		RowsRead: rowsRead,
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
		onto, domaincore.EffectiveBaselineFacts(state), state.Ledger,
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
	return domaincore.EvaluateSpace(onto, domaincore.EffectiveBaselineFacts(state), state.Ledger, opts)
}

func stageProjection(
	cat domaincore.CatalogState,
	ancestors []domaincore.OntologyLayer,
	notifyViaSpace, notifyLinkID string,
	ctrl space.SpaceCtrl,
	nextDom *space.SpaceDomain,
	state domaincore.SpaceState,
) bool {
	if notifyViaSpace == "" || notifyLinkID == "" {
		return false
	}
	link, ok := cat.Symlinks[notifyLinkID]
	if !ok || !link.Active || link.ApprovedByUser == "" {
		removePendingProjection(nextDom, notifyViaSpace, notifyLinkID)
		return false
	}
	hostOnto := effectiveOntology(ancestors, state, "")
	facts, err := domaincore.BuildSymlinkProjection(hostOnto, state, link)
	if err != nil {
		removePendingProjection(nextDom, notifyViaSpace, notifyLinkID)
		return false
	}
	if nextDom.PendingProjections == nil {
		nextDom.PendingProjections = make(map[string]map[string]space.PendingProjPayload)
	}
	byLink := nextDom.PendingProjections[notifyViaSpace]
	if byLink == nil {
		byLink = make(map[string]space.PendingProjPayload)
		nextDom.PendingProjections[notifyViaSpace] = byLink
	}
	byLink[link.LinkID] = space.PendingProjPayload{
		LinkID: link.LinkID,
		Epoch:  link.Epoch,
		Facts:  facts,
	}
	if nextDom.DispatchedProjections != nil {
		if byVia := nextDom.DispatchedProjections[notifyViaSpace]; byVia != nil {
			delete(byVia, link.LinkID)
			if len(byVia) == 0 {
				delete(nextDom.DispatchedProjections, notifyViaSpace)
			}
		}
	}
	queued := 0
	for _, via := range ctrl.ProjectionQueue {
		if via == notifyViaSpace {
			queued++
		}
	}
	return queued < len(byLink)
}

func removePendingProjection(nextDom *space.SpaceDomain, via, linkID string) {
	byLink := nextDom.PendingProjections[via]
	if byLink == nil {
		return
	}
	delete(byLink, linkID)
	if len(byLink) == 0 {
		delete(nextDom.PendingProjections, via)
	}
}

func reconcileProjection(
	ancestors []domaincore.OntologyLayer,
	state domaincore.SpaceState,
) (domaincore.SpaceState, []string, error) {
	onto := effectiveOntology(ancestors, state, "")
	snap, err := domaincore.EvaluateSpace(
		onto, domaincore.EffectiveBaselineFacts(state), state.Ledger, domaincore.EvalOptions{},
	)
	if err != nil {
		return state, nil, err
	}
	inquiries, receipts, flagged, _, _ := domaincore.ReconcileInquiriesAndReceipts(
		state.Ledger, snap, state.Inquiries, state.Receipts,
	)
	slices.Sort(flagged)
	next := state.Clone()
	next.Inquiries = inquiries
	next.Receipts = receipts
	next.Adjacency = domaincore.RebuildSpaceAdjacency(onto, next)
	return next, flagged, nil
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
	case errors.Is(err, domaincore.ErrStaleSymlinkEpoch):
		return "STALE_EPOCH"
	case errors.Is(err, domaincore.ErrAgentModeReadOnly):
		return "AGENT_MODE_READ_ONLY"
	case errors.Is(err, domaincore.ErrReviewCommentEmpty):
		return "REVIEW_COMMENT_REQUIRED"
	case errors.Is(err, domaincore.ErrEmptyMutation):
		return "EMPTY_MUTATION"
	case errors.Is(err, domaincore.ErrInvalidSymlink), errors.Is(err, domaincore.ErrSymlinkReadOnly):
		return "INVALID_SYMLINK"
	default:
		return "INVALID_INPUT"
	}
}
