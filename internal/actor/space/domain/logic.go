package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/space"
	domaincore "github.com/lonegunmanb/erya/internal/domain"
)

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
	prevSnap, err := snapshotState(req.AncestorOntologies, base.State, req.Mutation.CaseID, domaincore.EvalOptions{})
	if err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	nextState, result, err := domaincore.ApplySpaceMutationWithOrigin(
		req.Catalog, req.AncestorOntologies, base.State, req.Principal,
		req.ViaSymlink, req.Summary, req.Mutation,
		domaincore.PendingOrigin{
			FromSpace:        req.FromSpace,
			NotifyViaSpace:   req.NotifyViaSpace,
			NotifyLinkID:     req.NotifyLinkID,
			HoistOpID:        req.HoistOpID,
			HoistOldHostPath: req.HoistOldHostPath,
			HoistNewHostPath: req.HoistNewHostPath,
			HoistOldEntityID: req.HoistOldEntityID,
			HoistNewAnchorID: req.HoistNewAnchorID,
		},
	)
	if err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	nextSnap, err := snapshotState(req.AncestorOntologies, nextState, req.Mutation.CaseID, domaincore.EvalOptions{})
	if err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	events := domaincore.DiffCognitiveEvents(nextState.SpacePath, req.Principal, prevSnap, nextSnap, result)
	nextDom := base.Clone()
	nextDom.State = nextState
	nextDom.LastEvents = events
	outcome := applyOutcome(result.Outcome)
	if result.Outcome == domaincore.OutcomeCommitted {
		if stageProjection(
			req.Catalog, req.AncestorOntologies, req.NotifyViaSpace, req.NotifyLinkID,
			ctrl, &nextDom, nextState,
		) {
			outcome = space.MutCommittedWithProj
		}
	}
	return nextDom, outcome, &space.ApplyMutationResp{
		Accepted: result.Outcome != domaincore.OutcomeRejected,
		Result:   result,
		Events:   events,
	}, nil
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
	default:
		return nil, fmt.Errorf("space: unknown query kind %q", req.Kind)
	}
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
	case errors.Is(err, domaincore.ErrGovernanceHumanOnly), errors.Is(err, domaincore.ErrPermissionDenied):
		return "PERMISSION_DENIED"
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
