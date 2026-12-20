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
	if err := validateHostLinkFence(base, req); err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	prevSnap, err := snapshotState(req.AncestorOntologies, base.State, req.Mutation.CaseID, domaincore.EvalOptions{})
	if err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	nextState, result, err := domaincore.ApplySpaceMutation(
		req.Catalog, req.AncestorOntologies, base.State, req.Principal,
		req.ViaSymlink, req.Summary, req.Mutation,
	)
	if err != nil {
		return dom, space.MutRejected, rejectedMutationResp(err), nil
	}
	if result.Outcome == domaincore.OutcomeQueuedForReview && req.Hoist != nil {
		domaincore.AttachQueuedHoist(&nextState, &result, *req.Hoist)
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
		outcome = stageProjection(req, ctrl, &nextDom, nextState)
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
	_ = ctrl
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

func (l *Logic) DecideRefreshProjection(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	req space.RefreshProjReq,
) (space.SpaceDomain, space.RefreshProjOutcome, *space.RefreshProjResp, error) {
	base, err := initializeSpace(dom, req.SpacePath)
	if err != nil {
		return dom, space.RefreshRejected, &space.RefreshProjResp{Accepted: false, ErrorCode: mapDomainErrCode(err)}, nil
	}
	if ctrl.RevisionEpoch == 0 || req.NotifyViaSpace == "" || req.NotifyLinkID == "" {
		return dom, space.RefreshSkipped, &space.RefreshProjResp{Accepted: true}, nil
	}
	link, ok := req.Catalog.Symlinks[req.NotifyLinkID]
	if !ok || !link.Active || link.ViaSpacePath != req.NotifyViaSpace {
		return dom, space.RefreshSkipped, &space.RefreshProjResp{Accepted: true}, nil
	}
	nextDom := base.Clone()
	outcome := stageLinkProjection(
		req.AncestorOntologies, ctrl, &nextDom, nextDom.State, link, req.NotifyViaSpace,
	)
	if outcome == space.MutCommittedWithProj {
		return nextDom, space.RefreshQueued, &space.RefreshProjResp{Accepted: true, Queued: true}, nil
	}
	return nextDom, space.RefreshSkipped, &space.RefreshProjResp{Accepted: true}, nil
}

func (l *Logic) DecideApplyLinkFence(
	ctrl space.SpaceCtrl,
	dom space.SpaceDomain,
	rpc space.LinkFenceReq,
) (space.SpaceDomain, space.LinkFenceOutcome, *space.LinkFenceResp, error) {
	base, err := initializeSpace(dom, rpc.SpacePath)
	if err != nil {
		return dom, space.FenceRejected, &space.LinkFenceResp{Accepted: false}, err
	}
	next := base.Clone()
	if next.LinkFences == nil {
		next.LinkFences = make(map[string]domaincore.LinkFenceState)
	}
	for _, fence := range rpc.Links {
		if fence.LinkID == "" {
			continue
		}
		if current, ok := next.LinkFences[fence.LinkID]; !ok || fence.Epoch >= current.Epoch {
			next.LinkFences[fence.LinkID] = fence
		}
	}
	return next, space.FenceApplied, &space.LinkFenceResp{Accepted: true}, nil
}

func validateHostLinkFence(base space.SpaceDomain, req space.ApplyMutationReq) error {
	if req.ViaLinkID == "" {
		return nil
	}
	if fence, ok := base.LinkFences[req.ViaLinkID]; ok {
		if !fence.Active || fence.Epoch != req.ExpectedLinkEpoch || fence.HostSpacePath != base.State.SpacePath {
			return fmt.Errorf("%w: link %q fence epoch %d active=%t", domaincore.ErrStaleSymlinkEpoch, req.ViaLinkID, fence.Epoch, fence.Active)
		}
		return nil
	}
	link, ok := req.Catalog.Symlinks[req.ViaLinkID]
	if !ok || !link.Active || link.Epoch != req.ExpectedLinkEpoch || link.HostSpacePath != base.State.SpacePath {
		return fmt.Errorf("%w: link %q is not active at epoch %d", domaincore.ErrStaleSymlinkEpoch, req.ViaLinkID, req.ExpectedLinkEpoch)
	}
	return nil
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
	case space.QueryPreviewState:
		compact := domaincore.CompactSpaceStateForPreview(req.AncestorOntologies, state)
		return &space.QuerySpaceResp{State: &compact}, nil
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
	req space.ApplyMutationReq,
	ctrl space.SpaceCtrl,
	nextDom *space.SpaceDomain,
	state domaincore.SpaceState,
) space.MutOutcome {
	if req.NotifyViaSpace == "" || req.NotifyLinkID == "" {
		return space.MutCommitted
	}
	link, ok := req.Catalog.Symlinks[req.NotifyLinkID]
	if !ok {
		removePendingProjection(nextDom, req.NotifyViaSpace, req.NotifyLinkID)
		return space.MutCommitted
	}
	return stageLinkProjection(req.AncestorOntologies, ctrl, nextDom, state, link, req.NotifyViaSpace)
}

func stageLinkProjection(
	ancestors []domaincore.OntologyLayer,
	ctrl space.SpaceCtrl,
	nextDom *space.SpaceDomain,
	state domaincore.SpaceState,
	link domaincore.SymlinkDef,
	via string,
) space.MutOutcome {
	hostOnto := effectiveOntology(ancestors, state, "")
	facts, err := domaincore.BuildSymlinkProjection(hostOnto, state, link)
	if err != nil {
		removePendingProjection(nextDom, via, link.LinkID)
		return space.MutCommitted
	}
	if nextDom.PendingProjections == nil {
		nextDom.PendingProjections = make(map[string]map[string]space.PendingProjPayload)
	}
	byLink := nextDom.PendingProjections[via]
	if byLink == nil {
		byLink = make(map[string]space.PendingProjPayload)
		nextDom.PendingProjections[via] = byLink
	}
	byLink[link.LinkID] = space.PendingProjPayload{
		LinkID: link.LinkID,
		Epoch:  link.Epoch,
		Facts:  facts,
	}
	if nextDom.DispatchedProjections != nil {
		if byVia := nextDom.DispatchedProjections[via]; byVia != nil {
			delete(byVia, link.LinkID)
			if len(byVia) == 0 {
				delete(nextDom.DispatchedProjections, via)
			}
		}
	}
	queued := 0
	for _, queuedVia := range ctrl.ProjectionQueue {
		if queuedVia == via {
			queued++
		}
	}
	if queued >= len(byLink) {
		return space.MutCommitted
	}
	return space.MutCommittedWithProj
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
